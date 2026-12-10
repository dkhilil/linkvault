// Package ssrfproxy is a localhost-only forward proxy that pins every
// outbound connection to an IP that has just passed the SSRF checks of a
// safefetch.Client.
//
// Programs that do their own DNS resolution and fetching (the headless
// browser, archivers) could otherwise have a hostname pass a separate check
// and then resolve to an internal address when they connect (DNS rebinding).
// Pointed at this proxy, they can't: the proxy resolves the host once, checks
// every address and connects to exactly those addresses. For HTTPS (and
// WebSockets, which Chromium always tunnels) the TLS session stays end to end
// through the CONNECT tunnel, so certificates and SNI are unaffected; only
// the IP the socket lands on is constrained.
package ssrfproxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
	"golang.org/x/net/proxy"
)

// connectTimeout bounds opening a connection to the target (or through the
// upstream proxy).
const connectTimeout = 15 * time.Second

// Proxy is the forward proxy. The zero value is not usable; call New.
type Proxy struct {
	c *safefetch.Client
	// idleTimeout closes a tunnel without traffic either way, and bounds
	// how long one direction may go on after the other ended.
	idleTimeout time.Duration

	mu        sync.Mutex
	url       string
	srv       *http.Server
	transport *http.Transport
	rp        *httputil.ReverseProxy
	tunnels   map[net.Conn]struct{}
	closed    bool
}

// New returns a proxy enforcing c's rules: its resolver, its
// ALLOW_PRIVATE_NETWORK_ACCESS and its upstream PROXY, which the proxy
// chains through as c does for its own requests. Configure c before the
// first URL call.
func New(c *safefetch.Client) *Proxy {
	// The TS proxy's socket timeout: 15 seconds of inactivity.
	return &Proxy{c: c, idleTimeout: connectTimeout, tunnels: map[net.Conn]struct{}{}}
}

// URL starts the listener on 127.0.0.1 (ephemeral port) on first use and
// returns "http://127.0.0.1:<port>". The proxy is shared for the life of the
// process.
func (p *Proxy) URL(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return "", net.ErrClosed
	}
	if p.url != "" {
		return p.url, nil
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("ssrfproxy: listen: %w", err)
	}
	p.transport = p.newTransport()
	p.rp = &httputil.ReverseProxy{
		// The browser speaks to the target as if directly: keep the request
		// as it came (absolute URL, Host) and add no X-Forwarded-* headers.
		Rewrite:      func(*httputil.ProxyRequest) {},
		Transport:    p.transport,
		ErrorHandler: p.fail,
		ErrorLog:     log.New(io.Discard, "", 0),
	}
	p.srv = &http.Server{
		Handler:           p,
		ReadHeaderTimeout: time.Minute,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	go p.srv.Serve(ln)
	p.url = "http://" + ln.Addr().String()
	return p.url, nil
}

// CheckURL is the URL check of the client the proxy enforces, for callers
// that can't route through the proxy and have to check URLs themselves.
func (p *Proxy) CheckURL(ctx context.Context, rawURL string) error {
	return p.c.CheckURL(ctx, rawURL)
}

// Close stops the listener and drops every open connection and tunnel.
func (p *Proxy) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	if p.srv == nil {
		return nil
	}
	err := p.srv.Close()
	p.transport.CloseIdleConnections()
	for conn := range p.tunnels {
		conn.Close()
	}
	return err
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.serveConnect(w, r)
		return
	}
	// Plain HTTP forward-proxy requests arrive in absolute form
	// ("GET http://..."); anything else isn't meant for a proxy.
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "", http.StatusBadRequest)
		return
	}
	upstream, err := p.c.ProxyURL()
	if err != nil {
		p.fail(w, r, err)
		return
	}
	// Without an upstream proxy the transport's dialer checks the host as it
	// connects; through one, the upstream connects and only this check
	// applies, as for safefetch's own requests.
	if upstream != nil {
		if _, err := p.c.ResolveHost(r.Context(), r.URL.Hostname()); err != nil {
			p.fail(w, r, err)
			return
		}
	}
	p.rp.ServeHTTP(w, r)
}

func (p *Proxy) fail(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusBadGateway
	if unsafe := (*safefetch.UnsafeURLError)(nil); errors.As(err, &unsafe) {
		status = http.StatusForbidden
		slog.Debug("ssrfproxy: blocked", "host", r.Host, "err", err)
	}
	w.WriteHeader(status)
}

func (p *Proxy) newTransport() *http.Transport {
	t := &http.Transport{
		MaxIdleConns:    100,
		IdleConnTimeout: 90 * time.Second,
		// Pass bodies through as the origin encoded them.
		DisableCompression: true,
	}
	if upstream, _ := p.c.ProxyURL(); upstream != nil {
		t.Proxy = http.ProxyURL(upstream)
		t.DialContext = p.dialTimeout
		return t
	}
	t.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		addrs, err := p.c.ResolveHost(ctx, host)
		if err != nil {
			return nil, err
		}
		return p.dialAny(ctx, addrs, port)
	}
	return t
}

// HTTPS and any other tunneled protocol: check the host, connect, then
// relay raw bytes.
func (p *Proxy) serveConnect(w http.ResponseWriter, r *http.Request) {
	host, port, ok := splitAuthority(r.Host)
	if !ok {
		http.Error(w, "", http.StatusBadRequest)
		return
	}
	target, err := p.dialTarget(r.Context(), host, port)
	if err != nil {
		p.fail(w, r, err)
		return
	}
	client, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		target.Close()
		return
	}
	if !p.track(client, target) {
		client.Close()
		target.Close()
		return
	}
	go func() {
		defer p.untrack(client, target)
		if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		// Bytes the client sent right after the CONNECT request.
		if n := buf.Reader.Buffered(); n > 0 {
			head, _ := buf.Reader.Peek(n)
			target.SetWriteDeadline(time.Now().Add(p.idleTimeout))
			if _, err := target.Write(head); err != nil {
				return
			}
		}
		splice(client, target, p.idleTimeout)
	}()
}

