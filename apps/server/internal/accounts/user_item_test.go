package accounts

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/dkhilil/linkvault/apps/server/internal/api/apitest"
	"github.com/dkhilil/linkvault/apps/server/internal/mail"
	"github.com/dkhilil/linkvault/apps/server/internal/nextauth"
	"github.com/dkhilil/linkvault/apps/server/internal/validate/zodtest"
)

var updateUserInputs = []string{
	`null`, `"text"`, `[]`, `{}`,
	`{"username": "abc"}`, `{"username": " ABC_d-e ", "name": " Jane ", "email": " Jane@Example.COM "}`,
	`{"username": "ab"}`, `{"username": "` + strings.Repeat("a", 51) + `"}`, `{"username": "a b"}`, `{"username": 5}`, `{"username": null}`,
	`{"username": "abc", "name": ""}`, `{"username": "abc", "name": null}`, `{"username": "abc", "name": 1}`,
	`{"username": "abc", "name": "` + strings.Repeat("n", 51) + `"}`, `{"username": "abc", "name": "  ` + strings.Repeat("n", 50) + `  "}`,
	`{"username": "abc", "email": null}`, `{"username": "abc", "email": ""}`, `{"username": "abc", "email": "not an email"}`,
	`{"username": "abc", "email": 5}`, `{"username": "abc", "email": " A@B.co "}`,
	`{"username": "abc", "image": null}`, `{"username": "abc", "image": ""}`, `{"username": "abc", "image": 5}`, `{"username": "abc", "image": "http://x"}`,
	`{"username": "abc", "password": "1234567"}`, `{"username": "abc", "password": "12345678"}`, `{"username": "abc", "password": null}`,
	`{"username": "abc", "newPassword": "` + strings.Repeat("p", 2049) + `"}`, `{"username": "abc", "newPassword": 12345678}`,
	`{"username": "abc", "oldPassword": "short"}`, `{"username": "abc", "oldPassword": "12345678", "newPassword": "87654321"}`,
	`{"username": "abc", "archiveAsScreenshot": true, "archiveAsMonolith": false, "archiveAsPDF": true, "archiveAsReadable": false, "archiveAsWaybackMachine": true, "preventDuplicateLinks": true}`,
	`{"username": "abc", "archiveAsScreenshot": "true"}`, `{"username": "abc", "archiveAsMonolith": null}`, `{"username": "abc", "archiveAsPDF": 1}`,
	`{"username": "abc", "archiveAsReadable": "yes"}`, `{"username": "abc", "archiveAsWaybackMachine": 0}`, `{"username": "abc", "preventDuplicateLinks": null}`,
	`{"username": "abc", "hideCookieBannersAndAds": false}`, `{"username": "abc", "hideCookieBannersAndAds": "no"}`,
	`{"username": "abc", "chatRecall": false}`, `{"username": "abc", "chatRecall": null}`,
	`{"username": "abc", "locale": "de"}`, `{"username": "abc", "locale": "` + strings.Repeat("l", 21) + `"}`, `{"username": "abc", "locale": null}`,
	`{"username": "abc", "collectionOrder": [3, 1, 3, 2.5]}`, `{"username": "abc", "collectionOrder": ["1"]}`, `{"username": "abc", "collectionOrder": null}`,
	`{"username": "abc", "collectionOrder": {}}`, `{"username": "abc", "linksRouteTo": "PDF"}`, `{"username": "abc", "linksRouteTo": "pdf"}`,
	`{"username": "abc", "linksRouteTo": null}`, `{"username": "abc", "extra": 1}`,
}

func TestUpdateUserSchemaWithoutEmail(t *testing.T) {
	zodtest.Compare(t, zodtest.Case{JS: `S.UpdateUserSchema()`, Go: updateUserSchema(false), Inputs: updateUserInputs})
}

func TestUpdateUserSchemaWithEmail(t *testing.T) {
	zodtest.Compare(t, zodtest.Case{
		JS:     `S.UpdateUserSchema()`,
		Go:     updateUserSchema(true),
		Env:    map[string]string{"EMAIL_FROM": "noreply@lab.test", "EMAIL_SERVER": "smtp://127.0.0.1:2525"},
		Inputs: updateUserInputs,
	})
}

func TestUpdateUserPreferenceSchema(t *testing.T) {
	long := strings.Repeat("f", 101)
	inputs := []string{`null`, `"text"`, `{}`, `{"theme": "dark"}`, `{"theme": "light"}`, `{"theme": "auto"}`, `{"theme": "Dark"}`,
		`{"theme": null}`, `{"shareUsageAnalytics": true}`, `{"shareUsageAnalytics": "false"}`, `{"shareUsageAnalytics": null}`,
		`{"extra": 1, "theme": "dark"}`}
	for _, field := range []string{"readableFontFamily", "readableFontSize", "readableLineHeight", "readableLineWidth"} {
		inputs = append(inputs, `{"`+field+`": " x "}`, `{"`+field+`": "`+long+`"}`, `{"`+field+`": " `+long[1:]+` "}`,
			`{"`+field+`": 5}`, `{"`+field+`": null}`)
	}
	zodtest.Compare(t, zodtest.Case{JS: `S.UpdateUserPreferenceSchema`, Go: updateUserPreferenceSchema, Inputs: inputs})
}

