package ssrfproxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
)

// publicIP stands for a public address; the test dialer connects it to the
// local test server.
const publicIP = "93.184.216.34"

// resolver answers from a script: each lookup of a name takes the next
// answer, repeating the last one.
type resolver struct {
	mu      sync.Mutex
	answers map[string][]string
}

func (r *resolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	answers := r.answers[host]
	if len(answers) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	answer := answers[0]
	if len(answers) > 1 {
		r.answers[host] = answers[1:]
	}
	return []netip.Addr{netip.MustParseAddr(answer)}, nil
}

// harness is a proxy whose client resolves names from a script and whose
// dialer reaches the test server for publicIP and nothing else, recording
// every address dialed.
type harness struct {
	proxy  *Proxy
	url    string
	mu     sync.Mutex
	dialed []string
}

func newHarness(t *testing.T, target net.Addr, answers map[string][]string, configure func(*safefetch.Client), configureProxy ...func(*Proxy)) *harness {
	t.Helper()
	h := &harness{}
	_, targetPort, _ := net.SplitHostPort(target.String())
	c := &safefetch.Client{Resolver: &resolver{answers: answers}}
	c.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		h.mu.Lock()
		h.dialed = append(h.dialed, address)
		h.mu.Unlock()
		if address == net.JoinHostPort(publicIP, targetPort) {
			address = target.String()
		} else if !c.AllowPrivateNetworkAccess && c.Proxy == nil {
			return nil, fmt.Errorf("test dialer: unexpected address %s", address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	if configure != nil {
		configure(c)
	}
	h.proxy = New(c)
	for _, f := range configureProxy {
		f(h.proxy)
	}
	t.Cleanup(func() { h.proxy.Close() })
	u, err := h.proxy.URL(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	h.url = u
	return h
}

func (h *harness) dialedAddrs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.dialed)
}

func (h *harness) client(tlsConfig *tls.Config) *http.Client {
	proxyURL, _ := url.Parse(h.url)
	return &http.Client{Transport: &http.Transport{
		Proxy:             http.ProxyURL(proxyURL),
		TLSClientConfig:   tlsConfig,
		DisableKeepAlives: true,
	}}
}

// connect sends a raw CONNECT for authority and returns the proxy's status
// code and the open connection.
func (h *harness) connect(t *testing.T, authority string) (int, net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(h.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", authority, authority)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, conn, br
}

func get(t *testing.T, c *http.Client, rawURL string) (int, string) {
	t.Helper()
	resp, err := c.Get(rawURL)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func echoHost(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintf(w, "%s %s %s", r.Method, r.Host, r.URL.RequestURI())
}

func port(a net.Addr) string {
	_, p, _ := net.SplitHostPort(a.String())
	return p
}

func TestPlainHTTPKeepsHostAndPinsTheCheckedAddress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(echoHost))
	defer server.Close()
	h := newHarness(t, server.Listener.Addr(), map[string][]string{"public.test": {publicIP}}, nil)

	target := "public.test:" + port(server.Listener.Addr())
	status, body := get(t, h.client(nil), "http://"+target+"/page?q=1")
	if status != http.StatusOK || body != "GET "+target+" /page?q=1" {
		t.Fatalf("got %d %q, want 200 with the original Host and path", status, body)
	}
	if want := []string{net.JoinHostPort(publicIP, port(server.Listener.Addr()))}; !slices.Equal(h.dialedAddrs(), want) {
		t.Errorf("dialed %q, want %q", h.dialedAddrs(), want)
	}
}

func TestConnectTunnelsTLSEndToEnd(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(echoHost))
	defer server.Close()
	// The test certificate is valid for example.com.
	h := newHarness(t, server.Listener.Addr(), map[string][]string{"example.com": {publicIP}}, nil)
	tlsConfig := server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()

	target := "example.com:" + port(server.Listener.Addr())
	status, body := get(t, h.client(tlsConfig), "https://"+target+"/secure")
	if status != http.StatusOK || body != "GET "+target+" /secure" {
		t.Fatalf("got %d %q, want 200 through the tunnel", status, body)
	}
}

