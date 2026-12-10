package browser

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
)

// The request guard of a remote browser (PLAYWRIGHT_WS_URL), which can't
// reach the local SSRF proxy: every request of our targets is paused
// (Fetch domain) and continued only when its URL
// passes the SSRF check, else failed as BlockedByClient. Child targets
// (out-of-process iframes, workers) and popups and service workers of our
// contexts are attached paused and guarded before they run; a target that
// can't be guarded is left paused, so it never loads anything.
//
// Limits, inherent to checking URLs in one process and connecting in
// another: the remote browser resolves the host again when it connects, so
// DNS rebinding between the check and the connection is not prevented (the
// local proxy closes that gap for a local browser). WebSocket handshakes
// can't be paused by the Fetch domain, and Network.setBlockedURLs doesn't
// apply to them either, so WebSockets are switched off in script instead:
// before any page script runs, every frame and worker loses its WebSocket
// constructors (like Playwright's routeWebSocket, which replaced them, but
// workers are covered too), and pages lose window.open, through which a
// page could take the constructor from a new window before that window is
// guarded. A page that finds another way to an unpatched realm can still
// open a WebSocket to an internal address; prefer a local browser where
// that matters. Archives of pages that need WebSockets lose what they
// stream.

// guardTimeout bounds one guard decision or setup.
const guardTimeout = 30 * time.Second

// guardSession receives the events of a guarded child target.
type guardSession struct {
	b       *instance
	session string
}

func (g *guardSession) event(method string, params json.RawMessage) {
	g.b.guardEvent(g.session, method, params)
}

func (g *guardSession) detached() {}

// guardTarget guards an auto-attached target and lets it run.
func (b *instance) guardTarget(sessionID, targetType string) {
	b.conn.on(sessionID, &guardSession{b: b, session: sessionID})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), guardTimeout)
		defer cancel()
		if err := b.enableGuard(ctx, sessionID, targetType); err != nil {
			slog.Debug("browser: target left paused, it can't be guarded", "type", targetType, "err", err)
			return
		}
		b.conn.call(ctx, sessionID, "Runtime.runIfWaitingForDebugger", nil, nil)
	}()
}

// disableWebSocketsJS removes a worker's WebSocket constructors and fails
// if it can't.
const disableWebSocketsJS = `(() => {
	delete globalThis.WebSocket;
	delete globalThis.WebSocketStream;
	if (typeof globalThis.WebSocket !== "undefined" || typeof globalThis.WebSocketStream !== "undefined") {
		throw new Error("WebSocket can't be removed");
	}
})()`

// disableWebSocketsInFramesJS runs in every new document of a page: it
// removes the WebSocket constructors and the ways to open a new window
// (window.open, and document.open with a URL, which is window.open).
const disableWebSocketsInFramesJS = `(() => {
	delete globalThis.WebSocket;
	delete globalThis.WebSocketStream;
	globalThis.open = () => null;
	const open = Document.prototype.open;
	Document.prototype.open = function (...args) {
		return args.length > 2 ? null : open.apply(this, args);
	};
})()`

// enableGuard pauses the session's requests for checking, switches its
// WebSockets off and attaches its children paused.
func (b *instance) enableGuard(ctx context.Context, sessionID, targetType string) error {
	fetch := step{"Fetch.enable", map[string]any{
		"patterns":           []map[string]string{{"urlPattern": "*"}},
		"handleAuthRequests": true,
	}}
	blockWebSockets := step{"Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source":         disableWebSocketsInFramesJS,
		"runImmediately": true,
	}}
	removeWebSockets := step{"Runtime.evaluate", map[string]any{"expression": disableWebSocketsJS}}
	autoAttach := step{"Target.setAutoAttach", map[string]any{
		"autoAttach":             true,
		"waitForDebuggerOnStart": true,
		"flatten":                true,
	}}
	var steps []step
	switch targetType {
	case "worker":
		// A dedicated worker has no Fetch domain: its requests go out
		// through its page, where they are paused like the page's own.
		steps = []step{removeWebSockets, autoAttach}
	case "shared_worker", "service_worker":
		steps = []step{fetch, removeWebSockets, autoAttach}
	default:
		steps = []step{fetch, blockWebSockets, autoAttach}
	}
	return b.conn.run(ctx, sessionID, steps)
}

// enableNavigationGuard checks a local browser's navigations (main frame
// and iframes) before they start. The proxy would refuse a blocked one
// anyway, but with an HTTP 403 page; failing the request instead makes Goto
// fail with net::ERR_BLOCKED_BY_CLIENT, as Playwright's route.abort did,
// redirects included.
func (b *instance) enableNavigationGuard(ctx context.Context, sessionID string) error {
	return b.conn.call(ctx, sessionID, "Fetch.enable", map[string]any{
		"patterns": []map[string]string{{"urlPattern": "*", "resourceType": "Document"}},
	}, nil)
}

// guardEvent handles the guard's events on a guarded session.
func (b *instance) guardEvent(sessionID, method string, params json.RawMessage) {
	switch method {
	case "Fetch.requestPaused":
		go b.decide(sessionID, params)
	case "Fetch.authRequired":
		go b.answerAuth(sessionID, params)
	case "Target.attachedToTarget":
		var ev attachedEvent
		if json.Unmarshal(params, &ev) == nil {
			b.guardTarget(ev.SessionID, ev.TargetInfo.Type)
		}
	}
}

func isNonNetworkURL(url string) bool {
	return strings.HasPrefix(url, "about:") || strings.HasPrefix(url, "blob:") || strings.HasPrefix(url, "data:")
}

func (b *instance) decide(sessionID string, params json.RawMessage) {
	var ev struct {
		RequestID string `json:"requestId"`
		Request   struct {
			URL string `json:"url"`
		} `json:"request"`
	}
	if json.Unmarshal(params, &ev) != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), guardTimeout)
	defer cancel()
	var err error
	if !isNonNetworkURL(ev.Request.URL) {
		err = b.m.proxy.CheckURL(ctx, ev.Request.URL)
	}
	if err == nil {
		b.conn.call(ctx, sessionID, "Fetch.continueRequest", map[string]any{"requestId": ev.RequestID}, nil)
		return
	}
	reason := "Failed"
	if unsafe := (*safefetch.UnsafeURLError)(nil); errors.As(err, &unsafe) {
		reason = "BlockedByClient"
	}
	b.conn.call(ctx, sessionID, "Fetch.failRequest", map[string]any{"requestId": ev.RequestID, "errorReason": reason}, nil)
}

// answerAuth gives PROXY_USERNAME/PROXY_PASSWORD to the proxy and declines
// sites' authentication prompts, as Playwright does without credentials.
func (b *instance) answerAuth(sessionID string, params json.RawMessage) {
	var ev struct {
		RequestID     string `json:"requestId"`
		AuthChallenge struct {
			Source string `json:"source"`
		} `json:"authChallenge"`
	}
	if json.Unmarshal(params, &ev) != nil {
		return
	}
	response := map[string]string{"response": "CancelAuth"}
	if proxy := b.m.s.Proxy; ev.AuthChallenge.Source == "Proxy" && proxy.Username != "" {
		response = map[string]string{"response": "ProvideCredentials", "username": proxy.Username, "password": proxy.Password}
	}
	ctx, cancel := context.WithTimeout(context.Background(), guardTimeout)
	defer cancel()
	b.conn.call(ctx, sessionID, "Fetch.continueWithAuth", map[string]any{"requestId": ev.RequestID, "authChallengeResponse": response}, nil)
}
