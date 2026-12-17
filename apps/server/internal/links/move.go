package links

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dkhilil/linkvault/apps/server/internal/searchindex"
	"github.com/dkhilil/linkvault/apps/server/internal/storage"
)

// ErrMoved is Move finding the link elsewhere than expected (moved or
// deleted meanwhile); nothing was changed.
var ErrMoved = errors.New("the link is no longer in that collection")

// Move puts a link that is in collection from into collection to, at its
// top, adding and removing the given tags (ids), the way a move through
// PUT /api/v1/links/{id} does: the search vector is refreshed and the
// preserved files follow. It returns the tags it added that the link didn't
// have. Callers check that the user owns both collections and the tags.
func Move(ctx context.Context, pool *pgxpool.Pool, files storage.Storage, now time.Time, linkID, from, to int, addTags, removeTags []int) (added []int, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var current int
		err := tx.QueryRow(ctx, `SELECT "collectionId" FROM "Link" WHERE id = $1 FOR UPDATE`, linkID).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && current != from {
			return ErrMoved
		}
		if err != nil {
			return err
		}
		if from == to {
			_, err = tx.Exec(ctx, `UPDATE "Link" SET "updatedAt" = $2 WHERE id = $1`, linkID, now)
		} else {
			var order float64
			if order, err = nextCollectionOrder(ctx, tx, to); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE "Link" SET "collectionId" = $2, "collectionOrder" = $3, "updatedAt" = $4 WHERE id = $1`,
				linkID, to, order, now)
		}
		if err != nil {
			return err
		}
		if len(removeTags) > 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM "_LinkToTag" WHERE "A" = $1 AND "B" = ANY($2)`, linkID, removeTags); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `INSERT INTO "_LinkToTag" ("A", "B") SELECT $1, unnest($2::int[])
			ON CONFLICT DO NOTHING RETURNING "B"`, linkID, addTags)
		if err != nil {
			return err
		}
		if added, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
			return err
		}
		return searchindex.Refresh(ctx, tx, []int{linkID})
	})
	if err != nil {
		return nil, err
	}
	if from != to {
		if err := storage.MoveLinkFiles(ctx, files, linkID, from, to); err != nil {
			return added, err
		}
	}
	return added, nil
}
