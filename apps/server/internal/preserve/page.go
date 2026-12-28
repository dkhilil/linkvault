package preserve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"

	"github.com/dkhilil/linkvault/apps/server/internal/safefetch"
	"github.com/dkhilil/linkvault/apps/server/internal/storage"
)

const (
	// metaDescriptionLength is the longest meta description kept.
	metaDescriptionLength = 500
	// previewQuality is the JPEG quality of a preview taken of the page.
	previewQuality = 20
	// The size of a PDF page, in CSS pixels.
	pdfWidth, pdfHeight = 1366, 1931
)

// preserve is the body of archiveHandler's race with the browser timeout.
func (w *Worker) preserve(ctx context.Context, l *link, page Page) error {
	linkType, extension, err := w.linkType(ctx, l)
	if err != nil {
		return err
	}
	if l.Archive.Wayback {
		// Fire and forget: the link's timeout doesn't cut it short.
		go sendToWayback(context.WithoutCancel(ctx), l.URL)
	}

	switch {
	case linkType == "image" && l.Image == "":
		return w.saveDownload(ctx, l, "image", extension, w.Settings.ScreenshotMaxMB)
	case linkType == "pdf" && l.PDF == "":
		return w.saveDownload(ctx, l, "pdf", "pdf", w.Settings.PDFMaxMB)
	}

	if err := page.Goto(ctx, l.URL); err != nil {
		return err
	}
	// A page uploaded beforehand is preserved instead of the live one.
	showingUpload := false
	if strings.HasSuffix(l.Monolith, ".html") {
		if html, ok := w.readStored(ctx, l.Monolith); ok {
			if err := page.SetContent(ctx, html); err != nil {
				return err
			}
			showingUpload = true
		}
	}

	// Cookie banners are cleared and ads hidden if the owner wants that,
	// except on a page the user uploaded, which is kept as they saved it.
	// Ads are hidden again before each capture, since pages keep adding them
	// as they load and scroll.
	clean := w.Clean != nil && l.HideCookieBannersAndAds && !showingUpload
	hideAds := func() {
		if clean {
			w.Clean.Ads(ctx, page)
		}
	}
	if clean && w.Clean.CookieBanners(ctx, page) {
		slog.Info("cleared a cookie banner", "linkId", l.ID)
	}

	if err := w.saveMetaDescription(ctx, l, page); err != nil {
		return err
	}
	hideAds()
	content, err := page.Content(ctx)
	if err != nil {
		return err
	}
	if l.Preview == "" {
		if err := w.savePreview(ctx, l, page); err != nil {
			return err
		}
	}
	if l.Archive.Readable && l.Readable == "" {
		// The reader view and the text the chat searches are what a reader
		// sees: a dismissed cookie banner or a hidden ad stays in the DOM,
		// and its text would otherwise end up in both.
		visible, err := page.VisibleContent(ctx)
		if err != nil {
			return err
		}
		if visible == "" {
			visible = content
		}
		if err := w.saveReadability(ctx, l, visible); err != nil {
			return err
		}
	}
	if l.Archive.Screenshot && l.Image == "" || l.Archive.PDF && l.PDF == "" {
		if err := w.saveScreenshotAndPDF(ctx, l, page, hideAds); err != nil {
			return err
		}
	}
	if l.Archive.Monolith && l.Monolith == "" {
		if err := w.saveMonolith(ctx, l, content); err != nil {
			slog.Error("could not preserve the link with monolith", "linkId", l.ID, "error", err)
		}
	}
	return nil
}

// readStored is a stored file as text; ok is false when it can't be read,
// as readFile answered a missing file with a text/plain "File not found."
func (w *Worker) readStored(ctx context.Context, path string) (string, bool) {
	f, err := w.Storage.Read(ctx, path)
	if err != nil {
		if !errors.Is(err, storage.ErrNotExist) {
			slog.Error("could not read the uploaded page", "path", path, "error", err)
		}
		return "", false
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		slog.Error("could not read the uploaded page", "path", path, "error", err)
		return "", false
	}
	return string(data), true
}

// saveMetaDescription keeps the page's meta description, trimmed and cut to
// metaDescriptionLength UTF-16 units without splitting a character.
func (w *Worker) saveMetaDescription(ctx context.Context, l *link, page Page) error {
	var description *string
	if err := page.Evaluate(ctx, `document.querySelector('meta[name="description"]')?.getAttribute("content") ?? null`, &description); err != nil {
		return err
	}
	if description != nil {
		cut := shortenText(jsTrim(*description), metaDescriptionLength)
		description = &cut
	}
	_, err := w.Pool.Exec(ctx, `UPDATE "Link" SET "metaDescription" = COALESCE($2, "metaDescription"), "updatedAt" = $3 WHERE id = $1`,
		l.ID, description, w.now())
	return err
}

