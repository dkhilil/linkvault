package browser

import (
	"strings"
	"testing"
	"time"
)

// Settle waits for what DOMContentLoaded doesn't: images still loading.
func TestSettleWaitsForLoad(t *testing.T) {
	e := newEnv(t)
	m := e.manager(t, Settings{ExecutablePath: executable(t)})
	ctx := testContext(t)
	p := newPage(t, ctx, m)
	if err := p.Goto(ctx, e.siteURL("/late")); err != nil {
		t.Fatal(err)
	}
	if err := p.Settle(ctx, 10*time.Second, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := p.Evaluate(ctx, "document.readyState", &state); err != nil || state != "complete" {
		t.Errorf("readyState %q after settling: %v", state, err)
	}
}

// A frame from another site is reached from its page's session, in an
// isolated world (the page's variables out of sight) or in its page world.
func TestFramesAndDocuments(t *testing.T) {
	executable(t)
	e := newEnv(t)
	m := e.manager(t, Settings{ExecutablePath: executable(t)})
	ctx := testContext(t)
	p := newPage(t, ctx, m)

	if err := p.Goto(ctx, e.siteURL("/framed")); err != nil {
		t.Fatal(err)
	}
	var inner Frame
	waitUntil(t, "the frame to load", func() bool {
		frames, err := p.Frames(ctx)
		if err != nil || len(frames) != 2 {
			return false
		}
		inner = frames[1]
		var text *string
		p.EvaluateInFrame(ctx, inner.ID, `document.getElementById("inner")?.textContent ?? null`, &text)
		return text != nil && *text == "inner"
	})
	var href string
	if err := p.EvaluateInFrame(ctx, inner.ID, "location.href", &href); err != nil || !strings.HasPrefix(href, "http://other.test:") || inner.ParentID == "" {
		t.Errorf("frame %+v at %q: %v", inner, href, err)
	}
	var secret *string
	if err := p.EvaluateInFrame(ctx, inner.ID, `window.secret ?? null`, &secret); err != nil || secret != nil {
		t.Errorf("the isolated world saw the page's variable: %v %v", secret, err)
	}

	w, err := p.WatchDocuments(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var top, framed int
	for _, ev := range w.Events() {
		if ev.Gone {
			continue
		}
		var s string
		if err := p.EvaluateInDocument(ctx, ev.Context, "window.secret", &s); err != nil {
			continue
		}
		switch {
		case ev.Top && s == "outer":
			top = ev.Context
		case !ev.Top && s == "inner":
			framed = ev.Context
		}
	}
	if top == 0 || framed == 0 {
		t.Fatalf("documents not reported: top %d, frame %d", top, framed)
	}

	// The frame moving on ends its document and starts another.
	if err := p.EvaluateInDocument(ctx, framed, `location.href = location.href + "?again"`, nil); err != nil {
		t.Fatal(err)
	}
	var gone, again bool
	waitUntil(t, "the frame's next document", func() bool {
		for _, ev := range w.Events() {
			gone = gone || ev.Gone && ev.Context == framed
			again = again || !ev.Gone && !ev.Top
		}
		return gone && again
	})
	w.Stop()
	if err := p.EvaluateInDocument(ctx, framed, "1", nil); err == nil {
		t.Error("a gone document could still be evaluated")
	}
}
