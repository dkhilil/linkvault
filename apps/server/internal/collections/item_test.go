package collections

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/searchindex"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate/zodtest"
)

func TestUpdateSchemaMatchesZod(t *testing.T) {
	long := strings.Repeat("a", 51)
	member := `{"userId": 2, "canCreate": true, "canUpdate": false, "canDelete": true}`
	zodtest.Compare(t, zodtest.Case{
		JS: `S.UpdateCollectionSchema`,
		Go: updateCollectionSchema,
		Inputs: []string{
			`null`, `[]`, `{}`, `{"id": 1}`, `{"id": "1", "name": "x", "members": []}`, `{"id": 1.5, "name": " x ", "members": [], "extra": 1}`,
			`{"id": 1, "name": null, "members": []}`, `{"id": 1, "name": "x"}`, `{"id": 1, "name": "x", "members": null}`,
			`{"id": 1, "name": "` + strings.Repeat("n", 2049) + `", "members": []}`, `{"id": 1, "name": " ` + strings.Repeat("n", 2048) + ` ", "members": []}`,
			`{"id": 1, "name": "x", "members": [], "description": null}`, `{"id": 1, "name": "x", "members": [], "description": " d "}`,
			`{"id": 1, "name": "x", "members": [], "description": "` + strings.Repeat("d", 2049) + `"}`,
			`{"id": 1, "name": "x", "members": [], "color": "` + long + `"}`, `{"id": 1, "name": "x", "members": [], "color": null}`,
			`{"id": 1, "name": "x", "members": [], "isPublic": "true"}`, `{"id": 1, "name": "x", "members": [], "isPublic": false}`,
			`{"id": 1, "name": "x", "members": [], "icon": null, "iconWeight": null}`, `{"id": 1, "name": "x", "members": [], "icon": "` + long + `"}`,
			`{"id": 1, "name": "x", "members": [], "icon": 1}`, `{"id": 1, "name": "x", "members": [], "iconWeight": " ` + long + `"}`,
			`{"id": 1, "name": "x", "members": [], "parentId": "root"}`, `{"id": 1, "name": "x", "members": [], "parentId": "Root"}`,
			`{"id": 1, "name": "x", "members": [], "parentId": 1.5}`, `{"id": 1, "name": "x", "members": [], "parentId": null}`,
			`{"id": 1, "name": "x", "members": [], "parentId": 0}`, `{"id": 1, "name": "x", "members": [], "parentId": 99999999999999999}`,
			`{"id": 1, "name": "x", "members": [], "parentId": "2"}`, `{"id": 1, "name": "x", "members": [], "parentId": true}`,
			`{"id": 1, "name": "x", "members": [` + member + `, ` + member + `]}`, `{"id": 1, "name": "x", "members": [{}]}`,
			`{"id": 1, "name": "x", "members": [null]}`, `{"id": 1, "name": "x", "members": [{"userId": 2.5, "canCreate": true, "canUpdate": true, "canDelete": true, "x": 1}]}`,
			`{"id": 1, "name": "x", "members": [{"userId": "2", "canCreate": true, "canUpdate": true, "canDelete": true}]}`,
			`{"id": 1, "name": "x", "members": [{"userId": 2, "canCreate": 1, "canUpdate": true, "canDelete": true}]}`,
			`{"id": 1, "name": "x", "members": [{"userId": 2, "canCreate": true, "canUpdate": true}]}`,
			`{"id": 1, "name": "x", "members": [], "propagateToSubcollections": "yes"}`, `{"id": 1, "name": "x", "members": [], "propagateToSubcollections": true}`,
		},
	})
}

func memberOf(userID int) map[string]any {
	return map[string]any{"userId": userID, "canCreate": true, "canUpdate": true, "canDelete": true}
}

func (e env) put(token string, id any, body map[string]any) (int, map[string]any) {
	e.T.Helper()
	res := e.Request("PUT", "/api/v1/collections/"+toPath(id), body, token)
	updated, _ := res.Response().(map[string]any)
	return res.Code, updated
}

// move sends what the move in collectionParents.integration.test.ts sent.
func (e env) move(token string, id any, parentID any) int {
	e.T.Helper()
	code, _ := e.put(token, id, map[string]any{"id": id, "name": "collection", "parentId": parentID, "members": []any{}})
	return code
}

func (e env) delete(token string, id any) (int, any) {
	e.T.Helper()
	res := e.Request("DELETE", "/api/v1/collections/"+toPath(id), nil, token)
	return res.Code, res.Response()
}

func toPath(id any) string {
	switch id := id.(type) {
	case int:
		return strconv.Itoa(id)
	case float64:
		return strconv.FormatFloat(id, 'f', -1, 64)
	}
	return id.(string)
}

func (e env) under(parentID int) *int { return &parentID }

