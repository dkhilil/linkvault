package collections

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/models"
)

type publicCollection struct {
	models.Collection
	Members []memberWithUser `json:"members"`
	Count   linkCount        `json:"_count"`
}

// publicCollection is getPublicCollection: a public collection with its
// members, for anyone.
func (h *Handler) publicCollection(w http.ResponseWriter, r *http.Request) {
	id := js.Number(r.PathValue("id"))
	if !api.PrismaRange(id) {
		httpx.ServerError(w, r, errors.New("collection id is not a 32-bit integer"))
		return
	}
	if !api.PrismaInt(id) {
		httpx.Response(w, http.StatusBadRequest, "Collection not found.")
		return
	}
	ctx := r.Context()

	var c publicCollection
	err := h.Pool.QueryRow(ctx, `
		SELECT `+models.CollectionColumns+`, (SELECT count(*) FROM "Link" l WHERE l."collectionId" = c.id)
		FROM "Collection" c WHERE c.id = $1 AND c."isPublic"`, int(id)).Scan(append(c.Dest(), &c.Count.Links)...)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Response(w, http.StatusBadRequest, "Collection not found.")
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

// publicLink is the public getLinkById: a link of a public collection, or
// null.
func (h *Handler) publicLink(w http.ResponseWriter, r *http.Request) {
	id := js.Number(r.PathValue("id"))
	if id != id || id == 0 {
		httpx.Response(w, http.StatusUnauthorized, "Please choose a valid link.")
		return
	}
	if !api.PrismaRange(id) {
		httpx.ServerError(w, r, errors.New("link id is not a 32-bit integer"))
		return
	}
	if !api.PrismaInt(id) {
		httpx.Response(w, http.StatusOK, nil)
		return
	}
	links, err := models.LoadLinks(r.Context(), h.Pool, models.LinkQuery{Where: `l.id = $1 AND c."isPublic"`, Args: []any{int(id)}, WithText: true})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if len(links) == 0 {
		httpx.Response(w, http.StatusOK, nil)
		return
	}
	httpx.Response(w, http.StatusOK, links[0])
}

type countedTag struct {
	models.Tag
	Count linkCount `json:"_count"`
}

// publicTags is getTags for a public collection: the tags of its links by
// name, each with its number of links.
func (h *Handler) publicTags(w http.ResponseWriter, r *http.Request) {
	id := api.QueryNumber(r, "collectionId")
	if id != id || id == 0 {
		httpx.Response(w, http.StatusBadRequest, "Please choose a valid collection.")
		return
	}
	if !api.PrismaRange(id) {
		httpx.ServerError(w, r, errors.New("collection id is not a 32-bit integer"))
		return
	}
	if !api.PrismaInt(id) {
		httpx.Response(w, http.StatusNotFound, "Collection not found.")
		return
	}
	ctx := r.Context()

	var collectionID int
	err := h.Pool.QueryRow(ctx, `SELECT id FROM "Collection" WHERE id = $1 AND "isPublic"`, int(id)).Scan(&collectionID)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Response(w, http.StatusNotFound, "Collection not found.")
		return
	}
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	sql := `SELECT ` + models.TagColumns + `, (SELECT count(*) FROM "_LinkToTag" c WHERE c."B" = t.id)
		FROM "Tag" t
		WHERE EXISTS (SELECT 1 FROM "_LinkToTag" lt JOIN "Link" l ON l.id = lt."A" WHERE lt."B" = t.id AND l."collectionId" = $1)`
	args := []any{collectionID}
	raw, _ := api.QueryString(r, "search")
	if search := normalizeSearch(raw); search != "" {
		like := "LIKE"
		// getTags searches case-insensitively when DATABASE_URL says postgresql.
		if strings.HasPrefix(h.Config.DatabaseURL, "postgresql") {
			like = "ILIKE"
		}
		// Like Prisma's contains, % and _ in the search stay wildcards.
		sql += ` AND t.name ` + like + ` '%' || $2 || '%'`
		args = append(args, search)
	}
	rows, err := h.Pool.Query(ctx, sql+` ORDER BY t.name ASC, t.id ASC`, args...)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	tags, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (countedTag, error) {
		var t countedTag
		err := row.Scan(append(t.Dest(), &t.Count.Links)...)
		return t, err
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if tags == nil {
		tags = []countedTag{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"data":    map[string]any{"tags": tags},
		"success": true,
		"message": "Success",
	})
}

// normalizeSearch decodes the search once more, as getTags did with
// decodeURIComponent, keeping it as is when it doesn't decode, and trims it.
func normalizeSearch(s string) string {
	if decoded, err := url.PathUnescape(s); err == nil && utf8.ValidString(decoded) {
		s = decoded
	}
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' })
}
