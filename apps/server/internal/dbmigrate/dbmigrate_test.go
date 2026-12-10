package dbmigrate

import (
	"bytes"
	"context"
	"crypto/rand"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/db"
)

// realDir is the repository's migrations.
var realDir = filepath.Join("..", "..", "..", "..", "packages", "prisma", "migrations")

func TestChecksum(t *testing.T) {
	// Prisma's own test vector.
	if got := checksum([]byte("hello")); got != "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" {
		t.Errorf("checksum(hello) = %s", got)
	}

	lf, crlf := []byte("ab\ncd\nef\ngh\rab\n"), []byte("ab\r\ncd\r\nef\r\ngh\rab\r\n")
	for _, script := range [][]byte{lf, crlf} {
		for _, applied := range [][]byte{lf, crlf} {
			if !matchesChecksum(script, checksum(applied)) {
				t.Errorf("%q doesn't match the checksum of %q", script, applied)
			}
		}
	}
	if matchesChecksum([]byte("abc\n"), checksum([]byte("abc"))) {
		t.Error("an edited script matches the applied checksum")
	}

	// hello's digest has bytes below 0x10, which an early Prisma wrote
	// without their leading zero.
	unpadded := unpaddedChecksum([]byte("hello"))
	if len(unpadded) == 64 {
		t.Fatal("the test vector has no byte below 0x10")
	}
	if !matchesChecksum([]byte("hello"), unpadded) {
		t.Error("an unpadded checksum isn't recognized")
	}
}

