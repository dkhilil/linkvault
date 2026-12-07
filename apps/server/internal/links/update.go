package links

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/models"
	"github.com/hankeybannister/linkvault/apps/server/internal/searchindex"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// get is getLinkById: a link of a collection the user owns or is a member of.
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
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
	if access == nil || (access.OwnerID != user.ID && !isMember(access, user.ID)) {
		httpx.Response(w, http.StatusUnauthorized, "Collection is not accessible.")
		return
	}
	links, err := models.LoadLinks(ctx, h.Pool, models.LinkQuery{
		Where: "l.id = $1", Args: []any{int(linkID)}, WithText: true, PinnedBy: user.ID,
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if len(links) == 0 {
		// Deleted since the permission check.
		httpx.Response(w, http.StatusOK, nil)
		return
	}
	httpx.Response(w, http.StatusOK, links[0])
}

// update is PUT /api/v1/links/{id}: the body carries the link's tags, which
// replace the ones it had.
func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	b, ok := httpx.ReadBody(w, r)
	if !ok {
		return
	}
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	status, response, err := h.updateLink(r.Context(), user.ID, pathID(r), b, true)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, status, response)
}

// updateLink is updateLinkById. The link to change is linkID; the body's
// own id is never used.
func (h *Handler) updateLink(ctx context.Context, userID int, linkID float64, b any, removePreviousTags bool) (int, any, error) {
	parsed, problem := validate.Parse(updateLinkSchema, b)
	if problem != "" {
		return http.StatusBadRequest, problem, nil
	}
	data := parsed.(map[string]any)
	collection := data["collection"].(map[string]any)
	targetID, targetOwnerID := collection["id"].(float64), collection["ownerId"].(float64)

	source, err := linkAccess(ctx, h.Pool, linkID)
	if err != nil {
		return 0, nil, err
	}
	isCollectionOwner := source != nil && float64(source.OwnerID) == targetOwnerID && targetOwnerID == float64(userID)

	pinnedBy, hasPinnedBy := data["pinnedBy"].([]any)
	// pin is pinnedBy[0]?.id === userId.
	pin := false
	if len(pinnedBy) > 0 {
		if first, ok := pinnedBy[0].(map[string]any); ok {
			pin = first["id"] == float64(userID)
		}
	}

	// Members can pin a link to their dashboard, and only that. Prisma left
	// "updatedAt" alone when only the relation changed.
	if isMember(source, userID) && len(pinnedBy) > 0 && pinnedBy[0] != nil {
		var link models.Link
		err := pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
			if err := setPinned(ctx, tx, int(linkID), userID, pin); err != nil {
				return err
			}
			var err error
			link, err = loadLink(ctx, tx, int(linkID), isCollectionOwner, userID)
			return err
		})
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, withoutTags{Link: link}, nil
	}

	target, err := collectionAccess(ctx, h.Pool, userID, targetID)
	if err != nil {
		return 0, nil, err
	}
	matches := true
	switch {
	case targetID != 0:
		matches = target != nil && targetID == float64(target.ID)
	case targetOwnerID != 0:
		matches = target != nil && targetOwnerID == float64(target.OwnerID)
	}
	if target == nil || !matches {
		return http.StatusUnauthorized, "Target collection does not match the data.", nil
	}

	// The owners from the database, not the ownerId of the request.
	ownsSourceAndTarget := source != nil && source.OwnerID == userID && target.OwnerID == userID
	if !ownsSourceAndTarget && (source == nil || float64(source.ID) != targetID) {
		// Members can't move a link to or from a collection.
		return http.StatusUnauthorized, "You can't move a link to/from a collection you don't own.", nil
	}
	if !source.CanUpdate(userID) {
		return http.StatusUnauthorized, "Collection is not accessible.", nil
	}

	id := int(linkID)
	var oldURL *string
	var oldCollectionID int
	err = h.Pool.QueryRow(ctx, `SELECT url, "collectionId" FROM "Link" WHERE id = $1`, id).Scan(&oldURL, &oldCollectionID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Deleted since the permission check: Prisma's update failed.
		return 0, nil, err
	}
	if err != nil {
		return 0, nil, err
	}

	// oldLink.url !== data.url, where a missing url is undefined, which
	// equals nothing.
	rawURL, hasURL := data["url"]
	newURL, urlIsString := rawURL.(string)
	urlChanged := !hasURL || (oldURL == nil) != (rawURL == nil) || (oldURL != nil && *oldURL != newURL)
	if urlChanged {
		if !urlIsString || newURL == "" || !validate.CanParseURL(newURL) {
			return http.StatusUnauthorized, "Invalid URL.", nil
		}
		if err := storage.RemoveLinkFiles(ctx, h.Storage, id, oldCollectionID); err != nil {
			return 0, nil, err
		}
	}

	var tags []string
	seen := map[string]bool{}
	for _, t := range data["tags"].([]any) {
		name := t.(map[string]any)["name"].(string)
		if name != "" && !seen[name] {
			seen[name] = true
			tags = append(tags, name)
		}
	}

	collectionID := target.ID
	moving := source.ID != collectionID

	var link models.Link
	err = pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		now := h.now()
		name, _ := data["name"].(string)
		description, _ := data["description"].(string)
		sets := []string{`name = $2`, `description = $3`, `"collectionId" = $4`, `"indexVersion" = NULL`, `"updatedAt" = $5`}
		args := []any{id, name, description, collectionID, now}
		set := func(column string, value any) {
			args = append(args, value)
			sets = append(sets, column+" = $"+strconv.Itoa(len(args)))
		}
		if moving {
			// Its order in the old collection means nothing in the new one,
			// so a moved link goes to the top.
			order, err := nextCollectionOrder(ctx, tx, collectionID)
			if err != nil {
				return err
			}
			set(`"collectionOrder"`, order)
		}
		for _, f := range [...]struct{ key, column string }{
			{"url", "url"}, {"icon", "icon"}, {"iconWeight", `"iconWeight"`}, {"color", "color"},
		} {
			if v, ok := data[f.key]; ok {
				set(f.column, v)
			}
		}
		if urlChanged {
			sets = append(sets, "image = NULL", "pdf = NULL", "readable = NULL", "monolith = NULL", "preview = NULL", `"lastPreserved" = NULL`)
		}
		if _, err := tx.Exec(ctx, `UPDATE "Link" SET `+strings.Join(sets, ", ")+` WHERE id = $1`, args...); err != nil {
			return err
		}

		if removePreviousTags {
			if _, err := tx.Exec(ctx, `DELETE FROM "_LinkToTag" WHERE "A" = $1`, id); err != nil {
				return err
			}
		}
		if err := connectTags(ctx, tx, now, id, target.OwnerID, tags); err != nil {
			return err
		}
		if hasPinnedBy {
			if err := setPinned(ctx, tx, id, userID, pin); err != nil {
				return err
			}
		}

		// The response is the link as Prisma's update returned it, so with
		// "indexVersion" still null.
		var err error
		if link, err = loadLink(ctx, tx, id, isCollectionOwner, userID); err != nil {
			return err
		}
		return searchindex.Refresh(ctx, tx, []int{id})
	})
	if err != nil {
		return 0, nil, err
	}

	if moving {
		if err := storage.MoveLinkFiles(ctx, h.Storage, id, source.ID, collectionID); err != nil {
			return 0, nil, err
		}
	}
	return http.StatusOK, link, nil
}

