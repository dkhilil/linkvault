// Package tags serves /api/v1/tags: listing, creating, renaming, merging
// and deleting a user's tags.
package tags

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/searchindex"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// postTagSchema is PostTagSchema of packages/lib/schemaValidation.ts.
var postTagSchema = validate.Object(
	validate.Field{Name: "tags", Schema: validate.Array(validate.Object(
		validate.Field{Name: "label", Schema: validate.String().Trim().Max(50)},
		validate.Field{Name: "archiveAsScreenshot", Schema: validate.Nullish(validate.Bool())},
		validate.Field{Name: "archiveAsMonolith", Schema: validate.Nullish(validate.Bool())},
		validate.Field{Name: "archiveAsPDF", Schema: validate.Nullish(validate.Bool())},
		validate.Field{Name: "archiveAsReadable", Schema: validate.Nullish(validate.Bool())},
		validate.Field{Name: "archiveAsWaybackMachine", Schema: validate.Nullish(validate.Bool())},
	))},
)

// updateTagSchema is UpdateTagSchema.
var updateTagSchema = validate.Object(
	validate.Field{Name: "name", Schema: validate.String().Trim().Max(50)},
)

// tagBulkDeletionSchema is TagBulkDeletionSchema.
var tagBulkDeletionSchema = validate.Object(
	validate.Field{Name: "tagIds", Schema: validate.Array(validate.Number()).Min(1)},
)

// mergeTagsSchema is MergeTagsSchema.
var mergeTagsSchema = validate.Object(
	validate.Field{Name: "newTagName", Schema: validate.String().Trim().Max(50)},
	validate.Field{Name: "tagIds", Schema: validate.Array(validate.Number()).Min(1)},
)

// archiveColumns are the per-tag preservation settings, in schema order.
var archiveColumns = []string{"archiveAsScreenshot", "archiveAsMonolith", "archiveAsPDF", "archiveAsReadable", "archiveAsWaybackMachine"}

const tagColumns = `t.id, t.name, t."ownerId", t."archiveAsScreenshot", t."archiveAsMonolith", t."archiveAsPDF",
	t."archiveAsReadable", t."archiveAsWaybackMachine", t."createdAt", t."updatedAt"`

const linkCount = `(SELECT count(*) FROM "_LinkToTag" lt WHERE lt."B" = t.id)::int`

// Tag is a Tag row as Prisma returns it, with _count when it was included.
type Tag struct {
	ID                      int     `json:"id"`
	Name                    string  `json:"name"`
	OwnerID                 int     `json:"ownerId"`
	ArchiveAsScreenshot     *bool   `json:"archiveAsScreenshot"`
	ArchiveAsMonolith       *bool   `json:"archiveAsMonolith"`
	ArchiveAsPDF            *bool   `json:"archiveAsPDF"`
	ArchiveAsReadable       *bool   `json:"archiveAsReadable"`
	ArchiveAsWaybackMachine *bool   `json:"archiveAsWaybackMachine"`
	CreatedAt               js.Time `json:"createdAt"`
	UpdatedAt               js.Time `json:"updatedAt"`
	Count                   *Count  `json:"_count,omitempty"`
}

type Count struct {
	Links int `json:"links"`
}

func (t *Tag) fields() []any {
	return []any{&t.ID, &t.Name, &t.OwnerID, &t.ArchiveAsScreenshot, &t.ArchiveAsMonolith, &t.ArchiveAsPDF,
		&t.ArchiveAsReadable, &t.ArchiveAsWaybackMachine, &t.CreatedAt, &t.UpdatedAt}
}

// scanCounted reads tagColumns followed by linkCount.
func scanCounted(row pgx.Row) (Tag, error) {
	t := Tag{Count: &Count{}}
	err := row.Scan(append(t.fields(), &t.Count.Links)...)
	return t, err
}

type Handler struct {
	*api.Deps
}

func (h *Handler) Register(mux *http.ServeMux) {
	api.Handle(mux, "/api/v1/tags", api.Methods{"GET": h.list, "POST": h.upsert, "DELETE": h.bulkDelete})
	api.Handle(mux, "/api/v1/tags/merge", api.Methods{"PUT": h.merge})
	api.Handle(mux, "/api/v1/tags/{id}", api.Methods{"GET": h.get, "PUT": h.update, "DELETE": h.delete})
}

func (h *Handler) now() time.Time { return h.Now().UTC().Truncate(time.Millisecond) }

// body reads the request body like Next.js did before the route ran.
func body(w http.ResponseWriter, r *http.Request) (any, bool) {
	b, err := httpx.Body(w, r)
	if errors.Is(err, httpx.ErrInvalidJSON) {
		httpx.Response(w, http.StatusBadRequest, "Invalid JSON")
		return nil, false
	} else if err != nil {
		httpx.Response(w, http.StatusBadRequest, err.Error())
		return nil, false
	}
	return b, true
}

