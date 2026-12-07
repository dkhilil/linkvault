package favicon

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
)

// The expected origins and hostnames are what Node 22 gave for new URL(raw);
// "" where it threw or the scheme isn't http(s).
func TestParseOrigin(t *testing.T) {
	cases := []struct{ raw, origin, hostname string }{
		{"https://Example.COM:443/x", "https://example.com", "example.com"},
		{"http://example.com:80", "http://example.com", "example.com"},
		{"http://example.com:8080/a?b#c", "http://example.com:8080", "example.com"},
		{"HTTPS://EXAMPLE.COM", "https://example.com", "example.com"},
		{"http:example.com", "http://example.com", "example.com"},
		{"https:////example.com/x", "https://example.com", "example.com"},
		{"http:\\\\example.com\\a", "http://example.com", "example.com"},
		{"  https://example.com/  ", "https://example.com", "example.com"},
		{"https://exa\tmple.com", "https://example.com", "example.com"},
		{"https://user:pw@example.com:0443/", "https://example.com", "example.com"},
		{"https://[::1]:8443/", "https://[::1]:8443", "[::1]"},
		{"http://[0:0::1]/", "http://[::1]", "[::1]"},
		{"https://0x7f.1/", "https://127.0.0.1", "127.0.0.1"},
		{"https://2130706433", "https://127.0.0.1", "127.0.0.1"},
		{"https://\u00fc.example/", "https://xn--tda.example", "xn--tda.example"},
		{"https://xn--tda.example", "https://xn--tda.example", "xn--tda.example"},
		{"https://a@b@c.example/", "https://c.example", "c.example"},
		{"https://example.com:/", "https://example.com", "example.com"},
		{"https://example.com:00080", "https://example.com:80", "example.com"},
		{"http://example.com:443", "http://example.com:443", "example.com"},
		{"ftp://example.com", "", ""},
		{"mailto:x@y.z", "", ""},
		{"example.com", "", ""},
		{"//example.com", "", ""},
		{"https://", "", ""},
		{"https://:80/", "", ""},
		{"https://exa mple.com", "", ""},
		{"https://example.com:65536", "", ""},
		{"https://%65xample.com/", "https://example.com", "example.com"},
		{"https://EXAMPLE.com.", "https://example.com.", "example.com."},
		{"javascript:alert(1)", "", ""},
		{"https://example.com?x", "https://example.com", "example.com"},
		{"https://example.com#y", "https://example.com", "example.com"},
		{"https://a%2Fb.com/", "", ""},
	}
	for _, c := range cases {
		origin, hostname, ok := parseOrigin(c.raw)
		if ok != (c.origin != "") || origin != c.origin || hostname != c.hostname {
			t.Errorf("%q: %q %q %v, want %q %q", c.raw, origin, hostname, ok, c.origin, c.hostname)
		}
	}
}