// parentOf is the collection's parent, -1 once it's gone.
func (e env) parentOf(id int) int {
	e.T.Helper()
	var parentID *int
	err := e.Deps.Pool.QueryRow(context.Background(), `SELECT "parentId" FROM "Collection" WHERE id = $1`, id).Scan(&parentID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return -1
	case err != nil:
		e.T.Fatal(err)
	case parentID == nil:
		return 0
	}
	return *parentID
}

// setParent writes a parent link straight to the database, like a cycle
// saved before the API rejected them.
func (e env) setParent(id, parentID int) {
	e.Exec(`UPDATE "Collection" SET "parentId" = $2 WHERE id = $1`, id, parentID)
}

func (e env) addLink(collectionID, createdByID int) int {
	e.T.Helper()
	var id int
	err := e.Deps.Pool.QueryRow(context.Background(), `
		INSERT INTO "Link" (name, url, "collectionId", "createdById", "collectionOrder", "updatedAt")
		VALUES ('link', 'http://localhost/collection-parents', $1, $2, 0, now()) RETURNING id`, collectionID, createdByID).Scan(&id)
	if err != nil {
		e.T.Fatal(err)
	}
	return id
}

func (e env) count(sql string, args ...any) int {
	e.T.Helper()
	var n int
	if err := e.Deps.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.T.Fatal(err)
	}
	return n
}

func (e env) collections(ids ...int) int {
	return e.count(`SELECT count(*) FROM "Collection" WHERE id = ANY($1)`, ids)
}

func (e env) memberships(userID int, ids ...int) int {
	return e.count(`SELECT count(*) FROM "UsersAndCollections" WHERE "userId" = $1 AND "collectionId" = ANY($2)`, userID, ids)
}

func TestGetCollection(t *testing.T) {
	e := newEnv(t)
	owner, member, stranger := e.User("owner"), e.User("member"), e.User("stranger")
	parent := e.collection(owner.ID, nil, false)
	id := e.collection(owner.ID, e.under(parent), false)
	e.share(member.ID, id, false)
	e.addLink(id, owner.ID)

	for _, u := range []apitest.User{owner, member} {
		res := e.Request("GET", "/api/v1/collections/"+strconv.Itoa(id), nil, u.Token)
		c, _ := res.Response().(map[string]any)
		if res.Code != 200 || num(c["id"]) != id || num(c["parentId"]) != parent || c["_count"].(map[string]any)["links"] != 1.0 {
			t.Fatalf("%s: %d %s", u.Username, res.Code, res.Body)
		}
		members := c["members"].([]any)
		m := members[0].(map[string]any)
		user := m["user"].(map[string]any)
		if len(members) != 1 || num(m["userId"]) != member.ID || m["canCreate"] != false || user["username"] != member.Username || len(user) != 3 {
			t.Fatalf("members %v", members)
		}
		if _, has := c["parent"]; has {
			t.Fatalf("parent included: %v", c)
		}
	}

	for _, path := range []string{strconv.Itoa(id), strconv.Itoa(id) + ".5", "0"} {
		res := e.Request("GET", "/api/v1/collections/"+path, nil, stranger.Token)
		if res.Code != 200 || string(res.Body) != `{"response":null}` {
			t.Errorf("%s: %d %s", path, res.Code, res.Body)
		}
	}
	// Prisma dropped the fraction of an id.
	if res := e.Request("GET", "/api/v1/collections/"+strconv.Itoa(id)+".5", nil, owner.Token); res.Code != 200 || num(res.Response().(map[string]any)["id"]) != id {
		t.Errorf("fractional id: %d %s", res.Code, res.Body)
	}
	for _, path := range []string{"x", "99999999999"} {
		if res := e.Request("GET", "/api/v1/collections/"+path, nil, owner.Token); res.Code != 500 {
			t.Errorf("%s: %d %s", path, res.Code, res.Body)
		}
	}
	if res := e.Request("GET", "/api/v1/collections/"+strconv.Itoa(id), nil, ""); res.Code != 401 {
		t.Errorf("signed out: %d", res.Code)
	}
	if res := e.Request("PATCH", "/api/v1/collections/"+strconv.Itoa(id), nil, owner.Token); res.Code != 405 {
		t.Errorf("PATCH: %d", res.Code)
	}
}

