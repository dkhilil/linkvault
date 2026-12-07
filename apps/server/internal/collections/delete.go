package collections

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/models"
)

// delete is deleteCollectionById. A member leaves the collection; the
// owner deletes it with every collection below it, their links, members
// and preserved files. The answer is the deleted row, without relations.
//
// Unlike the controller, whose "transaction" ran every query outside it,
// the rows go in one transaction, and the files only once it's committed:
// a delete that fails partway now leaves everything as it was.
func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	rawID, ok := validID(r)
	if !ok {
		httpx.Response(w, http.StatusUnauthorized, invalidCollection)
		return
	}
	if !api.PrismaRange(rawID) {
		httpx.ServerError(w, r, errors.New("collection id is not a 32-bit integer"))
		return
	}
	ctx := r.Context()

	access, err := api.CollectionPermission(ctx, h.Pool, user.ID, int(rawID))
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if access != nil && access.OwnerID != user.ID && access.Member(user.ID) != nil {
		h.leave(w, r, user.ID, access.ID)
		return
	}
	if access == nil || access.OwnerID != user.ID {
		httpx.Response(w, http.StatusUnauthorized, "Collection is not accessible.")
		return
	}
	id := access.ID

	var deleted models.Collection
	var removed []int
	err = pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		now := h.Now().UTC().Truncate(time.Millisecond)

		// A collection inside its own subtree (a parent cycle) would be
		// deleted by the cascade from its parent's delete, so it's detached
		// first.
		if access.ParentID != nil {
			inCycle, err := hasAncestor(ctx, tx, *access.ParentID, id)
			if err != nil {
				return err
			}
			if inCycle {
				if _, err := tx.Exec(ctx, `UPDATE "Collection" SET "parentId" = NULL, "updatedAt" = $2 WHERE id = $1`, id, now); err != nil {
					return err
				}
			}
		}

		subs, err := descendants(ctx, tx, id)
		if err != nil {
			return err
		}
		for _, s := range subs {
			removed = append(removed, s.id)
		}
		removed = append(removed, id)

		if _, err := tx.Exec(ctx, `DELETE FROM "UsersAndCollections" WHERE "collectionId" = ANY($1)`, removed); err != nil {
			return err
		}
		if err := forgetCollection(ctx, tx, user.ID, id, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM "Link" WHERE "collectionId" = ANY($1)`, removed); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM "Collection" WHERE id = ANY($1) AND id <> $2`, removed, id); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `DELETE FROM "Collection" c WHERE c.id = $1 RETURNING `+models.CollectionColumns, id).Scan(deleted.Dest()...)
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	// removeFolder logged a failure and went on.
	for _, c := range removed {
		for _, path := range []string{"archives/" + strconv.Itoa(c), "archives/preview/" + strconv.Itoa(c)} {
			if err := h.Storage.RemoveFolder(ctx, path); err != nil {
				slog.Error("could not remove a deleted collection's files", "path", path, "error", err)
			}
		}
	}
	httpx.Response(w, http.StatusOK, deleted)
}

// leave removes a member from a collection. The answer is the deleted
// membership.
func (h *Handler) leave(w http.ResponseWriter, r *http.Request, userID, collectionID int) {
	ctx := r.Context()
	var m api.Member
	err := pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			DELETE FROM "UsersAndCollections" WHERE "userId" = $1 AND "collectionId" = $2
			RETURNING "userId", "collectionId", "canCreate", "canUpdate", "canDelete", "createdAt", "updatedAt"`,
			userID, collectionID).Scan(&m.UserID, &m.CollectionID, &m.CanCreate, &m.CanUpdate, &m.CanDelete, &m.CreatedAt, &m.UpdatedAt)
		if err != nil {
			return err
		}
		return forgetCollection(ctx, tx, userID, collectionID, h.Now().UTC().Truncate(time.Millisecond))
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, m)
}

// forgetCollection takes a collection out of the user's collectionOrder and
// dashboard, closing the gap its dashboard section leaves.
func forgetCollection(ctx context.Context, tx pgx.Tx, userID, collectionID int, now time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE "User" SET "collectionOrder" = array_remove("collectionOrder", $2), "updatedAt" = $3 WHERE id = $1`,
		userID, collectionID, now)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		WITH section AS (
			DELETE FROM "DashboardSection" WHERE "userId" = $1 AND "collectionId" = $2 RETURNING "order"
		)
		UPDATE "DashboardSection" SET "order" = "order" - 1, "updatedAt" = $3
		WHERE "userId" = $1 AND "order" > (SELECT "order" FROM section)`, userID, collectionID, now)
	return err
}
