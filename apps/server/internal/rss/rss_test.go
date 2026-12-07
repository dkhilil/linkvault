package rss

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
	"github.com/hankeybannister/linkvault/apps/server/internal/searchindex"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate/zodtest"
)

func TestLoadSettings(t *testing.T) {
	for _, c := range []struct {
		limit, max string
		want       Settings
	}{
		{"", "", Settings{20, 30000}}, {"0", "abc", Settings{20, 30000}}, {"5", "7", Settings{5, 7}}, {" 2.5 ", "-1", Settings{2.5, -1}},
	} {
		got := LoadSettings(func(k string) string {
			return map[string]string{"RSS_SUBSCRIPTION_LIMIT_PER_USER": c.limit, "MAX_LINKS_PER_USER": c.max}[k]
		})
		if got != c.want {
			t.Errorf("%q %q: %+v", c.limit, c.max, got)
		}
	}
}

func TestSchema(t *testing.T) {
	long := func(n int) string { return strings.Repeat("x", n) }
	zodtest.Compare(t, zodtest.Case{JS: "S.PostRssSubscriptionSchema", Go: postSubscriptionSchema, Inputs: []string{
		`{"name": "n", "url": "https://example.com/feed"}`,
		`{"name": "n", "url": "  https://example.com/a\tb  ", "collectionId": 3, "collectionName": " c ", "extra": 1}`,
		`{}`, `{"url": "https://example.com/"}`, `{"name": 1, "url": "https://example.com/"}`, `{"name": "` + long(51) + `", "url": "https://example.com/"}`,
		`{"name": "` + long(50) + `", "url": "https://example.com/"}`, `{"name": "n"}`, `{"name": "n", "url": null}`, `{"name": "n", "url": "example.com"}`,
		`{"name": "n", "url": "https://e.com/` + long(2040) + `"}`, `{"name": "n", "url": "` + long(2049) + `"}`,
		`{"name": "n", "url": "  https://e.com/` + long(2033) + `  "}`,
		`{"name": "n", "url": "https://e.com/", "collectionId": "1"}`, `{"name": "n", "url": "https://e.com/", "collectionId": null}`,
		`{"name": "n", "url": "https://e.com/", "collectionId": 1.5}`, `{"name": "n", "url": "https://e.com/", "collectionName": 1}`,
		`{"name": "n", "url": "https://e.com/", "collectionName": "` + long(51) + `"}`, `null`, `"text"`, `[]`,
	}})
}

type env struct {
	*apitest.Env
	h *Handler
}

func newEnv(t *testing.T) env {
	t.Helper()
	e := apitest.New(t)
	// The test feeds are served on loopback.
	h := &Handler{Deps: e.Deps, Fetch: &safefetch.Client{AllowPrivateNetworkAccess: true}, Settings: Settings{SubscriptionLimit: 20, MaxLinksPerUser: 30000}}
	h.Register(e.Mux)
	return env{e, h}
}

func (e env) id(sql string, args ...any) int {
	e.T.Helper()
	var id int
	if err := e.Deps.Pool.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		e.T.Fatal(err)
	}
	return id
}

func (e env) collection(ownerID int, name string) int {
	return e.id(`INSERT INTO "Collection" (name, "ownerId", "createdById", "updatedAt") VALUES ($1, $2, $2, now()) RETURNING id`, name, ownerID)
}

func (e env) share(userID, collectionID int, canCreate bool) {
	e.Exec(`INSERT INTO "UsersAndCollections" ("userId", "collectionId", "canCreate", "canUpdate", "canDelete", "updatedAt")
		VALUES ($1, $2, $3, false, false, now())`, userID, collectionID, canCreate)
}

type importedLink struct {
	name, url    string
	order        float64
	collectionID int
	indexVersion int // -1 for NULL
}

// links are the links created by userID, oldest first.
func (e env) links(userID int) []importedLink {
	e.T.Helper()
	rows, err := e.Deps.Pool.Query(context.Background(), `SELECT name, url, "collectionOrder", "collectionId", COALESCE("indexVersion", -1) FROM "Link"
		WHERE "createdById" = $1 AND type = 'url' ORDER BY id`, userID)
	if err != nil {
		e.T.Fatal(err)
	}
	defer rows.Close()
	var links []importedLink
	for rows.Next() {
		var l importedLink
		if err := rows.Scan(&l.name, &l.url, &l.order, &l.collectionID, &l.indexVersion); err != nil {
			e.T.Fatal(err)
		}
		links = append(links, l)
	}
	return links
}

