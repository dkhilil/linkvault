package preserve

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
)

// TestPickFairly runs the batch query on a connection of its own where
// temporary tables shadow the real ones (pg_temp comes first in the search
// path): the query picks from every user's links, and this way it sees only
// the test's, whatever other tests or the dev database hold.
func TestPickFairly(t *testing.T) {
	pool := apitest.Pool(t)
	ctx := t.Context()
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"User", "Collection", "Link", "Tag", "_LinkToTag"} {
		exec(`CREATE TEMP TABLE "` + table + `" (LIKE "` + table + `" INCLUDING DEFAULTS)`)
	}

	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	links := map[int]string{}
	// user adds a user with links named prefix1, prefix2... newest first.
	user := func(name string, verified bool, lastPicked *time.Time, count int, preserved bool) int {
		var id int
		var emailVerified *time.Time
		if verified {
			emailVerified = &start
		}
		if err := conn.QueryRow(ctx, `INSERT INTO "User" (uuid, username, "emailVerified", "lastPickedAt", "updatedAt")
			VALUES (gen_random_uuid(), $1, $2, $3, $4) RETURNING id`, name, emailVerified, lastPicked, start).Scan(&id); err != nil {
			t.Fatal(err)
		}
		var collection int
		if err := conn.QueryRow(ctx, `INSERT INTO "Collection" (name, "ownerId", "updatedAt") VALUES ('c', $1, $2) RETURNING id`, id, start).Scan(&collection); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= count; i++ {
			var lastPreserved *time.Time
			if preserved {
				lastPreserved = &start
			}
			var link int
			if err := conn.QueryRow(ctx, `INSERT INTO "Link" (name, url, "collectionId", "createdById", "collectionOrder", "createdAt", "updatedAt", "lastPreserved")
				VALUES ($1, 'https://example.com/', $2, $3, 0, $4, $4, $5) RETURNING id`,
				fmt.Sprint(name, i), collection, id, start.Add(-time.Duration(i)*time.Minute), lastPreserved).Scan(&link); err != nil {
				t.Fatal(err)
			}
			links[link] = fmt.Sprint(name, i)
		}
		return id
	}
	dayAgo := start.Add(-24 * time.Hour)
	a := user("a", true, nil, 4, false)
	b := user("b", true, nil, 1, false)
	c := user("c", true, &dayAgo, 3, false)
	d := user("d", false, nil, 2, false)
	e := user("e", true, nil, 1, true)
	exec(`INSERT INTO "Link" (name, url, "collectionId", "createdById", "collectionOrder", "updatedAt")
		SELECT 'no url', NULL, "collectionId", "createdById", 0, now() FROM "Link" WHERE "createdById" = $1`, e)

	lastPicked := func() map[int]*time.Time {
		rows, err := conn.Query(ctx, `SELECT id, "lastPickedAt" FROM "User"`)
		if err != nil {
			t.Fatal(err)
		}
		picked := map[int]*time.Time{}
		var id int
		var at *time.Time
		if _, err := pgx.ForEachRow(rows, []any{&id, &at}, func() error {
			picked[id] = at
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return picked
	}
	pick := func(take int, verifiedOnly bool, now time.Time) []string {
		t.Helper()
		batch, err := pickFairly(ctx, conn, take, verifiedOnly, now)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, l := range batch {
			names = append(names, links[l.ID])
		}
		return names
	}

	// Users never picked go first, each with a share of the batch (here
	// one link) per turn, newest links first. Users without links to
	// preserve take no part.
	now1 := start.Add(time.Hour)
	if got, want := pick(5, false, now1), []string{"a1", "b1", "d1", "c1", "a2"}; !slices.Equal(got, want) {
		t.Errorf("first batch %v, want %v", got, want)
	}
	picked := lastPicked()
	for _, id := range []int{a, b, c, d} {
		if picked[id] == nil || !picked[id].Equal(now1) {
			t.Errorf("user %d last picked %v", id, picked[id])
		}
	}
	if picked[e] != nil {
		t.Errorf("user without links picked at %v", picked[e])
	}

	// Only verified users with email on; three users share six links two by
	// two, and one who runs out leaves the rest to the others.
	now2 := now1.Add(time.Hour)
	if got, want := pick(6, true, now2), []string{"a1", "a2", "b1", "c1", "c2", "a3"}; !slices.Equal(got, want) {
		t.Errorf("verified batch %v, want %v", got, want)
	}
	if picked := lastPicked(); !picked[d].Equal(now1) || !picked[a].Equal(now2) {
		t.Errorf("last picked %v", picked)
	}

	// The user picked longest ago goes first.
	if got, want := pick(2, false, now2.Add(time.Hour)), []string{"d1", "a1"}; !slices.Equal(got, want) {
		t.Errorf("batch %v, want %v", got, want)
	}

	if got := pick(0, false, now2); got != nil {
		t.Errorf("empty batch %v", got)
	}
}