func TestDeployCreatesTheSchemaThenHasNothingToDo(t *testing.T) {
	databaseURL := scratchURL(t)
	want := migrationNames(t, realDir)

	applied, err := Deploy(t.Context(), databaseURL, realDir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(applied, want) {
		t.Fatalf("applied %d migrations, want all %d in order", len(applied), len(want))
	}

	conn := open(t, databaseURL)
	// Tables from the first migration, columns from later ones, the latest
	// migration's table.
	for _, c := range [][2]string{{"User", "username"}, {"Collection", "name"}, {"Link", "name"}, {"Link", "searchVector"}, {"BackupConnection", "refreshToken"}} {
		var n int
		if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2`, c[0], c[1]).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("column %s.%s is missing", c[0], c[1])
		}
	}

	// The history is the one Prisma writes for a migration it applied.
	rows, _ := conn.Query(t.Context(), `SELECT id, checksum, migration_name, finished_at >= started_at,
		rolled_back_at IS NULL, logs IS NULL, applied_steps_count FROM _prisma_migrations ORDER BY migration_name`)
	type row struct {
		ID, Checksum, Name             string
		Finished, NotRolledBack, NoLog bool
		Steps                          int32
	}
	history, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != len(want) {
		t.Fatalf("%d history rows, want %d", len(history), len(want))
	}
	for i, r := range history {
		script, err := os.ReadFile(filepath.Join(realDir, want[i], "migration.sql"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := uuid.Parse(r.ID); err != nil || len(r.ID) != 36 {
			t.Errorf("%s: id %q isn't a UUID", r.Name, r.ID)
		}
		if r.Name != want[i] || r.Checksum != checksum(script) || !r.Finished || !r.NotRolledBack || !r.NoLog || r.Steps != 1 {
			t.Errorf("history row %+v for %s", r, want[i])
		}
	}

	applied, err = Deploy(t.Context(), databaseURL, realDir)
	if err != nil || len(applied) != 0 {
		t.Fatalf("second run applied %v, error %v", applied, err)
	}
	var n int
	if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM _prisma_migrations`).Scan(&n); err != nil || n != len(want) {
		t.Errorf("%d history rows after the second run, want %d (error %v)", n, len(want), err)
	}
}

func TestDeployRecognizesAPrismaMigratedDatabase(t *testing.T) {
	// DATABASE_URL was migrated by prisma migrate deploy.
	prisma := open(t, baseURL(t))
	rows, _ := prisma.Query(t.Context(), `SELECT id, checksum, finished_at, migration_name, logs, rolled_back_at,
		started_at, applied_steps_count FROM _prisma_migrations`)
	type row struct {
		ID, Checksum string
		FinishedAt   *time.Time
		Name         string
		Logs         *string
		RolledBackAt *time.Time
		StartedAt    time.Time
		Steps        int32
	}
	history, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		t.Fatal(err)
	}
	if len(history) == 0 {
		t.Fatal("DATABASE_URL has no migration history: run yarn prisma:deploy")
	}
	for _, r := range history {
		if r.FinishedAt == nil || r.RolledBackAt != nil {
			continue
		}
		script, err := os.ReadFile(filepath.Join(realDir, r.Name, "migration.sql"))
		if err != nil {
			t.Errorf("Prisma applied %s: %v", r.Name, err)
			continue
		}
		if got := checksum(script); got != r.Checksum {
			t.Errorf("%s: checksum %s, Prisma recorded %s", r.Name, got, r.Checksum)
		}
	}

	// A database holding Prisma's history (its migrations table, created by
	// a run without migrations) has nothing pending and nothing to report.
	databaseURL := scratchURL(t)
	if _, err := Deploy(t.Context(), databaseURL, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	conn := open(t, databaseURL)
	if _, err := conn.CopyFrom(t.Context(), pgx.Identifier{"_prisma_migrations"},
		[]string{"id", "checksum", "finished_at", "migration_name", "logs", "rolled_back_at", "started_at", "applied_steps_count"},
		pgx.CopyFromSlice(len(history), func(i int) ([]any, error) {
			r := history[i]
			return []any{r.ID, r.Checksum, r.FinishedAt, r.Name, r.Logs, r.RolledBackAt, r.StartedAt, r.Steps}, nil
		})); err != nil {
		t.Fatal(err)
	}
	warnings := captureWarnings(t)
	applied, err := Deploy(t.Context(), databaseURL, realDir)
	if err != nil || len(applied) != 0 {
		t.Fatalf("applied %v, error %v", applied, err)
	}
	if warnings.Len() > 0 {
		t.Errorf("warnings:\n%s", warnings)
	}
}

func TestDeployRecordsAFailedMigrationAndStops(t *testing.T) {
	const first, broken, after = "20200101000000_first", "20200102000000_broken", "20200103000000_after"
	dir := t.TempDir()
	writeMigrations(t, dir, map[string]string{
		first:  "CREATE TABLE first (id int);\n",
		broken: "CREATE TABLE half_done (id int);\nSELECT 1/0;\n",
		after:  "CREATE TABLE after (id int);\n",
	})
	if err := os.WriteFile(filepath.Join(dir, "migration_lock.toml"), []byte("provider = \"postgresql\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	databaseURL := scratchURL(t)

	applied, err := Deploy(t.Context(), databaseURL, dir)
	if err == nil || !strings.Contains(err.Error(), "division by zero") {
		t.Fatalf("error %v, want the broken migration's", err)
	}
	if !slices.Equal(applied, []string{first}) {
		t.Errorf("applied %v", applied)
	}

	conn := open(t, databaseURL)
	// The broken script ran in one transaction: nothing of it is left, and
	// the migration after it didn't run.
	for _, table := range []string{"first", "half_done", "after"} {
		var exists bool
		if err := conn.QueryRow(t.Context(), `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists != (table == "first") {
			t.Errorf("table %s exists: %v", table, exists)
		}
	}
	var finished bool
	var logs *string
	var steps int32
	if err := conn.QueryRow(t.Context(), `SELECT finished_at IS NOT NULL, logs, applied_steps_count
		FROM _prisma_migrations WHERE migration_name = $1`, broken).Scan(&finished, &logs, &steps); err != nil {
		t.Fatal(err)
	}
	if finished || steps != 0 || logs == nil || !strings.Contains(*logs, "Migration name: "+broken) ||
		!strings.Contains(*logs, "Database error code: 22012") || !strings.Contains(*logs, "division by zero") {
		t.Errorf("failed migration recorded as finished %v, %d steps, logs %v", finished, steps, logs)
	}

	// Like prisma migrate deploy (P3009), the next run refuses to go on.
	if _, err := Deploy(t.Context(), databaseURL, dir); err == nil || !strings.Contains(err.Error(), "`"+broken+"` migration") {
		t.Fatalf("second run: error %v, want the failed migration reported", err)
	}

	// Fixed and marked rolled back (prisma migrate resolve --rolled-back),
	// it is applied again, and the migration after it.
	if _, err := conn.Exec(t.Context(), `UPDATE _prisma_migrations SET rolled_back_at = now() WHERE migration_name = $1`, broken); err != nil {
		t.Fatal(err)
	}
	writeMigrations(t, dir, map[string]string{broken: "CREATE TABLE half_done (id int);\n"})
	applied, err = Deploy(t.Context(), databaseURL, dir)
	if err != nil || !slices.Equal(applied, []string{broken, after}) {
		t.Fatalf("after the fix: applied %v, error %v", applied, err)
	}
	var rolledBack, done int
	if err := conn.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE rolled_back_at IS NOT NULL),
		count(*) FILTER (WHERE finished_at IS NOT NULL) FROM _prisma_migrations WHERE migration_name = $1`, broken).Scan(&rolledBack, &done); err != nil {
		t.Fatal(err)
	}
	if rolledBack != 1 || done != 1 {
		t.Errorf("%s history: %d rolled back, %d finished; want one of each", broken, rolledBack, done)
	}
}

func TestDeployOnlyWarnsAboutChangedHistory(t *testing.T) {
	const crlf, edited, removed = "20200101000000_crlf", "20200102000000_edited", "20200103000000_removed"
	dir := t.TempDir()
	writeMigrations(t, dir, map[string]string{
		crlf:    "CREATE TABLE a (id int);\nCREATE TABLE b (id int);\n",
		edited:  "CREATE TABLE c (id int);\n",
		removed: "CREATE TABLE d (id int);\n",
	})
	databaseURL := scratchURL(t)
	if applied, err := Deploy(t.Context(), databaseURL, dir); err != nil || len(applied) != 3 {
		t.Fatalf("applied %v, error %v", applied, err)
	}

	// A checkout with CRLF line ends is the same migration. An edited and a
	// removed migration are reported, and the server still starts.
	writeMigrations(t, dir, map[string]string{
		crlf:   "CREATE TABLE a (id int);\r\nCREATE TABLE b (id int);\r\n",
		edited: "CREATE TABLE c (id int, x int);\n",
	})
	if err := os.RemoveAll(filepath.Join(dir, removed)); err != nil {
		t.Fatal(err)
	}
	warnings := captureWarnings(t)
	if applied, err := Deploy(t.Context(), databaseURL, dir); err != nil || len(applied) != 0 {
		t.Fatalf("applied %v, error %v", applied, err)
	}
	out := warnings.String()
	if strings.Count(out, "level=WARN") != 2 || !strings.Contains(out, "migration="+edited) || !strings.Contains(out, "migration="+removed) {
		t.Errorf("warnings:\n%s\nwant one for %s and one for %s", out, edited, removed)
	}
}

func TestDeployRefusesASchemaWithoutHistory(t *testing.T) {
	databaseURL := scratchURL(t)
	u, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := open(t, baseURL(t)).Exec(t.Context(), "CREATE DATABASE "+pgx.Identifier{strings.TrimPrefix(u.Path, "/")}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	conn := open(t, databaseURL)
	if _, err := conn.Exec(t.Context(), `CREATE TABLE "Link" (id int)`); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	writeMigrations(t, dir, map[string]string{"20200101000000_init": `CREATE TABLE "User" (id int);`})
	if _, err := Deploy(t.Context(), databaseURL, dir); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("error %v, want the schema refused", err)
	}
	var exists bool
	if err := conn.QueryRow(t.Context(), `SELECT to_regclass('_prisma_migrations') IS NOT NULL OR to_regclass('"User"') IS NOT NULL`).Scan(&exists); err != nil || exists {
		t.Errorf("the refused schema was changed (error %v)", err)
	}
}

func TestConcurrentDeploysApplyEachMigrationOnce(t *testing.T) {
	// Both runs find no database: one creates it, both migrate it.
	databaseURL := scratchURL(t)
	want := migrationNames(t, realDir)

	var wg sync.WaitGroup
	var applied [2][]string
	var errs [2]error
	for i := range 2 {
		wg.Go(func() { applied[i], errs[i] = Deploy(t.Context(), databaseURL, realDir) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	all := slices.Concat(applied[0], applied[1])
	slices.Sort(all)
	if !slices.Equal(all, want) {
		t.Errorf("the runs applied %d and %d migrations, want each of the %d once", len(applied[0]), len(applied[1]), len(want))
	}
	var rows, names int
	if err := open(t, databaseURL).QueryRow(t.Context(), `SELECT count(*), count(DISTINCT migration_name) FROM _prisma_migrations`).Scan(&rows, &names); err != nil {
		t.Fatal(err)
	}
	if rows != len(want) || names != len(want) {
		t.Errorf("%d history rows for %d migrations, want %d", rows, names, len(want))
	}
}

func TestCancelledDeployRollsBackAndRecordsWhy(t *testing.T) {
	const slow = "20200101000000_slow"
	dir := t.TempDir()
	writeMigrations(t, dir, map[string]string{slow: "CREATE TABLE slow (id int);\nSELECT pg_sleep(60);\n"})
	databaseURL := scratchURL(t)
	if _, err := Deploy(t.Context(), databaseURL, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	conn, watcher := open(t, databaseURL), open(t, databaseURL)

	// Cancelled (SIGTERM) while the script runs.
	ctx, cancel := context.WithCancel(t.Context())
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		for ctx.Err() == nil {
			var running bool
			if watcher.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
				WHERE pid <> pg_backend_pid() AND state = 'active' AND query LIKE '%pg_sleep(60)%')`).Scan(&running) == nil && running {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	start := time.Now()
	_, err := Deploy(ctx, databaseURL, dir)
	cancel()
	<-watched
	if err == nil {
		t.Fatal("the cancelled run succeeded")
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("the cancelled run took %v", d)
	}

	var logs *string
	var stayed bool
	if err := conn.QueryRow(t.Context(), `SELECT logs, to_regclass('slow') IS NOT NULL FROM _prisma_migrations
		WHERE migration_name = $1`, slow).Scan(&logs, &stayed); err != nil {
		t.Fatal(err)
	}
	if stayed {
		t.Error("the cancelled script's table stayed")
	}
	if logs == nil || !strings.Contains(*logs, "Database error code: 57014") {
		t.Errorf("logs %v, want the cancellation", logs)
	}
}

func baseURL(t *testing.T) string {
	t.Helper()
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL is not set")
	}
	return databaseURL
}

// scratchURL is DATABASE_URL naming a database of the test's own, which
// doesn't exist yet and is dropped when the test ends.
func scratchURL(t *testing.T) string {
	t.Helper()
	base := baseURL(t)
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	name := "dbmigrate_test_" + strings.ToLower(rand.Text())
	u.Path = "/" + name
	admin := open(t, base)
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Errorf("drop database %s: %v", name, err)
		}
	})
	return u.String()
}

func open(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	connString, err := db.ConnString(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), connString)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

// migrationNames lists dir's migrations in name order.
func migrationNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		t.Fatalf("no migrations in %s", dir)
	}
	return names
}

func writeMigrations(t *testing.T, dir string, scripts map[string]string) {
	t.Helper()
	for name, script := range scripts {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "migration.sql"), []byte(script), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// captureWarnings collects the warnings logged for the rest of the test.
func captureWarnings(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buf
}