// prismaInt converts a number for an Int column like Prisma: fractions are
// dropped, and anything else outside 32 bits (NaN, infinities) is rejected,
// which the route answered with 500.
func prismaInt(f float64) (int, error) {
	f = math.Trunc(f)
	if !(f >= math.MinInt32 && f <= math.MaxInt32) {
		return 0, errors.New("not a 32-bit integer: " + strconv.FormatFloat(f, 'g', -1, 64))
	}
	return int(f), nil
}

func prismaInts(values []any) ([]int, error) {
	ids := make([]int, len(values))
	for i, v := range values {
		id, err := prismaInt(v.(float64))
		if err != nil {
			return nil, err
		}
		ids[i] = id
	}
	return ids, nil
}

// queryNumber is Number(req.query[name]) for a query value that is a
// string, or an array (NaN) when repeated; ok is false for a missing or
// empty value, which the routes treat as unset.
func queryNumber(r *http.Request, name string) (n float64, ok bool) {
	values := r.URL.Query()[name]
	switch {
	case len(values) == 0 || (len(values) == 1 && values[0] == ""):
		return 0, false
	case len(values) > 1:
		return math.NaN(), true
	}
	return js.Number(values[0]), true
}

// resetIndex marks links whose tags changed as updated, like Prisma did, and
// refreshes their search vectors so the change is searchable at once.
func resetIndex(ctx context.Context, q api.Querier, now time.Time, linkIDs []int) error {
	if len(linkIDs) == 0 {
		return nil
	}
	if _, err := q.Exec(ctx, `UPDATE "Link" SET "updatedAt" = $2 WHERE id = ANY($1)`, linkIDs, now); err != nil {
		return err
	}
	return searchindex.Refresh(ctx, q, linkIDs)
}

func collectIDs(rows pgx.Rows, err error) ([]int, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

// ---- GET /api/v1/tags

// Sort orders of TagSort in packages/types/global.ts.
const (
	sortDateOldestFirst  = 1
	sortNameAZ           = 2
	sortNameZA           = 3
	sortLinkCountHighLow = 4
	sortLinkCountLowHigh = 5
)

type orderKey struct {
	expr func(alias string) string
	desc bool
}

func column(name string) func(string) string {
	return func(alias string) string { return alias + "." + name }
}

func countOf(alias string) string {
	return `(SELECT count(*) FROM "_LinkToTag" WHERE "B" = ` + alias + `.id)`
}

func orderFor(sort float64) []orderKey {
	id := column("id")
	switch sort {
	case sortDateOldestFirst:
		return []orderKey{{id, false}}
	case sortNameAZ:
		return []orderKey{{column("name"), false}, {id, false}}
	case sortNameZA:
		return []orderKey{{column("name"), true}, {id, true}}
	case sortLinkCountHighLow:
		return []orderKey{{countOf, true}, {id, true}}
	case sortLinkCountLowHigh:
		return []orderKey{{countOf, false}, {id, false}}
	}
	return []orderKey{{id, true}}
}

// cursorCondition is Prisma's cursor: rows from the cursor tag's position
// in the order on, the cursor tag included; no rows when it doesn't exist.
func cursorCondition(order []orderKey, param string) string {
	var or []string
	for i, k := range order {
		var and []string
		for _, prev := range order[:i] {
			and = append(and, prev.expr("t")+" = "+prev.expr("c"))
		}
		op := ">"
		if k.desc {
			op = "<"
		}
		if i == len(order)-1 {
			op += "="
		}
		and = append(and, k.expr("t")+" "+op+" "+k.expr("c"))
		or = append(or, "("+strings.Join(and, " AND ")+")")
	}
	return `EXISTS (SELECT 1 FROM "Tag" c WHERE c.id = ` + param + ` AND (` + strings.Join(or, " OR ") + `))`
}

// normalizeSearch decodes the search once more, as getTags did with
// decodeURIComponent, keeping it as is when it isn't valid percent-encoded
// UTF-8.
func normalizeSearch(s string) string {
	if decoded, ok := decodeURIComponent(s); ok {
		return strings.TrimSpace(decoded)
	}
	return strings.TrimSpace(s)
}

func decodeURIComponent(s string) (string, bool) {
	decoded, err := url.PathUnescape(s)
	return decoded, err == nil && utf8.ValidString(decoded)
}

// likePattern is Prisma's contains, which leaves LIKE's wildcards in the
// search working: "_" and "%" match any character(s).
func likePattern(s string) string { return "%" + s + "%" }

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	ctx := r.Context()

	sort, _ := queryNumber(r, "sort")
	var cursor *int
	if n, ok := queryNumber(r, "cursor"); ok && n != 0 && !math.IsNaN(n) {
		c, err := prismaInt(n)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		cursor = &c
	}
	var search string
	if values := r.URL.Query()["search"]; len(values) == 1 {
		search = normalizeSearch(values[0])
	}

	memberIDs, err := collectIDs(h.Pool.Query(ctx, `SELECT "collectionId" FROM "UsersAndCollections" WHERE "userId" = $1`, user.ID))
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	take := h.Config.PaginationTake
	args := []any{user.ID, memberIDs, take}
	where := []string{`(t."ownerId" = $1 OR EXISTS (
		SELECT 1 FROM "_LinkToTag" lt JOIN "Link" l ON l.id = lt."A"
		WHERE lt."B" = t.id AND l."collectionId" = ANY($2)))`}
	if search != "" {
		args = append(args, likePattern(search))
		where = append(where, `t.name ILIKE $`+strconv.Itoa(len(args)))
	}
	order := orderFor(sort)
	offset := ""
	if cursor != nil {
		args = append(args, *cursor)
		where = append(where, cursorCondition(order, "$"+strconv.Itoa(len(args))))
		offset = " OFFSET 1"
	}
	orderBy := make([]string, len(order))
	for i, k := range order {
		orderBy[i] = k.expr("t")
		if k.desc {
			orderBy[i] += " DESC"
		}
	}

	rows, err := h.Pool.Query(ctx, `SELECT `+tagColumns+`, `+linkCount+` FROM "Tag" t
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY `+strings.Join(orderBy, ", ")+` LIMIT $3`+offset, args...)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	tags, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Tag, error) { return scanCounted(row) })
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	var nextCursor *int
	if len(tags) == take {
		nextCursor = &tags[len(tags)-1].ID
	}
	if tags == nil {
		tags = []Tag{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"data":    map[string]any{"tags": tags, "nextCursor": nextCursor},
		"success": true,
		"message": "Success",
	})
}

