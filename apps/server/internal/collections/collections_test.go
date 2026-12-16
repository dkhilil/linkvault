package collections

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate/zodtest"
)

func TestSchemasMatchZod(t *testing.T) {
	long := strings.Repeat("a", 51)
	zodtest.Compare(t, zodtest.Case{
		JS: `S.PostCollectionSchema`,
		Go: postCollectionSchema,
		Inputs: []string{
			`null`, `[]`, `"x"`, `{}`, `{"name": 5}`, `{"name": null}`, `{"name": "  trimmed  ", "extra": true}`,
			`{"name": "` + strings.Repeat("n", 2049) + `"}`, `{"name": " ` + strings.Repeat("n", 2048) + ` "}`,
			`{"name": "x", "description": 1}`, `{"name": "x", "description": " ` + strings.Repeat("d", 2049) + `"}`,
			`{"name": "x", "description": null}`, `{"name": "x", "color": "` + long + `"}`, `{"name": "x", "color": " #fff "}`,
			`{"name": "x", "icon": "` + long + `"}`, `{"name": "x", "icon": false}`, `{"name": "x", "iconWeight": "` + long + `"}`,
			`{"name": "x", "iconWeight": " bold "}`, `{"name": "x", "parentId": 1.5}`, `{"name": "x", "parentId": "1"}`,
			`{"name": "x", "parentId": null}`, `{"name": "x", "parentId": 0}`, `{"name": "x", "parentId": 99999999999}`,
		},
	}, zodtest.Case{
		JS: `S.UpdateDashboardLayoutSchema`,
		Go: updateDashboardLayoutSchema,
		Inputs: []string{
			`null`, `{}`, `[]`, `[null]`, `[{}]`, `[{"type": "X", "enabled": true}]`, `[{"type": "STATS"}]`,
			`[{"type": "STATS", "enabled": "yes"}]`, `[{"type": "COLLECTION", "collectionId": "1", "enabled": true}]`,
			`[{"type": "COLLECTION", "collectionId": null, "enabled": true}]`, `[{"type": "RECENT_LINKS", "enabled": true, "order": "1"}]`,
			`[{"type": "PINNED_LINKS", "enabled": false, "order": 1.5, "collectionId": 2.5, "extra": 1}, {"type": "COLLECTION", "enabled": true}]`,
			`[{"type": "STATS", "enabled": true}, {"type": "BAD", "enabled": true}]`,
		},
	})
}

type env struct {
	*apitest.Env
	storage string
}

func newEnv(t *testing.T) env {
	dir := t.TempDir()
	e := apitest.New(t)
	e.Deps.Storage = storage.Local{Root: dir}
	(&Handler{Deps: e.Deps}).Register(e.Mux)
	return env{e, dir}
}

func (e env) collection(ownerID int, parentID *int, public bool) int {
	e.T.Helper()
	var id int
	err := e.Deps.Pool.QueryRow(context.Background(), `
		INSERT INTO "Collection" (name, "ownerId", "parentId", "isPublic", "updatedAt") VALUES ('c', $1, $2, $3, now()) RETURNING id`,
		ownerID, parentID, public).Scan(&id)
	if err != nil {
		e.T.Fatal(err)
	}
	return id
}

func (e env) share(userID, collectionID int, full bool) {
	e.T.Helper()
	e.Exec(`INSERT INTO "UsersAndCollections" ("userId", "collectionId", "canCreate", "canUpdate", "canDelete", "updatedAt")
		VALUES ($1, $2, $3, $3, $3, now())`, userID, collectionID, full)
}

func (e env) post(token string, body map[string]any) (int, map[string]any) {
	e.T.Helper()
	res := e.Request("POST", "/api/v1/collections", body, token)
	created, _ := res.Response().(map[string]any)
	return res.Code, created
}

func num(v any) int { return int(v.(float64)) }

