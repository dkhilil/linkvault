package pageclean

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dkhilil/linkvault/apps/server/internal/adblock"
	"github.com/dkhilil/linkvault/apps/server/internal/browser"
	"github.com/dkhilil/linkvault/apps/server/internal/safefetch"
	"github.com/dkhilil/linkvault/apps/server/internal/ssrfproxy"
)

// These tests run a real Chromium, named by
// PLAYWRIGHT_LAUNCH_OPTIONS_EXECUTABLE_PATH (see internal/browser's tests).
// Every host resolves to a public-looking address the test dialer connects
// to one server, which answers with the test's pages by host and path. Each
// banner's buttons record the choice in window.choice and remove the
// banner, the way a consent tool does.

type anyHost struct{}

func (anyHost) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
}

type site struct {
	mu    sync.Mutex
	pages map[string]string
}

func (s *site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	body, ok := s.pages[r.Host+r.URL.Path]
	s.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprint(w, body)
}

var (
	testSite    = &site{}
	testBrowser *browser.Manager
)

func TestMain(m *testing.M) {
	path := os.Getenv("PLAYWRIGHT_LAUNCH_OPTIONS_EXECUTABLE_PATH")
	if path == "" {
		os.Exit(m.Run())
	}
	srv := httptest.NewServer(testSite)
	c := &safefetch.Client{Resolver: anyHost{}}
	c.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	proxy := ssrfproxy.New(c)
	testBrowser = browser.New(browser.Settings{
		Lifecycle: browser.Persistent, ExecutablePath: path, IdleTimeout: time.Hour, MaxAge: time.Hour,
	}, proxy)
	code := m.Run()
	testBrowser.Close()
	proxy.Close()
	srv.Close()
	os.Exit(code)
}

// open shows url with pages (by host and path) and waits until its frames
// have loaded.
func open(t *testing.T, url string, pages map[string]string) (context.Context, *browser.Page) {
	t.Helper()
	if testBrowser == nil {
		t.Skip("PLAYWRIGHT_LAUNCH_OPTIONS_EXECUTABLE_PATH is not set; it names the Chromium these tests run")
	}
	testSite.mu.Lock()
	testSite.pages = pages
	testSite.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	p, err := testBrowser.NewPage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	if err := p.Goto(ctx, url); err != nil {
		t.Fatal(err)
	}
	var loaded bool
	for range 100 {
		p.Evaluate(ctx, `new Promise((resolve) => document.readyState === "complete" ? resolve(true) : addEventListener("load", () => resolve(true)))`, &loaded)
		if loaded {
			break
		}
	}
	return ctx, p
}

const choose = `<script>
	function choose(choice, banner) {
		window.choice = choice;
		document.querySelector(banner).remove();
	}
</script>`

// unknownBanner is a banner no rule knows, with these buttons.
func unknownBanner(buttons ...string) string {
	var b strings.Builder
	b.WriteString(`<div id="notice" style="position: fixed; bottom: 0; left: 0; right: 0; padding: 24px; background: white; border-top: 1px solid #ccc">
		<p>We use cookies to improve your experience and to show you personalised ads. You can choose which cookies we use.</p>`)
	for _, button := range buttons {
		fmt.Fprintf(&b, `<button onclick="choose('%s', '#notice')">%s</button>`, button, button)
	}
	b.WriteString(`</div>` + choose)
	return b.String()
}

// cookiebot is a page with Cookiebot's dialog and API, whose
// submitCustomConsent(p, s, m) runs submit.
func cookiebot(submit string) string {
	return `<p>An article</p>
		<div id="CybotCookiebotDialog" style="position: fixed; bottom: 0; left: 0; right: 0; padding: 24px; background: white">
			<p>We use cookies</p>
			<button id="CybotCookiebotDialogBodyLevelButtonLevelOptinAllowAll" onclick="choose('accepted', '#CybotCookiebotDialog')">Allow all</button>
			<button id="CybotCookiebotDialogBodyLevelButtonLevelOptinDeclineAll" onclick="choose('refused', '#CybotCookiebotDialog')">Decline</button>
		</div>` + choose + `<script>
		const c = window.Cookiebot = {
			hasResponse: false,
			dialog: { visible: true },
			submitCustomConsent(p, s, m) { ` + submit + ` },
			hide() { document.querySelector("#CybotCookiebotDialog")?.remove(); c.dialog.visible = false; },
			withdraw() {},
		};
	</script>`
}

