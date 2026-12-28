package browser

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/dkhilil/linkvault/apps/server/internal/safefetch"
	"github.com/dkhilil/linkvault/apps/server/internal/ssrfproxy"
)

// These tests run a real Chromium: PLAYWRIGHT_LAUNCH_OPTIONS_EXECUTABLE_PATH
// names it (in the dev container,
// /ms-playwright/chromium_headless_shell-1200/chrome-linux/headless_shell).
//
// The site under test is served on 127.0.0.1 as "site.test": the SSRF
// client resolves that name to a public-looking address and its dialer
// connects that address, and only that one, to the site. A second server,
// "internal", stands for an internal service: reached as 127.0.0.1 or as
// internal.test (which resolves to 10.0.0.5), nothing may get through to it.

const publicIP = "93.184.216.34"

func executable(t *testing.T) string {
	t.Helper()
	path := os.Getenv("PLAYWRIGHT_LAUNCH_OPTIONS_EXECUTABLE_PATH")
	if path == "" {
		t.Skip("PLAYWRIGHT_LAUNCH_OPTIONS_EXECUTABLE_PATH is not set; it names the Chromium these tests run")
	}
	return path
}

type staticResolver map[string]string

func (r staticResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if ip, ok := r[host]; ok {
		return []netip.Addr{netip.MustParseAddr(ip)}, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

type env struct {
	site, internal *httptest.Server
	sitePort       string
	internalPort   string
	proxy          *ssrfproxy.Proxy

	mu      sync.Mutex
	reached []string // requests that got to the internal server
	dialed  []string // addresses the SSRF proxy dialed
}

const tallPage = `<!doctype html><html><head><style>html,body{margin:0}</style></head>
<body><div style="height:3000px;background:linear-gradient(red,blue)">tall</div></body></html>`

const slowPage = `<!doctype html><html><body><script src="/slow.js"></script><p>after</p></body></html>`

const scriptedPage = `<!doctype html><html><head><title>scripted</title></head><body>
<p id="static">static</p>
<script>
	const p = document.createElement("p");
	p.id = "added";
	p.textContent = "added by script";
	document.body.appendChild(p);
</script></body></html>`

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{}
	e.site = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api":
			w.Header().Set("Access-Control-Allow-Origin", "*")
			fmt.Fprint(w, "ok")
		case "/ws":
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			c.Close(websocket.StatusNormalClosure, "")
		case "/tall":
			fmt.Fprint(w, tallPage)
		case "/scripted":
			fmt.Fprint(w, scriptedPage)
		case "/slow.js":
			time.Sleep(300 * time.Millisecond)
			fmt.Fprint(w, "window.slowLoaded = true;")
		case "/slow":
			fmt.Fprint(w, slowPage)
		case "/redirect-internal":
			http.Redirect(w, r, "http://127.0.0.1:"+e.internalPort+"/", http.StatusFound)
		case "/framed":
			fmt.Fprintf(w, `<!doctype html><html><body><p>outer</p><script>window.secret = "outer";</script>
<iframe src="http://other.test:%s/inner"></iframe></body></html>`, e.sitePort)
		case "/late":
			fmt.Fprint(w, `<!doctype html><html><body><img src="/late.png"></body></html>`)
		case "/late.png":
			time.Sleep(500 * time.Millisecond)
			w.Header().Set("Content-Type", "image/png")
			w.Write(nil)
		case "/inner":
			fmt.Fprint(w, `<!doctype html><html><body><p id="inner">inner</p><script>window.secret = "inner";</script></body></html>`)
		default:
			fmt.Fprint(w, "<!doctype html><html><head><title>site</title></head><body>site</body></html>")
		}
	}))
	t.Cleanup(e.site.Close)
	e.internal = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.reached = append(e.reached, r.Method+" "+r.URL.String())
		e.mu.Unlock()
		w.Header().Set("Access-Control-Allow-Origin", "*")
		fmt.Fprint(w, "internal")
	}))
	t.Cleanup(e.internal.Close)
	_, e.sitePort, _ = net.SplitHostPort(e.site.Listener.Addr().String())
	_, e.internalPort, _ = net.SplitHostPort(e.internal.Listener.Addr().String())

	c := &safefetch.Client{Resolver: staticResolver{"site.test": publicIP, "other.test": publicIP, "internal.test": "10.0.0.5"}}
	c.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		e.mu.Lock()
		e.dialed = append(e.dialed, address)
		e.mu.Unlock()
		if address != net.JoinHostPort(publicIP, e.sitePort) {
			return nil, fmt.Errorf("test dialer: unexpected address %s", address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, e.site.Listener.Addr().String())
	}
	e.proxy = ssrfproxy.New(c)
	t.Cleanup(func() { e.proxy.Close() })
	return e
}

