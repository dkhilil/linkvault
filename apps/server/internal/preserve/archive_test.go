package preserve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/dkhilil/linkvault/apps/server/internal/api/apitest"
	"github.com/dkhilil/linkvault/apps/server/internal/preview"
	"github.com/dkhilil/linkvault/apps/server/internal/safefetch"
	"github.com/dkhilil/linkvault/apps/server/internal/searchindex"
)

// fakePage stands in for a browser tab showing html: code the worker runs
// in the page is answered from that html.
type fakePage struct {
	html string
	// visible is what VisibleContent answers, html when empty.
	visible string
	url     string
	// onGoto runs when the page is opened.
	onGoto     func()
	calls      []string
	pdfOptions PDFOptions
	closed     bool
}

var (
	screenshotJPEG = encodeImage(jpegImage)
	pdfFile        = []byte("%PDF-1.4 fake")
)

func (p *fakePage) Goto(_ context.Context, url string) error {
	p.calls = append(p.calls, "goto")
	p.url = url
	if p.onGoto != nil {
		p.onGoto()
	}
	return nil
}

func (p *fakePage) SetContent(_ context.Context, html string) error {
	p.calls = append(p.calls, "setContent")
	p.html = html
	return nil
}

func (p *fakePage) Content(context.Context) (string, error) { return p.html, nil }

func (p *fakePage) VisibleContent(context.Context) (string, error) {
	if p.visible != "" {
		return p.visible, nil
	}
	return p.html, nil
}

func (p *fakePage) Evaluate(_ context.Context, expr string, out any) error {
	var result any
	switch {
	case strings.Contains(expr, `meta[name="description"]`):
		if content, ok := p.meta("name", "description"); ok && content != nil {
			result = *content
		}
	case strings.Contains(expr, `meta[property="og:image"]`):
		if content, ok := p.meta("property", "og:image"); ok {
			result = ""
			if content != nil {
				result = *content
			}
		}
	case expr == "document.location.origin":
		u, err := url.Parse(p.url)
		if err != nil {
			return err
		}
		result = u.Scheme + "://" + u.Host
	case strings.HasPrefix(expr, autoScroll+"("):
		p.calls = append(p.calls, "autoscroll")
	default:
		return fmt.Errorf("unexpected expression %q", expr)
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

// meta finds the first <meta> whose attribute key is value; content is its
// content attribute, nil without one.
func (p *fakePage) meta(key, value string) (content *string, found bool) {
	doc, err := html.Parse(strings.NewReader(p.html))
	if err != nil {
		return nil, false
	}
	var find func(*html.Node) bool
	find = func(n *html.Node) bool {
		if n.Type == html.ElementNode && n.Data == "meta" && slices.Contains(n.Attr, html.Attribute{Key: key, Val: value}) {
			for _, a := range n.Attr {
				if a.Key == "content" {
					content = &a.Val
				}
			}
			return true
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if find(c) {
				return true
			}
		}
		return false
	}
	return content, find(doc)
}

func (p *fakePage) Screenshot(_ context.Context, fullPage bool, quality int) ([]byte, error) {
	if fullPage {
		p.calls = append(p.calls, fmt.Sprintf("screenshot full q%d", quality))
	} else {
		p.calls = append(p.calls, fmt.Sprintf("screenshot viewport q%d", quality))
	}
	return screenshotJPEG, nil
}

func (p *fakePage) PDF(_ context.Context, o PDFOptions) ([]byte, error) {
	p.calls = append(p.calls, "pdf")
	p.pdfOptions = o
	return pdfFile, nil
}

func (p *fakePage) Close() error {
	p.closed = true
	return nil
}

type fakeBrowser struct {
	page   *fakePage
	opened int
}

func (b *fakeBrowser) NewPage(context.Context) (Page, error) {
	b.opened++
	return b.page, nil
}

var jpegImage = func() image.Image {
	img := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for i := range img.Pix {
		img.Pix[i] = byte(i)
	}
	return img
}()

func encodeImage(img image.Image) []byte {
	var b bytes.Buffer
	jpeg.Encode(&b, img, nil)
	return b.Bytes()
}

func pngImage() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 20, 10))
	for x := range 20 {
		img.Set(x, 5, color.NRGBA{R: 200, A: 255})
	}
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

