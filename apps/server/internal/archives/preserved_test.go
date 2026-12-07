package archives

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/nextauth"
)

const contentDomain = "https://content.example.com"

// createPreservedFormatUrl.test.ts
func TestCreatePreservedFormatURL(t *testing.T) {
	e := newEnv(t)
	e.Deps.Config.Public.UserContentDomain = contentDomain

	raw, err := e.h.createPreservedFormatURL(42, "archives/7/42.html", formatMonolith)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme+"://"+u.Host != contentDomain || u.Path != "/api/v1/preserved/view" {
		t.Fatalf("%s: %v", raw, err)
	}
	token := u.Query().Get("token")
	decoded := decodePreservedFormatToken(e.Codec, token)
	if decoded == nil || decoded.LinkID != 42 || decoded.FilePath != "archives/7/42.html" || decoded.Format != formatMonolith {
		t.Fatalf("%+v", decoded)
	}
	claims, _ := e.Codec.Decode(token)
	iat, _ := claims["iat"].(interface{ Int64() (int64, error) }).Int64()
	exp, _ := claims["exp"].(interface{ Int64() (int64, error) }).Int64()
	if exp-iat != 300 || claims["scope"] != "preserved-format" || claims["jti"] == "" {
		t.Errorf("claims %v", claims)
	}

	if decodePreservedFormatToken(e.Codec, "not-a-token") != nil {
		t.Error("not-a-token decoded")
	}
	// A session token isn't one.
	if decodePreservedFormatToken(e.Codec, e.TokenFor(1)) != nil {
		t.Error("session token decoded")
	}
	// Nor one whose path doesn't end with its format's suffix.
	odd, _ := e.Codec.Encode(nextauth.Token{"scope": preservedScope, "linkId": 1, "filePath": "archives/1/1.pdf", "format": formatMonolith}, time.Minute)
	if decodePreservedFormatToken(e.Codec, odd) != nil {
		t.Error("mismatched token decoded")
	}

	if _, err := e.h.createPreservedFormatURL(42, "archives/7/42.pdf", formatMonolith); err == nil || err.Error() != "Invalid archived format." {
		t.Errorf("mismatch: %v", err)
	}
	e.Deps.Config.Public.UserContentDomain = ""
	if _, err := e.h.createPreservedFormatURL(42, "archives/7/42.html", formatMonolith); err != errNoUserContentDomain {
		t.Errorf("no domain: %v", err)
	}
}

// token.test.ts
func TestPreservedToken(t *testing.T) {
	e := newEnv(t)
	owner, stranger := e.User("owner"), e.User("stranger")
	c := e.collection(owner.ID, false)
	l := e.link(c, owner.ID)
	e.put(fmt.Sprintf("archives/%d/%d.html", c, l), []byte("<html>ok</html>"))

	path := fmt.Sprintf("/api/v1/preserved/token?linkId=%d", l)
	if res := e.Request("GET", path, nil, owner.Token); res.Code != 400 || res.Response() != "User content domain is not configured." {
		t.Errorf("no domain: %d %s", res.Code, res.Body)
	}
	e.Deps.Config.Public.UserContentDomain = contentDomain

	// The format defaults to the monolith page.
	for _, p := range []string{path, path + "&format=4", path + "&format=4&format=2"} {
		res := e.Request("GET", p, nil, owner.Token)
		u, _ := obj(res.Response())["url"].(string)
		if res.Code != 200 || res.Header.Get("Cache-Control") != "no-store" || !strings.HasPrefix(u, contentDomain+"/api/v1/preserved/view?token=") {
			t.Fatalf("%s: %d %s", p, res.Code, res.Body)
		}
		parsed, _ := url.Parse(u)
		if tok := decodePreservedFormatToken(e.Codec, parsed.Query().Get("token")); tok == nil || tok.FilePath != fmt.Sprintf("archives/%d/%d.html", c, l) || tok.LinkID != float64(l) {
			t.Errorf("%s: token %+v", p, tok)
		}
	}

	for _, c := range []struct {
		path, token string
		code        int
		message     string
	}{
		{path, stranger.Token, 401, "You don't have access to this collection."},
		{path, "", 401, "You don't have access to this collection."},
		{path + "&format=2", owner.Token, 404, "Archived format not found."},
		{path + "&format=9", owner.Token, 401, "Invalid parameters."},
		{"/api/v1/preserved/token", owner.Token, 401, "Invalid parameters."},
		{"/api/v1/preserved/token?linkId=1e10", owner.Token, 500, "Unable to fit integer value '10000000000' into an INT4 (32-bit signed integer)."},
	} {
		res := e.Request("GET", c.path, nil, c.token)
		if res.Code != c.code || res.Response() != c.message {
			t.Errorf("%s: %d %s", c.path, res.Code, res.Body)
		}
	}
}

