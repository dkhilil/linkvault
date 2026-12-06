package api_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
)

func whoAmI(e *apitest.Env) {
	api.Handle(e.Mux, "/who", api.Methods{
		http.MethodGet: func(w http.ResponseWriter, r *http.Request) {
			if u, ok := e.Deps.User(w, r); ok {
				httpx.Response(w, http.StatusOK, u.Username)
			}
		},
	})
}

func TestUserAnswersLikeVerifyUser(t *testing.T) {
	e := apitest.New(t)
	whoAmI(e)

	ok := e.User("who")
	noName := e.User("noname", apitest.UserOptions{NoUsername: true})
	unverified := e.User("unverified", apitest.UserOptions{Unverified: true})
	gone := e.User("gone")
	e.Exec(`DELETE FROM "User" WHERE id = $1`, gone.ID)

	cases := []struct {
		name  string
		token string
		email bool
		code  int
		want  string
	}{
		{"signed in", ok.Token, false, 200, ok.Username},
		{"no token", "", false, 401, "You must be logged in."},
		{"bad token", "nonsense", false, 401, "You must be logged in."},
		{"deleted user", gone.Token, false, 404, "User not found."},
		{"no username", noName.Token, false, 401, "Username not found."},
		{"unverified without email", unverified.Token, false, 200, unverified.Username},
		{"unverified with email", unverified.Token, true, 401, "Email not verified, please verify your email to continue using LinkVault."},
	}
	for _, c := range cases {
		e.Deps.Config.Public.EmailProvider = c.email
		res := e.Request(http.MethodGet, "/who", nil, c.token)
		if res.Code != c.code || res.Response() != c.want {
			t.Errorf("%s: %d %s", c.name, res.Code, res.Body)
		}
	}
}

func TestHandleRefusesOtherMethods(t *testing.T) {
	e := apitest.New(t)
	whoAmI(e)
	res := e.Request(http.MethodPatch, "/who", nil, "")
	if res.Code != http.StatusMethodNotAllowed || res.Header.Get("Allow") != "GET" {
		t.Fatalf("%d Allow %q %s", res.Code, res.Header.Get("Allow"), res.Body)
	}
}

func TestPermissions(t *testing.T) {
	e := apitest.New(t)
	ctx := t.Context()
	owner, member, stranger := e.User("owner"), e.User("member"), e.User("stranger")

	var shared, private, linkID int
	pool := e.Deps.Pool
	if err := pool.QueryRow(ctx, `INSERT INTO "Collection" (name, "ownerId", "updatedAt") VALUES ('shared', $1, now()) RETURNING id`, owner.ID).Scan(&shared); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO "Collection" (name, "ownerId", "updatedAt") VALUES ('private', $1, now()) RETURNING id`, owner.ID).Scan(&private); err != nil {
		t.Fatal(err)
	}
	e.Exec(`INSERT INTO "UsersAndCollections" ("userId", "collectionId", "canCreate", "canUpdate", "canDelete", "updatedAt") VALUES ($1, $2, true, false, false, now())`, member.ID, shared)
	if err := pool.QueryRow(ctx, `INSERT INTO "Link" (name, "collectionId", "collectionOrder", "updatedAt") VALUES ('l', $1, 1, now()) RETURNING id`, private).Scan(&linkID); err != nil {
		t.Fatal(err)
	}

	access, err := api.CollectionPermission(ctx, pool, member.ID, shared)
	if err != nil || access == nil || access.OwnerID != owner.ID || !access.CanCreate(member.ID) || access.CanUpdate(member.ID) || !access.CanDelete(owner.ID) {
		t.Fatalf("member of shared: %+v %v", access, err)
	}
	if access, err := api.CollectionPermission(ctx, pool, member.ID, private); err != nil || access != nil {
		t.Fatalf("member of private: %+v %v", access, err)
	}
	if access, err := api.LinkPermission(ctx, pool, linkID); err != nil || access == nil || access.ID != private || len(access.Members) != 0 {
		t.Fatalf("link: %+v %v", access, err)
	}
	if access, err := api.LinkPermission(ctx, pool, -1); err != nil || access != nil {
		t.Fatalf("no link: %+v %v", access, err)
	}

	ids, err := api.AccessibleCollectionIDs(ctx, pool, member.ID)
	if err != nil || !reflect.DeepEqual(ids, api.CollectionIDs{Owned: []int{}, Member: []int{shared}, Accessible: []int{shared}}) {
		t.Fatalf("member: %+v %v", ids, err)
	}
	ids, _ = api.AccessibleCollectionIDs(ctx, pool, owner.ID)
	slices.Sort(ids.Accessible)
	if !slices.Equal(ids.Accessible, []int{min(shared, private), max(shared, private)}) || len(ids.Member) != 0 {
		t.Fatalf("owner: %+v", ids)
	}
	if ids, _ := api.AccessibleCollectionIDs(ctx, pool, stranger.ID); ids.Accessible == nil || len(ids.Accessible) != 0 {
		t.Fatalf("stranger: %+v", ids)
	}
}

func TestIsAdminAndDemo(t *testing.T) {
	e := apitest.New(t)
	if !e.Deps.IsAdmin(1) || e.Deps.IsAdmin(2) {
		t.Fatal("admin defaults to user 1")
	}
	e.Deps.Config.Public.Demo = true
	api.Handle(e.Mux, "/change", api.Methods{http.MethodPost: func(w http.ResponseWriter, r *http.Request) {
		if !e.Deps.DemoBlocked(w) {
			w.WriteHeader(http.StatusNoContent)
		}
	}})
	if res := e.Request(http.MethodPost, "/change", nil, ""); res.Code != 400 || res.Response() != api.DemoMessage {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
}

func TestAnalytics(t *testing.T) {
	e := apitest.New(t)
	ph := e.PostHog()
	api.Handle(e.Mux, "/event", api.Methods{http.MethodPost: func(w http.ResponseWriter, r *http.Request) {
		e.Deps.Analytics.Capture(r, 7, true, "thing_done", map[string]any{"kind": "x"})
		e.Deps.Analytics.Capture(r, 8, false, "not_sent", nil)
	}})
	// Events are sent in the background, so each is waited for before the next.
	e.Request(http.MethodPost, "/event", nil, "", http.Header{"User-Agent": {"Linkwarden/42 CFNetwork/3826"}})
	ph.Events()
	e.Request(http.MethodPost, "/event", nil, "token")
	ph.Events()
	e.Request(http.MethodPost, "/event", nil, "")

	events := ph.Events()
	if len(events) != 3 {
		t.Fatalf("%+v", events)
	}
	for i, platform := range []string{"mobile", "api", "web"} {
		ev := events[i]
		if ev.Event != "thing_done" || ev.DistinctID != "7" || ev.Properties["platform"] != platform || ev.Properties["kind"] != "x" || ev.Properties["$geoip_disable"] != true {
			t.Errorf("event %d: %+v", i, ev)
		}
	}
}