func choice(t *testing.T, ctx context.Context, p *browser.Page) string {
	t.Helper()
	var c *string
	if err := p.Evaluate(ctx, "window.choice ?? null", &c); err != nil {
		t.Fatal(err)
	}
	if c == nil {
		return ""
	}
	return *c
}

func TestCookieBanners(t *testing.T) {
	cases := []struct {
		name, url, page, want string
	}{
		{
			// autoconsent's "123inkt" rule
			name: "accepts a banner whose rule knows how", url: "http://shop.test/",
			page: `<p>Products</p>
				<div class="c-simple-popup"><div class="c-cookie-popup">
					<p>Cookies</p>
					<button data-role="refuse-cookies" onclick="choose('refused', '.c-simple-popup')">Refuse</button>
					<button data-role="accept-cookies" onclick="choose('accepted', '.c-simple-popup')">Accept</button>
				</div></div>` + choose,
			want: "accepted",
		},
		{
			// autoconsent's "auto_CA_cmpa-acpm.ca_nja" rule, which has no way
			// to accept
			name: "rejects a banner whose rule can only reject", url: "http://www.cmpa-acpm.ca/",
			page: `<body><div id="cc--main"><div id="cc_div"><div id="cm"><div id="c-inr">
					<p>This site uses cookies</p>
					<div id="c-bns">
						<button id="c-p-bn" onclick="choose('accepted', '#cc--main')">Accept all</button>
						<button id="c-s-bn" onclick="choose('refused', '#cc--main')">Necessary only</button>
					</div>
				</div></div></div></div>` + choose + `</body>`,
			want: "refused",
		},
		{
			// autoconsent's "Drupal" rule, whose accept button this banner
			// lacks
			name: "rejects a banner when accepting doesn't work", url: "http://drupal.test/",
			page: `<div id="drupalorg-crosssite-gdpr">
					<p>Cookies</p>
					<button class="no" onclick="choose('refused', '#drupalorg-crosssite-gdpr')">No</button>
				</div>` + choose,
			want: "refused",
		},
		{
			// The current Cookiebot dialog, whose "Allow all" autoconsent's
			// Cookiebot code doesn't know: it reports an accept it didn't
			// make.
			name: "accepts a Cookiebot dialog autoconsent's clicks miss", url: "http://news.test/",
			page: cookiebot(`c.hasResponse = true; window.choice = "accepted " + [p, s, m];`),
			want: "accepted true,true,true",
		},
		{
			name: "rejects a Cookiebot dialog that can't be accepted", url: "http://news.test/",
			page: cookiebot(`throw new Error("no custom consent");`),
			want: "refused",
		},
		{
			name: "clicks the only button of a banner no rule knows", url: "http://blog.test/",
			page: `<p>A post</p>` + unknownBanner("Accept all"), want: "Accept all",
		},
		{
			name: "rejects a banner no rule knows", url: "http://blog.test/",
			page: `<p>A post</p>` + unknownBanner("Accept all", "Reject all"), want: "Reject all",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			host := strings.TrimSuffix(strings.TrimPrefix(c.url, "http://"), "/")
			ctx, p := open(t, c.url, map[string]string{host + "/": c.page})
			if !ClearCookieBanners(ctx, p) {
				t.Error("reported no banner cleared")
			}
			if got := choice(t, ctx, p); got != c.want {
				t.Errorf("choice = %q, want %q", got, c.want)
			}
		})
	}
}

func TestCookieBannerInFrame(t *testing.T) {
	// autoconsent's "piano.io" rule, which runs in frames
	ctx, p := open(t, "http://news.test/", map[string]string{
		"news.test/": `<p>News</p><iframe src="http://consent.test/banner" width="600" height="300"></iframe>`,
		"consent.test/banner": `<div id="piano-cookie_banner">
				<p>Cookies</p>
				<button data-close-button onclick="choose('closed', '#piano-cookie_banner')">Close</button>
				<button data-acceptance-button onclick="choose('accepted', '#piano-cookie_banner')">Accept</button>
			</div>` + choose,
	})
	if !ClearCookieBanners(ctx, p) {
		t.Error("reported no banner cleared")
	}
	frames, err := p.Frames(ctx)
	if err != nil || len(frames) != 2 {
		t.Fatalf("frames %v, %v", frames, err)
	}
	var got *string
	if err := p.EvaluateInFrame(ctx, frames[1].ID, `document.getElementById("piano-cookie_banner") ? "still there" : "gone"`, &got); err != nil {
		t.Fatal(err)
	}
	if *got != "gone" {
		t.Errorf("the frame's banner is %s", *got)
	}
}

