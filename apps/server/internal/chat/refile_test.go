//go:build compare

// Throwaway: where each link of the mixed import folders (LV_FROM) would be
// filed among the collections outside LV_NOT's subtrees, the way suggest
// does it. Reads only; the moves are made through the API afterwards. Not
// committed.
package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type refileLink struct {
	ID, Collection, Owner int
	Text                  linkText
}

type refileResult struct {
	ID, From   int
	Err        string
	Collection int  // the model's pick, 0 for none
	Clear      bool // the model sure and the nearest links agreeing
	Sure       bool
	Neighbours []int
}

func idList(t *testing.T, s string) []int {
	var ids []int
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			id, err := strconv.Atoi(f)
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
	}
	return ids
}

func TestRefile(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	provider := &Provider{Settings: LoadSettings(os.Getenv)}
	from, not := idList(t, os.Getenv("LV_FROM")), idList(t, os.Getenv("LV_NOT"))
	// LV_NOT_ONE: collections left out without their subcollections.
	notOne := idList(t, os.Getenv("LV_NOT_ONE"))

	rows, err := pool.Query(ctx, `
		SELECT l.id, c.id, c."ownerId", l.name, COALESCE(l.url, ''), l.description,
			COALESCE(l."metaDescription", ''), COALESCE(l."textContent", '')
		FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId"
		WHERE c.id = ANY($1)
		ORDER BY l.id`, from)
	if err != nil {
		t.Fatal(err)
	}
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (refileLink, error) {
		var l refileLink
		x := &l.Text
		err := row.Scan(&l.ID, &l.Collection, &l.Owner, &x.Name, &x.URL, &x.Description, &x.MetaDescription, &x.Text)
		return l, err
	})
	if err != nil {
		t.Fatal(err)
	}

	rows, err = pool.Query(ctx, `
		WITH RECURSIVE gone AS (
			SELECT id FROM "Collection" WHERE id = ANY($1)
			UNION ALL SELECT c.id FROM "Collection" c JOIN gone ON c."parentId" = gone.id)
		SELECT id FROM gone`, not)
	if err != nil {
		t.Fatal(err)
	}
	goneIDs, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatal(err)
	}
	all, err := ownTargets(ctx, pool, links[0].Owner)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := ownTags(ctx, pool, links[0].Owner)
	if err != nil {
		t.Fatal(err)
	}
	var targets []target
	var ids []int
	for _, tg := range all {
		if !slices.Contains(goneIDs, tg.ID) && !slices.Contains(notOne, tg.ID) {
			targets = append(targets, tg)
			ids = append(ids, tg.ID)
		}
	}
	t.Logf("%d links, %d collections to file into", len(links), len(targets))

	results := make([]refileResult, len(links))
	work := make(chan int)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				l := links[i]
				r := refileResult{ID: l.ID, From: l.Collection}
				err := func() error {
					vectors, err := provider.Embed(ctx, []string{l.Text.query()})
					if err != nil {
						return err
					}
					votes, _, err := neighbours(ctx, pool, vectorLiteral(vectors[0]), ids, l.ID)
					if err != nil {
						return err
					}
					for _, v := range votes {
						r.Neighbours = append(r.Neighbours, v.collection)
					}
					examples, err := collectionExamples(ctx, pool, ids, l.ID)
					if err != nil {
						return err
					}
					pick, err := askModel(ctx, provider, targets, examples, tags, l.Text)
					if err != nil {
						return err
					}
					if slices.Contains(ids, pick.Collection) {
						r.Collection = pick.Collection
						r.Sure = pick.Sure
						r.Clear = pick.Sure && agree(votes, pick.Collection)
					}
					return nil
				}()
				if err != nil {
					r.Err = err.Error()
				}
				results[i] = r
				if (i+1)%50 == 0 {
					fmt.Fprintf(os.Stderr, "%d done\n", i+1)
				}
			}
		}()
	}
	for i := range links {
		work <- i
	}
	close(work)
	wg.Wait()

	out, err := os.Create(os.Getenv("LV_REFILE_OUT"))
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(out)
	for _, r := range results {
		enc.Encode(r)
	}
	out.Close()
}
