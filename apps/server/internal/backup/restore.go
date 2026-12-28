package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/dkhilil/linkvault/apps/server/internal/js"
	"github.com/dkhilil/linkvault/apps/server/internal/migration"
	"github.com/dkhilil/linkvault/apps/server/internal/searchindex"
)

// Restoring reads a backup file and the mirrored files from the user's
// Drive through the connection the user made on this server. The backup
// file is imported like an upload of it to the migration route (new ids,
// tags by name, pins by URL, chats pointing at the new rows); then the
// collections get back their nesting, icons and visibility, the links their
// type, icon, color and preserved files, copied to the paths of the new ids.
//
// Only an account without links, collections or chats is restored into, so a
// restore never doubles anything: a restore that stopped partway is run
// again after deleting what it added (or the account).

// RestoreOptions are the restore command's flags.
type RestoreOptions struct {
	User   string // username, or user id
	Export string // a backup file's name, or "latest"
	DryRun bool   // report what would be restored, change nothing
}

type exportedLink struct {
	ID            int      `json:"id"`
	CollectionID  int      `json:"collectionId"`
	Type          string   `json:"type"`
	Icon          *string  `json:"icon"`
	IconWeight    *string  `json:"iconWeight"`
	Color         *string  `json:"color"`
	LastPreserved *js.Time `json:"lastPreserved"`
	Tags          []struct {
		Name string `json:"name"`
	} `json:"tags"`
}

type exportedCollection struct {
	ID         int            `json:"id"`
	ParentID   *int           `json:"parentId"`
	Icon       *string        `json:"icon"`
	IconWeight *string        `json:"iconWeight"`
	IsPublic   bool           `json:"isPublic"`
	Links      []exportedLink `json:"links"`
}

type exportedBackup struct {
	CollectionOrder []int                `json:"collectionOrder"`
	Collections     []exportedCollection `json:"collections"`
	PinnedLinks     []struct {
		ID int `json:"id"`
	} `json:"pinnedLinks"`
	Chats []struct{} `json:"chats"`
}

// linkFormat is a preserved format: its Link column and where its file is.
type linkFormat struct {
	column string
	paths  func(collectionID, linkID int) []string
}

var linkFormats = []linkFormat{
	{"pdf", func(c, l int) []string { return []string{fmt.Sprintf("archives/%d/%d.pdf", c, l)} }},
	{"image", func(c, l int) []string {
		return []string{fmt.Sprintf("archives/%d/%d.png", c, l), fmt.Sprintf("archives/%d/%d.jpeg", c, l), fmt.Sprintf("archives/%d/%d.jpg", c, l)}
	}},
	{"monolith", func(c, l int) []string { return []string{fmt.Sprintf("archives/%d/%d.html", c, l)} }},
	{"readable", func(c, l int) []string { return []string{fmt.Sprintf("archives/%d/%d_readability.json", c, l)} }},
	{"preview", func(c, l int) []string { return []string{fmt.Sprintf("archives/preview/%d/%d.jpeg", c, l)} }},
}

// unavailable is the worker's mark of a format it tried and couldn't make.
const unavailable = "unavailable"

