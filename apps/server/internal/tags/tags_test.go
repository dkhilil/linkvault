package tags

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate/zodtest"
)

func TestSchemas(t *testing.T) {
	zodtest.Compare(t,
		zodtest.Case{JS: "S.PostTagSchema", Go: postTagSchema, Inputs: []string{
			`{"tags": []}`,
			`{"tags": [{"label": "  a  "}]}`,
			`{"tags": [{"label": "a", "archiveAsScreenshot": true, "archiveAsMonolith": null, "archiveAsPDF": false, "archiveAsReadable": true, "archiveAsWaybackMachine": null, "x": 1}]}`,
			`{"tags": [{"label": "` + fmt.Sprintf("%051d", 0) + `"}]}`,
			`{"tags": [{"label": 1}]}`,
			`{"tags": [{}]}`,
			`{"tags": [{"label": "a", "archiveAsScreenshot": "yes"}]}`,
			`{"tags": [{"label": "a", "archiveAsMonolith": 1}]}`,
			`{"tags": [{"label": "a", "archiveAsPDF": "x"}]}`,
			`{"tags": [{"label": "a", "archiveAsReadable": []}]}`,
			`{"tags": [{"label": "a", "archiveAsWaybackMachine": {}}]}`,
			`{"tags": ["a"]}`,
			`{"tags": {}}`,
			`{}`,
			`"x"`,
			`null`,
		}},
		zodtest.Case{JS: "S.UpdateTagSchema", Go: updateTagSchema, Inputs: []string{
			`{"name": " n "}`, `{"name": ""}`, `{"name": "` + fmt.Sprintf("%051d", 0) + `"}`, `{"name": 1}`, `{}`, `[]`,
		}},
		zodtest.Case{JS: "S.TagBulkDeletionSchema", Go: tagBulkDeletionSchema, Inputs: []string{
			`{"tagIds": [1, 2.5]}`, `{"tagIds": []}`, `{"tagIds": ["1"]}`, `{"tagIds": 1}`, `{}`, `""`,
		}},
		zodtest.Case{JS: "S.MergeTagsSchema", Go: mergeTagsSchema, Inputs: []string{
			`{"newTagName": " m ", "tagIds": [1]}`, `{"newTagName": "m", "tagIds": []}`, `{"newTagName": "m", "tagIds": [null]}`,
			`{"tagIds": [1]}`, `{"newTagName": "` + fmt.Sprintf("%051d", 0) + `", "tagIds": [1]}`, `{"newTagName": "m"}`, `null`,
		}},
	)
}

type fixture struct {
	e                *apitest.Env
	owner, member, x apitest.User
	col, roCol       int
	links            []int // two in col, one in roCol
}

func (f *fixture) id(sql string, args ...any) int {
	f.e.T.Helper()
	var id int
	if err := f.e.Deps.Pool.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		f.e.T.Fatal(err)
	}
	return id
}

func (f *fixture) tag(name string, owner apitest.User, links ...int) int {
	id := f.id(`INSERT INTO "Tag" (name, "ownerId", "updatedAt") VALUES ($1, $2, now()) RETURNING id`, name, owner.ID)
	for _, l := range links {
		f.e.Exec(`INSERT INTO "_LinkToTag" ("A", "B") VALUES ($1, $2)`, l, id)
	}
	return id
}

func (f *fixture) indexVersions() []any {
	f.e.T.Helper()
	rows, err := f.e.Deps.Pool.Query(context.Background(), `SELECT "indexVersion" FROM "Link" WHERE id = ANY($1) ORDER BY id`, f.links)
	if err != nil {
		f.e.T.Fatal(err)
	}
	defer rows.Close()
	var out []any
	for rows.Next() {
		var v *int
		rows.Scan(&v)
		if v == nil {
			out = append(out, nil)
		} else {
			out = append(out, *v)
		}
	}
	return out
}

