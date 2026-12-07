package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/config"
)

// The routes of every package fit in one ServeMux (it panics on ambiguous
// patterns), and what isn't ported yet still reaches Next.js.
func TestRouting(t *testing.T) {
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Served-By", "next")
	}))
	defer next.Close()
	nextURL, _ := url.Parse(next.URL)
	authURL, _ := url.Parse("http://127.0.0.1:3000/api/v1/auth")

	handler, _, err := New(&config.Config{Secret: "routing-test", AuthURL: authURL, NextURL: nextURL, AdminID: 1, PaginationTake: 50}, nil)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		method, path string
		toNext       bool
		status       int
	}{
		// Its own route, not /api/v1/public/collections/{id} (500 for "links").
		{"GET", "/api/v1/public/collections/links", false, 400},
		{"POST", "/api/v1/search", false, 405},
		{"GET", "/api/v1/public/collections/1/rss", true, 200},
		{"GET", "/api/v1/users/5", false, 401},
		{"GET", "/api/v1/users/abc", false, 400},
		{"POST", "/api/v1/users/5", false, 405},
		{"PUT", "/api/v1/users/5/preference", false, 401},
		{"GET", "/api/v1/users/5/preference", false, 405},
		{"DELETE", "/api/v1/collections/5", false, 401},
		{"PATCH", "/api/v1/collections/5", false, 405},
		{"GET", "/api/v1/links", false, 401},
		// Its own route, not /api/v1/links/{id}.
		{"GET", "/api/v1/links/archive", false, 405},
		{"GET", "/dashboard", true, 200},
		{"GET", "/api/v1/tags/merge", false, 405},
		{"PATCH", "/api/v1/tokens", false, 405},
		{"DELETE", "/api/v1/public/collections/tags", false, 405},
		{"GET", "/api/v1/archives", false, 405},
		{"GET", "/api/v1/archives/5?format=9", false, 401},
		{"PUT", "/api/v1/archives/5", false, 405},
		{"GET", "/api/v1/preserved/token", false, 400},
		{"POST", "/api/v1/preserved/view", false, 405},
		{"GET", "/api/v1/avatar/0", false, 401},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if got := rec.Header().Get("X-Served-By") == "next"; got != c.toNext || rec.Code != c.status {
			t.Errorf("%s %s: to Next %v, status %d", c.method, c.path, got, rec.Code)
		}
	}
}