func TestGetFavicon(t *testing.T) {
	var asked []string
	services := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.RequestURI())
		switch r.URL.Path {
		case "/text":
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, "not an icon")
		case "/missing":
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusNotFound)
		case "/empty":
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusNoContent)
		case "/redirect":
			http.Redirect(w, r, "/icon", http.StatusFound)
		case "/icon":
			w.Header().Set("Content-Type", "Image/X-Icon")
			io.WriteString(w, "ICON")
		}
	}))
	defer services.Close()

	var sources []string
	h := &Handler{
		// The test services listen on loopback.
		Fetch: &safefetch.Client{AllowPrivateNetworkAccess: true},
		Sources: func(origin, hostname string) []string {
			asked = append(asked, origin+" "+hostname)
			return sources
		},
	}
	mux := http.NewServeMux()
	h.Register(mux)
	get := func(target string) *httptest.ResponseRecorder {
		asked = nil
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", target, nil))
		return rec
	}

	for _, target := range []string{"/api/v1/getFavicon", "/api/v1/getFavicon?url=", "/api/v1/getFavicon?url&x=1"} {
		if rec := get(target); rec.Code != http.StatusBadRequest || rec.Body.Len() != 0 {
			t.Errorf("%s: %d %q", target, rec.Code, rec.Body)
		}
	}
	// Not a URL once decoded (again), or not http(s): nothing, and nothing asked.
	for _, target := range []string{"/api/v1/getFavicon?url=%25zz", "/api/v1/getFavicon?url=%zz", "/api/v1/getFavicon?url=a;b",
		"/api/v1/getFavicon?url=example.com", "/api/v1/getFavicon?url=mailto%3Ax%40y.z", "/api/v1/getFavicon?url=%25C3"} {
		rec := get(target)
		if rec.Code != http.StatusNoContent || rec.Header().Get("Cache-Control") != "" || len(asked) != 0 {
			t.Errorf("%s: %d %v asked %v", target, rec.Code, rec.Header(), asked)
		}
	}

	// Any other spelling of a site redirects to its origin's URL.
	for _, c := range []struct{ target, location string }{
		{"/api/v1/getFavicon?url=https://Example.COM:443/page?q=1", "/api/v1/getFavicon?url=https%3A%2F%2Fexample.com"},
		{"/api/v1/getFavicon?url=https%253A%252F%252Fexample.com", "/api/v1/getFavicon?url=https%3A%2F%2Fexample.com"},
		{"/api/v1/getFavicon?url=http%3A%2F%2Fexample.com&x=1", "/api/v1/getFavicon?url=http%3A%2F%2Fexample.com"},
		{"/api/v1/getFavicon?url=http%3A%2F%2Fexample.com&url=https%3A%2F%2Fother.example", "/api/v1/getFavicon?url=http%3A%2F%2Fexample.com"},
		{"/api/v1/getFavicon?url=http://[::1]:8080/", "/api/v1/getFavicon?url=http%3A%2F%2F%5B%3A%3A1%5D%3A8080"},
		{"/api/v1/getFavicon?url=http://%C3%BC.example", "/api/v1/getFavicon?url=http%3A%2F%2Fxn--tda.example"},
	} {
		rec := get(c.target)
		if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != c.location || rec.Body.String() != c.location ||
			rec.Header().Get("Cache-Control") != "public, max-age=3600" || rec.Header()["Content-Type"] != nil || len(asked) != 0 {
			t.Errorf("%s: %d %v %q", c.target, rec.Code, rec.Header(), rec.Body)
		}
	}

	// The services are asked in turn until one gives an image.
	canonical := "/api/v1/getFavicon?url=https%3A%2F%2Fexample.com"
	sources = []string{services.URL + "/text", services.URL + "/missing", services.URL + "/empty", services.URL + "/redirect", services.URL + "/unused"}
	rec := get(canonical)
	if rec.Code != http.StatusOK || rec.Body.String() != "ICON" || rec.Header().Get("Content-Type") != "Image/X-Icon" ||
		rec.Header().Get("Cache-Control") != "public, max-age=86400, s-maxage=2592000, stale-while-revalidate=604800, immutable" {
		t.Errorf("icon: %d %v %q", rec.Code, rec.Header(), rec.Body)
	}
	if want := "https://example.com example.com /text /missing /empty /redirect /icon"; strings.Join(asked, " ") != want {
		t.Errorf("asked %q, want %q", strings.Join(asked, " "), want)
	}

	sources = []string{services.URL + "/text", "http://127.0.0.1:1/refused"}
	rec = get(canonical)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 || rec.Header()["Content-Type"] != nil ||
		rec.Header().Get("Cache-Control") != "public, max-age=3600, s-maxage=86400, stale-while-revalidate=604800" {
		t.Errorf("no icon: %d %v %q", rec.Code, rec.Header(), rec.Body)
	}

	// The SSRF checks apply to the services (and their redirects) too.
	h.Fetch = &safefetch.Client{}
	sources = []string{services.URL + "/icon"}
	if rec := get(canonical); rec.Code != http.StatusNoContent {
		t.Errorf("internal service: %d", rec.Code)
	}
}

func TestSources(t *testing.T) {
	got := Sources("https://xn--tda.example:8443", "xn--tda.example")
	want := []string{
		"https://t2.gstatic.com/faviconV2?client=SOCIAL&type=FAVICON&fallback_opts=TYPE,SIZE,URL&url=https%3A%2F%2Fxn--tda.example%3A8443&size=64",
		"https://icons.duckduckgo.com/ip3/xn--tda.example.ico",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%q", got)
	}
}
