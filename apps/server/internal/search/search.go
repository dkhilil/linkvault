// Package search lists and searches links: /api/v1/search for the signed-in
// user and /api/v1/public/collections/links for public collections (the
// former searchLinks controller).
//
// Without a search query the lists are what searchLinks returned, odd
// filter combinations included. Searching moved from Meilisearch to
// PostgreSQL full-text search over Link."searchVector" (see the migration
// postgres_search), which changes what a query finds:
//   - a token without ASCII punctuation is a word and finds links holding a
//     word that starts with it, in any case and with or without accents;
//   - a token with ASCII punctuation (c++, 100%, #1, wikipedia.org) is
//     looked up as typed (case-insensitively) in the name, URL, description,
//     page description, page text, tags and collection name;
//   - every token has to match, and results come in the requested order,
//     not by relevance, paged by link id like the lists without a query;
//   - filters (name:, tag:, before:, ...) mean what they meant as
//     Meilisearch filters.
//
// Links whose search vector hasn't been written yet (by searchindex.Refresh
// or the worker) are found by literal tokens and filters, not by words.
package search

import (
	"context"
	"errors"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/models"
)

// Handler serves the link lists.
type Handler struct {
	*api.Deps
	filterLimit float64 // Number(SEARCH_FILTER_LIMIT), see ParseTokens
}

// Register adds the routes to mux.
func (h *Handler) Register(mux *http.ServeMux) {
	h.filterLimit = js.Number(os.Getenv("SEARCH_FILTER_LIMIT"))
	api.Handle(mux, "/api/v1/search", api.Methods{"GET": h.search})
	api.Handle(mux, "/api/v1/public/collections/links", api.Methods{"GET": h.publicLinks})
}

// Values of LinkRequestQuery.sort; anything else is newest first.
const (
	sortDateOldestFirst = 1
	sortNameAZ          = 2
	sortNameZA          = 3
	sortCustom          = 4
)

// listQuery is LinkRequestQuery as the routes converted it. The routes left
// out cursor, collectionId and tagId when falsy, so those only count when
// truthy (see truthy).
type listQuery struct {
	sort         float64
	cursor       float64
	collectionID float64
	tagID        float64
	pinnedOnly   bool
	search       string
	userID       int  // 0 for public lists
	publicOnly   bool // only links of public collections, no user's access
}

// parseQuery converts the query string like the Next.js routes did. It
// fails where the routes handed Prisma a value it rejects (a number beyond
// 32 bits, a repeated searchQueryString), which answered 500.
func parseQuery(r *http.Request, withTag bool) (listQuery, error) {
	q := listQuery{
		sort:         api.QueryNumber(r, "sort"),
		cursor:       api.QueryNumber(r, "cursor"),
		collectionID: api.QueryNumber(r, "collectionId"),
	}
	if withTag {
		q.tagID = api.QueryNumber(r, "tagId")
	}
	pinned, _ := api.QueryString(r, "pinnedOnly")
	q.pinnedOnly = pinned == "true"

	if values := r.URL.Query()["searchQueryString"]; len(values) > 1 {
		return q, errors.New("searchQueryString is repeated")
	} else if len(values) == 1 {
		q.search = strings.ToValidUTF8(values[0], "\uFFFD")
	}
	for _, n := range []float64{q.cursor, q.collectionID, q.tagID} {
		if truthy(n) && !api.PrismaRange(n) {
			return q, errors.New("a link list parameter is not a 32-bit integer")
		}
	}
	return q, nil
}

// truthy is a number's truthiness in JavaScript.
func truthy(n float64) bool { return n != 0 && !math.IsNaN(n) }

func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	q, err := parseQuery(r, true)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	q.userID = user.ID
	h.respond(w, r, q)
}

func (h *Handler) publicLinks(w http.ResponseWriter, r *http.Request) {
	q, err := parseQuery(r, false)
	if !truthy(q.collectionID) {
		httpx.Response(w, http.StatusBadRequest, "Please choose a valid collection.")
		return
	}
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	q.publicOnly = true
	h.respond(w, r, q)
}

func (h *Handler) respond(w http.ResponseWriter, r *http.Request, q listQuery) {
	links, err := h.list(r.Context(), q)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	var nextCursor *int
	if len(links) == h.Config.PaginationTake {
		nextCursor = &links[len(links)-1].ID
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"data":    map[string]any{"links": links, "nextCursor": nextCursor},
		"success": true,
		"message": "Success",
	})
}