func TestCreateCollection(t *testing.T) {
	e := newEnv(t)
	owner := e.User("owner")

	code, created := e.post(owner.Token, map[string]any{"name": "  Reading  ", "color": " #fff ", "description": " d "})
	if code != 200 || created["name"] != "Reading" || created["color"] != "#fff" || created["description"] != "d" ||
		num(created["ownerId"]) != owner.ID || num(created["createdById"]) != owner.ID || created["parentId"] != nil {
		t.Fatalf("created %d %v", code, created)
	}
	if created["icon"] != nil || created["_count"].(map[string]any)["links"] != 0.0 || len(created["members"].([]any)) != 0 {
		t.Fatalf("created %v", created)
	}
	id := strconv.Itoa(num(created["id"]))
	for _, dir := range []string{"archives/" + id, "archives/preview/" + id} {
		if _, err := os.Stat(filepath.Join(e.storage, dir)); err != nil {
			t.Fatalf("folder %s: %v", dir, err)
		}
	}

	// The new collection goes to the end of the user's order.
	_, second := e.post(owner.Token, map[string]any{"name": "Second"})
	var order []int
	e.Deps.Pool.QueryRow(context.Background(), `SELECT "collectionOrder" FROM "User" WHERE id = $1`, owner.ID).Scan(&order)
	if len(order) != 2 || order[0] != num(created["id"]) || order[1] != num(second["id"]) {
		t.Fatalf("collectionOrder %v", order)
	}

	defaults := e.Request("POST", "/api/v1/collections", map[string]any{"name": "x"}, owner.Token).Response().(map[string]any)
	if defaults["color"] != "#0ea5e9" || defaults["description"] != "" {
		t.Fatalf("defaults %v", defaults)
	}
}

func TestCreateCollectionErrors(t *testing.T) {
	e := newEnv(t)
	owner, member, reader := e.User("owner"), e.User("member"), e.User("reader")
	top := e.collection(owner.ID, nil, false)
	e.share(member.ID, top, true)
	e.share(reader.ID, top, false)

	cases := []struct {
		token string
		body  any
		code  int
		want  string
	}{
		{"", map[string]any{"name": "x"}, 401, "You must be logged in."},
		{owner.Token, map[string]any{}, 400, "Error: Invalid input: expected string, received undefined [name]"},
		{owner.Token, map[string]any{"name": "x", "parentId": 1.5}, 400, "Error: Invalid input: expected int, received number [parentId]"},
		{owner.Token, "{", 400, "Invalid JSON"},
		{reader.Token, map[string]any{"name": "x", "parentId": top}, 403, "You are not authorized to create a sub-collection here."},
		{e.User("stranger").Token, map[string]any{"name": "x", "parentId": top}, 403, "You are not authorized to create a sub-collection here."},
		{owner.Token, map[string]any{"name": "x", "parentId": 2147483647}, 403, "You are not authorized to create a sub-collection here."},
	}
	for _, c := range cases {
		res := e.Request("POST", "/api/v1/collections", c.body, c.token)
		if res.Code != c.code || res.Response() != c.want {
			t.Errorf("%v: %d %s", c.body, res.Code, res.Body)
		}
	}

	e.Deps.Config.Public.Demo = true
	if res := e.Request("POST", "/api/v1/collections", map[string]any{"name": "x"}, owner.Token); res.Code != 400 ||
		res.Response() != "This action is disabled because this is a read-only demo of LinkVault." {
		t.Errorf("demo: %d %s", res.Code, res.Body)
	}
	if res := e.Request("DELETE", "/api/v1/collections", nil, owner.Token); res.Code != 405 {
		t.Errorf("DELETE: %d", res.Code)
	}
}

// Sub-collections belong to the owner at the top of the tree, and a member
// creating one becomes a member of it.
func TestCreateSubCollection(t *testing.T) {
	e := newEnv(t)
	owner, member := e.User("owner"), e.User("member")
	top := e.collection(owner.ID, nil, false)
	middle := e.collection(owner.ID, &top, false)
	e.share(member.ID, middle, true)

	code, child := e.post(member.Token, map[string]any{"name": "child", "parentId": middle})
	if code != 200 || num(child["ownerId"]) != owner.ID || num(child["parentId"]) != middle || num(child["createdById"]) != member.ID {
		t.Fatalf("child %d %v", code, child)
	}
	members := child["members"].([]any)
	m := members[0].(map[string]any)
	if len(members) != 1 || num(m["userId"]) != member.ID || m["canCreate"] != true || m["canUpdate"] != true || m["canDelete"] != true {
		t.Fatalf("members %v", members)
	}
	if user := m["user"].(map[string]any); user["username"] != member.Username || len(user) != 2 {
		t.Fatalf("member user %v", user)
	}

	// The owner creating one adds no membership.
	_, own := e.post(owner.Token, map[string]any{"name": "own", "parentId": middle})
	if len(own["members"].([]any)) != 0 || num(own["ownerId"]) != owner.ID {
		t.Fatalf("own %v", own)
	}
	// parentId 0 is no parent.
	if _, root := e.post(member.Token, map[string]any{"name": "root", "parentId": 0}); root["parentId"] != nil || num(root["ownerId"]) != member.ID {
		t.Fatalf("root %v", root)
	}
}

