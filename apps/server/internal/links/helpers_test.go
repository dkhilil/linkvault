package links

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
)

type env struct {
	*apitest.Env
	h   *Handler
	dir string // the storage folder
}

func newEnv(t *testing.T) env {
	t.Helper()
	e := apitest.New(t)
	dir := t.TempDir()
	e.Deps.Storage = storage.Local{Root: dir}
	h := &Handler{Deps: e.Deps, Fetch: &safefetch.Client{}, Settings: Settings{MaxLinksPerUser: 30000}}
	h.Register(e.Mux)
	return env{e, h, dir}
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

func (e env) share(userID, collectionID int, create, update, del bool) {
	e.Exec(`INSERT INTO "UsersAndCollections" ("userId", "collectionId", "canCreate", "canUpdate", "canDelete", "updatedAt")
		VALUES ($1, $2, $3, $4, $5, now())`, userID, collectionID, create, update, del)
}

// link adds a link with a URL of its own, ordered by order.
func (e env) link(collectionID int, name string, order float64) int {
	return e.id(`INSERT INTO "Link" (name, url, "collectionId", "collectionOrder", "updatedAt")
		VALUES ($1, 'https://example.com/' || $1, $2, $3, now()) RETURNING id`, name, collectionID, order)
}

func (e env) tag(ownerID int, name string, linkIDs ...int) int {
	id := e.id(`INSERT INTO "Tag" (name, "ownerId", "updatedAt") VALUES ($1, $2, now()) RETURNING id`, name, ownerID)
	for _, l := range linkIDs {
		e.Exec(`INSERT INTO "_LinkToTag" ("A", "B") VALUES ($1, $2)`, l, id)
	}
	return id
}

func (e env) pin(linkID, userID int) {
	e.Exec(`INSERT INTO "_PinnedLinks" ("A", "B") VALUES ($1, $2)`, linkID, userID)
}

// files writes a link's preserved files into the storage folder.
func (e env) files(collectionID, linkID int) {
	e.T.Helper()
	for _, f := range linkFiles(collectionID, linkID) {
		path := filepath.Join(e.dir, f)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			e.T.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			e.T.Fatal(err)
		}
	}
}

// stored lists which of a link's preserved files are in the storage folder.
func (e env) stored(collectionID, linkID int) []string {
	var found []string
	for _, f := range linkFiles(collectionID, linkID) {
		if _, err := os.Stat(filepath.Join(e.dir, f)); err == nil {
			found = append(found, f)
		}
	}
	return found
}

func linkFiles(collectionID, linkID int) []string {
	c, l := strconv.Itoa(collectionID), strconv.Itoa(linkID)
	return []string{"archives/" + c + "/" + l + ".pdf", "archives/" + c + "/" + l + ".png", "archives/preview/" + c + "/" + l + ".jpeg"}
}

func num(v any) int {
	f, _ := v.(float64)
	return int(f)
}

func ids(list any) []int {
	var out []int
	for _, item := range list.([]any) {
		out = append(out, num(item.(map[string]any)["id"]))
	}
	return out
}

func equal(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// column reads one column of a link.
func column[T any](e env, linkID int, name string) T {
	e.T.Helper()
	var v T
	if err := e.Deps.Pool.QueryRow(context.Background(), `SELECT `+name+` FROM "Link" WHERE id = $1`, linkID).Scan(&v); err != nil {
		e.T.Fatal(err)
	}
	return v
}

func (e env) linkCount(where string, args ...any) int {
	return e.id(`SELECT count(*)::int FROM "Link" WHERE `+where, args...)
}
