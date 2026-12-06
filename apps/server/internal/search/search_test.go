package search

import (
	"context"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/searchindex"
)

type env struct{ *apitest.Env }

func newEnv(t *testing.T) env {
	e := apitest.New(t)
	(&Handler{Deps: e.Deps}).Register(e.Mux)
	return env{e}
}

func (e env) collection(ownerID int, name string, public bool) int {
	e.T.Helper()
	var id int
	err := e.Deps.Pool.QueryRow(context.Background(), `
		INSERT INTO "Collection" (name, description, "ownerId", "isPublic", "updatedAt") VALUES ($1, 'collection notes', $2, $3, now()) RETURNING id`,
		name, ownerID, public).Scan(&id)
	if err != nil {
		e.T.Fatal(err)
	}
	return id
}

func (e env) share(userID, collectionID int) {
	e.T.Helper()
	e.Exec(`INSERT INTO "UsersAndCollections" ("userId", "collectionId", "canCreate", "canUpdate", "canDelete", "updatedAt")
		VALUES ($1, $2, false, false, false, now())`, userID, collectionID)
}

func (e env) pin(userID, linkID int) {
	e.T.Helper()
	e.Exec(`INSERT INTO "_PinnedLinks" ("A", "B") VALUES ($1, $2)`, linkID, userID)
}

type linkSpec struct {
	Name, URL, Description, Meta, Text, Type string
	Tags                                     []string
	CreatedAt                                time.Time
	Order                                    float64
	Unindexed                                bool
}

// link adds a link to a collection of owner, indexed for search unless
// spec.Unindexed.
func (e env) link(ownerID, collectionID int, spec linkSpec) int {
	e.T.Helper()
	ctx := context.Background()
	var createdAt *time.Time
	if !spec.CreatedAt.IsZero() {
		createdAt = &spec.CreatedAt
	}
	var id int
	err := e.Deps.Pool.QueryRow(ctx, `
		INSERT INTO "Link" (name, url, description, "metaDescription", "textContent", type, "collectionId", "createdById",
			"collectionOrder", "createdAt", "updatedAt")
		VALUES ($1, nullif($2, ''), $3, nullif($4, ''), nullif($5, ''), coalesce(nullif($6, ''), 'url'), $7, $8, $9,
			coalesce($10, CURRENT_TIMESTAMP), CURRENT_TIMESTAMP)
		RETURNING id`,
		spec.Name, spec.URL, spec.Description, spec.Meta, spec.Text, spec.Type, collectionID, ownerID, spec.Order, createdAt).Scan(&id)
	if err != nil {
		e.T.Fatal(err)
	}
	for _, name := range spec.Tags {
		e.Exec(`WITH t AS (
				INSERT INTO "Tag" (name, "ownerId", "updatedAt") VALUES ($1, $2, now())
				ON CONFLICT (name, "ownerId") DO UPDATE SET name = excluded.name RETURNING id)
			INSERT INTO "_LinkToTag" ("A", "B") SELECT $3, id FROM t`, name, ownerID, id)
	}
	if !spec.Unindexed {
		e.index(id)
	}
	return id
}

func (e env) index(ids ...int) {
	e.T.Helper()
	if err := searchindex.Refresh(context.Background(), e.Deps.Pool, ids); err != nil {
		e.T.Fatal(err)
	}
}

func (e env) tagID(ownerID int, name string) int {
	e.T.Helper()
	var id int
	if err := e.Deps.Pool.QueryRow(context.Background(), `SELECT id FROM "Tag" WHERE name = $1 AND "ownerId" = $2`, name, ownerID).Scan(&id); err != nil {
		e.T.Fatal(err)
	}
	return id
}

type page struct {
	code       int
	body       map[string]any
	names      []string
	ids        []int
	nextCursor *int
}

func (e env) get(path string, params map[string]string, token string) page {
	e.T.Helper()
	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	res := e.Request("GET", path+"?"+q.Encode(), nil, token)
	p := page{code: res.Code}
	p.body, _ = res.JSON().(map[string]any)
	data, _ := p.body["data"].(map[string]any)
	links, _ := data["links"].([]any)
	for _, l := range links {
		link := l.(map[string]any)
		p.names = append(p.names, link["name"].(string))
		p.ids = append(p.ids, int(link["id"].(float64)))
	}
	if n, ok := data["nextCursor"].(float64); ok {
		c := int(n)
		p.nextCursor = &c
	}
	return p
}

