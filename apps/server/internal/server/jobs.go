package server

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dkhilil/linkvault/apps/server/internal/adblock"
	"github.com/dkhilil/linkvault/apps/server/internal/api"
	"github.com/dkhilil/linkvault/apps/server/internal/archives"
	"github.com/dkhilil/linkvault/apps/server/internal/browser"
	"github.com/dkhilil/linkvault/apps/server/internal/chat"
	"github.com/dkhilil/linkvault/apps/server/internal/config"
	"github.com/dkhilil/linkvault/apps/server/internal/pageclean"
	"github.com/dkhilil/linkvault/apps/server/internal/preserve"
	"github.com/dkhilil/linkvault/apps/server/internal/preview"
	"github.com/dkhilil/linkvault/apps/server/internal/rss"
	"github.com/dkhilil/linkvault/apps/server/internal/safefetch"
	"github.com/dkhilil/linkvault/apps/server/internal/searchindex"
	"github.com/dkhilil/linkvault/apps/server/internal/ssrfproxy"
	"github.com/dkhilil/linkvault/apps/server/internal/storage"
)

// StartJobs starts the background work: preserving new links, keeping the
// search index and (with a chat model configured) the chat's passages
// current, and polling RSS feeds. stop cancels them, waits for them to
// finish and closes the browser.
func StartJobs(cfg *config.Config, pool *pgxpool.Pool) (stop func(), err error) {
	files, err := storage.New(cfg.Storage)
	if err != nil {
		return nil, err
	}
	now := time.Now
	proxy := ssrfproxy.New(safefetch.Default)
	pages := browser.New(browser.LoadSettings(os.Getenv), proxy)

	preserver := &preserve.Worker{
		Pool:    pool,
		Storage: files,
		Previews: preview.Generator{
			DB: pool, Storage: files, MaxMB: archives.LoadSettings(os.Getenv).PreviewMaxMB, Now: now,
		},
		Fetch:   safefetch.Default,
		Browser: browserPages{pages},
		Clean: pageCleaner{&pageclean.Cleaner{
			Lists: &adblock.Loader{Fetch: safefetch.Default, URLs: adblock.Lists, Now: now},
		}},
		ProxyURL: proxy.URL,
		Settings: preserve.LoadSettings(os.Getenv),
		Now:      now,
	}
	feeds := &rss.Handler{
		Deps:     &api.Deps{Pool: pool, Config: cfg, Storage: files, Now: now},
		Fetch:    safefetch.Default,
		Settings: rss.LoadSettings(os.Getenv),
	}

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { preserver.Run(ctx) })
	wg.Go(func() { searchindex.Run(ctx, pool, searchindex.LoadSettings(os.Getenv)) })
	wg.Go(func() { feeds.Run(ctx) })
	if s := chat.LoadSettings(os.Getenv); s.Enabled() {
		provider := &chat.Provider{Settings: s, Choice: &chat.ModelChoice{Pool: pool, Now: now}}
		indexer := &chat.Indexer{Pool: pool, Provider: provider, Now: now}
		wg.Go(func() { indexer.Run(ctx) })
		filer := &chat.Filer{Pool: pool, Provider: provider, Storage: files, Move: s.AutoFile, Now: now}
		wg.Go(func() { filer.Run(ctx) })
	}

	return func() {
		cancel()
		wg.Wait()
		pages.Close()
		proxy.Close()
	}, nil
}

// browserPages hands preserve the browser's pages. The two packages don't
// import each other, so their PDF options are separate, identical types.
type browserPages struct{ m *browser.Manager }

func (b browserPages) NewPage(ctx context.Context) (preserve.Page, error) {
	p, err := b.m.NewPage(ctx)
	if err != nil {
		return nil, err
	}
	return page{p}, nil
}

type page struct{ *browser.Page }

func (p page) PDF(ctx context.Context, o preserve.PDFOptions) ([]byte, error) {
	return p.Page.PDF(ctx, browser.PDFOptions(o))
}

// pageCleaner cleans the browser pages browserPages hands out.
type pageCleaner struct{ c *pageclean.Cleaner }

func (c pageCleaner) Prepare(ctx context.Context) { c.c.Prepare(ctx) }

func (c pageCleaner) CookieBanners(ctx context.Context, p preserve.Page) bool {
	return c.c.CookieBanners(ctx, p.(page).Page)
}

func (c pageCleaner) Ads(ctx context.Context, p preserve.Page) { c.c.Ads(ctx, p.(page).Page) }