// newFixture: owner has a collection shared with member (who may update)
// and one shared read-only; x has nothing.
func newFixture(t *testing.T) *fixture {
	e := apitest.New(t)
	(&Handler{Deps: e.Deps}).Register(e.Mux)
	f := &fixture{e: e, owner: e.User("owner"), member: e.User("member"), x: e.User("x")}
	f.col = f.id(`INSERT INTO "Collection" (name, "ownerId", "updatedAt") VALUES ('c', $1, now()) RETURNING id`, f.owner.ID)
	f.roCol = f.id(`INSERT INTO "Collection" (name, "ownerId", "updatedAt") VALUES ('ro', $1, now()) RETURNING id`, f.owner.ID)
	e.Exec(`INSERT INTO "UsersAndCollections" ("userId", "collectionId", "canCreate", "canUpdate", "canDelete", "updatedAt")
		VALUES ($1, $2, true, true, true, now()), ($1, $3, false, false, false, now())`, f.member.ID, f.col, f.roCol)
	for _, c := range []int{f.col, f.col, f.roCol} {
		f.links = append(f.links, f.id(`INSERT INTO "Link" (url, "collectionId", "collectionOrder", "indexVersion", "updatedAt")
			VALUES ('https://e.test', $1, 0, 1, now()) RETURNING id`, c))
	}
	return f
}

func names(t *testing.T, body any) []string {
	t.Helper()
	var out []string
	for _, tag := range body.(map[string]any)["data"].(map[string]any)["tags"].([]any) {
		out = append(out, tag.(map[string]any)["name"].(string))
	}
	return out
}

func eq[T comparable](t *testing.T, what string, got, want []T) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestListTags(t *testing.T) {
	f := newFixture(t)
	f.tag("Alpha", f.owner, f.links[0], f.links[1])
	beta := f.tag("beta_x", f.owner, f.links[1])
	f.tag("Gamma", f.owner, f.links[2])
	f.tag("100%", f.owner)
	f.tag("bee", f.member, f.links[0])
	f.tag("hidden", f.x)
	e := f.e

	r := e.Request("GET", "/api/v1/tags", nil, f.owner.Token)
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	body := r.JSON().(map[string]any)
	if body["success"] != true || body["message"] != "Success" || body["data"].(map[string]any)["nextCursor"] != nil {
		t.Errorf("body %v", body)
	}
	eq(t, "owner's tags", names(t, body), []string{"100%", "Gamma", "beta_x", "Alpha"})
	first := body["data"].(map[string]any)["tags"].([]any)[3].(map[string]any)
	if first["_count"].(map[string]any)["links"] != float64(2) || first["archiveAsPDF"] != nil {
		t.Errorf("Alpha = %v", first)
	}

	// Members also see the tags on links in collections shared with them.
	for sort, want := range map[string][]string{
		"0": {"bee", "Gamma", "beta_x", "Alpha"},
		"1": {"Alpha", "beta_x", "Gamma", "bee"},
		"2": {"Alpha", "bee", "beta_x", "Gamma"},
		"3": {"Gamma", "beta_x", "bee", "Alpha"},
		"4": {"Alpha", "bee", "Gamma", "beta_x"},
		"5": {"beta_x", "Gamma", "bee", "Alpha"},
		"x": {"bee", "Gamma", "beta_x", "Alpha"},
	} {
		eq(t, "sort "+sort, names(t, e.Request("GET", "/api/v1/tags?sort="+sort, nil, f.member.Token).JSON()), want)
	}
	eq(t, "stranger", names(t, e.Request("GET", "/api/v1/tags", nil, f.x.Token).JSON()), []string{"hidden"})

	// Search is case-insensitive, decoded once more and trimmed; LIKE
	// wildcards stay wildcards, as with Prisma.
	eq(t, "search", names(t, e.Request("GET", "/api/v1/tags?search=%2520AL%2520", nil, f.owner.Token).JSON()), []string{"Alpha"})
	eq(t, "wildcard", names(t, e.Request("GET", "/api/v1/tags?search=_", nil, f.owner.Token).JSON()), []string{"100%", "Gamma", "beta_x", "Alpha"})
	eq(t, "bad escape", names(t, e.Request("GET", "/api/v1/tags?search=%25zz", nil, f.owner.Token).JSON()), []string(nil))

	// The cursor tag is skipped; pages continue in the chosen order.
	eq(t, "cursor", names(t, e.Request("GET", fmt.Sprintf("/api/v1/tags?sort=2&cursor=%d", beta), nil, f.owner.Token).JSON()), []string{"Gamma"})
	eq(t, "count cursor", names(t, e.Request("GET", fmt.Sprintf("/api/v1/tags?sort=4&cursor=%d", beta), nil, f.owner.Token).JSON()), []string{"100%"})
	eq(t, "missing cursor", names(t, e.Request("GET", "/api/v1/tags?cursor=2147483000", nil, f.owner.Token).JSON()), []string(nil))
	if r := e.Request("GET", "/api/v1/tags?cursor=3000000000", nil, f.owner.Token); r.Code != 500 {
		t.Errorf("out of range cursor: %d", r.Code)
	}

	e.Deps.Config.PaginationTake = 2
	page := e.Request("GET", "/api/v1/tags?sort=2", nil, f.owner.Token).JSON()
	eq(t, "page", names(t, page), []string{"100%", "Alpha"})
	cursor := page.(map[string]any)["data"].(map[string]any)["nextCursor"].(float64)
	eq(t, "next page", names(t, e.Request("GET", fmt.Sprintf("/api/v1/tags?sort=2&cursor=%v", cursor), nil, f.owner.Token).JSON()), []string{"beta_x", "Gamma"})

	if r := e.Request("GET", "/api/v1/tags", nil, ""); r.Code != 401 {
		t.Errorf("anonymous: %d", r.Code)
	}
}

