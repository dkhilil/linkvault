package safefetch

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTitleFromContent(t *testing.T) {
	for content, want := range map[string]string{
		"<html><head><title>Hello</title></head></html>":    "Hello",
		`<title id="t" data-x="1">With attributes</title>`:  "With attributes",
		"<titlefoo>Prefix quirk</title>":                    "Prefix quirk",
		"<TITLE>Uppercase</TITLE>":                          "",
		"<title>A</title><title>B</title>":                  "B",
		"<title>A</title>\n<title>B</title>":                "A",
		"<title>\nMulti\nline\n</title>":                    "\nMulti\nline\n",
		"<title\n>Newline in tag</title>":                   "",
		"<title\r>CR in tag</title>":                        "",
		"<title\u2028>Line separator in tag</title>":        "",
		"<title>a<b>c</title>":                              "c",
		"<title>A &amp; B</title>":                          "A &amp; B",
		"<title></title>":                                   "",
		"no title here":                                     "",
		"<title>Unclosed":                                   "",
		"<svg><title>Icon</title></svg><title>Page</title>": "Page",
		"<title>a\xe2\x82b</title>":                         "a\uFFFDb",
		"<title>\xf0\x9f\x98\x80 \xff\xc0 x</title>":        "\U0001F600 \uFFFD\uFFFD x",
		"<title>\xed\xa0\x80</title>":                       "\uFFFD\uFFFD\uFFFD",
		"<title>\xf4\x90\x80\x80</title>":                   "\uFFFD\uFFFD\uFFFD\uFFFD",
		"<title>\xe0\xa0</title>":                           "\uFFFD",
		"<html lang=en><title>Ünïcödé — 日本語</title></html>": "Ünïcödé — 日本語",
	} {
		title, header := TitleAndHeaders(context.Background(), nil, "not even a url", content)
		if title != want || header != nil {
			t.Errorf("TitleAndHeaders(content %q) = %q, %v; want %q, nil", content, title, header, want)
		}
	}
}

func TestTitleAndHeadersFetches(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pdf":
			w.Header().Set("Content-Type", "application/pdf")
			fmt.Fprint(w, "%PDF-1.7")
		case "/missing":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, "<title>Not Found</title>")
		case "/redirect":
			http.Redirect(w, r, "/", http.StatusFound)
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, "<!doctype html><head><title>Example Page</title></head>")
		}
	}))
	defer server.Close()
	c := newTestClient(t, server).Client

	for path, want := range map[string]struct{ title, contentType string }{
		"/":         {"Example Page", "text/html; charset=utf-8"},
		"/redirect": {"Example Page", "text/html; charset=utf-8"},
		"/missing":  {"Not Found", "text/html"},
		"/pdf":      {"", "application/pdf"},
	} {
		title, header := TitleAndHeaders(context.Background(), c, publicURL(server, path), "")
		if title != want.title || header.Get("Content-Type") != want.contentType {
			t.Errorf("%s: title %q, content type %q; want %q, %q", path, title, header.Get("Content-Type"), want.title, want.contentType)
		}
	}
}

func TestTitleAndHeadersFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1/", http.StatusFound)
	}))
	defer server.Close()
	c := newTestClient(t, server).Client

	for _, raw := range []string{
		"",
		"ftp://public.test/",
		"HTTP://public.test/", // the prefix check is case-sensitive
		"public.test",
		"http://localhost/",
		"http://10.0.0.1/",
		publicURL(server, "/"), // redirects to a blocked address
	} {
		title, header := TitleAndHeaders(context.Background(), c, raw, "")
		if title != "" || header != nil {
			t.Errorf("TitleAndHeaders(%q) = %q, %v; want empty", raw, title, header)
		}
	}
}

func TestTitleAndHeadersTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	c := newTestClient(t, server).Client

	defer func(d time.Duration) { titleTimeout = d }(titleTimeout)
	titleTimeout = 50 * time.Millisecond

	title, header := TitleAndHeaders(context.Background(), c, publicURL(server, "/"), "")
	if title != "" || header != nil {
		t.Fatalf("got %q, %v; want empty after the timeout", title, header)
	}
}