// search runs a query of user and returns the names found.
func (e env) search(token, query string, params ...string) []string {
	e.T.Helper()
	m := map[string]string{"searchQueryString": query}
	for i := 0; i+1 < len(params); i += 2 {
		m[params[i]] = params[i+1]
	}
	p := e.get("/api/v1/search", m, token)
	if p.code != 200 {
		e.T.Fatalf("search %q: %d %v", query, p.code, p.body)
	}
	slices.Sort(p.names)
	return p.names
}

func expectNames(t *testing.T, label string, got []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %q, want %q", label, got, want)
	}
}

func TestWords(t *testing.T) {
	e := newEnv(t)
	u := e.User("words")
	c := e.collection(u.ID, "Reading list", false)
	e.link(u.ID, c, linkSpec{Name: "Bookmark managers compared", URL: "https://en.wikipedia.org/wiki/Social_bookmarking"})
	e.link(u.ID, c, linkSpec{Name: "Café crème recipe", Description: "Strong coffee, hot MILK"})
	e.link(u.ID, c, linkSpec{Name: "Naive cafe", Tags: []string{"Brewing"}})
	e.link(u.ID, c, linkSpec{Name: "Page text", Text: "The quick brown fox jumps", Meta: "Résumé écrit"})

	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"bookmark", []string{"Bookmark managers compared"}},
		{"BOOKM", []string{"Bookmark managers compared"}},
		{"manag compar", []string{"Bookmark managers compared"}},
		{"managers zebra", nil},
		{"anagers", nil}, // prefixes only, not infixes
		// URLs are split into words.
		{"wikipedia", []string{"Bookmark managers compared"}},
		{"social bookmarking", []string{"Bookmark managers compared"}},
		{"wiki", []string{"Bookmark managers compared"}},
		// Accents and case don't matter, either way.
		{"cafe", []string{"Café crème recipe", "Naive cafe"}},
		{"CAFÉ", []string{"Café crème recipe", "Naive cafe"}},
		{"creme", []string{"Café crème recipe"}},
		{"milk coffee", []string{"Café crème recipe"}},
		{"brewing", []string{"Naive cafe"}},
		{"brown fox", []string{"Page text"}},
		{"resume ecrit", []string{"Page text"}},
		// The collection's name is indexed.
		{"reading", []string{"Bookmark managers compared", "Café crème recipe", "Naive cafe", "Page text"}},
		// Quotes group words, each still a word.
		{`"fox quick"`, []string{"Page text"}},
	} {
		expectNames(t, tc.query, e.search(u.Token, tc.query), tc.want...)
	}
}

// The e2e contract (e2e/tests/public/search-query.spec.ts): text with ASCII
// punctuation is matched as typed.
func TestLiterals(t *testing.T) {
	e := newEnv(t)
	u := e.User("literal")
	c := e.collection(u.ID, "Literals", false)
	e.link(u.ID, c, linkSpec{Name: "Discount 100% off"})
	e.link(u.ID, c, linkSpec{Name: "Code %41 sample"})
	e.link(u.ID, c, linkSpec{Name: "Code A sample"})
	e.link(u.ID, c, linkSpec{Name: "c++ & rust #1 at 100%"})
	e.link(u.ID, c, linkSpec{Name: "c rust 1 at 100"})
	e.link(u.ID, c, linkSpec{Name: "Underscore", URL: "https://example.com/a_b"})
	e.link(u.ID, c, linkSpec{Name: "Lookalike", URL: "https://example.com/axb"})
	e.link(u.ID, c, linkSpec{Name: "Backslash", Description: `C:\temp`})
	e.link(u.ID, c, linkSpec{Name: "Tagged", Tags: []string{"node.js"}})
	e.link(u.ID, c, linkSpec{Name: "Text", Text: "see en.Wikipedia.org for more", Meta: "q&a"})

	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"100%", []string{"Discount 100% off", "c++ & rust #1 at 100%"}},
		{"%41", []string{"Code %41 sample"}},
		{"c++ & rust #1 at 100%", []string{"c++ & rust #1 at 100%"}},
		{"a_b", []string{"Underscore"}},
		{`c:\\temp`, []string{"Backslash"}},
		{`c:\temp`, nil}, // the backslash escapes the t
		{"NODE.JS", []string{"Tagged"}},
		{"wikipedia.org", []string{"Text"}},
		{"Q&A", []string{"Text"}},
		{"literals:", nil},
	} {
		expectNames(t, tc.query, e.search(u.Token, tc.query), tc.want...)
	}
	// The collection name is searched as typed too.
	c2 := e.collection(u.ID, "C# notes", false)
	e.link(u.ID, c2, linkSpec{Name: "In C#"})
	expectNames(t, "c#", e.search(u.Token, "c#"), "In C#")
	// A token with nothing indexed as a word is matched as typed.
	e.link(u.ID, c2, linkSpec{Name: "Party 🎉 time"})
	expectNames(t, "emoji", e.search(u.Token, "🎉"), "Party 🎉 time")
}

