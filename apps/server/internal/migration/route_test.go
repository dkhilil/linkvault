package migration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dkhilil/linkvault/apps/server/internal/api/apitest"
)

func TestRoute(t *testing.T) {
	e := newEnv(t)
	u := e.User("route")

	t.Run("signed out", func(t *testing.T) {
		equal(t, "GET", e.Request("GET", "/api/v1/migration", nil, "").Code, 401)
		equal(t, "POST", e.Request("POST", "/api/v1/migration", "{}", "").Code, 401)
	})

	t.Run("bodies it can't read", func(t *testing.T) {
		for _, body := range []string{"{", "\uFEFF{}", `{"format":1,"data":"\ud800`} {
			r := e.Request("POST", "/api/v1/migration", body, u.Token)
			equal(t, body, answer{r.Code, r.Response()}, answer{400, "Invalid request body provided."})
		}
		// Next.js left these unanswered.
		for _, body := range []string{"", "{}", `{"format":"1","data":""}`, `{"format":7}`, `[1]`} {
			r := e.Request("POST", "/api/v1/migration", body, u.Token)
			equal(t, body, answer{r.Code, r.Response()}, answer{400, "Invalid request body provided."})
		}
		// request.format of null threw
		equal(t, "null", e.Request("POST", "/api/v1/migration", "null", u.Token).Code, 500)
	})

	t.Run("size limit", func(t *testing.T) {
		big := `{"format":1,"data":"` + strings.Repeat("a", 10<<20) + `"}`
		r := e.Request("POST", "/api/v1/migration", big, u.Token)
		equal(t, "default", answer{r.Code, r.Response()}, answer{413, "Import file exceeds the 10MB size limit."})

		e.h.Settings.ImportLimit = "1.5"
		defer func() { e.h.Settings.ImportLimit = "" }()
		r = e.Request("POST", "/api/v1/migration", `{"format":1,"data":"`+strings.Repeat("a", 1<<20)+`"}`, u.Token)
		equal(t, "parseInt", answer{r.Code, r.Response()}, answer{413, "Import file exceeds the 1.5MB size limit."})

		// A limit that isn't a number is no limit.
		e.h.Settings.ImportLimit = "lots"
		r = e.Request("POST", "/api/v1/migration", big, u.Token)
		equal(t, "no limit", r.Code, 200)
	})

	t.Run("demo", func(t *testing.T) {
		e.Deps.Config.Public.Demo = true
		defer func() { e.Deps.Config.Public.Demo = false }()
		r := e.Request("POST", "/api/v1/migration", `{"format":1,"data":""}`, u.Token)
		equal(t, "answer", answer{r.Code, r.Response()}, answer{400, "This action is disabled because this is a read-only demo of LinkVault."})
		equal(t, "export", e.Request("GET", "/api/v1/migration", nil, u.Token).Code, 200)
	})

	t.Run("other methods", func(t *testing.T) {
		equal(t, "PUT", e.Request("PUT", "/api/v1/migration", nil, u.Token).Code, 405)
	})
}

// Ports the import cases of usageAnalytics(SelfHosted).integration.test.ts.
func TestImportAnalytics(t *testing.T) {
	e := newEnv(t)
	u := e.User("analytics")
	file := netscape + `<DL><p>
  <DT><H3>Taxes</H3>
  <DL><p>
    <DT><A HREF="https://example.com/imported-secret">Imported secret</A>
  </DL><p>
</DL><p>`

	// Without PostHog set up, nothing is sent and the import works.
	equal(t, "self-hosted", e.importFile(u, htmlFile, file), ok200)

	ph := e.PostHog()
	equal(t, "answer", e.importFile(u, htmlFile, file), ok200)
	// Failed imports record nothing.
	e.Request("POST", "/api/v1/migration", "{not json", u.Token)
	e.importFile(u, linkwarden, `{"collections":[{"name":"A","links":[{"url":"https://example.com/b","createdAt":"x","tags":[]}]}],"pinnedLinks":[]}`)
	events := ph.Events()
	equal(t, "events", len(events), 1)
	if len(events) == 1 {
		equal(t, "event", []any{events[0].Event, events[0].DistinctID, events[0].Properties["format"], events[0].Properties["platform"]},
			[]any{"bookmarks_imported", itoa(u.ID), "htmlFile", "api"})
		// None of what the user imported is in it.
		sent := fmt.Sprint(events[0])
		for _, content := range []string{"imported-secret", "Imported secret", "Taxes"} {
			if strings.Contains(sent, content) {
				t.Errorf("the event has %q: %s", content, sent)
			}
		}
	}
}

