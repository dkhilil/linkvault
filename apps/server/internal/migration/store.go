package migration

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/links"
	"github.com/hankeybannister/linkvault/apps/server/internal/searchindex"
)

// collectionOrderStep is the gap between the collectionOrder of neighbouring
// links, leaving room to place links between them.
const collectionOrderStep = 65536

// Each collection and link is written on its own, never in a transaction
// held across the import: a link that can't be saved doesn't undo the ones
// before it, a large import isn't cut off by a transaction timeout or a
// database that ends idle transactions, and a database allowing a single
// connection can still import.

func (h *Handler) now() time.Time { return h.Now().UTC().Truncate(time.Millisecond) }

// passedLimit reports whether adding imports (a count, or whatever the file
// made of it) takes the user past MAX_LINKS_PER_USER.
func (h *Handler) passedLimit(ctx context.Context, userID int, imports any) (bool, error) {
	var count int
	if err := h.Pool.QueryRow(ctx, `SELECT count(*) FROM "Link" WHERE "createdById" = $1`, userID).Scan(&count); err != nil {
		return false, err
	}
	return h.Settings.MaxLinksPerUser-toNumber(add(imports, float64(count))) < 0, nil
}

// newCollection is a collection to create; nil fields take the column
// default.
type newCollection struct {
	name        string
	description *string
	color       *string
	parentID    int
}

func (h *Handler) createCollection(ctx context.Context, userID int, c newCollection) (int, error) {
	now := h.now()
	columns := []string{"name", `"ownerId"`, `"createdById"`, `"createdAt"`, `"updatedAt"`}
	args := []any{c.name, userID, userID, now, now}
	if c.description != nil {
		columns, args = append(columns, "description"), append(args, *c.description)
	}
	if c.color != nil {
		columns, args = append(columns, "color"), append(args, *c.color)
	}
	if c.parentID != 0 {
		columns, args = append(columns, `"parentId"`), append(args, c.parentID)
	}
	var id int
	if err := h.Pool.QueryRow(ctx, `INSERT INTO "Collection" (`+strings.Join(columns, ", ")+`) VALUES (`+placeholders(len(args))+`) RETURNING id`,
		args...).Scan(&id); err != nil {
		return 0, err
	}
	// The controllers didn't wait for the folder, nor fail without it.
	if err := h.Storage.CreateFolder(ctx, "archives/"+strconv.Itoa(id)); err != nil {
		slog.Error("could not create the collection's folder", "collectionId", id, "error", err)
	}
	return id, nil
}

// newLink is a link to create; nil fields take the column default.
type newLink struct {
	collectionID int
	// order is the link's collectionOrder; 0 puts it on top of the links
	// already in the collection.
	order       float64
	url         *string
	name        *string
	description *string
	textContent *string
	image       *string
	importDate  *time.Time
	tags        []string
	pinned      bool
}

// createLink adds a link with its tags (connected or created by name) and,
// so it can be found right away, its search vector.
func (h *Handler) createLink(ctx context.Context, userID int, l newLink) (int, error) {
	var id int
	err := pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		now := h.now()
		order := l.order
		if order == 0 {
			var err error
			if order, err = links.NextCollectionOrder(ctx, tx, l.collectionID); err != nil {
				return err
			}
		}
		columns := []string{"url", `"collectionId"`, `"collectionOrder"`, `"createdById"`, `"importDate"`, `"createdAt"`, `"updatedAt"`}
		args := []any{l.url, l.collectionID, order, userID, l.importDate, now, now}
		for _, field := range []struct {
			column string
			value  *string
		}{{"name", l.name}, {"description", l.description}, {`"textContent"`, l.textContent}, {"image", l.image}} {
			if field.value != nil {
				columns, args = append(columns, field.column), append(args, *field.value)
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO "Link" (`+strings.Join(columns, ", ")+`) VALUES (`+placeholders(len(args))+`) RETURNING id`,
			args...).Scan(&id); err != nil {
			return err
		}
		if err := links.ConnectTags(ctx, tx, now, id, userID, l.tags); err != nil {
			return err
		}
		if l.pinned {
			if _, err := tx.Exec(ctx, `INSERT INTO "_PinnedLinks" ("A", "B") VALUES ($1, $2)`, id, userID); err != nil {
				return err
			}
		}
		return searchindex.Refresh(ctx, tx, []int{id})
	})
	return id, err
}

// pin pins a link created before, as prisma.link.update did.
func (h *Handler) pin(ctx context.Context, userID, linkID int) error {
	return pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE "Link" SET "updatedAt" = $2 WHERE id = $1`, linkID, h.now()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO "_PinnedLinks" ("A", "B") VALUES ($1, $2) ON CONFLICT DO NOTHING`, linkID, userID)
		return err
	})
}

func placeholders(n int) string {
	p := make([]string, n)
	for i := range p {
		p[i] = "$" + strconv.Itoa(i+1)
	}
	return strings.Join(p, ", ")
}

// errUnstorableDate is Prisma refusing a date that isn't valid or outside
// the years 0 to 9999.
var errUnstorableDate = errors.New("Invalid value for argument `importDate`: the date can't be stored")

// importDate is a date an importer passed to Prisma.
func importDate(ms float64) (*time.Time, error) {
	if !storable(ms) {
		return nil, errUnstorableDate
	}
	t := msTime(ms)
	return &t, nil
}

// oldestFirst is apps/web/lib/api/oldestFirst.ts: the items ordered by the
// date each is imported with, so their ids follow their dates. An undated
// item (dated false) shows the moment it's imported; one whose date can't
// be stored (NaN, or outside the years 0 to 9999) goes last, where it stops
// the import. Items with the same date keep the file's order.
func oldestFirst[T any](items []T, now time.Time, dateOf func(T) (ms float64, dated bool, err error)) ([]T, error) {
	importedAt := float64(now.UnixMilli())
	type keyed struct {
		item T
		time float64
	}
	sorted := make([]keyed, len(items))
	for i, item := range items {
		ms, dated, err := dateOf(item)
		if err != nil {
			return nil, err
		}
		switch {
		case !dated:
			ms = importedAt
		case !storable(ms):
			ms = math.MaxInt64
		}
		sorted[i] = keyed{item, ms}
	}
	sort.SliceStable(sorted, func(a, b int) bool { return sorted[a].time < sorted[b].time })
	out := make([]T, len(items))
	for i, k := range sorted {
		out[i] = k.item
	}
	return out, nil
}