func (p *Proxy) track(conns ...net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	for _, c := range conns {
		p.tunnels[c] = struct{}{}
	}
	return true
}

func (p *Proxy) untrack(conns ...net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range conns {
		c.Close()
		delete(p.tunnels, c)
	}
}

// splice relays both directions, passing a half-close on so a client that
// stops sending still gets the whole response. A tunnel without traffic
// either way for idle is closed; once one direction has ended, the other
// gets at most idle more, so a peer that neither reads nor closes can't hold
// the tunnel open.
func splice(a, b net.Conn, idle time.Duration) {
	var lastActive, finishBy atomic.Int64
	lastActive.Store(time.Now().UnixNano())
	done := make(chan struct{}, 2)
	relay := func(dst, src net.Conn) {
		defer func() { done <- struct{}{} }()
		buf := make([]byte, 32<<10)
		for {
			deadline := time.Now().Add(idle)
			if by := finishBy.Load(); by != 0 {
				deadline = time.Unix(0, by)
			}
			src.SetReadDeadline(deadline)
			n, err := src.Read(buf)
			if n > 0 {
				lastActive.Store(time.Now().UnixNano())
				dst.SetWriteDeadline(deadline)
				if _, err := dst.Write(buf[:n]); err != nil {
					dst.Close()
					return
				}
			}
			if err == nil {
				continue
			}
			// The other direction may be busy while this one is quiet.
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() && finishBy.Load() == 0 &&
				time.Since(time.Unix(0, lastActive.Load())) < idle {
				continue
			}
			break
		}
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		} else {
			dst.Close()
		}
	}
	go relay(a, b)
	go relay(b, a)
	<-done
	by := time.Now().Add(idle)
	finishBy.Store(by.UnixNano())
	a.SetDeadline(by)
	b.SetDeadline(by)
	<-done
}

// splitAuthority splits a CONNECT authority ("host:port" or "[::1]:port");
// the port defaults to 443.
func splitAuthority(authority string) (host, port string, ok bool) {
	host, port, err := net.SplitHostPort(authority)
	if err != nil {
		host, port = strings.TrimSuffix(strings.TrimPrefix(authority, "["), "]"), "443"
	}
	if port == "" {
		port = "443"
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || host == "" {
		return "", "", false
	}
	return host, port, true
}

// dialTarget connects to host:port the way the client's own requests
// would: to a checked address, or through the client's upstream proxy after
// the check.
func (p *Proxy) dialTarget(ctx context.Context, host, port string) (net.Conn, error) {
	upstream, err := p.c.ProxyURL()
	if err != nil {
		return nil, err
	}
	addrs, err := p.c.ResolveHost(ctx, host)
	if err != nil {
		return nil, err
	}
	if upstream == nil {
		return p.dialAny(ctx, addrs, port)
	}
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	return p.tunnel(ctx, upstream, net.JoinHostPort(host, port))
}

// dialAny connects to the first of the checked addresses that accepts.
func (p *Proxy) dialAny(ctx context.Context, addrs []netip.Addr, port string) (net.Conn, error) {
	var firstErr error
	for _, addr := range addrs {
		conn, err := p.dialTimeout(ctx, "tcp", net.JoinHostPort(addr.String(), port))
		if err == nil {
			return conn, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return nil, firstErr
}

func (p *Proxy) dialTimeout(ctx context.Context, network, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if p.c.Dial != nil {
		return p.c.Dial(ctx, network, address)
	}
	return (&net.Dialer{}).DialContext(ctx, network, address)
}

// contextDialer adapts dialTimeout for golang.org/x/net/proxy.
type contextDialer struct{ p *Proxy }

func (d contextDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(context.Background(), network, address)
}

func (d contextDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return d.p.dialTimeout(ctx, network, address)
}

// tunnel opens a connection to target through the upstream proxy: a SOCKS5
// CONNECT, or an HTTP CONNECT over plain TCP or TLS, as safefetch's
// transport does.
func (p *Proxy) tunnel(ctx context.Context, upstream *url.URL, target string) (net.Conn, error) {
	switch upstream.Scheme {
	case "socks5", "socks5h":
		d, err := proxy.FromURL(upstream, contextDialer{p})
		if err != nil {
			return nil, err
		}
		return d.(proxy.ContextDialer).DialContext(ctx, "tcp", target)
	case "http", "https":
	default:
		return nil, fmt.Errorf("ssrfproxy: unsupported proxy scheme %q", upstream.Scheme)
	}

	port := upstream.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[upstream.Scheme]
	}
	conn, err := p.dialTimeout(ctx, "tcp", net.JoinHostPort(upstream.Hostname(), port))
	if err != nil {
		return nil, err
	}
	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}
	if upstream.Scheme == "https" {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: upstream.Hostname()})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			conn.Close()
			return nil, err
		}
		conn = tlsConn
	}

	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if user := upstream.User; user != nil {
		password, _ := user.Password()
		req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user.Username()+":"+password)) + "\r\n"
	}
	if _, err := io.WriteString(conn, req+"\r\n"); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		conn.Close()
		return nil, err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		conn.Close()
		return nil, fmt.Errorf("ssrfproxy: upstream proxy answered CONNECT with %s", resp.Status)
	}
	conn.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: conn, r: br}, nil
	}
	return conn, nil
}

// bufferedConn is a tunnel whose first bytes were read along with the
// upstream proxy's CONNECT response.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.r.Read(b) }

func (c *bufferedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Conn.Close()
}
