package safefetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync"
	"testing"
)

// publicIP stands for a public address; the test dialer connects it to the
// local test server.
const publicIP = "93.184.216.34"

// testClient resolves every hostname to publicIP and dials publicIP on the
// test server, recording the addresses dialed.
type testClient struct {
	*Client
	resolver *fakeResolver
	mu       sync.Mutex
	dialed   []string
}

func newTestClient(t *testing.T, server *httptest.Server) *testClient {
	t.Helper()
	tc := &testClient{resolver: resolveTo(publicIP)}
	tc.Client = &Client{Resolver: tc.resolver}
	_, serverPort, _ := net.SplitHostPort(server.Listener.Addr().String())
	tc.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		tc.mu.Lock()
		tc.dialed = append(tc.dialed, address)
		tc.mu.Unlock()
		if address != net.JoinHostPort(publicIP, serverPort) {
			return nil, fmt.Errorf("test dialer: unexpected address %s", address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	return tc
}

func (tc *testClient) dialedAddrs() []string {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return append([]string(nil), tc.dialed...)
}

// publicURL is the test server under a public-looking name.
func publicURL(server *httptest.Server, path string) string {
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	return "http://public.test:" + port + path
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestGetSendsHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s|%s|%s|%s", r.Method, r.Host, r.URL.RequestURI(), r.UserAgent(), r.Header.Get("Accept"))
	}))
	defer server.Close()
	c := newTestClient(t, server)

	resp, err := c.Get(context.Background(), publicURL(server, "/page?q=1"))
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	want := "GET public.test:" + port + "|/page?q=1|LinkVault (Server-Side Fetch)|*/*"
	if got := readBody(t, resp); got != want {
		t.Fatalf("server saw %q, want %q", got, want)
	}
}

func TestGetFollowsRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var n int
		if _, err := fmt.Sscanf(r.URL.Path, "/hop/%d", &n); err == nil && n > 0 {
			// Relative, absolute-path and absolute redirects.
			switch n % 3 {
			case 0:
				http.Redirect(w, r, fmt.Sprintf("%d", n-1), http.StatusFound)
			case 1:
				http.Redirect(w, r, fmt.Sprintf("/hop/%d", n-1), http.StatusMovedPermanently)
			default:
				w.Header().Set("Location", fmt.Sprintf("http://%s/hop/%d", r.Host, n-1))
				w.WriteHeader(http.StatusTemporaryRedirect)
			}
			return
		}
		fmt.Fprint(w, "landed at "+r.URL.Path)
	}))
	defer server.Close()
	c := newTestClient(t, server)

	resp, err := c.Get(context.Background(), publicURL(server, "/hop/5"))
	if err != nil {
		t.Fatal(err)
	}
	if got := readBody(t, resp); got != "landed at /hop/0" {
		t.Fatalf("body = %q", got)
	}
	if n := len(c.resolver.calls()); n < 6 {
		t.Fatalf("%d lookups for 6 hops; every hop must be checked", n)
	}

	_, err = c.Get(context.Background(), publicURL(server, "/hop/6"))
	if err == nil || err.Error() != "Fetch redirected too many times." {
		t.Fatalf("6 redirects: err = %v", err)
	}
}

func TestGetReturnsRedirectWithoutLocation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/not-modified" {
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusMultipleChoices)
		fmt.Fprint(w, "choices")
	}))
	defer server.Close()
	c := newTestClient(t, server)

	resp, err := c.Get(context.Background(), publicURL(server, "/"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusMultipleChoices || readBody(t, resp) != "choices" {
		t.Fatalf("got %d", resp.StatusCode)
	}
}

func TestGetBlocksUnsafeRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", r.URL.Query().Get("to"))
		w.WriteHeader(http.StatusFound)
	}))
	defer server.Close()

	for to, want := range map[string]string{
		"http://127.0.0.1/":                msgBlockedIP,
		"http://169.254.169.254/latest":    msgBlockedIP,
		"http://localhost:3000/api":        msgBlockedHostname,
		"http://[::1]/":                    msgBlockedHostname,
		"http://0x7f.1/":                   msgBlockedIP,
		"file:///etc/passwd":               msgProtocol,
		"gopher://public.test/":            msgProtocol,
		"http://meilisearch:7700/indexes":  msgBlockedHostname,
		"http://metadata.google.internal/": msgBlockedHostname,
		`\\localhost\x`:                    msgBlockedHostname,
		`http:\\127.0.0.1\x`:               msgBlockedIP,
		"///10.0.0.1/":                     msgBlockedIP,
	} {
		c := newTestClient(t, server)
		_, err := c.Get(context.Background(), publicURL(server, "/?to="+url.QueryEscape(to)))
		if got := unsafeMessage(err); got != want {
			t.Errorf("redirect to %s: err = %v, want %q", to, err, want)
		}
		if dialed := c.dialedAddrs(); len(dialed) != 1 {
			t.Errorf("redirect to %s: dialed %q, want only the first hop", to, dialed)
		}
	}
}

func TestGetChecksTheFirstURL(t *testing.T) {
	c := &Client{Resolver: resolveTo(publicIP)}
	c.Dial = func(context.Context, string, string) (net.Conn, error) {
		t.Error("dialed an unsafe URL")
		return nil, errors.New("unexpected dial")
	}
	for raw, want := range map[string]string{
		"http://127.0.0.1:3000/": msgBlockedIP,
		"http://localhost/":      msgBlockedHostname,
		"ftp://public.test/":     msgProtocol,
	} {
		_, err := c.Get(context.Background(), raw)
		if got := unsafeMessage(err); got != want {
			t.Errorf("Get(%q) err = %v, want %q", raw, err, want)
		}
	}
	if _, err := c.Get(context.Background(), "not a url"); !errors.Is(err, ErrInvalidURL) {
		t.Errorf("Get(invalid) err = %v", err)
	}
}

