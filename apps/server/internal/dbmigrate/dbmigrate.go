// Package dbmigrate applies the Prisma migrations (packages/prisma/migrations)
// the way `prisma migrate deploy` does, keeping the history in Prisma's
// _prisma_migrations table: a database migrated by either tool is up to date
// for the other, and both serialize on Prisma's advisory lock.
package dbmigrate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"

	"github.com/hankeybannister/linkvault/apps/server/internal/db"
)

// Settings locate the migrations.
type Settings struct {
	// Dir holds a folder per migration with its migration.sql
	// (MIGRATIONS_DIR, default packages/prisma/migrations). Relative to the
	// working directory: the repository root, /data in the container image.
	Dir string
}

// LoadSettings reads the environment.
func LoadSettings(getenv func(string) string) Settings {
	dir := getenv("MIGRATIONS_DIR")
	if dir == "" {
		dir = filepath.Join("packages", "prisma", "migrations")
	}
	return Settings{Dir: dir}
}

// lockKey is the advisory lock Prisma's migrate takes for a whole run.
const lockKey int64 = 72707369

// createTable is Prisma's DDL, word for word, so the table is the same
// whichever tool created it.
const createTable = `CREATE TABLE _prisma_migrations (
    id                      VARCHAR(36) PRIMARY KEY NOT NULL,
    checksum                VARCHAR(64) NOT NULL,
    finished_at             TIMESTAMPTZ,
    migration_name          VARCHAR(255) NOT NULL,
    logs                    TEXT,
    rolled_back_at          TIMESTAMPTZ,
    started_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    applied_steps_count     INTEGER NOT NULL DEFAULT 0
);
`

// postgisTables are tables PostGIS adds to a schema; Prisma doesn't count
// them when it checks that a schema without migration history is empty.
var postgisTables = []string{"spatial_ref_sys", "geometry_columns", "geography_columns", "raster_columns", "raster_overviews"}

type migration struct {
	name   string
	script []byte
	// readErr is why migration.sql couldn't be read; it fails the run only
	// when the migration is pending, as with Prisma.
	readErr error
}

// record is a row of _prisma_migrations.
type record struct {
	name       string
	checksum   string
	startedAt  time.Time
	finished   bool
	rolledBack bool
	logs       string
}

// Deploy creates the database of databaseURL when it doesn't exist, then
// applies the migrations in dir it doesn't have yet, in name order, each as
// one script. It returns the names of the migrations it applied. It refuses
// to run while a migration that failed earlier isn't marked rolled back.
func Deploy(ctx context.Context, databaseURL, dir string) ([]string, error) {
	migrations, err := readMigrations(dir)
	if err != nil {
		return nil, err
	}

	connString, err := db.ConnString(databaseURL)
	if err != nil {
		return nil, err
	}
	cfg, err := pgx.ParseConfig(connString)
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	// A cancelled run (SIGTERM) cancels the statement on the server, which
	// rolls the script back, and keeps the session to record the failure.
	// pgx's default would drop the connection and leave the script running.
	cfg.BuildContextWatcherHandler = func(c *pgconn.PgConn) ctxwatch.Handler {
		return &pgconn.CancelRequestContextWatcherHandler{Conn: c, DeadlineDelay: 10 * time.Second}
	}
	conn, err := connect(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	// Ending the session also releases the advisory lock.
	defer conn.Close(context.WithoutCancel(ctx))

	if err := lock(ctx, conn); err != nil {
		return nil, fmt.Errorf("database migrations: lock: %w", err)
	}
	if err := initialize(ctx, conn); err != nil {
		return nil, fmt.Errorf("database migrations: %w", err)
	}
	records, err := loadRecords(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("database migrations: %w", err)
	}
	if err := failedMigrations(records); err != nil {
		return nil, err
	}

	todo := pending(migrations, records, dir)
	if len(todo) == 0 {
		slog.Info("database schema is up to date", "migrations", len(migrations))
		return nil, nil
	}
	applied := make([]string, 0, len(todo))
	for _, m := range todo {
		start := time.Now()
		if err := apply(ctx, conn, m); err != nil {
			return applied, err
		}
		applied = append(applied, m.name)
		slog.Info("applied database migration", "migration", m.name, "duration", time.Since(start).Round(time.Millisecond))
	}
	return applied, nil
}

// readMigrations lists the folders of dir in name order; files beside them
// (migration_lock.toml) aren't migrations.
func readMigrations(dir string) ([]migration, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("database migrations (MIGRATIONS_DIR): %w", err)
	}
	var migrations []migration
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		script, err := os.ReadFile(filepath.Join(dir, e.Name(), "migration.sql"))
		migrations = append(migrations, migration{name: e.Name(), script: script, readErr: err})
	}
	return migrations, nil
}