// Restore restores a backup into the user's account, reporting to out.
func (s *Service) Restore(ctx context.Context, opts RestoreOptions, out io.Writer) error {
	if !s.cfg.Enabled() {
		return errors.New("GOOGLE_DRIVE_CLIENT_ID and GOOGLE_DRIVE_CLIENT_SECRET are not set")
	}
	userID, username, err := s.findUser(ctx, opts.User)
	if err != nil {
		return err
	}
	c, err := s.loadConnection(ctx, userID)
	if err != nil {
		return err
	}
	switch {
	case c == nil:
		return fmt.Errorf("%s hasn't connected Google Drive on this server: sign in as %[1]s and connect it in Settings > Backup first", username)
	case !c.connected():
		return fmt.Errorf("Google refused the Drive access of %s: connect Google Drive again in Settings > Backup", username)
	}
	d, err := s.drive(ctx, c)
	if err != nil {
		return err
	}

	exports, err := d.exports(ctx, c.FolderID)
	if err != nil {
		return driveFailure(err)
	}
	export, err := pickExport(exports, opts.Export)
	if err != nil {
		return err
	}
	data, err := readAll(ctx, d, export.ID)
	if err != nil {
		return driveFailure(err)
	}
	var backup exportedBackup
	if err := json.Unmarshal(data, &backup); err != nil {
		return fmt.Errorf("%s is not a LinkVault backup file: %w", export.Name, err)
	}
	mirrored, err := d.list(ctx, kindQuery(c.FilesFolderID, "file"))
	if err != nil {
		return driveFailure(err)
	}
	files := map[string]driveFile{}
	var avatar *driveFile
	for _, f := range mirrored {
		p := f.AppProperties[propPath]
		if _, seen := files[p]; p == "" || seen {
			continue
		}
		files[p] = f
		if strings.HasPrefix(p, "uploads/avatar/") {
			avatar = &f
		}
	}

	// The plan.
	var links, linkFiles int
	var bytes int64
	tags := map[string]bool{}
	for _, col := range backup.Collections {
		for _, l := range col.Links {
			links++
			for _, t := range l.Tags {
				tags[strings.TrimSpace(t.Name)] = true
			}
			for _, format := range linkFormats {
				if f, ok := firstFile(files, format.paths(l.CollectionID, l.ID)); ok {
					linkFiles++
					bytes += f.size()
				}
			}
		}
	}
	fmt.Fprintf(out, "Backup %s from the Google Drive of %s, for %s (user %d):\n", export.Name, c.Email, username, userID)
	fmt.Fprintf(out, "  %d collections, %d links, %d tags, %d pinned links, %d chats\n", len(backup.Collections), links, len(tags),
		len(backup.PinnedLinks), len(backup.Chats))
	fmt.Fprintf(out, "  %d preserved files (%d bytes)", linkFiles, bytes)
	if avatar != nil {
		fmt.Fprint(out, " and an avatar")
	}
	fmt.Fprintln(out)

	var haveLinks, haveCollections, haveChats int
	if err := s.deps.Pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId" WHERE c."ownerId" = $1 OR l."createdById" = $1),
		(SELECT count(*) FROM "Collection" WHERE "ownerId" = $1),
		(SELECT count(*) FROM "ChatThread" WHERE "userId" = $1)`, userID).Scan(&haveLinks, &haveCollections, &haveChats); err != nil {
		return err
	}
	if haveLinks > 0 || haveCollections > 0 || haveChats > 0 {
		return fmt.Errorf("%s already has %d links, %d collections and %d chats; a backup is only restored into an account without any (delete them, or restore into a new account)",
			username, haveLinks, haveCollections, haveChats)
	}
	if opts.DryRun {
		fmt.Fprintln(out, "Dry run: nothing was changed.")
		return nil
	}

	importer := &migration.Handler{Deps: s.deps, Settings: migration.LoadSettings(os.Getenv)}
	ids, err := importer.ImportBackup(ctx, userID, data)
	if err != nil {
		return fmt.Errorf("the import stopped after adding %d of %d links: %w (delete what it added before restoring again)", len(ids.Links), links, err)
	}
	if err := s.restoreCollections(ctx, userID, &backup, ids); err != nil {
		return err
	}

	restored := 0
	for _, col := range backup.Collections {
		for _, l := range col.Links {
			newID, ok := ids.Links[l.ID]
			if !ok {
				continue
			}
			n, err := s.restoreLink(ctx, d, files, l, newID, ids.Collections[l.CollectionID])
			if err != nil {
				return fmt.Errorf("restoring the files of link %d: %w", newID, err)
			}
			restored += n
		}
	}
	if avatar != nil {
		if err := s.restoreAvatar(ctx, d, userID, avatar.ID); err != nil {
			return fmt.Errorf("restoring the avatar: %w", err)
		}
	}
	fmt.Fprintf(out, "Restored %d collections, %d of %d links, %d preserved files", len(ids.Collections), len(ids.Links), links, restored)
	if avatar != nil {
		fmt.Fprint(out, " and the avatar")
	}
	fmt.Fprintln(out, ".")
	return nil
}

// driveFailure explains a refused token to whoever runs the command.
func driveFailure(err error) error {
	if errors.Is(err, errRevoked) {
		return errors.New("Google refused the stored Drive access: connect Google Drive again in Settings > Backup")
	}
	return err
}

func (s *Service) findUser(ctx context.Context, user string) (int, string, error) {
	var id int
	var username *string
	query := `SELECT id, username FROM "User" WHERE username = $1`
	var arg any = user
	if n, err := strconv.Atoi(user); err == nil {
		query, arg = `SELECT id, username FROM "User" WHERE id = $1`, n
	}
	err := s.deps.Pool.QueryRow(ctx, query, arg).Scan(&id, &username)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", fmt.Errorf("no user %q", user)
	}
	if err != nil {
		return 0, "", err
	}
	name := "user " + strconv.Itoa(id)
	if username != nil {
		name = *username
	}
	return id, name, nil
}

// pickExport is the backup file named name, or the newest for "latest" or "".
func pickExport(exports []driveFile, name string) (driveFile, error) {
	if len(exports) == 0 {
		return driveFile{}, errors.New("the backup folder on Google Drive has no backup files")
	}
	if name == "" || name == "latest" {
		return exports[0], nil
	}
	for _, f := range exports {
		if f.Name == name {
			return f, nil
		}
	}
	names := make([]string, len(exports))
	for i, f := range exports {
		names[i] = f.Name
	}
	return driveFile{}, fmt.Errorf("no backup file %q; there are:\n  %s", name, strings.Join(names, "\n  "))
}

func firstFile(files map[string]driveFile, paths []string) (driveFile, bool) {
	for _, p := range paths {
		if f, ok := files[p]; ok {
			return f, true
		}
	}
	return driveFile{}, false
}

func readAll(ctx context.Context, d *drive, id string) ([]byte, error) {
	body, err := d.download(ctx, id)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return io.ReadAll(body)
}

// restoreCollections gives the new collections what the importer leaves
// out: nesting, icon, visibility, and the user's order of them.
func (s *Service) restoreCollections(ctx context.Context, userID int, backup *exportedBackup, ids *migration.ImportedIDs) error {
	now := s.now()
	return pgx.BeginFunc(ctx, s.deps.Pool, func(tx pgx.Tx) error {
		for _, col := range backup.Collections {
			id, ok := ids.Collections[col.ID]
			if !ok {
				continue
			}
			var parent *int
			if col.ParentID != nil {
				if p, ok := ids.Collections[*col.ParentID]; ok {
					parent = &p
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE "Collection" SET "parentId" = $2, icon = $3, "iconWeight" = $4,
				"isPublic" = $5, "updatedAt" = $6 WHERE id = $1 AND "ownerId" = $7`,
				id, parent, col.Icon, col.IconWeight, col.IsPublic, now, userID); err != nil {
				return err
			}
		}
		order := []int{}
		for _, old := range backup.CollectionOrder {
			if id, ok := ids.Collections[old]; ok {
				order = append(order, id)
			}
		}
		_, err := tx.Exec(ctx, `UPDATE "User" SET "collectionOrder" = $2, "updatedAt" = $3 WHERE id = $1`, userID, order, now)
		return err
	})
}