// A hostname that passes the URL check with a public address and resolves to
// an internal one when connecting is refused at connection time.
func TestGetBlocksDNSRebinding(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("request reached the server")
	}))
	defer server.Close()
	c := newTestClient(t, server)
	c.resolver.answer = func(_ string, call int) ([]netip.Addr, error) {
		if call == 1 {
			return []netip.Addr{netip.MustParseAddr(publicIP)}, nil
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}

	_, err := c.Get(context.Background(), publicURL(server, "/"))
	if got := unsafeMessage(err); got != msgBlockedIP {
		t.Fatalf("err = %v, want UnsafeURLError %q", err, msgBlockedIP)
	}
	if dialed := c.dialedAddrs(); len(dialed) != 0 {
		t.Fatalf("dialed %q", dialed)
	}
	if n := len(c.resolver.calls()); n != 2 {
		t.Fatalf("%d lookups, want 2 (URL check, connection)", n)
	}
}

func TestGetConnectsToCheckedIPLiteral(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "ok")
	}))
	defer server.Close()
	c := newTestClient(t, server)
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())

	resp, err := c.Get(context.Background(), "http://"+publicIP+":"+port+"/")
	if err != nil {
		t.Fatal(err)
	}
	if readBody(t, resp) != "ok" {
		t.Fatal("unexpected body")
	}
	if calls := c.resolver.calls(); len(calls) != 0 {
		t.Fatalf("looked up %q for an IP literal", calls)
	}
}

func TestGetAllowPrivateNetworkAccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			_, port, _ := net.SplitHostPort(r.Host)
			http.Redirect(w, r, "http://localhost:"+port+"/final", http.StatusFound)
			return
		}
		fmt.Fprint(w, "private ok")
	}))
	defer server.Close()
	c := &Client{AllowPrivateNetworkAccess: true}

	resp, err := c.Get(context.Background(), server.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	if got := readBody(t, resp); got != "private ok" {
		t.Fatalf("body = %q", got)
	}
}

func TestGetTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "secure")
	}))
	defer server.Close()

	if _, err := (&Client{AllowPrivateNetworkAccess: true}).Get(context.Background(), server.URL); err == nil {
		t.Fatal("self-signed certificate accepted without InsecureTLS")
	}
	resp, err := (&Client{AllowPrivateNetworkAccess: true, InsecureTLS: true}).Get(context.Background(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if readBody(t, resp) != "secure" {
		t.Fatal("unexpected body")
	}
}

func TestGetThroughProxy(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := http.Request{Header: http.Header{"Authorization": {r.Header.Get("Proxy-Authorization")}}}
		user, pass, _ := auth.BasicAuth()
		fmt.Fprintf(w, "%s|%s|%s:%s", r.URL.String(), r.UserAgent(), user, pass)
	}))
	defer proxy.Close()

	env := map[string]string{"PROXY": proxy.URL, "PROXY_USERNAME": "bob", "PROXY_PASSWORD": "s3cret"}
	c := FromEnv(func(k string) string { return env[k] })
	r := resolveTo(publicIP)
	c.Resolver = r

	resp, err := c.Get(context.Background(), "http://public.test/page")
	if err != nil {
		t.Fatal(err)
	}
	want := "http://public.test/page|LinkVault (Server-Side Fetch)|bob:s3cret"
	if got := readBody(t, resp); got != want {
		t.Fatalf("proxy saw %q, want %q", got, want)
	}
	// The URL check still applies through the proxy.
	if got := unsafeMessage(c.CheckURL(context.Background(), "http://127.0.0.1/")); got != msgBlockedIP {
		t.Fatalf("through proxy: %q", got)
	}
	if _, err := c.Get(context.Background(), "http://localhost/"); unsafeMessage(err) != msgBlockedHostname {
		t.Fatalf("through proxy: err = %v", err)
	}
}

func TestFromEnv(t *testing.T) {
	for _, tc := range []struct {
		env                    map[string]string
		private, insecure, err bool
	}{
		{env: map[string]string{}},
		{env: map[string]string{"ALLOW_PRIVATE_NETWORK_ACCESS": "true"}, private: true},
		{env: map[string]string{"ALLOW_PRIVATE_NETWORK_ACCESS": "1"}},
		{env: map[string]string{"ALLOW_INSECURE_TLS": "true"}, insecure: true},
		{env: map[string]string{"IGNORE_UNAUTHORIZED_CA": "true"}, insecure: true},
		{env: map[string]string{"PROXY": "not a url"}, err: true},
	} {
		c := FromEnv(func(k string) string { return tc.env[k] })
		if c.AllowPrivateNetworkAccess != tc.private || c.InsecureTLS != tc.insecure {
			t.Errorf("FromEnv(%v) = private %v, insecure %v", tc.env, c.AllowPrivateNetworkAccess, c.InsecureTLS)
		}
		if _, err := c.Get(context.Background(), "ftp://x/"); errors.Is(err, ErrInvalidURL) != tc.err {
			t.Errorf("FromEnv(%v): Get err = %v", tc.env, err)
		}
	}
}
