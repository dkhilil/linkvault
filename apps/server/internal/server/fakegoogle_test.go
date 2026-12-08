package server

import (
	"context"
	"flag"
	"net/http"
	"net/url"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/backup"
	"github.com/hankeybannister/linkvault/apps/server/internal/backup/backuptest"
	"github.com/hankeybannister/linkvault/apps/server/internal/config"
	"github.com/hankeybannister/linkvault/apps/server/internal/db"
)

var (
	fakeGoogleServe   = flag.String("fakegoogle.serve", "", "serve the whole site on this address (e.g. :3130) with Google stood in by a fake, until killed")
	fakeGoogleAddr    = flag.String("fakegoogle.google", "127.0.0.1:3131", "the fake Google's address")
	fakeGoogleOrigin  = flag.String("fakegoogle.origin", "http://localhost:3130", "the site's origin as the browser sees it")
	fakeGoogleStorage = flag.String("fakegoogle.storage", "", "the storage folder (default: a temporary one)")
)

// TestServeWithFakeGoogle is for trying the Google Drive backup by hand
// without a Google account: the site with the environment's settings, its
// backup talking to backuptest's fake Google (whose consent page has Allow
// and Cancel buttons, and /_fake/files lists the fake Drive). Run from
// apps/server:
//
//	go test ./internal/server -run TestServeWithFakeGoogle -timeout 0 -fakegoogle.serve=:3130
func TestServeWithFakeGoogle(t *testing.T) {
	if *fakeGoogleServe == "" {
		t.Skip("-fakegoogle.serve is not set")
	}
	fake, err := backuptest.NewAt(*fakeGoogleAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer fake.Close()
	googleEndpoints = backup.EndpointsAt(fake.URL)

	t.Chdir("../../../..")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AuthURL, err = url.Parse(*fakeGoogleOrigin + "/api/v1/auth"); err != nil {
		t.Fatal(err)
	}
	cfg.Backup.ClientID, cfg.Backup.ClientSecret = fake.ClientID, fake.ClientSecret
	cfg.Public.GoogleDriveBackup = true
	cfg.Storage = config.StorageConfig{Dir: *fakeGoogleStorage}
	if cfg.Storage.Dir == "" {
		cfg.Storage.Dir = t.TempDir()
	}
	pool, err := db.Open(context.Background(), cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	handler, flush, err := New(cfg, pool)
	if err != nil {
		t.Fatal(err)
	}
	defer flush()
	t.Logf("site on %s (%s), fake Google on %s, storage in %s", *fakeGoogleServe, *fakeGoogleOrigin, fake.URL, cfg.Storage.Dir)
	t.Fatal(http.ListenAndServe(*fakeGoogleServe, handler))
}
