package migration

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
)

type env struct {
	*apitest.Env
	h *Handler
}

func newEnv(t *testing.T) env {
	t.Helper()
	e := apitest.New(t)
	h := &Handler{Deps: e.Deps, Settings: Settings{MaxLinksPerUser: 30000}}
	h.Register(e.Mux)
	return env{e, h}
}

// MigrationFormat
const (
	linkwarden = 0
	htmlFile   = 1
	wallabag   = 2
	omnivore   = 3
	pocket     = 4
)

// result is what an import answered.
type answer struct {
	Status   int
	Response any
}

// importFile posts data (JSON-encoded unless it's a string) in format.
func (e env) importFile(u apitest.User, format int, data any) answer {
	e.T.Helper()
	s, ok := data.(string)
	if !ok {
		raw, err := json.Marshal(data)
		if err != nil {
			e.T.Fatal(err)
		}
		s = string(raw)
	}
	r := e.Request("POST", "/api/v1/migration", map[string]any{"format": format, "data": s}, u.Token)
	return answer{r.Code, r.Response()}
}

var ok200 = answer{200, "Success."}

func stoppedAfter(added, total int) answer {
	return answer{500, "The import stopped after adding " + itoa(added) + " of " + itoa(total) + " links."}
}

func itoa(n int) string { return numberString(float64(n)) }

func (e env) id(sql string, args ...any) int {
	e.T.Helper()
	var id int
	if err := e.Deps.Pool.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		e.T.Fatal(err)
	}
	return id
}

func (e env) collection(ownerID int, name string, parentID *int) int {
	return e.id(`INSERT INTO "Collection" (name, "ownerId", "createdById", "parentId", "updatedAt") VALUES ($1, $2, $2, $3, now()) RETURNING id`,
		name, ownerID, parentID)
}

func (e env) link(userID, collectionID int, name string, order float64) int {
	return e.id(`INSERT INTO "Link" (name, url, "collectionId", "createdById", "collectionOrder", "updatedAt")
		VALUES ($1, 'https://example.com/' || $1, $2, $3, $4, now()) RETURNING id`, name, collectionID, userID, order)
}

// row is a link the import created.
type row struct {
	ID           int
	URL          *string
	Name         string
	Description  string
	TextContent  *string
	Image        *string
	ImportDate   *time.Time
	CreatedAt    time.Time
	Order        float64
	CollectionID int
	Collection   string
	CollectionOf int // the collection's owner
	Tags         []string
	TagOwners    []int
	Pinned       bool
	IndexVersion *int
}

func (r row) url() string {
	if r.URL == nil {
		return "<nil>"
	}
	return *r.URL
}

// importDate is the link's importDate as JSON shows it, "" for none.
func (r row) importDate() string {
	if r.ImportDate == nil {
		return ""
	}
	return r.ImportDate.UTC().Format("2006-01-02T15:04:05.000Z")
}

// shown is the date the link shows: importDate, else when it was added.
func (r row) shown() time.Time {
	if r.ImportDate != nil {
		return *r.ImportDate
	}
	return r.CreatedAt
}

// links are the links userID created, by id.
func (e env) links(userID int) []row {
	e.T.Helper()
	ctx := context.Background()
	rows, err := e.Deps.Pool.Query(ctx, `SELECT l.id, l.url, l.name, l.description, l."textContent", l.image, l."importDate",
		l."createdAt", l."collectionOrder", c.id, c.name, c."ownerId", l."indexVersion",
		EXISTS (SELECT 1 FROM "_PinnedLinks" p WHERE p."A" = l.id AND p."B" = $1),
		coalesce(array(SELECT t.name FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B" WHERE lt."A" = l.id ORDER BY t.name), '{}'),
		coalesce(array(SELECT t."ownerId" FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B" WHERE lt."A" = l.id), '{}')
		FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId" WHERE l."createdById" = $1 ORDER BY l.id`, userID)
	if err != nil {
		e.T.Fatal(err)
	}
	defer rows.Close()
	var out []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.ID, &r.URL, &r.Name, &r.Description, &r.TextContent, &r.Image, &r.ImportDate, &r.CreatedAt,
			&r.Order, &r.CollectionID, &r.Collection, &r.CollectionOf, &r.IndexVersion, &r.Pinned, &r.Tags, &r.TagOwners); err != nil {
			e.T.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		e.T.Fatal(err)
	}
	return out
}

// collections are [name, parent name] of userID's collections by id.
func (e env) collections(userID int) [][2]string {
	e.T.Helper()
	rows, err := e.Deps.Pool.Query(context.Background(), `SELECT c.name, coalesce(p.name, '<nil>') FROM "Collection" c
		LEFT JOIN "Collection" p ON p.id = c."parentId" WHERE c."ownerId" = $1 ORDER BY c.id`, userID)
	if err != nil {
		e.T.Fatal(err)
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var c [2]string
		if err := rows.Scan(&c[0], &c[1]); err != nil {
			e.T.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

func names(rows []row) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Name)
	}
	return out
}

func urls(rows []row) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.url()
	}
	return out
}

func byURL(rows []row) []row {
	sorted := append([]row(nil), rows...)
	sort.Slice(sorted, func(a, b int) bool { return sorted[a].url() < sorted[b].url() })
	return sorted
}

func equal[T any](t *testing.T, what string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %#v\nwant %#v", what, got, want)
	}
}

// at is a date in whole seconds, as every format can write it.
func utc(iso string) time.Time {
	t, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		panic(err)
	}
	return t
}

func daysAgo(days float64) time.Time {
	return time.Now().Add(-time.Duration(days * 24 * float64(time.Hour))).Truncate(time.Second)
}

func iso(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
