package browser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/coder/websocket"
)

// ErrDisconnected is returned by calls on a browser whose connection is gone
// (closed, crashed or killed). The Manager relaunches it on the next NewPage.
var ErrDisconnected = errors.New("browser: connection to the browser closed")

// errDetached is returned by calls on a target that went away (closed or
// crashed) while they were in flight.
var errDetached = errors.New("browser: target closed")

// cdpError is an error answer to a DevTools protocol command.
type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data"`
}

func (e *cdpError) Error() string {
	if e.Data != "" {
		return fmt.Sprintf("%s (%s)", e.Message, e.Data)
	}
	return e.Message
}

// transport carries whole protocol messages.
type transport interface {
	send(msg []byte) error
	recv() ([]byte, error)
	close() error
}

// pipeTransport is --remote-debugging-pipe: the browser reads NUL-terminated
// messages on fd 3 and writes them on fd 4.
type pipeTransport struct {
	w  *os.File
	rf *os.File
	r  *bufio.Reader
}

func newPipeTransport(w, r *os.File) *pipeTransport {
	return &pipeTransport{w: w, rf: r, r: bufio.NewReaderSize(r, 1<<16)}
}

func (t *pipeTransport) send(msg []byte) error {
	_, err := t.w.Write(append(msg, 0))
	return err
}

func (t *pipeTransport) recv() ([]byte, error) {
	msg, err := t.r.ReadBytes(0)
	if err != nil {
		return nil, err
	}
	return msg[:len(msg)-1], nil
}

func (t *pipeTransport) close() error {
	return errors.Join(t.w.Close(), t.rf.Close())
}

// wsTransport is a remote browser's DevTools WebSocket.
type wsTransport struct{ c *websocket.Conn }

func (t wsTransport) send(msg []byte) error {
	return t.c.Write(context.Background(), websocket.MessageText, msg)
}

func (t wsTransport) recv() ([]byte, error) {
	_, msg, err := t.c.Read(context.Background())
	return msg, err
}

func (t wsTransport) close() error { return t.c.CloseNow() }

// session receives the events of one protocol session ("" is the browser).
// Both methods run on the connection's read loop and must not block.
type session interface {
	event(method string, params json.RawMessage)
	detached()
}

type pendingCall struct {
	session string
	reply   chan reply
}

type reply struct {
	result json.RawMessage
	err    error
}

// conn is a DevTools protocol connection with flattened target sessions.
type conn struct {
	t   transport
	wmu sync.Mutex

	mu       sync.Mutex
	nextID   int64
	pending  map[int64]pendingCall
	sessions map[string]session
	done     chan struct{}
}

func newConn(t transport) *conn {
	c := &conn{
		t:        t,
		pending:  map[int64]pendingCall{},
		sessions: map[string]session{},
		done:     make(chan struct{}),
	}
	go c.readLoop()
	return c
}

type outbound struct {
	ID        int64  `json:"id"`
	SessionID string `json:"sessionId,omitempty"`
	Method    string `json:"method"`
	Params    any    `json:"params,omitempty"`
}

type inbound struct {
	ID        int64           `json:"id"`
	SessionID string          `json:"sessionId"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
	Result    json.RawMessage `json:"result"`
	Error     *cdpError       `json:"error"`
}

func (c *conn) readLoop() {
	for {
		raw, err := c.t.recv()
		if err != nil {
			c.shutdown()
			return
		}
		var msg inbound
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}
		if msg.ID != 0 {
			c.mu.Lock()
			call, ok := c.pending[msg.ID]
			delete(c.pending, msg.ID)
			c.mu.Unlock()
			if ok {
				if msg.Error != nil {
					call.reply <- reply{err: msg.Error}
				} else {
					call.reply <- reply{result: msg.Result}
				}
			}
			continue
		}
		c.mu.Lock()
		s := c.sessions[msg.SessionID]
		c.mu.Unlock()
		if s != nil {
			s.event(msg.Method, msg.Params)
		}
		if msg.Method == "Target.detachedFromTarget" {
			var p struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(msg.Params, &p) == nil && p.SessionID != "" {
				c.drop(p.SessionID)
			}
		}
	}
}

// drop forgets a detached session and fails the calls it had in flight,
// which the browser will never answer.
func (c *conn) drop(sessionID string) {
	c.mu.Lock()
	s := c.sessions[sessionID]
	delete(c.sessions, sessionID)
	for id, call := range c.pending {
		if call.session == sessionID {
			call.reply <- reply{err: errDetached}
			delete(c.pending, id)
		}
	}
	c.mu.Unlock()
	if s != nil {
		s.detached()
	}
}

func (c *conn) shutdown() {
	c.mu.Lock()
	sessions := c.sessions
	c.sessions = map[string]session{}
	for id, call := range c.pending {
		call.reply <- reply{err: ErrDisconnected}
		delete(c.pending, id)
	}
	close(c.done)
	c.mu.Unlock()
	c.t.close()
	for _, s := range sessions {
		s.detached()
	}
}

func (c *conn) closed() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

// on routes a session's events to s until the session detaches.
func (c *conn) on(sessionID string, s session) {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.done:
		go s.detached()
	default:
		c.sessions[sessionID] = s
	}
}

// call sends a command and decodes its result into result (when not nil).
func (c *conn) call(ctx context.Context, sessionID, method string, params, result any) error {
	c.mu.Lock()
	select {
	case <-c.done:
		c.mu.Unlock()
		return ErrDisconnected
	default:
	}
	c.nextID++
	id := c.nextID
	ch := make(chan reply, 1)
	c.pending[id] = pendingCall{session: sessionID, reply: ch}
	c.mu.Unlock()

	msg, err := json.Marshal(outbound{ID: id, SessionID: sessionID, Method: method, Params: params})
	if err != nil {
		c.forget(id)
		return err
	}
	c.wmu.Lock()
	err = c.t.send(msg)
	c.wmu.Unlock()
	if err != nil {
		c.forget(id)
		return fmt.Errorf("%s: %w", method, ErrDisconnected)
	}

	select {
	case r := <-ch:
		if r.err != nil {
			if _, ok := r.err.(*cdpError); ok {
				return fmt.Errorf("browser: %s: %w", method, r.err)
			}
			return fmt.Errorf("%s: %w", method, r.err)
		}
		if result != nil && len(r.result) > 0 {
			return json.Unmarshal(r.result, result)
		}
		return nil
	case <-ctx.Done():
		c.forget(id)
		return ctx.Err()
	}
}

func (c *conn) forget(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// step is one command of a setup sequence.
type step struct {
	method string
	params any
}

// run sends steps in order on a session and stops at the first that fails;
// a Runtime.evaluate that throws fails.
func (c *conn) run(ctx context.Context, sessionID string, steps []step) error {
	for _, s := range steps {
		var res struct {
			ExceptionDetails *struct {
				Text      string `json:"text"`
				Exception *struct {
					Description string `json:"description"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if err := c.call(ctx, sessionID, s.method, s.params, &res); err != nil {
			return err
		}
		if d := res.ExceptionDetails; d != nil {
			msg := d.Text
			if d.Exception != nil && d.Exception.Description != "" {
				msg = d.Exception.Description
			}
			return fmt.Errorf("browser: %s: %s", s.method, msg)
		}
	}
	return nil
}