func TestCreateSubCollectionInParentCycle(t *testing.T) {
	e := newEnv(t)
	owner, member := e.User("cycle"), e.User("cycle-member")

	// Cycles saved before moves were checked must not loop forever.
	x := e.collection(owner.ID, nil, false)
	y := e.collection(owner.ID, &x, false)
	e.Exec(`UPDATE "Collection" SET "parentId" = $1 WHERE id = $2`, y, x)
	e.share(member.ID, x, true)
	code, child := e.post(member.Token, map[string]any{"name": "child", "parentId": x})
	if code != 200 || num(child["ownerId"]) != owner.ID || num(child["parentId"]) != x {
		t.Fatalf("child in cycle %d %v", code, child)
	}

	self := e.collection(owner.ID, nil, false)
	e.Exec(`UPDATE "Collection" SET "parentId" = id WHERE id = $1`, self)
	if code, child := e.post(owner.Token, map[string]any{"name": "child", "parentId": self}); code != 200 || num(child["parentId"]) != self {
		t.Fatalf("child of self-parent %d %v", code, child)
	}
}

func TestRootOwner(t *testing.T) {
	e := newEnv(t)
	a, b := e.User("a"), e.User("b")
	ctx := context.Background()

	top := e.collection(a.ID, nil, false)
	// A sub-collection owned by someone else still belongs to the tree's owner.
	middle := e.collection(b.ID, &top, false)
	bottom := e.collection(b.ID, &middle, false)
	loop1 := e.collection(b.ID, nil, false)
	loop2 := e.collection(b.ID, &loop1, false)
	e.Exec(`UPDATE "Collection" SET "parentId" = $1 WHERE id = $2`, loop2, loop1)

	for _, c := range []struct{ start, want int }{{bottom, a.ID}, {top, a.ID}, {loop1, b.ID}, {2147483647, 0}} {
		got, err := rootOwner(ctx, e.Deps.Pool, c.start)
		if err != nil || got != c.want {
			t.Errorf("rootOwner(%d) = %d, %v; want %d", c.start, got, err, c.want)
		}
	}
}

func TestCollectionCreatedEvent(t *testing.T) {
	e := newEnv(t)
	ph := e.PostHog()
	user := e.User("events")

	_, parent := e.post(user.Token, map[string]any{"name": "Medical records"})
	// Events are sent in the background, so the first is waited for before
	// the second, to keep their order.
	ph.Events()
	e.post(user.Token, map[string]any{"name": "Lab results", "parentId": parent["id"]})
	events := ph.Events()
	if len(events) != 2 {
		t.Fatalf("events %v", events)
	}
	for i, want := range []bool{false, true} {
		ev := events[i]
		if ev.Event != "collection_created" || ev.DistinctID != strconv.Itoa(user.ID) ||
			ev.Properties["is_subcollection"] != want || ev.Properties["platform"] != "api" { // bearer token, not the web app
			t.Errorf("event %d: %+v", i, ev)
		}
		if raw := ev.Properties; raw["name"] != nil {
			t.Errorf("event %d carries the name: %v", i, raw)
		}
	}

	off := e.User("no-events", apitest.UserOptions{NoAnalytics: true})
	if code, _ := e.post(off.Token, map[string]any{"name": "Not counted"}); code != 200 {
		t.Fatal(code)
	}
	if events := ph.Events(); len(events) != 2 {
		t.Fatalf("events for a user who turned analytics off: %v", events[2:])
	}
}