// ---- POST /api/v1/tags

func (h *Handler) upsert(w http.ResponseWriter, r *http.Request) {
	b, ok := body(w, r)
	if !ok {
		return
	}
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	parsed, problem := validate.Parse(postTagSchema, b)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}

	items := parsed.(map[string]any)["tags"].([]any)
	tags := make([]Tag, 0, len(items))
	for _, item := range items {
		fields := item.(map[string]any)
		now := h.now()
		args := []any{fields["label"], user.ID, now}
		insertCols, insertVals := []string{"name", `"ownerId"`, `"createdAt"`, `"updatedAt"`}, []string{"$1", "$2", "$3", "$3"}
		set := []string{`"updatedAt" = $3`}
		for _, col := range archiveColumns {
			v, present := fields[col]
			if !present {
				continue
			}
			args = append(args, v)
			p := "$" + strconv.Itoa(len(args))
			insertCols, insertVals = append(insertCols, `"`+col+`"`), append(insertVals, p)
			set = append(set, `"`+col+`" = `+p)
		}
		tag, err := scanCounted(h.Pool.QueryRow(r.Context(), `
			WITH t AS (
				INSERT INTO "Tag" AS t (`+strings.Join(insertCols, ", ")+`) VALUES (`+strings.Join(insertVals, ", ")+`)
				ON CONFLICT (name, "ownerId") DO UPDATE SET `+strings.Join(set, ", ")+`
				RETURNING *)
			SELECT `+tagColumns+`, `+linkCount+` FROM t`, args...))
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		tags = append(tags, tag)
	}
	httpx.Response(w, http.StatusOK, tags)
}

// ---- DELETE /api/v1/tags

func (h *Handler) bulkDelete(w http.ResponseWriter, r *http.Request) {
	b, ok := body(w, r)
	if !ok {
		return
	}
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	parsed, problem := validate.Parse(tagBulkDeletionSchema, b)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	tagIDs, err := prismaInts(parsed.(map[string]any)["tagIds"].([]any))
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	ctx := r.Context()

	// Like bulkTagDelete, every link carrying any of the user's tags is
	// indexed again, not just those of the deleted tags.
	linkIDs, err := collectIDs(h.Pool.Query(ctx, `
		SELECT DISTINCT lt."A" FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B" WHERE t."ownerId" = $1`, user.ID))
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	tag, err := h.Pool.Exec(ctx, `DELETE FROM "Tag" WHERE "ownerId" = $1 AND id = ANY($2)`, user.ID, tagIDs)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if err := resetIndex(ctx, h.Pool, h.now(), linkIDs); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, tag.RowsAffected())
}

// ---- /api/v1/tags/{id}