func TestFilters(t *testing.T) {
	e := newEnv(t)
	u := e.User("filters")
	work := e.collection(u.ID, "Work", true)
	home := e.collection(u.ID, "Home", false)
	jan := time.Date(2024, 1, 10, 12, 0, 0, 0, time.UTC)
	jun := time.Date(2024, 6, 10, 12, 0, 0, 0, time.UTC)
	report := e.link(u.ID, work, linkSpec{Name: "Report", URL: "https://example.com/Report", Description: "Quarterly", Type: "pdf",
		Tags: []string{"Finance", "Q1"}, CreatedAt: jan})
	e.link(u.ID, home, linkSpec{Name: "Recipe", Description: "Dinner", Tags: []string{"food"}, CreatedAt: jun})
	e.link(u.ID, home, linkSpec{Name: "No URL", CreatedAt: jun})
	e.pin(u.ID, report)
	all := []string{"No URL", "Recipe", "Report"}

	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"url:https://EXAMPLE.com/report", []string{"Report"}},
		{"!url:https://example.com/report", []string{"No URL", "Recipe"}},
		{"name:report", []string{"Report"}},
		{"name:repo", nil},
		{"!name:Report", []string{"No URL", "Recipe"}},
		{"description:DINNER", []string{"Recipe"}},
		{"!description:dinner", []string{"No URL", "Report"}},
		{"type:PDF", []string{"Report"}},
		{"!type:pdf", []string{"No URL", "Recipe"}},
		{"collection:work", []string{"Report"}},
		{"!collection:Work", []string{"No URL", "Recipe"}},
		{"tag:finance", []string{"Report"}},
		{"!tag:Finance", []string{"No URL", "Recipe"}},
		{`tag:Finance tag:q1`, []string{"Report"}},
		{"pinned:true", []string{"Report"}},
		{"pinned:false", []string{"No URL", "Recipe"}},
		{"!pinned:true", []string{"No URL", "Recipe"}},
		{"!pinned:false", []string{"Report"}},
		{"pinned:yes", all},
		{"public:true", []string{"Report"}},
		{"!public:true", []string{"No URL", "Recipe"}},
		{"public:false", all},
		{"before:2024-03-01", []string{"Report"}},
		{"!before:2024-03-01", []string{"No URL", "Recipe"}},
		{"after:2024-03-01", []string{"No URL", "Recipe"}},
		{"!after:2024-03-01", []string{"Report"}},
		{"after:2024-01-10T12:00:00Z", []string{"No URL", "Recipe"}},
		{"after:2024-01-10T11:59:59.999Z", all},
		{"before:2024-01-10T12:00:00Z", nil},
		{"!before:2024-01-10T12:00:00Z", all},
		{"before:2024-01-10T12:00:00.001Z", []string{"Report"}},
		{"before:2024-01-10T13:00:00+01:00", nil},
		{"before:2024-01-10T13:00:00.001+01:00", []string{"Report"}},
		{"before:soon", all},
		// Filters combine with words and with each other.
		{"recipe !tag:finance", []string{"Recipe"}},
		{"after:2024-03-01 !name:recipe", []string{"No URL"}},
	} {
		expectNames(t, tc.query, e.search(u.Token, tc.query), tc.want...)
	}

	// SEARCH_FILTER_LIMIT drops filters past the limit.
	t.Setenv("SEARCH_FILTER_LIMIT", "1")
	limited := newEnv(t)
	expectNames(t, "limit", limited.search(u.Token, "name:Report tag:food"), "Report")
}

