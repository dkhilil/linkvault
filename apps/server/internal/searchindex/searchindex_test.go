package searchindex

import (
	"os"
	"regexp"
	"strconv"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
)

// The worker and this package must agree on the version, or each would keep
// re-indexing what the other wrote.
func TestVersionMatchesTheWorker(t *testing.T) {
	src, err := os.ReadFile("../../../../packages/lib/constants.ts")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`export const SEARCH_INDEX_VERSION = (\d+);`).FindSubmatch(src)
	if m == nil {
		t.Fatal("no SEARCH_INDEX_VERSION in packages/lib/constants.ts")
	}
	if n, _ := strconv.Atoi(string(m[1])); n != Version {
		t.Fatalf("SEARCH_INDEX_VERSION is %d, Version is %d", n, Version)
	}
}

func TestRefresh(t *testing.T) {
	e := apitest.New(t)
	ctx := t.Context()
	u := e.User("index")

	var collectionID, linkID int
	if err := e.Deps.Pool.QueryRow(ctx, `INSERT INTO "Collection" (name, "ownerId", "updatedAt") VALUES ('Reading List', $1, now()) RETURNING id`, u.ID).Scan(&collectionID); err != nil {
		t.Fatal(err)
	}
	if err := e.Deps.Pool.QueryRow(ctx, `INSERT INTO "Link" (name, url, "collectionId", "collectionOrder", "updatedAt")
		VALUES ('Café Guide', 'https://en.wikipedia.org/wiki/Bookmark', $1, 1, now()) RETURNING id`, collectionID).Scan(&linkID); err != nil {
		t.Fatal(err)
	}

	if err := Refresh(ctx, e.Deps.Pool, []int{linkID}); err != nil {
		t.Fatal(err)
	}
	// Accents are dropped, URLs split into words, the collection name is in.
	for _, q := range []string{"cafe", "wikipedia", "bookm:*", "reading & list"} {
		var found bool
		var version int
		if err := e.Deps.Pool.QueryRow(ctx, `SELECT "searchVector" @@ to_tsquery('simple', $2), "indexVersion" FROM "Link" WHERE id = $1`, linkID, q).Scan(&found, &version); err != nil {
			t.Fatal(err)
		}
		if !found || version != Version {
			t.Errorf("%q: found %v, version %d", q, found, version)
		}
	}
	if err := Refresh(ctx, e.Deps.Pool, nil); err != nil {
		t.Fatal(err)
	}
}
