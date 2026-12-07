// Package server routes requests: the endpoints moved to Go are served
// here, everything else is passed on to the Next.js app.
package server

import (
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hankeybannister/linkvault/apps/server/internal/accounts"
	"github.com/hankeybannister/linkvault/apps/server/internal/analytics"
	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/archives"
	"github.com/hankeybannister/linkvault/apps/server/internal/auth"
	"github.com/hankeybannister/linkvault/apps/server/internal/collections"
	"github.com/hankeybannister/linkvault/apps/server/internal/config"
	"github.com/hankeybannister/linkvault/apps/server/internal/highlights"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/links"
	"github.com/hankeybannister/linkvault/apps/server/internal/mail"
	"github.com/hankeybannister/linkvault/apps/server/internal/nextauth"
	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
	"github.com/hankeybannister/linkvault/apps/server/internal/search"
	"github.com/hankeybannister/linkvault/apps/server/internal/settings"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
	"github.com/hankeybannister/linkvault/apps/server/internal/tags"
)

// New builds the handler of the whole site. flush waits for the background
// work started by requests (analytics events); call it on shutdown.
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

	next := nextProxy(cfg)
	mux.Handle("/", next)

	return mux, deps.Analytics.Wait, nil
}

// nextProxy forwards a request to the Next.js app, keeping the original host
// and adding this hop to the X-Forwarded-* headers set by a reverse proxy in
// front (Caddy), so Next.js still builds the public URLs.
func nextProxy(cfg *config.Config) http.Handler {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(cfg.NextURL)
			pr.Out.Host = pr.In.Host

			if client, _, err := net.SplitHostPort(pr.In.RemoteAddr); err == nil {
				forwarded := client
				if prior := pr.In.Header.Get("X-Forwarded-For"); prior != "" {
					forwarded = prior + ", " + client
				}
				pr.Out.Header.Set("X-Forwarded-For", forwarded)
			}
			if pr.In.Header.Get("X-Forwarded-Host") == "" {
				pr.Out.Header.Set("X-Forwarded-Host", pr.In.Host)
			} else {
				pr.Out.Header.Set("X-Forwarded-Host", pr.In.Header.Get("X-Forwarded-Host"))
			}
			if proto := pr.In.Header.Get("X-Forwarded-Proto"); proto != "" {
				pr.Out.Header.Set("X-Forwarded-Proto", proto)
			} else if pr.In.TLS != nil {
				pr.Out.Header.Set("X-Forwarded-Proto", "https")
			} else {
				pr.Out.Header.Set("X-Forwarded-Proto", "http")
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			slog.Error("Next.js app unreachable", "path", r.URL.Path, "error", err)
			httpx.Response(w, http.StatusBadGateway, "Bad Gateway")
		},
	}
}