func TestLanguagesMatchTheWebApp(t *testing.T) {
	source, err := os.ReadFile("../../../../packages/lib/languages.ts")
	if err != nil {
		t.Fatal(err)
	}
	list := regexp.MustCompile(`(?s)LANGUAGES = \[(.*?)\]`).FindSubmatch(source)
	if list == nil {
		t.Fatal("LANGUAGES not found")
	}
	var want []string
	for _, m := range regexp.MustCompile(`"([^"]+)"`).FindAllSubmatch(list[1], -1) {
		want = append(want, string(m[1]))
	}
	if !slices.Equal(languages, want) {
		t.Fatalf("languages %v, want %v", languages, want)
	}
	if !strings.Contains(string(source), `DEFAULT_LANGUAGE = "`+defaultLanguage+`"`) {
		t.Fatalf("DEFAULT_LANGUAGE is not %q", defaultLanguage)
	}
}

func TestDecodeBase64LikeNode(t *testing.T) {
	// Outputs of Buffer.from(input, "base64") in Node.
	for input, want := range map[string]string{
		"ab:cd": "69b71d", "QUJD\nREVG": "414243444546", "QUJD=REVG": "414243", "QU-_": "414fbf", "QUJ": "4142", "QUJDR": "414243", "": "",
	} {
		if got := hex.EncodeToString(decodeBase64Loose(input)); got != want {
			t.Errorf("%q: %s, want %s", input, got, want)
		}
	}
}

// fakeMailer stands in for mail.Sender and keeps the email change messages.
type fakeMailer struct {
	sent chan mail.EmailChange
}

func (m *fakeMailer) SendVerificationCode(ctx context.Context, to, code string) error { return nil }

func (m *fakeMailer) SendEmailChangeVerification(ctx context.Context, data mail.EmailChange) error {
	m.sent <- data
	return nil
}

func (m *fakeMailer) next(t *testing.T) mail.EmailChange {
	t.Helper()
	select {
	case data := <-m.sent:
		return data
	case <-time.After(5 * time.Second):
		t.Fatal("no email change verification was sent")
		return mail.EmailChange{}
	}
}

// none checks that no message was sent; mail goes out after the response,
// so this waits for the request's background send to have had its chance.
func (m *fakeMailer) none(t *testing.T) {
	t.Helper()
	select {
	case data := <-m.sent:
		t.Fatalf("unexpected email change verification to %s", data.NewEmail)
	case <-time.After(200 * time.Millisecond):
	}
}

func withEmail(e *apitest.Env) *fakeMailer {
	m := &fakeMailer{sent: make(chan mail.EmailChange, 10)}
	e.Deps.Config.EmailFrom = "noreply@lab.test"
	e.Deps.Config.EmailServer = "smtp://127.0.0.1:1"
	e.Deps.Credentials.Mailer = m
	return m
}

func newItemEnv(t *testing.T) *apitest.Env {
	e := apitest.New(t)
	(&Handler{Deps: e.Deps, BaseURL: "http://localhost:3000"}).Register(e.Mux)
	return e
}

type account struct {
	name, username, email, password string
	sessionVersion                  int
	passwordRetries                 int
	unverifiedNewEmail              *string
	image                           *string
	locale                          string
	collectionOrder                 []int32
}

func stored(e *apitest.Env, id int) account {
	e.T.Helper()
	var a account
	var name, email, password *string
	err := e.Deps.Pool.QueryRow(context.Background(), `
		SELECT name, username, email, password, "sessionVersion", "passwordRetries", "unverifiedNewEmail", image, locale, "collectionOrder"
		FROM "User" WHERE id = $1`, id).Scan(&name, &a.username, &email, &password, &a.sessionVersion, &a.passwordRetries,
		&a.unverifiedNewEmail, &a.image, &a.locale, &a.collectionOrder)
	if err != nil {
		e.T.Fatal(err)
	}
	for _, p := range []struct {
		from *string
		to   *string
	}{{name, &a.name}, {email, &a.email}, {password, &a.password}} {
		if p.from != nil {
			*p.to = *p.from
		}
	}
	return a
}

