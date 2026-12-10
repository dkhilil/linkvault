package links

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/models"
	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
	"github.com/hankeybannister/linkvault/apps/server/internal/searchindex"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// collectionOrderStep is the gap between the collectionOrder of neighbouring
// links, leaving room to place links between them.
const collectionOrderStep = 65536

// create is postLink: the link goes into the collection named by id or
// name, or the user's Unorganized collection, with a title fetched from
// the page when the URL is safe to fetch from the server.
func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	b, ok := httpx.ReadBody(w, r)
	if !ok {
		return
	}
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	parsed, problem := validate.Parse(postLinkSchema, b)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	link := parsed.(map[string]any)
	ctx := r.Context()

	url, hasURL := link["url"].(string)
	shouldPreserve := hasURL && h.Fetch.IsURLSafe(ctx, url)

	var collectionID float64
	var collectionName string
	if c, ok := link["collection"].(map[string]any); ok {
		collectionID, _ = c["id"].(float64)
		collectionName, _ = c["name"].(string)
	}
	collection, err := h.setCollection(ctx, user.ID, collectionID, collectionName)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if collection == nil {
		httpx.Response(w, http.StatusBadRequest, "Collection is not accessible.")
		return
	}

	if hasURL {
		duplicate, err := h.isDuplicate(ctx, user.ID, url)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		if duplicate {
			httpx.Response(w, http.StatusConflict, "Link already exists")
			return
		}
	}

	var total float64
	if err := h.Pool.QueryRow(ctx, `SELECT count(*) FROM "Link" WHERE "createdById" = $1`, user.ID).Scan(&total); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if h.Settings.MaxLinksPerUser-(1+total) < 0 {
		httpx.Response(w, http.StatusBadRequest, "You have reached the maximum number of links allowed.")
		return
	}

	var title string
	var header http.Header
	if hasURL && shouldPreserve {
		title, header = safefetch.TitleAndHeaders(ctx, h.Fetch, url, "")
	}

	name, _ := link["name"].(string)
	if name == "" && hasURL {
		name = url
		if shouldPreserve && title != "" {
			name = title
		}
	}

	// Headers.get joins repeated headers.
	contentType := strings.Join(header.Values("Content-Type"), ", ")
	linkType := "url"
	switch {
	case !hasURL:
		if t, _ := link["type"].(string); t != "" {
			linkType = t
		}
	case contentType == "application/pdf":
		linkType = "pdf"
	case strings.HasPrefix(contentType, "image"):
		linkType = "image"
	}

	var tags []string
	if list, ok := link["tags"].([]any); ok {
		for _, t := range list {
			tags = append(tags, strings.TrimSpace(t.(map[string]any)["name"].(string)))
		}
	}

	var created models.Link
	err = pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		now := h.now()
		order, err := nextCollectionOrder(ctx, tx, collection.ID)
		if err != nil {
			return err
		}

		columns := []string{"url", `"collectionOrder"`, "name", "type", `"createdById"`, `"collectionId"`, `"createdAt"`, `"updatedAt"`}
		var urlValue *string
		if hasURL {
			urlValue = &url
		}
		args := []any{urlValue, order, name, linkType, user.ID, collection.ID, now, now}
		if description, ok := link["description"].(string); ok {
			columns = append(columns, "description")
			args = append(args, description)
		}
		if hasURL && !shouldPreserve {
			// Nothing will be preserved for a URL the server may not fetch.
			columns = append(columns, `"lastPreserved"`, "readable", "image", "monolith", "pdf", "preview")
			args = append(args, now, "unavailable", "unavailable", "unavailable", "unavailable", "unavailable")
		}
		placeholders := make([]string, len(args))
		for i := range args {
			placeholders[i] = "$" + strconv.Itoa(i+1)
		}
		var id int
		err = tx.QueryRow(ctx, `INSERT INTO "Link" (`+strings.Join(columns, ", ")+`) VALUES (`+strings.Join(placeholders, ", ")+`) RETURNING id`,
			args...).Scan(&id)
		if err != nil {
			return err
		}
		if err := connectTags(ctx, tx, now, id, collection.OwnerID, tags); err != nil {
			return err
		}

		// The response is the link as created, before the image path below.
		loaded, err := models.LoadLinks(ctx, tx, models.LinkQuery{Where: "l.id = $1", Args: []any{id}, WithText: true})
		if err != nil {
			return err
		}
		created = loaded[0]

		if image, ok := link["image"].(string); ok {
			extension := "jpeg"
			if image == "png" {
				extension = "png"
			}
			_, err := tx.Exec(ctx, `UPDATE "Link" SET image = $2, "updatedAt" = $3 WHERE id = $1`,
				id, "archives/"+strconv.Itoa(collection.ID)+"/"+strconv.Itoa(id)+"."+extension, now)
			if err != nil {
				return err
			}
		}
		return searchindex.Refresh(ctx, tx, []int{id})
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	// postLink didn't wait for the folder, nor fail when it couldn't be made.
	if err := h.Storage.CreateFolder(ctx, "archives/"+strconv.Itoa(created.CollectionID)); err != nil {
		slog.Error("could not create the collection's folder", "collectionId", created.CollectionID, "error", err)
	}

	h.Analytics.Capture(r, user.ID, user.ShareUsageAnalytics, "link_created", map[string]any{"type": created.Type})
	httpx.Response(w, http.StatusOK, created)
}

