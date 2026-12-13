package linkcheck

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
)

// resolver answers every name with a public address, except the names in
// missing (NXDOMAIN) and failing (a failed lookup).
type resolver struct{ missing, failing map[string]bool }

func (r resolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	switch {
	case r.missing[host]:
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	case r.failing[host]:
		return nil, &net.DNSError{Err: "server misbehaving", Name: host, IsTemporary: true}
	}
	return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
}

// checker sends every connection to addr, as if each host lived there.
func checker(addr string, r resolver) *Checker {
	fetch := &safefetch.Client{
		Resolver: r,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}
	c := NewChecker(fetch)
	c.Timeout = time.Second
	return c
}

func TestCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Some sites answer 404 to anything that isn't a browser.
		if !strings.Contains(r.UserAgent(), "Chrome/") {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Path {
		case "/ok":
			w.Write([]byte("page"))
		case "/moved":
			http.Redirect(w, r, "/missing", http.StatusMovedPermanently)
		case "/gone":
			w.WriteHeader(http.StatusGone)
		case "/forbidden":
			w.WriteHeader(http.StatusForbidden)
		case "/broken":
			w.WriteHeader(http.StatusBadGateway)
		case "/slow":
			time.Sleep(2 * time.Second)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	c := checker(addr, resolver{
		missing: map[string]bool{"gone.example.com": true},
		failing: map[string]bool{"flaky.example.com": true},
	})

	for _, tc := range []struct {
		url     string
		verdict Verdict
		reason  string
	}{
		{"http://site.example.com/ok", Alive, "HTTP 200"},
		{"http://site.example.com/missing", Dead, "HTTP 404"},
		{"http://site.example.com/moved", Dead, "HTTP 404"},
		{"http://site.example.com/gone", Dead, "HTTP 410"},
		{"http://site.example.com/forbidden", Unsure, "HTTP 403"},
		{"http://site.example.com/broken", Unsure, "HTTP 502"},
		{"http://site.example.com/slow", Unsure, "timed out"},
		{"http://gone.example.com/ok", Dead, "domain does not exist"},
		// A lookup that fails may work next time.
		{"http://flaky.example.com/ok", Unsure, "URL hostname could not be resolved."},
		{"ftp://site.example.com/file", Unsure, "not a web address"},
	} {
		if got := c.Check(t.Context(), tc.url); got.Verdict != tc.verdict || got.Reason != tc.reason {
			t.Errorf("%s: %v %q, want %v %q", tc.url, got.Verdict, got.Reason, tc.verdict, tc.reason)
		}
	}
}

func TestCheckRefused(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	got := checker(addr, resolver{}).Check(t.Context(), "https://down.example.com/page")
	if got.Verdict != Dead || got.Reason != "connection refused" {
		t.Errorf("%v %q, want dead, connection refused", got.Verdict, got.Reason)
	}
}

func TestCheckBlockedAddress(t *testing.T) {
	// A name that resolves to an internal address (a DNS blocker's 0.0.0.0
	// as well) is not fetched, and not judged either.
	got := NewChecker(&safefetch.Client{}).Check(t.Context(), "http://127.0.0.1/page")
	if got.Verdict != Unsure {
		t.Errorf("%v %q, want unsure", got.Verdict, got.Reason)
	}
}