func TestUpdateCollection(t *testing.T) {
	e := newEnv(t)
	owner, member, other := e.User("owner"), e.User("member"), e.User("other")
	id := e.collection(owner.ID, nil, false)
	link := e.addLink(id, owner.ID)
	e.share(other.ID, id, true)

	code, c := e.put(owner.Token, id, map[string]any{
		"id": id, "name": "  Renamed  ", "description": " about ", "color": " #fff ", "isPublic": true, "icon": "star", "iconWeight": "bold",
		"members": []any{
			map[string]any{"userId": member.ID, "canCreate": false, "canUpdate": true, "canDelete": false},
			memberOf(member.ID), memberOf(owner.ID),
		},
	})
	if code != 200 || c["name"] != "Renamed" || c["description"] != "about" || c["color"] != "#fff" || c["isPublic"] != true ||
		c["icon"] != "star" || c["iconWeight"] != "bold" || c["_count"].(map[string]any)["links"] != 1.0 {
		t.Fatalf("%d %v", code, c)
	}
	if _, has := c["links"]; has {
		t.Fatalf("links in the answer: %v", c)
	}
	members := c["members"].([]any)
	m := members[0].(map[string]any)
	user := m["user"].(map[string]any)
	if len(members) != 1 || num(m["userId"]) != member.ID || m["canCreate"] != false || m["canUpdate"] != true ||
		num(user["id"]) != member.ID || user["username"] != member.Username || len(user) != 4 {
		t.Fatalf("members %v", members)
	}
	if e.memberships(other.ID, id) != 0 {
		t.Fatal("the old member stayed")
	}

	// The new name is searchable at once.
	var version *int
	var matches bool
	e.Deps.Pool.QueryRow(context.Background(), `SELECT "indexVersion", "searchVector" @@ to_tsquery('simple', 'renamed') FROM "Link" WHERE id = $1`, link).
		Scan(&version, &matches)
	if version == nil || *version != searchindex.Version || !matches {
		t.Fatalf("link index %v %v", version, matches)
	}

	// Fields left out stay; null icons clear.
	code, c = e.put(owner.Token, id, map[string]any{"id": id, "name": "Renamed", "icon": nil, "members": []any{}})
	if code != 200 || c["description"] != "about" || c["isPublic"] != true || c["icon"] != nil || c["iconWeight"] != "bold" || len(c["members"].([]any)) != 0 {
		t.Fatalf("%d %v", code, c)
	}

	for _, tc := range []struct {
		path string
		body map[string]any
		code int
		want string
	}{
		{"0", map[string]any{}, 401, `"Please choose a valid collection."`},
		{"x", map[string]any{}, 401, `"Please choose a valid collection."`},
		{strconv.Itoa(id) + ".5", map[string]any{}, 401, `"Please choose a valid collection."`},
		{strconv.Itoa(id), map[string]any{"name": "x"}, 400, `"Error: Invalid input: expected number, received undefined [id]"`},
		{"99999999999", map[string]any{"id": 1, "name": "x", "members": []any{}}, 500, `"Internal Server Error"`},
		{strconv.Itoa(id), map[string]any{"id": 1, "name": "x", "members": []any{memberOf(2147483648)}}, 500, `"Internal Server Error"`},
		{strconv.Itoa(id), map[string]any{"id": 1, "name": "x", "members": []any{}, "parentId": 2147483648}, 500, `"Internal Server Error"`},
	} {
		res := e.Request("PUT", "/api/v1/collections/"+tc.path, tc.body, owner.Token)
		if got := res.JSON().(map[string]any)["response"]; res.Code != tc.code || mustJSON(got) != tc.want {
			t.Errorf("%s %v: %d %s", tc.path, tc.body, res.Code, res.Body)
		}
	}
	if res := e.Request("PUT", "/api/v1/collections/"+strconv.Itoa(id), "{", owner.Token); res.Code != 400 || string(res.Body) != `{"response":"Invalid JSON"}` {
		t.Errorf("invalid JSON: %d %s", res.Code, res.Body)
	}

	// A member that can't be added leaves everything as it was.
	e.share(other.ID, id, true)
	if code, _ := e.put(owner.Token, id, map[string]any{"id": id, "name": "x", "members": []any{memberOf(2147483647)}}); code != 500 {
		t.Fatalf("unknown member: %d", code)
	}
	if e.memberships(other.ID, id) != 1 {
		t.Fatal("members changed by a failed update")
	}

	e.Deps.Config.Public.Demo = true
	if res := e.Request("PUT", "/api/v1/collections/"+strconv.Itoa(id), map[string]any{}, owner.Token); res.Code != 400 ||
		res.Response() != "This action is disabled because this is a read-only demo of LinkVault." {
		t.Errorf("demo: %d %s", res.Code, res.Body)
	}
}

func mustJSON(v any) string {
	switch v := v.(type) {
	case string:
		return strconv.Quote(v)
	case nil:
		return "null"
	}
	return "?"
}