func TestExport(t *testing.T) {
	e := newEnv(t)
	u := e.User("export")
	c := e.collection(u.ID, "Seeded", nil)
	e.collection(u.ID, "Empty", &c)
	e.Exec(`INSERT INTO "RssSubscription" (name, url, "collectionId", "ownerId", "updatedAt") VALUES ('Feed', 'https://example.com/feed', $1, $2, now())`, c, u.ID)
	l := e.link(u.ID, c, "one", 1.5)
	e.Exec(`UPDATE "Link" SET "textContent" = 'text', image = 'archives/x.png' WHERE id = $1`, l)
	tag := e.id(`INSERT INTO "Tag" (name, "ownerId", "updatedAt") VALUES ('b', $1, now()) RETURNING id`, u.ID)
	e.Exec(`INSERT INTO "_LinkToTag" ("A", "B") VALUES ($1, $2)`, l, tag)
	e.Exec(`INSERT INTO "_PinnedLinks" ("A", "B") VALUES ($1, $2)`, l, u.ID)

	r := e.Request("GET", "/api/v1/migration", nil, u.Token)
	equal(t, "status", r.Code, 200)
	equal(t, "type", r.Header.Get("Content-Type"), "application/json; charset=utf-8")
	body := r.JSON().(map[string]any)
	for _, key := range []string{"id", "password"} {
		if _, ok := body[key]; ok {
			t.Errorf("the backup has %q", key)
		}
	}
	equal(t, "username", body["username"], any(u.Username))
	collections := body["collections"].([]any)
	equal(t, "collections", len(collections), 2)
	first := collections[0].(map[string]any)
	equal(t, "subscriptions", len(first["rssSubscriptions"].([]any)), 1)
	link := first["links"].([]any)[0].(map[string]any)
	for _, key := range []string{"textContent", "preview", "image", "readable", "monolith", "pdf"} {
		if _, ok := link[key]; ok {
			t.Errorf("a collection's link has %q", key)
		}
	}
	equal(t, "order", link["collectionOrder"], any(1.5))
	equal(t, "tags", link["tags"].([]any)[0].(map[string]any)["name"], any("b"))
	pinned := body["pinnedLinks"].([]any)[0].(map[string]any)
	equal(t, "pinned", []any{pinned["textContent"], pinned["image"]}, []any{"text", "archives/x.png"})
	equal(t, "empty", collections[1].(map[string]any)["links"], any([]any{}))
	equal(t, "chats", body["chats"], any([]any{}))
}

// The importers on databases that are often set up for small or pooled
// instances (importIdleTransactions and importConnections): each link is
// saved on its own, never in a transaction held across the import.

const idleLimit = 500 * time.Millisecond

// slowLinks holds each new link back a little, so an import of many runs
// past the idle limit, while no single write comes near it.
type slowLinks struct{}

func (slowLinks) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, `INSERT INTO "Link"`) {
		time.Sleep(25 * time.Millisecond)
	}
	return ctx
}

func (slowLinks) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// poolEnv serves the route with a database pool of its own, configured.
func poolEnv(t *testing.T, configure func(*pgxpool.Config)) env {
	t.Helper()
	e := newEnv(t)
	cfg, err := pgxpool.ParseConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	configure(cfg)
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e.Deps.Pool = pool
	return e
}

// importWithin imports, failing when the import doesn't answer in time (a
// connection it waits for that never frees up).
func (e env) importWithin(t *testing.T, timeout time.Duration, u apitest.User, format int, data string) answer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	body, _ := json.Marshal(map[string]any{"format": format, "data": data})
	r := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/migration", bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+u.Token)
	rec := httptest.NewRecorder()
	e.Mux.ServeHTTP(rec, r)
	var res struct{ Response any }
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
	return answer{rec.Code, res.Response}
}

