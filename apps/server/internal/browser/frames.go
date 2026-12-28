package browser

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

// Frame is one of a page's frames, the main one included. Its address is
// left out: with frames from other sites in their page's process, the
// browser reports theirs as ":", so a frame's location.href is the one to
// ask.
type Frame struct {
	ID       string
	ParentID string
}

type frameTree struct {
	Frame struct {
		ID       string `json:"id"`
		ParentID string `json:"parentId"`
	} `json:"frame"`
	ChildFrames []frameTree `json:"childFrames"`
}

// Frames lists the page's frames, the main frame first. A local browser
// keeps a page's frames in its process (see launchArgs); a remote browser's
// frames from other sites are out of reach and not listed.
func (p *Page) Frames(ctx context.Context) ([]Frame, error) {
	var res struct {
		FrameTree frameTree `json:"frameTree"`
	}
	if err := p.call(ctx, "Page.getFrameTree", nil, &res); err != nil {
		return nil, err
	}
	var frames []Frame
	var walk func(t frameTree)
	walk = func(t frameTree) {
		frames = append(frames, Frame{ID: t.Frame.ID, ParentID: t.Frame.ParentID})
		for _, c := range t.ChildFrames {
			walk(c)
		}
	}
	walk(res.FrameTree)
	return frames, nil
}

// EvaluateInFrame is Evaluate in an isolated world of the frame: it sees
// the frame's document, but not its scripts' variables, and they can't see
// or change it.
func (p *Page) EvaluateInFrame(ctx context.Context, frameID, expr string, out any) error {
	return p.evaluateIsolated(ctx, frameID, expr, out)
}

// Document is the page world (where the page's own scripts run) of one
// document in one of the page's frames.
type Document struct {
	// Context identifies the document for EvaluateInDocument.
	Context int
	// Top is the page's main frame.
	Top bool
}

// DocumentEvent is a document appearing or, with Gone, going away (the
// frame moved on or was removed).
type DocumentEvent struct {
	Document
	Gone bool
}

// DocumentWatch follows the documents of a page's frames.
type DocumentWatch struct {
	p *Page

	mu     sync.Mutex
	events []DocumentEvent
	live   map[int]bool
}

// WatchDocuments starts following the page's documents: the ones it has
// now come first. Only one watch runs at a time on a page; Stop ends it.
func (p *Page) WatchDocuments(ctx context.Context) (*DocumentWatch, error) {
	w := &DocumentWatch{p: p, live: map[int]bool{}}
	p.watch.Store(w)
	// Runtime.enable reports the existing documents before it answers.
	if err := p.call(ctx, "Runtime.enable", nil, nil); err != nil {
		p.watch.CompareAndSwap(w, nil)
		return nil, err
	}
	return w, nil
}

// Events takes the events that came since it was last called.
func (w *DocumentWatch) Events() []DocumentEvent {
	w.mu.Lock()
	defer w.mu.Unlock()
	events := w.events
	w.events = nil
	return events
}

// Stop ends the watch; the page stops reporting its scripts' contexts, which
// it otherwise keeps doing for every frame and console message.
func (w *DocumentWatch) Stop() {
	if !w.p.watch.CompareAndSwap(w, nil) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	w.p.call(ctx, "Runtime.disable", nil, nil)
}

// event records a Runtime event; it runs on the connection's read loop.
func (w *DocumentWatch) event(method string, params json.RawMessage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch method {
	case "Runtime.executionContextCreated":
		var ev struct {
			Context struct {
				ID      int `json:"id"`
				AuxData struct {
					IsDefault bool   `json:"isDefault"`
					FrameID   string `json:"frameId"`
				} `json:"auxData"`
			} `json:"context"`
		}
		if json.Unmarshal(params, &ev) != nil || !ev.Context.AuxData.IsDefault {
			return
		}
		w.live[ev.Context.ID] = true
		w.events = append(w.events, DocumentEvent{Document: Document{
			Context: ev.Context.ID,
			Top:     ev.Context.AuxData.FrameID == w.p.targetID,
		}})
	case "Runtime.executionContextDestroyed":
		var ev struct {
			ID int `json:"executionContextId"`
		}
		if json.Unmarshal(params, &ev) == nil && w.live[ev.ID] {
			delete(w.live, ev.ID)
			w.events = append(w.events, DocumentEvent{Document: Document{Context: ev.ID}, Gone: true})
		}
	case "Runtime.executionContextsCleared":
		for id := range w.live {
			w.events = append(w.events, DocumentEvent{Document: Document{Context: id}, Gone: true})
		}
		clear(w.live)
	}
}

// EvaluateInDocument is Evaluate in a document's page world. It fails once
// the document is gone.
func (p *Page) EvaluateInDocument(ctx context.Context, doc int, expr string, out any) error {
	return p.evaluate(ctx, doc, expr, out)
}