// Moves, from collectionParents.integration.test.ts.
func TestMoveCollection(t *testing.T) {
	e := newEnv(t)

	t.Run("moves a collection under another one and back to the root", func(t *testing.T) {
		owner := e.User("move")
		a, b := e.collection(owner.ID, nil, false), e.collection(owner.ID, nil, false)
		if e.move(owner.Token, a, b) != 200 || e.parentOf(a) != b {
			t.Fatal("not moved under b")
		}
		if e.move(owner.Token, a, "root") != 200 || e.parentOf(a) != 0 {
			t.Fatal("not moved to the root")
		}
	})

	t.Run("refuses to make a collection its own parent", func(t *testing.T) {
		owner := e.User("self")
		a := e.collection(owner.ID, nil, false)
		if e.move(owner.Token, a, a) != 400 || e.parentOf(a) != 0 {
			t.Fatal("moved into itself")
		}
	})

	t.Run("refuses a move that would close a cycle of two collections", func(t *testing.T) {
		owner := e.User("pair")
		a, b := e.collection(owner.ID, nil, false), e.collection(owner.ID, nil, false)
		if e.move(owner.Token, a, b) != 200 || e.move(owner.Token, b, a) != 400 || e.parentOf(b) != 0 {
			t.Fatal("cycle saved")
		}
	})

	t.Run("refuses to move a collection under a deeper sub-collection of its own", func(t *testing.T) {
		owner := e.User("deep")
		a := e.collection(owner.ID, nil, false)
		b := e.collection(owner.ID, e.under(a), false)
		c := e.collection(owner.ID, e.under(b), false)
		if e.move(owner.Token, a, c) != 400 || e.parentOf(a) != 0 {
			t.Fatal("moved under its sub-collection")
		}
		// Moving a sub-collection to another branch of the same tree still works.
		d := e.collection(owner.ID, e.under(a), false)
		if e.move(owner.Token, c, d) != 200 || e.parentOf(c) != d {
			t.Fatal("not moved to the other branch")
		}
	})

	t.Run("refuses to move a collection under someone else's collection", func(t *testing.T) {
		owner, other := e.User("mine"), e.User("theirs")
		a, theirs := e.collection(owner.ID, nil, false), e.collection(other.ID, nil, false)
		if e.move(owner.Token, a, theirs) != 403 || e.parentOf(a) != 0 {
			t.Fatal("moved under someone else's")
		}
	})

	t.Run("won't let a member move a collection they don't own", func(t *testing.T) {
		owner, member := e.User("owner"), e.User("member")
		a, b := e.collection(owner.ID, nil, false), e.collection(owner.ID, nil, false)
		e.share(member.ID, a, true)
		if e.move(member.Token, a, b) != 401 || e.parentOf(a) != 0 {
			t.Fatal("moved by a member")
		}
	})

	t.Run("won't let a member move the owner's collection under one of their own", func(t *testing.T) {
		owner, member := e.User("owner-target"), e.User("member-target")
		a, theirs := e.collection(owner.ID, nil, false), e.collection(member.ID, nil, false)
		e.share(member.ID, a, true)
		if e.move(member.Token, a, theirs) != 401 || e.parentOf(a) != 0 {
			t.Fatal("moved by a member")
		}
	})

	t.Run("won't let someone without access move a collection", func(t *testing.T) {
		owner, stranger := e.User("owner-stranger"), e.User("stranger")
		a, b := e.collection(owner.ID, nil, false), e.collection(owner.ID, nil, false)
		if e.move(stranger.Token, a, b) != 401 || e.parentOf(a) != 0 {
			t.Fatal("moved by a stranger")
		}
	})

	t.Run("refuses to move a collection under one its owner is only a member of", func(t *testing.T) {
		owner, other := e.User("owner-shared"), e.User("other-shared")
		a, shared := e.collection(owner.ID, nil, false), e.collection(other.ID, nil, false)
		e.share(owner.ID, shared, true)
		if e.move(owner.Token, a, shared) != 403 || e.parentOf(a) != 0 {
			t.Fatal("moved under a shared collection")
		}
	})

	t.Run("checks a move under the bottom of a 100-level tree", func(t *testing.T) {
		owner := e.User("deep-tree")
		top, other := e.collection(owner.ID, nil, false), e.collection(owner.ID, nil, false)
		bottom := top
		for level := 1; level < 100; level++ {
			bottom = e.collection(owner.ID, e.under(bottom), false)
		}
		if e.move(owner.Token, top, bottom) != 400 || e.parentOf(top) != 0 {
			t.Fatal("moved under its bottom")
		}
		if e.move(owner.Token, other, bottom) != 200 || e.parentOf(other) != bottom {
			t.Fatal("not moved under the bottom")
		}
	})

	t.Run("still moves a collection under a parent whose ancestors already form a cycle", func(t *testing.T) {
		owner := e.User("cyclic-ancestors")
		x, y, a := e.collection(owner.ID, nil, false), e.collection(owner.ID, nil, false), e.collection(owner.ID, nil, false)
		e.setParent(x, y)
		e.setParent(y, x)
		if e.move(owner.Token, a, x) != 200 || e.parentOf(a) != x {
			t.Fatal("not moved")
		}
	})

	t.Run("refuses to move a collection under one that doesn't exist", func(t *testing.T) {
		owner := e.User("missing")
		a := e.collection(owner.ID, nil, false)
		if e.move(owner.Token, a, 2147483647) != 403 || e.parentOf(a) != 0 {
			t.Fatal("moved under nothing")
		}
	})

	t.Run("keeps a sub-collection in place when an edit sends the parent it already has", func(t *testing.T) {
		owner := e.User("same-parent")
		a := e.collection(owner.ID, nil, false)
		b := e.collection(owner.ID, e.under(a), false)
		code, _ := e.put(owner.Token, b, map[string]any{"id": b, "name": "renamed", "parentId": a, "members": []any{}})
		if code != 200 || e.parentOf(b) != a {
			t.Fatal("edit failed")
		}
	})

	t.Run("refuses to make a collection its own parent with a fractional parentId", func(t *testing.T) {
		owner := e.User("fraction-parent")
		a := e.collection(owner.ID, nil, false)
		if e.move(owner.Token, a, float64(a)+0.5) != 400 || e.parentOf(a) != 0 {
			t.Fatal("moved")
		}
	})

	t.Run("refuses to move a collection under its own sub-collection when its id is fractional", func(t *testing.T) {
		owner := e.User("fraction-id")
		a := e.collection(owner.ID, nil, false)
		b := e.collection(owner.ID, e.under(a), false)
		code, _ := e.put(owner.Token, float64(a)+0.5, map[string]any{"id": a, "name": "collection", "parentId": b, "members": []any{}})
		if code != 401 || e.parentOf(a) != 0 {
			t.Fatal("moved")
		}
	})
}