func TestCreateOrUpdateTags(t *testing.T) {
	f := newFixture(t)
	e := f.e
	f.tag("Alpha", f.owner, f.links[0])

	r := e.Request("POST", "/api/v1/tags", map[string]any{"tags": []any{
		map[string]any{"label": " Alpha ", "archiveAsPDF": true},
		map[string]any{"label": "Delta", "archiveAsMonolith": false, "archiveAsScreenshot": nil},
	}}, f.owner.Token)
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	got := r.Response().([]any)
	alpha, delta := got[0].(map[string]any), got[1].(map[string]any)
	if alpha["name"] != "Alpha" || alpha["archiveAsPDF"] != true || alpha["_count"].(map[string]any)["links"] != float64(1) {
		t.Errorf("Alpha = %v", alpha)
	}
	if delta["archiveAsMonolith"] != false || delta["archiveAsScreenshot"] != nil || delta["ownerId"] != float64(f.owner.ID) {
		t.Errorf("Delta = %v", delta)
	}

	// Left-out settings stay, null clears them.
	r = e.Request("POST", "/api/v1/tags", map[string]any{"tags": []any{map[string]any{"label": "Alpha"}}}, f.owner.Token)
	if r.Response().([]any)[0].(map[string]any)["archiveAsPDF"] != true {
		t.Errorf("kept: %s", r.Body)
	}
	r = e.Request("POST", "/api/v1/tags", map[string]any{"tags": []any{map[string]any{"label": "Alpha", "archiveAsPDF": nil}}}, f.owner.Token)
	if r.Response().([]any)[0].(map[string]any)["archiveAsPDF"] != nil {
		t.Errorf("cleared: %s", r.Body)
	}

	for body, want := range map[string]string{
		`{}`:                     "Error: Invalid input: expected array, received undefined [tags]",
		`{bad`:                   "Invalid JSON",
		`{"tags":[{"label":1}]}`: "Error: Invalid input: expected string, received number [tags, 0, label]",
	} {
		if r := e.Request("POST", "/api/v1/tags", body, f.owner.Token); r.Code != 400 || r.Response() != want {
			t.Errorf("%s: %d %s", body, r.Code, r.Body)
		}
	}

	e.Deps.Config.Public.Demo = true
	if r := e.Request("POST", "/api/v1/tags", `{"tags":[]}`, f.owner.Token); r.Code != 400 || r.Response() != "This action is disabled because this is a read-only demo of LinkVault." {
		t.Errorf("demo: %d %s", r.Code, r.Body)
	}
}