// connect opens a session on the database, creating the database first when
// it doesn't exist, as prisma migrate deploy does.
func connect(ctx context.Context, cfg *pgx.ConnConfig) (*pgx.Conn, error) {
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if !isCode(err, "3D000") { // invalid_catalog_name
		return conn, err
	}
	if err := createDatabase(ctx, cfg); err != nil {
		return nil, err
	}
	if conn, err = pgx.ConnectConfig(ctx, cfg); err != nil {
		return nil, err
	}
	// A new database has the public schema, not the one DATABASE_URL's
	// schema parameter may name.
	if schema := cfg.RuntimeParams["search_path"]; schema != "" {
		if _, err := conn.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+pgx.Identifier{schema}.Sanitize()); err != nil {
			conn.Close(context.WithoutCancel(ctx))
			return nil, err
		}
	}
	return conn, nil
}

// createDatabase creates cfg's database from a session on the postgres
// database, or template1 where there is none, as Prisma does.
func createDatabase(ctx context.Context, cfg *pgx.ConnConfig) error {
	var admin *pgx.Conn
	var err error
	for _, name := range []string{"postgres", "template1"} {
		c := cfg.Copy()
		c.Database = name
		delete(c.RuntimeParams, "search_path")
		if admin, err = pgx.ConnectConfig(ctx, c); !isCode(err, "3D000") {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("create database %s: %w", cfg.Database, err)
	}
	defer admin.Close(context.WithoutCancel(ctx))

	_, err = admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{cfg.Database}.Sanitize())
	switch {
	case err == nil:
		slog.Info("created the database", "database", cfg.Database)
	case isCode(err, "42P04"), isCode(err, "23505"):
		// Another server starting at the same time created it.
	default:
		return fmt.Errorf("create database %s: %w", cfg.Database, err)
	}
	return nil
}

func isCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

// lock takes Prisma's advisory lock for the session. Unlike Prisma, which
// gives up after 10 seconds, it waits: a server starting next to one that
// is migrating must not start on a half-migrated schema.
func lock(ctx context.Context, conn *pgx.Conn) error {
	var ok bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockKey).Scan(&ok); err != nil || ok {
		return err
	}
	slog.Info("waiting for another migration run to finish")
	_, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", lockKey)
	return err
}