type fixture struct {
	*apitest.Env
	w       *Worker
	browser *fakeBrowser
}

// newFixture is a worker on the test database and a temporary folder,
// showing html in its one page. Requests stay on loopback and no HEAD
// request is made unless a test turns IgnoreURLSizeLimit off.
func newFixture(t *testing.T, pageHTML string) *fixture {
	t.Helper()
	e := apitest.New(t)
	b := &fakeBrowser{page: &fakePage{html: pageHTML}}
	settings := LoadSettings(func(string) string { return "" })
	settings.IgnoreURLSizeLimit = true
	return &fixture{Env: e, browser: b, w: &Worker{
		Pool:     e.Deps.Pool,
		Storage:  e.Deps.Storage,
		Previews: preview.Generator{DB: e.Deps.Pool, Storage: e.Deps.Storage, MaxMB: 10, Now: time.Now},
		Fetch:    &safefetch.Client{AllowPrivateNetworkAccess: true},
		Browser:  b,
		ProxyURL: func(context.Context) (string, error) { return "", errors.New("no proxy in this test") },
		Settings: settings,
		Now:      time.Now,
	}}
}

type linkOptions struct {
	url string
	// archive is the collection owner's settings.
	archive archiveSettings
	preview *string
	// tags are the archive settings of the link's tags.
	tags []map[string]bool
}

var unavailable = "unavailable"

// link creates a link in a collection of a new user, as the worker would
// pick it.
func (f *fixture) link(o linkOptions) *link {
	f.T.Helper()
	if o.url == "" {
		o.url = "https://example.com/article"
	}
	u := f.User("preserve")
	a := o.archive
	f.Exec(`UPDATE "User" SET "archiveAsScreenshot" = $2, "archiveAsMonolith" = $3, "archiveAsPDF" = $4, "archiveAsReadable" = $5,
		"archiveAsWaybackMachine" = $6 WHERE id = $1`, u.ID, a.Screenshot, a.Monolith, a.PDF, a.Readable, a.Wayback)
	ctx := context.Background()
	var collectionID, linkID int
	if err := f.Deps.Pool.QueryRow(ctx, `INSERT INTO "Collection" (name, "ownerId", "createdById", "updatedAt") VALUES ('Archive test', $1, $1, now()) RETURNING id`,
		u.ID).Scan(&collectionID); err != nil {
		f.T.Fatal(err)
	}
	if err := f.Deps.Pool.QueryRow(ctx, `INSERT INTO "Link" (name, url, "collectionId", "createdById", "collectionOrder", preview, "indexVersion", "updatedAt")
		VALUES ('Article', $1, $2, $3, 1, $4, $5, now()) RETURNING id`, o.url, collectionID, u.ID, o.preview, searchindex.Version).Scan(&linkID); err != nil {
		f.T.Fatal(err)
	}
	for i, tag := range o.tags {
		var tagID int
		if err := f.Deps.Pool.QueryRow(ctx, `INSERT INTO "Tag" (name, "ownerId", "archiveAsScreenshot", "archiveAsMonolith", "archiveAsPDF", "archiveAsReadable",
			"archiveAsWaybackMachine", "updatedAt") VALUES ($1, $2, $3, $4, $5, $6, $7, now()) RETURNING id`,
			fmt.Sprint("tag", i), u.ID, opt(tag, "screenshot"), opt(tag, "monolith"), opt(tag, "pdf"), opt(tag, "readable"), opt(tag, "wayback")).Scan(&tagID); err != nil {
			f.T.Fatal(err)
		}
		f.Exec(`INSERT INTO "_LinkToTag" ("A", "B") VALUES ($1, $2)`, linkID, tagID)
	}
	links, err := loadLinks(ctx, f.Deps.Pool, []int{linkID})
	if err != nil || len(links) != 1 {
		f.T.Fatal(links, err)
	}
	return links[0]
}

// opt is a tag's setting: unset is NULL.
func opt(tag map[string]bool, key string) *bool {
	if v, ok := tag[key]; ok {
		return &v
	}
	return nil
}

// saved is the link as the worker left it.
type saved struct {
	Type                                    string
	MetaDescription, TextContent            *string
	Image, PDF, Readable, Monolith, Preview *string
	LastPreserved                           *time.Time
	IndexVersion                            *int
}

