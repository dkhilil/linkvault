package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The window pages are captured in: Playwright's devices["Desktop Chrome"].
// The preserved page's images are chosen for it too.
const (
	ViewportWidth  = 1280
	ViewportHeight = 720
)

// Page is one tab in its own browser context.
type Page struct {
	b         *instance
	contextID string
	targetID  string
	session   string

	mu sync.Mutex
	// loader is the main frame's current document; dcl, loaded and idle
	// hold the documents that fired DOMContentLoaded, load and networkIdle.
	loader  string
	dcl     map[string]bool
	loaded  map[string]bool
	idle    map[string]bool
	changed chan struct{}
	gone    chan struct{}
	goneErr error

	// watch is the running DocumentWatch, if any.
	watch atomic.Pointer[DocumentWatch]

	closeOnce sync.Once
	closeErr  error
}

// PDFOptions are the page.pdf() options the archiver uses.
type PDFOptions struct {
	// WidthPx and HeightPx are the paper size in CSS pixels; 0 keeps
	// Chromium's default (US Letter).
	WidthPx, HeightPx float64
	PrintBackground   bool
	// MarginTop and MarginBottom are CSS lengths such as "15px" (px, in,
	// cm or mm; a bare number is px). Empty is 0, as in Playwright.
	MarginTop, MarginBottom string
}

// newPage makes a browser context with one page in it, set up before it
// runs anything.
func (b *instance) newPage(ctx context.Context) (*Page, error) {
	params := map[string]any{"disposeOnDetach": true}
	switch {
	case !b.remote:
		params["proxyServer"] = b.proxyURL
		params["proxyBypassList"] = "<-loopback>"
	case b.m.s.Proxy.Server != "":
		params["proxyServer"] = b.m.s.Proxy.Server
		if b.m.s.Proxy.Bypass != "" {
			params["proxyBypassList"] = b.m.s.Proxy.Bypass
		}
	}
	var created struct {
		BrowserContextID string `json:"browserContextId"`
	}
	if err := b.conn.call(ctx, "", "Target.createBrowserContext", params, &created); err != nil {
		return nil, err
	}
	pc := &pageContext{main: make(chan string, 1)}
	b.mu.Lock()
	b.contexts[created.BrowserContextID] = pc
	b.mu.Unlock()

	p := &Page{
		b:         b,
		contextID: created.BrowserContextID,
		dcl:       map[string]bool{},
		loaded:    map[string]bool{},
		idle:      map[string]bool{},
		changed:   make(chan struct{}),
		gone:      make(chan struct{}),
	}
	if err := p.open(ctx, pc); err != nil {
		p.dispose()
		return nil, err
	}
	return p, nil
}

func (p *Page) open(ctx context.Context, pc *pageContext) error {
	b := p.b
	var target struct {
		TargetID string `json:"targetId"`
	}
	if err := b.conn.call(ctx, "", "Target.createTarget", map[string]any{
		"url":              "about:blank",
		"browserContextId": p.contextID,
	}, &target); err != nil {
		return err
	}
	p.targetID = target.TargetID
	select {
	case p.session = <-pc.main:
	case <-b.conn.done:
		return ErrDisconnected
	case <-ctx.Done():
		return ctx.Err()
	}
	b.conn.on(p.session, p)

	steps := []step{
		// Reports Inspector.targetCrashed, which ends the page's calls.
		{"Inspector.enable", nil},
		{"Page.enable", nil},
		{"Page.setLifecycleEventsEnabled", map[string]any{"enabled": true}},
		{"Emulation.setDeviceMetricsOverride", map[string]any{
			"width": ViewportWidth, "height": ViewportHeight, "deviceScaleFactor": 1, "mobile": false,
			"screenWidth": 1920, "screenHeight": 1080,
			"screenOrientation": map[string]any{"angle": 0, "type": "landscapePrimary"},
		}},
		{"Emulation.setTouchEmulationEnabled", map[string]any{"enabled": false}},
		{"Emulation.setUserAgentOverride", map[string]any{"userAgent": b.userAgent}},
	}
	if b.m.s.IgnoreHTTPSErrors {
		steps = append(steps, step{"Security.setIgnoreCertificateErrors", map[string]any{"ignore": true}})
	}
	if err := b.conn.run(ctx, p.session, steps); err != nil {
		return err
	}
	guard := b.enableNavigationGuard
	if b.remote {
		guard = func(ctx context.Context, sessionID string) error { return b.enableGuard(ctx, sessionID, "page") }
	}
	if err := guard(ctx, p.session); err != nil {
		return err
	}
	return p.call(ctx, "Runtime.runIfWaitingForDebugger", nil, nil)
}

