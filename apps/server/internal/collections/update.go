package collections

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/models"
	"github.com/hankeybannister/linkvault/apps/server/internal/searchindex"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

var updateCollectionSchema = validate.Object(
	validate.Field{Name: "id", Schema: validate.Number()},
	validate.Field{Name: "name", Schema: validate.String().Trim().Max(2048)},
	validate.Field{Name: "description", Schema: validate.Optional(validate.String().Trim().Max(2048))},
	validate.Field{Name: "color", Schema: validate.Optional(validate.String().Trim().Max(50))},
	validate.Field{Name: "isPublic", Schema: validate.Optional(validate.Bool())},
	validate.Field{Name: "icon", Schema: validate.Nullish(validate.String().Trim().Max(50))},
	validate.Field{Name: "iconWeight", Schema: validate.Nullish(validate.String().Trim().Max(50))},
	validate.Field{Name: "parentId", Schema: validate.Nullish(validate.Union(validate.Number().Int(), validate.Literal("root")))},
	validate.Field{Name: "members", Schema: validate.Array(validate.Object(
		validate.Field{Name: "userId", Schema: validate.Number()},
		validate.Field{Name: "canCreate", Schema: validate.Bool()},
		validate.Field{Name: "canUpdate", Schema: validate.Bool()},
		validate.Field{Name: "canDelete", Schema: validate.Bool()},
	))},
	validate.Field{Name: "propagateToSubcollections", Schema: validate.Optional(validate.Bool())},
)

type newMember struct {
	userID                          int
	canCreate, canUpdate, canDelete bool
}

type updatedMember struct {
	api.Member
	User struct {
		Image    *string `json:"image"`
		Username *string `json:"username"`
		Name     *string `json:"name"`
		ID       int     `json:"id"`
	} `json:"user"`
}

type updatedCollection struct {
	models.Collection
	Count   linkCount       `json:"_count"`
	Members []updatedMember `json:"members"`
}

