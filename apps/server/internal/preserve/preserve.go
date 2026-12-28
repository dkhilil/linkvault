// Package preserve is the background link preservation: links not preserved
// yet are picked fairly across users, opened in a browser and kept as a
// screenshot, PDF, reader view, single-file HTML (monolith) and preview, as
// their owner's or tags' archive settings ask.
package preserve

import (
	"context"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dkhilil/linkvault/apps/server/internal/js"
	"github.com/dkhilil/linkvault/apps/server/internal/preview"
	"github.com/dkhilil/linkvault/apps/server/internal/safefetch"
	"github.com/dkhilil/linkvault/apps/server/internal/storage"
)

// Page is one tab in an isolated browser context.
type Page interface {
	// Goto navigates and waits for DOMContentLoaded.
	Goto(ctx context.Context, url string) error
	// SetContent replaces the document and waits for DOMContentLoaded.
	SetContent(ctx context.Context, html string) error
	// Content is the serialized DOM, like Playwright's page.content().
	Content(ctx context.Context) (string, error)
	// VisibleContent is Content without the elements that aren't displayed,
	// "" when that would leave the page with next to no text.
	VisibleContent(ctx context.Context) (string, error)
	// Evaluate runs a JS expression, awaiting a Promise result, and
	// JSON-decodes the result into out (null for undefined).
	Evaluate(ctx context.Context, expr string, out any) error
	// Screenshot is a JPEG of the viewport or the full page; quality 0 is the
	// browser's default.
	Screenshot(ctx context.Context, fullPage bool, quality int) ([]byte, error)
	PDF(ctx context.Context, o PDFOptions) ([]byte, error)
	// Close closes the page's isolated browser context.
	Close() error
}

// PDFOptions are the page.pdf() options the worker uses.
type PDFOptions struct {
	WidthPx, HeightPx float64
	PrintBackground   bool
	// MarginTop and MarginBottom are CSS lengths like "15px".
	MarginTop, MarginBottom string
}

// Cleaner clears cookie banners and hides ads in a page before it's
// preserved.
type Cleaner interface {
	// Prepare gets what cleaning needs (the ad lists), before a link's
	// browser time starts so it doesn't count against it.
	Prepare(ctx context.Context)
	// CookieBanners clicks through or hides the page's cookie banners and
	// reports whether it did.
	CookieBanners(ctx context.Context, page Page) bool
	// Ads hides the page's ads and takes the elements loading them out.
	Ads(ctx context.Context, page Page)
}

// Browser opens pages.
type Browser interface {
	// NewPage opens a fresh isolated context (own cookies/cache, Desktop
	// Chrome emulation) with one tab; it launches, relaunches or rotates the
	// browser as needed.
	NewPage(ctx context.Context) (Page, error)
}

// Settings are the environment variables preservation reads. Counts and
// durations that aren't a positive number take their default rather than
// stalling or spinning the loop.
type Settings struct {
	// TakeCount is ARCHIVE_TAKE_COUNT (5): links preserved at once.
	TakeCount int
	// Interval is ARCHIVE_SCRIPT_INTERVAL seconds (10) between batches.
	Interval time.Duration
	// BrowserTimeout is BROWSER_TIMEOUT minutes (5) for one link.
	BrowserTimeout time.Duration
	// Disabled is (DISABLE_BROWSER || DISABLE_PRESERVATION) === "true":
	// links are only marked as preserved, with every format unavailable.
	Disabled bool
	// EmailProvider (NEXT_PUBLIC_EMAIL_PROVIDER=true) leaves out the links
	// of users who haven't verified their email.
	EmailProvider bool
	// IgnoreURLSizeLimit (IGNORE_URL_SIZE_LIMIT=true) skips the HEAD request
	// telling images and PDFs apart from pages.
	IgnoreURLSizeLimit bool
	// TextContentLimit is TEXT_CONTENT_LIMIT: the reader text kept for
	// search, in UTF-16 units; 0 keeps all of it.
	TextContentLimit int
	// AutoscrollTimeout is AUTOSCROLL_TIMEOUT seconds (30) of scrolling
	// before the screenshot and PDF, so lazy content loads.
	AutoscrollTimeout time.Duration
	// PDFMarginTop and PDFMarginBottom are PDF_MARGIN_TOP/BOTTOM ("15px").
	PDFMarginTop, PDFMarginBottom string
	// MonolithOptions are MONOLITH_CUSTOM_OPTIONS, split on spaces, or
	// -j -F -q.
	MonolithOptions []string
	// The largest file kept of each format, in MB: SCREENSHOT_MAX_BUFFER,
	// PDF_MAX_BUFFER, READABILITY_MAX_BUFFER and MONOLITH_MAX_BUFFER (100
	// each). NaN (a value that isn't a number) means no limit. The
	// preview's is the preview.Generator's.
	ScreenshotMaxMB, PDFMaxMB, ReadabilityMaxMB, MonolithMaxMB float64
}