// restoreLink copies a link's preserved files to its new paths and sets
// its columns; it returns how many files it copied.
func (s *Service) restoreLink(ctx context.Context, d *drive, files map[string]driveFile, l exportedLink, linkID, collectionID int) (int, error) {
	columns := map[string]*string{}
	var textContent *string
	copied := 0
	for _, format := range linkFormats {
		src, ok := firstFile(files, format.paths(l.CollectionID, l.ID))
		if !ok {
			if l.LastPreserved != nil {
				// Preserved, but without this format.
				v := unavailable
				columns[format.column] = &v
			}
			continue
		}
		oldPaths, newPaths := format.paths(l.CollectionID, l.ID), format.paths(collectionID, linkID)
		dst := newPaths[0]
		for i, p := range oldPaths {
			if p == src.AppProperties[propPath] {
				dst = newPaths[i]
			}
		}
		data, err := readAll(ctx, d, src.ID)
		if err != nil {
			return copied, driveFailure(err)
		}
		if err := s.deps.Storage.Write(ctx, dst, data); err != nil {
			return copied, err
		}
		copied++
		columns[format.column] = &dst
		if format.column == "readable" {
			var article struct {
				TextContent *string `json:"textContent"`
			}
			if json.Unmarshal(data, &article) == nil {
				textContent = article.TextContent
			}
		}
	}
	linkType := l.Type
	if linkType == "" {
		linkType = "url"
	}
	return copied, pgx.BeginFunc(ctx, s.deps.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE "Link" SET type = $2, icon = $3, "iconWeight" = $4, color = $5, pdf = $6,
			image = $7, monolith = $8, readable = $9, preview = $10, "lastPreserved" = $11,
			"textContent" = coalesce($12, "textContent"), "updatedAt" = $13 WHERE id = $1`,
			linkID, linkType, l.Icon, l.IconWeight, l.Color, columns["pdf"], columns["image"], columns["monolith"],
			columns["readable"], columns["preview"], l.LastPreserved, textContent, s.now()); err != nil {
			return err
		}
		return searchindex.Refresh(ctx, tx, []int{linkID})
	})
}

func (s *Service) restoreAvatar(ctx context.Context, d *drive, userID int, fileID string) error {
	data, err := readAll(ctx, d, fileID)
	if err != nil {
		return driveFailure(err)
	}
	p := avatarPath(userID)
	if err := s.deps.Storage.Write(ctx, p, data); err != nil {
		return err
	}
	_, err = s.deps.Pool.Exec(ctx, `UPDATE "User" SET image = $2, "updatedAt" = $3 WHERE id = $1`, userID, p, s.now())
	return err
}
