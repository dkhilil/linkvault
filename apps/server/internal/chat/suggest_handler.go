package chat

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	neturl "net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dkhilil/linkvault/apps/server/internal/api"
	"github.com/dkhilil/linkvault/apps/server/internal/httpx"
	"github.com/dkhilil/linkvault/apps/server/internal/js"
	"github.com/dkhilil/linkvault/apps/server/internal/links"
	"github.com/dkhilil/linkvault/apps/server/internal/safefetch"
)

// recentFiled is how far back the list of automatically filed links goes.
const recentFiled = 14 * 24 * time.Hour

func (h *Handler) registerSuggestions(mux *http.ServeMux) {
	api.Handle(mux, "/api/v1/links/{id}/suggestion", api.Methods{"GET": h.linkSuggestion})
	api.Handle(mux, "/api/v1/links/{id}/suggestion/apply", api.Methods{"POST": h.applySuggestion})
	api.Handle(mux, "/api/v1/links/{id}/suggestion/undo", api.Methods{"POST": h.undoFiling})
	api.Handle(mux, "/api/v1/links/{id}/suggest", api.Methods{"POST": h.suggestLink})
	api.Handle(mux, "/api/v1/autofile/suggest", api.Methods{"POST": h.suggestPage})
	api.Handle(mux, "/api/v1/autofile/recent", api.Methods{"GET": h.recentlyFiled})
}

func (h *Handler) suggestionsEnabled(w http.ResponseWriter) bool {
	if !h.Provider.Settings.Enabled() {
		httpx.Response(w, http.StatusNotFound, "Suggestions are not configured on this server.")
		return false
	}
	return true
}

// LinkSuggestion is a link's suggestion as the API shows it.
type LinkSuggestion struct {
	Status      string                `json:"status"`
	Collections []SuggestedCollection `json:"collections"`
	Tags        []SuggestedTag        `json:"tags"`
	// FiledFrom and AddedTags are set while the link is filed
	// automatically: where it came from and the tags filing added.
	FiledFrom *SuggestedCollection `json:"filedFrom"`
	AddedTags []SuggestedTag       `json:"addedTags"`
	UpdatedAt js.Time              `json:"updatedAt"`
}

type storedSuggestion struct {
	LinkSuggestion
	collectionIDs, tagIDs, addedTagIDs []int
	filedFromID                        *int
}

// ownedLink is the link at path {id} when the user owns its collection (only
// an owner can move links), with that collection; ok is false once the
// response is written.
func (h *Handler) ownedLink(w http.ResponseWriter, r *http.Request, userID int) (linkID, collectionID int, ok bool) {
	n := js.Number(r.PathValue("id"))
	if !api.PrismaRange(n) || !api.PrismaInt(n) || n <= 0 {
		httpx.Response(w, http.StatusUnauthorized, "Please choose a valid link.")
		return 0, 0, false
	}
	access, err := api.LinkPermission(r.Context(), h.Pool, int(n))
	if err != nil {
		httpx.ServerError(w, r, err)
		return 0, 0, false
	}
	if access == nil || access.OwnerID != userID {
		httpx.Response(w, http.StatusUnauthorized, "Collection is not accessible.")
		return 0, 0, false
	}
	return int(n), access.ID, true
}

