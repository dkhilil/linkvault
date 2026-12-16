package links

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/analytics"
	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
	"github.com/hankeybannister/linkvault/apps/server/internal/searchindex"
)

func TestLoadSettings(t *testing.T) {
	for _, c := range []struct {
		max     string
		want    float64
		disable string
	}{{"", 30000, ""}, {"abc", 30000, "true"}, {"0", 30000, "1"}, {"5", 5, "TRUE"}} {
		s := LoadSettings(func(k string) string {
			return map[string]string{"MAX_LINKS_PER_USER": c.max, "DISABLE_DEPRECATED_ROUTES": c.disable}[k]
		})
		if s.MaxLinksPerUser != c.want || s.DisableDeprecatedRoutes != (c.disable == "true") {
			t.Errorf("%q %q: %+v", c.max, c.disable, s)
		}
	}
}

// The legacy list keeps the filter Prisma made of getLinks' where: tagId,
// pinnedOnly and searchQueryString each narrow the list only when given,
// and together match links meeting any of them.
func TestList(t *testing.T) {
	e := newEnv(t)
	owner, friend := e.User("owner"), e.User("friend")
	mine := e.collection(owner.ID, "mine")
	shared := e.collection(friend.ID, "shared")
	private := e.collection(friend.ID, "private")
	e.share(owner.ID, shared, false, false, false)

	tagged := e.link(mine, "tagged", 3)
	pinned := e.link(mine, "pinned", 1)
	named := e.link(mine, "Match_me", 2)
	theirs := e.link(shared, "theirs", 1)
	e.link(private, "hidden", 1)
	news := e.tag(owner.ID, "news", tagged)
	e.tag(friend.ID, "friendtag", theirs)
	e.pin(pinned, owner.ID)

	list := func(query string, want ...int) {
		t.Helper()
		res := e.Request("GET", "/api/v1/links"+query, nil, owner.Token)
		if res.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", query, res.Code, res.Body)
		}
		if got := ids(res.Response()); !equal(got, want) {
			t.Errorf("%s: %v, want %v", query, got, want)
		}
	}
	list("", theirs, named, pinned, tagged)
	list("?sort=1", tagged, pinned, named, theirs)
	list(fmt.Sprintf("?sort=4&collectionId=%d", mine), tagged, named, pinned)
	list("?sort=4", theirs, named, pinned, tagged) // custom order needs a collection
	list(fmt.Sprintf("?tagId=%d", news), tagged)
	list("?pinnedOnly=true", pinned)
	list("?pinnedOnly=1", theirs, named, pinned, tagged)
	list(fmt.Sprintf("?tagId=%d&pinnedOnly=true", news), pinned, tagged)
	list("?searchQueryString=MATCH", named)
	list("?searchQueryString=example.com/theirs", theirs)
	list("?searchQueryString=friendtag", theirs) // a member sees tags of shared links
	list("?searchQueryString=M_tch", named)      // LIKE's wildcards still work
	list("?searchQueryString=match&pinnedOnly=true", named, pinned)
	list(fmt.Sprintf("?collectionId=%d", shared), theirs)
	list(fmt.Sprintf("?collectionId=%d", private))
	list("?tagId=1.5")
	list("?collectionId=abc&tagId=0", theirs, named, pinned, tagged)
	list(fmt.Sprintf("?cursor=%d", named), pinned, tagged)
	list(fmt.Sprintf("?cursor=%d&sort=4&collectionId=%d", named, mine), pinned)
	list("?cursor=1.5")

	res := e.Request("GET", "/api/v1/links", nil, owner.Token).Response().([]any)
	first := res[0].(map[string]any)
	if first["collection"].(map[string]any)["name"] != "shared" || len(first["tags"].([]any)) != 1 || len(first["pinnedBy"].([]any)) != 0 {
		t.Errorf("relations %v", first)
	}
	if _, ok := first["textContent"]; !ok {
		t.Errorf("textContent left out: %v", first)
	}
	if p := res[2].(map[string]any)["pinnedBy"].([]any); len(p) != 1 || num(p[0].(map[string]any)["id"]) != owner.ID {
		t.Errorf("pinnedBy %v", p)
	}

	for _, q := range []string{"?collectionId=1e12", "?tagId=99999999999", "?cursor=1e12", "?searchQueryString=a&searchQueryString=b"} {
		if code := e.Request("GET", "/api/v1/links"+q, nil, owner.Token).Code; code != http.StatusInternalServerError {
			t.Errorf("%s: %d", q, code)
		}
	}
	if code := e.Request("GET", "/api/v1/links", nil, "").Code; code != http.StatusUnauthorized {
		t.Errorf("signed out: %d", code)
	}

	e.h.Settings.DisableDeprecatedRoutes = true
	if res := e.Request("GET", "/api/v1/links", nil, owner.Token); res.Code != http.StatusBadRequest || res.Response() != deprecatedMessage {
		t.Errorf("deprecated: %d %s", res.Code, res.Body)
	}
}