// LoadSettings reads the settings with getenv (os.Getenv outside tests).
func LoadSettings(getenv func(string) string) Settings {
	positive := func(key string, fallback float64) float64 {
		if n := js.Number(getenv(key)); n > 0 && !math.IsInf(n, 1) {
			return n
		}
		return fallback
	}
	mb := func(key string) float64 {
		if v := getenv(key); v != "" {
			return js.Number(v)
		}
		return 100
	}
	or := func(key, fallback string) string {
		if v := getenv(key); v != "" {
			return v
		}
		return fallback
	}
	disabled := getenv("DISABLE_BROWSER")
	if disabled == "" {
		disabled = getenv("DISABLE_PRESERVATION")
	}
	monolithOptions := []string{"-j", "-F", "-q"}
	if v := getenv("MONOLITH_CUSTOM_OPTIONS"); v != "" {
		monolithOptions = strings.Fields(v)
	}
	textLimit := 0
	if n := js.Number(getenv("TEXT_CONTENT_LIMIT")); n >= 1 && n < math.MaxInt32 {
		textLimit = int(n)
	}
	return Settings{
		TakeCount:          int(positive("ARCHIVE_TAKE_COUNT", 5)),
		Interval:           seconds(positive("ARCHIVE_SCRIPT_INTERVAL", 10)),
		BrowserTimeout:     seconds(60 * positive("BROWSER_TIMEOUT", 5)),
		Disabled:           disabled == "true",
		EmailProvider:      getenv("NEXT_PUBLIC_EMAIL_PROVIDER") == "true",
		IgnoreURLSizeLimit: getenv("IGNORE_URL_SIZE_LIMIT") == "true",
		TextContentLimit:   textLimit,
		AutoscrollTimeout:  seconds(positive("AUTOSCROLL_TIMEOUT", 30)),
		PDFMarginTop:       or("PDF_MARGIN_TOP", "15px"),
		PDFMarginBottom:    or("PDF_MARGIN_BOTTOM", "15px"),
		MonolithOptions:    monolithOptions,
		ScreenshotMaxMB:    mb("SCREENSHOT_MAX_BUFFER"),
		PDFMaxMB:           mb("PDF_MAX_BUFFER"),
		ReadabilityMaxMB:   mb("READABILITY_MAX_BUFFER"),
		MonolithMaxMB:      mb("MONOLITH_MAX_BUFFER"),
	}
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// Worker preserves links.
type Worker struct {
	Pool     *pgxpool.Pool
	Storage  storage.Storage
	Previews preview.Generator
	// Fetch makes every server-side request of a user-supplied URL.
	Fetch   *safefetch.Client
	Browser Browser
	// Clean clears cookie banners and hides ads for owners who want that;
	// nil leaves pages as they are.
	Clean Cleaner
	// ProxyURL is the address of the SSRF-checking proxy monolith's
	// requests go through, unless Fetch allows private network access.
	ProxyURL func(ctx context.Context) (string, error)
	Settings Settings
	Now      func() time.Time
}

// Run preserves batches of links until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) {
	slog.Info("starting link processing")
	for {
		links, err := w.pick(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("could not pick links to preserve", "error", err)
		}
		if len(links) > 0 {
			w.process(ctx, links)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(w.Settings.Interval):
		}
	}
}

// process preserves links concurrently, then reports how many remain.
func (w *Worker) process(ctx context.Context, links []*link) {
	var wg sync.WaitGroup
	for _, l := range links {
		wg.Go(func() {
			slog.Info("preserving link", "url", l.URL, "userId", l.OwnerID)
			if err := w.archive(ctx, l); err != nil {
				slog.Error("could not preserve link", "url", l.URL, "userId", l.OwnerID, "error", err)
				return
			}
			slog.Info("preserved link", "url", l.URL, "userId", l.OwnerID)
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	var left int
	if err := w.Pool.QueryRow(ctx, `SELECT count(*) FROM "Link" WHERE "lastPreserved" IS NULL AND url IS NOT NULL`).Scan(&left); err != nil {
		slog.Error("could not count the links left to preserve", "error", err)
		return
	}
	slog.Info("processed " + plural(len(links), "link") + ", " + strconv.Itoa(left) + " left")
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

// now is a timestamp as Prisma writes them: UTC, in milliseconds.
func (w *Worker) now() time.Time { return w.Now().UTC().Truncate(time.Millisecond) }
