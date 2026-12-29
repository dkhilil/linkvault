// Package server routes requests: the API and, for every other path, the
// web UI.
package server

import (
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dkhilil/linkvault/apps/server/internal/accounts"
	"github.com/dkhilil/linkvault/apps/server/internal/analytics"
	"github.com/dkhilil/linkvault/apps/server/internal/api"
	"github.com/dkhilil/linkvault/apps/server/internal/archives"
	"github.com/dkhilil/linkvault/apps/server/internal/auth"
	"github.com/dkhilil/linkvault/apps/server/internal/backup"
	"github.com/dkhilil/linkvault/apps/server/internal/chat"
	"github.com/dkhilil/linkvault/apps/server/internal/collections"
	"github.com/dkhilil/linkvault/apps/server/internal/config"
	"github.com/dkhilil/linkvault/apps/server/internal/favicon"
	"github.com/dkhilil/linkvault/apps/server/internal/highlights"
	"github.com/dkhilil/linkvault/apps/server/internal/links"
	"github.com/dkhilil/linkvault/apps/server/internal/mail"
	"github.com/dkhilil/linkvault/apps/server/internal/migration"
	"github.com/dkhilil/linkvault/apps/server/internal/nextauth"
	"github.com/dkhilil/linkvault/apps/server/internal/rss"
	"github.com/dkhilil/linkvault/apps/server/internal/safefetch"
	"github.com/dkhilil/linkvault/apps/server/internal/search"
	"github.com/dkhilil/linkvault/apps/server/internal/settings"
	"github.com/dkhilil/linkvault/apps/server/internal/spa"
	"github.com/dkhilil/linkvault/apps/server/internal/storage"
	"github.com/dkhilil/linkvault/apps/server/internal/tags"
	"github.com/dkhilil/linkvault/apps/server/internal/worker"
)

// googleEndpoints are Google's, or a stand-in's in tests.
var googleEndpoints = backup.Google

// New builds the handler of the whole site and starts the nightly backups.
// flush waits for the background work started by requests (analytics
// events, password reset emails, chat summaries) and stops the backups;
// call it on shutdown.
func New(cfg *config.Config, pool *pgxpool.Pool) (handler http.Handler, flush func(), err error) {
	now := time.Now

	codec, err := nextauth.NewCodec(cfg.Secret)
	if err != nil {
		return nil, nil, err
	}
	cookies := nextauth.Cookies{Secure: cfg.SecureCookies()}
	store := auth.NewStore(pool)

	credentials := &auth.Credentials{Store: store, Secret: cfg.Secret, Now: now}
	if cfg.Public.Demo {
		credentials.DemoUsername = cfg.Public.DemoUsername
	}
	if cfg.EmailEnabled() {
		sender, err := mail.NewSender(cfg.EmailServer, cfg.EmailFrom, cfg.TemplatesDir)
		if err != nil {
			return nil, nil, err
		}
		credentials.Mailer = sender
	}

	tokens := &auth.Tokens{Codec: codec, Cookies: cookies, Store: store, Now: now}
	files, err := storage.New(cfg.Storage)
	if err != nil {
		return nil, nil, err
	}
	deps := &api.Deps{
		Pool:        pool,
		Tokens:      tokens,
		Credentials: credentials,
		Config:      cfg,
		Analytics:   analytics.New(cfg.Public.PostHogKey, cfg.Public.PostHogHost),
		Storage:     files,
		Now:         now,
	}

	mux := http.NewServeMux()
	(&settings.Handler{Settings: cfg.Public, Version: cfg.Version}).Register(mux)
	(&auth.SessionAPI{Codec: codec, Tokens: tokens, Credentials: credentials, Store: store, Now: now}).Register(mux)
	(&auth.Web{
		Codec:       codec,
		Cookies:     cookies,
		CSRF:        nextauth.CSRF{Cookies: cookies, Secret: cfg.Secret},
		Tokens:      tokens,
		Credentials: credentials,
		Store:       store,
		AuthURL:     cfg.AuthURL,
		Now:         now,
	}).Register(mux)
	(&accounts.Handler{Deps: deps, BaseURL: os.Getenv("BASE_URL")}).Register(mux)
	(&tags.Handler{Deps: deps}).Register(mux)
	(&highlights.Handler{Deps: deps}).Register(mux)
	(&collections.Handler{Deps: deps}).Register(mux)
	(&search.Handler{Deps: deps}).Register(mux)
	(&links.Handler{Deps: deps, Fetch: safefetch.Default, Settings: links.LoadSettings(os.Getenv)}).Register(mux)
	(&archives.Handler{Deps: deps, Fetch: safefetch.Default, Settings: archives.LoadSettings(os.Getenv)}).Register(mux)
	(&rss.Handler{Deps: deps, Fetch: safefetch.Default, Settings: rss.LoadSettings(os.Getenv)}).Register(mux)
	(&favicon.Handler{Fetch: safefetch.Default}).Register(mux)
	(&worker.Handler{Deps: deps}).Register(mux)
	(&migration.Handler{Deps: deps, Settings: migration.LoadSettings(os.Getenv)}).Register(mux)
	chatSettings := chat.LoadSettings(os.Getenv)
	chats := &chat.Handler{
		Deps:     deps,
		Provider: &chat.Provider{Settings: chatSettings, Choice: &chat.ModelChoice{Pool: pool, Now: now}},
		Catalog:  &chat.Catalog{URL: chatSettings.ModelsURL, Now: now},
		Fetch:    safefetch.Default,
	}
	chats.Register(mux)
	backups, err := backup.New(deps, cfg.Backup, googleEndpoints)
	if err != nil {
		return nil, nil, err
	}
	backups.Register(mux)
	email := &auth.Email{Store: store, Credentials: credentials, BaseURL: os.Getenv("BASE_URL"), DemoBlocked: deps.DemoBlocked, Now: now}
	api.Handle(mux, "/api/v1/auth/forgot-password", api.Methods{"POST": email.ForgotPassword})
	api.Handle(mux, "/api/v1/auth/reset-password", api.Methods{"POST": email.ResetPassword})
	api.Handle(mux, "/api/v1/auth/verify-email", api.Methods{"POST": email.VerifyEmail})
	api.Handle(mux, "/api/v1/auth/request-verification-email", api.Methods{"POST": email.RequestVerificationEmail})

	// The paths no handler above took: the web UI, or 404 under /api/.
	mux.Handle("/", &spa.Handler{Dir: cfg.UIDir})

	backups.Start()
	return mux, func() { deps.Analytics.Wait(); email.Wait(); chats.Close(); backups.Close() }, nil
}