func (f *fixture) saved(id int) saved {
	f.T.Helper()
	var s saved
	if err := f.Deps.Pool.QueryRow(context.Background(), `SELECT type, "metaDescription", "textContent", image, pdf, readable, monolith, preview,
		"lastPreserved", "indexVersion" FROM "Link" WHERE id = $1`, id).Scan(&s.Type, &s.MetaDescription, &s.TextContent, &s.Image, &s.PDF,
		&s.Readable, &s.Monolith, &s.Preview, &s.LastPreserved, &s.IndexVersion); err != nil {
		f.T.Fatal(err)
	}
	return s
}

func (f *fixture) file(path string) []byte {
	f.T.Helper()
	r, err := f.Deps.Storage.Read(context.Background(), path)
	if err != nil {
		f.T.Fatalf("%s: %v", path, err)
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		f.T.Fatal(err)
	}
	return data
}

func (f *fixture) exists(path string) bool {
	f.T.Helper()
	ok, err := f.Deps.Storage.Exists(context.Background(), path)
	if err != nil {
		f.T.Fatal(err)
	}
	return ok
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// An emoji is two UTF-16 units, so a plain cut keeps half of it, which the
// database refuses.
func TestArchiveMetaDescriptionCutInEmoji(t *testing.T) {
	description := strings.Repeat("d", 499) + "😀 and more"
	f := newFixture(t, `<html><head><meta name="description" content="  `+description+`"></head><body><p>Hello</p></body></html>`)
	l := f.link(linkOptions{preview: &unavailable})

	if err := f.w.archive(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	s := f.saved(l.ID)
	if str(s.MetaDescription) != strings.Repeat("d", 499) || s.LastPreserved == nil {
		t.Errorf("meta description %q, last preserved %v", str(s.MetaDescription), s.LastPreserved)
	}
	if !f.browser.page.closed {
		t.Error("page left open")
	}
}

func TestArchiveReaderTextCutInEmoji(t *testing.T) {
	article := `<html><head><title>Emoji</title></head><body><article><h1>Emoji</h1><p>` + strings.Repeat("😀", 1200) + `</p></article></body></html>`
	// Whatever comes before the emoji in the reader text, one of two limits
	// a unit apart cuts through one.
	for _, limit := range []int{1000, 1001} {
		f := newFixture(t, article)
		f.w.Settings.TextContentLimit = limit
		l := f.link(linkOptions{preview: &unavailable, archive: archiveSettings{Readable: true}})

		if err := f.w.archive(t.Context(), l); err != nil {
			t.Fatal(err)
		}
		s := f.saved(l.ID)
		path := fmt.Sprintf("archives/%d/%d_readability.json", l.CollectionID, l.ID)
		text := str(s.TextContent)
		if str(s.Readable) != path || jsLength(text) <= limit-2 || jsLength(text) > limit || !strings.HasSuffix(text, "😀") {
			t.Errorf("limit %d: readable %q, text of %d units ending %q", limit, str(s.Readable), jsLength(text), text[max(0, len(text)-8):])
		}

		var file map[string]any
		if err := json.Unmarshal(f.file(path), &file); err != nil {
			t.Fatal(err)
		}
		content, _ := file["content"].(string)
		fullText, _ := file["textContent"].(string)
		if !strings.Contains(content, strings.Repeat("😀", 1200)) || strings.Count(fullText, "😀") != 1200 ||
			file["length"] != float64(jsLength(fullText)) {
			t.Errorf("readable file %.300s", f.file(path))
		}
	}
}

func TestArchiveReaderTextUnlimited(t *testing.T) {
	words := make([]string, 400)
	for i := range words {
		words[i] = fmt.Sprint("word", i)
	}
	text := strings.Join(words, " ")
	f := newFixture(t, `<html><head><title>Long</title></head><body><article><h1>Long</h1><p>`+text+` 😀</p></article></body></html>`)
	f.w.Settings.TextContentLimit = 0
	l := f.link(linkOptions{preview: &unavailable, archive: archiveSettings{Readable: true}})

	if err := f.w.archive(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	if got := str(f.saved(l.ID).TextContent); !strings.Contains(got, text) || !strings.HasSuffix(strings.TrimRight(got, " "), "😀") {
		t.Errorf("text %q", got)
	}
}

// The readable file holds no active content, whatever the page had.
func TestArchiveReaderViewSanitized(t *testing.T) {
	paragraph := strings.Repeat("Reader views keep the words of an article and leave the rest of the page. ", 10)
	f := newFixture(t, `<html><head><title>Story</title><script>steal()</script></head><body><article><h1>Story</h1>
		<p onclick="steal()">`+paragraph+`<a href="javascript:steal()">link</a><img src="x.png" onerror="steal()"></p>
		<p>`+paragraph+`<iframe src="https://evil.example.com/"></iframe></p></article></body></html>`)
	l := f.link(linkOptions{preview: &unavailable, archive: archiveSettings{Readable: true}})

	if err := f.w.archive(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	var file article
	if err := json.Unmarshal(f.file(fmt.Sprintf("archives/%d/%d_readability.json", l.CollectionID, l.ID)), &file); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(file.Content, "Reader views keep the words") || regexp.MustCompile(`(?i)steal|onclick|onerror|javascript:|<iframe|<script`).MatchString(file.Content) {
		t.Errorf("content %s", file.Content)
	}
}

func TestArchiveSkipped(t *testing.T) {
	for _, c := range []struct {
		name, url string
		disabled  bool
		fetch     *safefetch.Client
	}{
		{name: "disabled", url: "https://example.com/", disabled: true},
		{name: "internal address", url: "http://127.0.0.1:9/admin", fetch: &safefetch.Client{}},
		{name: "internal host", url: "http://localhost/", fetch: &safefetch.Client{}},
		{name: "not http", url: "ftp://example.com/file"},
		{name: "upper-case scheme", url: "HTTPS://example.com/"},
		{name: "not a URL", url: "not a url"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, "<p>x</p>")
			f.w.Settings.Disabled = c.disabled
			if c.fetch != nil {
				f.w.Fetch = c.fetch
			}
			l := f.link(linkOptions{url: c.url, archive: archiveSettings{Screenshot: true, PDF: true, Readable: true, Monolith: true}})

			if err := f.w.archive(t.Context(), l); err != nil {
				t.Fatal(err)
			}
			s := f.saved(l.ID)
			for _, format := range []*string{s.Image, s.PDF, s.Readable, s.Monolith, s.Preview} {
				if str(format) != unavailable {
					t.Errorf("format %q", str(format))
				}
			}
			if s.LastPreserved == nil || s.IndexVersion != nil || f.browser.opened != 0 {
				t.Errorf("last preserved %v, index version %v, browser opened %d times", s.LastPreserved, s.IndexVersion, f.browser.opened)
			}
		})
	}
}

func TestArchiveImage(t *testing.T) {
	picture := pngImage()
	photo := encodeImage(jpegImage)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/picture.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(picture)
		case "/photo":
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(photo)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	for path, want := range map[string]struct {
		extension string
		data      []byte
	}{"/picture.png": {"png", picture}, "/photo": {"jpeg", photo}} {
		f := newFixture(t, "<p>not shown</p>")
		f.w.Settings.IgnoreURLSizeLimit = false
		l := f.link(linkOptions{url: srv.URL + path, archive: archiveSettings{Screenshot: true, PDF: true, Readable: true, Monolith: true}})

		if err := f.w.archive(t.Context(), l); err != nil {
			t.Fatal(err)
		}
		s := f.saved(l.ID)
		image := fmt.Sprintf("archives/%d/%d.%s", l.CollectionID, l.ID, want.extension)
		previewPath := fmt.Sprintf("archives/preview/%d/%d.jpeg", l.CollectionID, l.ID)
		if s.Type != "image" || str(s.Image) != image || !bytes.Equal(f.file(image), want.data) || str(s.Preview) != previewPath {
			t.Errorf("%s: type %q, image %q, preview %q", path, s.Type, str(s.Image), str(s.Preview))
		}
		if _, err := jpeg.Decode(bytes.NewReader(f.file(previewPath))); err != nil {
			t.Errorf("%s: preview %v", path, err)
		}
		if str(s.PDF) != unavailable || str(s.Readable) != unavailable || str(s.Monolith) != unavailable || len(f.browser.page.calls) != 0 {
			t.Errorf("%s: pdf %q, readable %q, monolith %q, page %v", path, str(s.PDF), str(s.Readable), str(s.Monolith), f.browser.page.calls)
		}
	}
}

// A page kept as a screenshot and a PDF only: its preview is made of its
// og:image, and the formats it didn't get are marked unavailable.
func TestArchivePage(t *testing.T) {
	ogImage := pngImage()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/article":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, "<p>live</p>")
		case "/images/og.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(ogImage)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	f := newFixture(t, `<html><head><meta property="og:image" content="images/og.png"></head><body><p>Article</p></body></html>`)
	f.w.Settings.IgnoreURLSizeLimit = false
	l := f.link(linkOptions{url: srv.URL + "/article", archive: archiveSettings{Screenshot: true, PDF: true}})

	if err := f.w.archive(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	s := f.saved(l.ID)
	image := fmt.Sprintf("archives/%d/%d.jpeg", l.CollectionID, l.ID)
	pdf := fmt.Sprintf("archives/%d/%d.pdf", l.CollectionID, l.ID)
	if s.Type != "url" || str(s.Image) != image || !bytes.Equal(f.file(image), screenshotJPEG) || str(s.PDF) != pdf || !bytes.Equal(f.file(pdf), pdfFile) {
		t.Errorf("type %q, image %q, pdf %q", s.Type, str(s.Image), str(s.PDF))
	}
	if want := (PDFOptions{WidthPx: 1366, HeightPx: 1931, PrintBackground: true, MarginTop: "15px", MarginBottom: "15px"}); f.browser.page.pdfOptions != want {
		t.Errorf("PDF options %+v", f.browser.page.pdfOptions)
	}
	// The preview is the og:image's, so no screenshot of the viewport.
	if want := []string{"goto", "autoscroll", "screenshot full q0", "pdf"}; !slices.Equal(f.browser.page.calls, want) {
		t.Errorf("page calls %v, want %v", f.browser.page.calls, want)
	}
	previewPath := fmt.Sprintf("archives/preview/%d/%d.jpeg", l.CollectionID, l.ID)
	if str(s.Preview) != previewPath || !f.exists(previewPath) {
		t.Errorf("preview %q", str(s.Preview))
	}
	if str(s.Readable) != unavailable || str(s.Monolith) != unavailable || s.LastPreserved == nil || s.IndexVersion != nil {
		t.Errorf("readable %q, monolith %q, last preserved %v, index version %v", str(s.Readable), str(s.Monolith), s.LastPreserved, s.IndexVersion)
	}
}

// A page uploaded as the link's monolith beforehand is preserved instead of
// the live one, and a page without og:image gets a viewport preview.
func TestArchiveUploadedPage(t *testing.T) {
	f := newFixture(t, `<html><head><meta name="description" content="live"></head><body></body></html>`)
	l := f.link(linkOptions{archive: archiveSettings{Monolith: true}})
	monolith := fmt.Sprintf("archives/%d/%d.html", l.CollectionID, l.ID)
	f.Exec(`UPDATE "Link" SET monolith = $2 WHERE id = $1`, l.ID, monolith)
	l.Monolith = monolith
	if err := f.Deps.Storage.Write(t.Context(), monolith, []byte(`<html><head><meta name="description" content="uploaded"></head></html>`)); err != nil {
		t.Fatal(err)
	}

	if err := f.w.archive(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	s := f.saved(l.ID)
	if str(s.MetaDescription) != "uploaded" || str(s.Monolith) != monolith {
		t.Errorf("meta description %q, monolith %q", str(s.MetaDescription), str(s.Monolith))
	}
	if want := []string{"goto", "setContent", "screenshot viewport q20"}; !slices.Equal(f.browser.page.calls, want) {
		t.Errorf("page calls %v, want %v", f.browser.page.calls, want)
	}
	previewPath := fmt.Sprintf("archives/preview/%d/%d.jpeg", l.CollectionID, l.ID)
	if str(s.Preview) != previewPath || !bytes.Equal(f.file(previewPath), screenshotJPEG) {
		t.Errorf("preview %q", str(s.Preview))
	}
}

// fakeCleaner notes its calls among the page's.
type fakeCleaner struct{ prepared int }

func (c *fakeCleaner) Prepare(context.Context) { c.prepared++ }

func (c *fakeCleaner) CookieBanners(_ context.Context, p Page) bool {
	p.(*fakePage).calls = append(p.(*fakePage).calls, "cookie banners")
	return true
}

func (c *fakeCleaner) Ads(_ context.Context, p Page) {
	p.(*fakePage).calls = append(p.(*fakePage).calls, "ads")
}

// Cookie banners are cleared once the page is open, and ads hidden before
// the page's HTML is read and again after scrolling, before the screenshot
// and PDF; not for owners who turned it off, or on an uploaded page.
func TestArchiveCleansPages(t *testing.T) {
	f := newFixture(t, `<html><body><p>Article</p></body></html>`)
	cleaner := &fakeCleaner{}
	f.w.Clean = cleaner
	l := f.link(linkOptions{archive: archiveSettings{Screenshot: true, PDF: true}, preview: &unavailable})
	if !l.HideCookieBannersAndAds {
		t.Fatal("the setting isn't on by default")
	}
	if err := f.w.archive(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	if want := []string{"goto", "cookie banners", "ads", "autoscroll", "ads", "screenshot full q0", "pdf"}; !slices.Equal(f.browser.page.calls, want) {
		t.Errorf("page calls %v, want %v", f.browser.page.calls, want)
	}
	if cleaner.prepared != 1 {
		t.Errorf("prepared %d times", cleaner.prepared)
	}

	off := f.link(linkOptions{archive: archiveSettings{Screenshot: true}, preview: &unavailable})
	f.Exec(`UPDATE "User" SET "hideCookieBannersAndAds" = false WHERE id = $1`, off.OwnerID)
	links, err := loadLinks(t.Context(), f.Deps.Pool, []int{off.ID})
	if err != nil || len(links) != 1 || links[0].HideCookieBannersAndAds {
		t.Fatalf("links %v, %v", links, err)
	}
	f.browser.page.calls = nil
	if err := f.w.archive(t.Context(), links[0]); err != nil {
		t.Fatal(err)
	}
	if want := []string{"goto", "autoscroll", "screenshot full q0"}; !slices.Equal(f.browser.page.calls, want) {
		t.Errorf("turned off: page calls %v, want %v", f.browser.page.calls, want)
	}

	uploaded := f.link(linkOptions{archive: archiveSettings{Screenshot: true}, preview: &unavailable})
	uploaded.Monolith = fmt.Sprintf("archives/%d/%d.html", uploaded.CollectionID, uploaded.ID)
	if err := f.Deps.Storage.Write(t.Context(), uploaded.Monolith, []byte(`<html><body>uploaded</body></html>`)); err != nil {
		t.Fatal(err)
	}
	f.browser.page.calls = nil
	if err := f.w.archive(t.Context(), uploaded); err != nil {
		t.Fatal(err)
	}
	if want := []string{"goto", "setContent", "autoscroll", "screenshot full q0"}; !slices.Equal(f.browser.page.calls, want) {
		t.Errorf("uploaded: page calls %v, want %v", f.browser.page.calls, want)
	}
}

// The reader view is made from what the page displays, so the text of a
// dismissed cookie banner doesn't reach it (nor the chat's index).
func TestArchiveReadsVisibleContent(t *testing.T) {
	article := strings.Repeat("The article people came to read. ", 10)
	f := newFixture(t, `<html><head><title>Story</title></head><body><div id="cmp">We use cookies</div><article><p>`+article+`</p></article></body></html>`)
	f.browser.page.visible = `<html><head><title>Story</title></head><body><article><p>` + article + `</p></article></body></html>`
	l := f.link(linkOptions{archive: archiveSettings{Readable: true}, preview: &unavailable})
	if err := f.w.archive(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	text := f.saved(l.ID).TextContent
	if text == nil || !strings.Contains(*text, "The article people came to read.") || strings.Contains(*text, "cookies") {
		t.Errorf("textContent %v, want the article without the banner", text)
	}
}

// A link deleted while it's being preserved leaves no files behind.
func TestArchiveDeletedMeanwhile(t *testing.T) {
	f := newFixture(t, `<html><body><p>Article</p></body></html>`)
	l := f.link(linkOptions{archive: archiveSettings{Screenshot: true, PDF: true}})
	uploaded := fmt.Sprintf("archives/%d/%d.pdf", l.CollectionID, l.ID)
	if err := f.Deps.Storage.Write(t.Context(), uploaded, pdfFile); err != nil {
		t.Fatal(err)
	}
	f.browser.page.onGoto = func() { f.Exec(`DELETE FROM "Link" WHERE id = $1`, l.ID) }

	if err := f.w.archive(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	// The preview was written before the worker found out.
	if !slices.Contains(f.browser.page.calls, "screenshot viewport q20") {
		t.Errorf("page calls %v", f.browser.page.calls)
	}
	for _, path := range []string{uploaded, fmt.Sprintf("archives/preview/%d/%d.jpeg", l.CollectionID, l.ID)} {
		if f.exists(path) {
			t.Errorf("%s left behind", path)
		}
	}
}

// Archival tags decide the formats over the collection owner's settings.
func TestArchiveArchivalTags(t *testing.T) {
	paragraph := strings.Repeat("Tags can ask for formats of their own, whatever the owner chose. ", 10)
	f := newFixture(t, `<html><head><title>Tagged</title></head><body><article><h1>Tagged</h1><p>`+paragraph+`</p></article></body></html>`)
	l := f.link(linkOptions{
		preview: &unavailable,
		archive: archiveSettings{Screenshot: true, PDF: true},
		tags:    []map[string]bool{{"readable": true, "pdf": false}, {}, {"wayback": false}},
	})
	if l.Archive != (archiveSettings{Readable: true}) {
		t.Fatalf("settings %+v", l.Archive)
	}

	if err := f.w.archive(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	s := f.saved(l.ID)
	if str(s.Readable) != fmt.Sprintf("archives/%d/%d_readability.json", l.CollectionID, l.ID) || !strings.Contains(str(s.TextContent), "Tags can ask") {
		t.Errorf("readable %q, text %q", str(s.Readable), str(s.TextContent))
	}
	if str(s.Image) != unavailable || str(s.PDF) != unavailable || !slices.Equal(f.browser.page.calls, []string{"goto"}) {
		t.Errorf("image %q, pdf %q, page calls %v", str(s.Image), str(s.PDF), f.browser.page.calls)
	}

	// Without archival tags, the owner's settings apply.
	plain := f.link(linkOptions{archive: archiveSettings{Screenshot: true, Wayback: true}, tags: []map[string]bool{{}}})
	if plain.Archive != (archiveSettings{Screenshot: true, Wayback: true}) {
		t.Errorf("settings %+v", plain.Archive)
	}
}

// A browser timeout fails the link, which is still marked as preserved.
func TestArchiveTimeout(t *testing.T) {
	f := newFixture(t, `<html><body><p>Slow</p></body></html>`)
	f.w.Settings.BrowserTimeout = 50 * time.Millisecond
	f.w.Browser = timeoutBrowser{}
	l := f.link(linkOptions{preview: &unavailable, archive: archiveSettings{Screenshot: true}})

	err := f.w.archive(t.Context(), l)
	if err == nil || !strings.Contains(err.Error(), "the browser has been open for more than 50ms") {
		t.Errorf("error %v", err)
	}
	if s := f.saved(l.ID); s.LastPreserved == nil || str(s.Image) != unavailable {
		t.Errorf("last preserved %v, image %q", s.LastPreserved, str(s.Image))
	}
}

type timeoutBrowser struct{}

func (timeoutBrowser) NewPage(context.Context) (Page, error) { return hangingPage{}, nil }

// hangingPage never finishes loading.
type hangingPage struct{ Page }

func (hangingPage) Goto(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

func (hangingPage) Close() error { return nil }

func TestReadUpTo(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 1024*1024)
	for _, c := range []struct {
		maxMB float64
		ok    bool
	}{{1, true}, {0.5, false}, {math.NaN(), true}} {
		got, ok, err := readUpTo(bytes.NewReader(data), c.maxMB)
		if err != nil || ok != c.ok || ok && len(got) != len(data) {
			t.Errorf("max %v MB: %d bytes, %v, %v", c.maxMB, len(got), ok, err)
		}
	}
}
