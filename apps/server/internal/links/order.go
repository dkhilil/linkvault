package links

import (
	"context"
	"errors"
	"math"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/models"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// order is updateLinkOrder: it moves one link within its own collection.
//
// A collection is read highest "collectionOrder" first, and beforeId names
// the link the moved one should end up directly below. The moved link takes
// the midpoint between that link's order and the order of whatever sits
// below it, so only the moved row is written. No beforeId means the top.
func (h *Handler) order(w http.ResponseWriter, r *http.Request) {
	b, ok := httpx.ReadBody(w, r)
	if !ok {
		return
	}
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	parsed, problem := validate.Parse(updateLinkOrderSchema, b)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	linkID := pathID(r)
	before, hasBefore := parsed.(map[string]any)["beforeId"].(float64)
	if hasBefore && before == linkID {
		httpx.Response(w, http.StatusBadRequest, "A link can't be ordered against itself.")
		return
	}
	ctx := r.Context()

	// Prisma refused NaN here, unlike in getPermission.
	if math.IsNaN(linkID) {
		httpx.ServerError(w, r, errOutOfRange)
		return
	}
	moved, err := linkCollection(ctx, h.Pool, linkID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if moved == 0 {
		httpx.Response(w, http.StatusNotFound, "Link not found.")
		return
	}
	id := int(linkID)

	// Both links live in the same collection, so one check covers the pair.
	access, err := api.CollectionPermission(ctx, h.Pool, user.ID, moved)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if access == nil || !access.CanUpdate(user.ID) {
		httpx.Response(w, http.StatusUnauthorized, "Collection is not accessible.")
		return
	}

	var newOrder float64
	placed := false
	// Two passes at most: when the gap has been halved so often that no
	// double is left between the neighbours, the collection is spread back
	// out and the midpoint worked out again.
	for range 2 {
		if !hasBefore {
			var top float64
			err := h.Pool.QueryRow(ctx, `SELECT "collectionOrder" FROM "Link" WHERE "collectionId" = $1 AND id <> $2
				ORDER BY "collectionOrder" DESC, id DESC LIMIT 1`, moved, id).Scan(&top)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				httpx.ServerError(w, r, err)
				return
			}
			newOrder, placed = top+collectionOrderStep, true
			break
		}

		var aboveID, aboveCollection int
		var aboveOrder float64
		found := false
		if n, ok, err := prismaID(before); err != nil {
			httpx.ServerError(w, r, err)
			return
		} else if ok {
			err := h.Pool.QueryRow(ctx, `SELECT id, "collectionId", "collectionOrder" FROM "Link" WHERE id = $1`, n).
				Scan(&aboveID, &aboveCollection, &aboveOrder)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				httpx.ServerError(w, r, err)
				return
			}
			found = err == nil
		}
		if !found || aboveCollection != moved {
			httpx.Response(w, http.StatusBadRequest, "Both links have to be in the same collection.")
			return
		}

		// The link directly below the one above: the other side of the gap.
		// The row comparison is what lets Postgres use the index.
		var belowOrder float64
		err := h.Pool.QueryRow(ctx, `SELECT "collectionOrder" FROM "Link"
			WHERE "collectionId" = $1 AND id <> $2 AND ("collectionOrder", id) < ($3::double precision, $4::integer)
			ORDER BY "collectionOrder" DESC, id DESC LIMIT 1`, moved, id, aboveOrder, aboveID).Scan(&belowOrder)
		if errors.Is(err, pgx.ErrNoRows) {
			// Dropped at the bottom, so there is nothing to split.
			newOrder, placed = aboveOrder-collectionOrderStep, true
			break
		}
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}

		midpoint := (aboveOrder + belowOrder) / 2
		// The Next.js app went through Prisma, which rounds a double to about
		// 16 significant figures; asking for this much room keeps every
		// order distinct there too.
		roomNeeded := math.Max(math.Abs(aboveOrder), math.Abs(belowOrder)) * 1e-15
		if midpoint-belowOrder > roomNeeded && aboveOrder-midpoint > roomNeeded {
			newOrder, placed = midpoint, true
			break
		}

		if err := seedCollectionOrder(ctx, h.Pool, moved); err != nil {
			httpx.ServerError(w, r, err)
			return
		}
	}
	if !placed {
		httpx.Response(w, http.StatusInternalServerError, "Couldn't work out where to put this link.")
		return
	}

	var link models.Link
	err = pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE "Link" SET "collectionOrder" = $2, "updatedAt" = $3 WHERE id = $1`, id, newOrder, h.now()); err != nil {
			return err
		}
		var err error
		link, err = loadLink(ctx, tx, id, true, user.ID)
		return err
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, link)
}

// linkCollection is the collection of the link, 0 when there is no such
// link (a fraction never matches one).
func linkCollection(ctx context.Context, q api.Querier, linkID float64) (int, error) {
	id, ok, err := prismaID(linkID)
	if !ok {
		return 0, err
	}
	var collectionID int
	err = q.QueryRow(ctx, `SELECT "collectionId" FROM "Link" WHERE id = $1`, id).Scan(&collectionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return collectionID, err
}

// seedCollectionOrder spreads one collection's links back out onto the step.
// It ranks by the current order, not by id, so an arranged collection keeps
// its arrangement; and it is one statement, because the column written is
// the one ranked by and a half-renumbered collection would be scrambled.
func seedCollectionOrder(ctx context.Context, q api.Querier, collectionID int) error {
	_, err := q.Exec(ctx, `UPDATE "Link" l SET "collectionOrder" = ranked.rank * $2::double precision
		FROM (SELECT id, row_number() OVER (ORDER BY "collectionOrder", id) AS rank FROM "Link" WHERE "collectionId" = $1) ranked
		WHERE l.id = ranked.id`, collectionID, collectionOrderStep)
	return err
}
