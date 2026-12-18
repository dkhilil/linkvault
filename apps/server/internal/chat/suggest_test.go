package chat

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// library is a user with filed links to vote on where a new one goes:
// cooking pages tagged recipes, programming pages tagged golang.
type library struct {
	user                         int
	token                        string
	unorganized, cooking, coding int
	recipes, golang              int
}

func (e env) library(label string) library {
	u := e.User(label)
	lib := library{user: u.ID, token: u.Token}
	lib.unorganized = e.collection(u.ID, "Unorganized")
	lib.cooking = e.collection(u.ID, "Cooking")
	lib.coding = e.collection(u.ID, "Programming")
	lib.recipes = e.tag(u.ID, "recipes")
	lib.golang = e.tag(u.ID, "golang")
	for i, text := range []string{
		"Pasta with tomato sauce, garlic and basil. Boil the pasta, simmer the tomato sauce.",
		"Tomato soup recipe: roast tomatoes and garlic, blend with basil.",
		"Fresh pasta dough: flour and eggs, knead, rest, roll the pasta thin.",
	} {
		e.tagLink(e.link(lib.cooking, fmt.Sprintf("Cooking %s %d", label, i), text), lib.recipes)
	}
	for i, text := range []string{
		"Go error handling: wrap errors with fmt.Errorf and check them with errors.Is.",
		"Go generics: type parameters, constraints and generic functions in Go.",
		"Go concurrency: goroutines, channels and the select statement.",
	} {
		e.tagLink(e.link(lib.coding, fmt.Sprintf("Programming %s %d", label, i), text), lib.golang)
	}
	return lib
}

func (e env) tag(owner int, name string) int {
	return e.id(`INSERT INTO "Tag" (name, "ownerId", "updatedAt") VALUES ($1, $2, now()) RETURNING id`, name, owner)
}

func (e env) tagLink(link, tag int) {
	e.Exec(`INSERT INTO "_LinkToTag" ("A", "B") VALUES ($1, $2)`, link, tag)
}

var listed = regexp.MustCompile(`(?m)^(\d+): (.+)$`)

// pickByName answers with the collection listed under name, the tags given
// and sure, for prompts about a page whose title contains about; others get
// nothing.
func pickByName(about, name string, tags ...string) func(string) string {
	return func(prompt string) string {
		if !strings.Contains(prompt, about) {
			return `{"collection": 0}`
		}
		id := "0"
		for _, m := range listed.FindAllStringSubmatch(prompt, -1) {
			if m[2] == name {
				id = m[1]
			}
		}
		quoted := make([]string, len(tags))
		for i, t := range tags {
			quoted[i] = `"` + t + `"`
		}
		return `{"collection": ` + id + `, "alternatives": [], "tags": [` + strings.Join(quoted, ",") + `], "sure": true}`
	}
}

