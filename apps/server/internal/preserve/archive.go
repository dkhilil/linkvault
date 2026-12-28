package preserve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dkhilil/linkvault/apps/server/internal/safefetch"
	"github.com/dkhilil/linkvault/apps/server/internal/storage"
)

const (
	// headTimeout bounds the HEAD request telling the link's type.
	headTimeout = 10 * time.Second
	// waybackTimeout bounds the request asking the Wayback Machine to save
	// a page, which nothing waits for.
	waybackTimeout = 5 * time.Minute
	// waybackSave is where pages are sent to the Wayback Machine.
	waybackSave = "https://web.archive.org/save/"
)

// archive is archiveHandler: the link is kept in the formats it asks for,
// then marked as preserved with the formats it didn't get as unavailable,
// or its files are removed if it was deleted meanwhile. An error means a
// step failed; what was kept before it stays.
func (w *Worker) archive(ctx context.Context, l *link) error {
	skip, err := w.skip(ctx, l.URL)
	if err != nil {
		return err
	}
	if skip {
		_, err := w.Pool.Exec(ctx, `UPDATE "Link" SET "lastPreserved" = $2, readable = 'unavailable', image = 'unavailable',
			monolith = 'unavailable', pdf = 'unavailable', preview = 'unavailable', "indexVersion" = NULL, "updatedAt" = $2
			WHERE id = $1`, l.ID, w.now())
		return err
	}

	if w.Clean != nil && l.HideCookieBannersAndAds {
		w.Clean.Prepare(ctx)
	}
	timeout := w.Settings.BrowserTimeout
	actx, cancel := context.WithTimeoutCause(ctx, timeout, fmt.Errorf("the browser has been open for more than %v", timeout))
	defer cancel()
	page, err := w.Browser.NewPage(actx)
	if err != nil {
		return err
	}
	defer page.Close()

	err = w.preserveSafely(actx, l, page)
	if ctx.Err() != nil {
		// Shutting down: the link is preserved again on the next start
		// rather than kept with the little it got.
		return errors.Join(err, ctx.Err())
	}
	if err != nil && actx.Err() != nil {
		err = context.Cause(actx)
	}
	return errors.Join(err, w.finish(ctx, l))
}

// skip tells whether the link is only to be marked as preserved, with every
// format unavailable: preservation is disabled, or the URL is not one the
// server may fetch.
func (w *Worker) skip(ctx context.Context, url string) (bool, error) {
	if w.Settings.Disabled {
		return true, nil
	}
	if err := w.Fetch.CheckURL(ctx, url); err != nil {
		var unsafe *safefetch.UnsafeURLError
		// A URL that doesn't parse counts as unsafe; returning an error would
		// leave the link to fail again in every batch.
		if !errors.As(err, &unsafe) && !errors.Is(err, safefetch.ErrInvalidURL) {
			return false, err
		}
		return true, nil
	}
	return !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://"), nil
}

// preserveSafely is preserve with a panic turned into the link's error:
// the worker shares the server's process, and a page tripping a parser
// fails only its link.
func (w *Worker) preserveSafely(ctx context.Context, l *link, page Page) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return w.preserve(ctx, l, page)
}

// finish records the end of the link's preservation in one statement, so
// a link deleted meanwhile can't be half updated.
func (w *Worker) finish(ctx context.Context, l *link) error {
	tag, err := w.Pool.Exec(ctx, `UPDATE "Link" SET "lastPreserved" = $2,
		readable = COALESCE(NULLIF(readable, ''), 'unavailable'), image = COALESCE(NULLIF(image, ''), 'unavailable'),
		monolith = COALESCE(NULLIF(monolith, ''), 'unavailable'), pdf = COALESCE(NULLIF(pdf, ''), 'unavailable'),
		preview = COALESCE(NULLIF(preview, ''), 'unavailable'), "indexVersion" = NULL, "updatedAt" = $2
		WHERE id = $1`, l.ID, w.now())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return storage.RemoveLinkFiles(ctx, w.Storage, l.ID, l.CollectionID)
	}
	return nil
}

// linkType is determineLinkType: "pdf" or "image" (with the extension the
// image is kept under) by the Content-Type of a HEAD request, else "url".
// The link's type is updated to it.
func (w *Worker) linkType(ctx context.Context, l *link) (linkType, extension string, err error) {
	linkType, extension = "url", "png"
	contentType := w.contentType(ctx, l.URL)
	switch {
	case strings.Contains(contentType, "application/pdf"):
		linkType = "pdf"
	case strings.HasPrefix(contentType, "image"):
		linkType = "image"
		if strings.Contains(contentType, "image/jpeg") {
			extension = "jpeg"
		}
	}
	_, err = w.Pool.Exec(ctx, `UPDATE "Link" SET type = $2, "updatedAt" = $3 WHERE id = $1`, l.ID, linkType, w.now())
	return linkType, extension, err
}

