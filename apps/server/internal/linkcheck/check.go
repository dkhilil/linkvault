// Package linkcheck tells whether a bookmarked page still exists (Checker),
// and Recheck acts on it for links without a reader view: the dead ones are
// deleted, the rest are queued for one.
package linkcheck

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
)

// Verdict is what a check found.
type Verdict int

const (
	// Alive: the page answered with a 2xx status.
	Alive Verdict = iota
	// Unsure: the page couldn't be judged (blocked, throttled, a server
	// error, a timeout...). Such links are kept.
	Unsure
	// Dead: the domain doesn't exist any more, the page is gone (HTTP 404 or
	// 410) or the server refuses connections.
	Dead
)

func (v Verdict) String() string {
	switch v {
	case Alive:
		return "alive"
	case Dead:
		return "dead"
	}
	return "unsure"
}

// Result is a check's verdict and why.
type Result struct {
	Verdict Verdict
	Reason  string
}

// browserUA is sent instead of the server-side fetch's own User-Agent: some
// sites answer 404 or 403 to anything that doesn't look like a browser.
const browserUA = "Mozilla/5.0 (X11; Linux aarch64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36"

// Checker checks pages with the server-side fetch's SSRF rules.
type Checker struct {
	// Fetch makes the requests; its UserAgent is set to a browser's.
	Fetch *safefetch.Client
	// Resolver tells a domain that doesn't exist from a failing lookup; nil
	// means net.DefaultResolver.
	Resolver safefetch.Resolver
	// Timeout bounds one check (DNS and the request).
	Timeout time.Duration
}

// NewChecker is a Checker with fetch's settings, a browser User-Agent and a
// 20-second timeout.
func NewChecker(fetch *safefetch.Client) *Checker {
	c := &safefetch.Client{
		Resolver:                  fetch.Resolver,
		AllowPrivateNetworkAccess: fetch.AllowPrivateNetworkAccess,
		InsecureTLS:               fetch.InsecureTLS,
		Proxy:                     fetch.Proxy,
		Dial:                      fetch.Dial,
		UserAgent:                 browserUA,
	}
	return &Checker{Fetch: c, Resolver: fetch.Resolver, Timeout: 20 * time.Second}
}

// Check is one look at rawURL. Only answers that mean the page is gone
// count as Dead; anything a retry, a browser or a login might get past is
// Unsure.
func (c *Checker) Check(ctx context.Context, rawURL string) Result {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()

	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return Result{Unsure, "not a web address"}
	}
	if gone, reason := c.domainGone(ctx, u.Hostname()); gone {
		return Result{Dead, reason}
	}

	resp, err := c.Fetch.Get(ctx, rawURL)
	if err != nil {
		var unsafe *safefetch.UnsafeURLError
		switch {
		case errors.Is(err, syscall.ECONNREFUSED):
			return Result{Dead, "connection refused"}
		case errors.As(err, &unsafe):
			return Result{Unsure, unsafe.Message}
		case ctx.Err() != nil:
			return Result{Unsure, "timed out"}
		}
		return Result{Unsure, shortError(err)}
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return Result{Alive, fmt.Sprintf("HTTP %d", resp.StatusCode)}
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return Result{Dead, fmt.Sprintf("HTTP %d", resp.StatusCode)}
	}
	return Result{Unsure, fmt.Sprintf("HTTP %d", resp.StatusCode)}
}

// domainGone tells whether DNS says the host doesn't exist (NXDOMAIN), as
// opposed to a lookup that failed or timed out.
func (c *Checker) domainGone(ctx context.Context, host string) (bool, string) {
	if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return false, ""
	}
	resolver := c.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	_, err := resolver.LookupNetIP(ctx, "ip", host)
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound && !dnsErr.IsTemporary && !dnsErr.IsTimeout {
		return true, "domain does not exist"
	}
	return false, ""
}

// shortError is err's last part: net/http errors repeat the request.
func shortError(err error) string {
	msg := err.Error()
	if i := strings.LastIndex(msg, ": "); i >= 0 {
		msg = msg[i+2:]
	}
	return msg
}