// call sends a command to the page. Chromium never answers commands to a
// crashed renderer, so a call returns the page's end error as soon as the
// page crashes or goes away, and at once on a page that already has.
func (p *Page) call(ctx context.Context, method string, params, result any) error {
	select {
	case <-p.gone:
		return p.goneErr
	default:
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-p.gone:
			cancel()
		case <-ctx.Done():
		}
	}()
	err := p.b.conn.call(ctx, p.session, method, params, result)
	if err != nil {
		select {
		case <-p.gone:
			return p.goneErr
		default:
		}
	}
	return err
}

// event handles the page session's events.
func (p *Page) event(method string, params json.RawMessage) {
	switch method {
	case "Page.lifecycleEvent":
		var ev struct {
			FrameID  string `json:"frameId"`
			LoaderID string `json:"loaderId"`
			Name     string `json:"name"`
		}
		if json.Unmarshal(params, &ev) != nil || ev.FrameID != p.targetID {
			break
		}
		switch ev.Name {
		case "DOMContentLoaded":
			p.update(func() { p.dcl[ev.LoaderID] = true })
		case "load":
			p.update(func() { p.loaded[ev.LoaderID] = true })
		case "networkIdle":
			p.update(func() { p.idle[ev.LoaderID] = true })
		}
	case "Page.frameNavigated":
		var ev struct {
			Frame struct {
				ID       string `json:"id"`
				ParentID string `json:"parentId"`
				LoaderID string `json:"loaderId"`
			} `json:"frame"`
		}
		if json.Unmarshal(params, &ev) == nil && ev.Frame.ParentID == "" {
			p.update(func() { p.loader = ev.Frame.LoaderID })
		}
	case "Runtime.executionContextCreated", "Runtime.executionContextDestroyed", "Runtime.executionContextsCleared":
		if w := p.watch.Load(); w != nil {
			w.event(method, params)
		}
	case "Inspector.targetCrashed":
		p.end(errors.New("browser: page crashed"))
	default:
		p.b.guardEvent(p.session, method, params)
	}
}

func (p *Page) detached() { p.end(errDetached) }

func (p *Page) update(f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f()
	close(p.changed)
	p.changed = make(chan struct{})
}

func (p *Page) end(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.goneErr == nil {
		p.goneErr = err
		close(p.gone)
	}
}

