package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/migration"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
)

// A run backs up one user: the backup file of the migration route as a new
// file in the backup folder (the newest BACKUP_KEEP kept), then a mirror of
// the user's files (archives of the collections they own, their avatar) in
// its "files" folder, uploading only files that are new or changed since
// the run before. A file gone from storage stays on Drive BACKUP_KEEP days.

const (
	msgRevoked     = "Google Drive access was revoked. Connect Google Drive again."
	msgUnreadable  = "The stored Google Drive access can't be read. Connect Google Drive again."
	msgInterrupted = "The server stopped during the backup."
	msgQuota       = "Your Google Drive is full."
	msgFailed      = "The backup failed."
)

var errNotConnected = errors.New("Google Drive is not connected")

type stats struct {
	filesUploaded int
	bytesUploaded int64
	filesDeleted  int
	exportName    string
}

// runUser runs a backup for the user unless one is running already (then
// errAlreadyRunning). A scheduled run another replica did is skipped.
func (s *Service) runUser(ctx context.Context, userID int, trigger string, scheduledFor *time.Time) error {
	lock, ok, err := s.tryLock(ctx, userID)
	if err != nil {
		return err
	}
	if !ok {
		return errAlreadyRunning
	}
	defer lock.release()
	if scheduledFor != nil {
		if ran, err := s.ranScheduled(ctx, userID, *scheduledFor); err != nil || ran {
			return err
		}
	}
	runID, err := s.startRun(ctx, userID, trigger, scheduledFor)
	if err != nil {
		return err
	}
	s.execute(ctx, runID, userID)
	return nil
}

var errAlreadyRunning = errors.New("a backup is already running")

// execute does a started run and records its outcome.
func (s *Service) execute(ctx context.Context, runID, userID int) {
	var st stats
	err := s.backup(ctx, userID, &st)
	failure := ""
	if err != nil {
		failure = s.failure(ctx, userID, err)
		slog.Error("backup failed", "userId", userID, "error", err)
	}
	if err := s.finishRun(context.WithoutCancel(ctx), runID, userID, &st, failure); err != nil {
		slog.Error("could not record a backup run", "userId", userID, "error", err)
	}
}

// failure is the message a failed run shows the user; a refused token
// marks the connection broken.
func (s *Service) failure(ctx context.Context, userID int, err error) string {
	ctx = context.WithoutCancel(ctx)
	var de *driveError
	switch {
	case errors.Is(err, errRevoked), errors.Is(err, errUnsealable):
		if markErr := s.markBroken(ctx, userID); markErr != nil {
			slog.Error("could not mark a Google Drive connection broken", "userId", userID, "error", markErr)
		}
		if errors.Is(err, errUnsealable) {
			return msgUnreadable
		}
		return msgRevoked
	case errors.Is(err, errNotConnected):
		return "Google Drive is not connected."
	case errors.Is(err, context.Canceled):
		return msgInterrupted
	case errors.As(err, &de) && de.Reason == "storageQuotaExceeded":
		return msgQuota
	case errors.As(err, &de):
		return strings.TrimSuffix(de.Error(), ".") + "."
	}
	return msgFailed
}

// drive opens the connection's Drive.
func (s *Service) drive(ctx context.Context, c *connection) (*drive, error) {
	refresh, err := s.openToken(c)
	if err != nil {
		return nil, err
	}
	return &drive{s: s, tokens: s.tokens(ctx, refresh, nil)}, nil
}

func (s *Service) backup(ctx context.Context, userID int, st *stats) error {
	c, err := s.loadConnection(ctx, userID)
	if err != nil {
		return err
	}
	if !c.connected() {
		return errNotConnected
	}
	d, err := s.drive(ctx, c)
	if err != nil {
		return err
	}
	stored := d.tokens.refresh
	defer func() {
		if refresh := d.tokens.refreshToken(); refresh != stored {
			if err := s.saveRefreshToken(context.WithoutCancel(ctx), userID, refresh); err != nil {
				slog.Error("could not store a new Google refresh token", "userId", userID, "error", err)
			}
		}
	}()

	if err := s.checkFolders(ctx, d, c); err != nil {
		return err
	}
	if err := s.uploadExport(ctx, d, c, st); err != nil {
		return err
	}
	return s.mirror(ctx, d, c, st)
}

// checkFolders finds the folders again when the user deleted or trashed
// them, starting the mirror over.
func (s *Service) checkFolders(ctx context.Context, d *drive, c *connection) error {
	rootOK, err := d.folderUsable(ctx, c.FolderID)
	if err != nil {
		return err
	}
	filesOK := false
	if rootOK {
		if filesOK, err = d.folderUsable(ctx, c.FilesFolderID); err != nil {
			return err
		}
	}
	if rootOK && filesOK {
		return nil
	}
	root, files, err := d.folders(ctx)
	if err != nil {
		return err
	}
	c.FolderID, c.FilesFolderID = root, files
	return s.saveFolders(ctx, c.UserID, root, files)
}

// exportPrefix starts the names of backup files, which sort by time.
const exportPrefix = "linkvault-backup-"