func TestCreate(t *testing.T) {
	e := newEnv(t)
	owner, friend := e.User("owner"), e.User("friend")

	// A private address is never fetched: the link is kept as is, with
	// nothing to preserve.
	res := e.Request("POST", "/api/v1/links", map[string]any{
		"url": " http://127.0.0.1:9/private ", "description": "note",
		"tags": []any{map[string]any{"name": " x "}, map[string]any{"name": "x"}},
	}, owner.Token)
	if res.Code != http.StatusOK {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	link := res.Response().(map[string]any)
	if link["name"] != "http://127.0.0.1:9/private" || link["url"] != "http://127.0.0.1:9/private" || link["type"] != "url" ||
		link["pdf"] != "unavailable" || link["lastPreserved"] == nil || link["indexVersion"] != nil || link["description"] != "note" {
		t.Errorf("link %v", link)
	}
	if _, ok := link["pinnedBy"]; ok {
		t.Errorf("pinnedBy included: %v", link)
	}
	if tags := link["tags"].([]any); len(tags) != 1 || tags[0].(map[string]any)["name"] != "x" {
		t.Errorf("tags %v", tags)
	}
	collection := link["collection"].(map[string]any)
	id := num(link["id"])
	if collection["name"] != "Unorganized" || num(link["collectionOrder"]) != collectionOrderStep {
		t.Errorf("collection %v, order %v", collection, link["collectionOrder"])
	}
	if v := column[*int](e, id, `"indexVersion"`); v == nil || *v != searchindex.Version {
		t.Errorf("not indexed: %v", v)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "archives", strconv.Itoa(num(collection["id"])))); err != nil {
		t.Errorf("folder: %v", err)
	}

	// The default collection is made once, and stays out of the user's order.
	again := e.Request("POST", "/api/v1/links", map[string]any{"name": "second"}, owner.Token).Response().(map[string]any)
	if num(again["collectionId"]) != num(collection["id"]) || num(again["collectionOrder"]) != 2*collectionOrderStep || again["url"] != nil {
		t.Errorf("second %v", again)
	}
	var order []int
	e.Deps.Pool.QueryRow(context.Background(), `SELECT "collectionOrder" FROM "User" WHERE id = $1`, owner.ID).Scan(&order)
	if len(order) != 0 {
		t.Errorf("collectionOrder %v", order)
	}

	// Named collections are made and ordered; "Unorganized" is found.
	named := e.Request("POST", "/api/v1/links", map[string]any{"name": "n", "collection": map[string]any{"name": " Reading "}}, owner.Token).Response().(map[string]any)
	if c := named["collection"].(map[string]any); c["name"] != "Reading" {
		t.Errorf("named %v", c)
	}
	unorganized := e.Request("POST", "/api/v1/links", map[string]any{"name": "u", "collection": map[string]any{"name": "Unorganized"}}, owner.Token).Response().(map[string]any)
	if num(unorganized["collectionId"]) != num(collection["id"]) {
		t.Errorf("Unorganized by name %v", unorganized)
	}
	e.Deps.Pool.QueryRow(context.Background(), `SELECT "collectionOrder" FROM "User" WHERE id = $1`, owner.ID).Scan(&order)
	if len(order) != 1 || order[0] != num(named["collectionId"]) {
		t.Errorf("collectionOrder %v", order)
	}

	// Collections by id: the owner's, or shared with leave to add links.
	theirs := e.collection(friend.ID, "theirs")
	open := e.collection(friend.ID, "open")
	e.share(owner.ID, open, true, false, false)
	for _, c := range []struct {
		id   any
		code int
	}{{theirs, 400}, {open, 200}, {2147483000, 400}, {1.5, 400}, {1e12, 500}} {
		res := e.Request("POST", "/api/v1/links", map[string]any{"name": "c", "collection": map[string]any{"id": c.id}}, owner.Token)
		if res.Code != c.code || (c.code == 400 && res.Response() != "Collection is not accessible.") {
			t.Errorf("collection %v: %d %s", c.id, res.Code, res.Body)
		}
	}

	// The image path is set after the link is answered.
	img := e.Request("POST", "/api/v1/links", map[string]any{"name": "i", "image": "png"}, owner.Token).Response().(map[string]any)
	if img["image"] != nil || column[string](e, num(img["id"]), "image") != fmt.Sprintf("archives/%d/%d.png", num(img["collectionId"]), num(img["id"])) {
		t.Errorf("image %v", img)
	}
	if typed := e.Request("POST", "/api/v1/links", map[string]any{"type": "pdf"}, owner.Token).Response().(map[string]any); typed["type"] != "pdf" || typed["name"] != "" {
		t.Errorf("typed %v", typed)
	}

	for _, c := range []struct {
		body any
		want string
	}{
		{map[string]any{"url": "not a url"}, "Error: Invalid URL [url]"},
		{map[string]any{"url": "http://a b/"}, "Error: Invalid URL [url]"},
		{map[string]any{"type": "video"}, `Error: Invalid option: expected one of "url"|"pdf"|"image" [type]`},
		{`"text"`, "Error: Invalid input: expected object, received string []"},
	} {
		if res := e.Request("POST", "/api/v1/links", c.body, owner.Token); res.Code != http.StatusBadRequest || res.Response() != c.want {
			t.Errorf("%v: %d %s", c.body, res.Code, res.Body)
		}
	}

	e.Deps.Config.Public.Demo = true
	if res := e.Request("POST", "/api/v1/links", map[string]any{"name": "d"}, owner.Token); res.Code != http.StatusBadRequest || res.Response() != api.DemoMessage {
		t.Errorf("demo %d %s", res.Code, res.Body)
	}
}

