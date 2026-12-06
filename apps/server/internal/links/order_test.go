package links

import (
	"context"
	"fmt"
	"math"
	"testing"
)

// Ported from updateLinkOrder.integration.test.ts.

// listOrder is a collection top to bottom, as a reader sees it.
func (e env) listOrder(collectionID int) []int {
	e.T.Helper()
	rows, err := e.Deps.Pool.Query(context.Background(),
		`SELECT id FROM "Link" WHERE "collectionId" = $1 ORDER BY "collectionOrder" DESC, id DESC`, collectionID)
	if err != nil {
		e.T.Fatal(err)
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var id int
		rows.Scan(&id)
		out = append(out, id)
	}
	return out
}

func (e env) order(token string, linkID int, body map[string]any) (int, any) {
	if body == nil {
		body = map[string]any{}
	}
	res := e.Request("PUT", fmt.Sprintf("/api/v1/links/%d/order", linkID), body, token)
	return res.Code, res.Response()
}

func TestOrder(t *testing.T) {
	e := newEnv(t)
	owner, admin, contributor, outsider := e.User("owner"), e.User("admin"), e.User("contrib"), e.User("outsider")
	collection := e.collection(owner.ID, "c")
	other := e.collection(owner.ID, "other")
	e.share(admin.ID, collection, true, true, true)
	e.share(contributor.ID, collection, true, false, false)

	// Numbered the way the migration numbers them: oldest lowest.
	var l [7]int
	for i := 1; i <= 6; i++ {
		l[i] = e.link(collection, fmt.Sprint("link ", i), float64(i*collectionOrderStep))
	}
	elsewhere := e.link(other, "elsewhere", collectionOrderStep)

	expect := func(want ...int) {
		t.Helper()
		if got := e.listOrder(collection); !equal(got, want) {
			t.Fatalf("order %v, want %v", got, want)
		}
	}
	expect(l[6], l[5], l[4], l[3], l[2], l[1])

	// No beforeId puts the link at the top.
	code, res := e.order(owner.Token, l[1], map[string]any{})
	if code != 200 {
		t.Fatal(code, res)
	}
	if link := res.(map[string]any); num(link["id"]) != l[1] || link["tags"] == nil || link["collection"] == nil || link["pinnedBy"] == nil {
		t.Errorf("response %v", link)
	}
	expect(l[1], l[6], l[5], l[4], l[3], l[2])

	// beforeId names the link the moved one goes directly below, at the
	// midpoint of the two neighbours.
	if code, _ := e.order(owner.Token, l[1], map[string]any{"beforeId": l[4]}); code != 200 {
		t.Fatal(code)
	}
	expect(l[6], l[5], l[4], l[1], l[3], l[2])
	if got, want := column[float64](e, l[1], `"collectionOrder"`), (column[float64](e, l[4], `"collectionOrder"`)+column[float64](e, l[3], `"collectionOrder"`))/2; got != want {
		t.Errorf("order %v, want the midpoint %v", got, want)
	}

	// Below the bottom link is last.
	e.order(owner.Token, l[5], map[string]any{"beforeId": l[2]})
	expect(l[6], l[4], l[1], l[3], l[2], l[5])

	// A member with the admin role may reorder.
	if code, _ := e.order(admin.Token, l[6], map[string]any{"beforeId": l[3]}); code != 200 {
		t.Fatal(code)
	}
	expect(l[4], l[1], l[3], l[6], l[2], l[5])

	for _, c := range []struct {
		name, token string
		link        int
		body        map[string]any
		code        int
		want        any
	}{
		{"contributor", contributor.Token, l[1], nil, 401, "Collection is not accessible."},
		{"outsider", outsider.Token, l[1], nil, 401, "Collection is not accessible."},
		{"other collection", owner.Token, l[1], map[string]any{"beforeId": elsewhere}, 400, "Both links have to be in the same collection."},
		{"itself", owner.Token, l[1], map[string]any{"beforeId": l[1]}, 400, "A link can't be ordered against itself."},
		{"missing", owner.Token, 2147483600, nil, 404, "Link not found."},
		{"beforeId fraction", owner.Token, l[1], map[string]any{"beforeId": 1.5}, 400, "Both links have to be in the same collection."},
		{"beforeId out of range", owner.Token, l[1], map[string]any{"beforeId": 1e12}, 500, "Internal Server Error"},
		{"beforeId string", owner.Token, l[1], map[string]any{"beforeId": "1"}, 400, "Error: Invalid input: expected number, received string [beforeId]"},
	} {
		if code, res := e.order(c.token, c.link, c.body); code != c.code || res != c.want {
			t.Errorf("%s: %d %v", c.name, code, res)
		}
	}
	for path, code := range map[string]int{"/api/v1/links/abc/order": 500, "/api/v1/links/1.5/order": 404} {
		if res := e.Request("PUT", path, map[string]any{}, owner.Token); res.Code != code {
			t.Errorf("%s: %d", path, res.Code)
		}
	}
	expect(l[4], l[1], l[3], l[6], l[2], l[5])

	// Reseeding keeps the arranged order and puts every link back on the step.
	if err := seedCollectionOrder(context.Background(), e.Deps.Pool, collection); err != nil {
		t.Fatal(err)
	}
	expect(l[4], l[1], l[3], l[6], l[2], l[5])
	for _, id := range l[1:] {
		if o := column[float64](e, id, `"collectionOrder"`); math.Mod(o, collectionOrderStep) != 0 {
			t.Errorf("link %d off the step: %v", id, o)
		}
	}

	// A new link goes on top; an empty collection starts at one step.
	if top, _ := nextCollectionOrder(context.Background(), e.Deps.Pool, collection); top != 7*collectionOrderStep {
		t.Errorf("top %v", top)
	}
	if first, _ := nextCollectionOrder(context.Background(), e.Deps.Pool, e.collection(owner.ID, "empty")); first != collectionOrderStep {
		t.Errorf("empty %v", first)
	}
}

// When the gap a link is dropped into has no room left, the collection is
// reseeded and the link lands where it was dropped.
func TestOrderReseeds(t *testing.T) {
	for _, c := range []struct{ name, above, below string }{
		{"one double apart", "2.0000000000000004", "2"},
		{"same order", "100", "100"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			owner := e.User("owner")
			collection := e.collection(owner.ID, "squeezed")
			var made [4]int
			for i := range made {
				made[i] = e.link(collection, fmt.Sprint("squeezed ", i), float64((i+1)*collectionOrderStep))
			}
			bottom, below, above, moving := made[0], made[1], made[2], made[3]
			e.Exec(`UPDATE "Link" SET "collectionOrder" = $2::text::double precision WHERE id = $1`, above, c.above)
			e.Exec(`UPDATE "Link" SET "collectionOrder" = $2::text::double precision WHERE id = $1`, below, c.below)
			// Keeps the squeezed pair in the middle of the list.
			e.Exec(`UPDATE "Link" SET "collectionOrder" = -1 WHERE id = $1`, bottom)

			if code, res := e.order(owner.Token, moving, map[string]any{"beforeId": above}); code != 200 {
				t.Fatal(code, res)
			}
			offStep := 0
			for _, id := range made {
				if math.Mod(column[float64](e, id, `"collectionOrder"`), collectionOrderStep) != 0 {
					offStep++
				}
			}
			if offStep != 1 {
				t.Errorf("%d links off the step", offStep)
			}
			if got, want := e.listOrder(collection), []int{above, moving, below, bottom}; !equal(got, want) {
				t.Errorf("order %v, want %v", got, want)
			}
		})
	}
}