// lastBuildDate is the subscription's, or nil; ok false when it's gone.
func (e env) lastBuildDate(subscriptionID int) (date *time.Time, ok bool) {
	e.T.Helper()
	rows, err := e.Deps.Pool.Query(context.Background(), `SELECT "lastBuildDate" FROM "RssSubscription" WHERE id = $1`, subscriptionID)
	if err != nil {
		e.T.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var d *js.Time
		if err := rows.Scan(&d); err != nil {
			e.T.Fatal(err)
		}
		if d != nil {
			date = &d.Time
		}
		ok = true
	}
	return date, ok
}

const testFeed = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Feed</title><lastBuildDate>Mon, 07 Dec 2026 16:38:32 GMT</lastBuildDate>
<item><title>First</title><link>https://1.1.1.1/first</link><pubDate>Sun, 06 Dec 2026 10:00:00 GMT</pubDate></item>
<item><link>https://1.1.1.1/untitled</link><pubDate>Mon, 07 Dec 2026 10:00:00 +0100</pubDate></item>
<item><title>Undated</title><link>https://1.1.1.1/undated</link></item>
<item><title>No link</title><pubDate>Mon, 07 Dec 2026 10:00:00 GMT</pubDate></item>
<item><title>Not http</title><link>ftp://1.1.1.1/x</link><pubDate>Mon, 07 Dec 2026 10:00:00 GMT</pubDate></item>
<item><title>Last</title><link>https://1.1.1.1/last</link><pubDate>2026-12-07T12:00:00Z</pubDate></item>
</channel></rss>`

func feedServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/feed.xml":
			w.Header().Set("Content-Type", "application/rss+xml")
			io.WriteString(w, testFeed)
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<!DOCTYPE html><html><body>Not a feed</body></html>")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSubscribe(t *testing.T) {
	e := newEnv(t)
	feeds := feedServer(t)
	user, other := e.User("user"), e.User("other")
	post := func(token string, body any) *apitest.Response {
		t.Helper()
		return e.Request("POST", "/api/v1/rss", body, token)
	}

	if res := post("", map[string]any{"name": "n", "url": feeds.URL + "/feed.xml"}); res.Code != http.StatusUnauthorized {
		t.Errorf("signed out: %d %s", res.Code, res.Body)
	}
	if res := post(user.Token, map[string]any{"name": "n", "url": "feed"}); res.Code != http.StatusBadRequest || res.Response() != "Error: Invalid URL [url]" {
		t.Errorf("invalid: %d %s", res.Code, res.Body)
	}
	e.Deps.Config.Public.Demo = true
	if res := post(user.Token, map[string]any{"name": "n", "url": feeds.URL + "/feed.xml"}); res.Code != http.StatusBadRequest || res.Response() != api.DemoMessage {
		t.Errorf("demo: %d %s", res.Code, res.Body)
	}
	e.Deps.Config.Public.Demo = false

	// Not a feed: nothing is created, not even the collection asked for.
	res := post(user.Token, map[string]any{"name": "page", "url": feeds.URL + "/page", "collectionName": "Never"})
	if res.Code != http.StatusBadRequest || res.Response() != notAFeed {
		t.Errorf("not a feed: %d %s", res.Code, res.Body)
	}
	res = post(user.Token, map[string]any{"name": "missing", "url": feeds.URL + "/missing"})
	if res.Code != http.StatusBadRequest || res.Response() != notAFeed {
		t.Errorf("missing feed: %d %s", res.Code, res.Body)
	}
	var count int
	e.Deps.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM "RssSubscription" WHERE "ownerId" = $1) + (SELECT count(*) FROM "Collection" WHERE "ownerId" = $1)`,
		user.ID).Scan(&count)
	if count != 0 {
		t.Errorf("%d subscriptions and collections made for feeds that couldn't be read", count)
	}

	// The current items with a date and an http(s) link become links in the
	// user's Unorganized collection, the last of the feed on top.
	before := time.Now().Add(-time.Second)
	res = post(user.Token, map[string]any{"name": "News", "url": feeds.URL + "/feed.xml"})
	if res.Code != http.StatusOK {
		t.Fatalf("subscribe: %d %s", res.Code, res.Body)
	}
	sub := res.Response().(map[string]any)
	var unorganized int
	e.Deps.Pool.QueryRow(context.Background(), `SELECT id FROM "Collection" WHERE "ownerId" = $1 AND name = 'Unorganized' AND "parentId" IS NULL`, user.ID).Scan(&unorganized)
	created, _ := time.Parse(time.RFC3339Nano, sub["createdAt"].(string))
	if len(sub) != 8 || sub["name"] != "News" || sub["url"] != feeds.URL+"/feed.xml" || sub["lastBuildDate"] != nil ||
		sub["ownerId"] != float64(user.ID) || sub["collectionId"] != float64(unorganized) || unorganized == 0 ||
		sub["updatedAt"] != sub["createdAt"] || created.Before(before) {
		t.Errorf("subscription %v", sub)
	}
	subID := int(sub["id"].(float64))
	if date, _ := e.lastBuildDate(subID); date == nil || !date.Equal(time.Date(2026, 12, 7, 16, 38, 32, 0, time.UTC)) {
		t.Errorf("lastBuildDate %v", date)
	}
	version := searchindex.Version
	want := []importedLink{
		{"First", "https://1.1.1.1/first", collectionOrderStep, unorganized, version},
		{"", "https://1.1.1.1/untitled", 2 * collectionOrderStep, unorganized, version},
		{"Last", "https://1.1.1.1/last", 5 * collectionOrderStep, unorganized, version},
	}
	if got := e.links(user.ID); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("links %v, want %v", got, want)
	}

	if res := post(user.Token, map[string]any{"name": "News", "url": feeds.URL + "/feed.xml"}); res.Code != http.StatusBadRequest ||
		res.Response() != "RSS Subscription with that name already exists" {
		t.Errorf("same name: %d %s", res.Code, res.Body)
	}

	// Into a new collection, which joins the user's collection order.
	res = post(user.Token, map[string]any{"name": "Elsewhere", "url": feeds.URL + "/feed.xml", "collectionName": " Feeds "})
	if res.Code != http.StatusOK {
		t.Fatalf("new collection: %d %s", res.Code, res.Body)
	}
	var name string
	var ordered bool
	collectionID := int(res.Response().(map[string]any)["collectionId"].(float64))
	e.Deps.Pool.QueryRow(context.Background(), `SELECT c.name, c.id = ANY(u."collectionOrder") FROM "Collection" c JOIN "User" u ON u.id = c."ownerId" WHERE c.id = $1`,
		collectionID).Scan(&name, &ordered)
	if name != "Feeds" || !ordered {
		t.Errorf("collection %q, ordered %v", name, ordered)
	}

	// Another user's collection.
	theirs := e.collection(other.ID, "theirs")
	if res := post(user.Token, map[string]any{"name": "Theirs", "url": feeds.URL + "/feed.xml", "collectionId": theirs}); res.Code != http.StatusForbidden ||
		res.Response() != "You do not have permission to add a link to this collection" {
		t.Errorf("another's collection: %d %s", res.Code, res.Body)
	}
	e.share(user.ID, theirs, true)
	if res := post(user.Token, map[string]any{"name": "Theirs", "url": feeds.URL + "/feed.xml", "collectionId": theirs}); res.Code != http.StatusOK {
		t.Errorf("shared collection: %d %s", res.Code, res.Body)
	}

	// The server may not fetch internal addresses, unless told to.
	e.h.Fetch = &safefetch.Client{}
	if res := post(other.Token, map[string]any{"name": "Internal", "url": feeds.URL + "/feed.xml"}); res.Code != http.StatusBadRequest ||
		res.Response() != "URL resolves to a blocked internal IP address." {
		t.Errorf("internal: %d %s", res.Code, res.Body)
	}
	e.h.Fetch = &safefetch.Client{AllowPrivateNetworkAccess: true}

	e.h.Settings.SubscriptionLimit = 3
	if res := post(user.Token, map[string]any{"name": "Fourth", "url": feeds.URL + "/feed.xml"}); res.Code != http.StatusForbidden ||
		res.Response() != "You have reached the limit of 3 RSS subscriptions." {
		t.Errorf("limit: %d %s", res.Code, res.Body)
	}

	res = e.Request("GET", "/api/v1/rss", nil, user.Token)
	list, _ := res.Response().([]any)
	if res.Code != http.StatusOK || len(list) != 3 {
		t.Fatalf("list: %d %s", res.Code, res.Body)
	}
	names := map[string]string{}
	for _, s := range list {
		s := s.(map[string]any)
		names[s["name"].(string)] = s["collection"].(map[string]any)["name"].(string)
		if len(s) != 9 || len(s["collection"].(map[string]any)) != 1 || s["ownerId"] != float64(user.ID) {
			t.Errorf("listed %v", s)
		}
	}
	if fmt.Sprint(names) != "map[Elsewhere:Feeds News:Unorganized Theirs:theirs]" {
		t.Errorf("listed %v", names)
	}
	if res := e.Request("GET", "/api/v1/rss", nil, other.Token); res.Code != http.StatusOK || string(res.Body) != `{"response":[]}` {
		t.Errorf("none: %d %s", res.Code, res.Body)
	}
}