func TestCreateFetchesTitle(t *testing.T) {
	e := newEnv(t)
	// Test servers listen on loopback, which the server may only fetch when told to.
	e.h.Fetch = &safefetch.Client{AllowPrivateNetworkAccess: true}
	user := e.User("fetch")
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/doc":
			w.Header().Set("Content-Type", "application/pdf")
		case "/doc-params":
			w.Header().Set("Content-Type", "application/pdf; qs=0.001")
		case "/img":
			w.Header().Set("Content-Type", "image/webp")
		default:
			w.Write([]byte("<html><head><title>The page</title></head></html>"))
		}
	}))
	defer site.Close()

	for _, c := range []struct{ path, name, typ, wantName string }{
		{"/", "", "url", "The page"},
		{"/", "Mine", "url", "Mine"},
		{"/doc", "", "pdf", site.URL + "/doc"},
		{"/doc-params", "", "url", site.URL + "/doc-params"},
		{"/img", "", "image", site.URL + "/img"},
	} {
		link := e.Request("POST", "/api/v1/links", map[string]any{"url": site.URL + c.path, "name": c.name}, user.Token).Response().(map[string]any)
		if link["name"] != c.wantName || link["type"] != c.typ || link["pdf"] != nil || link["lastPreserved"] != nil {
			t.Errorf("%s: %v", c.path, link)
		}
	}
}

