// Package collections serves the collection list and creation, the
// dashboards and the public collection, tag and link pages.
package collections

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

type Handler struct {
	*api.Deps
}

// Register adds the routes. /api/v1/public/collections/links is still in
// Next.js; the server routes it there ahead of {id}.
func (h *Handler) Register(mux *http.ServeMux) {
	api.Handle(mux, "/api/v1/collections", api.Methods{"GET": h.list, "POST": h.create})
	api.Handle(mux, "/api/v1/dashboard", api.Methods{"GET": h.dashboardV1})
	api.Handle(mux, "/api/v2/dashboard", api.Methods{"GET": h.dashboardV2, "PUT": h.updateLayout})
	api.Handle(mux, "/api/v1/public/collections/{id}", api.Methods{"GET": h.publicCollection})
	api.Handle(mux, "/api/v1/public/collections/tags", api.Methods{"GET": h.publicTags})
	api.Handle(mux, "/api/v1/public/links/{id}", api.Methods{"GET": h.publicLink})
}

// createFolder is packages/filesystem's createFolder; S3 needs no folders.
func (h *Handler) createFolder(path string) error {
	if h.Config.StorageDir == "" {
		return nil
	}
	return os.MkdirAll(filepath.Join(h.Config.StorageDir, path), 0o755)
}

type listedCollection struct {
	Collection
	Parent  *collectionRef   `json:"parent"`
	Members []memberWithUser `json:"members"`
	Count   linkCount        `json:"_count"`
}

