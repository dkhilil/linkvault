// Package pageclean clears cookie banners and hides ads in a page before
// it's preserved.
package pageclean

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/dkhilil/linkvault/apps/server/internal/browser"
)

// DuckDuckGo's autoconsent 18.7.0 (MPL-2.0, see autoconsent/LICENSE): its
// Playwright build and its full rules, from the npm package's
// dist/autoconsent.playwright.js and rules/rules.json. Replace both files to
// update it.
var (
	//go:embed autoconsent/autoconsent.playwright.js
	autoconsentJS string
	//go:embed autoconsent/rules.json
	autoconsentRules []byte
)

// autoconsentConfig is the configuration each document's autoconsent gets.
// Where a site's rule knows how, the banner is accepted; otherwise it's
// rejected or hidden, or for a banner no rule covers, its reject, OK or
// accept button is clicked, whichever it has, in that order.
const autoconsentConfig = `{
	"enabled": true,
	"autoAction": null,
	"disabledCmps": [],
	"enablePrehide": false,
	"enableCosmeticRules": true,
	"enableGeneratedRules": true,
	"detectRetries": 1,
	"isMainWorld": true,
	"prehideTimeout": 2000,
	"enableHeuristicDetection": false,
	"enablePopupMutationObserver": false,
	"visualTest": false,
	"logs": {"lifecycle": false, "rulesteps": false, "detectionsteps": false, "evals": false, "errors": false, "messages": false, "waits": false},
	"performanceLoggingEnabled": false,
	"heuristicPopupSearchTimeout": 2000,
	"enableHeuristicHitTest": true,
	"heuristicMode": "tier2"
}`

// Notes on the configuration: nothing is clicked until handleMessage says
// which button (autoAction null); the page has already loaded, so nothing is
// hidden ahead of time (enablePrehide); the page has settled, and each retry
// past the first waits for the page to change for up to a minute
// (detectRetries); rules run their code in the page's world, so no eval
// messages are sent (isMainWorld); and the heuristic detection only reports
// what it finds, as the banner search of heuristicMode is what clicks.

const (
	// detectTimeout: a document that finds a consent tool but no banner
	// gives no sign that it's done, so this is how long it gets after
	// finding the tool.
	detectTimeout = 3 * time.Second
	// actionTimeout is how long clearing a page's banners may take in all.
	// A document still looking for a consent tool is waited for until then:
	// on a busy Raspberry Pi, autoconsent took over 6 s to set up its rules
	// and look, where a laptop takes a fifth of a second. Opening a consent
	// tool's second layer to accept or reject takes several clicks with
	// waits in between, too.
	actionTimeout = 20 * time.Second
	// maxFrameInjections is how many frame documents get the script, since
	// ad-heavy pages open and reload frames all the time.
	maxFrameInjections = 30
	// pollInterval is how often each document's messages are collected.
	pollInterval = 100 * time.Millisecond
	// evaluateTimeout bounds one call into a document, so a frame that
	// doesn't answer holds up nothing.
	evaluateTimeout = 5 * time.Second
)

// autoconsent sends its messages through window.autoconsentSendMessage.
// They wait in the page until they're collected, rather than the page being
// given a function that calls the server, which a page could call faster
// than the server can answer, for as long as it stays open. The page shares
// autoconsent's world, so it can add its own messages, but only so many are
// kept and collected at a time.
const (
	outbox             = "__linkvaultAutoconsentOutbox"
	maxWaitingMessages = 1000
	maxMessagesPerPoll = 50
	maxPollLength      = 1_000_000
)

var outboxScript = fmt.Sprintf(`(() => {
	if ("autoconsentReceiveMessage" in window) return;
	const outbox = [];
	window.autoconsentSendMessage = (message) => {
		if (outbox.length < %d) outbox.push(message);
		return Promise.resolve();
	};
	window.%s = () => {
		try {
			return JSON.stringify(outbox.splice(0, %d));
		} catch {
			return "[]";
		}
	};
`, maxWaitingMessages, outbox, maxMessagesPerPoll)

var pollScript = fmt.Sprintf(`(() => {
	const batch = window.%s?.();
	return typeof batch === "string" && batch.length <= %d ? batch : "[]";
})()`, outbox, maxPollLength)