func TestCreateLimits(t *testing.T) {
	e := newEnv(t)
	user := e.User("dup")
	mine := e.collection(user.ID, "mine")
	e.Exec(`INSERT INTO "Link" (url, "collectionId", "collectionOrder", "createdById", "updatedAt") VALUES ('https://example.com/a', $1, 1, $2, now())`, mine, user.ID)

	post := func(body map[string]any) (int, any) {
		res := e.Request("POST", "/api/v1/links", body, user.Token)
		return res.Code, res.Response()
	}
	if code, _ := post(map[string]any{"url": "http://10.0.0.1/a", "collection": map[string]any{"id": mine}}); code != 200 {
		t.Fatalf("without preventDuplicateLinks: %d", code)
	}

	e.Exec(`UPDATE "User" SET "preventDuplicateLinks" = true WHERE id = $1`, user.ID)
	for _, url := range []string{"https://example.com/a", "https://example.com/a//", "https://www.example.com/a"} {
		if code, msg := post(map[string]any{"url": url}); code != http.StatusConflict || msg != "Link already exists" {
			t.Errorf("%s: %d %v", url, code, msg)
		}
	}
	if code, _ := post(map[string]any{"name": "no url"}); code != 200 {
		t.Errorf("without a URL: %d", code)
	}

	e.h.Settings.MaxLinksPerUser = 3
	if code, msg := post(map[string]any{"name": "one too many"}); code != http.StatusBadRequest || msg != "You have reached the maximum number of links allowed." {
		t.Errorf("limit: %d %v", code, msg)
	}
}

// Ported from usageAnalytics*.integration.test.ts: the link_created event
// carries the link's type and nothing the user saved.
func TestLinkCreatedEvent(t *testing.T) {
	e := newEnv(t)
	ph := e.PostHog()
	user := e.User("events")

	res := e.Request("POST", "/api/v1/links", map[string]any{
		"url": "http://127.0.0.1:9/private-bookmark", "name": "My private bookmark", "description": "A note about it",
		"tags": []any{map[string]any{"name": "secret-tag"}},
	}, user.Token)
	if res.Code != 200 {
		t.Fatal(res.Code)
	}
	// Events are sent in the background, so the first is waited for before
	// the second, to keep their order.
	ph.Events()
	e.Request("POST", "/api/v1/links", map[string]any{"url": "http://127.0.0.1:9/from-phone"}, user.Token,
		http.Header{"User-Agent": {"Linkwarden/42 CFNetwork/3826.500.111 Darwin/25.0.0"}})

	// Nothing for a rejected link, a request that isn't signed in, or a user who turned analytics off.
	e.Request("POST", "/api/v1/links", map[string]any{"url": "not a url"}, user.Token)
	e.Request("POST", "/api/v1/links", map[string]any{"url": "http://127.0.0.1:9/anonymous"}, "")
	off := e.User("off", apitest.UserOptions{NoAnalytics: true})
	if code := e.Request("POST", "/api/v1/links", map[string]any{"url": "http://127.0.0.1:9/opted-out"}, off.Token).Code; code != 200 {
		t.Fatal(code)
	}

	events := ph.Events()
	if len(events) != 2 {
		t.Fatalf("events %+v", events)
	}
	for i, platform := range []string{"api", "mobile"} {
		ev := events[i]
		if ev.Event != "link_created" || ev.DistinctID != strconv.Itoa(user.ID) || ev.Properties["type"] != "url" || ev.Properties["platform"] != platform {
			t.Errorf("event %d: %+v", i, ev)
		}
	}
	sent := fmt.Sprint(events)
	for _, secret := range []string{"private-bookmark", "My private bookmark", "A note about it", "secret-tag", "from-phone"} {
		if strings.Contains(sent, secret) {
			t.Errorf("event carries %q", secret)
		}
	}
}

// Ported from usageAnalyticsEdgeCases.integration.test.ts: a PostHog that
// fails or hangs neither loses nor delays the link.
func TestCreateWhenPostHogFails(t *testing.T) {
	for _, mode := range []string{"error", "hang"} {
		t.Run(mode, func(t *testing.T) {
			e := newEnv(t)
			release := make(chan struct{})
			posthog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode == "hang" {
					<-release
				}
				http.Error(w, `{"error":"down"}`, http.StatusInternalServerError)
			}))
			t.Cleanup(posthog.Close)
			t.Cleanup(func() { close(release) }) // runs first
			e.Deps.Analytics = analytics.New("phc_test", posthog.URL)
			user := e.User("posthog-" + mode)

			started := time.Now()
			res := e.Request("POST", "/api/v1/links", map[string]any{"url": "http://127.0.0.1:9/kept"}, user.Token)
			if res.Code != 200 || time.Since(started) > 2*time.Second {
				t.Fatalf("%d after %v", res.Code, time.Since(started))
			}
			if n := e.linkCount(`id = $1`, num(res.Response().(map[string]any)["id"])); n != 1 {
				t.Errorf("saved %d", n)
			}
		})
	}
}