type collectionRef struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// list is getCollections: the collections the user owns or is a member of,
// in the user's collectionOrder, then the rest oldest first.
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	ctx := r.Context()

	var order []int
	if err := h.Pool.QueryRow(ctx, `SELECT "collectionOrder" FROM "User" WHERE id = $1`, user.ID).Scan(&order); err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	rows, err := h.Pool.Query(ctx, `
		SELECT `+collectionColumns+`, p.id, p.name, (SELECT count(*) FROM "Link" l WHERE l."collectionId" = c.id)
		FROM "Collection" c LEFT JOIN "Collection" p ON p.id = c."parentId"
		WHERE c."ownerId" = $1 OR EXISTS (
			SELECT 1 FROM "UsersAndCollections" m WHERE m."collectionId" = c.id AND m."userId" = $1)`, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	collections, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (listedCollection, error) {
		var c listedCollection
		var parentID *int
		var parentName *string
		err := row.Scan(append(c.dest(), &parentID, &parentName, &c.Count.Links)...)
		if parentID != nil {
			c.Parent = &collectionRef{ID: *parentID, Name: *parentName}
		}
		return c, err
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	ids := make([]int, len(collections))
	for i, c := range collections {
		ids[i] = c.ID
	}
	members, err := membersOf(ctx, h.Pool, ids, true)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	for i := range collections {
		collections[i].Members = orEmptyMembers(members[collections[i].ID])
	}

	// A collection listed twice in collectionOrder takes its last place.
	index := make(map[int]int, len(order))
	for i, id := range order {
		index[id] = i
	}
	sort.SliceStable(collections, func(i, j int) bool {
		a, b := collections[i], collections[j]
		ai, aok := index[a.ID]
		bi, bok := index[b.ID]
		switch {
		case aok && bok:
			return ai < bi
		case aok != bok:
			return aok
		case !a.CreatedAt.Equal(b.CreatedAt.Time):
			return a.CreatedAt.Before(b.CreatedAt.Time)
		}
		return a.ID < b.ID
	})

	httpx.Response(w, http.StatusOK, collections)
}

var postCollectionSchema = validate.Object(
	validate.Field{Name: "name", Schema: validate.String().Trim().Max(2048)},
	validate.Field{Name: "description", Schema: validate.Optional(validate.String().Trim().Max(2048))},
	validate.Field{Name: "color", Schema: validate.Optional(validate.String().Trim().Max(50))},
	validate.Field{Name: "icon", Schema: validate.Optional(validate.String().Trim().Max(50))},
	validate.Field{Name: "iconWeight", Schema: validate.Optional(validate.String().Trim().Max(50))},
	validate.Field{Name: "parentId", Schema: validate.Optional(validate.Number().Int())},
)

type createdCollection struct {
	Collection
	Count   linkCount        `json:"_count"`
	Members []memberWithUser `json:"members"`
}

// create is postCollection. A sub-collection belongs to the owner at the
// top of its tree; a member creating one becomes a member of it.
func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	body, err := httpx.Body(w, r)
	if errors.Is(err, httpx.ErrInvalidJSON) {
		httpx.Response(w, http.StatusBadRequest, "Invalid JSON")
		return
	} else if err != nil {
		httpx.Response(w, http.StatusBadRequest, err.Error())
		return
	}
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	parsed, problem := validate.Parse(postCollectionSchema, body)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	fields := parsed.(map[string]any)
	ctx := r.Context()

	rootOwnerID := user.ID
	var parentID *int
	if p, ok := fields["parentId"].(float64); ok && p != 0 {
		if !prismaInt(p) {
			httpx.ServerError(w, r, errors.New("parentId out of range"))
			return
		}
		id := int(p)
		parentID = &id

		access, err := api.CollectionPermission(ctx, h.Pool, user.ID, id)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		if access == nil || !fullMember(access, user.ID) {
			httpx.Response(w, http.StatusForbidden, "You are not authorized to create a sub-collection here.")
			return
		}

		root, err := rootOwner(ctx, h.Pool, id)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		if root == 0 {
			httpx.Response(w, http.StatusNotFound, "Parent collection not found.")
			return
		}
		rootOwnerID = root
	}

	var created createdCollection
	err = pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		now := h.Now().UTC().Truncate(time.Millisecond)
		columns := []string{`name`, `"ownerId"`, `"createdById"`, `"parentId"`, `"createdAt"`, `"updatedAt"`}
		args := []any{strings.TrimSpace(fields["name"].(string)), rootOwnerID, user.ID, parentID, now, now}
		for _, f := range [...]struct{ key, column string }{
			{"description", "description"}, {"color", "color"}, {"icon", "icon"}, {"iconWeight", `"iconWeight"`},
		} {
			if v, ok := fields[f.key].(string); ok {
				columns = append(columns, f.column)
				args = append(args, v)
			}
		}
		placeholders := make([]string, len(args))
		for i := range args {
			placeholders[i] = "$" + strconv.Itoa(i+1)
		}
		err := tx.QueryRow(ctx, `INSERT INTO "Collection" AS c (`+strings.Join(columns, ", ")+`)
			VALUES (`+strings.Join(placeholders, ", ")+`) RETURNING `+collectionColumns, args...).Scan(created.dest()...)
		if err != nil {
			return err
		}
		if user.ID != rootOwnerID {
			_, err = tx.Exec(ctx, `
				INSERT INTO "UsersAndCollections" ("userId", "collectionId", "canCreate", "canUpdate", "canDelete", "createdAt", "updatedAt")
				VALUES ($1, $2, true, true, true, $3, $3)`, user.ID, created.ID, now)
			if err != nil {
				return err
			}
		}
		members, err := membersOf(ctx, tx, []int{created.ID}, false)
		if err != nil {
			return err
		}
		created.Members = orEmptyMembers(members[created.ID])
		_, err = tx.Exec(ctx, `UPDATE "User" SET "collectionOrder" = array_append("collectionOrder", $2), "updatedAt" = $3 WHERE id = $1`,
			user.ID, created.ID, now)
		return err
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	for _, path := range []string{"archives/" + strconv.Itoa(created.ID), "archives/preview/" + strconv.Itoa(created.ID)} {
		if err := h.createFolder(path); err != nil {
			httpx.ServerError(w, r, err)
			return
		}
	}

	h.Analytics.Capture(r, user.ID, user.ShareUsageAnalytics, "collection_created", map[string]any{
		"is_subcollection": parentID != nil,
	})
	httpx.Response(w, http.StatusOK, created)
}

// rootOwner walks up from collectionID to the top of its tree and returns
// that collection's owner, 0 when collectionID doesn't exist. A parent cycle
// saved before moves were checked ends the walk where it closes.
func rootOwner(ctx context.Context, q api.Querier, collectionID int) (int, error) {
	owner := 0
	visited := map[int]bool{}
	for id := collectionID; id != 0 && !visited[id]; {
		visited[id] = true
		var parentID *int
		err := q.QueryRow(ctx, `SELECT "ownerId", "parentId" FROM "Collection" WHERE id = $1`, id).Scan(&owner, &parentID)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return 0, err
		}
		id = 0
		if parentID != nil {
			id = *parentID
		}
	}
	return owner, nil
}

// fullMember tells whether userID owns the collection or is a member who may
// create, update and delete in it.
func fullMember(c *api.CollectionAccess, userID int) bool {
	m := c.Member(userID)
	return c.OwnerID == userID || (m != nil && m.CanCreate && m.CanUpdate && m.CanDelete)
}
