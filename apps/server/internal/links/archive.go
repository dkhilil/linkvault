package links

import (
	"errors"
	"math"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// preserveAgain is PUT /api/v1/links/{id}/archive: the link's preserved
// files are deleted and it is queued for the worker to preserve again.
func (h *Handler) preserveAgain(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	ctx := r.Context()

	linkID := pathID(r)
	if math.IsNaN(linkID) {
		httpx.ServerError(w, r, errOutOfRange)
		return
	}
	var id, collectionID int
	var url *string
	found := false
	if n, ok, err := prismaID(linkID); err != nil {
		httpx.ServerError(w, r, err)
		return
	} else if ok {
		err := h.Pool.QueryRow(ctx, `SELECT id, "collectionId", url FROM "Link" WHERE id = $1`, n).Scan(&id, &collectionID, &url)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			httpx.ServerError(w, r, err)
			return
		}
		found = err == nil
	}
	if !found {
		httpx.Response(w, http.StatusNotFound, "Link not found.")
		return
	}

	access, err := api.CollectionPermission(ctx, h.Pool, user.ID, collectionID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if access == nil || !access.CanUpdate(user.ID) {
		httpx.Response(w, http.StatusUnauthorized, "Permission denied.")
		return
	}
	if h.DemoBlocked(w) {
		return
	}
	if url == nil || *url == "" || !validate.CanParseURL(*url) {
		httpx.Response(w, http.StatusOK, "Invalid URL.")
		return
	}

	_, err = h.Pool.Exec(ctx, `UPDATE "Link" SET image = NULL, pdf = NULL, readable = NULL, monolith = NULL, preview = NULL,
		"lastPreserved" = NULL, "indexVersion" = NULL, "clientSide" = false, "updatedAt" = $2 WHERE id = $1`, id, h.now())
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if err := storage.RemoveLinkFiles(ctx, h.Storage, id, collectionID); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, "Link is being archived.")
}

// deletePreservations is DELETE /api/v1/links/archive: the preserved files
// of the links the user may delete go, and the links are queued to be
// preserved again.
//
// Without linkIds the Next.js route never answered; here that is the same
// "Permission denied." as a list of links none of which may be changed.
func (h *Handler) deletePreservations(w http.ResponseWriter, r *http.Request) {
	b, ok := httpx.ReadBody(w, r)
	if !ok {
		return
	}
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	parsed, problem := validate.Parse(linkArchiveActionSchema, b)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	ctx := r.Context()

	list, _ := parsed.(map[string]any)["linkIds"].([]any)
	ids := []int{}
	for _, v := range list {
		id, ok, err := prismaID(v.(float64))
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		if ok {
			ids = append(ids, id)
		}
	}

	type authorized struct{ id, collectionID int }
	rows, err := h.Pool.Query(ctx, `SELECT l.id, l."collectionId" FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId"
		WHERE l.id = ANY($1) AND l.url IS NOT NULL AND (c."ownerId" = $2 OR EXISTS (
			SELECT 1 FROM "UsersAndCollections" m WHERE m."collectionId" = c.id AND m."userId" = $2 AND m."canDelete"))
		ORDER BY l.id`, ids, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (authorized, error) {
		var a authorized
		err := row.Scan(&a.id, &a.collectionID)
		return a, err
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if len(links) == 0 {
		httpx.Response(w, http.StatusUnauthorized, "Permission denied.")
		return
	}

	// The Next.js route answered first and did this afterwards.
	for _, l := range links {
		if err := storage.RemoveLinkFiles(ctx, h.Storage, l.id, l.collectionID); err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		_, err := h.Pool.Exec(ctx, `UPDATE "Link" SET image = NULL, pdf = NULL, readable = NULL, monolith = NULL, preview = NULL,
			"lastPreserved" = NULL, "indexVersion" = NULL, "updatedAt" = $2 WHERE id = $1`, l.id, h.now())
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
	}
	httpx.Response(w, http.StatusOK, "Success.")
}
