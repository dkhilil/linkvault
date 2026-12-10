// Package browser drives a headless Chromium over the DevTools protocol for
// the archiver (internal/preserve), launching or connecting to it and
// closing it as its lifecycle setting asks.
//
// Every page lives in its own browser context. With a local browser each
// context sends all of its traffic (pages, frames, workers, WebSockets,
// popups) through the SSRF proxy (internal/ssrfproxy), which resolves and
// checks every host and connects only to checked addresses. A remote browser
// (PLAYWRIGHT_WS_URL) can't reach the local proxy, so its requests are
// intercepted over CDP instead; see guard.go for what that can't cover.
package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"sync"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/ssrfproxy"
)

const (
	// launchTimeout bounds starting or connecting to a browser.
	launchTimeout = time.Minute
	// exitGrace is how long a closed browser may take to exit before it is
	// killed.
	exitGrace = 5 * time.Second
)

// Manager hands out pages of one shared browser, launched on first use. In
// on-demand mode the browser closes after Settings.IdleTimeout without open
// pages; in both modes it is replaced after Settings.MaxAge, once its pages
// are closed (pages in flight keep the old one until then). A browser that
// crashed or disconnected is relaunched on the next NewPage. Safe for
// concurrent use.
type Manager struct {
	s     Settings
	proxy *ssrfproxy.Proxy

	mu     sync.Mutex
	cur    *instance
	all    map[*instance]struct{}
	closed bool
	// closing tracks browsers being shut down, for Close.
	closing sync.WaitGroup
}

// New returns a Manager; nothing starts until the first NewPage. The proxy
// carries a local browser's traffic, and its CheckURL screens a remote
// browser's requests.
func New(s Settings, p *ssrfproxy.Proxy) *Manager {
	return &Manager{s: s, proxy: p, all: map[*instance]struct{}{}}
}

// NewPage opens a page in a fresh browser context (own cookies and cache,
// Playwright's "Desktop Chrome" emulation), launching, relaunching or
// rotating the browser as needed. The caller must Close the page.
func (m *Manager) NewPage(ctx context.Context) (*Page, error) {
	b, err := m.acquire(ctx)
	if err != nil {
		return nil, err
	}
	p, err := b.newPage(ctx)
	if err != nil {
		m.release(b)
		return nil, err
	}
	return p, nil
}

// Close shuts every browser down, pages in flight included, and waits for
// them to exit.
func (m *Manager) Close() error {
	m.mu.Lock()
	m.closed = true
	m.cur = nil
	for b := range m.all {
		m.retire(b)
	}
	m.mu.Unlock()
	m.closing.Wait()
	return nil
}

// acquire returns the current browser with one more open page counted.
func (m *Manager) acquire(ctx context.Context) (*instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errClosed
	}
	if b := m.cur; b != nil {
		switch {
		case b.conn.closed():
			m.cur = nil
		case time.Since(b.started) >= m.s.MaxAge:
			slog.Info("Rotating browser (max age reached).", "max_age", m.s.MaxAge)
			m.cur = nil
			b.retired = true
			if b.open == 0 {
				m.retire(b)
			}
		}
	}
	if m.cur == nil {
		// Launching under the lock makes concurrent NewPage calls share one
		// launch.
		b, err := m.launch(ctx)
		if err != nil {
			return nil, err
		}
		m.cur = b
		m.all[b] = struct{}{}
	}
	b := m.cur
	b.stopIdle()
	b.open++
	return b, nil
}

// release counts a page of b as closed.
func (m *Manager) release(b *instance) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b.open--
	if b.open > 0 || b.closing {
		return
	}
	if b.retired || m.closed {
		m.retire(b)
		return
	}
	if m.s.Lifecycle == OnDemand {
		b.idleGen++
		gen := b.idleGen
		b.idle = time.AfterFunc(m.s.IdleTimeout, func() { m.idleClose(b, gen) })
	}
}

func (m *Manager) idleClose(b *instance, gen int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b.idleGen != gen || b.open > 0 || b.closing {
		return
	}
	if m.cur == b {
		m.cur = nil
	}
	m.retire(b)
}

// retire shuts b down in the background. m.mu is held.
func (m *Manager) retire(b *instance) {
	if b.closing {
		return
	}
	b.closing = true
	b.stopIdle()
	m.closing.Add(1)
	go func() {
		defer m.closing.Done()
		b.shutdown()
		slog.Info("Browser closed.")
	}()
}

// launch starts or connects to a browser. m.mu is held.
func (m *Manager) launch(ctx context.Context) (*instance, error) {
	ctx, cancel := context.WithTimeout(ctx, launchTimeout)
	defer cancel()
	b := &instance{
		m:        m,
		remote:   m.s.WSURL != "",
		started:  time.Now(),
		cleaned:  make(chan struct{}),
		contexts: map[string]*pageContext{},
	}
	if b.remote {
		slog.Info(fmt.Sprintf("Connecting to remote browser (%s).", redactURL(m.s.WSURL)))
		c, err := dialRemote(ctx, m.s.WSURL)
		if err != nil {
			return nil, err
		}
		b.conn = c
	} else {
		executable, err := findExecutable(m.s.ExecutablePath)
		if err != nil {
			return nil, err
		}
		if b.proxyURL, err = m.proxy.URL(ctx); err != nil {
			return nil, err
		}
		slog.Info("Launching browser.", "executable", executable)
		if b.proc, b.conn, err = launchLocal(ctx, executable, b.proxyURL); err != nil {
			return nil, err
		}
	}
	b.conn.on("", b)
	go b.watch()
	if err := b.init(ctx); err != nil {
		b.closing = true
		b.conn.t.close()
		<-b.cleaned
		return nil, launchError(fmt.Errorf("browser: starting: %w", err), b.proc)
	}
	return b, nil
}