// rule is one of autoconsent's rules, with what choosing it takes.
type rule struct {
	raw  json.RawMessage
	name string
	// accepts: it has steps for accepting.
	accepts     bool
	main, frame bool
	// pattern limits it to documents whose URL matches; patternBroken is a
	// pattern Go can't compile, which matches nothing.
	pattern       *regexp.Regexp
	patternBroken bool
}

type assets struct {
	script  string
	rules   []rule
	accepts map[string]bool
}

var loadAssets = sync.OnceValues(func() (*assets, error) {
	var file struct {
		Autoconsent []json.RawMessage `json:"autoconsent"`
	}
	if err := json.Unmarshal(autoconsentRules, &file); err != nil {
		return nil, err
	}
	a := &assets{script: outboxScript + autoconsentJS + "\n})()", accepts: map[string]bool{}}
	for _, raw := range file.Autoconsent {
		var r struct {
			Name       string            `json:"name"`
			OptIn      []json.RawMessage `json:"optIn"`
			RunContext struct {
				Main       *bool  `json:"main"`
				Frame      *bool  `json:"frame"`
				URLPattern string `json:"urlPattern"`
			} `json:"runContext"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, fmt.Errorf("rule %s: %w", raw[:min(len(raw), 80)], err)
		}
		// See checkRunContext in autoconsent's lib/cmps/base.ts.
		rl := rule{raw: raw, name: r.Name, accepts: len(r.OptIn) > 0, main: true}
		if r.RunContext.Main != nil {
			rl.main = *r.RunContext.Main
		}
		if r.RunContext.Frame != nil {
			rl.frame = *r.RunContext.Frame
		}
		if r.RunContext.URLPattern != "" {
			// The patterns are JavaScript regular expressions; one Go can't
			// compile matches nothing, as an invalid one does there.
			rl.pattern, _ = regexp.Compile(r.RunContext.URLPattern)
			rl.patternBroken = rl.pattern == nil
		}
		a.rules = append(a.rules, rl)
		a.accepts[r.Name] = rl.accepts
	}
	return a, nil
})

// rulesFor are the rules autoconsent would run in a document, so each is
// sent only those.
func (a *assets) rulesFor(url string, top bool) []json.RawMessage {
	var out []json.RawMessage
	for _, r := range a.rules {
		if top && !r.main || !top && !r.frame || r.patternBroken || r.pattern != nil && !r.pattern.MatchString(url) {
			continue
		}
		out = append(out, r.raw)
	}
	return out
}

// canAccept: accepting with a rule that has no steps for it succeeds
// without a click. The search for banners no rule covers can't accept; it
// picks its own button (see heuristicMode). Consent tools autoconsent
// handles in its own code rather than a rule can.
func (a *assets) canAccept(cmp string) bool {
	if strings.HasPrefix(cmp, "HEURISTIC") {
		return false
	}
	accepts, ok := a.accepts[cmp]
	return accepts || !ok
}

type status int

const (
	started status = iota
	nothing
	detected
	acting
	finished
)

// document is autoconsent's state in one document.
type document struct {
	top    bool
	url    string
	status status
	// ready: it has the script.
	ready, polling bool
	// autoconsent asks for its rules once, and is told to reject or hide a
	// banner once, however many times the page asks.
	initialized, optingOut bool
	// detectedAt is when it found a consent tool.
	detectedAt time.Time
}

type cookieRun struct {
	page *browser.Page
	a    *assets

	mu         sync.Mutex
	docs       map[int]*document
	injections int
	active     bool
	cleared    bool
}

var loadFailure sync.Once

// ClearCookieBanners clicks through or hides the page's cookie banners and
// reports whether it did. It never fails: a banner left in place shouldn't
// cost the rest of the archive.
func ClearCookieBanners(ctx context.Context, page *browser.Page) bool {
	a, err := loadAssets()
	if err != nil {
		loadFailure.Do(func() { slog.Error("could not load the cookie banner rules", "error", err) })
		return false
	}
	watch, err := page.WatchDocuments(ctx)
	if err != nil {
		return false
	}
	defer watch.Stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()

	r := &cookieRun{page: page, a: a, docs: map[int]*document{}, active: true}
	start := time.Now()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for time.Since(start) < actionTimeout {
		for _, ev := range watch.Events() {
			r.documentEvent(rctx, &wg, ev)
		}
		r.mu.Lock()
		for id, d := range r.docs {
			if d.ready && !d.polling && d.status != finished {
				d.polling = true
				wg.Go(func() { r.poll(rctx, id, d) })
			}
		}
		r.mu.Unlock()

		select {
		case <-ticker.C:
		case <-ctx.Done():
			return false
		}

		r.mu.Lock()
		waiting := false
		for _, d := range r.docs {
			switch d.status {
			case started, acting:
				waiting = true
			case detected:
				waiting = waiting || time.Since(d.detectedAt) < detectTimeout
			}
		}
		r.mu.Unlock()
		// Every document found nothing, is done with its banner, or found a
		// consent tool whose banner hasn't shown in its time.
		if !waiting {
			break
		}
	}
	r.mu.Lock()
	r.active = false
	cleared := r.cleared
	r.mu.Unlock()

	// Banners fade out, and some pages reload once a choice is made.
	if cleared {
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
	}
	return cleared
}

func (r *cookieRun) documentEvent(ctx context.Context, wg *sync.WaitGroup, ev browser.DocumentEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ev.Gone {
		// A document that goes away mid-click was most likely taken away by
		// the click, as consent tools reload the page once a choice is
		// made, and its last messages went with it.
		if d := r.docs[ev.Context]; d != nil && d.status == acting {
			r.cleared = true
		}
		delete(r.docs, ev.Context)
		return
	}
	if !r.active || !ev.Top && r.injections >= maxFrameInjections {
		return
	}
	d := &document{top: ev.Top}
	r.docs[ev.Context] = d
	if !ev.Top {
		r.injections++
	}
	wg.Go(func() { r.inject(ctx, ev.Context, d) })
}

// inject gives a web document the script.
func (r *cookieRun) inject(ctx context.Context, id int, d *document) {
	var url string
	err := r.evaluate(ctx, id, "location.href", &url)
	if err == nil && (strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://")) {
		r.mu.Lock()
		d.url = url
		r.mu.Unlock()
		err = r.evaluate(ctx, id, r.a.script, nil)
	} else if err == nil {
		err = fmt.Errorf("not a web page: %s", url)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		d.status = finished
		return
	}
	d.ready = true
}

func (r *cookieRun) evaluate(ctx context.Context, id int, expr string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, evaluateTimeout)
	defer cancel()
	return r.page.EvaluateInDocument(ctx, id, expr, out)
}

// send hands autoconsent a message and reports whether the document took it
// without an error. Nothing comes back from the page, whatever it has put in
// autoconsent's place. It doesn't wait for what the message starts: the
// promise of an optIn or optOut settles only once every click is done,
// which can take longer than one call into the document may, and the result
// comes through the outbox anyway. A failure past the first step comes
// through the outbox too, as a failed result.
func (r *cookieRun) send(ctx context.Context, id int, message any) bool {
	data, err := json.Marshal(message)
	if err != nil {
		return false
	}
	return r.evaluate(ctx, id, `((message) => {
	const result = window.autoconsentReceiveMessage?.(message);
	if (message.type === "optIn" || message.type === "optOut") {
		Promise.resolve(result).catch(() => window.autoconsentSendMessage?.({ type: message.type + "Result", result: false }));
	}
})(`+string(data)+`)`, nil) == nil
}

// poll collects a document's waiting messages and handles them in order.
func (r *cookieRun) poll(ctx context.Context, id int, d *document) {
	defer func() {
		r.mu.Lock()
		d.polling = false
		r.mu.Unlock()
	}()
	var batch string
	if r.evaluate(ctx, id, pollScript, &batch) != nil {
		return
	}
	var messages []json.RawMessage
	if json.Unmarshal([]byte(batch), &messages) != nil {
		return
	}
	for _, m := range messages {
		r.handle(ctx, id, d, m)
	}
}

// current tells whether d is still the run's document id, under r.mu.
func (r *cookieRun) current(id int, d *document) bool { return r.active && r.docs[id] == d }

// handle acts on one message. The page can add messages of its own, so each
// one is checked.
func (r *cookieRun) handle(ctx context.Context, id int, d *document, raw json.RawMessage) {
	var msg struct {
		Type   string          `json:"type"`
		Cmp    json.RawMessage `json:"cmp"`
		Result json.RawMessage `json:"result"`
		State  struct {
			Lifecycle string `json:"lifecycle"`
		} `json:"state"`
	}
	if json.Unmarshal(raw, &msg) != nil {
		return
	}
	r.mu.Lock()
	if !r.current(id, d) {
		r.mu.Unlock()
		return
	}
	switch msg.Type {
	case "init":
		if d.initialized {
			r.mu.Unlock()
			return
		}
		d.initialized = true
		rules := r.a.rulesFor(d.url, d.top)
		r.mu.Unlock()
		r.send(ctx, id, map[string]any{
			"type":   "initResp",
			"config": json.RawMessage(autoconsentConfig),
			"rules":  map[string]any{"autoconsent": rules},
		})
		return

	case "report":
		if d.status == started && msg.State.Lifecycle == "nothingDetected" {
			d.status = nothing
		}

	case "cmpDetected":
		if d.status == started || d.status == nothing {
			d.status = detected
			d.detectedAt = time.Now()
		}

	case "popupFound":
		var cmp string
		if json.Unmarshal(msg.Cmp, &cmp) != nil || d.status == acting || d.status == finished {
			break
		}
		d.status = acting
		r.mu.Unlock()
		if accept, ok := apiAccepts[cmp]; ok {
			if r.acceptByAPI(ctx, id, d, accept) {
				return
			}
			r.optOut(ctx, id, d)
			return
		}
		// An error means no result is coming to fall back from.
		if !(r.a.canAccept(cmp) && r.send(ctx, id, map[string]string{"type": "optIn"})) {
			r.optOut(ctx, id, d)
		}
		return

	case "optInResult":
		var result bool
		if json.Unmarshal(msg.Result, &result) != nil || d.status != acting {
			break
		}
		if result {
			r.cleared = true
			d.status = finished
			break
		}
		// Accepting didn't work, so reject or hide it instead.
		r.mu.Unlock()
		r.optOut(ctx, id, d)
		return

	case "optOutResult":
		var result bool
		if json.Unmarshal(msg.Result, &result) != nil || d.status != acting {
			break
		}
		r.cleared = r.cleared || result
		d.status = finished

	case "autoconsentDone":
		// A rejection's result is what ends it: this may still be the done
		// of an accept that turned out not to have taken.
		if d.optingOut && d.status == acting {
			break
		}
		r.cleared = true
		d.status = finished
	}
	r.mu.Unlock()
}

// apiAccepts accept a banner through its consent tool's own API instead of
// autoconsent's clicks, each script resolving to whether a choice is now
// recorded; where it isn't, the banner is rejected.
//
// Cookiebot: autoconsent's optIn (18.7.0, unchanged in 19.6.0) clicks every
// unchecked toggle of the dialog, then the accept buttons of an older
// dialog, and reports success whether they were there or not. The current
// dialog's "Allow all" has another id, and with a consent framework's
// vendor toggles (over a thousand on Delfi) the clicking alone outlasts the
// time a banner gets on the Raspberry Pi. The API accepts every category
// and closes the dialog (submitting alone leaves it open), and hasResponse
// says whether a choice is recorded.
var apiAccepts = map[string]string{
	"Cybotcookiebot": `new Promise((resolve) => {
	const c = window.Cookiebot;
	if (!c) return resolve(false);
	try {
		c.submitCustomConsent(true, true, true);
		c.hide();
	} catch {
		return resolve(false);
	}
	setTimeout(() => resolve(c.hasResponse === true), 1000);
})`,
}

// acceptByAPI runs one of apiAccepts in the document and reports whether
// the banner is accepted, which ends the document's part.
func (r *cookieRun) acceptByAPI(ctx context.Context, id int, d *document, script string) bool {
	var accepted bool
	if r.evaluate(ctx, id, script, &accepted) != nil || !accepted {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.current(id, d) && d.status == acting {
		r.cleared = true
		d.status = finished
	}
	return true
}

// optOut rejects or hides the banner, where accepting it isn't possible or
// didn't work. An error means no result is coming to say it's done.
func (r *cookieRun) optOut(ctx context.Context, id int, d *document) {
	r.mu.Lock()
	if d.optingOut || !r.current(id, d) {
		r.mu.Unlock()
		return
	}
	d.optingOut = true
	r.mu.Unlock()
	if !r.send(ctx, id, map[string]string{"type": "optOut"}) {
		r.mu.Lock()
		d.status = finished
		r.mu.Unlock()
	}
}