func exists(e *apitest.Env, table string, id int) bool {
	e.T.Helper()
	var found bool
	if err := e.Deps.Pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM "`+table+`" WHERE id = $1)`, id).Scan(&found); err != nil {
		e.T.Fatal(err)
	}
	return found
}

func passwordIs(e *apitest.Env, id int, password string) bool {
	return bcrypt.CompareHashAndPassword([]byte(stored(e, id).password), []byte(password)) == nil
}

// settings is the body the account settings page sends: the account as
// loaded, plus the changes.
func settings(u apitest.User, changes map[string]any) map[string]any {
	body := map[string]any{"username": u.Username, "email": u.Email}
	for k, v := range changes {
		body[k] = v
	}
	return body
}

func putUser(e *apitest.Env, u apitest.User, changes map[string]any) *apitest.Response {
	return e.Request("PUT", fmt.Sprintf("/api/v1/users/%d", u.ID), settings(u, changes), u.Token)
}

func deleteUser(e *apitest.Env, u apitest.User, password string) *apitest.Response {
	return e.Request("DELETE", fmt.Sprintf("/api/v1/users/%d", u.ID), map[string]any{"password": password}, u.Token)
}

func failPrompts(t *testing.T, e *apitest.Env, u apitest.User, count int) {
	t.Helper()
	for i := range count {
		expect(t, deleteUser(e, u, fmt.Sprintf("wrong-password-%d", i)), 401, "Invalid credentials.")
	}
}

const newPassword = "N3w-battery-staple"

var waitMessage = regexp.MustCompile(`^Too many incorrect passwords\. Please try again in \d+ seconds?\.$`)

func expectWait(t *testing.T, res *apitest.Response) {
	t.Helper()
	if message, _ := res.Response().(string); res.Code != 429 || !waitMessage.MatchString(message) {
		t.Fatalf("got %d %s, want 429 and the wait message", res.Code, res.Body)
	}
}

// sessions are one of each kind of token: an API key, an app session and a web session.
func sessions(e *apitest.Env, userID int) map[string]string {
	e.T.Helper()
	ctx := context.Background()
	out := map[string]string{"web": e.TokenFor(userID)}
	for kind, isSession := range map[string]bool{"key": false, "app": true} {
		jti := nextauth.NewUUID()
		_, err := e.Deps.Pool.Exec(ctx, `
			INSERT INTO "AccessToken" (name, "userId", token, "isSession", expires, "createdAt", "updatedAt")
			VALUES ($1, $2, $3, $4, now() + interval '1 day', now(), now())`, kind+"-"+jti[:8], userID, jti, isSession)
		if err != nil {
			e.T.Fatal(err)
		}
		token, err := e.Codec.Encode(nextauth.Token{"id": userID, "sub": userID, "jti": jti}, time.Hour)
		if err != nil {
			e.T.Fatal(err)
		}
		out[kind] = token
	}
	return out
}

func signedIn(e *apitest.Env, token string) bool {
	return e.Request("GET", "/api/v1/users/me", nil, token).Code == 200
}

func cookieHeader(cookies map[string]string) http.Header {
	parts := make([]string, 0, len(cookies))
	for name, value := range cookies {
		parts = append(parts, name+"="+value)
	}
	return http.Header{"Cookie": {strings.Join(parts, "; ")}}
}

const sessionCookie = "next-auth.session-token"

func signedInWithCookies(e *apitest.Env, cookies map[string]string) bool {
	return e.Request("GET", "/api/v1/users/me", nil, "", cookieHeader(cookies)).Code == 200
}

// applySetCookies updates a cookie jar like a browser.
func applySetCookies(jar map[string]string, res *apitest.Response) map[string]string {
	next := map[string]string{}
	for k, v := range jar {
		next[k] = v
	}
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if c.MaxAge < 0 {
			delete(next, c.Name)
		} else {
			next[c.Name] = c.Value
		}
	}
	return next
}

func setsSessionCookie(res *apitest.Response) bool {
	for _, c := range (&http.Response{Header: res.Header}).Cookies() {
		if strings.HasPrefix(c.Name, sessionCookie) && c.MaxAge >= 0 {
			return true
		}
	}
	return false
}

func TestGetUserByID(t *testing.T) {
	e := newItemEnv(t)
	u := e.User("get")
	other := e.User("get-other")
	path := fmt.Sprintf("/api/v1/users/%d", u.ID)

	expect(t, e.Request("GET", "/api/v1/users/abc", nil, u.Token), 400, "Invalid request.")
	expect(t, e.Request("GET", "/api/v1/users/0", nil, ""), 400, "Invalid request.")
	expect(t, e.Request("GET", path, nil, ""), 401, "You must be logged in.")
	expect(t, e.Request("GET", path, nil, other.Token), 401, "Permission denied.")

	res := e.Request("GET", path, nil, u.Token)
	body := object(t, res)
	if res.Code != 200 || body["id"] != float64(u.ID) || body["hasPassword"] != true {
		t.Fatalf("got %d %s", res.Code, res.Body)
	}
	if _, ok := body["password"]; ok {
		t.Fatal("the password hash was sent")
	}
	if sections, _ := body["dashboardSections"].([]any); sections == nil {
		t.Fatalf("no dashboardSections: %s", res.Body)
	}

	// The admin may ask for anyone, and gets their own account, as before.
	e.Deps.Config.AdminID = float64(other.ID)
	res = e.Request("GET", path, nil, other.Token)
	if res.Code != 200 || object(t, res)["id"] != float64(other.ID) {
		t.Fatalf("admin: got %d %s", res.Code, res.Body)
	}
}

func TestUpdateUserByID(t *testing.T) {
	e := newItemEnv(t)

	t.Run("permission, demo and validation", func(t *testing.T) {
		u := e.User("put-checks")
		other := e.User("put-checks-other")
		expect(t, e.Request("PUT", fmt.Sprintf("/api/v1/users/%d", other.ID), settings(u, nil), u.Token), 401, "Permission denied.")
		expect(t, e.Request("PUT", fmt.Sprintf("/api/v1/users/%d", u.ID), map[string]any{}, u.Token), 400,
			"Error: Invalid input: expected string, received undefined [username]")
		e.Deps.Config.Public.Demo = true
		expect(t, putUser(e, u, nil), 400, "This action is disabled because this is a read-only demo of LinkVault.")
		e.Deps.Config.Public.Demo = false
	})

	t.Run("saves the settings", func(t *testing.T) {
		u := e.User("put-save")
		res := putUser(e, u, map[string]any{
			"name": " Jane ", "locale": "de", "collectionOrder": []any{3, 1, 3, 2}, "linksRouteTo": "PDF",
			"archiveAsPDF": false, "preventDuplicateLinks": true, "image": "https://example.com/a.png", "chatRecall": false,
		})
		body := object(t, res)
		if res.Code != 200 || body["name"] != "Jane" || body["locale"] != "de" || body["linksRouteTo"] != "PDF" ||
			body["archiveAsPDF"] != false || body["preventDuplicateLinks"] != true || body["hasPassword"] != true ||
			body["chatRecall"] != false ||
			!strings.HasPrefix(body["image"].(string), "https://example.com/a.png?") {
			t.Fatalf("got %d %s", res.Code, res.Body)
		}
		if order := stored(e, u.ID).collectionOrder; !slices.Equal(order, []int32{3, 1, 2}) {
			t.Fatalf("collectionOrder %v", order)
		}

		// An unknown locale falls back to English; a missing image clears it; null clears the name.
		res = putUser(e, u, map[string]any{"locale": "xx", "name": nil})
		body = object(t, res)
		if res.Code != 200 || body["locale"] != "en" || body["image"] != "" || body["name"] != nil {
			t.Fatalf("got %d %s", res.Code, res.Body)
		}
		if a := stored(e, u.ID); a.image == nil || *a.image != "" || a.name != "" {
			t.Fatalf("stored %+v", a)
		}
	})

	t.Run("refuses a taken username", func(t *testing.T) {
		u := e.User("put-taker")
		taken := e.User("put-taken")
		expect(t, putUser(e, u, map[string]any{"username": strings.ToUpper(taken.Username)}), 400, "Username is taken.")
	})

	t.Run("uploads and removes the avatar", func(t *testing.T) {
		u := e.User("put-avatar")
		file := filepath.Join(e.Deps.Config.Storage.Dir, fmt.Sprintf("uploads/avatar/%d.jpg", u.ID))

		res := putUser(e, u, map[string]any{"image": "data:image/jpeg;base64,/9j/4AAQ"})
		if image := object(t, res)["image"].(string); res.Code != 200 || !strings.HasPrefix(image, fmt.Sprintf("uploads/avatar/%d.jpg?", u.ID)) {
			t.Fatalf("got %d %s", res.Code, res.Body)
		}
		if data, err := os.ReadFile(file); err != nil || hex.EncodeToString(data) != "ffd8ffe00010" {
			t.Fatalf("avatar %x, %v", data, err)
		}

		// Bigger than any body the route accepts, so checked on the controller.
		h := &Handler{Deps: e.Deps}
		big := settings(u, map[string]any{"image": "data:image/jpeg;base64," + strings.Repeat("A", maxAvatarLength)})
		if status, response, err := h.updateUserByID(context.Background(), u.ID, big); status != 400 || response != avatarTooLarge || err != nil {
			t.Fatalf("got %d %v %v", status, response, err)
		}

		if res := putUser(e, u, map[string]any{"image": ""}); res.Code != 200 || object(t, res)["image"] != "" {
			t.Fatalf("got %d %s", res.Code, res.Body)
		}
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatalf("avatar still there: %v", err)
		}
	})

	t.Run("an account without a password can't change it", func(t *testing.T) {
		u := e.User("put-nopass", apitest.UserOptions{NoPassword: true})
		expect(t, putUser(e, u, map[string]any{"oldPassword": apitest.Password, "newPassword": newPassword}), 400, noPassword)
	})

	t.Run("needs both passwords", func(t *testing.T) {
		u := e.User("put-fields")
		expect(t, putUser(e, u, map[string]any{"newPassword": newPassword}), 400, "Please fill out all the fields.")
	})
}

func TestPasswordChange(t *testing.T) {
	e := newItemEnv(t)

	t.Run("checks the old password", func(t *testing.T) {
		u := e.User("change")
		expect(t, putUser(e, u, map[string]any{"oldPassword": "wrong-password", "newPassword": newPassword}), 400, "Old password is incorrect.")
		expect(t, putUser(e, u, map[string]any{"oldPassword": apitest.Password, "newPassword": apitest.Password}), 400,
			"New password must be different from the old password.")
		res := putUser(e, u, map[string]any{"oldPassword": apitest.Password, "newPassword": newPassword})
		if res.Code != 200 || !passwordIs(e, u.ID, newPassword) {
			t.Fatalf("got %d %s", res.Code, res.Body)
		}
	})

	t.Run("revokes every session of the user, and only of that user", func(t *testing.T) {
		u := e.User("revoke")
		other := e.User("revoke-other")
		mine, theirs := sessions(e, u.ID), sessions(e, other.ID)

		res := putUser(e, u, map[string]any{"oldPassword": apitest.Password, "newPassword": newPassword})
		if res.Code != 200 || setsSessionCookie(res) {
			t.Fatalf("got %d %s %v", res.Code, res.Body, res.Header)
		}
		// The response is the account as updated, before the sessions were revoked.
		if body := object(t, res); body["sessionVersion"] != float64(0) || body["passwordRetries"] != float64(0) {
			t.Fatalf("got %s", res.Body)
		}
		if a := stored(e, u.ID); a.sessionVersion != 1 {
			t.Fatalf("sessionVersion %d", a.sessionVersion)
		}
		for kind, token := range mine {
			if signedIn(e, token) {
				t.Errorf("%s still signed in", kind)
			}
		}
		for kind, token := range theirs {
			if !signedIn(e, token) {
				t.Errorf("other user's %s signed out", kind)
			}
		}

		// Sessions created afterwards work.
		after, err := e.Codec.Encode(nextauth.Token{"id": u.ID, "sub": u.ID, "sessionId": nextauth.NewUUID(), "sessionVersion": 1}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if !signedIn(e, after) {
			t.Fatal("a session from after the change is refused")
		}
	})

	t.Run("signs no one out when the old password is wrong or the profile changes", func(t *testing.T) {
		u := e.User("keep")
		mine := sessions(e, u.ID)
		expect(t, putUser(e, u, map[string]any{"oldPassword": "wrong-password-789", "newPassword": newPassword}), 400, "Old password is incorrect.")
		if res := putUser(e, u, map[string]any{"name": "Renamed"}); res.Code != 200 {
			t.Fatalf("got %d %s", res.Code, res.Body)
		}
		for kind, token := range mine {
			if !signedIn(e, token) {
				t.Errorf("%s signed out", kind)
			}
		}
	})

	t.Run("gives the browser that changed it a new cookie and rejects copies of the old one", func(t *testing.T) {
		u := e.User("cookie")
		browser := e.TokenFor(u.ID)
		jar := map[string]string{sessionCookie: browser}

		res := e.Request("PUT", fmt.Sprintf("/api/v1/users/%d", u.ID),
			settings(u, map[string]any{"oldPassword": apitest.Password, "newPassword": newPassword}), "", cookieHeader(jar))
		if res.Code != 200 {
			t.Fatalf("got %d %s", res.Code, res.Body)
		}
		next := applySetCookies(jar, res)
		before, _ := e.Codec.Decode(browser)
		after, err := e.Codec.Decode(next[sessionCookie])
		if err != nil {
			t.Fatal(err)
		}
		if after.String("sessionId") != before.String("sessionId") || after.SessionVersion() != 1 || after.UserID() != u.ID {
			t.Fatalf("new session %v", after)
		}
		if !signedInWithCookies(e, next) || signedInWithCookies(e, jar) {
			t.Fatal("want the new cookie signed in and the old one signed out")
		}
	})

	t.Run("keeps a browser signed in when its session cookie is split into chunks", func(t *testing.T) {
		u := e.User("chunks")
		browser, err := e.Codec.Encode(nextauth.Token{"id": u.ID, "sub": u.ID, "picture": "data:image/jpeg;base64, " + strings.Repeat("A", 3000),
			"sessionId": nextauth.NewUUID(), "sessionVersion": 0}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		jar := map[string]string{}
		for i := 0; len(browser) > 0; i++ {
			n := min(3933, len(browser))
			jar[fmt.Sprintf("%s.%d", sessionCookie, i)] = browser[:n]
			browser = browser[n:]
		}
		if len(jar) != 2 || !signedInWithCookies(e, jar) {
			t.Fatalf("chunked jar %d, signed in %v", len(jar), signedInWithCookies(e, jar))
		}

		res := e.Request("PUT", fmt.Sprintf("/api/v1/users/%d", u.ID),
			settings(u, map[string]any{"oldPassword": apitest.Password, "newPassword": newPassword}), "", cookieHeader(jar))
		if res.Code != 200 || !signedInWithCookies(e, applySetCookies(jar, res)) {
			t.Fatalf("got %d %s", res.Code, res.Body)
		}
	})

	t.Run("no new cookie for a wrong password or a profile update", func(t *testing.T) {
		u := e.User("cookie-none")
		jar := map[string]string{sessionCookie: e.TokenFor(u.ID)}
		for _, changes := range []map[string]any{{"oldPassword": "wrong-password-789", "newPassword": newPassword}, {"name": "New"}} {
			res := e.Request("PUT", fmt.Sprintf("/api/v1/users/%d", u.ID), settings(u, changes), "", cookieHeader(jar))
			if setsSessionCookie(res) {
				t.Fatalf("%v: got a cookie", changes)
			}
		}
		if !signedInWithCookies(e, jar) {
			t.Fatal("signed out")
		}
	})
}

// Ports passwordRetryRoutes.integration.test.ts and the prompt cases of
// passwordRetries.integration.test.ts; the limit itself is tested in auth.
func TestPasswordPromptRetries(t *testing.T) {
	e := newItemEnv(t)

	t.Run("deleting the account works on the right password after a few wrong ones", func(t *testing.T) {
		u := e.User("delete-typos")
		failPrompts(t, e, u, 3)
		expect(t, deleteUser(e, u, apitest.Password), 200, "User account and all related data deleted successfully.")
		if exists(e, "User", u.ID) {
			t.Fatal("not deleted")
		}
	})

	t.Run("refuses the old password prompt after 15 wrong passwords", func(t *testing.T) {
		u := e.User("prompt")
		for i := range 15 {
			expect(t, putUser(e, u, map[string]any{"oldPassword": fmt.Sprintf("wrong-pass-%d", i), "newPassword": newPassword}), 400, nil)
		}
		expectWait(t, putUser(e, u, map[string]any{"oldPassword": apitest.Password, "newPassword": newPassword}))
	})

	t.Run("changing the password answers 429 and saves nothing else from the request", func(t *testing.T) {
		u := e.User("change-throttled")
		failPrompts(t, e, u, 15)
		res := putUser(e, u, map[string]any{"name": "Renamed", "oldPassword": apitest.Password, "newPassword": newPassword})
		expectWait(t, res)
		if setsSessionCookie(res) {
			t.Fatal("got a session cookie")
		}
		a := stored(e, u.ID)
		if a.name != "" || a.sessionVersion != 0 || !passwordIs(e, u.ID, apitest.Password) {
			t.Fatalf("stored %+v", a)
		}
		if !signedIn(e, u.Token) {
			t.Fatal("the session that sent it was signed out")
		}
	})

	t.Run("changing the email answers 429 and sends no confirmation", func(t *testing.T) {
		u := e.User("email-throttled")
		failPrompts(t, e, u, 15)
		expectWait(t, putUser(e, u, map[string]any{"email": "new-" + u.Email, "password": apitest.Password}))
		if a := stored(e, u.ID); a.email != u.Email || a.unverifiedNewEmail != nil {
			t.Fatalf("stored %+v", a)
		}
	})

	t.Run("deleting the account answers 429 and keeps the account and its collections", func(t *testing.T) {
		u := e.User("delete-throttled")
		collection := createCollection(e, u.ID)
		failPrompts(t, e, u, 15)
		expectWait(t, deleteUser(e, u, apitest.Password))
		if !exists(e, "User", u.ID) || !exists(e, "Collection", collection) {
			t.Fatal("deleted")
		}
	})

	t.Run("counts wrong passwords from every prompt toward one limit", func(t *testing.T) {
		u := e.User("prompt-count")
		for i := range 10 {
			expect(t, putUser(e, u, map[string]any{"email": "new-" + u.Email, "password": fmt.Sprintf("wrong-pass-%d", i)}), 400, "Password is incorrect.")
		}
		failPrompts(t, e, u, 5)
		expectWait(t, putUser(e, u, map[string]any{"oldPassword": apitest.Password, "newPassword": newPassword}))
	})

	t.Run("keeps the count when other settings are saved", func(t *testing.T) {
		u := e.User("other-settings")
		failPrompts(t, e, u, 15)
		if res := putUser(e, u, map[string]any{"name": "Renamed"}); res.Code != 200 {
			t.Fatalf("got %d %s", res.Code, res.Body)
		}
		if a := stored(e, u.ID); a.passwordRetries != 15 {
			t.Fatalf("passwordRetries %d", a.passwordRetries)
		}
	})

	t.Run("a new password starts the count over", func(t *testing.T) {
		u := e.User("count-reset")
		failPrompts(t, e, u, 3)
		if res := putUser(e, u, map[string]any{"oldPassword": apitest.Password, "newPassword": newPassword}); res.Code != 200 {
			t.Fatalf("got %d %s", res.Code, res.Body)
		}
		if a := stored(e, u.ID); a.passwordRetries != 0 {
			t.Fatalf("passwordRetries %d", a.passwordRetries)
		}
	})
}

func createCollection(e *apitest.Env, ownerID int) int {
	e.T.Helper()
	var id int
	err := e.Deps.Pool.QueryRow(context.Background(), `
		INSERT INTO "Collection" (name, "ownerId", "createdById", "createdAt", "updatedAt") VALUES ('Keep me', $1, $1, now(), now()) RETURNING id`,
		ownerID).Scan(&id)
	if err != nil {
		e.T.Fatal(err)
	}
	return id
}

func verificationToken(e *apitest.Env, identifier string) (token string, count int) {
	e.T.Helper()
	err := e.Deps.Pool.QueryRow(context.Background(), `
		SELECT coalesce(max(token), ''), count(*) FROM "VerificationToken" WHERE identifier = $1 AND expires > now() + interval '23 hours'`,
		identifier).Scan(&token, &count)
	if err != nil {
		e.T.Fatal(err)
	}
	return token, count
}

// Ports emailChange.integration.test.ts up to the verification link, which
// /api/v1/auth/verify-email (internal/auth) opens.
func TestEmailChange(t *testing.T) {
	e := newItemEnv(t)
	mailer := withEmail(e)

	// An account stored with capitals, as from before emails were lowercased.
	capsUser := func(label string) apitest.User {
		u := e.User(label)
		u.Email = "Caps." + u.Email
		e.Exec(`UPDATE "User" SET email = $2 WHERE id = $1`, u.ID, u.Email)
		e.T.Cleanup(func() {
			e.Deps.Pool.Exec(context.Background(), `DELETE FROM "VerificationToken" WHERE identifier = $1`, u.Email)
		})
		return u
	}
	cleanTokens := func(u apitest.User) {
		e.T.Cleanup(func() {
			e.Deps.Pool.Exec(context.Background(), `DELETE FROM "VerificationToken" WHERE identifier = $1`, u.Email)
		})
	}

	for _, caps := range []bool{true, false} {
		newUser := func(label string) apitest.User {
			if caps {
				return capsUser("caps-" + label)
			}
			u := e.User(label)
			cleanTokens(u)
			return u
		}

		t.Run(fmt.Sprintf("caps %v: saves other settings without asking for the password", caps), func(t *testing.T) {
			u := newUser("name")
			if res := putUser(e, u, map[string]any{"name": "Renamed"}); res.Code != 200 {
				t.Fatalf("got %d %s", res.Code, res.Body)
			}
			if a := stored(e, u.ID); a.name != "Renamed" || a.email != u.Email || a.unverifiedNewEmail != nil {
				t.Fatalf("stored %+v", a)
			}
			mailer.none(t)
		})

		t.Run(fmt.Sprintf("caps %v: changes the password", caps), func(t *testing.T) {
			u := newUser("newpass")
			if res := putUser(e, u, map[string]any{"oldPassword": apitest.Password, "newPassword": newPassword}); res.Code != 200 {
				t.Fatalf("got %d %s", res.Code, res.Body)
			}
			if a := stored(e, u.ID); a.sessionVersion != 1 || !passwordIs(e, u.ID, newPassword) {
				t.Fatalf("stored %+v", a)
			}
		})

		t.Run(fmt.Sprintf("caps %v: sends the verification for a new email", caps), func(t *testing.T) {
			u := newUser("change")
			newEmail := "NEW-" + u.Username + "@lab.test"
			if res := putUser(e, u, map[string]any{"email": newEmail, "password": apitest.Password, "name": " Jane "}); res.Code != 200 {
				t.Fatalf("got %d %s", res.Code, res.Body)
			}
			message := mailer.next(t)
			token, count := verificationToken(e, u.Email)
			want := mail.EmailChange{User: "Jane", BaseURL: "http://localhost:3000", OldEmail: u.Email, NewEmail: strings.ToLower(newEmail),
				URL: "http://localhost:3000/auth/verify-email?token=" + token}
			if message != want || count != 1 || len(token) != 64 {
				t.Fatalf("sent %+v with %d tokens, want %+v", message, count, want)
			}
			// Nothing changes until the new address is verified.
			if a := stored(e, u.ID); a.email != u.Email || a.unverifiedNewEmail == nil || *a.unverifiedNewEmail != strings.ToLower(newEmail) {
				t.Fatalf("stored %+v", a)
			}

			// A second request replaces the first one's token.
			if res := putUser(e, u, map[string]any{"email": "other-" + strings.ToLower(newEmail), "password": apitest.Password}); res.Code != 200 {
				t.Fatalf("got %d %s", res.Code, res.Body)
			}
			second := mailer.next(t)
			if again, count := verificationToken(e, u.Email); count != 1 || again == token || second.User != "Jane" {
				t.Fatalf("tokens %d, same %v, greeting %q", count, again == token, second.User)
			}
		})

		t.Run(fmt.Sprintf("caps %v: still needs the right password", caps), func(t *testing.T) {
			u := newUser("password")
			newEmail := "other-" + u.Username + "@lab.test"
			expect(t, putUser(e, u, map[string]any{"email": newEmail}), 400, "Invalid password.")
			expect(t, putUser(e, u, map[string]any{"email": newEmail, "password": "wrong-password"}), 400, "Password is incorrect.")
			mailer.none(t)
			if a := stored(e, u.ID); a.unverifiedNewEmail != nil {
				t.Fatalf("stored %+v", a)
			}
		})
	}

	t.Run("an email stored with capitals can be retyped in lowercase, which is verified like any change", func(t *testing.T) {
		u := capsUser("caps-retype")
		if res := putUser(e, u, map[string]any{"email": strings.ToLower(u.Email), "password": apitest.Password}); res.Code != 200 {
			t.Fatalf("got %d %s", res.Code, res.Body)
		}
		if message := mailer.next(t); message.NewEmail != strings.ToLower(u.Email) {
			t.Fatalf("sent to %s", message.NewEmail)
		}
	})

	t.Run("a lowercase email typed with capitals is unchanged", func(t *testing.T) {
		u := e.User("lower-same")
		res := putUser(e, u, map[string]any{"email": strings.ToUpper(u.Email), "name": "Renamed"})
		if res.Code != 200 {
			t.Fatalf("got %d %s", res.Code, res.Body)
		}
		if a := stored(e, u.ID); a.email != u.Email || a.unverifiedNewEmail != nil {
			t.Fatalf("stored %+v", a)
		}
		mailer.none(t)
	})

	t.Run("refuses a new email another account already has", func(t *testing.T) {
		taken := e.User("lower-taken")
		u := e.User("lower-taker")
		expect(t, putUser(e, u, map[string]any{"email": taken.Email, "password": apitest.Password}), 400, "Email is taken.")
		mailer.none(t)
	})
}

// Without email, a changed address is still recorded for verification, as
// in the Next.js controller; no mail can go out.
func TestEmailChangeWithoutEmail(t *testing.T) {
	e := newItemEnv(t)
	u := e.User("email-off")
	t.Cleanup(func() {
		e.Deps.Pool.Exec(context.Background(), `DELETE FROM "VerificationToken" WHERE identifier = $1`, u.Email)
	})
	expect(t, putUser(e, u, map[string]any{"email": "new-" + u.Email, "password": "wrong-password"}), 400, "Password is incorrect.")
	if res := putUser(e, u, map[string]any{"email": "new-" + u.Email, "password": apitest.Password}); res.Code != 200 {
		t.Fatalf("got %d %s", res.Code, res.Body)
	}
	if a := stored(e, u.ID); a.email != u.Email || a.unverifiedNewEmail == nil || *a.unverifiedNewEmail != "new-"+u.Email {
		t.Fatalf("stored %+v", a)
	}
	if _, count := verificationToken(e, u.Email); count != 1 {
		t.Fatalf("%d tokens", count)
	}
}

func TestDeleteUserByID(t *testing.T) {
	e := newItemEnv(t)

	t.Run("checks the password and removes the account with its files", func(t *testing.T) {
		u := e.User("delete")
		collection := createCollection(e, u.ID)
		ctx := context.Background()
		files := []string{fmt.Sprintf("archives/%d/1.pdf", collection), fmt.Sprintf("archives/preview/%d/1.jpeg", collection),
			fmt.Sprintf("uploads/avatar/%d.jpg", u.ID)}
		for _, f := range files {
			if err := e.Deps.Storage.CreateFolder(ctx, filepath.Dir(f)); err != nil {
				t.Fatal(err)
			}
			if err := e.Deps.Storage.Write(ctx, f, []byte("x")); err != nil {
				t.Fatal(err)
			}
		}

		expect(t, deleteUser(e, u, "wrong-password"), 401, "Invalid credentials.")
		expect(t, e.Request("DELETE", fmt.Sprintf("/api/v1/users/%d", u.ID), nil, u.Token), 401, "Invalid credentials.")
		if !exists(e, "User", u.ID) {
			t.Fatal("deleted")
		}

		expect(t, deleteUser(e, u, apitest.Password), 200, "User account and all related data deleted successfully.")
		if exists(e, "User", u.ID) || exists(e, "Collection", collection) {
			t.Fatal("not deleted")
		}
		for _, f := range files {
			if found, _ := e.Deps.Storage.Exists(ctx, f); found {
				t.Errorf("%s is still there", f)
			}
		}
	})

	t.Run("only the account itself, with a password", func(t *testing.T) {
		u := e.User("delete-other")
		other := e.User("delete-target")
		expect(t, e.Request("DELETE", fmt.Sprintf("/api/v1/users/%d", other.ID), map[string]any{"password": apitest.Password}, u.Token),
			401, "Permission denied.")
		nopass := e.User("delete-nopass", apitest.UserOptions{NoPassword: true})
		expect(t, deleteUser(e, nopass, ""), 401, noPassword)
		e.Deps.Config.Public.Demo = true
		expect(t, deleteUser(e, u, apitest.Password), 400, "This action is disabled because this is a read-only demo of LinkVault.")
		e.Deps.Config.Public.Demo = false
	})

	t.Run("the admin deletes anyone without a password", func(t *testing.T) {
		admin := e.User("delete-admin")
		target := e.User("delete-by-admin")
		e.Deps.Config.AdminID = float64(admin.ID)
		defer func() { e.Deps.Config.AdminID = 1 }()
		expect(t, e.Request("DELETE", fmt.Sprintf("/api/v1/users/%d", target.ID), nil, admin.Token), 200,
			"User account and all related data deleted successfully.")
		if exists(e, "User", target.ID) {
			t.Fatal("not deleted")
		}
	})

	t.Run("a token of a deleted account", func(t *testing.T) {
		u := e.User("delete-gone")
		e.Exec(`DELETE FROM "User" WHERE id = $1`, u.ID)
		expect(t, deleteUser(e, u, apitest.Password), 404, "Invalid credentials.")
	})
}

// Ports the preference cases of usageAnalytics.integration.test.ts.
func TestUpdateUserPreference(t *testing.T) {
	e := newItemEnv(t)
	put := func(u apitest.User, id int, body any) *apitest.Response {
		return e.Request("PUT", fmt.Sprintf("/api/v1/users/%d/preference", id), body, u.Token)
	}
	analytics := func(id int) bool {
		var on bool
		if err := e.Deps.Pool.QueryRow(context.Background(), `SELECT "shareUsageAnalytics" FROM "User" WHERE id = $1`, id).Scan(&on); err != nil {
			t.Fatal(err)
		}
		return on
	}

	t.Run("turns usage analytics off and back on", func(t *testing.T) {
		u := e.User("pref")
		for _, on := range []bool{false, true} {
			res := put(u, u.ID, map[string]any{"shareUsageAnalytics": on})
			body := object(t, res)
			if res.Code != 200 || body["shareUsageAnalytics"] != on || analytics(u.ID) != on {
				t.Fatalf("got %d %s", res.Code, res.Body)
			}
			if _, ok := body["hasPassword"]; ok {
				t.Fatal("hasPassword in the response")
			}
			if _, ok := body["dashboardSections"]; !ok {
				t.Fatal("no dashboardSections")
			}
		}
	})

	t.Run("leaves the setting alone when another preference changes", func(t *testing.T) {
		u := e.User("pref-other")
		res := put(u, u.ID, map[string]any{"theme": "light", "readableFontSize": " 18px "})
		body := object(t, res)
		if res.Code != 200 || body["theme"] != "light" || body["readableFontSize"] != "18px" || !analytics(u.ID) {
			t.Fatalf("got %d %s", res.Code, res.Body)
		}
	})

	t.Run("doesn't let one user change another user's setting", func(t *testing.T) {
		u := e.User("pref-denied")
		other := e.User("pref-target")
		expect(t, put(u, other.ID, map[string]any{"shareUsageAnalytics": false}), 401, "Permission denied.")
		if !analytics(other.ID) {
			t.Fatal("changed")
		}
	})

	t.Run("rejects a value that isn't true or false", func(t *testing.T) {
		u := e.User("pref-invalid")
		expect(t, put(u, u.ID, map[string]any{"shareUsageAnalytics": "false"}), 400,
			"Error: Invalid input: expected boolean, received string [shareUsageAnalytics]")
		if !analytics(u.ID) {
			t.Fatal("changed")
		}
	})

	t.Run("invalid id, signed out and demo", func(t *testing.T) {
		u := e.User("pref-checks")
		expect(t, put(u, 0, map[string]any{}), 400, "Invalid request.")
		expect(t, e.Request("PUT", fmt.Sprintf("/api/v1/users/%d/preference", u.ID), map[string]any{}, ""), 401, "You must be logged in.")
		e.Deps.Config.Public.Demo = true
		expect(t, put(u, u.ID, map[string]any{}), 400, "This action is disabled because this is a read-only demo of LinkVault.")
		e.Deps.Config.Public.Demo = false
	})
}

// Parallel email change requests leave exactly one valid token.
func TestParallelEmailChanges(t *testing.T) {
	e := newItemEnv(t)
	mailer := withEmail(e)
	u := e.User("parallel-email")
	t.Cleanup(func() {
		e.Deps.Pool.Exec(context.Background(), `DELETE FROM "VerificationToken" WHERE identifier = $1`, u.Email)
	})
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Go(func() {
			putUser(e, u, map[string]any{"email": fmt.Sprintf("new%d-%s", i, u.Email), "password": apitest.Password})
		})
	}
	wg.Wait()
	for range 5 {
		mailer.next(t)
	}
	if _, count := verificationToken(e, u.Email); count != 1 {
		t.Fatalf("%d tokens", count)
	}
}

func TestUniqueIDsLikePrisma(t *testing.T) {
	// What the Next.js route stored for these orders.
	for _, c := range []struct {
		in   []any
		want []int32
	}{
		{[]any{3.0, 1.0, 3.0, 2.0}, []int32{3, 1, 2}},
		{[]any{1.7}, []int32{1}},
		{[]any{-1.5}, []int32{-1}},
		{[]any{2.5, 2.0}, []int32{2, 2}},
		{[]any{2147483647.5}, []int32{2147483647}},
		{[]any{0.1, 0.9}, []int32{0, 0}},
	} {
		if got, err := uniqueIDs(c.in); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%v: %v %v, want %v", c.in, got, err, c.want)
		}
	}
	for _, in := range []float64{2147483648, -2147483649, 1e300} {
		if _, err := uniqueIDs([]any{in}); err == nil {
			t.Errorf("%v accepted", in)
		}
	}
}