// tagID is Number(req.query.id); ok is false after answering for an id the
// route rejected (0 or NaN) or Prisma would have.
func tagID(w http.ResponseWriter, r *http.Request) (int, bool) {
	n := js.Number(r.PathValue("id"))
	if n == 0 || math.IsNaN(n) {
		httpx.Response(w, http.StatusBadRequest, "Please choose a valid name for the tag.")
		return 0, false
	}
	id, err := prismaInt(n)
	if err != nil {
		httpx.ServerError(w, r, err)
		return 0, false
	}
	return id, true
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	id, ok := tagID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()

	ids, err := api.AccessibleCollectionIDs(ctx, h.Pool, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	tag, err := scanCounted(h.Pool.QueryRow(ctx, `SELECT `+tagColumns+`, `+linkCount+` FROM "Tag" t
		WHERE t.id = $1 AND (t."ownerId" = $2 OR EXISTS (
			SELECT 1 FROM "_LinkToTag" lt JOIN "Link" l ON l.id = lt."A"
			WHERE lt."B" = t.id AND l."collectionId" = ANY($3)))`, id, user.ID, ids.Member))
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Response(w, http.StatusNotFound, "Tag not found.")
		return
	}
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, tag)
}

// ownedBy tells whether the tag exists and belongs to userID.
func ownedBy(ctx context.Context, q api.Querier, tagID, userID int) (bool, error) {
	var owned bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM "Tag" WHERE id = $1 AND "ownerId" = $2)`, tagID, userID).Scan(&owned)
	return owned, err
}

func tagLinks(ctx context.Context, q api.Querier, tagID int) ([]int, error) {
	return collectIDs(q.Query(ctx, `SELECT "A" FROM "_LinkToTag" WHERE "B" = $1`, tagID))
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	b, ok := body(w, r)
	if !ok {
		return
	}
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	id, ok := tagID(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	parsed, problem := validate.Parse(updateTagSchema, b)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	name := parsed.(map[string]any)["name"].(string)
	ctx := r.Context()

	var taken bool
	if err := h.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM "Tag" WHERE "ownerId" = $1 AND name = $2)`, user.ID, name).Scan(&taken); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if taken {
		httpx.Response(w, http.StatusBadRequest, "Tag names should be unique.")
		return
	}
	owned, err := ownedBy(ctx, h.Pool, id, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if !owned {
		httpx.Response(w, http.StatusUnauthorized, "Permission denied.")
		return
	}

	now := h.now()
	tag, err := scanCounted(h.Pool.QueryRow(ctx, `
		WITH t AS (UPDATE "Tag" SET name = $2, "updatedAt" = $3 WHERE id = $1 RETURNING *)
		SELECT `+tagColumns+`, `+linkCount+` FROM t`, id, name, now))
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	linkIDs, err := tagLinks(ctx, h.Pool, id)
	if err == nil {
		err = resetIndex(ctx, h.Pool, now, linkIDs)
	}
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, tag)
}

func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	id, ok := tagID(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	ctx := r.Context()

	owned, err := ownedBy(ctx, h.Pool, id, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if !owned {
		httpx.Response(w, http.StatusUnauthorized, "Permission denied.")
		return
	}

	linkIDs, err := tagLinks(ctx, h.Pool, id)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	var tag Tag
	if err := h.Pool.QueryRow(ctx, `DELETE FROM "Tag" t WHERE id = $1 RETURNING `+tagColumns, id).Scan(tag.fields()...); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if err := resetIndex(ctx, h.Pool, h.now(), linkIDs); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, tag)
}

// ---- PUT /api/v1/tags/merge

func (h *Handler) merge(w http.ResponseWriter, r *http.Request) {
	b, ok := body(w, r)
	if !ok {
		return
	}
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	parsed, problem := validate.Parse(mergeTagsSchema, b)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	fields := parsed.(map[string]any)
	tagIDs, err := prismaInts(fields["tagIds"].([]any))
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	ctx := r.Context()

	linkIDs, err := collectIDs(h.Pool.Query(ctx, `
		SELECT DISTINCT lt."A" FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B"
		WHERE t.id = ANY($1) AND t."ownerId" = $2`, tagIDs, user.ID))
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	var tag Tag
	now := h.now()
	err = pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM "Tag" WHERE "ownerId" = $1 AND id = ANY($2)`, user.ID, tagIDs); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `INSERT INTO "Tag" AS t (name, "ownerId", "createdAt", "updatedAt") VALUES ($1, $2, $3, $3)
			RETURNING `+tagColumns, fields["newTagName"], user.ID, now).Scan(tag.fields()...)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO "_LinkToTag" ("A", "B") SELECT unnest($1::int[]), $2`, linkIDs, tag.ID); err != nil {
			return err
		}
		return resetIndex(ctx, tx, now, linkIDs)
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, tag)
}
