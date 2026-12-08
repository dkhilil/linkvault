package server

import (
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/config"
)

// The routes of every package fit in one ServeMux (it panics on ambiguous
// patterns), and the web UI answers the other paths.
func TestRouting(t *testing.T) {
	authURL, _ := url.Parse("http://127.0.0.1:3000/api/v1/auth")

	ui := t.TempDir()
	if err := os.WriteFile(filepath.Join(ui, "index.html"), []byte("<!doctype html>"), 0o644); err != nil {
		t.Fatal(err)
	}

	handler, _, err := New(&config.Config{Secret: "routing-test", AuthURL: authURL, UIDir: ui, AdminID: 1, PaginationTake: 50}, nil)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		method, path string
		status       int
	}{
		// Its own route, not /api/v1/public/collections/{id} (500 for "links").
		{"GET", "/api/v1/public/collections/links", 400},
		{"POST", "/api/v1/search", 405},
		// Its own route, not /api/v1/public/collections/{id}; 404 for "abc" as in Next.js.
		{"GET", "/api/v1/public/collections/abc/rss", 404},
		{"GET", "/api/v1/users/5", 401},
		{"GET", "/api/v1/users/abc", 400},
		{"POST", "/api/v1/users/5", 405},
		{"PUT", "/api/v1/users/5/preference", 401},
		{"GET", "/api/v1/users/5/preference", 405},
		{"DELETE", "/api/v1/collections/5", 401},
		{"PATCH", "/api/v1/collections/5", 405},
		{"GET", "/api/v1/links", 401},
		// Its own route, not /api/v1/links/{id}.
		{"GET", "/api/v1/links/archive", 405},
		{"GET", "/dashboard", 200},
		{"GET", "/assets/missing.js", 404},
		{"GET", "/api/v1/not-ported", 404},
		{"POST", "/api/v1/links/", 308},
		{"GET", "/public/collections/abc/rss", 404},
		{"POST", "/public/collections/1/rss", 405},
		{"GET", "/api/v1/tags/merge", 405},
		{"PATCH", "/api/v1/tokens", 405},
		{"DELETE", "/api/v1/public/collections/tags", 405},
		{"GET", "/api/v1/archives", 405},
		{"GET", "/api/v1/archives/5?format=9", 401},
		{"PUT", "/api/v1/archives/5", 405},
		{"GET", "/api/v1/preserved/token", 400},
		{"POST", "/api/v1/preserved/view", 405},
		{"GET", "/api/v1/avatar/0", 401},
		{"GET", "/api/v1/auth/forgot-password", 405},
		{"POST", "/api/v1/auth/forgot-password", 400},
		{"POST", "/api/v1/auth/reset-password", 400},
		{"PUT", "/api/v1/auth/reset-password", 405},
		{"POST", "/api/v1/auth/verify-email", 400},
		{"GET", "/api/v1/auth/verify-email", 405},
		// Email isn't configured.
		{"POST", "/api/v1/auth/request-verification-email", 400},
		{"GET", "/api/v1/auth/request-verification-email", 405},
		{"GET", "/api/v1/rss", 401},
		{"PUT", "/api/v1/rss", 405},
		{"DELETE", "/api/v1/rss/5", 401},
		{"GET", "/api/v1/rss/5", 405},
		{"GET", "/api/v1/getFavicon", 400},
		{"POST", "/api/v1/getFavicon", 405},
		{"GET", "/api/v1/worker", 401},
		{"POST", "/api/v1/worker", 405},
		{"DELETE", "/api/v1/worker/preservation", 401},
		{"GET", "/api/v1/worker/preservation", 405},
		{"GET", "/api/v1/migration", 401},
		{"POST", "/api/v1/migration", 401},
		{"PUT", "/api/v1/migration", 405},
		// Google Drive backup isn't configured.
		{"GET", "/api/v1/backup", 404},
		{"POST", "/api/v1/backup", 405},
		{"POST", "/api/v1/backup/run", 404},
		{"GET", "/api/v1/backup/run", 405},
		{"DELETE", "/api/v1/backup/google", 404},
		{"GET", "/api/v1/backup/google", 405},
		{"GET", "/api/v1/backup/google/connect", 404},
		{"POST", "/api/v1/backup/google/connect", 405},
		{"GET", "/api/v1/backup/google/callback", 404},
		{"DELETE", "/api/v1/backup/google/callback", 405},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != c.status {
			t.Errorf("%s %s: status %d, want %d", c.method, c.path, rec.Code, c.status)
		}
	}
}

// With the Google OAuth client configured, the backup routes ask for a
// signed-in user, and a schedule that isn't a cron expression stops the
// server from starting.
func TestBackupRouting(t *testing.T) {
	authURL, _ := url.Parse("http://127.0.0.1:3000/api/v1/auth")
	cfg := &config.Config{Secret: "routing-test", AuthURL: authURL, UIDir: t.TempDir(), AdminID: 1, PaginationTake: 50,
		Backup: config.BackupConfig{ClientID: "id", ClientSecret: "secret", Schedule: "0 3 * * *", Keep: 14}}
	handler, flush, err := New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer flush()
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/backup"},
		{"POST", "/api/v1/backup/run"},
		{"DELETE", "/api/v1/backup/google"},
		{"GET", "/api/v1/backup/google/connect"},
		{"GET", "/api/v1/backup/google/callback"},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != 401 {
			t.Errorf("%s %s: status %d, want 401", c.method, c.path, rec.Code)
		}
	}

	cfg.Backup.Schedule = "every night"
	if _, _, err := New(cfg, nil); err == nil {
		t.Error("New accepted BACKUP_SCHEDULE=\"every night\"")
	}
}
