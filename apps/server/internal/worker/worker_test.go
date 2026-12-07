package worker

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/searchindex"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate/zodtest"
)

func TestSchema(t *testing.T) {
	zodtest.Compare(t, zodtest.Case{JS: "S.DeletePreservationsSchema", Go: deletePreservationsSchema, Inputs: []string{
		`{"action": "allAndRePreserve"}`, `{"action": "allBroken", "extra": 1}`, `{"action": "all"}`, `{"action": 1}`,
		`{"action": null}`, `{}`, `null`, `[]`, `"allBroken"`,
	}})
}

func newEnv(t *testing.T) *apitest.Env {
	t.Helper()
	e := apitest.New(t)
	(&Handler{Deps: e.Deps}).Register(e.Mux)
	return e
}

func id(t *testing.T, q api.Querier, sql string, args ...any) int {
	t.Helper()
	var id int
	if err := q.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func collection(t *testing.T, q api.Querier, ownerID int) int {
	return id(t, q, `INSERT INTO "Collection" (name, "ownerId", "createdById", "updatedAt") VALUES ('c', $1, $1, now()) RETURNING id`, ownerID)
}

// link is a link with the given columns, e.g. "url": "https://x", "image": "unavailable".
func link(t *testing.T, q api.Querier, collectionID int, columns map[string]any) int {
	t.Helper()
	names := []string{`"collectionId"`, `"collectionOrder"`, `"updatedAt"`}
	values := []string{"$1", "1", "now()"}
	args := []any{collectionID}
	for name, v := range columns {
		args = append(args, v)
		names = append(names, `"`+name+`"`)
		values = append(values, fmt.Sprintf("$%d", len(args)))
	}
	return id(t, q, `INSERT INTO "Link" (`+strings.Join(names, ", ")+`) VALUES (`+strings.Join(values, ", ")+`) RETURNING id`, args...)
}

// The counts are of every link on the instance, so they're compared before
// and after adding links, in one snapshot no other test can change.
func TestCountStats(t *testing.T) {
	ctx := context.Background()
	tx, err := apitest.Pool(t).BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	before, err := countStats(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}

	owner := id(t, tx, `INSERT INTO "User" (uuid, username, "updatedAt") VALUES (gen_random_uuid(), 'gotest-stats-' || $1, now()) RETURNING id`, apitest.RandomHex(4))
	c := collection(t, tx, owner)
	const u = "unavailable"
	// Waiting to be preserved and indexed.
	link(t, tx, c, map[string]any{"url": "https://a"})
	// Nothing to preserve (no URL); indexed.
	link(t, tx, c, map[string]any{"indexVersion": searchindex.Version})
	// Preserved as a screenshot; indexed by an older version.
	link(t, tx, c, map[string]any{"url": "https://b", "lastPreserved": "2026-01-01", "image": "x.png", "pdf": u, "readable": u, "monolith": u,
		"indexVersion": searchindex.Version - 1})
	// Every format failed.
	link(t, tx, c, map[string]any{"url": "https://c", "lastPreserved": "2026-01-01", "image": u, "pdf": u, "readable": u, "monolith": u,
		"indexVersion": searchindex.Version})
	// Neither done (a missing image isn't "not unavailable") nor failed.
	link(t, tx, c, map[string]any{"url": "https://d", "lastPreserved": "2026-01-01", "pdf": u, "readable": u, "monolith": u})
	// An uploaded file, preserved.
	link(t, tx, c, map[string]any{"type": "pdf", "lastPreserved": "2026-01-01", "pdf": "x.pdf", "indexVersion": searchindex.Version})

	after, err := countStats(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	got := workerStats{
		Link:   linkStats{after.Link.Pending - before.Link.Pending, after.Link.Done - before.Link.Done, after.Link.Failed - before.Link.Failed},
		Search: searchStats{after.Search.Pending - before.Search.Pending, after.Search.Done - before.Search.Done},
	}
	if want := (workerStats{Link: linkStats{Pending: 1, Done: 2, Failed: 1}, Search: searchStats{Pending: 3, Done: 3}}); got != want {
		t.Errorf("added %+v, want %+v", got, want)
	}
}

func TestStats(t *testing.T) {
	e := newEnv(t)
	admin, user := e.User("admin"), e.User("user")
	e.Deps.Config.AdminID = float64(admin.ID)

	if res := e.Request("GET", "/api/v1/worker", nil, user.Token); res.Code != http.StatusForbidden || res.Response() != "Forbidden." {
		t.Errorf("not the admin: %d %s", res.Code, res.Body)
	}
	if res := e.Request("GET", "/api/v1/worker", nil, ""); res.Code != http.StatusUnauthorized {
		t.Errorf("signed out: %d %s", res.Code, res.Body)
	}
	res := e.Request("GET", "/api/v1/worker", nil, admin.Token)
	body, _ := res.JSON().(map[string]any)
	data, _ := body["data"].(map[string]any)
	links, _ := data["link"].(map[string]any)
	search, _ := data["search"].(map[string]any)
	if res.Code != http.StatusOK || body["success"] != true || body["message"] != "Worker stats fetched successfully." || len(body) != 3 ||
		len(links) != 3 || len(search) != 2 || links["pending"] == nil || links["done"] == nil || links["failed"] == nil ||
		search["pending"] == nil || search["done"] == nil {
		t.Errorf("admin: %d %s", res.Code, res.Body)
	}
}

type preservation struct {
	image, pdf, readable, monolith, preview *string
	preserved, indexed                      bool
}

func preservationOf(t *testing.T, e *apitest.Env, linkID int) preservation {
	t.Helper()
	var p preservation
	err := e.Deps.Pool.QueryRow(context.Background(), `SELECT image, pdf, readable, monolith, preview, "lastPreserved" IS NOT NULL, "indexVersion" IS NOT NULL
		FROM "Link" WHERE id = $1`, linkID).Scan(&p.image, &p.pdf, &p.readable, &p.monolith, &p.preview, &p.preserved, &p.indexed)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (p preservation) String() string {
	show := func(s *string) string {
		if s == nil {
			return "null"
		}
		return *s
	}
	return fmt.Sprintf("{%s %s %s %s %s preserved:%v indexed:%v}", show(p.image), show(p.pdf), show(p.readable), show(p.monolith), show(p.preview),
		p.preserved, p.indexed)
}

func TestDeletePreservations(t *testing.T) {
	e := newEnv(t)
	admin, other := e.User("admin"), e.User("other")
	e.Deps.Config.AdminID = float64(admin.ID)
	pool := e.Deps.Pool
	ctx := context.Background()

	mine, theirs := collection(t, pool, admin.ID), collection(t, pool, other.ID)
	preserved := map[string]any{"image": "i.png", "pdf": "p.pdf", "readable": "r.json", "monolith": "m.html", "preview": "v.jpeg",
		"lastPreserved": "2026-01-01", "indexVersion": searchindex.Version}
	with := func(extra map[string]any) map[string]any {
		columns := map[string]any{}
		for k, v := range preserved {
			columns[k] = v
		}
		for k, v := range extra {
			columns[k] = v
		}
		return columns
	}
	page := link(t, pool, mine, with(map[string]any{"url": "https://a", "createdById": admin.ID}))
	upload := link(t, pool, mine, with(map[string]any{"type": "pdf"}))
	noURL := link(t, pool, mine, with(nil))
	elsewhere := link(t, pool, theirs, with(map[string]any{"url": "https://b"}))
	for _, l := range []struct{ collection, link int }{{mine, page}, {theirs, elsewhere}} {
		for _, ext := range []string{"pdf", "png", "html"} {
			if err := e.Deps.Storage.Write(ctx, fmt.Sprintf("archives/%d/%d.%s", l.collection, l.link, ext), []byte("x")); err != nil {
				t.Fatal(err)
			}
		}
	}

	del := func(token string, body any) *apitest.Response {
		return e.Request("DELETE", "/api/v1/worker/preservation", body, token)
	}
	if res := del(other.Token, map[string]any{"action": "allBroken"}); res.Code != http.StatusForbidden || res.Response() != "Forbidden." {
		t.Errorf("not the admin: %d %s", res.Code, res.Body)
	}
	if res := del(admin.Token, map[string]any{"action": "some"}); res.Code != http.StatusBadRequest ||
		!strings.HasPrefix(res.Response().(string), "Error: ") || !strings.HasSuffix(res.Response().(string), " [action]") {
		t.Errorf("unknown action: %d %s", res.Code, res.Body)
	}
	if res := del(admin.Token, "{"); res.Code != http.StatusBadRequest || res.Response() != "Invalid JSON" {
		t.Errorf("invalid JSON: %d %s", res.Code, res.Body)
	}
	e.Deps.Config.Public.Demo = true
	if res := del(admin.Token, map[string]any{"action": "allAndRePreserve"}); res.Code != http.StatusBadRequest || res.Response() != api.DemoMessage {
		t.Errorf("demo: %d %s", res.Code, res.Body)
	}
	e.Deps.Config.Public.Demo = false

	if res := del(admin.Token, map[string]any{"action": "allAndRePreserve"}); res.Code != http.StatusOK || res.Response() != "Success." {
		t.Fatalf("allAndRePreserve: %d %s", res.Code, res.Body)
	}
	if got := preservationOf(t, e, page); got != (preservation{}) {
		t.Errorf("page: %v", got)
	}
	untouched := preservation{new("i.png"), new("p.pdf"), new("r.json"), new("m.html"), new("v.jpeg"), true, true}
	for name, l := range map[string]int{"upload": upload, "no URL": noURL, "another's": elsewhere} {
		if got := preservationOf(t, e, l); got.String() != untouched.String() {
			t.Errorf("%s: %v", name, got)
		}
	}
	for _, f := range []struct {
		collection, link int
		exists           bool
	}{{mine, page, false}, {theirs, elsewhere, true}} {
		for _, ext := range []string{"pdf", "png", "html"} {
			if ok, _ := e.Deps.Storage.Exists(ctx, fmt.Sprintf("archives/%d/%d.%s", f.collection, f.link, ext)); ok != f.exists {
				t.Errorf("archives/%d/%d.%s exists: %v", f.collection, f.link, ext, ok)
			}
		}
	}
}

// Failed formats are tried again where they are wanted: by the link's
// archival tags if it has some, else by its creator's settings.
func TestPreserveBrokenAgain(t *testing.T) {
	e := newEnv(t)
	admin, other := e.User("admin"), e.User("other")
	e.Deps.Config.AdminID = float64(admin.ID)
	pool := e.Deps.Pool
	e.Exec(`UPDATE "User" SET "archiveAsMonolith" = false WHERE id = $1`, admin.ID)
	mine, theirs := collection(t, pool, admin.ID), collection(t, pool, other.ID)

	const u = "unavailable"
	broken := func(collectionID int, creator any, image, pdf, readable, monolith, preview string) int {
		return link(t, pool, collectionID, map[string]any{"url": "https://x", "createdById": creator, "image": image, "pdf": pdf,
			"readable": readable, "monolith": monolith, "preview": preview, "lastPreserved": "2026-01-01", "indexVersion": searchindex.Version})
	}
	byUser := broken(mine, admin.ID, u, "p.pdf", u, u, u)
	tagged := broken(mine, admin.ID, u, "p.pdf", u, u, "v.jpeg")
	taggedPDF := broken(mine, admin.ID, u, u, "r.json", "m.html", "v.jpeg")
	previewOnly := broken(mine, admin.ID, "i.png", "p.pdf", "r.json", "m.html", u)
	noCreator := broken(mine, nil, u, u, u, u, u)
	another := broken(theirs, other.ID, u, u, u, u, u)
	plainTag := id(t, pool, `INSERT INTO "Tag" (name, "ownerId", "updatedAt") VALUES ('plain', $1, now()) RETURNING id`, admin.ID)
	archival := id(t, pool, `INSERT INTO "Tag" (name, "ownerId", "archiveAsScreenshot", "archiveAsPDF", "updatedAt")
		VALUES ('pdf only', $1, false, true, now()) RETURNING id`, admin.ID)
	for _, pair := range [][2]int{{byUser, plainTag}, {tagged, archival}, {taggedPDF, archival}} {
		e.Exec(`INSERT INTO "_LinkToTag" ("A", "B") VALUES ($1, $2)`, pair[0], pair[1])
	}

	if res := e.Request("DELETE", "/api/v1/worker/preservation", map[string]any{"action": "allBroken"}, admin.Token); res.Code != http.StatusOK || res.Response() != "Success." {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	unavailable := new(u)
	for _, c := range []struct {
		name string
		link int
		want preservation
	}{
		// The admin doesn't want single-file HTML; a plain tag doesn't count.
		{"by the creator's settings", byUser, preservation{nil, new("p.pdf"), nil, unavailable, unavailable, false, false}},
		// The tag wants PDFs only, which didn't fail.
		{"tagged", tagged, preservation{unavailable, new("p.pdf"), unavailable, unavailable, new("v.jpeg"), true, true}},
		{"tagged, PDF failed", taggedPDF, preservation{unavailable, nil, new("r.json"), new("m.html"), new("v.jpeg"), false, false}},
		{"only the preview failed", previewOnly, preservation{new("i.png"), new("p.pdf"), new("r.json"), new("m.html"), unavailable, true, true}},
		{"no creator", noCreator, preservation{unavailable, unavailable, unavailable, unavailable, unavailable, true, true}},
		{"another's collection", another, preservation{unavailable, unavailable, unavailable, unavailable, unavailable, true, true}},
	} {
		if got := preservationOf(t, e, c.link); got.String() != c.want.String() {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
