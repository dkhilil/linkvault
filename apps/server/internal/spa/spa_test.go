package spa

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// build writes a small UI build into a temporary directory, next to a file
// outside of it that must never be served.
func build(t *testing.T) string {
	t.Helper()
	parent := t.TempDir()
	dir := filepath.Join(parent, "dist")
	files := map[string]string{
		"index.html":          "<!doctype html>index",
		"favicon.ico":         "\x00\x00\x01\x00icon",
		"site.webmanifest":    `{"name":"LinkVault"}`,
		"assets/app-abc.js":   "console.log('app')",
		"assets/font.woff2":   "wOF2font",
		"assets/sub/deep.css": "body{}",
		"../secret.txt":       "SECRET",
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"escape.txt":      "../secret.txt",
		"assets/link.js":  "../../secret.txt",
		"assets/abs.js":   filepath.Join(parent, "secret.txt"),
		"assets/local.js": "app-abc.js",
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestServesLikeNextJS(t *testing.T) {
	h := &Handler{Dir: build(t)}
	const (
		html     = "text/html; charset=utf-8"
		index    = "<!doctype html>index"
		notFound = "404 page not found\n"
	)

	cases := []struct {
		method, target string
		status         int
		body           string // "" for any
		cache, ctype   string // "" when the header must be absent
		location       string
	}{
		// Client-side routes and unknown files load the app.
		{"GET", "/", 200, index, cacheRevalidate, html, ""},
		{"GET", "/dashboard", 200, index, cacheRevalidate, html, ""},
		{"GET", "/links/5?tab=1", 200, index, cacheRevalidate, html, ""},
		{"GET", "/nope.png", 200, index, cacheRevalidate, html, ""},
		{"GET", "/_next/static/x.js", 200, index, cacheRevalidate, html, ""},
		// Only /api/ and /assets/ with the slash are reserved.
		{"GET", "/api", 200, index, cacheRevalidate, html, ""},
		{"GET", "/assets", 200, index, cacheRevalidate, html, ""},
		{"HEAD", "/dashboard", 200, "", cacheRevalidate, html, ""},
		// index.html by name is never served from cache unchecked.
		{"GET", "/index.html", 200, index, "no-cache", html, ""},

		// Files of the build.
		{"GET", "/favicon.ico", 200, "\x00\x00\x01\x00icon", cacheRevalidate, "image/x-icon", ""},
		{"GET", "/site.webmanifest", 200, `{"name":"LinkVault"}`, cacheRevalidate, "application/manifest+json", ""},
		{"GET", "/assets/app-abc.js", 200, "console.log('app')", cacheImmutable, "text/javascript; charset=utf-8", ""},
		{"GET", "/assets/font.woff2", 200, "wOF2font", cacheImmutable, "font/woff2", ""},
		{"GET", "/assets/sub/deep.css", 200, "body{}", cacheImmutable, "text/css; charset=utf-8", ""},
		{"GET", "/assets/local.js", 200, "console.log('app')", cacheImmutable, "text/javascript; charset=utf-8", ""},

		// Missing assets are not the app: a stale page asking for an old
		// chunk must fail, not run HTML as JavaScript.
		{"GET", "/assets/nope.js", 404, notFound, "", "text/plain; charset=utf-8", ""},
		{"GET", "/assets/sub", 404, notFound, "", "text/plain; charset=utf-8", ""},

		// API paths no handler took.
		{"GET", "/api/v1/nope", 404, `{"response":"Not Found"}`, "", "application/json; charset=utf-8", ""},
		{"POST", "/api/nope", 404, `{"response":"Not Found"}`, "", "application/json; charset=utf-8", ""},

		{"POST", "/dashboard", 405, "", "", "text/plain; charset=utf-8", ""},
		{"OPTIONS", "/", 405, "", "", "text/plain; charset=utf-8", ""},
		{"PUT", "/assets/app-abc.js", 405, "", "", "text/plain; charset=utf-8", ""},

		// Trailing slashes are redirected, keeping the method and query.
		{"GET", "/dashboard/", 308, "", "", html, "/dashboard"},
		{"GET", "/collections/5/?q=a%20b", 308, "", "", "", "/collections/5?q=a%20b"},
		{"POST", "/api/v1/links/", 308, "", "", "", "/api/v1/links"},
		{"GET", "/favicon.ico/", 308, "", "", html, "/favicon.ico"},
		{"GET", "/a%2Fb/", 308, "", "", html, "/a%2Fb"},
		// Never to another host.
		{"GET", "//evil.example/", 308, "", "", html, "/evil.example"},
		{"GET", "/\\evil.example/", 308, "", "", html, "/%5Cevil.example"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(c.method, c.target, nil))
		res := rec.Result()
		name := c.method + " " + c.target
		if res.StatusCode != c.status {
			t.Errorf("%s: status %d, want %d", name, res.StatusCode, c.status)
			continue
		}
		if c.body != "" && rec.Body.String() != c.body {
			t.Errorf("%s: body %q, want %q", name, rec.Body.String(), c.body)
		}
		if got := res.Header.Get("Cache-Control"); got != c.cache {
			t.Errorf("%s: Cache-Control %q, want %q", name, got, c.cache)
		}
		if got := res.Header.Get("Content-Type"); c.ctype != "" && got != c.ctype {
			t.Errorf("%s: Content-Type %q, want %q", name, got, c.ctype)
		}
		if got := res.Header.Get("Location"); got != c.location {
			t.Errorf("%s: Location %q, want %q", name, got, c.location)
		}
		if c.status == 405 && res.Header.Get("Allow") != "GET, HEAD" {
			t.Errorf("%s: Allow %q", name, res.Header.Get("Allow"))
		}
		if c.method == "HEAD" && rec.Body.Len() != 0 {
			t.Errorf("%s: body %q", name, rec.Body.String())
		}
	}
}

// Nothing outside the build is served, however the path is spelled. The
// paths are set on the request directly, as a ServeMux in front would clean
// them first.
func TestPathTraversal(t *testing.T) {
	h := &Handler{Dir: build(t)}
	for _, p := range []string{
		"/../secret.txt",
		"/assets/../../secret.txt",
		"/assets/../../../secret.txt",
		"/escape.txt",
		"/assets/link.js",
		"/assets/abs.js",
		"/../dist/../secret.txt",
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.URL.Path = p
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if strings.Contains(rec.Body.String(), "SECRET") {
			t.Errorf("%s served the file outside the build", p)
		}
		if strings.HasPrefix(p, "/assets/") && !strings.Contains(p, "..") && rec.Code != 404 {
			t.Errorf("%s: status %d, want 404", p, rec.Code)
		}
	}
}

func TestRevalidation(t *testing.T) {
	h := &Handler{Dir: build(t)}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/dashboard", nil))
	etag, modified := rec.Header().Get("ETag"), rec.Header().Get("Last-Modified")
	if !strings.HasPrefix(etag, `W/"14-`) || modified == "" {
		t.Fatalf("ETag %q, Last-Modified %q", etag, modified)
	}

	for header, value := range map[string]string{"If-None-Match": etag, "If-Modified-Since": modified} {
		r := httptest.NewRequest("GET", "/index.html", nil)
		r.Header.Set(header, value)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != http.StatusNotModified || rec.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: status %d, Cache-Control %q", header, rec.Code, rec.Header().Get("Cache-Control"))
		}
	}
}

// Without a UI build (development with the Vite server) the server still
// runs; the pages are just missing.
func TestWithoutBuild(t *testing.T) {
	h := &Handler{Dir: filepath.Join(t.TempDir(), "missing")}
	for target, status := range map[string]int{"/": 404, "/dashboard": 404, "/assets/app.js": 404, "/api/v1/x": 404, "/dashboard/": 308} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", target, nil))
		if rec.Code != status {
			t.Errorf("%s: status %d, want %d", target, rec.Code, status)
		}
	}
}
