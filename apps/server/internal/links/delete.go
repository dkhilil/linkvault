package links

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/models"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// delete is deleteLinkById, for the collection's owner or a member who may
// delete. The answer is the deleted row, without relations.
func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	linkID := pathID(r)
	if linkID == 0 || math.IsNaN(linkID) {
		httpx.Response(w, http.StatusUnauthorized, "Please choose a valid link.")
		return
	}
	ctx := r.Context()
	access, err := linkAccess(ctx, h.Pool, linkID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if access == nil || !access.CanDelete(user.ID) {
		httpx.Response(w, http.StatusUnauthorized, "Collection is not accessible.")
		return
	}

	id := int(linkID)
	var deleted models.Link
	err = pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		links, err := models.LoadLinks(ctx, tx, models.LinkQuery{Where: "l.id = $1", Args: []any{id}, WithText: true})
		if err != nil {
			return err
		}
		if len(links) == 0 {
			return pgx.ErrNoRows // Prisma's delete of a missing row failed
		}
		deleted = links[0]
		_, err = tx.Exec(ctx, `DELETE FROM "Link" WHERE id = $1`, id)
		return err
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	removeFiles(ctx, h.Storage, id, access.ID)
	httpx.Response(w, http.StatusOK, scalars{Link: deleted})
}

// removeFiles deletes a deleted link's preserved files. The controllers
// didn't wait for it, so a failure doesn't fail the request.
func removeFiles(ctx context.Context, s storage.Storage, linkID, collectionID int) {
	if err := storage.RemoveLinkFiles(ctx, s, linkID, collectionID); err != nil {
		slog.Error("could not remove a link's files", "linkId", linkID, "error", err)
	}
}

// deleteMany is deleteLinksById: all of the links or, when the user may not
// delete one of them, none.
func (h *Handler) deleteMany(w http.ResponseWriter, r *http.Request) {
	b, ok := httpx.ReadBody(w, r)
	if !ok {
		return
	}
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	ctx := r.Context()

	request, _ := b.(map[string]any)
	raw := request["linkIds"]
	if !truthy(raw) {
		httpx.Response(w, http.StatusUnauthorized, "Please choose valid links.")
		return
	}
	list, ok := raw.([]any)
	if !ok {
		// A string is looped over by character, which Prisma refused as an
		// id; nothing else is iterable.
		httpx.ServerError(w, r, fmt.Errorf("linkIds is a %s", validate.TypeName(raw)))
		return
	}
	if len(list) == 0 {
		httpx.Response(w, http.StatusUnauthorized, "Please choose valid links.")
		return
	}

	ids := make([]int, len(list))
	collections := make([]int, len(list))
	for i, v := range list {
		var n float64
		if truthy(v) {
			var isNumber bool
			if n, isNumber = validate.ToFloat(v); !isNumber {
				httpx.ServerError(w, r, fmt.Errorf("link id is a %s", validate.TypeName(v)))
				return
			}
		}
		access, err := linkAccess(ctx, h.Pool, n)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		if access == nil || !access.CanDelete(user.ID) {
			httpx.Response(w, http.StatusUnauthorized, "Collection is not accessible.")
			return
		}
		ids[i], collections[i] = int(n), access.ID
	}

	tag, err := h.Pool.Exec(ctx, `DELETE FROM "Link" WHERE id = ANY($1)`, ids)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	for i, id := range ids {
		removeFiles(ctx, h.Storage, id, collections[i])
	}
	httpx.Response(w, http.StatusOK, map[string]any{"count": tag.RowsAffected()})
}