// instance is one launched (or connected) browser.
type instance struct {
	m         *Manager
	conn      *conn
	proc      *process // nil for a remote browser
	remote    bool
	proxyURL  string
	userAgent string
	started   time.Time
	// cleaned is closed once the connection is gone and the process and
	// its profile are cleaned up.
	cleaned chan struct{}

	// Guarded by Manager.mu.
	open    int
	retired bool
	closing bool
	idle    *time.Timer
	idleGen int

	mu       sync.Mutex
	contexts map[string]*pageContext
}

// pageContext is a browser context made for one page.
type pageContext struct {
	// main receives the session of the page's own target.
	main    chan string
	hasMain bool
}

func (b *instance) stopIdle() {
	b.idleGen++
	if b.idle != nil {
		b.idle.Stop()
		b.idle = nil
	}
}

var productVersion = regexp.MustCompile(`/(\d+(?:\.\d+)*)`)

// desktopChromeUA is the user agent of Playwright's "Desktop Chrome" device
// with the browser's own version, as Playwright's bundled descriptor has
// for its bundled Chromium.
const desktopChromeUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/%s Safari/537.36"

// playwrightChromeVersion is the version in the descriptor of the
// Playwright release LinkVault used to ship, for a browser that doesn't
// report one.
const playwrightChromeVersion = "143.0.7499.4"

func (b *instance) init(ctx context.Context) error {
	var version struct {
		Product string `json:"product"`
	}
	if err := b.conn.call(ctx, "", "Browser.getVersion", nil, &version); err != nil {
		return err
	}
	v := playwrightChromeVersion
	if match := productVersion.FindStringSubmatch(version.Product); match != nil {
		v = match[1]
	}
	b.userAgent = fmt.Sprintf(desktopChromeUA, v)
	// Every new target, ours or a popup, starts paused until it is set up
	// (emulation, and for a remote browser the request guard), so nothing it
	// loads escapes the setup.
	return b.conn.call(ctx, "", "Target.setAutoAttach", map[string]any{
		"autoAttach":             true,
		"waitForDebuggerOnStart": true,
		"flatten":                true,
	}, nil)
}

type targetInfo struct {
	TargetID         string `json:"targetId"`
	Type             string `json:"type"`
	BrowserContextID string `json:"browserContextId"`
}

type attachedEvent struct {
	SessionID          string     `json:"sessionId"`
	TargetInfo         targetInfo `json:"targetInfo"`
	WaitingForDebugger bool       `json:"waitingForDebugger"`
}

// event handles the browser session's events: targets auto-attached by
// Target.setAutoAttach.
func (b *instance) event(method string, params json.RawMessage) {
	if method != "Target.attachedToTarget" {
		return
	}
	var ev attachedEvent
	if json.Unmarshal(params, &ev) != nil {
		return
	}
	b.mu.Lock()
	pc := b.contexts[ev.TargetInfo.BrowserContextID]
	isMain := pc != nil && !pc.hasMain && ev.TargetInfo.Type == "page"
	if isMain {
		pc.hasMain = true
	}
	b.mu.Unlock()
	switch {
	case isMain:
		pc.main <- ev.SessionID
	case pc != nil && b.remote:
		// A popup or service worker of one of our pages.
		b.guardTarget(ev.SessionID, ev.TargetInfo.Type)
	default:
		// A local browser's proxy covers the whole context; targets outside
		// our contexts (another client's, on a shared remote browser) are
		// none of our business.
		go b.letGo(ev.SessionID)
	}
}

func (b *instance) detached() {}

// letGo resumes an auto-attached target and detaches from it.
func (b *instance) letGo(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b.conn.call(ctx, sessionID, "Runtime.runIfWaitingForDebugger", nil, nil)
	b.conn.call(ctx, "", "Target.detachFromTarget", map[string]any{"sessionId": sessionID}, nil)
}

// watch cleans up after the connection ends, whether the browser was
// closed, crashed or was killed.
func (b *instance) watch() {
	<-b.conn.done
	if b.proc != nil {
		select {
		case <-b.proc.exited:
		case <-time.After(exitGrace):
		}
		b.proc.kill()
	}
	close(b.cleaned)

	m := b.m
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.all, b)
	if m.cur == b {
		m.cur = nil
	}
	b.stopIdle()
	if !b.closing {
		slog.Warn("Browser disconnected, will relaunch on next page.")
	}
}

// shutdown closes the browser (a remote one is only disconnected from) and
// waits until it is cleaned up.
func (b *instance) shutdown() {
	if !b.remote {
		ctx, cancel := context.WithTimeout(context.Background(), exitGrace)
		err := b.conn.call(ctx, "", "Browser.close", nil, nil)
		cancel()
		if err == nil {
			select {
			case <-b.cleaned:
				return
			case <-time.After(2 * exitGrace):
			}
		}
	}
	b.conn.t.close()
	<-b.cleaned
}
