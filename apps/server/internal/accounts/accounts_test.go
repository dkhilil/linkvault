package accounts

import (
	"context"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/dkhilil/linkvault/apps/server/internal/api/apitest"
)

func newEnv(t *testing.T) *apitest.Env {
	e := apitest.New(t)
	(&Handler{Deps: e.Deps}).Register(e.Mux)
	return e
}

// newUsername returns a free username whose user, once a test creates it, is
// deleted when the test ends.
func newUsername(e *apitest.Env, label string) string {
	name := "gotest-" + label + "-" + apitest.RandomHex(4)
	e.T.Cleanup(func() {
		e.Deps.Pool.Exec(context.Background(), `DELETE FROM "User" WHERE username = $1`, name)
	})
	return name
}

func expect(t *testing.T, res *apitest.Response, code int, response any) {
	t.Helper()
	if got := res.Response(); res.Code != code || (response != nil && !reflect.DeepEqual(got, response)) {
		t.Fatalf("got %d %v, want %d %v", res.Code, got, code, response)
	}
}

func object(t *testing.T, res *apitest.Response) map[string]any {
	t.Helper()
	obj, ok := res.Response().(map[string]any)
	if !ok {
		t.Fatalf("response %d %s is not an object", res.Code, res.Body)
	}
	return obj
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func sameKeys(t *testing.T, m map[string]any, want ...string) {
	t.Helper()
	got := keys(m)
	if len(got) != len(want) {
		t.Fatalf("keys %v, want %v", got, want)
	}
	for _, k := range want {
		if _, ok := m[k]; !ok {
			t.Fatalf("keys %v, want %v", got, want)
		}
	}
}

func TestTokens(t *testing.T) {
	e := newEnv(t)
	u := e.User("tokens")

	expect(t, e.Request("GET", "/api/v1/tokens", nil, u.Token), 200, []any{})
	expect(t, e.Request("POST", "/api/v1/tokens", map[string]any{"name": "key", "expires": 9}, u.Token), 400,
		"Error: Invalid option: expected one of 0|1|2|3|4 [expires]")

	created := e.Request("POST", "/api/v1/tokens", map[string]any{"name": "key", "expires": 1}, u.Token)
	body := object(t, created)
	if created.Code != 200 {
		t.Fatalf("create: %d %s", created.Code, created.Body)
	}
	token := body["token"].(map[string]any)
	sameKeys(t, token, "id", "name", "userId", "token", "revoked", "isSession", "expires", "lastUsedAt", "createdAt", "updatedAt")
	if token["name"] != "key" || token["userId"] != float64(u.ID) || token["revoked"] != false || token["isSession"] != false || token["lastUsedAt"] != nil {
		t.Fatalf("token row %v", token)
	}
	secretKey := body["secretKey"].(string)
	claims, err := e.Codec.Decode(secretKey)
	if err != nil || claims.UserID() != u.ID || claims.String("jti") != token["token"] {
		t.Fatalf("secret key claims %v, %v", claims, err)
	}
	if days := claims.Expires().Sub(e.Deps.Now()).Hours() / 24; days < 29.9 || days > 30 {
		t.Fatalf("key expires in %v days", days)
	}

	expect(t, e.Request("POST", "/api/v1/tokens", map[string]any{"name": "key", "expires": 0}, u.Token), 400,
		"Token with that name already exists.")

	// The key signs its owner in.
	expect(t, e.Request("GET", "/api/v1/tokens", nil, secretKey), 200, []any{map[string]any{
		"id": token["id"], "name": "key", "isSession": false, "expires": token["expires"], "createdAt": token["createdAt"],
	}})

	// Nobody else can revoke it.
	other := e.User("tokens-other")
	path := "/api/v1/tokens/" + strconv.Itoa(int(token["id"].(float64)))
	if res := e.Request("DELETE", path, nil, other.Token); res.Code != 500 {
		t.Fatalf("other user's revoke: %d %s", res.Code, res.Body)
	}

	revoked := e.Request("DELETE", path, nil, u.Token)
	if revoked.Code != 200 || object(t, revoked)["revoked"] != true {
		t.Fatalf("revoke: %d %s", revoked.Code, revoked.Body)
	}
	expect(t, e.Request("GET", "/api/v1/tokens", nil, secretKey), 401, "Your session has expired, please log in again.")
	expect(t, e.Request("GET", "/api/v1/tokens", nil, u.Token), 200, []any{})

	// The name is free again once the token is revoked.
	if res := e.Request("POST", "/api/v1/tokens", map[string]any{"name": "key", "expires": 4}, u.Token); res.Code != 200 {
		t.Fatalf("reuse name: %d %s", res.Code, res.Body)
	}
}

// Ported from verifyToken.integration.test.ts: revoking an API key leaves
// the user's app and web sessions alone.
func TestRevokeOnlyTheDeletedToken(t *testing.T) {
	e := newEnv(t)
	u := e.User("revoke-one")
	body := object(t, e.Request("POST", "/api/v1/tokens", map[string]any{"name": "key", "expires": 0}, u.Token))
	apiKey := body["secretKey"].(string)
	id := int(body["token"].(map[string]any)["id"].(float64))

	appSession, err := e.Codec.Encode(map[string]any{"id": u.ID}, 24*3600e9)
	if err != nil {
		t.Fatal(err)
	}
	claims, _ := e.Codec.Decode(appSession)
	if err := e.Deps.Tokens.Store.CreateAppSession(context.Background(), u.ID, "Phone", claims.String("jti"), e.Deps.Now().AddDate(1, 0, 0), e.Deps.Now()); err != nil {
		t.Fatal(err)
	}

	expect(t, e.Request("DELETE", "/api/v1/tokens/"+strconv.Itoa(id), nil, u.Token), 200, nil)
	expect(t, e.Request("GET", "/api/v1/users/me", nil, apiKey), 401, "Your session has expired, please log in again.")
	expect(t, e.Request("GET", "/api/v1/users/me", nil, appSession), 200, nil)
	expect(t, e.Request("GET", "/api/v1/users/me", nil, u.Token), 200, nil)
}

func TestTokenErrors(t *testing.T) {
	e := newEnv(t)
	u := e.User("token-errors")

	expect(t, e.Request("GET", "/api/v1/tokens", nil, ""), 401, "You must be logged in.")
	for _, id := range []string{"0", "abc"} {
		expect(t, e.Request("DELETE", "/api/v1/tokens/"+id, nil, u.Token), 401, "Please choose a valid token.")
	}
	for _, id := range []string{"1.5", "99999999999", "2147483000"} {
		if res := e.Request("DELETE", "/api/v1/tokens/"+id, nil, u.Token); res.Code != 500 {
			t.Errorf("DELETE %s: %d %s", id, res.Code, res.Body)
		}
	}
	expect(t, e.Request("PUT", "/api/v1/tokens/1", nil, u.Token), 405, "Method not allowed.")

	e.Deps.Config.Public.Demo = true
	expect(t, e.Request("POST", "/api/v1/tokens", map[string]any{"name": "key", "expires": 0}, u.Token), 400,
		"This action is disabled because this is a read-only demo of LinkVault.")
	expect(t, e.Request("DELETE", "/api/v1/tokens/1", nil, u.Token), 400,
		"This action is disabled because this is a read-only demo of LinkVault.")
	expect(t, e.Request("GET", "/api/v1/tokens", nil, u.Token), 200, []any{})
}

var fullUserKeys = []string{"id", "uuid", "name", "username", "email", "emailVerified", "unverifiedNewEmail", "image",
	"locale", "collectionOrder", "linksRouteTo", "theme", "readableFontFamily", "readableFontSize", "readableLineHeight",
	"readableLineWidth", "preventDuplicateLinks", "archiveAsScreenshot", "archiveAsMonolith", "archiveAsPDF",
	"archiveAsReadable", "archiveAsWaybackMachine", "hideCookieBannersAndAds", "chatRecall", "lastPickedAt",
	"shareUsageAnalytics", "sessionVersion", "passwordRetries", "passwordRetryAt", "createdAt", "updatedAt"}

// Ported from usageAnalytics.integration.test.ts (POST /api/v1/users).
func TestSignUp(t *testing.T) {
	e := newEnv(t)
	ph := e.PostHog()
	username := newUsername(e, "signup")

	res := e.Request("POST", "/api/v1/users", map[string]any{"name": "Jane Private", "username": username, "password": "password-123", "email": "jane@lab.test"}, "")
	if res.Code != 201 {
		t.Fatalf("sign up: %d %s", res.Code, res.Body)
	}
	created := object(t, res)
	sameKeys(t, created, fullUserKeys...)
	if created["username"] != username || created["name"] != "Jane Private" || created["email"] != nil || created["emailVerified"] != nil ||
		!reflect.DeepEqual(created["collectionOrder"], []any{}) || created["theme"] != "dark" || created["shareUsageAnalytics"] != true {
		t.Fatalf("created %v", created)
	}
	id := int(created["id"].(float64))

	var hash string
	var sections int
	if err := e.Deps.Pool.QueryRow(context.Background(), `SELECT password, (SELECT count(*) FROM "DashboardSection" WHERE "userId" = $1) FROM "User" WHERE id = $1`, id).Scan(&hash, &sections); err != nil {
		t.Fatal(err)
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("password-123")) != nil || sections != 3 {
		t.Fatalf("hash %q, %d dashboard sections", hash, sections)
	}

	events := ph.Events()
	if len(events) != 1 || events[0].Event != "signed_up" || events[0].DistinctID != strconv.Itoa(id) ||
		events[0].Properties["method"] != "credentials" || events[0].Properties["platform"] != "web" {
		t.Fatalf("events %+v", events)
	}
	for _, private := range []string{username, "Jane Private"} {
		for _, ev := range events {
			for _, v := range ev.Properties {
				if s, _ := v.(string); strings.Contains(s, private) {
					t.Fatalf("event leaks %q: %+v", private, ev)
				}
			}
		}
	}

	// The new account signs in and sees itself.
	me := object(t, e.Request("GET", "/api/v1/users/me", nil, e.TokenFor(id)))
	sameKeys(t, me, append(fullUserKeys, "dashboardSections", "hasPassword")...)
	if me["hasPassword"] != true || len(me["dashboardSections"].([]any)) != 3 {
		t.Fatalf("me %v", me)
	}

	// Taken usernames, even in another case, and failed sign ups record nothing.
	expect(t, e.Request("POST", "/api/v1/users", map[string]any{"username": strings.ToUpper(username), "password": "password-123"}, ""), 400,
		"Email or Username already exists.")
	if n := len(ph.Events()); n != 1 {
		t.Fatalf("%d events after a failed sign up", n)
	}
}

func TestSignUpFromTheMobileApp(t *testing.T) {
	e := newEnv(t)
	ph := e.PostHog()
	res := e.Request("POST", "/api/v1/users", map[string]any{"username": newUsername(e, "phone"), "password": "password-123"}, "",
		http.Header{"User-Agent": {"Linkwarden/42 CFNetwork/3826.500.111 Darwin/25.0.0"}})
	if res.Code != 201 {
		t.Fatalf("sign up: %d %s", res.Code, res.Body)
	}
	if events := ph.Events(); len(events) != 1 || events[0].Properties["platform"] != "mobile" {
		t.Fatalf("events %+v", events)
	}
}

// Ported from usageAnalyticsEdgeCases.integration.test.ts.
func TestAdminCreatesUser(t *testing.T) {
	e := newEnv(t)
	ph := e.PostHog()
	admin := e.User("admin")
	e.Deps.Config.AdminID = float64(admin.ID)
	e.Deps.Config.Public.DisableRegistration = true
	username := newUsername(e, "made-by-admin")

	res := e.Request("POST", "/api/v1/users", map[string]any{"username": username, "password": "password-123"}, admin.Token)
	if res.Code != 201 {
		t.Fatalf("create: %d %s", res.Code, res.Body)
	}
	created := object(t, res)
	sameKeys(t, created, "id", "username", "email", "emailVerified", "createdAt")
	if created["username"] != username || created["emailVerified"] == nil {
		t.Fatalf("created %v", created)
	}
	if events := ph.Events(); len(events) != 0 {
		t.Fatalf("events %+v", events)
	}

	// Others can't register while registration is disabled.
	other := e.User("not-admin")
	for _, token := range []string{"", other.Token} {
		expect(t, e.Request("POST", "/api/v1/users", map[string]any{"username": newUsername(e, "x"), "password": "password-123"}, token), 400,
			"Registration is disabled.")
	}
}

// A signed-in user who isn't the admin creates an ordinary account, which
// isn't counted as a sign up either.
func TestSignedInUserCreatesUser(t *testing.T) {
	e := newEnv(t)
	ph := e.PostHog()
	u := e.User("parent")
	res := e.Request("POST", "/api/v1/users", map[string]any{"username": newUsername(e, "child"), "password": "password-123"}, u.Token)
	if res.Code != 201 {
		t.Fatalf("create: %d %s", res.Code, res.Body)
	}
	created := object(t, res)
	sameKeys(t, created, fullUserKeys...)
	if created["emailVerified"] != nil {
		t.Fatalf("created %v", created)
	}
	if events := ph.Events(); len(events) != 0 {
		t.Fatalf("events %+v", events)
	}
}

func TestSignUpWithEmail(t *testing.T) {
	e := newEnv(t)
	e.Deps.Config.EmailFrom, e.Deps.Config.EmailServer = "noreply@lab.test", "smtp://127.0.0.1:1"
	existing := e.User("existing")

	expect(t, e.Request("POST", "/api/v1/users", map[string]any{"username": "abc"}, ""), 400,
		"Error: Invalid input: expected string, received undefined [email]")
	expect(t, e.Request("POST", "/api/v1/users", map[string]any{"email": strings.ToUpper(existing.Email)}, ""), 400,
		"Email or Username already exists.")

	// No password and no username needed: one is made up.
	email := "gotest-email-" + apitest.RandomHex(4) + "@lab.test"
	t.Cleanup(func() { e.Deps.Pool.Exec(context.Background(), `DELETE FROM "User" WHERE email = $1`, email) })
	res := e.Request("POST", "/api/v1/users", map[string]any{"email": " " + strings.ToUpper(email) + " "}, "")
	if res.Code != 201 {
		t.Fatalf("sign up: %d %s", res.Code, res.Body)
	}
	created := object(t, res)
	username, _ := created["username"].(string)
	if created["email"] != email || created["emailVerified"] != nil || !strings.HasPrefix(username, "user") {
		t.Fatalf("created %v", created)
	}
	var hasPassword bool
	e.Deps.Pool.QueryRow(context.Background(), `SELECT password IS NOT NULL FROM "User" WHERE email = $1`, email).Scan(&hasPassword)
	if hasPassword {
		t.Fatal("password saved for a sign up without one")
	}
}

func TestSignUpErrors(t *testing.T) {
	e := newEnv(t)
	existing := e.User("taken")

	expect(t, e.Request("POST", "/api/v1/users", map[string]any{"username": "abc"}, ""), 400, "Password is required.")
	expect(t, e.Request("POST", "/api/v1/users", "{", ""), 400, "Invalid JSON")
	expect(t, e.Request("POST", "/api/v1/users", map[string]any{"username": "ab", "password": "password-123"}, ""), 400,
		"Error: Too small: expected string to have >=3 characters [username]")
	// Without email, an address isn't saved but still has to be free.
	expect(t, e.Request("POST", "/api/v1/users", map[string]any{"username": newUsername(e, "free"), "email": existing.Email, "password": "password-123"}, ""), 400,
		"Email or Username already exists.")

	e.Deps.Config.Public.Demo = true
	expect(t, e.Request("POST", "/api/v1/users", map[string]any{}, ""), 400,
		"This action is disabled because this is a read-only demo of LinkVault.")
}

func TestListUsers(t *testing.T) {
	e := newEnv(t)
	admin := e.User("list-admin")
	other := e.User("list-other")

	expect(t, e.Request("GET", "/api/v1/users", nil, ""), 401, "You must be logged in.")
	expect(t, e.Request("GET", "/api/v1/users", nil, other.Token), 401, "Permission denied.")

	e.Deps.Config.AdminID = float64(admin.ID)
	res := e.Request("GET", "/api/v1/users", nil, admin.Token)
	list, ok := res.Response().([]any)
	if res.Code != 200 || !ok {
		t.Fatalf("list: %d %s", res.Code, res.Body)
	}
	found := 0
	last := 0.0
	for _, item := range list {
		u := item.(map[string]any)
		sameKeys(t, u, "id", "username", "email", "emailVerified", "createdAt")
		if u["id"].(float64) <= last {
			t.Fatal("users aren't sorted by id")
		}
		last = u["id"].(float64)
		if u["username"] == admin.Username || u["username"] == other.Username {
			found++
		}
	}
	if found != 2 {
		t.Fatalf("found %d of the test users", found)
	}
}

func TestMe(t *testing.T) {
	e := newEnv(t)
	u := e.User("me", apitest.UserOptions{NoPassword: true, NoUsername: true})

	// Unlike most routes, a user without a username can read their account.
	me := object(t, e.Request("GET", "/api/v1/users/me", nil, u.Token))
	if me["id"] != float64(u.ID) || me["hasPassword"] != false || !reflect.DeepEqual(me["dashboardSections"], []any{}) {
		t.Fatalf("me %v", me)
	}
	expect(t, e.Request("GET", "/api/v1/users/me", nil, ""), 401, "You must be logged in.")
	expect(t, e.Request("GET", "/api/v1/users/me", nil, e.TokenFor(2147483000)), 404, "User not found.")
}

// Ported from pages/api/v1/public/users/[id].test.ts and getPublicUser.test.ts.
func TestPublicUser(t *testing.T) {
	e := newEnv(t)
	u := e.User("public")
	viewer := e.User("viewer")
	want := map[string]any{"id": float64(u.ID), "name": nil, "username": u.Username, "image": nil,
		"archiveAsScreenshot": true, "archiveAsMonolith": true, "archiveAsPDF": true}

	expect(t, e.Request("GET", "/api/v1/public/users/"+u.Username, nil, ""), 200, want)
	expect(t, e.Request("GET", "/api/v1/public/users/"+strconv.Itoa(u.ID), nil, ""), 200, want)
	// Only signed-in requests may look a user up by email address.
	expect(t, e.Request("GET", "/api/v1/public/users/"+u.Email, nil, ""), 404, "User not found.")
	expect(t, e.Request("GET", "/api/v1/public/users/"+u.Email, nil, viewer.Token), 200, want)
	expect(t, e.Request("GET", "/api/v1/public/users/"+strings.ToUpper(u.Username), nil, viewer.Token), 404, "User not found.")
	expect(t, e.Request("GET", "/api/v1/public/users/2147483000", nil, ""), 404, "User not found.")
	if res := e.Request("GET", "/api/v1/public/users/99999999999", nil, ""); res.Code != 500 {
		t.Fatalf("huge id: %d %s", res.Code, res.Body)
	}
}

// Node's bcrypt only hashes the first 72 bytes; Go's refuses longer
// passwords, which the schema allows up to 2048 characters.
func TestSignUpWithLongPassword(t *testing.T) {
	e := newEnv(t)
	username := newUsername(e, "longpw")
	password := strings.Repeat("p", 72) + "-ignored"

	res := e.Request("POST", "/api/v1/users", map[string]any{"username": username, "password": password}, "")
	if res.Code != 201 {
		t.Fatalf("sign up: %d %s", res.Code, res.Body)
	}
	var hash string
	if err := e.Deps.Pool.QueryRow(context.Background(), `SELECT password FROM "User" WHERE username = $1`, username).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password[:72])) != nil {
		t.Fatal("the hash isn't of the first 72 bytes")
	}
}
