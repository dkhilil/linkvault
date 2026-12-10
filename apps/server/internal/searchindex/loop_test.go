package searchindex

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
)

// uniqueWords is count distinct words, none shared between seeds.
func uniqueWords(seed string, count int) string {
	words := make([]string, count)
	for i := range words {
		sum := md5.Sum([]byte(fmt.Sprint(seed, i)))
		words[i] = hex.EncodeToString(sum[:])
	}
	return strings.Join(words, " ")
}

type testLink struct {
	name, description, textContent string
	updatedAt                      time.Time
	indexVersion                   *int
}

// createLinks adds links to a "Reading" collection of a new user, one at a
// time so their ids follow the order given.
func createLinks(t *testing.T, e *apitest.Env, links ...testLink) []int {
	t.Helper()
	ctx := context.Background()
	u := e.User("indexing")
	var collectionID int
	if err := e.Deps.Pool.QueryRow(ctx, `INSERT INTO "Collection" (name, "ownerId", "createdById", "updatedAt") VALUES ('Reading', $1, $1, now()) RETURNING id`,
		u.ID).Scan(&collectionID); err != nil {
		t.Fatal(err)
	}
	ids := make([]int, len(links))
	for i, l := range links {
		if l.name == "" {
			l.name = "Example"
		}
		if l.updatedAt.IsZero() {
			l.updatedAt = time.Now()
		}
		if err := e.Deps.Pool.QueryRow(ctx, `INSERT INTO "Link" (name, url, description, "textContent", "collectionId", "createdById", "collectionOrder", "updatedAt", "indexVersion")
			VALUES ($1, 'https://example.com/page', $2, NULLIF($3, ''), $4, $5, 0, $6, $7) RETURNING id`,
			l.name, l.description, l.textContent, collectionID, u.ID, l.updatedAt, l.indexVersion).Scan(&ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	return ids
}

type indexState struct {
	version   *int
	hasVector bool
	matches   *bool
	updatedAt time.Time
}

func stateOf(t *testing.T, e *apitest.Env, id int, word string) indexState {
	t.Helper()
	var s indexState
	if err := e.Deps.Pool.QueryRow(context.Background(), `SELECT "indexVersion", "searchVector" IS NOT NULL,
		"searchVector" @@ to_tsquery('simple', $2), "updatedAt" FROM "Link" WHERE id = $1`, id, word).Scan(&s.version, &s.hasVector, &s.matches, &s.updatedAt); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s indexState) indexedMatching(match bool) bool {
	return s.version != nil && *s.version == Version && s.matches != nil && *s.matches == match
}

func TestIndexLinks(t *testing.T) {
	e := apitest.New(t)
	ctx := t.Context()

	t.Run("builds the search vector and marks the link with the current version", func(t *testing.T) {
		ids := createLinks(t, e, testLink{name: "Bookmark manager", textContent: "Self-hosted archive"})
		if err := indexLinks(ctx, e.Deps.Pool, ids); err != nil {
			t.Fatal(err)
		}
		for _, word := range []string{"bookmark", "example", "reading", "archive"} {
			if s := stateOf(t, e, ids[0], word); !s.indexedMatching(true) {
				t.Errorf("%s: %+v", word, s)
			}
		}
	})

	t.Run("leaves updatedAt alone", func(t *testing.T) {
		epoch := time.UnixMilli(0).UTC()
		ids := createLinks(t, e, testLink{updatedAt: epoch})
		if err := indexLinks(ctx, e.Deps.Pool, ids); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, ids[0], "example"); !s.updatedAt.Equal(epoch) || !s.indexedMatching(true) {
			t.Errorf("%+v", s)
		}
	})

	t.Run("indexes the rest of a batch and a link too large with its page text without that text", func(t *testing.T) {
		ids := createLinks(t, e,
			testLink{name: "Small", textContent: "smalltext"},
			// Fits on its own, but not together with the page text.
			testLink{name: "Large", description: uniqueWords("description", 27000), textContent: "largetext " + uniqueWords("text", 7000)},
		)
		if err := indexLinks(ctx, e.Deps.Pool, ids); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, ids[0], "smalltext"); !s.indexedMatching(true) {
			t.Errorf("small: %+v", s)
		}
		if s := stateOf(t, e, ids[1], "large"); !s.indexedMatching(true) {
			t.Errorf("large: %+v", s)
		}
		if s := stateOf(t, e, ids[1], "largetext"); !s.indexedMatching(false) {
			t.Errorf("large with its text: %+v", s)
		}
	})

	t.Run("marks a link whose vector can't be built as indexed without one, so it doesn't hold up later batches", func(t *testing.T) {
		ids := createLinks(t, e, testLink{name: "Small"}, testLink{name: "Huge", description: uniqueWords("description", 32000)})
		if err := indexLinks(ctx, e.Deps.Pool, []int{ids[1], ids[0]}); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, ids[1], "huge"); s.version == nil || *s.version != Version || s.hasVector {
			t.Errorf("huge: %+v", s)
		}
		if s := stateOf(t, e, ids[0], "small"); !s.indexedMatching(true) {
			t.Errorf("small: %+v", s)
		}
	})

	t.Run("picks up links never indexed or indexed with an older version", func(t *testing.T) {
		older, current := Version-1, Version
		ids := createLinks(t, e, testLink{}, testLink{indexVersion: &older}, testLink{indexVersion: &current})
		rows, err := e.Deps.Pool.Query(ctx, `SELECT id FROM "Link" WHERE id = ANY($1) AND `+notIndexed+` ORDER BY id`, ids)
		if err != nil {
			t.Fatal(err)
		}
		pending, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(pending, ids[:2]) {
			t.Errorf("pending %v, want %v", pending, ids[:2])
		}
	})
}

// A connection failure isn't taken for the database refusing a link: the
// batch fails instead of marking links indexed without a vector.
func TestIndexLinksConnectionLost(t *testing.T) {
	e := apitest.New(t)
	ids := createLinks(t, e, testLink{name: "Kept"})
	conn, err := pgx.ConnectConfig(t.Context(), e.Deps.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	conn.Close(t.Context())

	if err := indexLinks(t.Context(), conn, ids); err == nil || rejected(err) {
		t.Fatalf("error %v", err)
	}
	if s := stateOf(t, e, ids[0], "kept"); s.version != nil || s.hasVector {
		t.Errorf("%+v", s)
	}
}

func TestLoadSettings(t *testing.T) {
	for _, c := range []struct {
		take, interval string
		want           Settings
	}{
		{"", "", Settings{200, 10 * time.Second}},
		{"abc", "0", Settings{200, 10 * time.Second}},
		{"-5", "-1", Settings{200, 10 * time.Second}},
		{"50", "2.5", Settings{50, 2500 * time.Millisecond}},
	} {
		got := LoadSettings(func(k string) string {
			return map[string]string{"INDEX_TAKE_COUNT": c.take, "ARCHIVE_SCRIPT_INTERVAL": c.interval}[k]
		})
		if got != c.want {
			t.Errorf("%q %q: %+v", c.take, c.interval, got)
		}
	}
}