// isDuplicate tells whether a user who turned on preventDuplicateLinks
// already has url in a collection they own, with or without "www.".
func (h *Handler) isDuplicate(ctx context.Context, userID int, url string) (bool, error) {
	var prevent bool
	if err := h.Pool.QueryRow(ctx, `SELECT "preventDuplicateLinks" FROM "User" WHERE id = $1`, userID).Scan(&prevent); err != nil || !prevent {
		return false, err
	}

	url = strings.TrimRight(strings.TrimSpace(url), "/")
	withWWW, withoutWWW := url, url
	if strings.Contains(url, "://www.") {
		withoutWWW = strings.Replace(url, "://www.", "://", 1)
	} else {
		withWWW = strings.Replace(url, "://", "://www.", 1)
	}

	var exists bool
	err := h.Pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId"
		WHERE (l.url = $1 OR l.url = $2) AND c."ownerId" = $3)`, withWWW, withoutWWW, userID).Scan(&exists)
	return exists, err
}

// setCollection is lib/api/setCollection.ts: the collection a new link goes
// into, nil when the user may not add links to the one asked for.
func (h *Handler) setCollection(ctx context.Context, userID int, id float64, name string) (*models.Collection, error) {
	if id != 0 {
		collectionID, ok, err := prismaID(id)
		if !ok {
			return nil, err
		}
		var c models.Collection
		err = h.Pool.QueryRow(ctx, `SELECT `+models.CollectionColumns+` FROM "Collection" c WHERE c.id = $1`, collectionID).Scan(c.Dest()...)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		access, err := api.CollectionPermission(ctx, h.Pool, userID, collectionID)
		if err != nil || access == nil || !access.CanCreate(userID) {
			return nil, err
		}
		return &c, nil
	}

	if name != "" && name != "Unorganized" {
		return h.createCollection(ctx, userID, strings.TrimSpace(name), true)
	}

	var c models.Collection
	err := h.Pool.QueryRow(ctx, `SELECT `+models.CollectionColumns+` FROM "Collection" c
		WHERE c.name = 'Unorganized' AND c."ownerId" = $1 AND c."parentId" IS NULL ORDER BY c.id LIMIT 1`, userID).Scan(c.Dest()...)
	if err == nil {
		return &c, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	// Asked for by name, it joins the user's collection order; made up as
	// the default, it doesn't.
	return h.createCollection(ctx, userID, "Unorganized", name != "")
}

func (h *Handler) createCollection(ctx context.Context, userID int, name string, ordered bool) (*models.Collection, error) {
	var c models.Collection
	err := pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		now := h.now()
		err := tx.QueryRow(ctx, `INSERT INTO "Collection" AS c (name, "ownerId", "createdById", "createdAt", "updatedAt")
			VALUES ($1, $2, $2, $3, $3) RETURNING `+models.CollectionColumns, name, userID, now).Scan(c.Dest()...)
		if err != nil || !ordered {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE "User" SET "collectionOrder" = array_append("collectionOrder", $2), "updatedAt" = $3 WHERE id = $1`,
			userID, c.ID, now)
		return err
	})
	return &c, err
}

// nextCollectionOrder is the order that puts a new link at the top of its
// collection, which is read highest first.
func nextCollectionOrder(ctx context.Context, q api.Querier, collectionID int) (float64, error) {
	var top float64
	err := q.QueryRow(ctx, `SELECT "collectionOrder" FROM "Link" WHERE "collectionId" = $1 ORDER BY "collectionOrder" DESC LIMIT 1`,
		collectionID).Scan(&top)
	if errors.Is(err, pgx.ErrNoRows) {
		return collectionOrderStep, nil
	}
	return top + collectionOrderStep, err
}

// connectTags is Prisma's connectOrCreate of tags by name for ownerID, one
// after the other, so a name given twice is one tag.
func connectTags(ctx context.Context, q api.Querier, now time.Time, linkID, ownerID int, names []string) error {
	for _, name := range names {
		var tagID int
		err := q.QueryRow(ctx, `WITH created AS (
				INSERT INTO "Tag" (name, "ownerId", "createdAt", "updatedAt") VALUES ($1, $2, $3, $3)
				ON CONFLICT (name, "ownerId") DO NOTHING RETURNING id)
			SELECT id FROM created UNION ALL SELECT id FROM "Tag" WHERE name = $1 AND "ownerId" = $2 LIMIT 1`,
			name, ownerID, now).Scan(&tagID)
		if err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `INSERT INTO "_LinkToTag" ("A", "B") VALUES ($1, $2) ON CONFLICT DO NOTHING`, linkID, tagID); err != nil {
			return err
		}
	}
	return nil
}

// withoutTags and scalars are a models.Link without the relations a
// controller didn't include: a field of the outer struct takes the JSON name
// from the embedded Link's, and nil leaves it out.
type withoutTags struct {
	models.Link
	Tags *struct{} `json:"tags,omitempty"`
}

type scalars struct {
	models.Link
	Tags       *struct{} `json:"tags,omitempty"`
	Collection *struct{} `json:"collection,omitempty"`
}