// savePreview is handleArchivePreview: the preview made of the page's
// og:image, else a screenshot of the viewport.
func (w *Worker) savePreview(ctx context.Context, l *link, page Page) error {
	var ogImage *string
	if err := page.Evaluate(ctx, `document.querySelector('meta[property="og:image"]')?.content ?? null`, &ogImage); err != nil {
		return err
	}
	if ogImage != nil && *ogImage != "" {
		imageURL := *ogImage
		if !strings.HasPrefix(imageURL, "http://") && !strings.HasPrefix(imageURL, "https://") {
			var origin string
			if err := page.Evaluate(ctx, `document.location.origin`, &origin); err != nil {
				return err
			}
			if !strings.HasPrefix(imageURL, "/") {
				imageURL = "/" + imageURL
			}
			imageURL = origin + imageURL
		}
		if w.previewFromImage(ctx, l, imageURL) {
			return nil
		}
	}

	shot, err := page.Screenshot(ctx, false, previewQuality)
	if err != nil {
		return err
	}
	if overMB(shot, w.Previews.MaxMB) {
		slog.Error("could not generate a preview: buffer size exceeded", "linkId", l.ID)
		return nil
	}
	return w.store(ctx, l.ID, "preview", fmt.Sprintf("archives/preview/%d/%d.jpeg", l.CollectionID, l.ID), shot)
}

// previewFromImage makes the preview of the image at imageURL. Any failure
// (an unreachable og:image, say) falls back to a screenshot rather than
// failing the link. The image is held to SCREENSHOT_MAX_BUFFER, the limit of
// a downloaded image.
func (w *Worker) previewFromImage(ctx context.Context, l *link, imageURL string) bool {
	resp, err := w.Fetch.Get(ctx, imageURL)
	if err != nil {
		var unsafe *safefetch.UnsafeURLError
		if !errors.As(err, &unsafe) {
			slog.Info("could not fetch the page's og:image", "url", imageURL, "error", err)
		}
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return false
	}
	data, ok, err := readUpTo(resp.Body, w.Settings.ScreenshotMaxMB)
	switch {
	case err != nil:
		slog.Info("could not read the page's og:image", "url", imageURL, "error", err)
		return false
	case !ok:
		slog.Info("the page's og:image is over SCREENSHOT_MAX_BUFFER", "url", imageURL)
		return false
	}
	return w.Previews.Generate(ctx, data, l.CollectionID, l.ID)
}

// autoScroll scrolls down the page 100 pixels every 100 ms until its end
// (then back to the top), for at most the given seconds, so lazily loaded
// content is in the screenshot and PDF.
const autoScroll = `(async (seconds) => {
	const timeout = new Promise((resolve) => setTimeout(resolve, seconds * 1000));
	const scrolling = new Promise((resolve) => {
		let totalHeight = 0;
		const distance = 100;
		const timer = setInterval(() => {
			const scrollHeight = document.body.scrollHeight;
			window.scrollBy(0, distance);
			totalHeight += distance;
			if (totalHeight >= scrollHeight) {
				clearInterval(timer);
				window.scroll(0, 0);
				resolve();
			}
		}, 100);
	});
	await Promise.race([scrolling, timeout]);
})`

// saveScreenshotAndPDF is handleScreenshotAndPdf: after scrolling through
// the page, a full-page screenshot and a PDF, as the settings ask, unless
// the link was deleted meanwhile. A failing format is logged; the other is
// still kept. hideAds runs after the scrolling, which loads more of them.
func (w *Worker) saveScreenshotAndPDF(ctx context.Context, l *link, page Page, hideAds func()) error {
	scroll := autoScroll + "(" + strconv.FormatFloat(w.Settings.AutoscrollTimeout.Seconds(), 'f', -1, 64) + ")"
	var ignored any
	if err := page.Evaluate(ctx, scroll, &ignored); err != nil {
		return err
	}
	hideAds()
	collectionID, exists, err := w.collectionOf(ctx, l.ID)
	if err != nil || !exists {
		return err
	}

	// The screenshot and the PDF are taken one after the other, so they
	// don't fight over the page's viewport.
	if l.Archive.Screenshot && !strings.HasPrefix(l.Image, "archive") {
		shot, err := page.Screenshot(ctx, true, 0)
		switch {
		case err != nil:
			slog.Error("could not take a screenshot", "linkId", l.ID, "error", err)
		case overMB(shot, w.Settings.ScreenshotMaxMB):
			slog.Error("could not preserve the link as a screenshot: buffer size exceeded", "linkId", l.ID)
		default:
			if err := w.store(ctx, l.ID, "image", fmt.Sprintf("archives/%d/%d.jpeg", collectionID, l.ID), shot); err != nil {
				return err
			}
		}
	}
	if l.Archive.PDF && !strings.HasPrefix(l.PDF, "archive") {
		pdf, err := page.PDF(ctx, PDFOptions{
			WidthPx: pdfWidth, HeightPx: pdfHeight, PrintBackground: true,
			MarginTop: w.Settings.PDFMarginTop, MarginBottom: w.Settings.PDFMarginBottom,
		})
		switch {
		case err != nil:
			slog.Error("could not print a PDF", "linkId", l.ID, "error", err)
		case overMB(pdf, w.Settings.PDFMaxMB):
			slog.Error("could not preserve the link as a PDF: buffer size exceeded", "linkId", l.ID)
		default:
			if err := w.store(ctx, l.ID, "pdf", fmt.Sprintf("archives/%d/%d.pdf", collectionID, l.ID), pdf); err != nil {
				return err
			}
		}
	}
	return nil
}