func TestGet(t *testing.T) {
	e := newEnv(t)
	owner, member, outsider := e.User("owner"), e.User("member"), e.User("outsider")
	mine := e.collection(owner.ID, "mine")
	e.share(member.ID, mine, false, false, false)
	link := e.link(mine, "l", 1)
	e.pin(link, member.ID)

	path := fmt.Sprintf("/api/v1/links/%d", link)
	if got := e.Request("GET", path, nil, owner.Token).Response().(map[string]any); num(got["id"]) != link || len(got["pinnedBy"].([]any)) != 0 {
		t.Errorf("owner %v", got)
	}
	if got := e.Request("GET", path, nil, member.Token).Response().(map[string]any); len(got["pinnedBy"].([]any)) != 1 {
		t.Errorf("member %v", got)
	}
	for _, c := range []struct {
		path, token string
		code        int
		want        any
	}{
		{path, outsider.Token, 401, "Collection is not accessible."},
		{"/api/v1/links/abc", owner.Token, 401, "Please choose a valid link."},
		{"/api/v1/links/0", owner.Token, 401, "Please choose a valid link."},
		{"/api/v1/links/1.5", owner.Token, 401, "Collection is not accessible."},
		{"/api/v1/links/1e10", owner.Token, 500, "Internal Server Error"},
	} {
		if res := e.Request("GET", c.path, nil, c.token); res.Code != c.code || res.Response() != c.want {
			t.Errorf("%s: %d %s", c.path, res.Code, res.Body)
		}
	}
}