// twoLinkFiles each list a link from 2023 tagged "news", then one from 2021;
// the Linkwarden and Wallabag ones pin the 2023 link.
var twoLinkFiles = []struct {
	format int
	data   string
	pins   bool
}{
	{htmlFile, netscape + `<DL><p>
<DT><H3>Bookmarks</H3>
<DL><p>
<DT><A HREF="https://example.com/new" ADD_DATE="1677664800" TAGS="news">New</A>
<DT><A HREF="https://example.com/old" ADD_DATE="1614592800">Old</A>
</DL><p>
</DL><p>`, false},
	{linkwarden, `{"collections":[{"name":"Backup","links":[
{"url":"https://example.com/new","name":"New","importDate":null,"createdAt":"2023-03-01T10:00:00.000Z","tags":[{"name":"news"}]},
{"url":"https://example.com/old","name":"Old","importDate":null,"createdAt":"2021-03-01T10:00:00.000Z","tags":[]}]}],
"pinnedLinks":[{"url":"https://example.com/new"}]}`, true},
	{wallabag, `[{"id":2,"url":"https://example.com/new","title":"New","created_at":"2023-03-01T10:00:00+0200","tags":["news"],"is_starred":1},
{"id":1,"url":"https://example.com/old","title":"Old","created_at":"2021-03-01T10:00:00+0200","tags":[]}]`, true},
	{omnivore, `[{"url":"https://example.com/new","title":"New","savedAt":"2023-03-01T10:00:00.000Z","labels":["news"]},
{"url":"https://example.com/old","title":"Old","savedAt":"2021-03-01T10:00:00.000Z","labels":[]}]`, false},
	{pocket, "title,url,time_added,cursor,tags,status\nNew,https://example.com/new,1677664800,,news,unread\nOld,https://example.com/old,1614592800,,,unread", false},
}

func TestImportOnSingleConnection(t *testing.T) {
	e := poolEnv(t, func(cfg *pgxpool.Config) { cfg.MaxConns = 1 })
	for _, f := range twoLinkFiles {
		t.Run(formatNames[f.format], func(t *testing.T) {
			u := e.User("single")
			equal(t, "answer", e.importWithin(t, 10*time.Second, u, f.format, f.data), ok200)
			var got []string
			for _, l := range e.links(u.ID) {
				got = append(got, l.Name+":"+strings.Join(l.Tags, ","))
				if l.Pinned != (f.pins && l.Name == "New") {
					t.Errorf("%s pinned %v", l.Name, l.Pinned)
				}
			}
			equal(t, "links", got, []string{"Old:", "New:news"})
		})
	}
}

func TestImportOnDatabaseEndingIdleTransactions(t *testing.T) {
	e := poolEnv(t, func(cfg *pgxpool.Config) {
		cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "500"
		cfg.ConnConfig.Tracer = slowLinks{}
	})
	const count = 40 // enough links that adding them takes well past the limit
	day := func(i int) time.Time { return time.Date(2020, 1, 1+i, 0, 0, 0, 0, time.UTC) }
	var html, lw, wb, om, pk strings.Builder
	html.WriteString(netscape + "<DL><p>\n<DT><H3>Bookmarks</H3>\n<DL><p>\n")
	pk.WriteString("title,url,time_added,cursor,tags,status\n")
	var want []string
	for i := range count {
		url, name := "https://example.com/"+itoa(i), "Link "+itoa(i)
		want = append(want, name)
		sep := ","
		if i == count-1 {
			sep = ""
		}
		html.WriteString(`<DT><A HREF="` + url + `" ADD_DATE="` + itoa(int(day(i).Unix())) + `">` + name + "</A>\n")
		lw.WriteString(`{"url":"` + url + `","name":"` + name + `","importDate":null,"createdAt":"` + iso(day(i)) + `","tags":[]}` + sep)
		wb.WriteString(`{"url":"` + url + `","title":"` + name + `","created_at":"` + iso(day(i)) + `","tags":[]}` + sep)
		om.WriteString(`{"url":"` + url + `","title":"` + name + `","savedAt":"` + iso(day(i)) + `","labels":[]}` + sep)
		pk.WriteString(name + "," + url + "," + itoa(int(day(i).Unix())) + ",,,unread\n")
	}
	html.WriteString("</DL><p>\n</DL><p>")
	files := []struct {
		format int
		data   string
	}{
		{htmlFile, html.String()},
		{linkwarden, `{"collections":[{"name":"Backup","links":[` + lw.String() + `]}],"pinnedLinks":[]}`},
		{wallabag, "[" + wb.String() + "]"},
		{omnivore, "[" + om.String() + "]"},
		{pocket, pk.String()},
	}
	for _, f := range files {
		t.Run(formatNames[f.format], func(t *testing.T) {
			u := e.User("idle")
			start := time.Now()
			equal(t, "answer", e.importWithin(t, 30*time.Second, u, f.format, f.data), ok200)
			if time.Since(start) < idleLimit {
				t.Errorf("the import took %v, not past the idle limit", time.Since(start))
			}
			equal(t, "links", names(e.links(u.ID)), want)
		})
	}
}

var formatNames = map[int]string{linkwarden: "Linkwarden", htmlFile: "bookmarks file", wallabag: "Wallabag", omnivore: "Omnivore", pocket: "Pocket"}
