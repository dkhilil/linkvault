package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hankeybannister/linkvault/apps/server/internal/nextauth"
)

// browser keeps cookies across requests like a browser does.
type browser struct {
	a   *app
	jar map[string]string
}

func newBrowser(a *app) *browser { return &browser{a: a, jar: map[string]string{}} }

func (b *browser) send(r *http.Request) *httptest.ResponseRecorder {
	for name, value := range b.jar {
		r.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	rec := b.a.serve(r)
	for _, c := range (&http.Response{Header: rec.Header()}).Cookies() {
		if c.MaxAge < 0 {
			delete(b.jar, c.Name)
		} else {
			b.jar[c.Name] = c.Value
		}
	}
	return rec
}

func (b *browser) post(path string, form map[string]string) *httptest.ResponseRecorder {
	values := url.Values{}
	for k, v := range form {
		values.Set(k, v)
	}
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return b.send(r)
}

func (b *browser) csrf() string {
	b.a.t.Helper()
	rec := b.send(httptest.NewRequest(http.MethodGet, "/api/v1/auth/csrf", nil))
	token, _ := responseOf(b.a.t, rec)["csrfToken"].(string)
	if rec.Code != http.StatusOK || token == "" {
		b.a.t.Fatalf("csrf: %d %s", rec.Code, rec.Body)
	}
	return token
}

// signIn posts what the login page's signIn("credentials") sends.
func (b *browser) signIn(username, password string) *httptest.ResponseRecorder {
	return b.post("/api/v1/auth/callback/credentials", map[string]string{
		"username": username, "password": password, "csrfToken": b.csrf(), "callbackUrl": "/", "json": "true",
	})
}

func (b *browser) signOut() *httptest.ResponseRecorder {
	return b.post("/api/v1/auth/signout", map[string]string{"csrfToken": b.csrf(), "callbackUrl": "/", "json": "true"})
}

func (b *browser) session() (map[string]any, *httptest.ResponseRecorder) {
	b.a.t.Helper()
	rec := b.send(httptest.NewRequest(http.MethodGet, "/api/v1/auth/session", nil))
	if rec.Code != http.StatusOK {
		b.a.t.Fatalf("session: %d %s", rec.Code, rec.Body)
	}
	return responseOf(b.a.t, rec), rec
}

// request is a request with the browser's cookies.
func (b *browser) request() *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	for name, value := range b.jar {
		r.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	return r
}

// sessionToken is the session cookie the browser holds, joined from its chunks.
func (b *browser) sessionToken() string { return b.a.cookies.SessionToken(b.request()) }

func (b *browser) claims() nextauth.Token {
	b.a.t.Helper()
	claims, err := b.a.codec.Decode(b.sessionToken())
	if err != nil {
		b.a.t.Fatalf("session cookie: %v", err)
	}
	return claims
}

// webLoginError is the error signIn() hands the login page, "" when it signed in.
func webLoginError(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	location, _ := responseOf(t, rec)["url"].(string)
	u, err := url.Parse(location)
	if err != nil || location == "" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return u.Query().Get("error")
}

func setsSessionCookie(rec *httptest.ResponseRecorder) bool {
	for _, c := range (&http.Response{Header: rec.Header()}).Cookies() {
		if strings.HasPrefix(c.Name, "next-auth.session-token") && c.MaxAge >= 0 {
			return true
		}
	}
	return false
}

func clearsSessionCookie(rec *httptest.ResponseRecorder) bool {
	cleared := false
	for _, c := range (&http.Response{Header: rec.Header()}).Cookies() {
		if strings.HasPrefix(c.Name, "next-auth.session-token") {
			if c.MaxAge >= 0 {
				return false
			}
			cleared = true
		}
	}
	return cleared
}

// next-auth's default redirect callback: paths starting with / are put on
// this origin (so even //host stays here), URLs of this origin are kept.
func TestCallbackURL(t *testing.T) {
	h := &Web{AuthURL: &url.URL{Scheme: "http", Host: "127.0.0.1:3000", Path: "/api/v1/auth"}}
	cases := map[string]string{
		"":                                 origin,
		"/":                                origin + "/",
		"/dashboard?tab=links#top":         origin + "/dashboard?tab=links#top",
		"http://127.0.0.1:3000/collection": "http://127.0.0.1:3000/collection",
		"//evil.example.com/x":             origin + "//evil.example.com/x",
		"https://evil.example.com/":        origin,
		"http://127.0.0.1:3001/":           origin,
		"https://127.0.0.1:3000/":          origin,
		"http://127.0.0.1:3000.evil.com/":  origin,
		"javascript:alert(1)":              origin,
		"dashboard":                        origin,
	}
	for callback, want := range cases {
		if got := h.callbackURL(callback); got != want {
			t.Errorf("callbackURL(%q) = %q, want %q", callback, got, want)
		}
	}
}

// CSRF is checked before anything touches the database.
func TestWebCSRFFailures(t *testing.T) {
	a := newApp(t, nil)
	session := a.webSession(7, nil)

	cases := []struct {
		path, location string
		form           map[string]string
	}{
		{"/api/v1/auth/callback/credentials", authURL + "/signin?csrf=true", map[string]string{"username": "someone", "password": testPassword}},
		{"/api/v1/auth/signout", authURL + "/signout?csrf=true", map[string]string{}},
	}
	for _, tc := range cases {
		for _, asJSON := range []bool{true, false} {
			for _, posted := range []string{"", "forged"} {
				b := newBrowser(a)
				b.jar[a.cookies.SessionName()] = session
				b.csrf()
				form := map[string]string{"csrfToken": posted}
				for k, v := range tc.form {
					form[k] = v
				}
				if asJSON {
					form["json"] = "true"
				}

				rec := b.post(tc.path, form)
				if asJSON {
					if got := responseOf(t, rec); rec.Code != http.StatusForbidden || got["url"] != tc.location {
						t.Errorf("%s json %q: %d %v", tc.path, posted, rec.Code, got)
					}
				} else if rec.Code != http.StatusFound || rec.Header().Get("Location") != tc.location {
					t.Errorf("%s %q: %d Location %q", tc.path, posted, rec.Code, rec.Header().Get("Location"))
				}
				if b.sessionToken() != session || len(rec.Header().Values("Set-Cookie")) != 0 {
					t.Errorf("%s %q: cookies changed: %v", tc.path, posted, rec.Header().Values("Set-Cookie"))
				}
			}
		}
	}
}

func TestWebSessionWithoutValidCookie(t *testing.T) {
	a := newApp(t, nil)
	other, _ := nextauth.NewCodec("another-secret")
	foreign, _ := other.Encode(nextauth.Token{"id": 7}, time.Hour)

	cases := []struct {
		name    string
		cookies map[string]string
	}{
		{"no cookie", nil},
		{"garbage", map[string]string{"next-auth.session-token": "garbage"}},
		{"another secret", map[string]string{"next-auth.session-token": foreign}},
		{"garbage chunks", map[string]string{"next-auth.session-token.0": "a", "next-auth.session-token.1": "b"}},
	}
	for _, tc := range cases {
		b := newBrowser(a)
		for k, v := range tc.cookies {
			b.jar[k] = v
		}
		body, rec := b.session()
		if len(body) != 0 || len(b.jar) != 0 {
			t.Errorf("%s: %v, cookies left %v", tc.name, body, b.jar)
		}
		if rec.Header().Get("Cache-Control") != "private, no-cache, no-store" {
			t.Errorf("%s: Cache-Control %q", tc.name, rec.Header().Get("Cache-Control"))
		}
		if wantCleared := len(tc.cookies); len(rec.Header().Values("Set-Cookie")) != wantCleared {
			t.Errorf("%s: Set-Cookie %v", tc.name, rec.Header().Values("Set-Cookie"))
		}
	}
}

// A database restart shouldn't sign out everyone who loads a page meanwhile;
// API requests still check for revocation once it's back.
func TestWebSessionWhenDatabaseIsDown(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://nobody:nothing@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	a := newApp(t, pool)

	b := newBrowser(a)
	b.jar[a.cookies.SessionName()] = a.webSession(7, nextauth.Token{"sessionId": "session-1"})
	body, rec := b.session()

	if user, _ := body["user"].(map[string]any); user["id"] != float64(7) || !setsSessionCookie(rec) {
		t.Fatalf("%v, Set-Cookie %v", body, rec.Header().Values("Set-Cookie"))
	}
	if b.claims().String("sessionId") != "session-1" {
		t.Fatalf("claims %v", b.claims())
	}
}

func TestWebSignInFlow(t *testing.T) {
	pool := needDB(t)
	a := newApp(t, pool)
	user := createUser(t, pool, "web", userOptions{})
	b := newBrowser(a)

	// The CSRF cookie is reused while it's valid.
	token := b.csrf()
	if b.csrf() != token {
		t.Fatal("a new CSRF token for the same browser")
	}

	rec := b.post("/api/v1/auth/callback/credentials", map[string]string{
		"username": strings.ToUpper(user.Username), "password": testPassword, "csrfToken": token,
		"callbackUrl": origin + "/dashboard", "json": "true",
	})
	if got := responseOf(t, rec); rec.Code != http.StatusOK || !reflect.DeepEqual(got, map[string]any{"url": origin + "/dashboard"}) {
		t.Fatalf("sign in: %d %v", rec.Code, got)
	}
	signedIn := b.claims()
	if signedIn.UserID() != user.ID || signedIn["sub"] != json.Number(fmt.Sprint(user.ID)) || signedIn.SessionVersion() != 0 || signedIn.String("sessionId") == "" {
		t.Fatalf("claims %v", signedIn)
	}
	issued := b.sessionToken()

	body, rec := b.session()
	want := map[string]any{
		"user":    map[string]any{"id": float64(user.ID)},
		"expires": a.clock.Now().Add(SessionMaxAge).UTC().Format("2006-01-02T15:04:05.000Z"),
	}
	if !reflect.DeepEqual(body, want) || !setsSessionCookie(rec) {
		t.Fatalf("session: %v, want %v", body, want)
	}
	refreshed := b.claims()
	if refreshed.String("sessionId") != signedIn.String("sessionId") || refreshed.String("jti") == signedIn.String("jti") || refreshed.UserID() != user.ID {
		t.Fatalf("refreshed %v from %v", refreshed, signedIn)
	}
	for _, header := range []string{"Cache-Control", "Pragma", "Expires"} {
		if rec.Header().Get(header) == "" {
			t.Errorf("no %s header", header)
		}
	}

	rec = b.signOut()
	if got := responseOf(t, rec); rec.Code != http.StatusOK || !reflect.DeepEqual(got, map[string]any{"url": origin + "/"}) || !clearsSessionCookie(rec) {
		t.Fatalf("sign out: %d %v, Set-Cookie %v", rec.Code, got, rec.Header().Values("Set-Cookie"))
	}
	tokens := accessTokens(t, pool, user.ID)
	if len(tokens) != 1 || tokens[0].Name != "Web Session" || tokens[0].Token != signedIn.String("sessionId") || !tokens[0].Revoked || !tokens[0].IsSession || !tokens[0].Expires.Equal(refreshed.Expires()) {
		t.Fatalf("stored %+v", tokens)
	}

	if body, _ := b.session(); len(body) != 0 {
		t.Fatalf("session after signing out: %v", body)
	}

	// A copy of the cookie from before signing out is signed out too, and cleared.
	b.jar[a.cookies.SessionName()] = issued
	body, rec = b.session()
	if len(body) != 0 || !clearsSessionCookie(rec) {
		t.Fatalf("old copy: %v, Set-Cookie %v", body, rec.Header().Values("Set-Cookie"))
	}
	if a.signedIn(withCookie(a.cookies.SessionName(), issued)) {
		t.Fatal("the API accepts the signed out session")
	}
}

func TestWebSignOutLeavesOtherSessions(t *testing.T) {
	pool := needDB(t)
	a := newApp(t, pool)
	user := createUser(t, pool, "web-signout", userOptions{})
	phone := a.appSession(user.Username, "Phone")

	b := newBrowser(a)
	b.jar[a.cookies.SessionName()] = a.webSession(user.ID, nil)
	original := b.sessionToken()
	b.session()
	copied := b.sessionToken() // a refreshed copy: new jti, same session ID
	other := a.webSession(user.ID, nil)

	if rec := b.signOut(); rec.Code != http.StatusOK || !clearsSessionCookie(rec) {
		t.Fatalf("%d %v", rec.Code, rec.Header().Values("Set-Cookie"))
	}

	cookie := a.cookies.SessionName()
	for name, c := range map[string]struct {
		r  *http.Request
		in bool
	}{
		"signed out cookie": {withCookie(cookie, original), false},
		"refreshed copy":    {withCookie(cookie, copied), false},
		"other browser":     {withCookie(cookie, other), true},
		"app session":       {bearer(httptest.NewRequest(http.MethodGet, "/", nil), phone), true},
	} {
		if a.signedIn(c.r) != c.in {
			t.Errorf("%s: signed in %v", name, !c.in)
		}
	}

	// Signed out web sessions aren't listed with the user's access tokens.
	var active []string
	for _, token := range accessTokens(t, pool, user.ID) {
		if !token.Revoked {
			active = append(active, token.Name)
		}
	}
	if !reflect.DeepEqual(active, []string{"Phone"}) {
		t.Fatalf("active tokens %v", active)
	}
}

func TestWebSignOutOfDeletedAccount(t *testing.T) {
	pool := needDB(t)
	a := newApp(t, pool)
	user := createUser(t, pool, "web-deleted", userOptions{})
	b := newBrowser(a)
	b.jar[a.cookies.SessionName()] = a.webSession(user.ID, nil)
	execSQL(t, pool, `DELETE FROM "User" WHERE id = $1`, user.ID)

	rec := b.signOut()
	if got := responseOf(t, rec); rec.Code != http.StatusOK || got["url"] != origin+"/" || !clearsSessionCookie(rec) {
		t.Fatalf("%d %v, Set-Cookie %v", rec.Code, got, rec.Header().Values("Set-Cookie"))
	}
}

func TestWebSessionRevoked(t *testing.T) {
	pool := needDB(t)
	cases := []struct {
		name   string
		revoke func(t *testing.T, a *app, user testUser, sessionID string)
	}{
		{"password changed (session version bumped)", func(t *testing.T, a *app, user testUser, _ string) {
			execSQL(t, pool, `UPDATE "User" SET "sessionVersion" = "sessionVersion" + 1 WHERE id = $1`, user.ID)
		}},
		{"signed out elsewhere", func(t *testing.T, a *app, user testUser, sessionID string) {
			if err := a.store.RevokeWebSession(context.Background(), user.ID, sessionID, a.clock.Now().Add(time.Hour), a.clock.Now()); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newApp(t, pool)
			user := createUser(t, pool, "revoked", userOptions{})
			b := newBrowser(a)
			if webLoginError(t, b.signIn(user.Username, testPassword)) != "" {
				t.Fatal("sign in failed")
			}
			if body, _ := b.session(); body["user"] == nil {
				t.Fatalf("before: %v", body)
			}

			tc.revoke(t, a, user, b.claims().String("sessionId"))

			body, rec := b.session()
			if len(body) != 0 || !clearsSessionCookie(rec) {
				t.Fatalf("after: %v, Set-Cookie %v", body, rec.Header().Values("Set-Cookie"))
			}
		})
	}
}

func TestWebSessionFromBeforeSessionIDs(t *testing.T) {
	pool := needDB(t)
	a := newApp(t, pool)
	user := createUser(t, pool, "legacy", userOptions{})
	legacy, err := a.codec.Encode(nextauth.Token{"id": user.ID, "sub": user.ID, "name": nil, "email": nil}, SessionMaxAge)
	if err != nil {
		t.Fatal(err)
	}

	b := newBrowser(a)
	b.jar[a.cookies.SessionName()] = legacy
	body, _ := b.session()
	if want := (map[string]any{"id": float64(user.ID), "name": nil, "email": nil}); !reflect.DeepEqual(body["user"], want) {
		t.Fatalf("user %v", body["user"])
	}
	first := b.claims()
	if !regexp.MustCompile(`^[0-9a-f-]{36}$`).MatchString(first.String("sessionId")) {
		t.Fatalf("no session ID: %v", first)
	}

	b.session()
	second := b.claims()
	if second.String("sessionId") != first.String("sessionId") || second.String("jti") == first.String("jti") {
		t.Fatalf("second refresh %v after %v", second, first)
	}
}

// A profile photo kept in the session as a data URL makes the cookie big
// enough to be split.
func TestWebSessionWithChunkedCookie(t *testing.T) {
	pool := needDB(t)
	a := newApp(t, pool)
	user := createUser(t, pool, "chunked", userOptions{})
	picture := "data:image/jpeg;base64, " + strings.Repeat("A", 3000)
	token := a.webSession(user.ID, nextauth.Token{"picture": picture})

	b := newBrowser(a)
	for i := 0; i*3933 < len(token); i++ {
		b.jar[fmt.Sprintf("%s.%d", a.cookies.SessionName(), i)] = token[i*3933 : min((i+1)*3933, len(token))]
	}
	if len(b.jar) != 2 {
		t.Fatalf("%d chunks", len(b.jar))
	}

	body, rec := b.session()
	if u := body["user"].(map[string]any); u["image"] != picture || u["id"] != float64(user.ID) {
		t.Fatalf("user %v", u)
	}
	if len(b.jar) != 2 || len(rec.Header().Values("Set-Cookie")) != 2 {
		t.Fatalf("cookies %v", rec.Header().Values("Set-Cookie"))
	}
	if got := b.claims(); got.UserID() != user.ID || got.String("picture") != picture {
		t.Fatalf("claims %v", got)
	}
	if !a.signedIn(b.request()) {
		t.Fatal("not signed in")
	}
}

func TestWebSignInGeneratesMissingUsername(t *testing.T) {
	pool := needDB(t)
	a := newApp(t, pool).withEmail() // only email addresses sign in without a username
	user := createUser(t, pool, "nameless", userOptions{noUsername: true})

	b := newBrowser(a)
	if got := webLoginError(t, b.signIn(user.Email, testPassword)); got != "" {
		t.Fatalf("%q", got)
	}
	found, err := a.store.FindUser(t.Context(), user.ID)
	if err != nil || found.Username == nil || !regexp.MustCompile(`^user\d{1,10}$`).MatchString(*found.Username) {
		t.Fatalf("username %v, %v", found.Username, err)
	}
	if b.claims().UserID() != user.ID {
		t.Fatalf("claims %v", b.claims())
	}
}

func TestWebSignInFailures(t *testing.T) {
	pool := needDB(t)

	t.Run("wrong password", func(t *testing.T) {
		a := newApp(t, pool)
		user := createUser(t, pool, "web-wrong", userOptions{})
		b := newBrowser(a)

		rec := b.signIn(user.Username, "wrong-password")
		want := map[string]any{"url": authURL + "/error?error=Invalid+credentials."}
		if got := responseOf(t, rec); rec.Code != http.StatusUnauthorized || !reflect.DeepEqual(got, want) || setsSessionCookie(rec) {
			t.Fatalf("%d %v", rec.Code, got)
		}

		// Without json=true the browser is redirected.
		rec = b.post("/api/v1/auth/callback/credentials", map[string]string{"username": user.Username, "password": "wrong", "csrfToken": b.csrf()})
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != want["url"] || setsSessionCookie(rec) {
			t.Fatalf("%d Location %q", rec.Code, rec.Header().Get("Location"))
		}
		rec = b.post("/api/v1/auth/callback/credentials", map[string]string{"username": user.Username, "password": testPassword, "csrfToken": b.csrf(), "callbackUrl": "/links"})
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != origin+"/links" || !setsSessionCookie(rec) {
			t.Fatalf("%d Location %q", rec.Code, rec.Header().Get("Location"))
		}
	})

	t.Run("unverified email", func(t *testing.T) {
		a := newApp(t, pool).withEmail()
		user := createUser(t, pool, "web-unverified", userOptions{unverified: true})
		b := newBrowser(a)

		if got := webLoginError(t, b.signIn(user.Email, testPassword)); got != "Email not verified." {
			t.Fatalf("%q", got)
		}
		code := a.mailer.sent(user.Email)[0]

		// next-auth also took JSON, so the code can be any type: falsy ones count
		// as no code, other non-strings as a wrong one, without using up attempts.
		for _, c := range []struct {
			code any
			want string
		}{
			{[]string{code}, "Invalid or expired code."},
			{map[string]string{"code": code}, "Invalid or expired code."},
			{123456, "Invalid or expired code."},
			{true, "Invalid or expired code."},
			{0, "Email not verified."},
			{false, "Email not verified."},
			{nil, "Email not verified."},
		} {
			body := map[string]any{"username": user.Email, "password": testPassword, "code": c.code, "csrfToken": b.csrf(), "json": "true"}
			if got := webLoginError(t, b.send(jsonRequest(http.MethodPost, "/api/v1/auth/callback/credentials", body))); got != c.want {
				t.Fatalf("code %#v: %q, want %q", c.code, got, c.want)
			}
		}
		rec := b.post("/api/v1/auth/callback/credentials", map[string]string{"username": user.Email, "password": testPassword, "code": code, "csrfToken": b.csrf(), "json": "true"})
		if webLoginError(t, rec) != "" || b.claims().UserID() != user.ID {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})

	t.Run("right password after 14 wrong ones", func(t *testing.T) {
		a := newApp(t, pool)
		user := createUser(t, pool, "web-typos", userOptions{})
		b := newBrowser(a)
		for i := range 14 {
			if rec := b.signIn(user.Username, fmt.Sprintf("wrong-%d", i)); webLoginError(t, rec) != "Invalid credentials." || setsSessionCookie(rec) {
				t.Fatalf("wrong %d: %s", i, rec.Body)
			}
		}
		if rec := b.signIn(user.Username, testPassword); webLoginError(t, rec) != "" || !setsSessionCookie(rec) {
			t.Fatalf("%s", rec.Body)
		}
	})

	t.Run("after 15 wrong passwords", func(t *testing.T) {
		a := newApp(t, pool)
		user := createUser(t, pool, "web-throttled", userOptions{})
		a.failAPILogins(user.Username, 15)
		b := newBrowser(a)

		rec := b.signIn(user.Username, testPassword)
		if got := webLoginError(t, rec); rec.Code != http.StatusUnauthorized || got != waitMessage || setsSessionCookie(rec) {
			t.Fatalf("%d %q", rec.Code, got)
		}
		// No password field at all gets the same answer.
		rec = b.post("/api/v1/auth/callback/credentials", map[string]string{"username": user.Username, "csrfToken": b.csrf(), "json": "true"})
		if got := webLoginError(t, rec); got != waitMessage {
			t.Fatalf("%q", got)
		}
	})

	t.Run("the web login and the session API share one count", func(t *testing.T) {
		a := newApp(t, pool)
		user := createUser(t, pool, "shared-count", userOptions{})
		b := newBrowser(a)
		for i := range 10 {
			if got := webLoginError(t, b.signIn(user.Username, fmt.Sprintf("wrong-web-%d", i))); got != "Invalid credentials." {
				t.Fatalf("%q", got)
			}
		}
		a.failAPILogins(user.Username, 5)

		if rec := a.apiLogin(user.Username, testPassword); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("api: %d", rec.Code)
		}
		if got := webLoginError(t, b.signIn(user.Username, testPassword)); got != waitMessage {
			t.Fatalf("web: %q", got)
		}
	})
}