func TestAccess(t *testing.T) {
	e := newEnv(t)
	owner := e.User("owner")
	member := e.User("member")
	stranger := e.User("stranger")
	shared := e.collection(owner.ID, "Shared", false)
	private := e.collection(owner.ID, "Private", false)
	public := e.collection(owner.ID, "Public", true)
	e.share(member.ID, shared)
	e.link(owner.ID, shared, linkSpec{Name: "shared.zebra"})
	e.link(owner.ID, private, linkSpec{Name: "private.zebra"})
	e.link(owner.ID, public, linkSpec{Name: "public.zebra"})

	for _, query := range []string{"zebra", ".zebra"} {
		expectNames(t, "owner "+query, e.search(owner.Token, query), "private.zebra", "public.zebra", "shared.zebra")
		expectNames(t, "member "+query, e.search(member.Token, query), "shared.zebra")
		expectNames(t, "stranger "+query, e.search(stranger.Token, query))
		expectNames(t, "stranger, other's collection "+query, e.search(stranger.Token, query, "collectionId", strconv.Itoa(public)))
	}

	publicSearch := func(collectionID int, query string) []string {
		p := e.get("/api/v1/public/collections/links", map[string]string{"collectionId": strconv.Itoa(collectionID), "searchQueryString": query}, "")
		if p.code != 200 {
			t.Fatalf("public search: %d %v", p.code, p.body)
		}
		return p.names
	}
	expectNames(t, "public", publicSearch(public, "zebra"), "public.zebra")
	expectNames(t, "public literal", publicSearch(public, ".zebra"), "public.zebra")
	expectNames(t, "public, private collection", publicSearch(private, "zebra"))
	expectNames(t, "public, pinned", publicSearch(public, "pinned:true"))
	expectNames(t, "public, not pinned", publicSearch(public, "pinned:false"), "public.zebra")
}

// Port of searchLinks.test.ts: only the link's own fields are searched,
// never the collection's owner or description.
func TestOwnFieldsOnly(t *testing.T) {
	e := newEnv(t)
	owner := e.User("alice")
	public := e.collection(owner.ID, "Open", true)
	e.link(owner.ID, public, linkSpec{Name: "Something"})

	for _, query := range []string{owner.Username, owner.Email, `\"` + owner.Email + `\"`, "notes"} {
		p := e.get("/api/v1/public/collections/links", map[string]string{"collectionId": strconv.Itoa(public), "searchQueryString": query}, "")
		expectNames(t, "public "+query, p.names)
		expectNames(t, "user "+query, e.search(owner.Token, query))
	}
}

// Links without a search vector yet are found by literal tokens and
// filters, and by words once indexed.
func TestNotIndexed(t *testing.T) {
	e := newEnv(t)
	u := e.User("unindexed")
	c := e.collection(u.ID, "Inbox", false)
	id := e.link(u.ID, c, linkSpec{Name: "Fresh link v2.0", Unindexed: true})

	expectNames(t, "word", e.search(u.Token, "fresh"))
	expectNames(t, "literal", e.search(u.Token, "v2.0"), "Fresh link v2.0")
	expectNames(t, "filter", e.search(u.Token, "name:fresh\\ link\\ v2.0"), "Fresh link v2.0")
	expectNames(t, "list", e.get("/api/v1/search", nil, u.Token).names, "Fresh link v2.0")

	e.index(id)
	expectNames(t, "indexed", e.search(u.Token, "fresh"), "Fresh link v2.0")
}

// Every page, following nextCursor: the link ids in order.
func (e env) walk(path string, params map[string]string, token string) (ids []int, pages int) {
	e.T.Helper()
	for {
		p := e.get(path, params, token)
		if p.code != 200 {
			e.T.Fatalf("%s %v: %d %v", path, params, p.code, p.body)
		}
		ids = append(ids, p.ids...)
		pages++
		if p.nextCursor == nil || pages > 20 {
			return ids, pages
		}
		params["cursor"] = strconv.Itoa(*p.nextCursor)
	}
}