// waitFor waits until cond, checked under p.mu after each event, holds.
func (p *Page) waitFor(ctx context.Context, cond func() bool) error {
	for {
		p.mu.Lock()
		if cond() {
			p.mu.Unlock()
			return nil
		}
		changed := p.changed
		p.mu.Unlock()
		select {
		case <-changed:
		case <-p.gone:
			return p.goneErr
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Goto navigates to url and waits for DOMContentLoaded, like Playwright's
// goto with waitUntil "domcontentloaded". A document that replaces the new
// one before that (a script or meta redirect) is waited for instead. HTTP
// error statuses are not errors; failed loads (blocked, unreachable) are.
func (p *Page) Goto(ctx context.Context, url string) error {
	p.mu.Lock()
	before := p.loader
	p.mu.Unlock()
	var nav struct {
		LoaderID  string `json:"loaderId"`
		ErrorText string `json:"errorText"`
	}
	if err := p.call(ctx, "Page.navigate", map[string]any{"url": url}, &nav); err != nil {
		return err
	}
	if nav.ErrorText != "" {
		return fmt.Errorf("browser: navigating to %s: %s", url, nav.ErrorText)
	}
	// No new document: a same-document (fragment) navigation.
	if nav.LoaderID == "" {
		return nil
	}
	return p.waitFor(ctx, func() bool {
		return p.dcl[nav.LoaderID] || p.loader != before && p.loader != nav.LoaderID && p.dcl[p.loader]
	})
}

// Settle waits, at most loadTimeout, for the page's current document to
// finish loading, then at most idleTimeout for its network to go quiet (no
// connection for half a second): the HTML at DOMContentLoaded is often a
// shell that scripts fill in later. Running out of time isn't an error; only
// the page going away is.
func (p *Page) Settle(ctx context.Context, loadTimeout, idleTimeout time.Duration) error {
	for _, step := range []struct {
		seen    map[string]bool
		timeout time.Duration
	}{{p.loaded, loadTimeout}, {p.idle, idleTimeout}} {
		wctx, cancel := context.WithTimeout(ctx, step.timeout)
		err := p.waitFor(wctx, func() bool { return step.seen[p.loader] })
		cancel()
		if err != nil && ctx.Err() == nil && wctx.Err() == nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

// setContentJS is Playwright's setContent: document.open/write/close. The
// listeners go on after open(), which removes all listeners, and resolve
// whether DOMContentLoaded fires during close() or later (scripts the HTML
// loads delay it).
const setContentJS = `(html) => new Promise((resolve) => {
	document.open();
	document.addEventListener("DOMContentLoaded", () => resolve(), { once: true });
	window.addEventListener("load", () => resolve(), { once: true });
	document.write(html);
	document.close();
	if (document.readyState === "complete") resolve();
})`

// SetContent replaces the document with html and waits for its
// DOMContentLoaded. It runs in an isolated world so the current page's
// scripts can't interfere.
func (p *Page) SetContent(ctx context.Context, html string) error {
	arg, err := json.Marshal(html)
	if err != nil {
		return err
	}
	return p.evaluateIsolated(ctx, p.targetID, "("+setContentJS+")("+string(arg)+")", nil)
}

// contentJS is Playwright's page.content(): the doctype and the root
// element's markup.
const contentJS = `(() => {
	let html = "";
	if (document.doctype) html = new XMLSerializer().serializeToString(document.doctype);
	if (document.documentElement) html += document.documentElement.outerHTML;
	return html;
})()`

// Content returns the serialized DOM as it is now (after scripts ran).
func (p *Page) Content(ctx context.Context) (string, error) {
	var html string
	err := p.evaluateIsolated(ctx, p.targetID, contentJS, &html)
	return html, err
}

// visibleContentJS is contentJS without the body's elements whose style
// says display: none, null when that would leave the body almost without
// text (a page hidden until a script that never ran reveals it). The live
// document is untouched: the hidden elements are taken out of a copy, found
// by walking the live and copied bodies in the same document order.
const visibleContentJS = `(() => {
	const body = document.body;
	if (!body || !document.documentElement) return null;
	const root = document.documentElement.cloneNode(true);
	const copyBody = root.querySelector("body");
	if (!copyBody) return null;
	const live = body.querySelectorAll("*");
	const copy = copyBody.querySelectorAll("*");
	if (live.length !== copy.length) return null;
	for (let i = 0; i < live.length; i++) {
		if (getComputedStyle(live[i]).display === "none") copy[i].remove();
	}
	const kept = copyBody.textContent.trim().length;
	if (kept < 200 && kept < body.textContent.trim().length) return null;
	let html = "";
	if (document.doctype) html = new XMLSerializer().serializeToString(document.doctype);
	return html + root.outerHTML;
})()`

// VisibleContent is Content without the elements that aren't displayed:
// cookie banners a consent tool dismissed, hidden ads, closed menus and
// dialogs. Readability already drops nodes hidden by their own style
// attribute; this lets it drop those hidden by stylesheets too. It is ""
// when hiding them would leave the page with next to no text.
func (p *Page) VisibleContent(ctx context.Context) (string, error) {
	var html *string
	if err := p.evaluateIsolated(ctx, p.targetID, visibleContentJS, &html); err != nil || html == nil {
		return "", err
	}
	return *html, nil
}

// Evaluate runs a JavaScript expression in the page, awaits it when it is a
// promise and JSON-decodes its value into out (nil discards it). null and
// undefined decode as JSON null.
func (p *Page) Evaluate(ctx context.Context, expr string, out any) error {
	return p.evaluate(ctx, 0, expr, out)
}

// evaluateIsolated is evaluate in a new isolated world of the frame, where
// the page's scripts can't interfere.
func (p *Page) evaluateIsolated(ctx context.Context, frameID, expr string, out any) error {
	var world struct {
		ExecutionContextID int `json:"executionContextId"`
	}
	if err := p.call(ctx, "Page.createIsolatedWorld", map[string]any{
		"frameId":   frameID,
		"worldName": "linkvault",
	}, &world); err != nil {
		return err
	}
	return p.evaluate(ctx, world.ExecutionContextID, expr, out)
}

// evaluate runs expr in the execution context contextID, 0 being the main
// frame's page world.
func (p *Page) evaluate(ctx context.Context, contextID int, expr string, out any) error {
	params := map[string]any{
		"expression":    expr,
		"returnByValue": true,
		"awaitPromise":  true,
	}
	if contextID != 0 {
		params["contextId"] = contextID
	}
	var res struct {
		Result struct {
			Type                string          `json:"type"`
			Value               json.RawMessage `json:"value"`
			UnserializableValue string          `json:"unserializableValue"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := p.call(ctx, "Runtime.evaluate", params, &res); err != nil {
		return err
	}
	if d := res.ExceptionDetails; d != nil {
		msg := d.Text
		if d.Exception != nil && d.Exception.Description != "" {
			msg = d.Exception.Description
		}
		return fmt.Errorf("browser: evaluate: %s", msg)
	}
	if out == nil {
		return nil
	}
	if res.Result.UnserializableValue != "" {
		return fmt.Errorf("browser: evaluate: result %s is not JSON", res.Result.UnserializableValue)
	}
	value := res.Result.Value
	if len(value) == 0 {
		value = json.RawMessage("null")
	}
	return json.Unmarshal(value, out)
}

// fullPageSizeJS is Playwright's full-page size: the largest of the
// document's scroll, offset and client sizes.
const fullPageSizeJS = `(() => {
	if (!document.body || !document.documentElement) return null;
	return {
		width: Math.max(
			document.body.scrollWidth, document.documentElement.scrollWidth,
			document.body.offsetWidth, document.documentElement.offsetWidth,
			document.body.clientWidth, document.documentElement.clientWidth),
		height: Math.max(
			document.body.scrollHeight, document.documentElement.scrollHeight,
			document.body.offsetHeight, document.documentElement.offsetHeight,
			document.body.clientHeight, document.documentElement.clientHeight),
	};
})()`

// Screenshot captures the viewport, or with fullPage the whole document
// beyond it, as JPEG; quality 0 is Chromium's default.
func (p *Page) Screenshot(ctx context.Context, fullPage bool, quality int) ([]byte, error) {
	params := map[string]any{"format": "jpeg"}
	if quality > 0 {
		params["quality"] = quality
	}
	if fullPage {
		var size *struct{ Width, Height float64 }
		if err := p.evaluateIsolated(ctx, p.targetID, fullPageSizeJS, &size); err != nil {
			return nil, err
		}
		if size != nil {
			params["clip"] = map[string]any{"x": 0, "y": 0, "width": size.Width, "height": size.Height, "scale": 1}
			params["captureBeyondViewport"] = true
		}
	}
	var res struct {
		Data string `json:"data"`
	}
	if err := p.call(ctx, "Page.captureScreenshot", params, &res); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(res.Data)
}

// PDF prints the page with Playwright's defaults for what PDFOptions
// doesn't set: no header or footer, scale 1, zero side margins.
func (p *Page) PDF(ctx context.Context, o PDFOptions) ([]byte, error) {
	top, err := cssLengthInches(o.MarginTop)
	if err != nil {
		return nil, err
	}
	bottom, err := cssLengthInches(o.MarginBottom)
	if err != nil {
		return nil, err
	}
	params := map[string]any{
		"printBackground":     o.PrintBackground,
		"marginTop":           top,
		"marginBottom":        bottom,
		"marginLeft":          0,
		"marginRight":         0,
		"scale":               1,
		"landscape":           false,
		"displayHeaderFooter": false,
		"preferCSSPageSize":   false,
	}
	if o.WidthPx > 0 {
		params["paperWidth"] = o.WidthPx / 96
	}
	if o.HeightPx > 0 {
		params["paperHeight"] = o.HeightPx / 96
	}
	var res struct {
		Data string `json:"data"`
	}
	if err := p.call(ctx, "Page.printToPDF", params, &res); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(res.Data)
}

// cssLengthInches is Playwright's convertPrintParameterToInches.
func cssLengthInches(length string) (float64, error) {
	if length == "" {
		return 0, nil
	}
	unitToPixels := map[string]float64{"px": 1, "in": 96, "cm": 37.8, "mm": 3.78}
	text, unit := length, "px"
	if len(text) > 2 {
		if _, ok := unitToPixels[strings.ToLower(text[len(text)-2:])]; ok {
			text, unit = text[:len(text)-2], strings.ToLower(text[len(text)-2:])
		}
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return 0, fmt.Errorf("browser: invalid PDF margin %q", length)
	}
	return value * unitToPixels[unit] / 96, nil
}

// Close closes the page's browser context and everything in it.
func (p *Page) Close() error {
	p.closeOnce.Do(func() {
		p.closeErr = p.dispose()
		p.b.m.release(p.b)
	})
	return p.closeErr
}

func (p *Page) dispose() error {
	b := p.b
	b.mu.Lock()
	delete(b.contexts, p.contextID)
	b.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := b.conn.call(ctx, "", "Target.disposeBrowserContext", map[string]any{"browserContextId": p.contextID}, nil)
	if b.conn.closed() {
		// The browser and every context in it are gone already.
		return nil
	}
	return err
}