func TestGetTag(t *testing.T) {
	f := newFixture(t)
	e := f.e
	shared := f.tag("shared", f.owner, f.links[0])
	ro := f.tag("ro", f.owner, f.links[2])
	lonely := f.tag("lonely", f.owner)

	for _, c := range []struct {
		user apitest.User
		path string
		code int
		want any
	}{
		{f.owner, fmt.Sprint(lonely), 200, nil},
		{f.member, fmt.Sprint(shared), 200, nil},
		{f.member, fmt.Sprint(ro), 200, nil},
		{f.member, fmt.Sprint(lonely), 404, "Tag not found."},
		{f.x, fmt.Sprint(shared), 404, "Tag not found."},
		{f.owner, "abc", 400, "Please choose a valid name for the tag."},
		{f.owner, "0", 400, "Please choose a valid name for the tag."},
		{f.owner, "3000000000", 500, "Internal Server Error"},
	} {
		r := e.Request("GET", "/api/v1/tags/"+c.path, nil, c.user.Token)
		if r.Code != c.code || (c.want != nil && r.Response() != c.want) {
			t.Errorf("GET %s as %s: %d %s", c.path, c.user.Username, r.Code, r.Body)
		}
	}
	r := e.Request("GET", fmt.Sprint("/api/v1/tags/", shared), nil, f.member.Token)
	if tag := r.Response().(map[string]any); tag["name"] != "shared" || tag["_count"].(map[string]any)["links"] != float64(1) {
		t.Errorf("tag = %v", tag)
	}
	if r := e.Request("GET", "/api/v1/tags/merge", nil, f.owner.Token); r.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET merge: %d", r.Code)
	}
}

func TestUpdateTag(t *testing.T) {
	f := newFixture(t)
	e := f.e
	alpha := f.tag("Alpha", f.owner, f.links[0], f.links[1])
	f.tag("Gamma", f.owner)
	theirs := f.tag("bee", f.member)

	path := fmt.Sprint("/api/v1/tags/", alpha)
	for _, c := range []struct {
		path string
		body any
		code int
		want string
	}{
		{path, map[string]any{"name": "Gamma"}, 400, "Tag names should be unique."},
		{fmt.Sprint("/api/v1/tags/", theirs), map[string]any{"name": "zzz"}, 401, "Permission denied."},
		{"/api/v1/tags/2147483000", map[string]any{"name": "zzz"}, 401, "Permission denied."},
		{path, map[string]any{"name": 5}, 400, "Error: Invalid input: expected string, received number [name]"},
		{"/api/v1/tags/0", map[string]any{"name": "q"}, 400, "Please choose a valid name for the tag."},
	} {
		if r := e.Request("PUT", c.path, c.body, f.owner.Token); r.Code != c.code || r.Response() != c.want {
			t.Errorf("PUT %s %v: %d %s", c.path, c.body, r.Code, r.Body)
		}
	}
	eq(t, "untouched links", f.indexVersions(), []any{1, 1, 1})

	r := e.Request("PUT", path, map[string]any{"name": " Renamed "}, f.owner.Token)
	if tag := r.Response().(map[string]any); r.Code != 200 || tag["name"] != "Renamed" || tag["_count"].(map[string]any)["links"] != float64(2) {
		t.Errorf("rename: %d %s", r.Code, r.Body)
	}
	eq(t, "reindexed links", f.indexVersions(), []any{nil, nil, 1})
}

func TestDeleteTag(t *testing.T) {
	f := newFixture(t)
	e := f.e
	alpha := f.tag("Alpha", f.owner, f.links[0])
	theirs := f.tag("bee", f.member, f.links[1])

	if r := e.Request("DELETE", fmt.Sprint("/api/v1/tags/", theirs), nil, f.owner.Token); r.Code != 401 || r.Response() != "Permission denied." {
		t.Errorf("others' tag: %d %s", r.Code, r.Body)
	}
	r := e.Request("DELETE", fmt.Sprint("/api/v1/tags/", alpha), nil, f.owner.Token)
	tag, _ := r.Response().(map[string]any)
	if r.Code != 200 || tag["name"] != "Alpha" {
		t.Errorf("delete: %d %s", r.Code, r.Body)
	}
	if _, has := tag["_count"]; has {
		t.Errorf("deleted tag has _count: %v", tag)
	}
	eq(t, "reindexed links", f.indexVersions(), []any{nil, 1, 1})
	if r := e.Request("DELETE", fmt.Sprint("/api/v1/tags/", alpha), nil, f.owner.Token); r.Code != 401 {
		t.Errorf("again: %d", r.Code)
	}
}

