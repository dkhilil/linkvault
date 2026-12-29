package chat

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dkhilil/linkvault/apps/server/internal/links"
	"github.com/dkhilil/linkvault/apps/server/internal/storage"
)

const (
	// fileTake is how many links get suggestions at once.
	fileTake = 10
	// fileWithin is how new a link must be to be filed automatically. Older
	// links found in Unorganized (there before suggestions existed, or moved
	// back by hand) only get suggestions.
	fileWithin = 24 * time.Hour
)

// Suggestion statuses (LinkSuggestion.status).
const (
	statusSuggested = "suggested"
	statusFiled     = "filed"
	statusUndone    = "undone"
	statusApplied   = "applied"
)

// Filer makes a suggestion for each link in a top-level Unorganized
// collection once the indexer has its passages, and files a new link (saved
// in the last day, not imported) at once when its suggestion is clear: into
// the first collection, with the suggested tags the nearest links also
// carry.
type Filer struct {
	Pool     *pgxpool.Pool
	Provider *Provider
	Storage  storage.Storage
	// Move is AUTO_FILE (on unless "false"): file clear suggestions.
	Move bool
	Now  func() time.Time
}

// Run makes suggestions until ctx is cancelled, pausing like the Indexer.
func (f *Filer) Run(ctx context.Context) {
	slog.Info("starting link suggestions", "model", f.Provider.Model(ctx), "file automatically", f.Move)
	for {
		n, err := f.fileBatch(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("could not suggest collections for links", "error", err)
		}
		if err == nil && n == fileTake && ctx.Err() == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(f.Provider.Settings.Interval):
		}
	}
}

type waiting struct {
	ID, CollectionID, OwnerID int
	New                       bool
	Text                      linkText
}

// fileBatch suggests (and files) up to fileTake links, newest first; n is
// how many were looked at.
func (f *Filer) fileBatch(ctx context.Context) (n int, err error) {
	now := f.Now().UTC().Truncate(time.Millisecond)
	rows, err := f.Pool.Query(ctx, `
		SELECT l.id, c.id, c."ownerId", l."importDate" IS NULL AND l."createdAt" > $1,
			l.name, COALESCE(l.url, ''), l.description, COALESCE(l."metaDescription", ''), COALESCE(l."textContent", '')
		FROM "Link" l
		JOIN "Collection" c ON c.id = l."collectionId"
		JOIN "LinkPassageSource" s ON s."linkId" = l.id
		LEFT JOIN "LinkSuggestion" g ON g."linkId" = l.id
		WHERE c.name = 'Unorganized' AND c."parentId" IS NULL AND g."linkId" IS NULL
		ORDER BY l.id DESC
		LIMIT $2`, now.Add(-fileWithin), fileTake)
	if err != nil {
		return 0, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (waiting, error) {
		var w waiting
		t := &w.Text
		err := row.Scan(&w.ID, &w.CollectionID, &w.OwnerID, &w.New, &t.Name, &t.URL, &t.Description, &t.MetaDescription, &t.Text)
		return w, err
	})
	if err != nil {
		return 0, err
	}
	for _, w := range list {
		if err := f.file(ctx, now, w); err != nil {
			return 0, err
		}
	}
	return len(list), nil
}

func (f *Filer) file(ctx context.Context, now time.Time, w waiting) error {
	s, err := suggest(ctx, f.Pool, f.Provider, w.OwnerID, w.ID, 0, w.Text)
	if err != nil {
		return err
	}
	status := statusSuggested
	var from *int
	var added []int
	if len(s.Collections) > 0 {
		slog.Info("suggested a collection", "link", w.ID, "first", s.Collections[0].Path, "clear", s.Clear,
			"model picked", s.modelPick, "model sure", s.modelSure, "nearest agree", s.nearestAgree)
	}
	if f.Move && w.New && s.Clear {
		var sure []int
		for _, t := range s.Tags {
			if t.Sure {
				sure = append(sure, t.ID)
			}
		}
		added, err = links.Move(ctx, f.Pool, f.Storage, now, w.ID, w.CollectionID, s.Collections[0].ID, sure, nil)
		switch {
		case errors.Is(err, links.ErrMoved):
			// Moved or deleted meanwhile; the suggestion is still recorded.
		case err != nil:
			return err
		default:
			status, from = statusFiled, &w.CollectionID
			slog.Info("filed a link automatically", "link", w.ID, "collection", s.Collections[0].Path, "tags", len(added))
		}
	}
	_, err = f.Pool.Exec(ctx, `
		INSERT INTO "LinkSuggestion" ("linkId", "collectionIds", "tagIds", status, "filedFromId", "addedTagIds", model, "createdAt", "updatedAt")
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $8 WHERE EXISTS (SELECT 1 FROM "Link" WHERE id = $1)
		ON CONFLICT ("linkId") DO NOTHING`,
		w.ID, collectionIDs(s), tagIDs(s), status, from, nonNil(added), f.Provider.Model(ctx), now)
	return err
}

func collectionIDs(s Suggestion) []int {
	ids := make([]int, len(s.Collections))
	for i, c := range s.Collections {
		ids[i] = c.ID
	}
	return ids
}

func tagIDs(s Suggestion) []int {
	ids := make([]int, len(s.Tags))
	for i, t := range s.Tags {
		ids[i] = t.ID
	}
	return ids
}

// nonNil keeps a list an empty array rather than NULL in a column, or null
// in JSON.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
