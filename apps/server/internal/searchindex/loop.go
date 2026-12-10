package searchindex

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
)

// Settings are the environment variables indexing reads; a value that isn't
// a positive number takes the default.
type Settings struct {
	// TakeCount is INDEX_TAKE_COUNT (200): links indexed at once.
	TakeCount int
	// Interval is ARCHIVE_SCRIPT_INTERVAL seconds (10), the wait once the
	// links are all indexed.
	Interval time.Duration
}

// LoadSettings reads the settings with getenv (os.Getenv outside tests).
func LoadSettings(getenv func(string) string) Settings {
	positive := func(key string, fallback float64) float64 {
		if n := js.Number(getenv(key)); n > 0 && !math.IsInf(n, 1) {
			return n
		}
		return fallback
	}
	return Settings{
		TakeCount: int(positive("INDEX_TAKE_COUNT", 200)),
		Interval:  time.Duration(positive("ARCHIVE_SCRIPT_INTERVAL", 10) * float64(time.Second)),
	}
}

// notIndexed matches links without a search vector, or with one built by
// an older link_search_vector() (the API also resets "indexVersion" to
// NULL when a link's searchable data changes).
var notIndexed = `"indexVersion" IS DISTINCT FROM ` + strconv.Itoa(Version)

// Run is the background indexing: it keeps the search vector of every link
// current, newest links first, until
// ctx is cancelled. While full batches show there are more links waiting,
// it doesn't pause between them.
func Run(ctx context.Context, q api.Querier, s Settings) {
	slog.Info("starting link indexing")
	for {
		n, err := indexBatch(ctx, q, s.TakeCount)
		if err != nil && ctx.Err() == nil {
			slog.Error("could not index links", "error", err)
		}
		if err == nil && n == s.TakeCount {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.Interval):
		}
	}
}

// indexBatch indexes up to take of the newest links not indexed; n is how
// many there were.
func indexBatch(ctx context.Context, q api.Querier, take int) (n int, err error) {
	rows, err := q.Query(ctx, `SELECT id FROM "Link" WHERE `+notIndexed+` ORDER BY id DESC LIMIT $1`, take)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	if err := indexLinks(ctx, q, ids); err != nil {
		return 0, err
	}
	if len(ids) == 1 {
		slog.Info("indexed 1 link")
	} else {
		slog.Info("indexed " + strconv.Itoa(len(ids)) + " links")
	}
	return len(ids), nil
}

// setSearchVector indexes links, with or without their page text. Indexing
// doesn't change the link, so "updatedAt" stays.
func setSearchVector(ctx context.Context, q api.Querier, ids []int, withText bool) error {
	_, err := q.Exec(ctx, `UPDATE "Link" SET "searchVector" = link_search_vector(id, $2), "indexVersion" = $3 WHERE id = ANY($1)`,
		ids, withText, Version)
	return err
}

// rejected tells the database refusing the statement apart from it not
// being reachable.
func rejected(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr)
}

// indexLinks indexes links. One link's vector failing to build (too large
// for a tsvector) fails the whole batch, so the batch is retried link by
// link: a link that fails with its page text is indexed without it, and one
// that fails even then is marked indexed without a vector, so it doesn't
// come back in every batch.
func indexLinks(ctx context.Context, q api.Querier, ids []int) error {
	err := setSearchVector(ctx, q, ids, true)
	if err == nil || !rejected(err) {
		return err
	}
	for _, id := range ids {
		err := setSearchVector(ctx, q, []int{id}, true)
		if err == nil {
			continue
		}
		if !rejected(err) {
			return err
		}
		slog.Error("indexing a link without its page text", "linkId", id, "error", err)

		err = setSearchVector(ctx, q, []int{id}, false)
		if err == nil {
			continue
		}
		if !rejected(err) {
			return err
		}
		slog.Error("a link can't be indexed, leaving it out of search", "linkId", id, "error", err)

		if _, err := q.Exec(ctx, `UPDATE "Link" SET "searchVector" = NULL, "indexVersion" = $2 WHERE id = $1`, id, Version); err != nil {
			return err
		}
	}
	return nil
}