// Collections saved in a parent cycle before moves were checked, from
// collectionParents.integration.test.ts.
func TestCollectionsInParentCycle(t *testing.T) {
	e := newEnv(t)
	cycle := func(ownerID int) (int, int) {
		x, y := e.collection(ownerID, nil, false), e.collection(ownerID, nil, false)
		e.setParent(x, y)
		e.setParent(y, x)
		return x, y
	}

	t.Run("propagates members to the rest of the cycle", func(t *testing.T) {
		owner, member := e.User("cycle-propagate"), e.User("cycle-propagate-member")
		x, y := cycle(owner.ID)
		code, _ := e.put(owner.Token, x, map[string]any{"id": x, "name": "collection", "members": []any{memberOf(member.ID)}, "propagateToSubcollections": true})
		if code != 200 || e.memberships(member.ID, x, y) != 2 {
			t.Fatal("not propagated")
		}
	})

	t.Run("deletes every collection in the cycle along with their links", func(t *testing.T) {
		owner := e.User("cycle-delete")
		x, y := e.collection(owner.ID, nil, false), e.collection(owner.ID, nil, false)
		lx, ly := e.addLink(x, owner.ID), e.addLink(y, owner.ID)
		e.setParent(x, y)
		e.setParent(y, x)
		if code, _ := e.delete(owner.Token, x); code != 200 || e.collections(x, y) != 0 ||
			e.count(`SELECT count(*) FROM "Link" WHERE id = ANY($1)`, []int{lx, ly}) != 0 {
			t.Fatal("not deleted")
		}
	})

	t.Run("deletes a collection that is its own parent", func(t *testing.T) {
		owner := e.User("self-delete")
		x := e.collection(owner.ID, nil, false)
		e.addLink(x, owner.ID)
		e.setParent(x, x)
		if code, _ := e.delete(owner.Token, x); code != 200 || e.collections(x) != 0 {
			t.Fatal("not deleted")
		}
	})

	t.Run("deletes a cycle of three with a branch, and every link in it", func(t *testing.T) {
		owner := e.User("cycle-three")
		x := e.collection(owner.ID, nil, false)
		y := e.collection(owner.ID, e.under(x), false)
		z := e.collection(owner.ID, e.under(y), false)
		branch := e.collection(owner.ID, e.under(y), false)
		var links []int
		for _, c := range []int{x, y, z, branch} {
			links = append(links, e.addLink(c, owner.ID))
		}
		e.setParent(x, z)
		if code, _ := e.delete(owner.Token, y); code != 200 || e.collections(x, y, z, branch) != 0 ||
			e.count(`SELECT count(*) FROM "Link" WHERE id = ANY($1)`, links) != 0 {
			t.Fatal("not deleted")
		}
	})

	t.Run("deletes a collection below a cycle and leaves the cycle alone", func(t *testing.T) {
		owner := e.User("below-cycle")
		x, y := cycle(owner.ID)
		below := e.collection(owner.ID, e.under(x), false)
		if code, _ := e.delete(owner.Token, below); code != 200 || e.collections(below) != 0 || e.parentOf(x) != y || e.parentOf(y) != x {
			t.Fatal("cycle changed")
		}
	})

	t.Run("moves a collection out of a cycle to the top level", func(t *testing.T) {
		owner := e.User("cycle-root")
		x, y := cycle(owner.ID)
		if e.move(owner.Token, x, "root") != 200 || e.parentOf(x) != 0 || e.parentOf(y) != x {
			t.Fatal("not moved")
		}
	})

	t.Run("moves a collection out of a cycle under one outside it", func(t *testing.T) {
		owner := e.User("cycle-out")
		x, y := cycle(owner.ID)
		outside := e.collection(owner.ID, nil, false)
		if e.move(owner.Token, x, outside) != 200 || e.parentOf(x) != outside || e.parentOf(y) != x {
			t.Fatal("not moved")
		}
	})

	t.Run("lets the owner edit a collection in a cycle without moving it", func(t *testing.T) {
		owner := e.User("cycle-edit")
		x, y := cycle(owner.ID)
		code, c := e.put(owner.Token, x, map[string]any{"id": x, "name": "renamed", "parentId": y, "members": []any{}})
		if code != 200 || e.parentOf(x) != y || c["name"] != "renamed" {
			t.Fatal("edit failed")
		}
	})

	t.Run("still refuses to move a collection in a cycle under another one in that cycle", func(t *testing.T) {
		owner := e.User("cycle-inside")
		x := e.collection(owner.ID, nil, false)
		y := e.collection(owner.ID, e.under(x), false)
		z := e.collection(owner.ID, e.under(y), false)
		e.setParent(x, z)
		if e.move(owner.Token, x, y) != 400 || e.parentOf(x) != z {
			t.Fatal("moved")
		}
	})

	t.Run("refuses to move a collection in a cycle under one hanging below that cycle", func(t *testing.T) {
		owner := e.User("cycle-below-move")
		x, y := cycle(owner.ID)
		below := e.collection(owner.ID, e.under(x), false)
		if e.move(owner.Token, x, below) != 400 || e.parentOf(x) != y {
			t.Fatal("moved")
		}
	})

	t.Run("shares a collection in a cycle with everything in that cycle", func(t *testing.T) {
		owner, member := e.User("cycle-share"), e.User("cycle-share-member")
		x, y := cycle(owner.ID)
		code, _ := e.put(owner.Token, x, map[string]any{"id": x, "name": "collection", "parentId": y, "members": []any{memberOf(member.ID)}, "propagateToSubcollections": true})
		if code != 200 || e.parentOf(x) != y || e.memberships(member.ID, x, y) != 2 {
			t.Fatal("not shared")
		}
	})

	t.Run("lets the owner edit a collection that is its own parent, then move it to the top level", func(t *testing.T) {
		owner := e.User("self-edit")
		x := e.collection(owner.ID, nil, false)
		e.setParent(x, x)
		if code, _ := e.put(owner.Token, x, map[string]any{"id": x, "name": "renamed", "parentId": x, "members": []any{}}); code != 200 || e.parentOf(x) != x {
			t.Fatal("edit failed")
		}
		if e.move(owner.Token, x, "root") != 200 || e.parentOf(x) != 0 {
			t.Fatal("not moved")
		}
	})

	t.Run("refuses to move a collection that is its own parent under its sub-collection", func(t *testing.T) {
		owner := e.User("self-move")
		x := e.collection(owner.ID, nil, false)
		e.setParent(x, x)
		child := e.collection(owner.ID, e.under(x), false)
		if e.move(owner.Token, x, child) != 400 || e.parentOf(x) != x {
			t.Fatal("moved")
		}
	})

	t.Run("won't let someone without access delete a collection in a cycle", func(t *testing.T) {
		owner, stranger := e.User("cycle-stranger"), e.User("cycle-stranger-other")
		x, y := cycle(owner.ID)
		if code, _ := e.delete(stranger.Token, x); code != 401 || e.parentOf(x) != y || e.parentOf(y) != x {
			t.Fatal("deleted")
		}
	})

	t.Run("won't delete a collection in a cycle through a fractional id", func(t *testing.T) {
		owner := e.User("cycle-fraction")
		x, y := cycle(owner.ID)
		if code, _ := e.delete(owner.Token, float64(x)+0.5); code != 401 || e.parentOf(x) != y || e.parentOf(y) != x {
			t.Fatal("deleted")
		}
	})
}

