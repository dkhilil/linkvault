package preserve

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dkhilil/linkvault/apps/server/internal/browser"
	"github.com/dkhilil/linkvault/apps/server/internal/safefetch"
	"github.com/dkhilil/linkvault/apps/server/internal/ssrfproxy"
)

// seededPNG is a distinct PNG of about a kilobyte for each seed.
func seededPNG(seed int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for i := range img.Pix {
		img.Pix[i] = byte((i*7919 + seed*104729) % 251)
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// dataImage is seededPNG(seed) as a data: URL, with the comma a data: URL
// has, which a srcset parser must keep.
func dataImage(seed int) string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(seededPNG(seed))
}

// pickPage has <picture>s and srcsets of each kind, with img(n) as image
// n, and the image each should show in the capture window.
func pickPage(img func(int) string) (page string, want map[string]string) {
	page = fmt.Sprintf(`<!doctype html><html><head><meta charset="utf-8"></head><body>
<picture id="breakpoints">
	<source media="(min-width: 1200px)" srcset="%s 1x, %s 2x">
	<source media="(min-width: 576px)" srcset="%s 1x, %s 2x">
	<img id="breakpoints-img" src="%s" alt="">
</picture>
<picture id="none-matches">
	<source media="(max-width: 600px)" srcset="%s">
	<source type="image/jxl" srcset="%s">
	<source media="print" srcset="%s">
	<img id="none-matches-img" src="%s" srcset="%s 1x, %s 2x" alt="">
</picture>
<picture>
	<source media="screen and (width >= 1024px) and (orientation: landscape)" srcset="%s">
	<img id="range-img" src="%s" alt="">
</picture>
<picture>
	<source media="(prefers-color-scheme: dark)" srcset="%s">
	<source type="image/webp" srcset="%s 400w, %s 1400w" sizes="(min-width: 1000px) 90vw, 100vw">
	<img id="type-img" src="%s" alt="">
</picture>
<img id="widths" srcset="%s 300w, %s 800w, %s 1600w" sizes="(min-width: 992px) 50vw, 100vw" src="%s" alt="">
<img id="densities" srcset="%s 2x, %s 1.5x" src="%s" alt="">
<img id="all-small" srcset="%s 100w, %s 200w" alt="">
</body></html>`,
		img(1), img(2), img(3), img(4), img(5),
		img(6), img(7), img(8), img(9), img(10), img(11),
		img(12), img(13),
		img(14), img(15), img(16), img(17),
		img(18), img(19), img(20), img(21),
		img(22), img(23), img(24),
		img(25), img(26))
	return page, map[string]string{
		"breakpoints-img":  img(1),
		"none-matches-img": img(10),
		"range-img":        img(12),
		"type-img":         img(16),
		"widths":           img(19),
		"densities":        img(24),
		"all-small":        img(26),
	}
}

// imgSrc is the src of the <img> with this id in a page.
func imgSrc(t *testing.T, page, id string) string {
	t.Helper()
	_, rest, ok := strings.Cut(page, `id="`+id+`"`)
	if !ok {
		t.Fatalf("no element %s", id)
	}
	tag, _, _ := strings.Cut(rest, ">")
	if strings.Contains(tag, "srcset=") {
		t.Errorf("%s keeps a srcset", id)
	}
	_, src, ok := strings.Cut(tag, `src="`)
	if !ok {
		t.Fatalf("%s has no src", id)
	}
	src, _, _ = strings.Cut(src, `"`)
	return src
}

func TestSlimPagePicksTheWindowsImage(t *testing.T) {
	page, want := pickPage(dataImage)
	slim := string(SlimPage([]byte(page)))
	for id, src := range want {
		if got := imgSrc(t, slim, id); got != src {
			t.Errorf("%s shows %.60s…, want %.60s…", id, got, src)
		}
	}
	if strings.Contains(slim, "<source") {
		t.Error("a <source> is left")
	}
	if len(slim) >= len(page)/2 {
		t.Errorf("page of %d bytes slimmed to %d", len(page), len(slim))
	}
}

func TestSlimPageSharesRepeatedStyleImages(t *testing.T) {
	shared, once, small := dataImage(1), dataImage(2), "data:image/gif;base64,R0lGODlhAQABAAAAACw="
	page := fmt.Sprintf(`<!doctype html><html><head><meta charset="utf-8"><title>t</title>
<style>
.a { background-image: url("%[1]s") }
.b { background: url(%[1]s) no-repeat, url('%[2]s') }
.c::before { content: "url(%[1]s)" }
/* url(%[1]s) */
.d { background: url(%[3]s) } .e { background: url(%[3]s) }
</style></head>
<link rel="stylesheet" href="data:text/css;charset=utf-8,.f{background:url(%%22%[1]s%%22)}%%23g{content:%%22%%E2%%86%%92%%22}">
<link rel="stylesheet" href="data:text/css;base64,%[4]s">
<body><div id="x" style="background-image:url(&quot;%[1]s&quot;)"></div>
<svg><style>rect { fill: url(%[1]s) }</style></svg></body></html>`, shared, once, small,
		base64.StdEncoding.EncodeToString([]byte(".h{background:url("+shared+")}")))

	slim := string(SlimPage([]byte(page)))
	for _, link := range []string{
		`href="data:text/css;charset=utf-8,.f{background:var(--lv-img-1)}%23g{content:%22%E2%86%92%22}"`,
		`href="data:text/css;base64,` + base64.StdEncoding.EncodeToString([]byte(".h{background:var(--lv-img-1)}")) + `"`,
	} {
		if !strings.Contains(slim, link) {
			t.Errorf("no %s in the page", link)
		}
	}
	if n := strings.Count(slim, shared); n != 3 {
		// The definition, the quoted string and the comment.
		t.Errorf("the repeated image appears %d times, want 3", n)
	}
	for _, use := range []string{`.a { background-image: var(--lv-img-1) }`, `.b { background: var(--lv-img-1) no-repeat, url('` + once + `') }`,
		`style="background-image:var(--lv-img-1)"`, `rect { fill: var(--lv-img-1) }`, `content: "url(` + shared + `)"`} {
		if !strings.Contains(slim, use) {
			t.Errorf("no %.80s… in the page", use)
		}
	}
	if strings.Contains(slim, "--lv-img-2") || strings.Count(slim, small) != 2 {
		t.Error("an image used once or a small one was shared")
	}
	if !strings.Contains(slim, `<style>:root{--lv-img-1:url("`+shared+`");}</style></head>`) {
		t.Error("the shared image isn't defined at the head's end")
	}
	if !strings.HasPrefix(slim, `<!DOCTYPE html><html><head><meta charset="utf-8"/>`) {
		t.Errorf("the page starts %.60s", slim)
	}
}

func TestSlimPageLeavesOtherPagesAlone(t *testing.T) {
	page := `<!DOCTYPE html><html><head><meta charset="utf-8"/></head><body><p>Hello <b>there</b></p><img src="a.png"/></body></html>`
	if got := string(SlimPage([]byte(page))); got != page {
		t.Errorf("got %s", got)
	}
}

func TestMatchMedia(t *testing.T) {
	for query, want := range map[string]bool{
		"":                            true,
		"(min-width: 1200px)":         true,
		"(min-width: 1281px)":         false,
		"(max-width: 600px)":          false,
		"screen and (min-width:80em)": true,
		"screen and (min-width:81em)": false,
		"only screen and (min-width: 768px) and (max-width: 1279.98px)": false,
		"(max-width: 600px), (min-width: 1000px)":                       true,
		"not all and (max-width: 600px)":                                true,
		"(width >= 1024px)":                                             true,
		"(400px < width < 900px)":                                       false,
		"(min-resolution: 2dppx)":                                       false,
		"(-webkit-min-device-pixel-ratio: 1.5)":                         false,
		"(min-aspect-ratio: 16/9)":                                      true,
		"(orientation: portrait)":                                       false,
		"print":                                                         false,
		"(min-width: 100px) or (max-width: 50px)":                       false,
		"(display-mode: standalone)":                                    false,
		"not (display-mode: standalone)":                                false,
	} {
		if got := matchMedia(query); got != want {
			t.Errorf("matchMedia(%q) = %v, want %v", query, got, want)
		}
	}
}

func TestSlotWidth(t *testing.T) {
	for sizes, want := range map[string]float64{
		"":                               1280,
		"300px":                          300,
		"(min-width: 992px) 50vw, 100vw": 640,
		"(max-width: 600px) 100vw, 20em": 320,
		"(min-width: 992px) calc(50vw - 2rem), 100vw": 1280,
		"auto": 1280,
	} {
		if got := slotWidth(sizes); got != want {
			t.Errorf("slotWidth(%q) = %v, want %v", sizes, got, want)
		}
	}
}

// TestSlimPageMatchesChromium checks the images chosen against those
// Chromium shows in the capture window, and that a shared image draws the
// same background. The pictures' images come from a server: Chromium takes
// the highest density of a srcset whose image it has already, and it has
// every data: image.
func TestSlimPageMatchesChromium(t *testing.T) {
	path := os.Getenv("PLAYWRIGHT_LAUNCH_OPTIONS_EXECUTABLE_PATH")
	if path == "" {
		t.Skip("PLAYWRIGHT_LAUNCH_OPTIONS_EXECUTABLE_PATH is not set; it names the Chromium this test runs")
	}
	images := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var seed int
		if _, err := fmt.Sscanf(r.URL.Path, "/%d.png", &seed); err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Write(seededPNG(seed))
	}))
	defer images.Close()
	client := &safefetch.Client{Resolver: &resolver{}}
	client.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, images.Listener.Addr().String())
	}
	proxy := ssrfproxy.New(client)
	defer proxy.Close()
	m := browser.New(browser.Settings{Lifecycle: browser.Persistent, ExecutablePath: path, IdleTimeout: time.Hour, MaxAge: time.Hour}, proxy)
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	show := func(page string) map[string]string {
		p, err := m.NewPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		if err := p.SetContent(ctx, page); err != nil {
			t.Fatal(err)
		}
		var shown map[string]string
		err = p.Evaluate(ctx, `Promise.all([...document.images].map((img) => img.decode().catch(() => {}))).then(() => {
			const shown = {};
			for (const img of document.images) shown[img.id] = img.currentSrc;
			for (const el of document.querySelectorAll("[data-bg]")) shown[el.id] = getComputedStyle(el).backgroundImage;
			return shown;
		})`, &shown)
		if err != nil {
			t.Fatal(err)
		}
		return shown
	}

	page, _ := pickPage(func(n int) string { return fmt.Sprintf("http://images.example.com/%d.png", n) })
	bg := dataImage(40)
	page = strings.Replace(page, "</head>", `<style>.bg { background-image: url("`+bg+`") }</style>`+
		`<link rel="stylesheet" href="data:text/css,.linked%7Bbackground-image:url(%22`+bg+`%22)%7D"></head>`, 1)
	page = strings.Replace(page, "</body>", `<div id="bg-class" data-bg class="bg"></div><div id="bg-style" data-bg style="background-image: url(`+bg+`)"></div>`+
		`<div id="bg-linked" data-bg class="linked"></div></body>`, 1)

	slim := string(SlimPage([]byte(page)))
	if strings.Count(slim, bg) != 1 {
		t.Errorf("the background is stored %d times", strings.Count(slim, bg))
	}
	original, slimmed := show(page), show(slim)
	if len(original) != 10 {
		t.Fatalf("Chromium showed %d images, want 10", len(original))
	}
	for id, src := range original {
		if src == "" {
			t.Errorf("Chromium showed nothing for %s", id)
		}
		if slimmed[id] != src {
			t.Errorf("%s: Chromium showed %.60s, the slimmed page %.60s", id, src, slimmed[id])
		}
	}
}