func TestBulkDeleteTags(t *testing.T) {
	f := newFixture(t)
	e := f.e
	a := f.tag("a", f.owner)
	f.tag("b", f.owner, f.links[0])
	theirs := f.tag("bee", f.member, f.links[1])

	for body, want := range map[string]string{
		`{"tagIds":[]}`: "Error: Too small: expected array to have >=1 items [tagIds]",
		`{}`:            "Error: Invalid input: expected array, received undefined [tagIds]",
		``:              "Error: Invalid input: expected object, received string []",
	} {
		header := http.Header{}
		if body == `` {
			// A bare DELETE: no body, no JSON content type.
			header.Set("Content-Type", "text/plain")
		}
		r := e.Request("DELETE", "/api/v1/tags", body, f.owner.Token, header)
		if r.Code != 400 || r.Response() != want {
			t.Errorf("%q: %d %s", body, r.Code, r.Body)
		}
	}

	// Only the user's tags go, but every link with any of their tags is
	// indexed again.
	r := e.Request("DELETE", "/api/v1/tags", map[string]any{"tagIds": []int{a, theirs}}, f.owner.Token)
	if r.Code != 200 || r.Response() != float64(1) {
		t.Errorf("delete: %d %s", r.Code, r.Body)
	}
	eq(t, "reindexed links", f.indexVersions(), []any{nil, 1, 1})
	if r := e.Request("DELETE", "/api/v1/tags", `{"tagIds":[3000000000]}`, f.owner.Token); r.Code != 500 {
		t.Errorf("out of range: %d", r.Code)
	}
}

func TestMergeTags(t *testing.T) {
	f := newFixture(t)
	e := f.e
	a := f.tag("a", f.owner, f.links[0])
	b := f.tag("b", f.owner, f.links[0], f.links[1])
	theirs := f.tag("bee", f.member, f.links[2])

	for body, want := range map[string]string{
		`{"newTagName":"m","tagIds":[]}`:    "Error: Too small: expected array to have >=1 items [tagIds]",
		`{"tagIds":[1]}`:                    "Error: Invalid input: expected string, received undefined [newTagName]",
		`{"newTagName":"m","tagIds":["a"]}`: "Error: Invalid input: expected number, received string [tagIds, 0]",
	} {
		if r := e.Request("PUT", "/api/v1/tags/merge", body, f.owner.Token); r.Code != 400 || r.Response() != want {
			t.Errorf("%s: %d %s", body, r.Code, r.Body)
		}
	}

	r := e.Request("PUT", "/api/v1/tags/merge", map[string]any{"newTagName": " Merged ", "tagIds": []int{a, b, theirs}}, f.owner.Token)
	tag, _ := r.Response().(map[string]any)
	if r.Code != 200 || tag["name"] != "Merged" || tag["ownerId"] != float64(f.owner.ID) {
		t.Fatalf("merge: %d %s", r.Code, r.Body)
	}
	if _, has := tag["_count"]; has {
		t.Errorf("merged tag has _count: %v", tag)
	}
	eq(t, "reindexed links", f.indexVersions(), []any{nil, nil, 1})
	got := e.Request("GET", fmt.Sprintf("/api/v1/tags/%v", tag["id"]), nil, f.owner.Token).Response().(map[string]any)
	if got["_count"].(map[string]any)["links"] != float64(2) {
		t.Errorf("merged tag = %v", got)
	}
	if r := e.Request("GET", fmt.Sprint("/api/v1/tags/", theirs), nil, f.member.Token); r.Code != 200 {
		t.Errorf("others' tag was merged: %d", r.Code)
	}

	// A name clash rolls the whole merge back.
	c := f.tag("c", f.owner, f.links[1])
	if r := e.Request("PUT", "/api/v1/tags/merge", map[string]any{"newTagName": "Merged", "tagIds": []int{c}}, f.owner.Token); r.Code != 500 {
		t.Errorf("clash: %d %s", r.Code, r.Body)
	}
	if r := e.Request("GET", fmt.Sprint("/api/v1/tags/", c), nil, f.owner.Token); r.Code != 200 {
		t.Errorf("rolled back tag: %d", r.Code)
	}

	e.Deps.Config.Public.Demo = true
	if r := e.Request("PUT", "/api/v1/tags/merge", `{}`, f.owner.Token); r.Code != 400 || r.Response() != "This action is disabled because this is a read-only demo of LinkVault." {
		t.Errorf("demo: %d %s", r.Code, r.Body)
	}
}