// Trees without cycles, from collectionParents.integration.test.ts.
func TestCollectionTrees(t *testing.T) {
	e := newEnv(t)

	t.Run("propagates members to every level below", func(t *testing.T) {
		owner, member := e.User("tree-propagate"), e.User("tree-propagate-member")
		a := e.collection(owner.ID, nil, false)
		b := e.collection(owner.ID, e.under(a), false)
		c := e.collection(owner.ID, e.under(b), false)
		sibling := e.collection(owner.ID, e.under(a), false)
		code, _ := e.put(owner.Token, a, map[string]any{"id": a, "name": "collection", "members": []any{memberOf(member.ID)}, "propagateToSubcollections": true})
		if code != 200 || e.memberships(member.ID, a, b, c, sibling) != 4 {
			t.Fatal("not propagated")
		}
	})

	t.Run("deletes a collection with every level of sub-collections", func(t *testing.T) {
		owner := e.User("tree-delete")
		a := e.collection(owner.ID, nil, false)
		b := e.collection(owner.ID, e.under(a), false)
		c := e.collection(owner.ID, e.under(b), false)
		other := e.collection(owner.ID, nil, false)
		if code, _ := e.delete(owner.Token, a); code != 200 || e.collections(a, b, c) != 0 || e.collections(other) != 1 {
			t.Fatal("not deleted")
		}
	})

	t.Run("deletes a sub-collection and leaves the collections above it alone", func(t *testing.T) {
		owner := e.User("tree-delete-middle")
		a := e.collection(owner.ID, nil, false)
		b := e.collection(owner.ID, e.under(a), false)
		c := e.collection(owner.ID, e.under(b), false)
		sibling := e.collection(owner.ID, e.under(a), false)
		if code, _ := e.delete(owner.Token, b); code != 200 || e.collections(b, c) != 0 || e.parentOf(a) != 0 || e.parentOf(sibling) != a {
			t.Fatal("wrong collections deleted")
		}
	})

	t.Run("won't let someone without access delete a collection", func(t *testing.T) {
		owner, stranger := e.User("tree-stranger"), e.User("tree-stranger-other")
		a := e.collection(owner.ID, nil, false)
		b := e.collection(owner.ID, e.under(a), false)
		code, res := e.delete(stranger.Token, a)
		if code != 401 || res != "Collection is not accessible." || e.collections(a, b) != 2 {
			t.Fatal("deleted")
		}
	})

	t.Run("lets a member leave a sub-collection without deleting it", func(t *testing.T) {
		owner, member := e.User("tree-leave"), e.User("tree-leave-member")
		a := e.collection(owner.ID, nil, false)
		b := e.collection(owner.ID, e.under(a), false)
		e.share(member.ID, b, true)
		if code, _ := e.delete(member.Token, b); code != 200 || e.parentOf(b) != a || e.memberships(member.ID, b) != 0 {
			t.Fatal("not left")
		}
	})
}