func TestPagination(t *testing.T) {
	e := newEnv(t)
	e.Deps.Config.PaginationTake = 2
	u := e.User("pages")
	c := e.collection(u.ID, "Pages", true)
	names := []string{"b", "a", "b", "c", "b"}
	orders := []float64{3, 1, 5, 4, 2}
	id := make([]int, len(names))
	for i, n := range names {
		id[i] = e.link(u.ID, c, linkSpec{Name: n, Order: orders[i], Text: "pageword #x"})
	}
	oldest := slices.Clone(id)
	newest := slices.Clone(id)
	slices.Reverse(newest)
	// Equal names in id order, in either direction.
	nameAZ := []int{id[1], id[0], id[2], id[4], id[3]}
	nameZA := []int{id[3], id[0], id[2], id[4], id[1]}
	custom := []int{id[2], id[3], id[0], id[4], id[1]}

	cid := strconv.Itoa(c)
	for _, tc := range []struct {
		sort string
		want []int
	}{
		{"0", newest}, {"1", oldest}, {"2", nameAZ}, {"3", nameZA}, {"4", custom}, {"x", newest},
	} {
		for _, query := range []string{"", "pageword", "pagew #x"} {
			params := map[string]string{"sort": tc.sort, "collectionId": cid}
			if query != "" {
				params["searchQueryString"] = query
			}
			got, pages := e.walk("/api/v1/search", params, u.Token)
			if !reflect.DeepEqual(got, tc.want) || pages != 3 {
				t.Errorf("sort %s %q: %v in %d pages, want %v", tc.sort, query, got, pages, tc.want)
			}
			delete(params, "cursor")
			public, _ := e.walk("/api/v1/public/collections/links", params, "")
			if !reflect.DeepEqual(public, tc.want) {
				t.Errorf("public sort %s %q: %v, want %v", tc.sort, query, public, tc.want)
			}
		}
	}

	// Without a collection the custom order is newest first.
	if got, _ := e.walk("/api/v1/search", map[string]string{"sort": "4"}, u.Token); !reflect.DeepEqual(got, newest) {
		t.Errorf("custom without collection: %v", got)
	}

	// A cursor the list doesn't hold: Prisma still skipped the first row
	// from its position on in id order, and found nothing in name order.
	e.Deps.Config.PaginationTake = 50
	outside := e.link(u.ID, e.collection(u.ID, "Other", false), linkSpec{Name: "b"})
	p := e.get("/api/v1/search", map[string]string{"collectionId": cid, "cursor": strconv.Itoa(outside)}, u.Token)
	if !reflect.DeepEqual(p.ids, newest[1:]) {
		t.Errorf("outside cursor, newest first: %v", p.ids)
	}
	for _, sort := range []string{"2", "3"} {
		if p := e.get("/api/v1/search", map[string]string{"sort": sort, "collectionId": cid, "cursor": strconv.Itoa(outside)}, u.Token); len(p.ids) != 0 {
			t.Errorf("outside cursor, sort %s: %v", sort, p.ids)
		}
	}
	for _, sort := range []string{"0", "1", "2", "4"} {
		if p := e.get("/api/v1/search", map[string]string{"sort": sort, "collectionId": cid, "cursor": "2147483000"}, u.Token); p.code != 200 || len(p.ids) != 0 {
			t.Errorf("missing cursor, sort %s: %d %v", sort, p.code, p.ids)
		}
	}
	if p := e.get("/api/v1/search", map[string]string{"collectionId": cid, "cursor": "1.5"}, u.Token); p.code != 200 || len(p.ids) != 0 {
		t.Errorf("fraction cursor: %d %v", p.code, p.ids)
	}
	// cursor=0 or one that isn't a number is no cursor.
	for _, cursor := range []string{"0", "x", ""} {
		p := e.get("/api/v1/search", map[string]string{"collectionId": cid, "cursor": cursor}, u.Token)
		if !reflect.DeepEqual(p.ids, newest) || p.nextCursor != nil {
			t.Errorf("cursor %q: %v %v", cursor, p.ids, p.nextCursor)
		}
	}
}