func TestBlocksInternalTargets(t *testing.T) {
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("internal server reached: %s %s", r.Method, r.URL)
	}))
	defer internal.Close()
	h := newHarness(t, internal.Listener.Addr(), map[string][]string{"internal.test": {"10.0.0.5"}}, nil)
	p := port(internal.Listener.Addr())

	for _, target := range []string{"127.0.0.1:" + p, "localhost:" + p, "internal.test:" + p, "[::1]:" + p, "metadata:" + p} {
		if status, _ := get(t, h.client(nil), "http://"+target+"/"); status != http.StatusForbidden {
			t.Errorf("GET http://%s/: status %d, want 403", target, status)
		}
		if status, _, _ := h.connect(t, target); status != http.StatusForbidden {
			t.Errorf("CONNECT %s: status %d, want 403", target, status)
		}
	}
	if dialed := h.dialedAddrs(); len(dialed) != 0 {
		t.Errorf("dialed %q for blocked targets", dialed)
	}
}

func TestRejectsNonProxyRequests(t *testing.T) {
	h := newHarness(t, &net.TCPAddr{}, nil, nil)
	resp, err := http.Get(h.url + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("origin-form request: status %d, want 400", resp.StatusCode)
	}
}

// A name that first resolves to a public address and then to an internal
// one must not let any connection reach the internal address: the proxy
// resolves once per connection and dials what it checked.
func TestDNSRebindingCantReachThePrivateAddress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(echoHost))
	defer server.Close()
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(echoHost))
	defer tlsServer.Close()

	for name, tc := range map[string]struct {
		server *httptest.Server
		scheme string
		host   string
	}{
		"http":    {server, "http", "rebind.test"},
		"connect": {tlsServer, "https", "example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, tc.server.Listener.Addr(), map[string][]string{tc.host: {publicIP, "10.0.0.5"}}, nil)
			// A pooled origin connection stays on the address checked
			// first; make every request open (and resolve) anew.
			h.proxy.transport.DisableKeepAlives = true
			var tlsConfig *tls.Config
			if tc.scheme == "https" {
				tlsConfig = tc.server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
			}
			target := tc.scheme + "://" + tc.host + ":" + port(tc.server.Listener.Addr()) + "/"

			if status, _ := get(t, h.client(tlsConfig), target); status != http.StatusOK {
				t.Errorf("first request: status %d, want 200 (public answer)", status)
			}
			if tc.scheme == "http" {
				if status, _ := get(t, h.client(nil), target); status != http.StatusForbidden {
					t.Errorf("second request: status %d, want 403 (private answer)", status)
				}
			} else if status, _, _ := h.connect(t, tc.host+":"+port(tc.server.Listener.Addr())); status != http.StatusForbidden {
				t.Errorf("second CONNECT: status %d, want 403 (private answer)", status)
			}
			for _, addr := range h.dialedAddrs() {
				if strings.HasPrefix(addr, "10.0.0.5") {
					t.Errorf("dialed the private address %s", addr)
				}
			}
		})
	}
}

func TestAllowPrivateNetworkAccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(echoHost))
	defer server.Close()
	h := newHarness(t, server.Listener.Addr(), nil, func(c *safefetch.Client) { c.AllowPrivateNetworkAccess = true })

	status, body := get(t, h.client(nil), server.URL+"/x")
	if status != http.StatusOK || !strings.HasSuffix(body, "/x") {
		t.Fatalf("got %d %q, want the private server's answer", status, body)
	}
}