// The controller's two "deleting fails partway" cases: here the delete is one
// transaction, so a failure leaves every row, the cycle included, and every
// file as it was.
func TestDeleteCollectionFailingPartway(t *testing.T) {
	e := newEnv(t)
	owner := e.User("delete-fails")
	x, y := e.collection(owner.ID, nil, false), e.collection(owner.ID, nil, false)
	e.addLink(x, owner.ID)
	failing := e.addLink(y, owner.ID)
	e.setParent(x, y)
	e.setParent(y, x)
	a := e.collection(owner.ID, nil, false)
	b := e.collection(owner.ID, e.under(a), false)
	failingInB := e.addLink(b, owner.ID)
	for _, c := range []int{x, y, b} {
		e.write("archives/" + strconv.Itoa(c) + "/1.pdf")
	}

	// Only these two links' deletes fail, so other tests are unaffected.
	fn := "gotest_fail_delete_" + apitest.RandomHex(4)
	e.Exec(`CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF OLD.id IN (` + strconv.Itoa(failing) + `, ` + strconv.Itoa(failingInB) + `) THEN RAISE EXCEPTION 'Database is down'; END IF;
		RETURN OLD; END $$`)
	e.Exec(`CREATE TRIGGER ` + fn + ` BEFORE DELETE ON "Link" FOR EACH ROW EXECUTE FUNCTION ` + fn + `()`)
	t.Cleanup(func() {
		e.Deps.Pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+fn+` ON "Link"`)
		e.Deps.Pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS `+fn+`()`)
	})

	if code, _ := e.delete(owner.Token, x); code != 500 {
		t.Fatalf("delete in a cycle: %d", code)
	}
	if e.parentOf(x) != y || e.parentOf(y) != x || e.count(`SELECT count(*) FROM "Link" WHERE "collectionId" = ANY($1)`, []int{x, y}) != 2 {
		t.Fatal("cycle changed by a failed delete")
	}
	if code, _ := e.delete(owner.Token, b); code != 500 || e.parentOf(b) != a {
		t.Fatalf("delete of a sub-collection: %d", code)
	}
	for _, c := range []int{x, y, b} {
		if !e.stored("archives/" + strconv.Itoa(c) + "/1.pdf") {
			t.Fatalf("files of %d removed by a failed delete", c)
		}
	}
}

func (e env) write(path string) {
	e.T.Helper()
	if err := e.Deps.Storage.Write(context.Background(), path, []byte("x")); err != nil {
		e.T.Fatal(err)
	}
}

func (e env) stored(path string) bool {
	_, err := os.Stat(filepath.Join(e.storage, path))
	return err == nil
}

func TestDeleteCollection(t *testing.T) {
	e := newEnv(t)
	owner, member := e.User("owner"), e.User("member")
	keep := e.collection(owner.ID, nil, false)
	id := e.collection(owner.ID, nil, false)
	sub := e.collection(owner.ID, e.under(id), false)
	e.share(member.ID, id, true)
	e.share(member.ID, sub, true)
	e.addLink(sub, owner.ID)
	for _, c := range []int{keep, id, sub} {
		e.write("archives/" + strconv.Itoa(c) + "/1.pdf")
		e.write("archives/preview/" + strconv.Itoa(c) + "/1.jpeg")
	}
	for _, u := range []apitest.User{owner, member} {
		e.Exec(`UPDATE "User" SET "collectionOrder" = $2 WHERE id = $1`, u.ID, []int{keep, id, sub, id})
		e.Exec(`INSERT INTO "DashboardSection" ("userId", type, "order", "updatedAt") VALUES ($1, 'STATS', 1, now())`, u.ID)
		e.Exec(`INSERT INTO "DashboardSection" ("userId", "collectionId", type, "order", "updatedAt") VALUES ($1, $2, 'COLLECTION', 2, now())`, u.ID, id)
		e.Exec(`INSERT INTO "DashboardSection" ("userId", "collectionId", type, "order", "updatedAt") VALUES ($1, $2, 'COLLECTION', 3, now())`, u.ID, keep)
	}
	layout := func(userID int) string {
		var s string
		e.Deps.Pool.QueryRow(context.Background(), `
			SELECT string_agg(type::text || ':' || "order", ' ' ORDER BY "order") || ' / ' || (SELECT "collectionOrder"::text FROM "User" WHERE id = $1)
			FROM "DashboardSection" WHERE "userId" = $1`, userID).Scan(&s)
		return s
	}

	// A member leaves.
	code, res := e.delete(member.Token, id)
	left, _ := res.(map[string]any)
	if code != 200 || num(left["userId"]) != member.ID || num(left["collectionId"]) != id || left["canDelete"] != true || len(left) != 7 {
		t.Fatalf("leave: %d %v", code, res)
	}
	if e.collections(id) != 1 || e.memberships(member.ID, sub) != 1 {
		t.Fatal("leaving deleted more than the membership")
	}
	if got, want := layout(member.ID), "STATS:1 COLLECTION:2 / {"+strconv.Itoa(keep)+","+strconv.Itoa(sub)+"}"; got != want {
		t.Fatalf("member layout %q, want %q", got, want)
	}

	// The owner deletes it, with its sub-collection and their files.
	code, res = e.delete(owner.Token, id)
	deleted, _ := res.(map[string]any)
	if code != 200 || num(deleted["id"]) != id || deleted["name"] != "c" || len(deleted) != 12 {
		t.Fatalf("delete: %d %v", code, res)
	}
	if e.collections(id, sub) != 0 || e.collections(keep) != 1 {
		t.Fatal("wrong collections deleted")
	}
	if got, want := layout(owner.ID), "STATS:1 COLLECTION:2 / {"+strconv.Itoa(keep)+","+strconv.Itoa(sub)+"}"; got != want {
		t.Fatalf("owner layout %q, want %q", got, want)
	}
	for _, c := range []int{id, sub} {
		if e.stored("archives/"+strconv.Itoa(c)) || e.stored("archives/preview/"+strconv.Itoa(c)) {
			t.Fatalf("files of %d kept", c)
		}
	}
	if !e.stored("archives/"+strconv.Itoa(keep)+"/1.pdf") || !e.stored("archives/preview/"+strconv.Itoa(keep)+"/1.jpeg") {
		t.Fatal("files of another collection removed")
	}

	for _, path := range []string{"0", "x", strconv.Itoa(keep) + ".5"} {
		if code, res := e.delete(owner.Token, path); code != 401 || res != "Please choose a valid collection." {
			t.Errorf("%s: %d %v", path, code, res)
		}
	}
	if code, _ := e.delete(owner.Token, "99999999999"); code != 500 {
		t.Errorf("out of range: %d", code)
	}
	e.Deps.Config.Public.Demo = true
	if code, res := e.delete(owner.Token, keep); code != 400 || res != "This action is disabled because this is a read-only demo of LinkVault." {
		t.Errorf("demo: %d %v", code, res)
	}
}

// getCollectionAncestorIds.test.ts: the walk up covers the collection and
// everything above it, and ends where parents loop back round.
func TestHasAncestor(t *testing.T) {
	e := newEnv(t)
	owner := e.User("ancestors")
	ctx := context.Background()
	a := e.collection(owner.ID, nil, false)
	b := e.collection(owner.ID, e.under(a), false)
	c := e.collection(owner.ID, e.under(b), false)
	self := e.collection(owner.ID, nil, false)
	e.setParent(self, self)
	x, y, z := e.collection(owner.ID, nil, false), e.collection(owner.ID, nil, false), e.collection(owner.ID, nil, false)
	e.setParent(x, y)
	e.setParent(y, z)
	e.setParent(z, x)
	w := e.collection(owner.ID, e.under(x), false)

	for _, tc := range []struct {
		id, ancestor int
		want         bool
	}{
		{c, c, true}, {c, b, true}, {c, a, true}, {a, c, false},
		{self, self, true}, {self, a, false},
		{w, x, true}, {w, y, true}, {w, z, true}, {x, w, false},
		{2147483647, 2147483647, true}, {2147483647, a, false},
	} {
		got, err := hasAncestor(ctx, e.Deps.Pool, tc.id, tc.ancestor)
		if err != nil || got != tc.want {
			t.Errorf("hasAncestor(%d, %d) = %v, %v", tc.id, tc.ancestor, got, err)
		}
	}
}