// list returns one page of links.
func (h *Handler) list(ctx context.Context, q listQuery) ([]models.Link, error) {
	var where []string
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}

	if !q.publicOnly {
		ids, err := api.AccessibleCollectionIDs(ctx, h.Pool, q.userID)
		if err != nil {
			return nil, err
		}
		where = append(where, `l."collectionId" = ANY(`+arg(ids.Accessible)+`)`)
	}
	if truthy(q.collectionID) {
		where = append(where, intEquals("c.id", q.collectionID, arg))
	}
	if q.publicOnly {
		where = append(where, `c."isPublic"`)
	}
	// searchLinks matched OR(tagged, pinned): Prisma leaves out the empty
	// condition "pinned" was without pinnedOnly, so tagId filters on its
	// own, and both together match either.
	var either []string
	if truthy(q.tagID) {
		either = append(either, `EXISTS (SELECT 1 FROM "_LinkToTag" lt WHERE lt."A" = l.id AND `+intEquals(`lt."B"`, q.tagID, arg)+`)`)
	}
	if q.pinnedOnly && q.userID != 0 {
		either = append(either, `EXISTS (SELECT 1 FROM "_PinnedLinks" p WHERE p."A" = l.id AND p."B" = `+arg(q.userID)+`)`)
	}
	if len(either) > 0 {
		where = append(where, "("+strings.Join(either, " OR ")+")")
	}

	if q.search != "" {
		conditions, err := tokenConditions(ctx, h.Pool, ParseTokens(q.search, h.filterLimit), q.userID, arg)
		if err != nil {
			return nil, err
		}
		where = append(where, conditions...)
	}

	o := orderFor(q)
	take := h.Config.PaginationTake
	limit := take
	if truthy(q.cursor) {
		where = append(where, intCondition(q.cursor, o.from, arg))
		limit = take + 1
	}
	if len(where) == 0 {
		where = append(where, "true")
	}

	links, err := models.LoadLinks(ctx, h.Pool, models.LinkQuery{
		Where:    strings.Join(where, " AND "),
		Args:     args,
		OrderBy:  o.by,
		Limit:    limit,
		PinnedBy: q.userID,
	})
	if err != nil {
		return nil, err
	}
	if truthy(q.cursor) && len(links) > 0 {
		// Prisma skipped the first row from the cursor's position on. In the
		// name orders it placed the cursor among the rows it fetched, finding
		// nothing when the cursor link itself wasn't one of them.
		if o.cursorListed && float64(links[0].ID) != q.cursor {
			links = links[:0]
		} else {
			links = links[1:]
		}
	}
	if links == nil {
		links = []models.Link{}
	}
	return links, nil
}

// intEquals compares column to an Int filter value: a fraction matches
// nothing, as with Prisma.
func intEquals(column string, n float64, arg func(any) string) string {
	return intCondition(n, func(p string) string { return column + " = " + p }, arg)
}

func intCondition(n float64, condition func(param string) string, arg func(any) string) string {
	if !api.PrismaInt(n) {
		return "false"
	}
	return condition(arg(int(n)))
}

type order struct {
	by string
	// from is Prisma's cursor condition for a cursor link id: the rows from
	// the cursor's position in the order on, none when it doesn't exist.
	from func(cursor string) string
	// cursorListed: the cursor link has to be among the rows.
	cursorListed bool
}

// orderFor is searchLinks' orderBy. Prisma left links with equal names in
// whatever order PostgreSQL's sort returned them, which could change from
// one page to the next; they are ordered by id here, so pages never overlap.
func orderFor(q listQuery) order {
	cursorLink := func(cond string) func(string) string {
		return func(cursor string) string {
			return `EXISTS (SELECT 1 FROM "Link" k WHERE k.id = ` + cursor + ` AND (` + cond + `))`
		}
	}
	switch {
	case q.sort == sortDateOldestFirst:
		return order{by: "l.id ASC", from: cursorLink("l.id >= k.id")}
	case q.sort == sortNameAZ:
		return order{by: "l.name ASC, l.id ASC", from: cursorLink("l.name > k.name OR (l.name = k.name AND l.id >= k.id)"), cursorListed: true}
	case q.sort == sortNameZA:
		return order{by: "l.name DESC, l.id ASC", from: cursorLink("l.name < k.name OR (l.name = k.name AND l.id >= k.id)"), cursorListed: true}
	// A link's custom order only places it among the links of its
	// collection, so it applies when one collection is listed.
	case q.sort == sortCustom && truthy(q.collectionID):
		return order{by: `l."collectionOrder" DESC, l.id DESC`,
			from: cursorLink(`l."collectionOrder" < k."collectionOrder" OR (l."collectionOrder" = k."collectionOrder" AND l.id <= k.id)`)}
	}
	return order{by: "l.id DESC", from: cursorLink("l.id <= k.id")}
}