// loadLink reads a link with its tags and collection, and with pinnedBy
// (the user, if they pinned it) when withPinned.
func loadLink(ctx context.Context, q api.Querier, id int, withPinned bool, userID int) (models.Link, error) {
	lq := models.LinkQuery{Where: "l.id = $1", Args: []any{id}, WithText: true}
	if withPinned {
		lq.PinnedBy = userID
	}
	links, err := models.LoadLinks(ctx, q, lq)
	if err != nil {
		return models.Link{}, err
	}
	if len(links) == 0 {
		return models.Link{}, pgx.ErrNoRows
	}
	return links[0], nil
}

// setPinned pins the link to the user's dashboard, or unpins it.
func setPinned(ctx context.Context, q api.Querier, linkID, userID int, pin bool) error {
	var err error
	if pin {
		_, err = q.Exec(ctx, `INSERT INTO "_PinnedLinks" ("A", "B") VALUES ($1, $2) ON CONFLICT DO NOTHING`, linkID, userID)
	} else {
		_, err = q.Exec(ctx, `DELETE FROM "_PinnedLinks" WHERE "A" = $1 AND "B" = $2`, linkID, userID)
	}
	return err
}

// updateMany is updateLinks: each of the links gets newData's tags (added,
// or replacing its own with removePreviousTags) and collection, through
// the same checks as an edit of one link.
func (h *Handler) updateMany(w http.ResponseWriter, r *http.Request) {
	b, ok := httpx.ReadBody(w, r)
	if !ok {
		return
	}
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	ctx := r.Context()

	// req.body.links.map threw for anything but an array.
	request, _ := b.(map[string]any)
	list, ok := request["links"].([]any)
	if !ok {
		httpx.ServerError(w, r, errors.New("links is not an array"))
		return
	}
	ids := make([]int, 0, len(list))
	requested := make([]any, len(list))
	for i, l := range list {
		if l == nil {
			httpx.ServerError(w, r, errors.New("a link is null"))
			return
		}
		item, _ := l.(map[string]any)
		n, ok := validate.ToFloat(item["id"])
		if !ok {
			httpx.ServerError(w, r, errors.New("a link id is not a number"))
			return
		}
		id, ok, err := prismaID(n)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		if ok {
			ids = append(ids, id)
			requested[i] = id
		}
	}

	type current struct {
		name, description               string
		url, icon, iconWeight, color    *string
		collectionID, collectionOwnerID int
	}
	found := map[int]current{}
	rows, err := h.Pool.Query(ctx, `SELECT l.id, l.name, l.url, l.description, l.icon, l."iconWeight", l.color, c.id, c."ownerId"
		FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId" WHERE l.id = ANY($1)`, ids)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	for rows.Next() {
		var id int
		var c current
		if err := rows.Scan(&id, &c.name, &c.url, &c.description, &c.icon, &c.iconWeight, &c.color, &c.collectionID, &c.collectionOwnerID); err != nil {
			rows.Close()
			httpx.ServerError(w, r, err)
			return
		}
		found[id] = c
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	removePreviousTags := truthy(request["removePreviousTags"])
	allUpdated := true
	for _, requestedID := range requested {
		id, ok := requestedID.(int)
		if !ok {
			continue
		}
		link, ok := found[id]
		if !ok {
			continue
		}

		newData, isObject := request["newData"].(map[string]any)
		if !isObject {
			if request["newData"] == nil {
				// newData.tags of undefined threw.
				httpx.ServerError(w, r, errors.New("no newData"))
				return
			}
			newData = map[string]any{}
		}
		tags, err := spread(newData["tags"])
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		collectionID := newData["collectionId"]
		if collectionID == nil {
			collectionID = float64(link.collectionID)
		}
		data := map[string]any{
			"id":          float64(id),
			"name":        link.name,
			"url":         nullable(link.url),
			"description": link.description,
			"icon":        nullable(link.icon),
			"iconWeight":  nullable(link.iconWeight),
			"color":       nullable(link.color),
			"tags":        tags,
			"collection":  map[string]any{"id": collectionID, "ownerId": float64(link.collectionOwnerID)},
		}
		status, _, err := h.updateLink(ctx, user.ID, float64(id), data, removePreviousTags)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		if status != http.StatusOK {
			allUpdated = false
		}
	}

	if allUpdated {
		httpx.Response(w, http.StatusOK, "All links updated successfully")
	} else {
		httpx.Response(w, http.StatusBadRequest, "Some links failed to update")
	}
}

func nullable(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// spread is [...(v ?? [])]: an array is copied, a string becomes its
// characters, anything else that isn't iterable throws.
func spread(v any) ([]any, error) {
	switch v := v.(type) {
	case nil:
		return []any{}, nil
	case []any:
		return append([]any{}, v...), nil
	case string:
		// A string spreads into its characters (code points).
		chars := []any{}
		for _, c := range v {
			chars = append(chars, string(c))
		}
		return chars, nil
	}
	return nil, errors.New("newData.tags is not iterable")
}