func TestUpdate(t *testing.T) {
	e := newEnv(t)
	owner, member, viewer := e.User("owner"), e.User("member"), e.User("viewer")
	mine := e.collection(owner.ID, "mine")
	other := e.collection(owner.ID, "other")
	e.share(member.ID, mine, true, true, true)
	e.share(viewer.ID, mine, false, false, false)
	link := e.link(mine, "l", 1)
	e.link(other, "top of other", 5*collectionOrderStep)
	e.tag(owner.ID, "old", link)
	e.files(mine, link)
	path := fmt.Sprintf("/api/v1/links/%d", link)
	body := func(changes map[string]any) map[string]any {
		b := map[string]any{"id": 0, "name": "Renamed", "url": "https://example.com/l", "description": nil,
			"collection": map[string]any{"id": mine, "ownerId": owner.ID},
			"tags":       []any{map[string]any{"name": "a"}, map[string]any{"name": "a"}, map[string]any{"name": ""}}}
		for k, v := range changes {
			if v == nil {
				delete(b, k)
			} else {
				b[k] = v
			}
		}
		return b
	}

	// Same URL: the tags are replaced and the preserved files stay.
	res := e.Request("PUT", path, body(nil), owner.Token)
	got := res.Response().(map[string]any)
	if res.Code != 200 || got["name"] != "Renamed" || got["description"] != "" || len(got["tags"].([]any)) != 1 || got["indexVersion"] != nil {
		t.Fatalf("%d %v", res.Code, got)
	}
	if _, ok := got["pinnedBy"]; !ok {
		t.Errorf("the owner gets pinnedBy: %v", got)
	}
	if len(e.stored(mine, link)) != 3 {
		t.Errorf("files gone with the URL unchanged")
	}
	if v := column[*int](e, link, `"indexVersion"`); v == nil || *v != searchindex.Version {
		t.Errorf("not indexed: %v", v)
	}

	for _, c := range []struct {
		name    string
		changes map[string]any
		token   string
		want    string
	}{
		{"url missing", map[string]any{"url": nil}, owner.Token, "Invalid URL."},
		{"url invalid", map[string]any{"url": "nope"}, owner.Token, "Invalid URL."},
		{"url emptied", map[string]any{"url": ""}, owner.Token, "Invalid URL."},
		{"no target", map[string]any{"collection": map[string]any{"id": 0, "ownerId": owner.ID}}, owner.Token, "Target collection does not match the data."},
		{"member moves", map[string]any{"collection": map[string]any{"id": other, "ownerId": owner.ID}}, member.Token, "Target collection does not match the data."},
		{"viewer edits", nil, viewer.Token, "Collection is not accessible."},
	} {
		if res := e.Request("PUT", path, body(c.changes), c.token); res.Code != 401 || res.Response() != c.want {
			t.Errorf("%s: %d %s", c.name, res.Code, res.Body)
		}
	}

	// A new URL drops what was preserved for the old one.
	got = e.Request("PUT", path, body(map[string]any{"url": "https://example.com/new"}), member.Token).Response().(map[string]any)
	if got["url"] != "https://example.com/new" || len(e.stored(mine, link)) != 0 {
		t.Errorf("new url %v, files %v", got, e.stored(mine, link))
	}
	if _, ok := got["pinnedBy"]; ok {
		t.Errorf("a member gets no pinnedBy: %v", got)
	}

	// Moving takes the files along and puts the link on top.
	e.files(mine, link)
	got = e.Request("PUT", path, body(map[string]any{"url": "https://example.com/new", "collection": map[string]any{"id": other, "ownerId": owner.ID}}), owner.Token).Response().(map[string]any)
	if num(got["collectionId"]) != other || num(got["collectionOrder"]) != 6*collectionOrderStep || len(e.stored(other, link)) != 3 || len(e.stored(mine, link)) != 0 {
		t.Errorf("moved %v, files %v", got, e.stored(other, link))
	}

	// Members pin to their own dashboard, without changing the link.
	shared := e.link(mine, "shared", 1)
	before := column[time.Time](e, shared, `"updatedAt"`)
	res = e.Request("PUT", fmt.Sprintf("/api/v1/links/%d", shared), body(map[string]any{"url": "x", "pinnedBy": []any{map[string]any{"id": viewer.ID}}}), viewer.Token)
	got = res.Response().(map[string]any)
	if _, ok := got["tags"]; res.Code != 200 || ok || got["collection"] == nil {
		t.Errorf("pin %d %v", res.Code, got)
	}
	if n := e.id(`SELECT count(*)::int FROM "_PinnedLinks" WHERE "A" = $1 AND "B" = $2`, shared, viewer.ID); n != 1 || !column[time.Time](e, shared, `"updatedAt"`).Equal(before) {
		t.Errorf("pinned %d", n)
	}

	if res := e.Request("PUT", "/api/v1/links/1e10", body(nil), owner.Token); res.Code != 500 {
		t.Errorf("1e10: %d", res.Code)
	}
	if res := e.Request("PUT", path, map[string]any{}, owner.Token); res.Code != 400 || res.Response() != "Error: Invalid input: expected number, received undefined [id]" {
		t.Errorf("validation %d %s", res.Code, res.Body)
	}
}