// load reads the link's suggestion, nil when it has none, with the
// collections and tags that still exist and belong to ownerID.
func (h *Handler) load(ctx context.Context, linkID, ownerID int) (*storedSuggestion, error) {
	var s storedSuggestion
	err := h.Pool.QueryRow(ctx, `SELECT status, "collectionIds", "tagIds", "filedFromId", "addedTagIds", "updatedAt"
		FROM "LinkSuggestion" WHERE "linkId" = $1`, linkID).
		Scan(&s.Status, &s.collectionIDs, &s.tagIDs, &s.filedFromID, &s.addedTagIDs, &s.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	targets, err := ownTargets(ctx, h.Pool, ownerID)
	if err != nil {
		return nil, err
	}
	byID := map[int]SuggestedCollection{}
	for _, t := range targets {
		byID[t.ID] = SuggestedCollection{ID: t.ID, Name: t.Name, Path: t.Path}
	}
	s.Collections = []SuggestedCollection{}
	for _, id := range s.collectionIDs {
		if c, ok := byID[id]; ok {
			s.Collections = append(s.Collections, c)
		}
	}
	if s.Status == statusFiled && s.filedFromID != nil {
		var from SuggestedCollection
		err := h.Pool.QueryRow(ctx, `SELECT id, name, name FROM "Collection" WHERE id = $1 AND "ownerId" = $2`,
			*s.filedFromID, ownerID).Scan(&from.ID, &from.Name, &from.Path)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if err == nil {
			s.FiledFrom = &from
		}
	}
	tagIDs := append(append([]int{}, s.tagIDs...), s.addedTagIDs...)
	rows, err := h.Pool.Query(ctx, `SELECT id, name FROM "Tag" WHERE id = ANY($1) AND "ownerId" = $2`, tagIDs, ownerID)
	if err != nil {
		return nil, err
	}
	names := map[int]string{}
	for rows.Next() {
		var id int
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return nil, err
		}
		names[id] = name
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	pick := func(ids []int) []SuggestedTag {
		out := []SuggestedTag{}
		for _, id := range ids {
			if name, ok := names[id]; ok {
				out = append(out, SuggestedTag{ID: id, Name: name})
			}
		}
		return out
	}
	s.Tags = pick(s.tagIDs)
	s.AddedTags = []SuggestedTag{}
	if s.Status == statusFiled {
		s.AddedTags = pick(s.addedTagIDs)
	}
	return &s, nil
}

// linkSuggestion is GET /api/v1/links/{id}/suggestion: the link's
// suggestion, null until there is one.
func (h *Handler) linkSuggestion(w http.ResponseWriter, r *http.Request) {
	if !h.suggestionsEnabled(w) {
		return
	}
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	linkID, _, ok := h.ownedLink(w, r, user.ID)
	if !ok {
		return
	}
	s, err := h.load(r.Context(), linkID, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if s == nil {
		httpx.Response(w, http.StatusOK, nil)
		return
	}
	httpx.Response(w, http.StatusOK, s.LinkSuggestion)
}

type applyRequest struct {
	CollectionID int   `json:"collectionId"`
	TagIDs       []int `json:"tagIds"`
}

// applySuggestion is POST /api/v1/links/{id}/suggestion/apply: the link
// moves to one of the user's collections, usually a suggested one, and gets
// the tags given (the user's own).
func (h *Handler) applySuggestion(w http.ResponseWriter, r *http.Request) {
	if !h.suggestionsEnabled(w) {
		return
	}
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	linkID, from, ok := h.ownedLink(w, r, user.ID)
	if !ok {
		return
	}
	var req applyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		httpx.Response(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	ctx := r.Context()
	var owned bool
	err := h.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM "Collection" WHERE id = $1 AND "ownerId" = $2)`,
		req.CollectionID, user.ID).Scan(&owned)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if !owned {
		httpx.Response(w, http.StatusUnauthorized, "You can't move a link to/from a collection you don't own.")
		return
	}
	var ownTags int
	if err := h.Pool.QueryRow(ctx, `SELECT count(*) FROM "Tag" WHERE id = ANY($1) AND "ownerId" = $2`,
		req.TagIDs, user.ID).Scan(&ownTags); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if ownTags != len(unique(req.TagIDs)) {
		httpx.Response(w, http.StatusBadRequest, "Tag not found.")
		return
	}
	if _, err := links.Move(ctx, h.Pool, h.Storage, h.now(), linkID, from, req.CollectionID, req.TagIDs, nil); err != nil {
		if errors.Is(err, links.ErrMoved) {
			httpx.Response(w, http.StatusConflict, "The link was changed meanwhile; try again.")
			return
		}
		httpx.ServerError(w, r, err)
		return
	}
	if _, err := h.Pool.Exec(ctx, `UPDATE "LinkSuggestion" SET status = $2, "addedTagIds" = '{}', "updatedAt" = $3 WHERE "linkId" = $1`,
		linkID, statusApplied, h.now()); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, map[string]int{"collectionId": req.CollectionID})
}

// undoFiling is POST /api/v1/links/{id}/suggestion/undo: a link filed
// automatically goes back where it came from, without the tags filing added.
func (h *Handler) undoFiling(w http.ResponseWriter, r *http.Request) {
	if !h.suggestionsEnabled(w) {
		return
	}
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	linkID, current, ok := h.ownedLink(w, r, user.ID)
	if !ok {
		return
	}
	ctx := r.Context()
	s, err := h.load(ctx, linkID, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if s == nil || s.Status != statusFiled {
		httpx.Response(w, http.StatusConflict, "This link wasn't filed automatically.")
		return
	}
	if s.FiledFrom == nil {
		httpx.Response(w, http.StatusConflict, "The collection it came from no longer exists.")
		return
	}
	if _, err := links.Move(ctx, h.Pool, h.Storage, h.now(), linkID, current, s.FiledFrom.ID, nil, s.addedTagIDs); err != nil {
		if errors.Is(err, links.ErrMoved) {
			httpx.Response(w, http.StatusConflict, "The link was changed meanwhile; try again.")
			return
		}
		httpx.ServerError(w, r, err)
		return
	}
	if _, err := h.Pool.Exec(ctx, `UPDATE "LinkSuggestion" SET status = $2, "addedTagIds" = '{}', "updatedAt" = $3 WHERE "linkId" = $1`,
		linkID, statusUndone, h.now()); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, map[string]int{"collectionId": s.FiledFrom.ID})
}

type pageRequest struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	Text  string `json:"text"`
}

// PageSuggestion answers POST /api/v1/autofile/suggest.
type PageSuggestion struct {
	Suggestion
	URL   string `json:"url"`
	Title string `json:"title"`
	// Saved is the user's link with this address, if they saved it before.
	Saved *SavedLink `json:"saved"`
}

type SavedLink struct {
	ID         int                 `json:"id"`
	Collection SuggestedCollection `json:"collection"`
}

var urlInText = regexp.MustCompile(`https?://[^\s<>"']+`)

// suggestPage is POST /api/v1/autofile/suggest: where a page that is about
// to be saved (shared to the web app from another app) could go. The
// address is url, or the first one in text, as Android apps often share
// "Title https://...".
func (h *Handler) suggestPage(w http.ResponseWriter, r *http.Request) {
	if !h.suggestionsEnabled(w) {
		return
	}
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	var req pageRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		httpx.Response(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	address := strings.TrimSpace(req.URL)
	if address == "" {
		address = urlInText.FindString(req.Text)
	}
	if u, err := neturl.Parse(address); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		httpx.Response(w, http.StatusBadRequest, "No web address to save.")
		return
	}
	text := strings.TrimSpace(strings.Replace(req.Text, address, "", 1))
	title := strings.TrimSpace(req.Title)
	ctx := r.Context()
	if title == "" && h.Fetch != nil && h.Fetch.IsURLSafe(ctx, address) {
		title = fetchTitle(ctx, h.Fetch, address)
	}
	if title == "" && text != "" && len([]rune(text)) <= 200 {
		// What apps share besides the address is usually its title.
		title, text = text, ""
	}

	s, err := suggest(ctx, h.Pool, h.Provider, user.ID, 0, 0, linkText{Name: title, URL: address, Description: text})
	if err != nil {
		suggestFailed(w, r, err)
		return
	}
	out := PageSuggestion{Suggestion: s, URL: address, Title: title}
	out.Saved, err = h.savedLink(ctx, user.ID, address)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, out)
}

// suggestLink is POST /api/v1/links/{id}/suggest: where one of the user's
// links could go, worked out now for a link in any collection (the edit
// form's Suggest button). Nothing is stored or moved.
func (h *Handler) suggestLink(w http.ResponseWriter, r *http.Request) {
	if !h.suggestionsEnabled(w) {
		return
	}
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	linkID, _, ok := h.ownedLink(w, r, user.ID)
	if !ok {
		return
	}
	ctx := r.Context()
	var l linkText
	err := h.Pool.QueryRow(ctx, `SELECT name, COALESCE(url, ''), description, COALESCE("metaDescription", ''), COALESCE("textContent", '')
		FROM "Link" WHERE id = $1`, linkID).Scan(&l.Name, &l.URL, &l.Description, &l.MetaDescription, &l.Text)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	s, err := suggest(ctx, h.Pool, h.Provider, user.ID, linkID, 0, l)
	if err != nil {
		suggestFailed(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, s)
}

// suggestFailed answers a suggestion that couldn't be made: 502 when the
// model provider failed, which the user can retry.
func suggestFailed(w http.ResponseWriter, r *http.Request, err error) {
	var provider *ProviderError
	if errors.As(err, &provider) {
		slog.Error("a suggestion request to the model provider failed", "error", err)
		httpx.Response(w, http.StatusBadGateway, "The model provider failed; try again later.")
		return
	}
	httpx.ServerError(w, r, err)
}

// fetchTitle is the page's title, "" if it takes more than a few seconds:
// the share screen is waiting for it.
func fetchTitle(ctx context.Context, fetch *safefetch.Client, address string) string {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	title, _ := safefetch.TitleAndHeaders(ctx, fetch, address, "")
	return title
}

// savedLink is the user's own link with this address (ignoring a trailing
// slash and www.), as the duplicate check on saving compares them.
func (h *Handler) savedLink(ctx context.Context, userID int, url string) (*SavedLink, error) {
	url = strings.TrimRight(url, "/")
	withWWW, withoutWWW := url, url
	if strings.Contains(url, "://www.") {
		withoutWWW = strings.Replace(url, "://www.", "://", 1)
	} else {
		withWWW = strings.Replace(url, "://", "://www.", 1)
	}
	var s SavedLink
	err := h.Pool.QueryRow(ctx, `SELECT l.id, c.id, c.name FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId"
		WHERE c."ownerId" = $1 AND rtrim(l.url, '/') = ANY($2) ORDER BY l.id DESC LIMIT 1`,
		userID, []string{withWWW, withoutWWW}).Scan(&s.ID, &s.Collection.ID, &s.Collection.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s.Collection.Path = s.Collection.Name
	return &s, nil
}

// FiledLink is a link filed automatically, for GET /api/v1/autofile/recent.
type FiledLink struct {
	ID         int                 `json:"id"`
	Name       string              `json:"name"`
	URL        string              `json:"url"`
	Collection SuggestedCollection `json:"collection"`
	FiledAt    js.Time             `json:"filedAt"`
}

// recentlyFiled is GET /api/v1/autofile/recent: the user's links filed
// automatically out of Unorganized in the last two weeks and not undone or
// moved since, newest first. Links a sort run filed out of another
// collection keep their Undo in their details but aren't listed here,
// under Unorganized.
func (h *Handler) recentlyFiled(w http.ResponseWriter, r *http.Request) {
	if !h.suggestionsEnabled(w) {
		return
	}
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	rows, err := h.Pool.Query(r.Context(), `
		SELECT l.id, l.name, COALESCE(l.url, ''), c.id, c.name, g."updatedAt"
		FROM "LinkSuggestion" g
		JOIN "Link" l ON l.id = g."linkId"
		JOIN "Collection" c ON c.id = l."collectionId"
		JOIN "Collection" f ON f.id = g."filedFromId" AND f.name = 'Unorganized' AND f."parentId" IS NULL
		WHERE g.status = $1 AND c."ownerId" = $2 AND g."updatedAt" > $3 AND l."collectionId" = g."collectionIds"[1]
		ORDER BY g."updatedAt" DESC, l.id DESC
		LIMIT 50`, statusFiled, user.ID, h.now().Add(-recentFiled))
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	filed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (FiledLink, error) {
		var f FiledLink
		err := row.Scan(&f.ID, &f.Name, &f.URL, &f.Collection.ID, &f.Collection.Name, &f.FiledAt)
		f.Collection.Path = f.Collection.Name
		return f, err
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	targets, err := ownTargets(r.Context(), h.Pool, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	paths := map[int]string{}
	for _, t := range targets {
		paths[t.ID] = t.Path
	}
	for i := range filed {
		if p, ok := paths[filed[i].Collection.ID]; ok {
			filed[i].Collection.Path = p
		}
	}
	httpx.Response(w, http.StatusOK, filed)
}

func (h *Handler) now() time.Time { return h.Now().UTC().Truncate(time.Millisecond) }

func unique(ids []int) map[int]bool {
	m := make(map[int]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	return m
}