func (s *Service) uploadExport(ctx context.Context, d *drive, c *connection, st *stats) error {
	data, err := migration.ExportJSON(ctx, s.deps.Pool, c.UserID)
	if err != nil {
		return err
	}
	name := exportPrefix + s.now().Format("2006-01-02T15-04-05.000Z") + ".json"
	if _, err := d.put(ctx, upload{
		name: name, parent: c.FolderID, props: map[string]string{propKind: "export"}, size: int64(len(data)),
		open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil },
	}); err != nil {
		return err
	}
	st.filesUploaded++
	st.bytesUploaded += int64(len(data))
	st.exportName = name

	exports, err := d.exports(ctx, c.FolderID)
	if err != nil {
		return err
	}
	for _, f := range exports[min(len(exports), s.cfg.Keep):] {
		if err := d.remove(ctx, f.ID); err != nil {
			return err
		}
		st.filesDeleted++
	}
	return nil
}

// exports are the backup files in the folder, newest first.
func (d *drive) exports(ctx context.Context, folderID string) ([]driveFile, error) {
	files, err := d.list(ctx, kindQuery(folderID, "export"))
	if err != nil {
		return nil, err
	}
	slices.SortFunc(files, func(a, b driveFile) int { return strings.Compare(b.Name, a.Name) })
	return files, nil
}

// localFiles are the user's files in storage, by path.
func (s *Service) localFiles(ctx context.Context, userID int) (map[string]storage.FileInfo, error) {
	rows, err := s.deps.Pool.Query(ctx, `SELECT id FROM "Collection" WHERE "ownerId" = $1 ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, err
	}
	files := map[string]storage.FileInfo{}
	for _, id := range ids {
		for _, folder := range []string{"archives/" + strconv.Itoa(id), "archives/preview/" + strconv.Itoa(id)} {
			list, err := storage.List(ctx, s.deps.Storage, folder)
			if err != nil {
				return nil, err
			}
			for _, f := range list {
				files[f.Path] = f
			}
		}
	}
	avatar, ok, err := storage.Stat(ctx, s.deps.Storage, avatarPath(userID))
	if err != nil {
		return nil, err
	}
	if ok {
		files[avatar.Path] = avatar
	}
	return files, nil
}

func avatarPath(userID int) string { return fmt.Sprintf("uploads/avatar/%d.jpg", userID) }

// mirror uploads new and changed files, and deletes from Drive the files
// gone from storage for BACKUP_KEEP days.
func (s *Service) mirror(ctx context.Context, d *drive, c *connection, st *stats) error {
	known, err := s.loadFiles(ctx, c.UserID)
	if err != nil {
		return err
	}
	if len(known) == 0 {
		// A new connection: what earlier connections (or another LinkVault
		// server) uploaded to the folder counts as uploaded.
		if known, err = s.seedFiles(ctx, d, c); err != nil {
			return err
		}
	}
	local, err := s.localFiles(ctx, c.UserID)
	if err != nil {
		return err
	}

	paths := make([]string, 0, len(local))
	for p := range local {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		f, was := local[p], known[p]
		if was != nil && was.Size == f.Size && was.Version == f.Version {
			if was.MissingSince != nil {
				if err := s.setMissingSince(ctx, c.UserID, p, nil); err != nil {
					return err
				}
			}
			continue
		}
		u := upload{
			name: p, parent: c.FilesFolderID, size: f.Size,
			props: map[string]string{propKind: "file", propPath: p, propVersion: f.Version},
			open:  func() (io.ReadCloser, error) { return s.deps.Storage.Read(ctx, p) },
		}
		if was != nil {
			u.id = was.DriveFileID
		}
		id, err := d.put(ctx, u)
		if u.id != "" && isNotFound(err) {
			// Deleted on Drive by the user: uploaded anew.
			u.id = ""
			id, err = d.put(ctx, u)
		}
		if errors.Is(err, storage.ErrNotExist) || errors.Is(err, errContentChanged) {
			// Removed or rewritten since it was listed: the next run sees it as it is then.
			continue
		}
		if err != nil {
			return fmt.Errorf("upload %s: %w", p, err)
		}
		if err := s.saveFile(ctx, c.UserID, p, fileState{DriveFileID: id, Size: f.Size, Version: f.Version}); err != nil {
			return err
		}
		st.filesUploaded++
		st.bytesUploaded += f.Size
	}

	now := s.now()
	keep := time.Duration(s.cfg.Keep) * 24 * time.Hour
	gone := make([]string, 0)
	for p := range known {
		if _, ok := local[p]; !ok {
			gone = append(gone, p)
		}
	}
	slices.Sort(gone)
	for _, p := range gone {
		f := known[p]
		switch {
		case f.MissingSince == nil:
			if err := s.setMissingSince(ctx, c.UserID, p, &now); err != nil {
				return err
			}
		case now.Sub(*f.MissingSince) >= keep:
			if err := d.remove(ctx, f.DriveFileID); err != nil {
				return err
			}
			if err := s.forgetFile(ctx, c.UserID, p); err != nil {
				return err
			}
			st.filesDeleted++
		}
	}
	return nil
}

// seedFiles records the mirrored files the folder holds.
func (s *Service) seedFiles(ctx context.Context, d *drive, c *connection) (map[string]*fileState, error) {
	files, err := d.list(ctx, kindQuery(c.FilesFolderID, "file"))
	if err != nil {
		return nil, err
	}
	known := map[string]*fileState{}
	for _, f := range files {
		p := f.AppProperties[propPath]
		if p == "" || known[p] != nil {
			continue
		}
		state := fileState{DriveFileID: f.ID, Size: f.size(), Version: f.AppProperties[propVersion]}
		if err := s.saveFile(ctx, c.UserID, p, state); err != nil {
			return nil, err
		}
		known[p] = &state
	}
	return known, nil
}