func TestUpdateMany(t *testing.T) {
	e := newEnv(t)
	owner, friend := e.User("owner"), e.User("friend")
	mine := e.collection(owner.ID, "mine")
	other := e.collection(owner.ID, "other")
	theirs := e.collection(friend.ID, "theirs")
	e.share(owner.ID, theirs, true, true, true)
	a, b, s := e.link(mine, "a", 1), e.link(mine, "b", 2), e.link(theirs, "s", 1)
	e.tag(owner.ID, "old", a)

	put := func(body any) (int, any) {
		res := e.Request("PUT", "/api/v1/links", body, owner.Token)
		return res.Code, res.Response()
	}
	tagNames := func(link int) string {
		var names string
		e.Deps.Pool.QueryRow(context.Background(), `SELECT coalesce(string_agg(t.name, ',' ORDER BY t.name), '') FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B" WHERE lt."A" = $1`, link).Scan(&names)
		return names
	}

	if code, msg := put(map[string]any{"links": []any{map[string]any{"id": a}, map[string]any{"id": b}}, "newData": map[string]any{"tags": []any{map[string]any{"name": "bulk"}}}}); code != 200 || msg != "All links updated successfully" {
		t.Fatalf("%d %v", code, msg)
	}
	if tagNames(a) != "bulk,old" || tagNames(b) != "bulk" {
		t.Errorf("added: %q %q", tagNames(a), tagNames(b))
	}
	put(map[string]any{"links": []any{map[string]any{"id": a}}, "removePreviousTags": 1, "newData": map[string]any{"tags": []any{map[string]any{"name": "only"}}}})
	if tagNames(a) != "only" {
		t.Errorf("replaced: %q", tagNames(a))
	}

	// The shared link can't be moved; the owner's still is.
	code, msg := put(map[string]any{"links": []any{map[string]any{"id": s}, map[string]any{"id": b}, map[string]any{"id": 2147483000}}, "newData": map[string]any{"collectionId": other}})
	if code != 400 || msg != "Some links failed to update" || column[int](e, b, `"collectionId"`) != other || column[int](e, s, `"collectionId"`) != theirs {
		t.Errorf("move %d %v", code, msg)
	}

	for _, body := range []any{map[string]any{"newData": map[string]any{}}, map[string]any{"links": []any{nil}}, map[string]any{"links": []any{map[string]any{"id": a}}}, `"text"`} {
		if code, _ := put(body); code != 500 {
			t.Errorf("%v: %d", body, code)
		}
	}
}

func TestDelete(t *testing.T) {
	e := newEnv(t)
	owner, member := e.User("owner"), e.User("member")
	mine := e.collection(owner.ID, "mine")
	e.share(member.ID, mine, true, true, false)
	link := e.link(mine, "l", 1)
	e.files(mine, link)

	if res := e.Request("DELETE", fmt.Sprintf("/api/v1/links/%d", link), nil, member.Token); res.Code != 401 || res.Response() != "Collection is not accessible." {
		t.Errorf("member %d %s", res.Code, res.Body)
	}
	if res := e.Request("DELETE", "/api/v1/links/abc", nil, owner.Token); res.Code != 401 || res.Response() != "Please choose a valid link." {
		t.Errorf("abc %d %s", res.Code, res.Body)
	}
	res := e.Request("DELETE", fmt.Sprintf("/api/v1/links/%d", link), nil, owner.Token)
	got := res.Response().(map[string]any)
	_, hasTags := got["tags"]
	_, hasCollection := got["collection"]
	if res.Code != 200 || num(got["id"]) != link || hasTags || hasCollection || got["name"] != "l" {
		t.Errorf("deleted %d %v", res.Code, got)
	}
	if e.linkCount(`id = $1`, link) != 0 || len(e.stored(mine, link)) != 0 {
		t.Errorf("left behind: files %v", e.stored(mine, link))
	}
}

func TestDeleteMany(t *testing.T) {
	e := newEnv(t)
	owner, friend := e.User("owner"), e.User("friend")
	mine := e.collection(owner.ID, "mine")
	theirs := e.collection(friend.ID, "theirs")
	a, b, c := e.link(mine, "a", 1), e.link(mine, "b", 2), e.link(theirs, "c", 1)
	e.files(mine, a)

	del := func(linkIDs any) (int, any) {
		res := e.Request("DELETE", "/api/v1/links", map[string]any{"linkIds": linkIDs}, owner.Token)
		return res.Code, res.Response()
	}
	for _, c := range []struct {
		ids  any
		code int
		want any
	}{
		{[]any{a, c}, 401, "Collection is not accessible."},
		{[]any{}, 401, "Please choose valid links."},
		{"", 401, "Please choose valid links."},
		{nil, 401, "Please choose valid links."},
		{[]any{nil}, 401, "Collection is not accessible."},
		{[]any{1.5}, 401, "Collection is not accessible."},
		{"ab", 500, "Internal Server Error"},
		{5, 500, "Internal Server Error"},
		{[]any{"5"}, 500, "Internal Server Error"},
		{[]any{1e12}, 500, "Internal Server Error"},
	} {
		if code, msg := del(c.ids); code != c.code || msg != c.want {
			t.Errorf("%v: %d %v", c.ids, code, msg)
		}
	}
	if e.linkCount(`id = ANY($1)`, []int{a, b, c}) != 3 {
		t.Fatal("deleted after a refusal")
	}
	if code, msg := del([]any{a, b, a}); code != 200 || num(msg.(map[string]any)["count"]) != 2 {
		t.Errorf("%d %v", code, msg)
	}
	if e.linkCount(`id = ANY($1)`, []int{a, b}) != 0 || len(e.stored(mine, a)) != 0 {
		t.Error("not deleted")
	}
}