// The filters of the list without a query keep searchLinks' combinations:
// tagId and pinnedOnly together match links that are tagged or pinned.
func TestListParameters(t *testing.T) {
	e := newEnv(t)
	u := e.User("list")
	c := e.collection(u.ID, "One", false)
	c2 := e.collection(u.ID, "Two", false)
	e.link(u.ID, c, linkSpec{Name: "tagged", Tags: []string{"t"}})
	pinned := e.link(u.ID, c, linkSpec{Name: "pinned"})
	e.link(u.ID, c2, linkSpec{Name: "other"})
	e.pin(u.ID, pinned)
	tag := strconv.Itoa(e.tagID(u.ID, "t"))

	list := func(params map[string]string) []string {
		p := e.get("/api/v1/search", params, u.Token)
		if p.code != 200 {
			t.Fatalf("%v: %d %v", params, p.code, p.body)
		}
		slices.Sort(p.names)
		return p.names
	}
	expectNames(t, "all", list(nil), "other", "pinned", "tagged")
	expectNames(t, "tagId", list(map[string]string{"tagId": tag}), "tagged")
	expectNames(t, "fraction tagId", list(map[string]string{"tagId": "1.5"}))
	expectNames(t, "tagId not a number", list(map[string]string{"tagId": "x"}), "other", "pinned", "tagged")
	expectNames(t, "pinnedOnly", list(map[string]string{"pinnedOnly": "true"}), "pinned")
	expectNames(t, "pinnedOnly=1", list(map[string]string{"pinnedOnly": "1"}), "other", "pinned", "tagged")
	expectNames(t, "tagId and pinnedOnly", list(map[string]string{"tagId": tag, "pinnedOnly": "true"}), "pinned", "tagged")
	expectNames(t, "fraction tagId and pinnedOnly", list(map[string]string{"tagId": "1.5", "pinnedOnly": "true"}), "pinned")
	expectNames(t, "collectionId", list(map[string]string{"collectionId": strconv.Itoa(c2)}), "other")
	expectNames(t, "fraction collectionId", list(map[string]string{"collectionId": "1.5"}))
	expectNames(t, "collectionId not a number", list(map[string]string{"collectionId": "x"}), "other", "pinned", "tagged")
	expectNames(t, "search and tag/pinned", list(map[string]string{"tagId": tag, "pinnedOnly": "true", "searchQueryString": "tagged"}), "tagged")

	for _, params := range []map[string]string{{"cursor": "2147483648"}, {"collectionId": "1e10"}, {"tagId": "-2147483649"}} {
		if p := e.get("/api/v1/search", params, u.Token); p.code != 500 {
			t.Errorf("%v: %d", params, p.code)
		}
	}
	if res := e.Request("GET", "/api/v1/search?searchQueryString=a&searchQueryString=b", nil, u.Token); res.Code != 500 {
		t.Errorf("repeated searchQueryString: %d", res.Code)
	}
	if res := e.Request("GET", "/api/v1/search", nil, ""); res.Code != 401 {
		t.Errorf("signed out: %d", res.Code)
	}

	for _, id := range []string{"", "0", "x", "&collectionId=1"} {
		res := e.Request("GET", "/api/v1/public/collections/links?collectionId="+id, nil, "")
		if res.Code != 400 || res.Response() != "Please choose a valid collection." {
			t.Errorf("public collectionId %q: %d %s", id, res.Code, res.Body)
		}
	}
	if p := e.get("/api/v1/public/collections/links", map[string]string{"collectionId": "2147483648"}, ""); p.code != 500 {
		t.Errorf("public huge collectionId: %d", p.code)
	}
}

// The response is searchLinks': links with tags and collection, without
// their text, pinnedBy for the signed-in user only.
func TestResponseShape(t *testing.T) {
	e := newEnv(t)
	u := e.User("shape")
	c := e.collection(u.ID, "Shape", true)
	id := e.link(u.ID, c, linkSpec{Name: "Shaped", Text: "secret text", Tags: []string{"x"}})
	e.pin(u.ID, id)

	for _, tc := range []struct {
		path   string
		token  string
		pinned bool
	}{
		{"/api/v1/search", u.Token, true},
		{"/api/v1/public/collections/links", "", false},
	} {
		for _, query := range []string{"", "shaped"} {
			p := e.get(tc.path, map[string]string{"collectionId": strconv.Itoa(c), "searchQueryString": query}, tc.token)
			if p.body["success"] != true || p.body["message"] != "Success" || len(p.ids) != 1 {
				t.Fatalf("%s %q: %v", tc.path, query, p.body)
			}
			link := p.body["data"].(map[string]any)["links"].([]any)[0].(map[string]any)
			if _, ok := link["textContent"]; ok {
				t.Errorf("%s: textContent included", tc.path)
			}
			if _, ok := link["searchVector"]; ok {
				t.Errorf("%s: searchVector included", tc.path)
			}
			pinnedBy, ok := link["pinnedBy"]
			if ok != tc.pinned || (ok && !reflect.DeepEqual(pinnedBy, []any{map[string]any{"id": float64(u.ID)}})) {
				t.Errorf("%s: pinnedBy %v", tc.path, pinnedBy)
			}
			if tags := link["tags"].([]any); len(tags) != 1 || link["collection"].(map[string]any)["name"] != "Shape" {
				t.Errorf("%s: tags %v, collection %v", tc.path, tags, link["collection"])
			}
			if p.nextCursor != nil {
				t.Errorf("%s: nextCursor %v", tc.path, *p.nextCursor)
			}
		}
	}
}
