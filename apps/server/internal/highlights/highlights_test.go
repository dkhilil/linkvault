package highlights

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate/zodtest"
)

func TestSchema(t *testing.T) {
	long := strings.Repeat("t", 2049)
	zodtest.Compare(t, zodtest.Case{JS: "S.PostHighlightSchema", Go: postHighlightSchema, Inputs: []string{
		`{"color": " red ", "startOffset": 1, "endOffset": 2.5, "text": " t ", "linkId": 3}`,
		`{"color": "red", "comment": " c ", "startOffset": 1, "endOffset": 2, "text": "t", "linkId": 3}`,
		`{"color": "red", "comment": null, "startOffset": 1, "endOffset": 2, "text": "t", "linkId": 3, "x": 1}`,
		`{"color": "` + strings.Repeat("c", 51) + `", "startOffset": 1, "endOffset": 2, "text": "t", "linkId": 3}`,
		`{"color": 1, "startOffset": 1, "endOffset": 2, "text": "t", "linkId": 3}`,
		`{"color": "red", "comment": "` + long + `", "startOffset": 1, "endOffset": 2, "text": "t", "linkId": 3}`,
		`{"color": "red", "comment": 1, "startOffset": 1, "endOffset": 2, "text": "t", "linkId": 3}`,
		`{"color": "red", "startOffset": "1", "endOffset": 2, "text": "t", "linkId": 3}`,
		`{"color": "red", "startOffset": 1, "text": "t", "linkId": 3}`,
		`{"color": "red", "startOffset": 1, "endOffset": 2, "text": "` + long + `", "linkId": 3}`,
		`{"color": "red", "startOffset": 1, "endOffset": 2, "linkId": 3}`,
		`{"color": "red", "startOffset": 1, "endOffset": 2, "text": "t", "linkId": null}`,
		`{}`,
		`[]`,
	}})
}

type fixture struct {
	e                *apitest.Env
	owner, member, x apitest.User
	link, roLink     int
}

func (f *fixture) id(sql string, args ...any) int {
	f.e.T.Helper()
	var id int
	if err := f.e.Deps.Pool.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		f.e.T.Fatal(err)
	}
	return id
}

// newFixture: owner's link is in a collection member may update, roLink
// in one shared with member read-only.
func newFixture(t *testing.T) *fixture {
	e := apitest.New(t)
	(&Handler{Deps: e.Deps}).Register(e.Mux)
	f := &fixture{e: e, owner: e.User("owner"), member: e.User("member"), x: e.User("x")}
	col := f.id(`INSERT INTO "Collection" (name, "ownerId", "updatedAt") VALUES ('c', $1, now()) RETURNING id`, f.owner.ID)
	ro := f.id(`INSERT INTO "Collection" (name, "ownerId", "updatedAt") VALUES ('ro', $1, now()) RETURNING id`, f.owner.ID)
	e.Exec(`INSERT INTO "UsersAndCollections" ("userId", "collectionId", "canCreate", "canUpdate", "canDelete", "updatedAt")
		VALUES ($1, $2, false, true, false, now()), ($1, $3, true, false, true, now())`, f.member.ID, col, ro)
	link := `INSERT INTO "Link" (url, "collectionId", "collectionOrder", "updatedAt") VALUES ('https://e.test', $1, 0, now()) RETURNING id`
	f.link, f.roLink = f.id(link, col), f.id(link, ro)
	return f
}

func body(linkID int, extra string) string {
	return fmt.Sprintf(`{"color": " red ", "startOffset": 1, "endOffset": 5, "text": " hi ", "linkId": %d%s}`, linkID, extra)
}