func TestListCollections(t *testing.T) {
	e := newEnv(t)
	owner, member := e.User("owner"), e.User("member")
	a := e.collection(owner.ID, nil, false)
	b := e.collection(owner.ID, &a, false)
	c := e.collection(owner.ID, nil, false)
	theirs := e.collection(member.ID, nil, false)
	e.share(owner.ID, theirs, false)
	e.collection(member.ID, nil, false) // not shared
	e.Exec(`INSERT INTO "Link" ("collectionId", "collectionOrder", "updatedAt") VALUES ($1, 0, now()), ($1, 1, now())`, b)
	// Listed ids come first in their order (a repeated id takes its last
	// place), then the rest by creation.
	e.Exec(`UPDATE "User" SET "collectionOrder" = $2 WHERE id = $1`, owner.ID, []int{b, c, 2147483647, b})

	list := e.Request("GET", "/api/v1/collections", nil, owner.Token).Response().([]any)
	var ids []int
	for _, item := range list {
		ids = append(ids, num(item.(map[string]any)["id"]))
	}
	if want := []int{c, b, a, theirs}; len(ids) != 4 || ids[0] != want[0] || ids[1] != want[1] || ids[2] != want[2] || ids[3] != want[3] {
		t.Fatalf("order %v, want %v", ids, want)
	}
	sub := list[1].(map[string]any)
	if parent := sub["parent"].(map[string]any); num(parent["id"]) != a || len(parent) != 2 || sub["_count"].(map[string]any)["links"] != 2.0 {
		t.Fatalf("sub-collection %v", sub)
	}
	if list[2].(map[string]any)["parent"] != nil {
		t.Fatalf("top collection %v", list[2])
	}
	shared := list[3].(map[string]any)["members"].([]any)
	if user := shared[0].(map[string]any)["user"].(map[string]any); len(shared) != 1 || user["username"] != owner.Username || len(user) != 3 {
		t.Fatalf("members %v", shared)
	}
}

func TestDashboardLayout(t *testing.T) {
	e := newEnv(t)
	owner, other := e.User("owner"), e.User("other")
	mine := e.collection(owner.ID, nil, false)
	theirs := e.collection(other.ID, nil, false)
	var link int
	e.Deps.Pool.QueryRow(context.Background(), `INSERT INTO "Link" ("collectionId", "collectionOrder", "textContent", "updatedAt")
		VALUES ($1, 0, 'secret', now()) RETURNING id`, mine).Scan(&link)
	e.Exec(`INSERT INTO "_PinnedLinks" ("A", "B") VALUES ($1, $2)`, link, owner.ID)

	empty := e.Request("GET", "/api/v2/dashboard", nil, owner.Token).JSON().(map[string]any)
	if data := empty["data"].(map[string]any); data["collectionLinks"] != nil || data["numberOfPinnedLinks"] != 1.0 || empty["statusCode"] != nil {
		t.Fatalf("empty dashboard %v", empty)
	}

	res := e.Request("PUT", "/api/v2/dashboard", []map[string]any{
		{"type": "PINNED_LINKS", "enabled": true, "order": 1.9},
		{"type": "COLLECTION", "collectionId": mine, "enabled": true, "order": 2},
		{"type": "COLLECTION", "collectionId": theirs, "enabled": true, "order": 3},
		{"type": "RECENT_LINKS", "enabled": false, "order": 4},
	}, owner.Token)
	body := res.JSON().(map[string]any)
	if res.Code != 200 || body["statusCode"] != 200.0 || body["success"] != true {
		t.Fatalf("PUT %d %s", res.Code, res.Body)
	}
	var sections []string
	rows, _ := e.Deps.Pool.Query(context.Background(), `SELECT type::text || ':' || coalesce("collectionId"::text, '') || ':' || "order" FROM "DashboardSection" WHERE "userId" = $1 ORDER BY "order"`, owner.ID)
	for rows.Next() {
		var s string
		rows.Scan(&s)
		sections = append(sections, s)
	}
	if want := "PINNED_LINKS::1 COLLECTION:" + strconv.Itoa(mine) + ":2"; strings.Join(sections, " ") != want {
		t.Fatalf("sections %v, want %s", sections, want)
	}

	data := e.Request("GET", "/api/v2/dashboard", nil, owner.Token).JSON().(map[string]any)["data"].(map[string]any)
	links := data["links"].([]any)
	if len(links) != 1 {
		t.Fatalf("links %v", links)
	}
	l := links[0].(map[string]any)
	if _, has := l["textContent"]; has || len(l["pinnedBy"].([]any)) != 1 {
		t.Fatalf("link %v", l)
	}
	if got := data["collectionLinks"].(map[string]any); len(got) != 1 || len(got[strconv.Itoa(mine)].([]any)) != 1 {
		t.Fatalf("collectionLinks %v", got)
	}

	for _, c := range []struct {
		body any
		code int
		want string
	}{
		{map[string]any{}, 400, `"Error: Invalid input: expected array, received object []"`},
		{[]map[string]any{{"type": "STATS", "enabled": true}}, 500, `{"response":"Internal Server Error"}`},
	} {
		if res := e.Request("PUT", "/api/v2/dashboard", c.body, owner.Token); res.Code != c.code || string(res.Body) != c.want {
			t.Errorf("%v: %d %s", c.body, res.Code, res.Body)
		}
	}
}