// update is updateCollectionById, for the owner: the collection's fields,
// its members (replaced, and copied to every collection below it with
// propagateToSubcollections) and a move under another collection of the
// owner's or to the top level.
//
// Unlike the controller, whose "transaction" ran every query outside it,
// the writes are one transaction: a member that can't be added no longer
// leaves the collection without members.
func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	body, ok := httpx.ReadBody(w, r)
	if !ok {
		return
	}
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	rawID, ok := validID(r)
	if !ok {
		httpx.Response(w, http.StatusUnauthorized, invalidCollection)
		return
	}
	parsed, problem := validate.Parse(updateCollectionSchema, body)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	fields := parsed.(map[string]any)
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
	if access == nil || access.OwnerID != user.ID {
		httpx.Response(w, http.StatusUnauthorized, "Collection is not accessible.")
		return
	}
	id := access.ID

	// parent is the new "parentId": nil to keep it, a nil *int for the top level.
	var parent **int
	switch p := fields["parentId"].(type) {
	case string:
		parent = new(*int)
	case float64:
		if p == 0 {
			break
		}
		if !api.PrismaRange(p) {
			httpx.ServerError(w, r, errors.New("parentId is not a 32-bit integer"))
			return
		}
		parentID := int(p)
		var ownerID int
		err := h.Pool.QueryRow(ctx, `SELECT "ownerId" FROM "Collection" WHERE id = $1`, parentID).Scan(&ownerID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			httpx.ServerError(w, r, err)
			return
		}
		if ownerID != user.ID {
			httpx.Response(w, http.StatusForbidden, "You are not authorized to create a sub-collection here.")
			return
		}
		// A move under this collection or one of its sub-collections would put
		// it inside itself, and every walk up the tree would loop forever.
		// Edits send the parent the collection already has, which isn't a
		// move, so they skip this and still work on a collection saved in a
		// cycle before.
		if access.ParentID == nil || *access.ParentID != parentID {
			inside, err := hasAncestor(ctx, h.Pool, parentID, id)
			if err != nil {
				httpx.ServerError(w, r, err)
				return
			}
			if inside {
				httpx.Response(w, http.StatusBadRequest, "A collection can't be moved into itself or one of its sub-collections.")
				return
			}
		}
		pp := &parentID
		parent = &pp
	}

	// Each user once, never the owner, in the order sent.
	var members []newMember
	seen := map[float64]bool{}
	for _, item := range fields["members"].([]any) {
		m := item.(map[string]any)
		userID := m["userId"].(float64)
		if seen[userID] || userID == float64(access.OwnerID) {
			continue
		}
		seen[userID] = true
		if !api.PrismaInt(userID) {
			httpx.ServerError(w, r, errors.New("member userId is not a 32-bit integer"))
			return
		}
		members = append(members, newMember{int(userID), m["canCreate"].(bool), m["canUpdate"].(bool), m["canDelete"].(bool)})
	}

	var updated updatedCollection
	err = pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		now := h.Now().UTC().Truncate(time.Millisecond)

		if fields["propagateToSubcollections"] == true {
			subs, err := descendants(ctx, tx, id)
			if err != nil {
				return err
			}
			for _, sub := range subs {
				if err := replaceMembers(ctx, tx, sub.id, sub.ownerID, members, now); err != nil {
					return err
				}
			}
		}

		var oldName string
		if err := tx.QueryRow(ctx, `SELECT name FROM "Collection" WHERE id = $1 FOR UPDATE`, id).Scan(&oldName); err != nil {
			return err
		}
		name := strings.TrimSpace(fields["name"].(string))
		sets := []string{`name = $2`, `"updatedAt" = $3`}
		args := []any{id, name, now}
		set := func(column string, value any) {
			args = append(args, value)
			sets = append(sets, column+" = $"+strconv.Itoa(len(args)))
		}
		for _, f := range [...]struct{ key, column string }{
			{"description", "description"}, {"color", "color"}, {"icon", "icon"}, {"iconWeight", `"iconWeight"`}, {"isPublic", `"isPublic"`},
		} {
			if v, ok := fields[f.key]; ok {
				set(f.column, v)
			}
		}
		if parent != nil {
			set(`"parentId"`, *parent)
		}
		err := tx.QueryRow(ctx, `UPDATE "Collection" c SET `+strings.Join(sets, ", ")+` WHERE c.id = $1 RETURNING `+models.CollectionColumns,
			args...).Scan(updated.Dest()...)
		if err != nil {
			return err
		}
		if err := replaceMembers(ctx, tx, id, access.OwnerID, members, now); err != nil {
			return err
		}

		// The collection's name is part of its links' search vectors.
		if name != oldName {
			var linkIDs []int
			if err := tx.QueryRow(ctx, `SELECT coalesce(array_agg(id), '{}') FROM "Link" WHERE "collectionId" = $1`, id).Scan(&linkIDs); err != nil {
				return err
			}
			if err := searchindex.Refresh(ctx, tx, linkIDs); err != nil {
				return err
			}
		}

		if err := tx.QueryRow(ctx, `SELECT count(*) FROM "Link" WHERE "collectionId" = $1`, id).Scan(&updated.Count.Links); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT m."userId", m."collectionId", m."canCreate", m."canUpdate", m."canDelete", m."createdAt", m."updatedAt",
				u.image, u.username, u.name, u.id
			FROM "UsersAndCollections" m JOIN "User" u ON u.id = m."userId"
			WHERE m."collectionId" = $1 ORDER BY m."userId"`, id)
		if err != nil {
			return err
		}
		updated.Members, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (updatedMember, error) {
			var m updatedMember
			err := row.Scan(&m.UserID, &m.CollectionID, &m.CanCreate, &m.CanUpdate, &m.CanDelete, &m.CreatedAt, &m.UpdatedAt,
				&m.User.Image, &m.User.Username, &m.User.Name, &m.User.ID)
			return m, err
		})
		return err
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if updated.Members == nil {
		updated.Members = []updatedMember{}
	}
	httpx.Response(w, http.StatusOK, updated)
}

// replaceMembers makes members, except the collection's owner, the only
// members of a collection.
func replaceMembers(ctx context.Context, tx pgx.Tx, collectionID, ownerID int, members []newMember, now time.Time) error {
	if _, err := tx.Exec(ctx, `DELETE FROM "UsersAndCollections" WHERE "collectionId" = $1`, collectionID); err != nil {
		return err
	}
	for _, m := range members {
		if m.userID == ownerID {
			continue
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO "UsersAndCollections" ("userId", "collectionId", "canCreate", "canUpdate", "canDelete", "createdAt", "updatedAt")
			VALUES ($1, $2, $3, $4, $5, $6, $6)`, m.userID, collectionID, m.canCreate, m.canUpdate, m.canDelete, now)
		if err != nil {
			return err
		}
	}
	return nil
}
