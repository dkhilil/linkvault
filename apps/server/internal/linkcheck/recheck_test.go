package linkcheck

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/migration"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
)

func TestRecheck(t *testing.T) {
	e := apitest.New(t)
	dir := t.TempDir()
	e.Deps.Storage = storage.Local{Root: dir}
	ctx := context.Background()
	id := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := e.Deps.Pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/alive") {
			w.Write([]byte("page"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c := checker(strings.TrimPrefix(srv.URL, "http://"), resolver{})

	owner := e.User("recheck")
	other := e.User("recheck-other")
	reading := id(`INSERT INTO "Collection" (name, "ownerId", "createdById", "updatedAt") VALUES ('Reading & notes', $1, $1, now()) RETURNING id`, owner.ID)
	theirs := id(`INSERT INTO "Collection" (name, "ownerId", "createdById", "updatedAt") VALUES ('Theirs', $1, $1, now()) RETURNING id`, other.ID)
	// link adds an imported link, preserved without a reader view unless
	// readable says otherwise.
	link := func(collection int, url, saved, readable string) int {
		return id(`INSERT INTO "Link" (name, url, description, "collectionId", "collectionOrder", "createdById", "importDate", readable, image, pdf,
			monolith, preview, "lastPreserved", "updatedAt")
			VALUES ($2, $2, 'Note', $1, 0, (SELECT "ownerId" FROM "Collection" WHERE id = $1), $3::timestamptz, $4,
				'unavailable', 'unavailable', 'unavailable', 'unavailable', now(), now()) RETURNING id`,
			collection, url, saved, readable)
	}
	alive := link(reading, "http://a.example.com/alive", "2021-03-01T00:00:00Z", "unavailable")
	dead := link(reading, "http://d.example.com/missing", "2022-05-06T07:08:09Z", "unavailable")
	old := link(reading, "http://o.example.com/missing", "2019-12-31T23:59:59Z", "unavailable")
	readable := link(reading, "http://r.example.com/missing", "2023-01-01T00:00:00Z", "archives/1/1_readability.json")
	other_ := link(theirs, "http://t.example.com/missing", "2023-01-01T00:00:00Z", "unavailable")
	tag := id(`INSERT INTO "Tag" (name, "ownerId", "updatedAt") VALUES ('go', $1, now()) RETURNING id`, owner.ID)
	e.Exec(`INSERT INTO "_LinkToTag" ("A", "B") VALUES ($1, $2)`, dead, tag)
	file := filepath.Join(dir, "archives", "preview", itoa(reading), itoa(dead)+".jpeg")
	os.MkdirAll(filepath.Dir(file), 0o755)
	os.WriteFile(file, []byte("x"), 0o644)

	var deleted, report bytes.Buffer
	opts := Options{Since: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), UserID: owner.ID, Concurrency: 2,
		Deleted: &deleted, Report: &report, Log: &bytes.Buffer{}}

	// Before leaves out the links saved since that day: of the three links
	// without a reader view, only the one from 2019 is checked.
	early := Options{Since: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), Before: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		UserID: owner.ID, Concurrency: 2, DryRun: true, Report: &report, Log: &bytes.Buffer{}}
	s, err := Recheck(ctx, e.Deps.Pool, e.Deps.Storage, c, early)
	if err != nil {
		t.Fatal(err)
	}
	if s.Checked != 1 || !strings.Contains(report.String(), "http://o.example.com/missing") {
		t.Fatalf("before 2020: %+v\n%s", s, report.String())
	}
	report.Reset()

	// A dry run changes nothing.
	opts.DryRun = true
	s, err = Recheck(ctx, e.Deps.Pool, e.Deps.Storage, c, opts)
	if err != nil {
		t.Fatal(err)
	}
	if s.Checked != 2 || s.Alive != 1 || s.Dead != 1 || s.Deleted != 0 || s.Queued != 0 || deleted.Len() != 0 {
		t.Fatalf("dry run: %+v, %d bytes written", s, deleted.Len())
	}

	opts.DryRun = false
	report.Reset()
	s, err = Recheck(ctx, e.Deps.Pool, e.Deps.Storage, c, opts)
	if err != nil {
		t.Fatal(err)
	}
	if s.Checked != 2 || s.Deleted != 1 || s.Queued != 1 {
		t.Fatalf("summary %+v", s)
	}
	if !strings.Contains(report.String(), itoa(dead)+"\tdead\tHTTP 404\thttp://d.example.com/missing\n") {
		t.Errorf("report %q", report.String())
	}

	var n int
	e.Deps.Pool.QueryRow(ctx, `SELECT count(*) FROM "Link" WHERE id = $1`, dead).Scan(&n)
	if n != 0 {
		t.Error("the dead link is still there")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("the dead link's file is still there: %v", err)
	}
	// The live link waits for a reader view and nothing else.
	var readableCol, image *string
	var lastPreserved *time.Time
	e.Deps.Pool.QueryRow(ctx, `SELECT readable, image, "lastPreserved" FROM "Link" WHERE id = $1`, alive).Scan(&readableCol, &image, &lastPreserved)
	if readableCol != nil || lastPreserved != nil || image == nil || *image != "unavailable" {
		t.Errorf("live link: readable %v, image %v, lastPreserved %v", readableCol, image, lastPreserved)
	}
	// Older links, links with a reader view and other users' links are not
	// touched.
	for _, l := range []int{old, readable, other_} {
		var preserved bool
		e.Deps.Pool.QueryRow(ctx, `SELECT "lastPreserved" IS NOT NULL FROM "Link" WHERE id = $1`, l).Scan(&preserved)
		if !preserved {
			t.Errorf("link %d was changed", l)
		}
	}

	// The deleted links import back with their collection, tags, note and
	// date.
	(&migration.Handler{Deps: e.Deps, Settings: migration.Settings{MaxLinksPerUser: 30000}}).Register(e.Mux)
	importer := e.User("recheck-import")
	r := e.Request("POST", "/api/v1/migration", map[string]any{"format": 1, "data": deleted.String()}, importer.Token)
	if r.Code != http.StatusOK {
		t.Fatalf("import: %d %v", r.Code, r.JSON())
	}
	var collection, description, tags string
	var saved time.Time
	err = e.Deps.Pool.QueryRow(ctx, `SELECT c.name, l.description, l."importDate",
		(SELECT string_agg(t.name, ',') FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B" WHERE lt."A" = l.id)
		FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId"
		WHERE c."ownerId" = $1 AND l.url = 'http://d.example.com/missing'`, importer.ID).Scan(&collection, &description, &saved, &tags)
	if err != nil {
		t.Fatalf("imported link: %v\n%s", err, deleted.String())
	}
	if collection != "Reading & notes" || description != "Note" || tags != "go" || !saved.Equal(time.Date(2022, 5, 6, 7, 8, 9, 0, time.UTC)) {
		t.Errorf("imported %q %q %q %v", collection, description, tags, saved)
	}
}

var itoa = strconv.Itoa