func TestPublicRoutes(t *testing.T) {
	e := newEnv(t)
	owner := e.User("owner")
	public := e.collection(owner.ID, nil, true)
	private := e.collection(owner.ID, nil, false)
	var publicLink, privateLink, tag int
	ctx := context.Background()
	e.Deps.Pool.QueryRow(ctx, `INSERT INTO "Link" ("collectionId", "collectionOrder", "updatedAt") VALUES ($1, 0, now()) RETURNING id`, public).Scan(&publicLink)
	e.Deps.Pool.QueryRow(ctx, `INSERT INTO "Link" ("collectionId", "collectionOrder", "updatedAt") VALUES ($1, 0, now()) RETURNING id`, private).Scan(&privateLink)
	e.Deps.Pool.QueryRow(ctx, `INSERT INTO "Tag" (name, "ownerId", "updatedAt") VALUES ('a_b', $1, now()) RETURNING id`, owner.ID).Scan(&tag)
	e.Exec(`INSERT INTO "_LinkToTag" ("A", "B") VALUES ($1, $3), ($2, $3)`, publicLink, privateLink, tag)

	// getTags searches case-insensitively on a postgresql:// DATABASE_URL.
	e.Deps.Config.DatabaseURL = "postgresql://test"
	get := func(path string) (int, any) {
		res := e.Request("GET", path, nil, "")
		return res.Code, res.JSON()
	}
	p := strconv.Itoa
	if code, body := get("/api/v1/public/collections/" + p(public)); code != 200 || num(body.(map[string]any)["response"].(map[string]any)["id"]) != public {
		t.Errorf("public collection %d %v", code, body)
	}
	for _, path := range []string{p(private), "1.5", "0"} {
		if code, body := get("/api/v1/public/collections/" + path); code != 400 || body.(map[string]any)["response"] != "Collection not found." {
			t.Errorf("collection %s: %d %v", path, code, body)
		}
	}
	if code, _ := get("/api/v1/public/collections/abc"); code != 500 {
		t.Errorf("NaN collection id: %d", code)
	}

	code, body := get("/api/v1/public/links/" + p(publicLink))
	if l := body.(map[string]any)["response"].(map[string]any); code != 200 || l["textContent"] != nil || len(l["tags"].([]any)) != 1 {
		t.Errorf("public link %d %v", code, body)
	}
	if _, has := body.(map[string]any)["response"].(map[string]any)["pinnedBy"]; has {
		t.Errorf("public link has pinnedBy")
	}
	for _, path := range []string{p(privateLink), "1.5"} {
		if code, body := get("/api/v1/public/links/" + path); code != 200 || body.(map[string]any)["response"] != nil {
			t.Errorf("link %s: %d %v", path, code, body)
		}
	}
	if code, body := get("/api/v1/public/links/abc"); code != 401 || body.(map[string]any)["response"] != "Please choose a valid link." {
		t.Errorf("NaN link id: %d %v", code, body)
	}

	tags := func(query string) []any {
		code, body := get("/api/v1/public/collections/tags?" + query)
		if code != 200 {
			t.Fatalf("tags %s: %d %v", query, code, body)
		}
		return body.(map[string]any)["data"].(map[string]any)["tags"].([]any)
	}
	if got := tags("collectionId=" + p(public)); len(got) != 1 || got[0].(map[string]any)["_count"].(map[string]any)["links"] != 2.0 {
		t.Errorf("tags %v", got)
	}
	// Searches are case-insensitive, and % and _ are wildcards, as in Prisma.
	if got := tags("collectionId=" + p(public) + "&search=%20A%25"); len(got) != 1 {
		t.Errorf("search %v", got)
	}
	if got := tags("collectionId=" + p(public) + "&search=zz"); len(got) != 0 {
		t.Errorf("search %v", got)
	}
	for query, want := range map[string]struct {
		code int
		msg  string
	}{
		"":                              {400, "Please choose a valid collection."},
		"collectionId=abc":              {400, "Please choose a valid collection."},
		"collectionId=" + p(private):    {404, "Collection not found."},
		"collectionId=1&collectionId=1": {400, "Please choose a valid collection."},
	} {
		if code, body := get("/api/v1/public/collections/tags?" + query); code != want.code || body.(map[string]any)["response"] != want.msg {
			t.Errorf("tags %q: %d %v", query, code, body)
		}
	}
	if res := e.Request("POST", "/api/v1/public/collections/tags", nil, ""); res.Code != 405 {
		t.Errorf("POST tags: %d", res.Code)
	}
}