// initialize creates _prisma_migrations in the current schema. A schema
// that has tables but no migration history wasn't created by these
// migrations, so it's refused, as Prisma's P3005.
func initialize(ctx context.Context, conn *pgx.Conn) error {
	rows, _ := conn.Query(ctx, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind = 'r' AND n.nspname = current_schema()`)
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if slices.Contains(tables, "_prisma_migrations") {
		return nil
	}
	for _, table := range tables {
		if !slices.ContainsFunc(postgisTables, func(t string) bool { return strings.EqualFold(t, table) }) {
			return errors.New("the database schema is not empty but has no migration history (_prisma_migrations), so its schema is unknown: baseline it first, see https://pris.ly/d/migrate-baseline")
		}
	}
	_, err = conn.Exec(ctx, createTable)
	return err
}

func loadRecords(ctx context.Context, conn *pgx.Conn) ([]record, error) {
	rows, _ := conn.Query(ctx, `SELECT migration_name, checksum, started_at, finished_at IS NOT NULL,
		rolled_back_at IS NOT NULL, coalesce(logs, '') FROM _prisma_migrations ORDER BY started_at`)
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (record, error) {
		var r record
		err := row.Scan(&r.name, &r.checksum, &r.startedAt, &r.finished, &r.rolledBack, &r.logs)
		return r, err
	})
}

// failedMigrations is Prisma's P3009: a migration that didn't finish and
// isn't marked rolled back leaves the schema in an unknown state.
func failedMigrations(records []record) error {
	var details strings.Builder
	for _, r := range records {
		if r.finished || r.rolledBack {
			continue
		}
		fmt.Fprintf(&details, "\nThe `%s` migration started at %s failed", r.name, r.startedAt.UTC().Format(time.RFC3339))
		if logs := strings.TrimSpace(r.logs); logs != "" {
			details.WriteString(" with the following logs:\n" + logs)
		}
	}
	if details.Len() == 0 {
		return nil
	}
	return errors.New("found failed database migrations, new migrations will not be applied. " +
		"Fix the cause and undo any partial changes, then mark each one rolled back " +
		"(prisma migrate resolve --rolled-back <name>, or UPDATE _prisma_migrations SET rolled_back_at = now() " +
		"WHERE migration_name = '<name>' AND finished_at IS NULL) and run again, see https://pris.ly/d/migrate-resolve" +
		details.String())
}

// pending returns the migrations the database doesn't have, in name order.
// An applied migration that changed or is missing on disk is only reported,
// as prisma migrate deploy goes on: the database keeps what was applied.
func pending(migrations []migration, records []record, dir string) []migration {
	applied := make(map[string]string, len(records)) // name: checksum
	for _, r := range records {
		if !r.rolledBack {
			applied[r.name] = r.checksum
		}
	}
	onDisk := make(map[string]bool, len(migrations))
	var todo []migration
	for _, m := range migrations {
		sum, ok := applied[m.name]
		switch {
		case !ok:
			todo = append(todo, m)
		case m.readErr != nil:
			continue // reported as missing below
		case !matchesChecksum(m.script, sum):
			slog.Warn("a database migration was changed after it was applied; the database keeps the version it applied", "migration", m.name)
		}
		onDisk[m.name] = true
	}
	for _, r := range records {
		if r.rolledBack || onDisk[r.name] {
			continue
		}
		slog.Warn("an applied database migration is missing from the migrations directory", "migration", r.name, "dir", dir)
		onDisk[r.name] = true // reported once
	}
	return todo
}

// apply runs the migration's script as one simple-protocol query, as Prisma
// does: PostgreSQL runs the statements in one implicit transaction (unless
// the script manages its own), so a failed script leaves nothing behind.
func apply(ctx context.Context, conn *pgx.Conn, m migration) error {
	if m.readErr != nil {
		return fmt.Errorf("database migration %s: %w", m.name, m.readErr)
	}
	id := uuid.NewV4().String()
	if _, err := conn.Exec(ctx, `INSERT INTO _prisma_migrations (id, checksum, started_at, migration_name)
		VALUES ($1, $2, now(), $3)`, id, checksum(m.script), m.name); err != nil {
		return fmt.Errorf("database migration %s: %w", m.name, err)
	}
	_, err := conn.PgConn().Exec(ctx, string(m.script)).ReadAll()
	// The outcome is recorded even when the run is being cancelled, so the
	// history says what the script did and the next run why it won't go on.
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err != nil {
		_, recordErr := conn.Exec(recordCtx, `UPDATE _prisma_migrations SET logs = $1 WHERE id = $2`, failureLogs(m.name, m.script, err), id)
		return errors.Join(fmt.Errorf("database migration %s failed: %w", m.name, err), recordErr)
	}
	if _, err := conn.Exec(recordCtx, `UPDATE _prisma_migrations SET applied_steps_count = applied_steps_count + 1,
		finished_at = now() WHERE id = $1`, id); err != nil {
		return fmt.Errorf("database migration %s: %w", m.name, err)
	}
	return nil
}

// failureLogs is the text Prisma records for a failed migration (P3018).
func failureLogs(name string, script []byte, err error) string {
	code, dbErr := "none", err.Error()
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		code = pgErr.Code
		dbErr = pgErr.Severity + ": " + pgErr.Message
		if pgErr.Detail != "" {
			dbErr += "\nDETAIL: " + pgErr.Detail
		}
		if pgErr.Hint != "" {
			dbErr += "\nHINT: " + pgErr.Hint
		}
		dbErr += errorPosition(string(script), int(pgErr.Position))
	}
	return "A migration failed to apply. New migrations cannot be applied before the error is recovered from. " +
		"Read more about how to resolve migration issues in a production database: https://pris.ly/d/migrate-resolve\n\n" +
		"Migration name: " + name + "\n\nDatabase error code: " + code + "\n\nDatabase error:\n" + dbErr + "\n"
}

// errorPosition quotes the script up to the line holding PostgreSQL's
// 1-based character position, with up to five lines before it.
func errorPosition(script string, position int) string {
	if position <= 0 {
		return ""
	}
	lines := strings.Split(script, "\n")
	chars := 0
	for i, line := range lines {
		chars += utf8.RuneCountInString(line) + 1
		if position > chars {
			continue
		}
		var b strings.Builder
		b.WriteString("\n\nPosition:")
		for j := max(0, i-5); j <= i; j++ {
			b.WriteString("\n" + strings.TrimRight(fmt.Sprintf("%3d %s", j+1, strings.TrimSuffix(lines[j], "\r")), " "))
		}
		return b.String()
	}
	return ""
}

// checksum is Prisma's: the SHA-256 of migration.sql in hex.
func checksum(script []byte) string {
	sum := sha256.Sum256(script)
	return hex.EncodeToString(sum[:])
}

// unpaddedChecksum is the hex without zero padding that early Prisma
// versions recorded (prisma-engines#1887).
func unpaddedChecksum(script []byte) string {
	sum := sha256.Sum256(script)
	b := make([]byte, 0, len(sum)*2)
	for _, v := range sum {
		b = strconv.AppendUint(b, uint64(v), 16)
	}
	return string(b)
}

// matchesChecksum is Prisma's script_matches_checksum: it allows for line
// ends converted between LF and CRLF (git on Windows) and for unpadded
// checksums.
func matchesChecksum(script []byte, sum string) bool {
	format := checksum
	if sum != "" && len(sum) != sha256.Size*2 {
		format = unpaddedChecksum
	}
	return format(script) == sum ||
		format(bytes.ReplaceAll(script, []byte("\r\n"), []byte("\n"))) == sum ||
		format(bytes.ReplaceAll(script, []byte("\n"), []byte("\r\n"))) == sum
}