// tokenConditions are the conditions of a search query's tokens, all of
// which have to hold.
func tokenConditions(ctx context.Context, q api.Querier, tokens []Token, userID int, arg func(any) string) ([]string, error) {
	var conditions, words, literals []string
	for _, t := range tokens {
		switch {
		case t.Field != General:
			if c := filterCondition(t, userID, arg); c != "" {
				conditions = append(conditions, c)
			}
		case t.Value == "":
		case Literal(t.Value):
			literals = append(literals, t.Value)
		default:
			words = append(words, t.Value)
		}
	}

	if len(words) > 0 {
		queries, err := wordQueries(ctx, q, words)
		if err != nil {
			return nil, err
		}
		var matched []string
		for i, query := range queries {
			if query == "" {
				// Nothing in it is indexed as a word (a lone symbol or
				// emoji), so look for it as typed.
				literals = append(literals, words[i])
			} else {
				matched = append(matched, query)
			}
		}
		if len(matched) > 0 {
			conditions = append(conditions, `l."searchVector" @@ `+arg(strings.Join(matched, " & "))+`::tsquery`)
		}
	}

	for _, v := range literals {
		p := arg("%" + escapeLike(v) + "%")
		conditions = append(conditions, `(l.name ILIKE `+p+` OR l.url ILIKE `+p+` OR l.description ILIKE `+p+
			` OR l."metaDescription" ILIKE `+p+` OR l."textContent" ILIKE `+p+` OR c.name ILIKE `+p+
			` OR EXISTS (SELECT 1 FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B" WHERE lt."A" = l.id AND t.name ILIKE `+p+`))`)
	}
	return conditions, nil
}

// Literal reports whether a general search token is looked up as typed
// rather than as words: whether it has ASCII punctuation, which
// link_search_words turns into spaces in the search vector.
func Literal(token string) bool {
	for _, c := range []byte(token) {
		if (c >= '!' && c <= '/') || (c >= ':' && c <= '@') || (c >= '[' && c <= '`') || (c >= '{' && c <= '~') {
			return true
		}
	}
	return false
}

// wordQueries turns each word into a tsquery matching its lexemes as
// prefixes, built by the same functions as the search vector so both sides
// fold case, accents and symbols alike; "" when it has no lexeme.
func wordQueries(ctx context.Context, q api.Querier, words []string) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT coalesce((
			SELECT string_agg('''' || replace(replace(lexeme, '\', '\\'), '''', '''''') || ''':*', ' & ')
			FROM unnest(to_tsvector('simple', link_search_words(w)))), '')
		FROM unnest($1::text[]) WITH ORDINALITY AS t(w, n) ORDER BY n`, words)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// filterCondition is buildMeiliFilters for one token: "" when the token
// filters nothing (pinned: or public: with another value, an invalid date).
func filterCondition(t Token, userID int, arg func(any) string) string {
	equals := func(column string) string { return "lower(" + column + ") = lower(" + arg(t.Value) + ")" }
	var c string
	switch t.Field {
	case "url":
		c = equals("l.url")
	case "name":
		c = equals("l.name")
	case "description":
		c = equals("l.description")
	case "type":
		c = equals("l.type")
	case "collection":
		c = equals("c.name")
	case "tag":
		c = `EXISTS (SELECT 1 FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B" WHERE lt."A" = l.id AND ` + equals("t.name") + `)`
	case "pinned":
		if t.Value != "true" && t.Value != "false" {
			return ""
		}
		// Public lists have no user, so nothing is pinned.
		c = `EXISTS (SELECT 1 FROM "_PinnedLinks" p WHERE p."A" = l.id AND p."B" = ` + arg(userID) + `)`
		if t.Value == "false" {
			c = "NOT " + c
		}
	case "public":
		if t.Value != "true" {
			return ""
		}
		c = `c."isPublic"`
	case "before", "after":
		at, ok := parseDate(t.Value, time.Local)
		if !ok {
			return ""
		}
		op := "<"
		if t.Field == "after" {
			op = ">"
		}
		c = `l."createdAt" ` + op + ` ` + arg(at.UTC()) + `::timestamp`
	}
	if t.Negative {
		// Meilisearch's NOT also matched documents without the field.
		return "NOT coalesce(" + c + ", false)"
	}
	return c
}
