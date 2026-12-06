package nextauth

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func request(cookies ...*http.Cookie) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	return r
}

func responseCookies(rec *httptest.ResponseRecorder) map[string]*http.Cookie {
	cookies := map[string]*http.Cookie{}
	for _, c := range (&http.Response{Header: rec.Header()}).Cookies() {
		cookies[c.Name] = c
	}
	return cookies
}

func TestCookieNames(t *testing.T) {
	cases := []struct {
		secure        bool
		session, csrf string
	}{
		{false, "next-auth.session-token", "next-auth.csrf-token"},
		{true, "__Secure-next-auth.session-token", "__Host-next-auth.csrf-token"},
	}
	for _, tc := range cases {
		c := Cookies{Secure: tc.secure}
		if c.SessionName() != tc.session || c.CSRFName() != tc.csrf {
			t.Errorf("Secure %v: names %q, %q", tc.secure, c.SessionName(), c.CSRFName())
		}
	}
}

func TestSessionTokenJoinsChunksInOrder(t *testing.T) {
	c := Cookies{}
	cases := []struct {
		name    string
		cookies []*http.Cookie
		want    string
	}{
		{"none", nil, ""},
		{"unrelated", []*http.Cookie{{Name: "other", Value: "x"}}, ""},
		{"single", []*http.Cookie{{Name: "next-auth.session-token", Value: "abc"}}, "abc"},
		{"chunks out of order", []*http.Cookie{
			{Name: "next-auth.session-token.1", Value: "B"},
			{Name: "other", Value: "x"},
			{Name: "next-auth.session-token.0", Value: "A"},
		}, "AB"},
		{"numeric order", []*http.Cookie{
			{Name: "next-auth.session-token.10", Value: "K"},
			{Name: "next-auth.session-token.2", Value: "C"},
			{Name: "next-auth.session-token.0", Value: "A"},
		}, "ACK"},
		{"secure cookie on an http site", []*http.Cookie{{Name: "__Secure-next-auth.session-token", Value: "abc"}}, ""},
	}
	for _, tc := range cases {
		if got := c.SessionToken(request(tc.cookies...)); got != tc.want {
			t.Errorf("%s: SessionToken = %q, want %q", tc.name, got, tc.want)
		}
	}

	secure := Cookies{Secure: true}
	if got := secure.SessionToken(request(&http.Cookie{Name: "__Secure-next-auth.session-token", Value: "abc"})); got != "abc" {
		t.Errorf("secure: SessionToken = %q", got)
	}
}

func TestSetSessionWritesOneCookieUpToChunkSize(t *testing.T) {
	c := Cookies{}
	expires := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	token := strings.Repeat("a", 3933)

	rec := httptest.NewRecorder()
	c.SetSession(rec, request(), token, expires)

	cookies := responseCookies(rec)
	got := cookies["next-auth.session-token"]
	if len(cookies) != 1 || got == nil || got.Value != token {
		t.Fatalf("cookies = %v", rec.Header()["Set-Cookie"])
	}
	if got.Path != "/" || !got.HttpOnly || got.SameSite != http.SameSiteLaxMode || got.Secure || !got.Expires.Equal(expires) {
		t.Fatalf("cookie attributes: %s", rec.Header().Get("Set-Cookie"))
	}
}

func TestSetSessionSplitsLongTokens(t *testing.T) {
	c := Cookies{}
	token := strings.Repeat("a", 3933) + strings.Repeat("b", 3933) + "c"
	// The browser held a bigger, chunked token and an unchunked one before that.
	r := request(
		&http.Cookie{Name: "next-auth.session-token", Value: "old"},
		&http.Cookie{Name: "next-auth.session-token.0", Value: "old"},
		&http.Cookie{Name: "next-auth.session-token.3", Value: "old"},
	)

	rec := httptest.NewRecorder()
	c.SetSession(rec, r, token, time.Now().Add(time.Hour))

	cookies := responseCookies(rec)
	if len(cookies) != 5 {
		t.Fatalf("Set-Cookie = %v", rec.Header()["Set-Cookie"])
	}
	for name, value := range map[string]string{
		"next-auth.session-token.0": strings.Repeat("a", 3933),
		"next-auth.session-token.1": strings.Repeat("b", 3933),
		"next-auth.session-token.2": "c",
	} {
		if got := cookies[name]; got == nil || got.Value != value || got.MaxAge < 0 {
			t.Errorf("%s = %v", name, got)
		}
	}
	for _, name := range []string{"next-auth.session-token", "next-auth.session-token.3"} {
		if got := cookies[name]; got == nil || got.MaxAge >= 0 || got.Path != "/" {
			t.Errorf("stale %s not expired: %v", name, got)
		}
	}

	// What a browser sends back joins up to the token.
	var back []*http.Cookie
	for _, cookie := range cookies {
		if cookie.MaxAge >= 0 {
			back = append(back, cookie)
		}
	}
	if got := c.SessionToken(request(back...)); got != token {
		t.Fatal("chunks don't join up to the token")
	}
}