func TestPageWithoutBannerFinishesQuickly(t *testing.T) {
	ctx, p := open(t, "http://plain.test/", map[string]string{
		"plain.test/": `<article><h1>Plain</h1><p>Just text.</p></article>`,
	})
	start := time.Now()
	if ClearCookieBanners(ctx, p) {
		t.Error("reported a banner cleared")
	}
	if d := time.Since(start); d > 2500*time.Millisecond {
		t.Errorf("took %v", d)
	}
}

func TestPageChangingItsAddressFinishesQuickly(t *testing.T) {
	ctx, p := open(t, "http://app.test/", map[string]string{
		"app.test/": `<p>App</p><script>setInterval(() => history.replaceState(null, "", "?t=" + Date.now()), 150);</script>`,
	})
	start := time.Now()
	if ClearCookieBanners(ctx, p) {
		t.Error("reported a banner cleared")
	}
	if d := time.Since(start); d > 2500*time.Millisecond {
		t.Errorf("took %v", d)
	}
}

func TestScriptGoesToAtMost30Frames(t *testing.T) {
	pages := map[string]string{}
	var frames strings.Builder
	for i := range 40 {
		fmt.Fprintf(&frames, `<iframe src="http://ad%d.test/" width="10" height="10"></iframe>`, i)
		pages[fmt.Sprintf("ad%d.test/", i)] = fmt.Sprintf("Ad %d", i)
	}
	pages["ads.test/"] = frames.String()
	ctx, p := open(t, "http://ads.test/", pages)

	ClearCookieBanners(ctx, p)
	all, err := p.Frames(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The script lives in each document's page world.
	w, err := p.WatchDocuments(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	frameDocs, withScript := 0, 0
	for _, ev := range w.Events() {
		if ev.Top || ev.Gone {
			continue
		}
		frameDocs++
		var has bool
		p.EvaluateInDocument(ctx, ev.Context, `typeof window.autoconsentReceiveMessage === "function"`, &has)
		if has {
			withScript++
		}
	}
	if len(all) != 41 || frameDocs != 40 || withScript != 30 {
		t.Errorf("%d frames, %d frame documents, %d with the script; want 41, 40, 30", len(all), frameDocs, withScript)
	}
}

// Messages are only collected from documents given the script.
func TestIgnoresMessagesOfDocumentsWithoutTheScript(t *testing.T) {
	ctx, p := open(t, "http://blog.test/", map[string]string{
		"blog.test/": `<p>A post</p>
			<iframe srcdoc="<p>Not a web address</p><script>
				window.` + outbox + ` = () => JSON.stringify([{ type: 'init' }, { type: 'popupFound', cmp: 'x' }]);
				window.autoconsentReceiveMessage = (message) => { window.received = message; };
			</script>"></iframe>` + unknownBanner("Accept all"),
	})
	if !ClearCookieBanners(ctx, p) {
		t.Error("reported no banner cleared")
	}
	if got := choice(t, ctx, p); got != "Accept all" {
		t.Errorf("choice = %q", got)
	}
	w, err := p.WatchDocuments(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	for _, ev := range w.Events() {
		if ev.Top || ev.Gone {
			continue
		}
		var received any
		if err := p.EvaluateInDocument(ctx, ev.Context, "window.received ?? null", &received); err == nil && received != nil {
			t.Errorf("the srcdoc frame got %v", received)
		}
	}
}

// A hostile page, doing what it can to make the server hold on to memory.
func TestHostilePagesKeepMemoryInCheck(t *testing.T) {
	cases := map[string]string{
		"floods messages": `const flood = () => {
				for (let i = 0; i < 2000; i++) window.autoconsentSendMessage({});
				setTimeout(flood, 0);
			};
			flood();`,
		"answers with something huge": `const huge = "x".repeat(20_000_000);
			window.autoconsentReceiveMessage = () => huge;
			window.` + outbox + ` = () => JSON.stringify(Array.from({ length: 50 }, () => ({ type: "init" })));`,
		"hands over something huge": `const huge = "x".repeat(20_000_000);
			window.` + outbox + ` = () => huge;`,
	}
	for name, script := range cases {
		t.Run(name, func(t *testing.T) {
			ctx, p := open(t, "http://hostile.test/", map[string]string{
				"hostile.test/": `<p>An article</p>` + unknownBanner("Accept all") + `<script>
					const wait = setInterval(() => {
						if (!window.autoconsentSendMessage) return;
						clearInterval(wait);
						` + script + `
					}, 5);
				</script>`,
			})
			runtime.GC()
			var before runtime.MemStats
			runtime.ReadMemStats(&before)
			peak := before.HeapAlloc
			done := make(chan struct{})
			var sampler sync.WaitGroup
			sampler.Go(func() {
				ticker := time.NewTicker(50 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-done:
						return
					case <-ticker.C:
						var m runtime.MemStats
						runtime.ReadMemStats(&m)
						peak = max(peak, m.HeapAlloc)
					}
				}
			})
			start := time.Now()
			ClearCookieBanners(ctx, p)
			close(done)
			sampler.Wait()
			if d := time.Since(start); d > actionTimeout+5*time.Second {
				t.Errorf("took %v", d)
			}
			if grew := (peak - before.HeapAlloc) >> 20; grew > 150 {
				t.Errorf("the heap grew %d MB", grew)
			}
		})
	}
}

const adList = `
||ads.test^
##.ad-banner
###sponsored
`

func TestHideAds(t *testing.T) {
	ctx, p := open(t, "http://news.test/", map[string]string{
		"news.test/": `<p id="story">Story</p>
			<div class="ad-banner">Buy now</div>
			<img id="ad-image" src="http://ads.test/banner.png">
			<img id="photo" src="http://news.test/photo.png">
			<script src="http://ads.test/ad.js"></script>
			<iframe src="http://frame.test/"></iframe>`,
		"frame.test/": `<div id="sponsored">Sponsored</div><p id="text">Text</p>`,
	})
	HideAds(ctx, p, adblock.New(adList))

	var page struct {
		Story, Banner            string
		AdImage, Photo, AdScript bool
		StylesheetInHTML         bool
	}
	if err := p.Evaluate(ctx, `({
		story: getComputedStyle(document.getElementById("story")).display,
		banner: getComputedStyle(document.querySelector(".ad-banner")).display,
		adImage: !!document.getElementById("ad-image"),
		photo: !!document.getElementById("photo"),
		adScript: !!document.querySelector('script[src*="ads.test"]'),
		stylesheetInHTML: document.documentElement.outerHTML.includes("data-linkvault-hidden-ads"),
	})`, &page); err != nil {
		t.Fatal(err)
	}
	if page.Story == "none" || page.Banner != "none" || page.AdImage || !page.Photo || page.AdScript || !page.StylesheetInHTML {
		t.Errorf("page after hiding ads: %+v", page)
	}

	frames, err := p.Frames(ctx)
	if err != nil || len(frames) != 2 {
		t.Fatalf("frames %v, %v", frames, err)
	}
	var frame struct{ Sponsored, Text string }
	if err := p.EvaluateInFrame(ctx, frames[1].ID, `({
		sponsored: getComputedStyle(document.getElementById("sponsored")).display,
		text: getComputedStyle(document.getElementById("text")).display,
	})`, &frame); err != nil {
		t.Fatal(err)
	}
	if frame.Sponsored != "none" || frame.Text == "none" {
		t.Errorf("frame after hiding ads: %+v", frame)
	}
}

// An ad company's own site is on the lists itself and is left as it is.
func TestHideAdsLeavesListedSitesAlone(t *testing.T) {
	ctx, p := open(t, "http://ads.test/", map[string]string{
		"ads.test/": `<div class="ad-banner">Our products</div><img id="logo" src="http://ads.test/logo.png">`,
	})
	HideAds(ctx, p, adblock.New(adList))
	var page struct {
		Banner string
		Logo   bool
	}
	if err := p.Evaluate(ctx, `({
		banner: getComputedStyle(document.querySelector(".ad-banner")).display,
		logo: !!document.getElementById("logo"),
	})`, &page); err != nil {
		t.Fatal(err)
	}
	if page.Banner == "none" || !page.Logo {
		t.Errorf("listed site changed: %+v", page)
	}
}