// With an upstream PROXY the proxy checks the host, then hands the request
// (or tunnel) to the upstream proxy with the configured credentials.
func TestChainsThroughTheUpstreamProxy(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.Host+" "+r.Header.Get("Proxy-Authorization"))
		mu.Unlock()
		if r.Method != http.MethodConnect {
			fmt.Fprint(w, "via upstream")
			return
		}
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 200 OK\r\n\r\ntunneled")
		buf.Flush()
	}))
	defer upstream.Close()
	upstreamURL, _ := url.Parse(upstream.URL)
	upstreamURL.User = url.UserPassword("user", "secret")
	h := newHarness(t, &net.TCPAddr{}, map[string][]string{"public.test": {publicIP}, "internal.test": {"10.0.0.5"}},
		func(c *safefetch.Client) { c.Proxy = upstreamURL })

	if status, body := get(t, h.client(nil), "http://public.test/page"); status != http.StatusOK || body != "via upstream" {
		t.Errorf("plain HTTP: got %d %q, want the upstream's answer", status, body)
	}
	status, _, br := h.connect(t, "public.test:443")
	if status != http.StatusOK {
		t.Fatalf("CONNECT: status %d, want 200", status)
	}
	if got, _ := io.ReadAll(br); string(got) != "tunneled" {
		t.Errorf("tunnel carried %q, want the upstream's bytes", got)
	}
	if status, _ := get(t, h.client(nil), "http://internal.test/"); status != http.StatusForbidden {
		t.Errorf("plain HTTP to an internal host: status %d, want 403", status)
	}
	if status, _, _ := h.connect(t, "internal.test:443"); status != http.StatusForbidden {
		t.Errorf("CONNECT to an internal host: status %d, want 403", status)
	}

	auth := "Basic dXNlcjpzZWNyZXQ="
	want := []string{"GET public.test " + auth, "CONNECT public.test:443 " + auth}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(seen, want) {
		t.Errorf("upstream saw %q, want %q", seen, want)
	}
}

func shortIdle(p *Proxy) { p.idleTimeout = 200 * time.Millisecond }

func (h *harness) openTunnels() int {
	h.proxy.mu.Lock()
	defer h.proxy.mu.Unlock()
	return len(h.proxy.tunnels)
}

// A target that accepts and then neither reads nor closes must not keep
// tunnels (and their goroutines) alive after the client has gone.
func TestTunnelsEndWhenTheTargetStalls(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var held sync.WaitGroup
	stalled := make(chan net.Conn, 100)
	held.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			stalled <- conn
		}
	})
	defer func() {
		ln.Close()
		held.Wait()
		close(stalled)
		for conn := range stalled {
			conn.Close()
		}
	}()
	h := newHarness(t, ln.Addr(), map[string][]string{"stall.test": {publicIP}}, nil, shortIdle)
	baseline := runtime.NumGoroutine()

	for range 20 {
		status, conn, _ := h.connect(t, "stall.test:"+port(ln.Addr()))
		if status != http.StatusOK {
			t.Fatalf("CONNECT: status %d, want 200", status)
		}
		conn.Write([]byte("hello"))
		conn.Close()
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.openTunnels() > 0 || runtime.NumGoroutine() > baseline+2 {
		if time.Now().After(deadline) {
			t.Fatalf("%d tunnel conns and %d goroutines (baseline %d) left after the clients closed",
				h.openTunnels(), runtime.NumGoroutine(), baseline)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The idle timeout counts traffic either way: a download the client sends
// nothing during outlasts it.
func TestBusyTunnelOutlivesTheIdleTimeout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		for i := range 10 {
			fmt.Fprintf(conn, "chunk%d;", i)
			time.Sleep(60 * time.Millisecond)
		}
	}()
	h := newHarness(t, ln.Addr(), map[string][]string{"stream.test": {publicIP}}, nil, shortIdle)

	status, _, br := h.connect(t, "stream.test:"+port(ln.Addr()))
	if status != http.StatusOK {
		t.Fatalf("CONNECT: status %d, want 200", status)
	}
	got, _ := io.ReadAll(br)
	if want := "chunk0;chunk1;chunk2;chunk3;chunk4;chunk5;chunk6;chunk7;chunk8;chunk9;"; string(got) != want {
		t.Errorf("tunnel carried %q, want %q", got, want)
	}
}