func TestDelete(t *testing.T) {
	e := newEnv(t)
	user, other := e.User("user"), e.User("other")
	c := e.collection(user.ID, "c")
	sub := e.id(`INSERT INTO "RssSubscription" (name, url, "collectionId", "ownerId", "updatedAt") VALUES ('s', 'https://1.1.1.1/f', $1, $2, now()) RETURNING id`, c, user.ID)
	path := fmt.Sprintf("/api/v1/rss/%d", sub)

	for _, c := range []struct {
		path, token string
		status      int
		response    any
	}{
		{path, "", http.StatusUnauthorized, nil},
		{path, other.Token, http.StatusForbidden, "Permission denied."},
		{"/api/v1/rss/0", user.Token, http.StatusNotFound, "RSS subscription not found."},
		{"/api/v1/rss/abc", user.Token, http.StatusInternalServerError, "Internal Server Error"},
		{"/api/v1/rss/1.5", user.Token, http.StatusNotFound, "RSS subscription not found."},
		{"/api/v1/rss/99999999999", user.Token, http.StatusInternalServerError, "Internal Server Error"},
		{path, user.Token, http.StatusOK, "RSS subscription deleted."},
		{path, user.Token, http.StatusNotFound, "RSS subscription not found."},
	} {
		res := e.Request("DELETE", c.path, nil, c.token)
		if res.Code != c.status || (c.response != nil && res.Response() != c.response) {
			t.Errorf("%s signed in %v: %d %s", c.path, c.token != "", res.Code, res.Body)
		}
	}
	if res := e.Request("GET", path, nil, user.Token); res.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", res.Code)
	}
}