// contentType is fetchHeaders' Content-Type: "" when IGNORE_URL_SIZE_LIMIT
// is set or the request fails.
func (w *Worker) contentType(ctx context.Context, url string) string {
	if w.Settings.IgnoreURLSizeLimit {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, headTimeout)
	defer cancel()
	resp, err := w.Fetch.Head(ctx, url)
	if err != nil {
		slog.Info("could not fetch the link's headers", "url", url, "error", err)
		return ""
	}
	resp.Body.Close()
	return resp.Header.Get("Content-Type")
}

// sendToWayback asks the Wayback Machine to save the page; failures are
// ignored. The address is the Wayback Machine's, so this is not a fetch of
// a user-supplied URL.
func sendToWayback(ctx context.Context, url string) {
	ctx, cancel := context.WithTimeout(ctx, waybackTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, waybackSave+url, nil)
	if err != nil {
		return
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml")
	req.Header.Set("Dnt", "1")
	req.Header.Set("Upgrade-Insecure-Requests", "1")
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/51.0.2704.103 Safari/537.36")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return
	}
	resp.Body.Close()
	if resp.StatusCode < 300 {
		slog.Info("sent to the Wayback Machine", "url", url)
	}
}

// saveDownload is imageHandler and pdfHandler: the URL's body kept as the
// link's image (with its preview) or PDF, when it's within maxMB.
func (w *Worker) saveDownload(ctx context.Context, l *link, column, extension string, maxMB float64) error {
	data, ok, err := w.download(ctx, l.URL, maxMB)
	if err != nil {
		return err
	}
	if !ok {
		slog.Error("could not preserve the link's "+column+": buffer size exceeded", "linkId", l.ID)
		return nil
	}
	collectionID, exists, err := w.collectionOf(ctx, l.ID)
	if err != nil || !exists {
		return err
	}
	if column == "image" {
		w.Previews.Generate(ctx, data, collectionID, l.ID)
	}
	return w.store(ctx, l.ID, column, fmt.Sprintf("archives/%d/%d.%s", collectionID, l.ID, extension), data)
}

// download is the body of a GET of url whatever the status; ok is false
// when it's over maxMB.
func (w *Worker) download(ctx context.Context, url string, maxMB float64) (data []byte, ok bool, err error) {
	resp, err := w.Fetch.Get(ctx, url)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	return readUpTo(resp.Body, maxMB)
}

// readUpTo reads r unless it's over maxMB; NaN means no limit, as JS
// comparisons with NaN are false.
func readUpTo(r io.Reader, maxMB float64) ([]byte, bool, error) {
	limit := 1024 * 1024 * maxMB
	if math.IsNaN(limit) || limit >= math.MaxInt64 {
		data, err := io.ReadAll(r)
		return data, err == nil, err
	}
	data, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, false, err
	}
	if float64(len(data)) > limit {
		return nil, false, nil
	}
	return data, true, nil
}

// overMB tells whether data is larger than maxMB (never for NaN).
func overMB(data []byte, maxMB float64) bool { return float64(len(data)) > 1024*1024*maxMB }

// collectionOf is the link's current collection; exists is false once the
// link is deleted.
func (w *Worker) collectionOf(ctx context.Context, linkID int) (collectionID int, exists bool, err error) {
	err = w.Pool.QueryRow(ctx, `SELECT "collectionId" FROM "Link" WHERE id = $1`, linkID).Scan(&collectionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return collectionID, err == nil, err
}

// store writes a preserved file and points the link's column at it. When
// the file can't be written the column stays empty, so the link ends up with
// the format unavailable.
func (w *Worker) store(ctx context.Context, linkID int, column, path string, data []byte) error {
	if err := w.Storage.Write(ctx, path, data); err != nil {
		slog.Error("could not write a preserved file", "path", path, "error", err)
		return nil
	}
	// column is one of the fixed names the callers pass, never input.
	_, err := w.Pool.Exec(ctx, `UPDATE "Link" SET `+column+` = $2, "updatedAt" = $3 WHERE id = $1`, linkID, path, w.now())
	return err
}
