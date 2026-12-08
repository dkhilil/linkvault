package backup

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hankeybannister/linkvault/apps/server/internal/js"
)

// connection is a BackupConnection row, the refresh token still sealed.
type connection struct {
	UserID        int
	Email         string
	RefreshToken  string
	FolderID      string
	FilesFolderID string
	BrokenAt      *time.Time
}

// loadConnection returns the user's connection, nil when there's none.
func (s *Service) loadConnection(ctx context.Context, userID int) (*connection, error) {
	c := connection{UserID: userID}
	err := s.deps.Pool.QueryRow(ctx, `SELECT email, "refreshToken", "folderId", "filesFolderId", "brokenAt"
		FROM "BackupConnection" WHERE "userId" = $1`, userID).Scan(&c.Email, &c.RefreshToken, &c.FolderID, &c.FilesFolderID, &c.BrokenAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// connected is a connection that can be used.
func (c *connection) connected() bool { return c != nil && c.BrokenAt == nil }

func (s *Service) sealToken(userID int, token string) string {
	return s.secrets.seal([]byte(token), strconv.Itoa(userID))
}

func (s *Service) openToken(c *connection) (string, error) {
	plain, err := s.secrets.open(c.RefreshToken, strconv.Itoa(c.UserID))
	return string(plain), err
}

// saveConnection stores a new connection, replacing the user's earlier one.
// What's known of the files on Drive goes: the next run reads it from Drive.
func (s *Service) saveConnection(ctx context.Context, userID int, email, refreshToken, folderID, filesFolderID string) error {
	now := s.now()
	return pgx.BeginFunc(ctx, s.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO "BackupConnection"
			("userId", email, "refreshToken", "folderId", "filesFolderId", "createdAt", "updatedAt")
			VALUES ($1, $2, $3, $4, $5, $6, $6)
			ON CONFLICT ("userId") DO UPDATE SET email = $2, "refreshToken" = $3, "folderId" = $4,
				"filesFolderId" = $5, "brokenAt" = NULL, "updatedAt" = $6`,
			userID, email, s.sealToken(userID, refreshToken), folderID, filesFolderID, now); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM "BackupFile" WHERE "userId" = $1`, userID)
		return err
	})
}

func (s *Service) deleteConnection(ctx context.Context, userID int) error {
	return pgx.BeginFunc(ctx, s.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM "BackupConnection" WHERE "userId" = $1`, userID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM "BackupFile" WHERE "userId" = $1`, userID)
		return err
	})
}

func (s *Service) markBroken(ctx context.Context, userID int) error {
	now := s.now()
	_, err := s.deps.Pool.Exec(ctx, `UPDATE "BackupConnection" SET "brokenAt" = $2, "updatedAt" = $2 WHERE "userId" = $1`, userID, now)
	return err
}

func (s *Service) saveRefreshToken(ctx context.Context, userID int, token string) error {
	_, err := s.deps.Pool.Exec(ctx, `UPDATE "BackupConnection" SET "refreshToken" = $2, "updatedAt" = $3 WHERE "userId" = $1`,
		userID, s.sealToken(userID, token), s.now())
	return err
}

// saveFolders records new folders; the files known on the old ones are gone.
func (s *Service) saveFolders(ctx context.Context, userID int, folderID, filesFolderID string) error {
	return pgx.BeginFunc(ctx, s.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE "BackupConnection" SET "folderId" = $2, "filesFolderId" = $3, "updatedAt" = $4
			WHERE "userId" = $1`, userID, folderID, filesFolderID, s.now()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM "BackupFile" WHERE "userId" = $1`, userID)
		return err
	})
}

// Runs.

const (
	triggerSchedule = "schedule"
	triggerManual   = "manual"
)

// runResult is a run's outcome as the status shows it.
type runResult struct {
	StartedAt     js.Time `json:"startedAt"`
	FinishedAt    js.Time `json:"finishedAt"`
	Status        string  `json:"status"`
	Error         *string `json:"error"`
	FilesUploaded int     `json:"filesUploaded"`
	BytesUploaded int64   `json:"bytesUploaded"`
	FilesDeleted  int     `json:"filesDeleted"`
	ExportName    *string `json:"exportName"`
}

// keptRuns is how many runs of a user are kept for their history.
const keptRuns = 100

// startRun records a run that holds the user's lock. Runs left "running"
// by a server that stopped mid-run are closed as failed first: the lock
// proves nothing runs them any more.
func (s *Service) startRun(ctx context.Context, userID int, trigger string, scheduledFor *time.Time) (int, error) {
	now := s.now()
	var id int
	err := pgx.BeginFunc(ctx, s.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE "BackupRun" SET status = 'failed', error = $2, "finishedAt" = $3
			WHERE "userId" = $1 AND status = 'running'`, userID, msgInterrupted, now); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO "BackupRun" ("userId", trigger, "scheduledFor", status, "startedAt")
			VALUES ($1, $2, $3, 'running', $4) RETURNING id`, userID, trigger, scheduledFor, now).Scan(&id)
	})
	return id, err
}

