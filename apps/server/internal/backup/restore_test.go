package backup

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// A backup restored into the emptied account brings back the collections
// (nested), links, tags, pins and preserved files, under new ids.
func TestRestoreRoundTrip(t *testing.T) {
	e := setup(t, 14)
	user := e.User("backup-restore")
	ctx := context.Background()

	parent := e.collection(t, user.ID, "Research")
	child := e.collection(t, user.ID, "Papers")
	e.Exec(`UPDATE "Collection" SET "parentId" = $1, icon = 'book', "iconWeight" = 'bold', "isPublic" = true WHERE id = $2`, parent, child)
	e.Exec(`UPDATE "User" SET "collectionOrder" = $2 WHERE id = $1`, user.ID, []int{child, parent})
	preserved := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

	page := e.link(t, user.ID, parent, "https://example.com/page")
	e.Exec(`UPDATE "Link" SET "lastPreserved" = $2, color = '#ff0000', pdf = $3, image = $4, readable = $5, preview = $6 WHERE id = $1`,
		page, preserved, fmt.Sprintf("archives/%d/%d.pdf", parent, page), fmt.Sprintf("archives/%d/%d.png", parent, page),
		fmt.Sprintf("archives/%d/%d_readability.json", parent, page), fmt.Sprintf("archives/preview/%d/%d.jpeg", parent, page))
	pinned := e.link(t, user.ID, child, "https://example.com/pinned")
	e.Exec(`UPDATE "Link" SET "lastPreserved" = $2, pdf = 'unavailable', image = 'unavailable', readable = 'unavailable',
		monolith = 'unavailable', preview = 'unavailable' WHERE id = $1`, pinned, preserved)
	e.Exec(`INSERT INTO "_PinnedLinks" ("A", "B") VALUES ($1, $2)`, pinned, user.ID)
	e.link(t, user.ID, child, "https://example.com/pending")
	for _, tag := range []string{"science", "later"} {
		var id int
		if err := e.Deps.Pool.QueryRow(ctx, `INSERT INTO "Tag" (name, "ownerId", "updatedAt") VALUES ($1, $2, now()) RETURNING id`, tag, user.ID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		e.Exec(`INSERT INTO "_LinkToTag" ("A", "B") VALUES ($1, $2)`, page, id)
	}

	readable := `{"title":"Page","textContent":"quokkas restored from backup","content":"<p>quokkas</p>"}`
	files := map[string]string{
		fmt.Sprintf("archives/%d/%d.pdf", parent, page):              "%PDF page",
		fmt.Sprintf("archives/%d/%d.png", parent, page):              "PNG page",
		fmt.Sprintf("archives/%d/%d_readability.json", parent, page): readable,
		fmt.Sprintf("archives/preview/%d/%d.jpeg", parent, page):     "JPEG preview",
		fmt.Sprintf("uploads/avatar/%d.jpg", user.ID):                "JPEG avatar",
	}
	for p, content := range files {
		e.write(t, p, content)
	}
	e.Exec(`UPDATE "User" SET image = $2 WHERE id = $1`, user.ID, fmt.Sprintf("uploads/avatar/%d.jpg", user.ID))
	var thread int
	if err := e.Deps.Pool.QueryRow(ctx, `INSERT INTO "ChatThread" ("userId", title, "collectionId") VALUES ($1, 'Quokkas', $2) RETURNING id`,
		user.ID, parent).Scan(&thread); err != nil {
		t.Fatal(err)
	}
	e.Exec(`INSERT INTO "ChatMessage" ("threadId", role, content, sources) VALUES ($1, 'assistant', 'See [1].', $2::jsonb)`,
		thread, fmt.Sprintf(`[{"n":1,"linkId":%d,"name":"Page","url":"https://example.com/page","collectionId":%d,"collectionName":"Research"}]`, page, parent))
	e.connect(t, user)
	if run := e.backup(t, user.ID); run.Status != "success" {
		t.Fatalf("backup: %+v", run)
	}

	// The account loses everything.
	e.Exec(`DELETE FROM "ChatThread" WHERE "userId" = $1`, user.ID)
	e.Exec(`DELETE FROM "Collection" WHERE "ownerId" = $1`, user.ID)
	e.Exec(`DELETE FROM "Tag" WHERE "ownerId" = $1`, user.ID)
	e.Exec(`UPDATE "User" SET image = NULL, "collectionOrder" = '{}' WHERE id = $1`, user.ID)
	for p := range files {
		if err := e.Deps.Storage.Remove(ctx, p); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer
	if err := e.s.Restore(ctx, RestoreOptions{User: user.Username, Export: "latest", DryRun: true}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"2 collections, 3 links, 2 tags, 1 pinned links, 1 chats", "4 preserved files", "and an avatar", "Dry run"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dry run output lacks %q:\n%s", want, out.String())
		}
	}
	var collections int
	e.Deps.Pool.QueryRow(ctx, `SELECT count(*) FROM "Collection" WHERE "ownerId" = $1`, user.ID).Scan(&collections)
	if collections != 0 {
		t.Fatalf("the dry run made %d collections", collections)
	}

	out.Reset()
	if err := e.s.Restore(ctx, RestoreOptions{User: fmt.Sprint(user.ID), Export: "latest"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Restored 2 collections, 3 of 3 links, 4 preserved files and the avatar.") {
		t.Errorf("output:\n%s", out.String())
	}

	// Collections, nested and in the user's order.
	type collection struct {
		id         int
		name       string
		parent     *int
		icon       *string
		visibility bool
	}
	rows, _ := e.Deps.Pool.Query(ctx, `SELECT id, name, "parentId", icon, "isPublic" FROM "Collection" WHERE "ownerId" = $1 ORDER BY id`, user.ID)
	byName := map[string]collection{}
	for rows.Next() {
		var c collection
		if err := rows.Scan(&c.id, &c.name, &c.parent, &c.icon, &c.visibility); err != nil {
			t.Fatal(err)
		}
		byName[c.name] = c
	}
	newParent, newChild := byName["Research"], byName["Papers"]
	if newParent.id == 0 || newChild.parent == nil || *newChild.parent != newParent.id || newChild.icon == nil || *newChild.icon != "book" ||
		!newChild.visibility || newParent.parent != nil || newParent.id == parent {
		t.Errorf("collections %+v", byName)
	}
	var order []int
	var image *string
	e.Deps.Pool.QueryRow(ctx, `SELECT "collectionOrder", image FROM "User" WHERE id = $1`, user.ID).Scan(&order, &image)
	if !slices.Equal(order, []int{newChild.id, newParent.id}) {
		t.Errorf("collection order %v", order)
	}
	avatar := fmt.Sprintf("uploads/avatar/%d.jpg", user.ID)
	if image == nil || *image != avatar || e.read(t, avatar) != "JPEG avatar" {
		t.Errorf("avatar %v", image)
	}

	// Links with their tags, pins and files, at the new ids' paths.
	type link struct {
		id                                             int
		collectionID                                   int
		pdf, image, readable, monolith, preview, color *string
		text                                           *string
		lastPreserved                                  *time.Time
		tags                                           []string
		pinned, indexed                                bool
	}
	get := func(url string) link {
		var l link
		err := e.Deps.Pool.QueryRow(ctx, `SELECT l.id, l."collectionId", l.pdf, l.image, l.readable, l.monolith, l.preview, l.color,
			l."textContent", l."lastPreserved",
			coalesce((SELECT array_agg(t.name ORDER BY t.name) FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B" WHERE lt."A" = l.id), '{}'),
			EXISTS (SELECT 1 FROM "_PinnedLinks" p WHERE p."A" = l.id AND p."B" = $2),
			coalesce(l."searchVector" @@ to_tsquery('simple', 'quokkas'), false)
			FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId" WHERE c."ownerId" = $2 AND l.url = $1`, url, user.ID).
			Scan(&l.id, &l.collectionID, &l.pdf, &l.image, &l.readable, &l.monolith, &l.preview, &l.color, &l.text, &l.lastPreserved,
				&l.tags, &l.pinned, &l.indexed)
		if err != nil {
			t.Fatalf("%s: %v", url, err)
		}
		return l
	}
	str := func(s *string) string {
		if s == nil {
			return "<nil>"
		}
		return *s
	}

	p := get("https://example.com/page")
	wantFiles := map[string]string{
		fmt.Sprintf("archives/%d/%d.pdf", newParent.id, p.id):              "%PDF page",
		fmt.Sprintf("archives/%d/%d.png", newParent.id, p.id):              "PNG page",
		fmt.Sprintf("archives/%d/%d_readability.json", newParent.id, p.id): readable,
		fmt.Sprintf("archives/preview/%d/%d.jpeg", newParent.id, p.id):     "JPEG preview",
	}
	for path, content := range wantFiles {
		if got := e.read(t, path); got != content {
			t.Errorf("%s = %q, want %q", path, got, content)
		}
	}
	if p.collectionID != newParent.id || str(p.pdf) != fmt.Sprintf("archives/%d/%d.pdf", newParent.id, p.id) ||
		str(p.image) != fmt.Sprintf("archives/%d/%d.png", newParent.id, p.id) ||
		str(p.readable) != fmt.Sprintf("archives/%d/%d_readability.json", newParent.id, p.id) ||
		str(p.preview) != fmt.Sprintf("archives/preview/%d/%d.jpeg", newParent.id, p.id) ||
		str(p.monolith) != unavailable || str(p.color) != "#ff0000" || str(p.text) != "quokkas restored from backup" ||
		p.lastPreserved == nil || !p.lastPreserved.Equal(preserved) || !slices.Equal(p.tags, []string{"later", "science"}) ||
		p.pinned || !p.indexed {
		t.Errorf("page link %+v", p)
	}

	pin := get("https://example.com/pinned")
	if pin.collectionID != newChild.id || !pin.pinned || str(pin.pdf) != unavailable || str(pin.preview) != unavailable || len(pin.tags) != 0 {
		t.Errorf("pinned link %+v", pin)
	}
	// Never preserved: left for the worker to preserve.
	pend := get("https://example.com/pending")
	if pend.lastPreserved != nil || pend.pdf != nil || pend.preview != nil {
		t.Errorf("pending link %+v", pend)
	}

	// The chat, pointing at the new collection and link.
	var title, sourceLink, sourceCollection string
	var chatCollection *int
	if err := e.Deps.Pool.QueryRow(ctx, `SELECT t.title, t."collectionId", m.sources->0->>'linkId', m.sources->0->>'collectionId'
		FROM "ChatThread" t JOIN "ChatMessage" m ON m."threadId" = t.id WHERE t."userId" = $1`, user.ID).
		Scan(&title, &chatCollection, &sourceLink, &sourceCollection); err != nil {
		t.Fatal(err)
	}
	if title != "Quokkas" || chatCollection == nil || *chatCollection != newParent.id ||
		sourceLink != fmt.Sprint(p.id) || sourceCollection != fmt.Sprint(newParent.id) {
		t.Errorf("chat %q in %v, source link %s in %s", title, chatCollection, sourceLink, sourceCollection)
	}

	// A second restore would double everything: refused.
	err := e.s.Restore(ctx, RestoreOptions{User: user.Username, Export: "latest"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "already has 3 links, 2 collections and 1 chats") {
		t.Errorf("restoring into a full account: %v", err)
	}
}

func TestRestoreRefusals(t *testing.T) {
	e := setup(t, 14)
	user := e.User("backup-restore-refusals")
	ctx := context.Background()
	if err := e.s.Restore(ctx, RestoreOptions{User: user.Username}, io.Discard); err == nil || !strings.Contains(err.Error(), "hasn't connected Google Drive") {
		t.Errorf("not connected: %v", err)
	}
	if err := e.s.Restore(ctx, RestoreOptions{User: "gotest-nobody-at-all"}, io.Discard); err == nil || !strings.Contains(err.Error(), `no user "gotest-nobody-at-all"`) {
		t.Errorf("no such user: %v", err)
	}
	e.connect(t, user)
	if err := e.s.Restore(ctx, RestoreOptions{User: user.Username}, io.Discard); err == nil || !strings.Contains(err.Error(), "no backup files") {
		t.Errorf("nothing backed up: %v", err)
	}
	run := e.backup(t, user.ID)
	if err := e.s.Restore(ctx, RestoreOptions{User: user.Username, Export: "linkvault-backup-1999.json"}, io.Discard); err == nil ||
		!strings.Contains(err.Error(), *run.ExportName) {
		t.Errorf("unknown backup file: %v", err)
	}
	if err := e.s.Restore(ctx, RestoreOptions{User: user.Username, Export: *run.ExportName}, io.Discard); err != nil {
		t.Errorf("by name: %v", err)
	}
	e.fake.RevokeAll()
	e.Exec(`DELETE FROM "Collection" WHERE "ownerId" = $1`, user.ID)
	if err := e.s.Restore(ctx, RestoreOptions{User: user.Username}, io.Discard); err == nil || !strings.Contains(err.Error(), "connect Google Drive again") {
		t.Errorf("revoked: %v", err)
	}
}

func (e *testEnv) read(t *testing.T, path string) string {
	t.Helper()
	f, err := e.Deps.Storage.Read(context.Background(), path)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	defer f.Close()
	data, _ := io.ReadAll(f)
	return string(data)
}