// view.test.ts
func TestPreservedView(t *testing.T) {
	e := newEnv(t)
	e.put("archives/7/11.html", []byte("<html>ok</html>"))
	e.put("archives/7/11.png", []byte("png"))
	e.Deps.Config.Public.UserContentDomain = contentDomain
	token := func(path string, format float64, ttl time.Duration) string {
		raw, _ := e.Codec.Encode(nextauth.Token{"id": 0, "scope": preservedScope, "linkId": 11, "filePath": path, "format": format}, ttl)
		return url.QueryEscape(raw)
	}
	page := token("archives/7/11.html", formatMonolith, time.Minute)
	// view sends a request with the Host header in header.
	view := func(query string, header http.Header) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/preserved/view?"+query, nil)
		for k, v := range header {
			r.Header[k] = v
		}
		r.Host = header.Get("Host")
		r.Header.Del("Host")
		rec := httptest.NewRecorder()
		e.Mux.ServeHTTP(rec, r)
		return rec
	}
	message := func(rec *httptest.ResponseRecorder) any {
		var body map[string]any
		json.Unmarshal(rec.Body.Bytes(), &body)
		return body["response"]
	}
	host := func(h string) http.Header { return http.Header{"Host": {h}} }

	res := view("token="+page+"&download=1", host("content.example.com"))
	if res.Code != 200 || res.Body.String() != "<html>ok</html>" || res.Header().Get("Content-Type") != "text/html; charset=utf-8" ||
		res.Header().Get("Cache-Control") != "private, no-store" || res.Header().Get("X-Robots-Tag") != "noindex, nofollow" ||
		res.Header().Get("X-Content-Type-Options") != "nosniff" || res.Header().Get("Content-Disposition") != `attachment; filename="Webpage.html"` ||
		res.Header().Get("Content-Security-Policy") != "" {
		t.Errorf("download: %d %v %s", res.Code, res.Header(), res.Body)
	}
	res = view("token="+page, host("Content.Example.com:443"))
	if res.Code != 200 || res.Header().Get("Content-Security-Policy") != "sandbox" || res.Header().Get("Content-Disposition") != "" {
		t.Errorf("inline: %d %v", res.Code, res.Header())
	}
	res = view("token="+token("archives/7/11.png", formatPNG, time.Minute)+"&download=1", host("content.example.com"))
	if res.Code != 200 || res.Body.String() != "png" || res.Header().Get("Content-Type") != "image/png" || res.Header().Get("Content-Disposition") != `attachment; filename="Screenshot.png"` {
		t.Errorf("png: %d %v", res.Code, res.Header())
	}

	// Behind proxies.
	for _, header := range []http.Header{
		{"Host": {"internal-upstream"}, "X-Forwarded-Host": {"content.example.com:443"}},
		{"Host": {"internal-upstream"}, "X-Forwarded-Host": {"content.example.com, proxy.internal"}},
		{"Host": {"internal-upstream"}, "Forwarded": {`for=1.2.3.4;proto=https;host="content.example.com:443"`}},
		{"Host": {"internal-upstream"}, "Forwarded": {`for=1.2.3.4;host=content.example.com, host=other`}},
	} {
		if res := view("token="+page, header); res.Code != 200 || res.Body.String() != "<html>ok</html>" {
			t.Errorf("%v: %d %s", header, res.Code, res.Body)
		}
	}

	for _, c := range []struct {
		query   string
		header  http.Header
		code    int
		message string
	}{
		{"token=" + page, host("app.example.com"), 403, "Invalid user content host."},
		{"token=" + page, host("content.example.com:8443"), 403, "Invalid user content host."},
		{"token=" + page, http.Header{"Host": {"content.example.com"}, "X-Forwarded-Host": {"app.example.com"}}, 403, "Invalid user content host."},
		{"", host("content.example.com"), 401, "Missing archived format token."},
		{"token=", host("content.example.com"), 401, "Missing archived format token."},
		{"token=abc", host("content.example.com"), 401, "Invalid archived format token."},
		// Expired: exp is now, which next-auth's tolerance still lets through.
		{"token=" + token("archives/7/11.html", formatMonolith, 0), host("content.example.com"), 401, "Invalid archived format token."},
		{"token=" + url.QueryEscape(e.TokenFor(1)), host("content.example.com"), 401, "Invalid archived format token."},
	} {
		if res := view(c.query, c.header); res.Code != c.code || message(res) != c.message {
			t.Errorf("%s %v: %d %s", c.query, c.header, res.Code, res.Body)
		}
	}

	// A missing file: readFile's text, without a Content-Type.
	res = view("token="+token("archives/7/12.html", formatMonolith, time.Minute), host("content.example.com"))
	if res.Code != 404 || res.Body.String() != "File not found." || len(res.Header().Values("Content-Type")) != 0 || res.Header().Get("Cache-Control") != "" {
		t.Errorf("missing: %d %v %s", res.Code, res.Header(), res.Body)
	}

	e.Deps.Config.Public.UserContentDomain = ""
	if res := view("token="+page, host("content.example.com")); res.Code != 400 || message(res) != "User content domain is not configured." {
		t.Errorf("no domain: %d %s", res.Code, res.Body)
	}
}

func TestNormalizeHost(t *testing.T) {
	for _, c := range []struct {
		value, scheme, want string
		ok                  bool
	}{
		{"content.example.com", "https:", "content.example.com", true},
		{" Content.Example.COM:443 ", "https:", "content.example.com", true},
		{"content.example.com:443", "http:", "content.example.com:443", true},
		{"content.example.com:80", "http:", "content.example.com", true},
		{"content.example.com:0080", "https:", "content.example.com:80", true},
		{"http://content.example.com:80/path", "https:", "content.example.com", true},
		{"user@content.example.com:8443", "https:", "content.example.com:8443", true},
		{"[::1]:3000", "http:", "[::1]:3000", true},
		{"BÜCHER.example", "https:", "xn--bcher-kva.example", true},
		{"content.example.com:99999", "https:", "", false},
		{"content.example.com:x", "https:", "", false},
		{"", "https:", "", false},
		{"exa mple.com", "https:", "", false},
	} {
		got, ok := normalizeHost(c.value, c.scheme)
		if got != c.want || ok != c.ok {
			t.Errorf("%q %s: %q %v", c.value, c.scheme, got, ok)
		}
	}
}