func (e *env) siteURL(path string) string { return "http://site.test:" + e.sitePort + path }

func (e *env) checkNothingInternal(t *testing.T) {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.reached) > 0 {
		t.Errorf("the internal server was reached: %q", e.reached)
	}
	for _, addr := range e.dialed {
		if addr != net.JoinHostPort(publicIP, e.sitePort) {
			t.Errorf("the proxy dialed %s", addr)
		}
	}
}

func (e *env) manager(t *testing.T, s Settings) *Manager {
	t.Helper()
	if s.Lifecycle == "" {
		s.Lifecycle = Persistent
	}
	if s.IdleTimeout == 0 {
		s.IdleTimeout = time.Hour
	}
	if s.MaxAge == 0 {
		s.MaxAge = time.Hour
	}
	m := New(s, e.proxy)
	t.Cleanup(func() { m.Close() })
	return m
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func newPage(t *testing.T, ctx context.Context, m *Manager) *Page {
	t.Helper()
	p, err := m.NewPage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

// probeJS tries, from the page, fetches and WebSockets (one from a Web
// Worker, where Playwright's routeWebSocket never reached) and reports how
// each ended.
func probeJS(e *env) string {
	site := "site.test:" + e.sitePort
	loopback := "127.0.0.1:" + e.internalPort
	internal := "internal.test:" + e.internalPort
	return fmt.Sprintf(`(async () => {
	const results = {};
	const tryFetch = async (name, url) => {
		try {
			const res = await fetch(url);
			results[name] = "status " + res.status + " " + await res.text();
		} catch {
			results[name] = "failed";
		}
	};
	const socketCode = (url) => "new Promise((resolve) => { try {" +
		"const ws = new WebSocket(" + JSON.stringify(url) + ");" +
		"const timer = setTimeout(() => resolve('timeout'), 10000);" +
		"ws.onopen = () => { clearTimeout(timer); ws.close(); resolve('open'); };" +
		"ws.onerror = () => { clearTimeout(timer); resolve('error'); };" +
		"} catch { resolve('error'); } })";
	const trySocket = async (name, url) => { results[name] = await eval(socketCode(url)); };
	// A fresh iframe has its own, untouched realm.
	const tryIframeSocket = async (name, url) => {
		const frame = document.createElement("iframe");
		document.body.appendChild(frame);
		results[name] = await frame.contentWindow.eval(socketCode(url));
	};
	const tryWorkerSocket = (name, url) => new Promise((resolve) => {
		const code = socketCode(url) + ".then((r) => postMessage(r));";
		const worker = new Worker(URL.createObjectURL(new Blob([code], { type: "text/javascript" })));
		worker.onmessage = (event) => { results[name] = event.data; resolve(); };
		worker.onerror = () => { results[name] = "worker failed"; resolve(); };
	});
	await Promise.all([
		tryFetch("fetch public", "http://%[1]s/api"),
		tryFetch("fetch loopback", "http://%[2]s/x"),
		tryFetch("fetch internal", "http://%[3]s/x"),
		trySocket("ws public", "ws://%[1]s/ws"),
		trySocket("ws loopback", "ws://%[2]s/ws"),
		trySocket("ws internal", "ws://%[3]s/ws"),
		tryWorkerSocket("worker ws loopback", "ws://%[2]s/ws"),
		tryIframeSocket("iframe ws loopback", "ws://%[2]s/ws"),
	]);
	return results;
})()`, site, loopback, internal)
}

func TestLocalBrowserBlocksInternalRequests(t *testing.T) {
	path := executable(t)
	e := newEnv(t)
	m := e.manager(t, Settings{ExecutablePath: path})
	ctx := testContext(t)
	p := newPage(t, ctx, m)

	if err := p.Goto(ctx, e.siteURL("/")); err != nil {
		t.Fatalf("the page itself must load: %v", err)
	}
	var results map[string]string
	if err := p.Evaluate(ctx, probeJS(e), &results); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"fetch public":       "status 200 ok",
		"fetch loopback":     "failed",
		"fetch internal":     "failed",
		"ws public":          "open",
		"ws loopback":        "error",
		"ws internal":        "error",
		"worker ws loopback": "error",
		"iframe ws loopback": "error",
	}
	for name, w := range want {
		if results[name] != w {
			t.Errorf("%s: %q, want %q", name, results[name], w)
		}
	}

	for _, target := range []string{
		"http://127.0.0.1:" + e.internalPort + "/",
		"http://internal.test:" + e.internalPort + "/",
		e.siteURL("/redirect-internal"),
	} {
		if err := p.Goto(ctx, target); err == nil {
			t.Errorf("Goto(%s) succeeded, want an error", target)
		}
	}
	e.checkNothingInternal(t)
}

func TestPageContentEvaluateScreenshotPDF(t *testing.T) {
	path := executable(t)
	e := newEnv(t)
	m := e.manager(t, Settings{ExecutablePath: path})
	ctx := testContext(t)
	p := newPage(t, ctx, m)

	if err := p.Goto(ctx, e.siteURL("/scripted")); err != nil {
		t.Fatal(err)
	}
	html, err := p.Content(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(html, "<!DOCTYPE html><html>") || !strings.Contains(html, `<p id="added">added by script</p>`) {
		t.Errorf("Content() = %q, want the doctype and the DOM after the script ran", html)
	}

	var ua string
	if err := p.Evaluate(ctx, "navigator.userAgent", &ua); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^Mozilla/5\.0 \(Windows NT 10\.0; Win64; x64\) AppleWebKit/537\.36 \(KHTML, like Gecko\) Chrome/[\d.]+ Safari/537\.36$`).MatchString(ua) {
		t.Errorf("user agent %q, want Playwright's Desktop Chrome", ua)
	}
	var awaited struct {
		Title  string
		Width  int
		Height int
	}
	if err := p.Evaluate(ctx, `(async (n) => { await new Promise((r) => setTimeout(r, n)); return { title: document.title, width: innerWidth, height: innerHeight }; })(10)`, &awaited); err != nil {
		t.Fatal(err)
	}
	if awaited.Title != "scripted" || awaited.Width != 1280 || awaited.Height != 720 {
		t.Errorf("Evaluate of a promise = %+v, want the title and a 1280x720 viewport", awaited)
	}
	nothing := new(string)
	if err := p.Evaluate(ctx, "document.querySelector('#missing')", &nothing); err != nil || nothing != nil {
		t.Errorf("Evaluate of null = %v, %v; want nil", nothing, err)
	}
	if err := p.Evaluate(ctx, "undefined", &nothing); err != nil || nothing != nil {
		t.Errorf("Evaluate of undefined = %v, %v; want nil", nothing, err)
	}
	if err := p.Evaluate(ctx, "(() => { throw new Error('boom'); })()", nil); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("Evaluate of a throwing expression: %v, want the exception", err)
	}

	checkJPEG := func(name string, data []byte, width, height int) {
		t.Helper()
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			t.Errorf("%s: not a JPEG: %v", name, err)
			return
		}
		if cfg.Width != width || cfg.Height != height {
			t.Errorf("%s: %dx%d, want %dx%d", name, cfg.Width, cfg.Height, width, height)
		}
	}
	if err := p.Goto(ctx, e.siteURL("/tall")); err != nil {
		t.Fatal(err)
	}
	shot, err := p.Screenshot(ctx, false, 80)
	if err != nil {
		t.Fatal(err)
	}
	checkJPEG("viewport screenshot", shot, 1280, 720)
	shot, err = p.Screenshot(ctx, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkJPEG("full-page screenshot", shot, 1280, 3000)

	pdf, err := p.PDF(ctx, PDFOptions{WidthPx: 1280, HeightPx: 3000, PrintBackground: true, MarginTop: "15px", MarginBottom: "15px"})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(pdf, []byte("%PDF")) {
		t.Errorf("PDF starts with %q", pdf[:min(len(pdf), 8)])
	}

	if err := p.SetContent(ctx, scriptedPage); err != nil {
		t.Fatal(err)
	}
	if html, err = p.Content(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, `<p id="added">added by script</p>`) || strings.Contains(html, "tall") {
		t.Errorf("Content() after SetContent = %q, want the new document after its script ran", html)
	}

	// Both wait for DOMContentLoaded, which a slow parser-blocking script
	// delays.
	for name, load := range map[string]func() error{
		"Goto":       func() error { return p.Goto(ctx, e.siteURL("/slow")) },
		"SetContent": func() error { return p.SetContent(ctx, slowPage) },
	} {
		if err := p.Evaluate(ctx, "window.slowLoaded = false", nil); err != nil {
			t.Fatal(err)
		}
		if err := load(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var loaded bool
		if err := p.Evaluate(ctx, "window.slowLoaded === true", &loaded); err != nil || !loaded {
			t.Errorf("%s returned before DOMContentLoaded (script loaded: %v, %v)", name, loaded, err)
		}
	}
}

func TestPageVisibleContent(t *testing.T) {
	path := executable(t)
	e := newEnv(t)
	m := e.manager(t, Settings{ExecutablePath: path})
	ctx := testContext(t)
	p := newPage(t, ctx, m)

	article := strings.Repeat("The article people came to read. ", 10)
	page := `<!DOCTYPE html><html><head><title>Story</title><style>.dismissed { display: none }</style></head><body>
		<div class="dismissed"><p>We use cookies. Accept all?</p></div>
		<article><p>` + article + `</p><div class="dismissed">a hidden ad</div></article></body></html>`
	if err := p.SetContent(ctx, page); err != nil {
		t.Fatal(err)
	}
	html, err := p.VisibleContent(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(html, "<!DOCTYPE html>") || !strings.Contains(html, "<title>Story</title>") || !strings.Contains(html, article) ||
		strings.Contains(html, "cookies") || strings.Contains(html, "hidden ad") {
		t.Errorf("VisibleContent() = %q, want the head and the article without the hidden elements", html)
	}
	if full, err := p.Content(ctx); err != nil || !strings.Contains(full, "cookies") {
		t.Errorf("Content() after VisibleContent = %q, %v; want the page left as it was", full, err)
	}

	// A page whose text is all hidden (until a script that never ran shows
	// it) gives nothing rather than an empty document.
	if err := p.SetContent(ctx, `<html><body><main style="display: none">`+article+`</main></body></html>`); err != nil {
		t.Fatal(err)
	}
	if html, err := p.VisibleContent(ctx); err != nil || html != "" {
		t.Errorf("VisibleContent() of a hidden page = %q, %v; want \"\"", html, err)
	}
}

func TestPagesAreIsolated(t *testing.T) {
	path := executable(t)
	e := newEnv(t)
	m := e.manager(t, Settings{ExecutablePath: path})
	ctx := testContext(t)

	a, b := newPage(t, ctx, m), newPage(t, ctx, m)
	for _, p := range []*Page{a, b} {
		if err := p.Goto(ctx, e.siteURL("/")); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Evaluate(ctx, `(document.cookie = "session=a", localStorage.setItem("k", "a"))`, nil); err != nil {
		t.Fatal(err)
	}
	var seen []string
	if err := b.Evaluate(ctx, `[document.cookie, String(localStorage.getItem("k"))]`, &seen); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seen, []string{"", "null"}) {
		t.Errorf("second page sees %q of the first page's storage", seen)
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (m *Manager) current() *instance {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cur
}

func exited(b *instance) bool {
	select {
	case <-b.proc.exited:
		return true
	default:
		return false
	}
}

// cleanedUp reports whether b's process has been stopped and its profile
// removed, which happens after the process exits.
func cleanedUp(b *instance) bool {
	select {
	case <-b.cleaned:
		return true
	default:
		return false
	}
}

func TestOnDemandClosesIdleBrowserAndRelaunchesAfterCrash(t *testing.T) {
	path := executable(t)
	e := newEnv(t)
	m := e.manager(t, Settings{ExecutablePath: path, Lifecycle: OnDemand, IdleTimeout: 300 * time.Millisecond})
	ctx := testContext(t)

	p, err := m.NewPage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first := m.current()
	p.Close()
	// An idle close clears the current browser before it shuts down, and the
	// profile goes only after the process has exited, so wait for the cleanup
	// rather than for the exit.
	waitUntil(t, "the idle browser to be cleaned up", func() bool { return m.current() == nil && cleanedUp(first) })
	if _, err := os.Stat(first.proc.dir); !os.IsNotExist(err) {
		t.Errorf("profile %s left behind: %v", first.proc.dir, err)
	}

	p, err = m.NewPage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second := m.current()
	if second == first {
		t.Fatal("NewPage reused the closed browser")
	}
	second.proc.cmd.Process.Kill()
	if err := p.Goto(ctx, e.siteURL("/")); err == nil {
		t.Error("Goto on a killed browser succeeded")
	}
	p.Close()
	waitUntil(t, "the killed browser to be noticed", func() bool { return exited(second) && second.conn.closed() })

	p = newPage(t, ctx, m)
	if m.current() == second {
		t.Fatal("NewPage reused the killed browser")
	}
	if err := p.Goto(ctx, e.siteURL("/")); err != nil {
		t.Fatalf("relaunched browser: %v", err)
	}
}

func TestRotationKeepsPagesInFlight(t *testing.T) {
	path := executable(t)
	e := newEnv(t)
	m := e.manager(t, Settings{ExecutablePath: path, MaxAge: time.Nanosecond})
	ctx := testContext(t)

	old := newPage(t, ctx, m)
	oldBrowser := m.current()
	fresh := newPage(t, ctx, m)
	if m.current() == oldBrowser {
		t.Fatal("the browser past its max age was not replaced")
	}
	if err := old.Goto(ctx, e.siteURL("/")); err != nil {
		t.Fatalf("a page of the rotated browser broke: %v", err)
	}
	if err := fresh.Goto(ctx, e.siteURL("/")); err != nil {
		t.Fatal(err)
	}
	if exited(oldBrowser) {
		t.Fatal("the rotated browser exited with a page open")
	}
	old.Close()
	waitUntil(t, "the rotated browser to exit after its last page", func() bool { return exited(oldBrowser) })
}

// startRemoteBrowser runs Chromium with a DevTools port, standing in for a
// browser service. It resolves the test names itself, as a remote browser
// would with its own DNS.
func startRemoteBrowser(t *testing.T, path string) string {
	t.Helper()
	cmd := exec.Command(path,
		"--headless", "--no-sandbox", "--disable-dev-shm-usage", "--no-first-run",
		"--remote-debugging-port=0", "--user-data-dir="+t.TempDir(),
		"--host-resolver-rules=MAP site.test 127.0.0.1, MAP internal.test 127.0.0.1",
		"about:blank")
	// Dies with the test binary, even when a timeout panics it.
	setProcAttr(cmd)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		killProcessGroup(cmd.Process)
		cmd.Wait()
	})
	found := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			if rest, ok := strings.CutPrefix(scanner.Text(), "DevTools listening on "); ok {
				found <- rest
			}
		}
	}()
	select {
	case wsURL := <-found:
		return wsURL
	case <-time.After(30 * time.Second):
		t.Fatal("the remote browser did not print its DevTools URL")
		return ""
	}
}

func TestRemoteBrowserBlocksInternalRequests(t *testing.T) {
	path := executable(t)
	e := newEnv(t)
	wsURL := startRemoteBrowser(t, path)
	m := e.manager(t, Settings{WSURL: wsURL})
	ctx := testContext(t)
	p := newPage(t, ctx, m)

	if err := p.Goto(ctx, e.siteURL("/")); err != nil {
		t.Fatalf("the page itself must load: %v", err)
	}
	var results map[string]string
	if err := p.Evaluate(ctx, probeJS(e), &results); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"fetch public":   "status 200 ok",
		"fetch loopback": "failed",
		"fetch internal": "failed",
		// WebSockets can't be checked one by one over CDP; they are off.
		"ws public":          "error",
		"ws loopback":        "error",
		"ws internal":        "error",
		"worker ws loopback": "error",
		"iframe ws loopback": "error",
	}
	for name, w := range want {
		if results[name] != w {
			t.Errorf("%s: %q, want %q", name, results[name], w)
		}
	}
	for _, target := range []string{"http://127.0.0.1:" + e.internalPort + "/", "http://internal.test:" + e.internalPort + "/"} {
		if err := p.Goto(ctx, target); err == nil {
			t.Errorf("Goto(%s) succeeded, want an error", target)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.reached) > 0 {
		t.Errorf("the internal server was reached: %q", e.reached)
	}
}

// The link-processing loop opens a batch of pages at once; they share one
// browser launch and each works.
func TestConcurrentPagesShareOneBrowser(t *testing.T) {
	path := executable(t)
	e := newEnv(t)
	m := e.manager(t, Settings{ExecutablePath: path})
	ctx := testContext(t)

	var wg sync.WaitGroup
	browsers := make(chan *instance, 5)
	for i := range 5 {
		wg.Go(func() {
			p, err := m.NewPage(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			defer p.Close()
			browsers <- p.b
			if err := p.Goto(ctx, e.siteURL(fmt.Sprintf("/?page=%d", i))); err != nil {
				t.Error(err)
				return
			}
			var href string
			if err := p.Evaluate(ctx, "location.href", &href); err != nil || !strings.HasSuffix(href, fmt.Sprintf("?page=%d", i)) {
				t.Errorf("page %d is at %q (%v)", i, href, err)
			}
		})
	}
	wg.Wait()
	close(browsers)
	first := <-browsers
	for b := range browsers {
		if b != first {
			t.Error("concurrent pages launched more than one browser")
		}
	}
}

// Chromium never answers a crashed renderer: calls in flight and later
// calls must fail with the crash rather than wait for their context.
func TestCrashedPageFailsFast(t *testing.T) {
	path := executable(t)
	e := newEnv(t)
	m := e.manager(t, Settings{ExecutablePath: path})
	ctx := testContext(t)
	p := newPage(t, ctx, m)
	if err := p.Goto(ctx, e.siteURL("/")); err != nil {
		t.Fatal(err)
	}

	pending := make(chan error, 1)
	go func() { pending <- p.Evaluate(ctx, "new Promise(() => {})", nil) }()
	time.Sleep(200 * time.Millisecond)
	go func() {
		crashCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		p.b.conn.call(crashCtx, p.session, "Page.crash", nil, nil)
	}()
	select {
	case err := <-pending:
		if err == nil || !strings.Contains(err.Error(), "crashed") {
			t.Errorf("Evaluate in flight returned %v, want the crash", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Evaluate in flight still waiting after the page crashed")
	}

	start := time.Now()
	for name, call := range map[string]func() error{
		"Evaluate":   func() error { return p.Evaluate(ctx, "1", nil) },
		"Screenshot": func() error { _, err := p.Screenshot(ctx, false, 0); return err },
		"Goto":       func() error { return p.Goto(ctx, e.siteURL("/")) },
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "crashed") {
			t.Errorf("%s after the crash: %v, want the crash", name, err)
		}
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("calls on the crashed page took %s, want an immediate failure", elapsed)
	}
}