func TestSetSessionExpiresChunksOfALongerToken(t *testing.T) {
	c := Cookies{}
	r := request(
		&http.Cookie{Name: "next-auth.session-token.0", Value: "old"},
		&http.Cookie{Name: "next-auth.session-token.1", Value: "old"},
	)

	rec := httptest.NewRecorder()
	c.SetSession(rec, r, "short", time.Now().Add(time.Hour))

	cookies := responseCookies(rec)
	if got := cookies["next-auth.session-token"]; got == nil || got.Value != "short" {
		t.Fatalf("Set-Cookie = %v", rec.Header()["Set-Cookie"])
	}
	for _, name := range []string{"next-auth.session-token.0", "next-auth.session-token.1"} {
		if got := cookies[name]; got == nil || got.MaxAge >= 0 {
			t.Errorf("%s not expired: %v", name, got)
		}
	}
}

func TestClearSession(t *testing.T) {
	c := Cookies{Secure: true}
	r := request(
		&http.Cookie{Name: "__Secure-next-auth.session-token.0", Value: "a"},
		&http.Cookie{Name: "__Secure-next-auth.session-token.1", Value: "b"},
		&http.Cookie{Name: "__Host-next-auth.csrf-token", Value: "x"},
	)

	rec := httptest.NewRecorder()
	c.ClearSession(rec, r)

	cookies := responseCookies(rec)
	if len(cookies) != 2 {
		t.Fatalf("Set-Cookie = %v", rec.Header()["Set-Cookie"])
	}
	for name, cookie := range cookies {
		if !strings.HasPrefix(name, "__Secure-next-auth.session-token.") || cookie.MaxAge >= 0 || !cookie.Secure {
			t.Errorf("cookie %s = %v", name, cookie)
		}
	}

	rec = httptest.NewRecorder()
	c.ClearSession(rec, request())
	if len(rec.Header()["Set-Cookie"]) != 0 {
		t.Fatalf("cleared cookies the request didn't have: %v", rec.Header()["Set-Cookie"])
	}
}

// csrfCookie is how next-auth writes the CSRF cookie: token|sha256(token+secret).
func csrfCookie(name, token, secret string) *http.Cookie {
	sum := sha256.Sum256([]byte(token + secret))
	return &http.Cookie{Name: name, Value: token + "|" + hex.EncodeToString(sum[:])}
}

func TestCSRFTokenIssuesACookie(t *testing.T) {
	for _, secure := range []bool{false, true} {
		csrf := CSRF{Cookies: Cookies{Secure: secure}, Secret: testSecret}

		rec := httptest.NewRecorder()
		token := csrf.Token(rec, request())

		cookie := responseCookies(rec)[csrf.Cookies.CSRFName()]
		if cookie == nil || len(token) != 64 {
			t.Fatalf("token %q, Set-Cookie %v", token, rec.Header()["Set-Cookie"])
		}
		if want := csrfCookie("", token, testSecret).Value; cookie.Value != want {
			t.Fatalf("cookie value %q, want %q", cookie.Value, want)
		}
		if cookie.Secure != secure || !cookie.HttpOnly || cookie.Path != "/" || cookie.SameSite != http.SameSiteLaxMode {
			t.Fatalf("cookie attributes: %s", rec.Header().Get("Set-Cookie"))
		}
		if !csrf.Verify(request(cookie), token) {
			t.Fatal("the issued token doesn't verify")
		}

		if other := csrf.Token(httptest.NewRecorder(), request()); other == token {
			t.Fatal("two requests got the same token")
		}
	}
}

func TestCSRFTokenReusesAValidCookie(t *testing.T) {
	csrf := CSRF{Secret: testSecret}
	cookie := csrfCookie("next-auth.csrf-token", "abc123", testSecret)

	rec := httptest.NewRecorder()
	if token := csrf.Token(rec, request(cookie)); token != "abc123" {
		t.Fatalf("Token = %q", token)
	}
	if len(rec.Header()["Set-Cookie"]) != 0 {
		t.Fatalf("replaced a valid cookie: %v", rec.Header()["Set-Cookie"])
	}

	// A cookie hashed with another secret is replaced.
	rec = httptest.NewRecorder()
	if token := csrf.Token(rec, request(csrfCookie("next-auth.csrf-token", "abc123", "other"))); token == "abc123" {
		t.Fatal("reused a forged cookie")
	}
	if len(rec.Header()["Set-Cookie"]) != 1 {
		t.Fatalf("Set-Cookie = %v", rec.Header()["Set-Cookie"])
	}
}

func TestCSRFVerify(t *testing.T) {
	csrf := CSRF{Secret: testSecret}
	valid := csrfCookie("next-auth.csrf-token", "abc123", testSecret)

	cases := []struct {
		name   string
		cookie *http.Cookie
		posted string
		ok     bool
	}{
		{"match", valid, "abc123", true},
		{"mismatch", valid, "abc124", false},
		{"nothing posted", valid, "", false},
		{"no cookie", nil, "abc123", false},
		{"no cookie, nothing posted", nil, "", false},
		{"forged hash", csrfCookie("next-auth.csrf-token", "abc123", "other"), "abc123", false},
		{"no hash", &http.Cookie{Name: "next-auth.csrf-token", Value: "abc123"}, "abc123", false},
		{"empty token", csrfCookie("next-auth.csrf-token", "", testSecret), "", false},
		{"secure cookie name on an http site", csrfCookie("__Host-next-auth.csrf-token", "abc123", testSecret), "abc123", false},
	}
	for _, tc := range cases {
		r := request()
		if tc.cookie != nil {
			r = request(tc.cookie)
		}
		if got := csrf.Verify(r, tc.posted); got != tc.ok {
			t.Errorf("%s: Verify = %v", tc.name, got)
		}
	}
}
