package safefetch

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"
)

const (
	userAgent    = "LinkVault (Server-Side Fetch)"
	maxRedirects = 5
)

// Client fetches URLs with the SSRF checks of CheckURL. Configure it before
// the first request; the zero value is ready to use (system resolver,
// private networks blocked, TLS verified, no proxy).
type Client struct {
	// Resolver looks up hostnames, for the URL check and when connecting;
	// nil means net.DefaultResolver.
	Resolver Resolver
	// AllowPrivateNetworkAccess (ALLOW_PRIVATE_NETWORK_ACCESS=true) turns
	// the address checks off; the http(s)-only rule stays.
	AllowPrivateNetworkAccess bool
	// InsecureTLS (ALLOW_INSECURE_TLS or IGNORE_UNAUTHORIZED_CA =true) skips
	// certificate verification of direct connections. It doesn't apply
	// through a proxy.
	InsecureTLS bool
	// Proxy (PROXY, with PROXY_USERNAME/PROXY_PASSWORD) carries every
	// request: http(s) or socks5(h). The proxy itself resolves and connects,
	// so only the URL checks apply then.
	Proxy *url.URL
	// Dial opens the connections: to addresses that passed the checks, or
	// to the proxy. nil means a plain net.Dialer; tests point it at local
	// servers.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// UserAgent replaces "LinkVault (Server-Side Fetch)", for checks that
	// sites answer differently when they don't see a browser.
	UserAgent string

	// proxyErr is an unparsable PROXY, which fails every request.
	proxyErr error

	once sync.Once
	http *http.Client
}

// ProxyURL is the upstream proxy requests go through (nil for none), or the
// error of an unparsable PROXY, for code that connects on the client's
// behalf.
func (c *Client) ProxyURL() (*url.URL, error) { return c.Proxy, c.proxyErr }

// Default is configured from the environment at startup.
var Default = FromEnv(os.Getenv)

// FromEnv configures a client from the environment variables named on its
// fields.
func FromEnv(getenv func(string) string) *Client {
	c := &Client{
		AllowPrivateNetworkAccess: getenv("ALLOW_PRIVATE_NETWORK_ACCESS") == "true",
		InsecureTLS:               getenv("ALLOW_INSECURE_TLS") == "true" || getenv("IGNORE_UNAUTHORIZED_CA") == "true",
	}
	if raw := getenv("PROXY"); raw != "" {
		proxy, err := url.Parse(raw)
		if err != nil || proxy.Scheme == "" || proxy.Host == "" {
			c.proxyErr = ErrInvalidURL
			return c
		}
		if username := getenv("PROXY_USERNAME"); username != "" {
			proxy.User = url.UserPassword(username, getenv("PROXY_PASSWORD"))
		}
		c.Proxy = proxy
	}
	return c
}

func (c *Client) client() *http.Client {
	c.once.Do(func() {
		dial := c.Dial
		if dial == nil {
			dial = (&net.Dialer{}).DialContext
		}
		// Node speaks HTTP/1.1 only and sets no timeouts; callers bound
		// requests with their context.
		transport := &http.Transport{
			DialContext:     dial,
			MaxIdleConns:    100,
			IdleConnTimeout: 90 * time.Second,
		}
		switch {
		case c.Proxy != nil:
			transport.Proxy = http.ProxyURL(c.Proxy)
		case c.AllowPrivateNetworkAccess:
			transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: c.InsecureTLS}
		default:
			transport.DialContext = c.safeDial(dial)
			transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: c.InsecureTLS}
		}
		c.http = &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	})
	return c.http
}

// safeDial checks the address actually connected to, so a hostname can't
// pass the URL check with a public address and then resolve to an internal
// one (DNS rebinding).
func (c *Client) safeDial(dial func(ctx context.Context, network, address string) (net.Conn, error)) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		addrs, err := c.resolve(ctx, host)
		if err != nil {
			return nil, err
		}
		var firstErr error
		for _, addr := range addrs {
			conn, err := dial(ctx, network, net.JoinHostPort(addr.String(), port))
			if err == nil {
				return conn, nil
			}
			if firstErr == nil {
				firstErr = err
			}
		}
		return nil, firstErr
	}
}

// Get is a GET of rawURL following up to 5 redirects, each hop
// checked like CheckURL, with the User-Agent "LinkVault (Server-Side
// Fetch)". A 3xx response without Location is returned as is. The caller
// closes the body; there is no timeout or size limit beyond ctx.
func (c *Client) Get(ctx context.Context, rawURL string) (*http.Response, error) {
	return c.do(ctx, http.MethodGet, rawURL)
}

// Head is a HEAD of rawURL with Get's checks and redirects.
func (c *Client) Head(ctx context.Context, rawURL string) (*http.Response, error) {
	return c.do(ctx, http.MethodHead, rawURL)
}

func (c *Client) do(ctx context.Context, method, rawURL string) (*http.Response, error) {
	if c.proxyErr != nil {
		return nil, c.proxyErr
	}
	current := rawURL
	for range maxRedirects + 1 {
		u, err := c.checkURL(ctx, current)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
		if err != nil {
			return nil, err
		}
		if c.UserAgent != "" {
			req.Header.Set("User-Agent", c.UserAgent)
		} else {
			req.Header.Set("User-Agent", userAgent)
		}
		req.Header.Set("Accept", "*/*")
		resp, err := c.client().Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 300 || resp.StatusCode >= 400 {
			return resp, nil
		}
		location := resp.Header.Get("Location")
		if location == "" {
			return resp, nil
		}
		// Not drained: a redirect body can be endless.
		resp.Body.Close()
		next, err := ResolveReference(u, location)
		if err != nil {
			return nil, err
		}
		current = next.String()
	}
	return nil, errors.New("Fetch redirected too many times.")
}