func TestPostHighlight(t *testing.T) {
	f := newFixture(t)
	e := f.e

	r := e.Request("POST", "/api/v1/highlights", body(f.link, ""), f.owner.Token)
	h, _ := r.Response().(map[string]any)
	if r.Code != 200 || h["color"] != "red" || h["text"] != "hi" || h["comment"] != nil ||
		h["userId"] != float64(f.owner.ID) || h["linkId"] != float64(f.link) || h["startOffset"] != float64(1) || h["endOffset"] != float64(5) {
		t.Fatalf("create: %d %s", r.Code, r.Body)
	}
	id := h["id"]

	// The same range updates color and comment only; a left-out comment
	// stays, null clears it.
	for _, c := range []struct {
		extra   string
		comment any
	}{
		{`, "comment": " c ", "text": "ignored"`, "c"},
		{``, "c"},
		{`, "comment": null`, nil},
	} {
		r := e.Request("POST", "/api/v1/highlights", strings.Replace(body(f.link, c.extra), "red", "blue", 1), f.owner.Token)
		h := r.Response().(map[string]any)
		if h["id"] != id || h["color"] != "blue" || h["comment"] != c.comment || h["text"] != "hi" {
			t.Errorf("update %s: %s", c.extra, r.Body)
		}
	}

	// Members who may update can highlight; read-only members and strangers can't.
	if r := e.Request("POST", "/api/v1/highlights", body(f.link, ""), f.member.Token); r.Code != 200 || r.Response().(map[string]any)["id"] == id {
		t.Errorf("member: %d %s", r.Code, r.Body)
	}
	for _, c := range []struct {
		user apitest.User
		link int
	}{{f.member, f.roLink}, {f.x, f.link}, {f.owner, 2147483000}} {
		if r := e.Request("POST", "/api/v1/highlights", body(c.link, ""), c.user.Token); r.Code != 400 || r.Response() != "Collection not accessible" {
			t.Errorf("%s on %d: %d %s", c.user.Username, c.link, r.Code, r.Body)
		}
	}

	// Fractions are dropped like Prisma does; 32-bit overflow fails.
	r = e.Request("POST", "/api/v1/highlights", strings.Replace(body(f.link, ""), `"startOffset": 1`, `"startOffset": 7.9`, 1), f.owner.Token)
	if r.Code != 200 || r.Response().(map[string]any)["startOffset"] != float64(7) {
		t.Errorf("fraction: %d %s", r.Code, r.Body)
	}
	if r := e.Request("POST", "/api/v1/highlights", strings.Replace(body(f.link, ""), `"endOffset": 5`, `"endOffset": 3000000000`, 1), f.owner.Token); r.Code != 500 {
		t.Errorf("overflow: %d %s", r.Code, r.Body)
	}

	if r := e.Request("POST", "/api/v1/highlights", `{}`, f.owner.Token); r.Code != 400 || r.Response() != "Error: Invalid input: expected string, received undefined [color]" {
		t.Errorf("invalid: %d %s", r.Code, r.Body)
	}
	e.Deps.Config.Public.Demo = true
	if r := e.Request("POST", "/api/v1/highlights", `{}`, f.owner.Token); r.Code != 400 || r.Response() != "This action is disabled because this is a read-only demo of LinkVault." {
		t.Errorf("demo: %d %s", r.Code, r.Body)
	}
}

func TestListAndDeleteHighlights(t *testing.T) {
	f := newFixture(t)
	e := f.e
	mine := e.Request("POST", "/api/v1/highlights", body(f.link, ""), f.owner.Token).Response().(map[string]any)["id"].(float64)
	theirs := e.Request("POST", "/api/v1/highlights", body(f.link, ""), f.member.Token).Response().(map[string]any)["id"].(float64)

	list := func(user apitest.User, path string) []any {
		t.Helper()
		r := e.Request("GET", path, nil, user.Token)
		if r.Code != 200 {
			t.Fatalf("GET %s: %d %s", path, r.Code, r.Body)
		}
		return r.Response().([]any)
	}
	path := fmt.Sprintf("/api/v1/links/%d/highlights", f.link)
	if got := list(f.owner, path); len(got) != 1 || got[0].(map[string]any)["id"] != mine {
		t.Errorf("owner's highlights = %v", got)
	}
	if got := list(f.x, path); len(got) != 0 {
		t.Errorf("stranger's highlights = %v", got)
	}
	if r := e.Request("GET", "/api/v1/links/abc/highlights", nil, f.owner.Token); r.Code != 500 {
		t.Errorf("NaN link: %d", r.Code)
	}

	for _, c := range []struct {
		path string
		code int
		want any
	}{
		{"0", 401, "Please choose a valid highlight."},
		{"abc", 401, "Please choose a valid highlight."},
		{fmt.Sprint(theirs), 500, "Internal Server Error"},
		{"2147483000", 500, "Internal Server Error"},
		{fmt.Sprint(mine), 200, mine},
	} {
		if r := e.Request("DELETE", "/api/v1/highlights/"+c.path, nil, f.owner.Token); r.Code != c.code || r.Response() != c.want {
			t.Errorf("DELETE %s: %d %s", c.path, r.Code, r.Body)
		}
	}
	if got := list(f.owner, path); len(got) != 0 {
		t.Errorf("after delete = %v", got)
	}
	if got := list(f.member, path); len(got) != 1 {
		t.Errorf("member's highlight was deleted: %v", got)
	}

	e.Deps.Config.Public.Demo = true
	if r := e.Request("DELETE", fmt.Sprint("/api/v1/highlights/", theirs), nil, f.member.Token); r.Code != 400 {
		t.Errorf("demo: %d", r.Code)
	}
}