// fileAll indexes, then makes suggestions until none are left.
func (e env) fileAll(f *Filer) {
	e.T.Helper()
	e.indexAll()
	batches := 2*e.id(`SELECT count(*) FROM "Link"`)/fileTake + 50
	for range batches {
		n, err := f.fileBatch(context.Background())
		if err != nil {
			e.T.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
	e.T.Fatal("suggesting doesn't finish")
}

func (e env) filer() *Filer {
	return &Filer{Pool: e.Deps.Pool, Provider: e.fake.provider(), Storage: e.Deps.Storage, Move: true, Now: time.Now}
}

func (e env) where(link int) (collection int, tags []int) {
	e.T.Helper()
	collection = e.id(`SELECT "collectionId" FROM "Link" WHERE id = $1`, link)
	rows, err := e.Deps.Pool.Query(context.Background(), `SELECT "B" FROM "_LinkToTag" WHERE "A" = $1 ORDER BY "B"`, link)
	if err != nil {
		e.T.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		rows.Scan(&id)
		tags = append(tags, id)
	}
	return collection, tags
}

func (e env) status(link int) string {
	e.T.Helper()
	var s string
	if err := e.Deps.Pool.QueryRow(context.Background(), `SELECT status FROM "LinkSuggestion" WHERE "linkId" = $1`, link).Scan(&s); err != nil {
		return ""
	}
	return s
}

func TestFilerFilesAClearLink(t *testing.T) {
	e := newEnv(t)
	lib := e.library("file-clear")
	e.fake.pick = pickByName("Weeknight lasagna", "Cooking", "recipes", "golang", "no-such-tag")
	link := e.link(lib.unorganized, "Weeknight lasagna", "Lasagna: layer pasta sheets with tomato sauce, garlic and basil.")

	e.fileAll(e.filer())

	collection, tags := e.where(link)
	if collection != lib.cooking {
		t.Fatalf("filed into %d, want Cooking %d", collection, lib.cooking)
	}
	// golang fits per the model, but no near link has it; no-such-tag
	// isn't the user's.
	if !slices.Equal(tags, []int{lib.recipes}) {
		t.Errorf("tags %v, want only recipes %d", tags, lib.recipes)
	}
	if n := e.id(`SELECT count(*) FROM "Tag" WHERE name = 'no-such-tag'`); n != 0 {
		t.Errorf("a tag was made up")
	}

	r := e.Request("GET", fmt.Sprintf("/api/v1/links/%d/suggestion", link), nil, lib.token)
	got := r.Response().(map[string]any)
	if got["status"] != "filed" || got["filedFrom"].(map[string]any)["id"] != float64(lib.unorganized) {
		t.Fatalf("suggestion %s", r.Body)
	}
	if added := got["addedTags"].([]any); len(added) != 1 || added[0].(map[string]any)["name"] != "recipes" {
		t.Errorf("added tags %v", added)
	}

	r = e.Request("GET", "/api/v1/autofile/recent", nil, lib.token)
	recent := r.Response().([]any)
	if len(recent) != 1 || recent[0].(map[string]any)["id"] != float64(link) ||
		recent[0].(map[string]any)["collection"].(map[string]any)["path"] != "Cooking" {
		t.Fatalf("recent %s", r.Body)
	}

	if r := e.Request("POST", fmt.Sprintf("/api/v1/links/%d/suggestion/undo", link), nil, lib.token); r.Code != http.StatusOK {
		t.Fatalf("undo: %d %s", r.Code, r.Body)
	}
	collection, tags = e.where(link)
	if collection != lib.unorganized || len(tags) != 0 {
		t.Errorf("after undo: collection %d, tags %v", collection, tags)
	}
	if s := e.status(link); s != "undone" {
		t.Errorf("status %q", s)
	}
	if r := e.Request("POST", fmt.Sprintf("/api/v1/links/%d/suggestion/undo", link), nil, lib.token); r.Code != http.StatusConflict {
		t.Errorf("second undo: %d", r.Code)
	}
	if r := e.Request("GET", "/api/v1/autofile/recent", nil, lib.token); len(r.Response().([]any)) != 0 {
		t.Errorf("undone link still listed: %s", r.Body)
	}

	// It's never filed again.
	e.fileAll(e.filer())
	if collection, _ := e.where(link); collection != lib.unorganized {
		t.Errorf("filed again into %d", collection)
	}
}

func TestFilerOnlySuggests(t *testing.T) {
	e := newEnv(t)
	lib := e.library("file-unclear")
	e.fake.pick = func(prompt string) string {
		switch {
		case strings.Contains(prompt, "Old lasagna"), strings.Contains(prompt, "Imported lasagna"):
			return pickByName("lasagna", "Cooking")(prompt)
		case strings.Contains(prompt, "Tomato garden"):
			// The model is sure of a collection only one near link is in.
			return pickByName("Tomato garden", "Gardening")(prompt)
		case strings.Contains(prompt, "Garbled"):
			return "I'd say Cooking."
		}
		return `{"collection": 0}`
	}
	gardening := e.collection(lib.user, "Gardening")
	e.link(gardening, "Growing tomatoes", "Grow tomatoes in your garden with basil next to them.")
	unclear := e.link(lib.unorganized, "Tomato garden", "Tomato sauce from your garden: basil, garlic, pasta.")
	old := e.link(lib.unorganized, "Old lasagna", "Lasagna: pasta sheets with tomato sauce, garlic and basil.")
	e.Exec(`UPDATE "Link" SET "createdAt" = now() - interval '2 days' WHERE id = $1`, old)
	imported := e.link(lib.unorganized, "Imported lasagna", "Lasagna: pasta sheets with tomato sauce, garlic and basil.")
	e.Exec(`UPDATE "Link" SET "importDate" = now() WHERE id = $1`, imported)
	garbled := e.link(lib.unorganized, "Garbled", "Pasta with tomato sauce, garlic and basil.")

	e.fileAll(e.filer())

	for _, link := range []int{unclear, old, imported, garbled} {
		if collection, tags := e.where(link); collection != lib.unorganized || len(tags) != 0 {
			t.Errorf("link %d moved to %d with tags %v", link, collection, tags)
		}
		if s := e.status(link); s != "suggested" {
			t.Errorf("link %d: status %q", link, s)
		}
	}

	r := e.Request("GET", fmt.Sprintf("/api/v1/links/%d/suggestion", unclear), nil, lib.token)
	cols := r.Response().(map[string]any)["collections"].([]any)
	if len(cols) < 2 || cols[0].(map[string]any)["id"] != float64(gardening) || cols[1].(map[string]any)["id"] != float64(lib.cooking) {
		t.Fatalf("collections %s", r.Body)
	}
	// An unreadable answer leaves the neighbours' vote.
	r = e.Request("GET", fmt.Sprintf("/api/v1/links/%d/suggestion", garbled), nil, lib.token)
	if cols := r.Response().(map[string]any)["collections"].([]any); len(cols) == 0 || cols[0].(map[string]any)["id"] != float64(lib.cooking) {
		t.Errorf("garbled: %s", r.Body)
	}

	r = e.Request("POST", fmt.Sprintf("/api/v1/links/%d/suggestion/apply", unclear),
		map[string]any{"collectionId": lib.cooking, "tagIds": []int{lib.recipes}}, lib.token)
	if r.Code != http.StatusOK {
		t.Fatalf("apply: %d %s", r.Code, r.Body)
	}
	if collection, tags := e.where(unclear); collection != lib.cooking || !slices.Equal(tags, []int{lib.recipes}) {
		t.Errorf("applied: collection %d, tags %v", collection, tags)
	}
	if s := e.status(unclear); s != "applied" {
		t.Errorf("status %q", s)
	}

	// With filing off, even a clear new link waits.
	off := e.link(lib.unorganized, "Weeknight lasagna", "Lasagna: pasta sheets with tomato sauce, garlic and basil.")
	e.fake.pick = pickByName("Weeknight lasagna", "Cooking")
	f := e.filer()
	f.Move = false
	e.fileAll(f)
	if collection, _ := e.where(off); collection != lib.unorganized || e.status(off) != "suggested" {
		t.Errorf("filed with AUTO_FILE=false")
	}
}

func TestSuggestionPermissions(t *testing.T) {
	e := newEnv(t)
	lib := e.library("file-owner")
	other := e.library("file-other")
	link := e.link(lib.unorganized, "Weeknight lasagna", "Lasagna with pasta and tomato sauce.")
	e.fileAll(e.filer())

	if r := e.Request("GET", fmt.Sprintf("/api/v1/links/%d/suggestion", link), nil, other.token); r.Code != http.StatusUnauthorized {
		t.Errorf("someone else's link: %d", r.Code)
	}
	apply := func(body map[string]any) int {
		return e.Request("POST", fmt.Sprintf("/api/v1/links/%d/suggestion/apply", link), body, lib.token).Code
	}
	if code := apply(map[string]any{"collectionId": other.cooking}); code != http.StatusUnauthorized {
		t.Errorf("into someone else's collection: %d", code)
	}
	if code := apply(map[string]any{"collectionId": lib.cooking, "tagIds": []int{other.recipes}}); code != http.StatusBadRequest {
		t.Errorf("someone else's tag: %d", code)
	}
	if collection, tags := e.where(link); collection != lib.unorganized || len(tags) != 0 {
		t.Errorf("changed by a refused request: %d %v", collection, tags)
	}
	if r := e.Request("POST", fmt.Sprintf("/api/v1/links/%d/suggestion/undo", link), nil, lib.token); r.Code != http.StatusConflict {
		t.Errorf("undo of a link not filed: %d", r.Code)
	}
}

func TestSuggestPage(t *testing.T) {
	e := newEnv(t)
	lib := e.library("file-share")
	saved := e.link(lib.cooking, "Saved soup", "Soup.")
	e.Exec(`UPDATE "Link" SET url = 'https://www.example.org/soup' WHERE id = $1`, saved)
	e.indexAll()
	e.fake.pick = pickByName("Lasagna for a crowd", "Cooking", "recipes")

	suggestFor := func(body map[string]any) *map[string]any {
		r := e.Request("POST", "/api/v1/autofile/suggest", body, lib.token)
		if r.Code != http.StatusOK {
			t.Fatalf("suggest %v: %d %s", body, r.Code, r.Body)
		}
		got := r.Response().(map[string]any)
		return &got
	}
	// Android apps share "title address" as text.
	got := *suggestFor(map[string]any{"text": "Lasagna for a crowd: pasta with tomato sauce https://cooks.example.com/lasagna?x=1"})
	if got["url"] != "https://cooks.example.com/lasagna?x=1" || got["title"] != "Lasagna for a crowd: pasta with tomato sauce" {
		t.Errorf("url %v, title %v", got["url"], got["title"])
	}
	cols := got["collections"].([]any)
	if len(cols) == 0 || cols[0].(map[string]any)["id"] != float64(lib.cooking) || got["clear"] != true {
		t.Errorf("suggestion %v", got)
	}
	if tags := got["tags"].([]any); len(tags) != 1 || tags[0].(map[string]any)["sure"] != true {
		t.Errorf("tags %v", tags)
	}
	if got["saved"] != nil {
		t.Errorf("saved %v", got["saved"])
	}

	got = *suggestFor(map[string]any{"url": "https://example.org/soup/", "title": "Soup"})
	if s, _ := got["saved"].(map[string]any); s == nil || s["id"] != float64(saved) {
		t.Errorf("saved before: %v", got["saved"])
	}

	if r := e.Request("POST", "/api/v1/autofile/suggest", map[string]any{"text": "no address here"}, lib.token); r.Code != http.StatusBadRequest {
		t.Errorf("no address: %d", r.Code)
	}

	e.fake.setFail(true)
	if r := e.Request("POST", "/api/v1/autofile/suggest", map[string]any{"url": "https://example.com/x"}, lib.token); r.Code != http.StatusBadGateway {
		t.Errorf("provider down: %d", r.Code)
	}
}

func TestSuggestLink(t *testing.T) {
	e := newEnv(t)
	lib := e.library("file-edit")
	other := e.library("file-edit-other")
	// A recipe filed among programming links.
	link := e.link(lib.coding, "Misfiled lasagna", "Lasagna: layer pasta sheets with tomato sauce, garlic and basil.")
	e.indexAll()
	var prompt string
	e.fake.pick = func(p string) string {
		prompt = p
		return pickByName("Misfiled lasagna", "Cooking", "recipes")(p)
	}
	path := fmt.Sprintf("/api/v1/links/%d/suggest", link)

	r := e.Request("POST", path, nil, lib.token)
	if r.Code != http.StatusOK {
		t.Fatalf("suggest: %d %s", r.Code, r.Body)
	}
	got := r.Response().(map[string]any)
	if cols := got["collections"].([]any); len(cols) == 0 || cols[0].(map[string]any)["id"] != float64(lib.cooking) || got["clear"] != true {
		t.Errorf("suggestion %s", r.Body)
	}
	if tags := got["tags"].([]any); len(tags) != 1 || tags[0].(map[string]any)["id"] != float64(lib.recipes) {
		t.Errorf("tags %v", tags)
	}
	// Only a suggestion: the link stays, and none is stored.
	if collection, tags := e.where(link); collection != lib.coding || len(tags) != 0 {
		t.Errorf("link changed: collection %d, tags %v", collection, tags)
	}
	if s := e.status(link); s != "" {
		t.Errorf("stored %q", s)
	}

	// Collections come with titles of their links, never the link's own.
	if !strings.Contains(prompt, "   e.g. Cooking file-edit 2; Cooking file-edit 1; Cooking file-edit 0\n") {
		t.Errorf("no example titles for Cooking in\n%s", prompt)
	}
	for _, line := range strings.Split(prompt, "\n") {
		if strings.HasPrefix(line, "   e.g.") && strings.Contains(line, "Misfiled lasagna") {
			t.Errorf("the link itself is an example: %q", line)
		}
	}

	if r := e.Request("POST", path, nil, other.token); r.Code != http.StatusUnauthorized {
		t.Errorf("someone else's link: %d", r.Code)
	}
	e.fake.setFail(true)
	if r := e.Request("POST", path, nil, lib.token); r.Code != http.StatusBadGateway {
		t.Errorf("provider down: %d", r.Code)
	}
}

func TestFilerRetriesWhenTheProviderIsDown(t *testing.T) {
	e := newEnv(t)
	lib := e.library("file-down")
	link := e.link(lib.unorganized, "Weeknight lasagna", "Lasagna with pasta and tomato sauce.")
	e.indexAll()
	e.fake.setFail(true)
	if _, err := e.filer().fileBatch(context.Background()); err == nil {
		t.Fatal("no error with the provider down")
	}
	if s := e.status(link); s != "" {
		t.Fatalf("stored %q while the provider was down", s)
	}
	e.fake.setFail(false)
	e.fileAll(e.filer())
	if s := e.status(link); s != "suggested" {
		t.Errorf("status %q after the provider came back", s)
	}
}

func TestSuggestionsDisabled(t *testing.T) {
	e := newEnv(t)
	e.h.Provider = &Provider{}
	u := e.User("file-off")
	for _, path := range []string{"/api/v1/autofile/recent", "/api/v1/links/1/suggestion"} {
		if r := e.Request("GET", path, nil, u.Token); r.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, r.Code)
		}
	}
}