// The cases of packages/lib/rssHandler.integration.test.ts, plus the ones
// the subscription route never meets (an existing lastBuildDate, limits).
func TestImportItems(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner, writer, viewer, former := e.User("owner"), e.User("writer"), e.User("viewer"), e.User("former")
	collection := e.collection(owner.ID, "c")
	e.share(writer.ID, collection, true)
	e.share(viewer.ID, collection, false)
	e.share(former.ID, collection, true)

	now := time.Now().UTC().Truncate(time.Second)
	text := func(s string) value { return value{set: true, isText: true, text: s} }
	feedWith := func(links ...string) *feed {
		f := &feed{lastBuildDate: text(utcString(now))}
		for _, l := range links {
			f.items = append(f.items, item{title: text(l), link: text("https://1.1.1.1/" + l), pubDate: &jsDate{t: now, valid: true}})
		}
		return f
	}
	subscribe := func(ownerID, collectionID int, lastBuildDate *time.Time) *subscription {
		t.Helper()
		s := &subscription{}
		err := e.Deps.Pool.QueryRow(ctx, `INSERT INTO "RssSubscription" AS s (name, url, "collectionId", "ownerId", "lastBuildDate", "updatedAt")
			VALUES ($1, 'https://1.1.1.1/feed', $2, $3, $4, now()) RETURNING `+subscriptionColumns,
			"s-"+apitest.RandomHex(4), collectionID, ownerID, lastBuildDate).Scan(s.dest()...)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	imported := func(userID int) string {
		var names []string
		for _, l := range e.links(userID) {
			names = append(names, l.name)
		}
		return strings.Join(names, " ")
	}

	t.Run("imports items for the collection owner", func(t *testing.T) {
		s := subscribe(owner.ID, collection, nil)
		if err := e.h.importItems(ctx, s, feedWith("owner")); err != nil || imported(owner.ID) != "owner" {
			t.Errorf("%v, imported %q", err, imported(owner.ID))
		}
		if date, _ := e.lastBuildDate(s.ID); date == nil || !date.Equal(now) {
			t.Errorf("lastBuildDate %v", date)
		}
	})
	t.Run("imports items for a member who can add links", func(t *testing.T) {
		s := subscribe(writer.ID, collection, nil)
		if err := e.h.importItems(ctx, s, feedWith("writer")); err != nil || imported(writer.ID) != "writer" {
			t.Errorf("%v, imported %q", err, imported(writer.ID))
		}
	})
	t.Run("deletes the subscription of a member who can't add links", func(t *testing.T) {
		s := subscribe(viewer.ID, collection, nil)
		if err := e.h.importItems(ctx, s, feedWith("viewer")); err != nil || imported(viewer.ID) != "" {
			t.Errorf("%v, imported %q", err, imported(viewer.ID))
		}
		if _, exists := e.lastBuildDate(s.ID); exists {
			t.Error("subscription kept")
		}
	})
	t.Run("deletes the subscription once the subscriber is removed from the collection", func(t *testing.T) {
		s := subscribe(former.ID, collection, nil)
		e.Exec(`DELETE FROM "UsersAndCollections" WHERE "userId" = $1 AND "collectionId" = $2`, former.ID, collection)
		if err := e.h.importItems(ctx, s, feedWith("former")); err != nil || imported(former.ID) != "" {
			t.Errorf("%v, imported %q", err, imported(former.ID))
		}
		if _, exists := e.lastBuildDate(s.ID); exists {
			t.Error("subscription kept")
		}
	})
	t.Run("deletes the subscription even when the feed has nothing new", func(t *testing.T) {
		s := subscribe(viewer.ID, collection, &now)
		quiet := &feed{lastBuildDate: text(utcString(time.UnixMilli(0)))}
		if err := e.h.importItems(ctx, s, quiet); err != nil {
			t.Error(err)
		}
		if _, exists := e.lastBuildDate(s.ID); exists {
			t.Error("subscription kept")
		}
	})

	t.Run("imports only what is newer than the last build", func(t *testing.T) {
		user := e.User("since")
		c := e.collection(user.ID, "since")
		earlier := now.Add(-time.Hour)
		s := subscribe(user.ID, c, &earlier)
		f := &feed{items: []item{
			{title: text("old"), link: text("https://1.1.1.1/old"), pubDate: &jsDate{t: earlier, valid: true}},
			{title: text("new"), link: text("https://1.1.1.1/new"), pubDate: &jsDate{t: now, valid: true}},
			{title: text("bad date"), link: text("https://1.1.1.1/bad"), pubDate: &jsDate{}},
		}}
		if err := e.h.importItems(ctx, s, f); err != nil || imported(user.ID) != "new" {
			t.Errorf("%v, imported %q", err, imported(user.ID))
		}
		// Without a lastBuildDate the feed's newest item counts.
		if date, _ := e.lastBuildDate(s.ID); date == nil || !date.Equal(now) {
			t.Errorf("lastBuildDate %v", date)
		}
		// Nothing newer: nothing happens.
		if err := e.h.importItems(ctx, &subscription{ID: s.ID, OwnerID: user.ID, CollectionID: c, LastBuildDate: &js.Time{Time: now}}, f); err != nil ||
			imported(user.ID) != "new" {
			t.Errorf("again: %v, imported %q", err, imported(user.ID))
		}
	})

	t.Run("skips the items past the user's link limit", func(t *testing.T) {
		user := e.User("limit")
		s := subscribe(user.ID, e.collection(user.ID, "limit"), nil)
		e.h.Settings.MaxLinksPerUser = 1
		defer func() { e.h.Settings.MaxLinksPerUser = 30000 }()
		if err := e.h.importItems(ctx, s, feedWith("a", "b")); err != nil || imported(user.ID) != "" {
			t.Errorf("%v, imported %q", err, imported(user.ID))
		}
		if date, _ := e.lastBuildDate(s.ID); date != nil {
			t.Errorf("lastBuildDate %v", date)
		}
	})

	t.Run("keeps the other links when a title isn't text", func(t *testing.T) {
		user := e.User("object")
		s := subscribe(user.ID, e.collection(user.ID, "object"), nil)
		f := feedWith("kept")
		f.items = append(f.items, item{title: value{set: true}, link: text("https://1.1.1.1/object"), pubDate: &jsDate{t: now, valid: true}})
		if err := e.h.importItems(ctx, s, f); err == nil || imported(user.ID) != "kept" {
			t.Errorf("%v, imported %q", err, imported(user.ID))
		}
		if date, _ := e.lastBuildDate(s.ID); date != nil {
			t.Errorf("lastBuildDate %v", date)
		}
	})

	t.Run("fails on an empty lastBuildDate", func(t *testing.T) {
		user := e.User("empty")
		s := subscribe(user.ID, e.collection(user.ID, "empty"), nil)
		f := feedWith("x")
		f.lastBuildDate = text("")
		if err := e.h.importItems(ctx, s, f); err == nil || imported(user.ID) != "" {
			t.Errorf("%v, imported %q", err, imported(user.ID))
		}
	})
}

func TestCollectionFeed(t *testing.T) {
	e := newEnv(t)
	now := time.Date(2026, 12, 7, 16, 38, 32, 0, time.UTC)
	e.Deps.Now = func() time.Time { return now }
	user := e.User("feed")
	public := e.collection(user.ID, "Shared & <public>")
	e.Exec(`UPDATE "Collection" SET "isPublic" = true, description = 'About it' WHERE id = $1`, public)
	private := e.collection(user.ID, "private")
	for i := range 21 {
		url := fmt.Sprintf("'https://example.com/%d'", i)
		if i == 20 {
			url = "NULL"
		}
		e.Exec(`INSERT INTO "Link" (name, url, "collectionId", "collectionOrder", "createdAt", "updatedAt")
			VALUES ($1, `+url+`, $2, 1, $3, now())`, fmt.Sprintf("link %d", i), public, now.Add(time.Duration(i)*time.Minute))
	}

	get := func(path string, header http.Header) *apitest.Response {
		return e.Request("GET", "http://lv.example"+path, nil, "", header)
	}
	feedPath := fmt.Sprintf("/public/collections/%d/rss", public)
	res := get(feedPath, http.Header{"X-Forwarded-Proto": {"https"}})
	body := string(res.Body)
	site := fmt.Sprintf("https://lv.example/public/collections/%d", public)
	if res.Code != http.StatusOK || res.Header.Get("Content-Type") != "text/xml" || strings.Count(body, "<item>") != 20 ||
		!strings.Contains(body, "<title><![CDATA[Shared & <public>]]></title>\n        <description><![CDATA[About it]]></description>\n        <link>"+site+"</link>") ||
		!strings.Contains(body, "<lastBuildDate>Mon, 07 Dec 2026 16:38:32 GMT</lastBuildDate>") ||
		!strings.Contains(body, `<atom:link href="`+site+`/rss"`) {
		t.Fatalf("feed: %d %v\n%s", res.Code, res.Header, body)
	}
	// Newest first; the oldest of 21 is left out.
	first := "<item>\n            <title><![CDATA[link 20]]></title>\n            <guid isPermaLink=\"false\">link 20</guid>\n            <pubDate>Mon, 07 Dec 2026 16:58:32 GMT</pubDate>"
	if !strings.Contains(body, first) || strings.Index(body, "[link 19]") > strings.Index(body, "[link 1]") || strings.Contains(body, "[link 0]") {
		t.Errorf("items:\n%s", body)
	}

	// The same under /api/v1; the scheme is http without a proxy saying otherwise.
	res = get(fmt.Sprintf("/api/v1/public/collections/%d/rss", public), nil)
	if want := strings.ReplaceAll(body, "https://", "http://"); res.Code != http.StatusOK || strings.ReplaceAll(string(res.Body), "https://example.com", "http://example.com") != want {
		t.Errorf("/api/v1: %d\n%s", res.Code, res.Body)
	}

	for _, c := range []struct {
		id     string
		status int
	}{{fmt.Sprint(private), 404}, {"abc", 404}, {"0", 404}, {"-1", 404}, {"1.5", 404}, {"Infinity", 404}, {"99999999999", 500}} {
		res := get("/public/collections/"+c.id+"/rss", nil)
		body := map[int]string{404: "Not Found", 500: "Internal Server Error"}[c.status]
		if res.Code != c.status || string(res.Body) != body || res.Header["Content-Type"] != nil {
			t.Errorf("%s: %d %v %q", c.id, res.Code, res.Header, res.Body)
		}
	}
	if res := e.Request("POST", feedPath, nil, ""); res.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", res.Code)
	}
}