func TestPreserveAgain(t *testing.T) {
	e := newEnv(t)
	owner, viewer := e.User("owner"), e.User("viewer")
	mine := e.collection(owner.ID, "mine")
	e.share(viewer.ID, mine, true, false, true)
	link := e.link(mine, "l", 1)
	e.Exec(`UPDATE "Link" SET pdf = 'archives/x.pdf', "lastPreserved" = now(), "indexVersion" = 2, "clientSide" = true WHERE id = $1`, link)
	e.files(mine, link)
	noURL := e.id(`INSERT INTO "Link" ("collectionId", "collectionOrder", "updatedAt") VALUES ($1, 2, now()) RETURNING id`, mine)

	for _, c := range []struct {
		path, token string
		code        int
		want        string
	}{
		{fmt.Sprintf("/api/v1/links/%d/archive", link), viewer.Token, 401, "Permission denied."},
		{fmt.Sprintf("/api/v1/links/%d/archive", noURL), owner.Token, 200, "Invalid URL."},
		{"/api/v1/links/2147483000/archive", owner.Token, 404, "Link not found."},
		{"/api/v1/links/1.5/archive", owner.Token, 404, "Link not found."},
		{"/api/v1/links/abc/archive", owner.Token, 500, "Internal Server Error"},
		{fmt.Sprintf("/api/v1/links/%d/archive", link), owner.Token, 200, "Link is being archived."},
	} {
		if res := e.Request("PUT", c.path, nil, c.token); res.Code != c.code || res.Response() != c.want {
			t.Errorf("%s: %d %s", c.path, res.Code, res.Body)
		}
	}
	if column[*string](e, link, "pdf") != nil || column[*time.Time](e, link, `"lastPreserved"`) != nil ||
		column[*int](e, link, `"indexVersion"`) != nil || column[bool](e, link, `"clientSide"`) || len(e.stored(mine, link)) != 0 {
		t.Error("not reset")
	}
}

func TestDeletePreservations(t *testing.T) {
	e := newEnv(t)
	owner, friend := e.User("owner"), e.User("friend")
	mine := e.collection(owner.ID, "mine")
	theirs := e.collection(friend.ID, "theirs")
	e.share(owner.ID, theirs, true, true, false)
	a, s := e.link(mine, "a", 1), e.link(theirs, "s", 1)
	for _, l := range []int{a, s} {
		e.Exec(`UPDATE "Link" SET pdf = 'archives/x.pdf', "clientSide" = true WHERE id = $1`, l)
	}
	e.files(mine, a)
	e.files(theirs, s)

	del := func(body any) (int, any) {
		res := e.Request("DELETE", "/api/v1/links/archive", body, owner.Token)
		return res.Code, res.Response()
	}
	for _, body := range []any{map[string]any{"linkIds": []any{s}}, map[string]any{"linkIds": []any{}}, map[string]any{}} {
		if code, msg := del(body); code != 401 || msg != "Permission denied." {
			t.Errorf("%v: %d %v", body, code, msg)
		}
	}
	if code, msg := del(map[string]any{"linkIds": []any{a, s, 1.5}}); code != 200 || msg != "Success." {
		t.Fatalf("%d %v", code, msg)
	}
	if column[*string](e, a, "pdf") != nil || !column[bool](e, a, `"clientSide"`) || len(e.stored(mine, a)) != 0 {
		t.Error("own link not reset")
	}
	if column[*string](e, s, "pdf") == nil || len(e.stored(theirs, s)) != 3 {
		t.Error("link without leave to delete was reset")
	}
}
