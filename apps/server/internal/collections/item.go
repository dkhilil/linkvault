package collections

import (
	"context"
	"errors"
	"math"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/models"
)

const invalidCollection = "Please choose a valid collection."

// get is getCollectionById: the collection when the user owns it or is a
// member, null otherwise.
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	// findFirst drops the fraction of an id: 12.5 finds collection 12.
	id := math.Trunc(js.Number(r.PathValue("id")))
	if !api.PrismaRange(id) {
		httpx.ServerError(w, r, errors.New("collection id is not a 32-bit integer"))
		return
	}
	ctx := r.Context()

	var c publicCollection
	err := h.Pool.QueryRow(ctx, `
		SELECT `+models.CollectionColumns+`, (SELECT count(*) FROM "Link" l WHERE l."collectionId" = c.id)
		FROM "Collection" c
		WHERE c.id = $1 AND (c."ownerId" = $2 OR EXISTS (
			SELECT 1 FROM "UsersAndCollections" m WHERE m."collectionId" = c.id AND m."userId" = $2))`,
		int(id), user.ID).Scan(append(c.Dest(), &c.Count.Links)...)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Response(w, http.StatusOK, nil)
		return
	}
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	members, err := membersOf(ctx, h.Pool, []int{c.ID}, true)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	c.Members = orEmptyMembers(members[c.ID])
	httpx.Response(w, http.StatusOK, c)
}

// validID is the controllers' first check of the route's
// Number(req.query.id): a falsy or fractional id is refused before anything
// else. An integer beyond 32 bits passes and fails later, in Prisma.
func validID(r *http.Request) (float64, bool) {
	id := js.Number(r.PathValue("id"))
	return id, id != 0 && !math.IsInf(id, 0) && id == math.Trunc(id)
}

// hasAncestor tells whether ancestor is id or above it. The walk stops where
// a parent cycle saved before moves were checked closes.
func hasAncestor(ctx context.Context, q api.Querier, id, ancestor int) (bool, error) {
	var found bool
	err := q.QueryRow(ctx, `
		WITH RECURSIVE up(id) AS (
			SELECT $1::int
			UNION
			SELECT c."parentId" FROM "Collection" c JOIN up ON c.id = up.id WHERE c."parentId" IS NOT NULL
		)
		SELECT EXISTS (SELECT 1 FROM up WHERE id = $2)`, id, ancestor).Scan(&found)
	return found, err
}

type subCollection struct{ id, ownerID int }

// descendants are the collections below id, each once, without id itself
// even when a parent cycle leads back to it.
func descendants(ctx context.Context, q api.Querier, id int) ([]subCollection, error) {
	rows, err := q.Query(ctx, `
		WITH RECURSIVE down(id) AS (
			SELECT c.id FROM "Collection" c WHERE c."parentId" = $1
			UNION
			SELECT c.id FROM "Collection" c JOIN down ON c."parentId" = down.id
		)
		SELECT c.id, c."ownerId" FROM down JOIN "Collection" c ON c.id = down.id WHERE c.id <> $1 ORDER BY c.id`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (subCollection, error) {
		var s subCollection
		err := row.Scan(&s.id, &s.ownerID)
		return s, err
	})
}