// ranScheduled tells whether the run scheduled for at already happened
// (on another replica).
func (s *Service) ranScheduled(ctx context.Context, userID int, at time.Time) (bool, error) {
	var ran bool
	err := s.deps.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM "BackupRun" WHERE "userId" = $1 AND "scheduledFor" = $2)`,
		userID, at.UTC().Truncate(time.Millisecond)).Scan(&ran)
	return ran, err
}

func (s *Service) finishRun(ctx context.Context, runID, userID int, st *stats, failure string) error {
	status, message := "success", (*string)(nil)
	if failure != "" {
		status, message = "failed", &failure
	}
	var exportName *string
	if st.exportName != "" {
		exportName = &st.exportName
	}
	if _, err := s.deps.Pool.Exec(ctx, `UPDATE "BackupRun" SET status = $2, error = $3, "filesUploaded" = $4,
		"bytesUploaded" = $5, "filesDeleted" = $6, "exportName" = $7, "finishedAt" = $8 WHERE id = $1`,
		runID, status, message, st.filesUploaded, st.bytesUploaded, st.filesDeleted, exportName, s.now()); err != nil {
		return err
	}
	_, err := s.deps.Pool.Exec(ctx, `DELETE FROM "BackupRun" WHERE "userId" = $1 AND id NOT IN
		(SELECT id FROM "BackupRun" WHERE "userId" = $1 ORDER BY "startedAt" DESC, id DESC LIMIT $2)`, userID, keptRuns)
	return err
}

// lastRun is the user's latest finished run, nil when there's none.
func (s *Service) lastRun(ctx context.Context, userID int) (*runResult, error) {
	var r runResult
	err := s.deps.Pool.QueryRow(ctx, `SELECT "startedAt", "finishedAt", status, error, "filesUploaded", "bytesUploaded",
		"filesDeleted", "exportName" FROM "BackupRun" WHERE "userId" = $1 AND "finishedAt" IS NOT NULL
		ORDER BY "startedAt" DESC, id DESC LIMIT 1`, userID).Scan(&r.StartedAt, &r.FinishedAt, &r.Status, &r.Error,
		&r.FilesUploaded, &r.BytesUploaded, &r.FilesDeleted, &r.ExportName)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// Mirrored files.

type fileState struct {
	DriveFileID  string
	Size         int64
	Version      string
	MissingSince *time.Time
}

func (s *Service) loadFiles(ctx context.Context, userID int) (map[string]*fileState, error) {
	rows, err := s.deps.Pool.Query(ctx, `SELECT path, "driveFileId", size, version, "missingSince"
		FROM "BackupFile" WHERE "userId" = $1`, userID)
	if err != nil {
		return nil, err
	}
	files := map[string]*fileState{}
	var path string
	var f fileState
	_, err = pgx.ForEachRow(rows, []any{&path, &f.DriveFileID, &f.Size, &f.Version, &f.MissingSince}, func() error {
		copied := f
		files[path] = &copied
		return nil
	})
	return files, err
}

// saveFile records the uploaded version of a file.
func (s *Service) saveFile(ctx context.Context, userID int, path string, f fileState) error {
	_, err := s.deps.Pool.Exec(ctx, `INSERT INTO "BackupFile" ("userId", path, "driveFileId", size, version, "uploadedAt")
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT ("userId", path) DO UPDATE SET "driveFileId" = $3, size = $4, version = $5, "uploadedAt" = $6,
			"missingSince" = NULL`, userID, path, f.DriveFileID, f.Size, f.Version, s.now())
	return err
}

func (s *Service) setMissingSince(ctx context.Context, userID int, path string, since *time.Time) error {
	_, err := s.deps.Pool.Exec(ctx, `UPDATE "BackupFile" SET "missingSince" = $3 WHERE "userId" = $1 AND path = $2`,
		userID, path, since)
	return err
}

func (s *Service) forgetFile(ctx context.Context, userID int, path string) error {
	_, err := s.deps.Pool.Exec(ctx, `DELETE FROM "BackupFile" WHERE "userId" = $1 AND path = $2`, userID, path)
	return err
}

// Locks: a session advisory lock per user, held for the whole run on its
// own connection, keeps one run per user across replicas. A server that
// dies loses the connection and with it the lock.

// lockClass sets the backup's advisory locks apart from others ("LVB1").
const lockClass int32 = 0x4C564231

type userLock struct {
	conn   *pgxpool.Conn
	userID int
}

// tryLock takes the user's lock; ok is false when a run holds it.
func (s *Service) tryLock(ctx context.Context, userID int) (lock *userLock, ok bool, err error) {
	conn, err := s.deps.Pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1, $2)`, lockClass, int32(userID)).Scan(&ok); err != nil || !ok {
		conn.Release()
		return nil, false, err
	}
	return &userLock{conn: conn, userID: userID}, true, nil
}

func (l *userLock) release() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := l.conn.Exec(ctx, `SELECT pg_advisory_unlock($1, $2)`, lockClass, int32(l.userID)); err != nil {
		// Closing the session is what frees the lock then.
		l.conn.Conn().Close(ctx)
	}
	l.conn.Release()
}

// running tells whether a run holds the user's lock, on any replica.
func (s *Service) running(ctx context.Context, userID int) (bool, error) {
	var held bool
	err := s.deps.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory'
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
		AND classid = ($1::bigint)::oid AND objid = ($2::bigint)::oid AND objsubid = 2 AND granted)`,
		int64(lockClass), int64(userID)).Scan(&held)
	return held, err
}

// connectedUsers are the users whose Drive the nightly run backs up.
func (s *Service) connectedUsers(ctx context.Context) ([]int, error) {
	rows, err := s.deps.Pool.Query(ctx, `SELECT "userId" FROM "BackupConnection" WHERE "brokenAt" IS NULL ORDER BY "userId"`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}
