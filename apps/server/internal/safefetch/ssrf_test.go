package safefetch

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"testing"
)

// fakeResolver answers lookups from a function of the hostname and the call
// number, recording the hostnames asked for.
type fakeResolver struct {
	mu     sync.Mutex
	hosts  []string
	answer func(host string, call int) ([]netip.Addr, error)
}

func (r *fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	r.hosts = append(r.hosts, host)
	call := len(r.hosts)
	r.mu.Unlock()
	return r.answer(host, call)
}

func (r *fakeResolver) calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.hosts...)
}

func resolveTo(addrs ...string) *fakeResolver {
	return &fakeResolver{answer: func(string, int) ([]netip.Addr, error) {
		out := make([]netip.Addr, len(addrs))
		for i, a := range addrs {
			out[i] = netip.MustParseAddr(a)
		}
		return out, nil
	}}
}

func TestIsHostnameBlocked(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost":             true,
		"subdomain.localhost":   true,
		" LocalHost. ":          true,
		"localhost.localdomain": true,
		"ip6-localhost":         true,
		"ip6-loopback":          true,
		"broadcasthost":         true,
		"printer.local":         true,
		"db.internal":           true,
		"nas.localdomain":       true,
		"meilisearch":           true,
		"postgres":              true,
		"":                      true,
		"...":                   true,
		"[::1]":                 true,
		"example.com":           false,
		"example.com.":          false,
		"local.example.com":     false,
		"127.0.0.1":             false, // left to IsIPBlocked
		"::1":                   false,
		"fe80::1%eth0":          false,
	} {
		if got := IsHostnameBlocked(host); got != want {
			t.Errorf("IsHostnameBlocked(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestIsIPBlocked(t *testing.T) {
	blocked := []string{
		"0.0.0.0", "0.255.255.255",
		"10.0.0.0", "10.255.255.255",
		"100.64.0.0", "100.127.255.255",
		"127.0.0.1", "127.255.255.255",
		"169.254.0.0", "169.254.169.254",
		"172.16.0.0", "172.31.255.255",
		"192.0.0.0", "192.0.0.255",
		"192.0.2.0", "192.0.2.255",
		"192.168.0.0", "192.168.255.255",
		"198.18.0.0", "198.19.255.255",
		"198.51.100.0", "198.51.100.255",
		"203.0.113.0", "203.0.113.255",
		"224.0.0.0", "239.255.255.255",
		"240.0.0.0", "255.255.255.255",
		"::", "::1",
		"fc00::", "fdff:ffff::1",
		"fe80::", "febf::1", "fe80::1%eth0",
		"ff00::", "ff02::1",
		"2001:db8::", "2001:db8:ffff::1",
		// IPv4 embedded in IPv6
		"::ffff:7f00:1",                        // IPv4-mapped 127.0.0.1
		"::ffff:a9fe:a9fe",                     // IPv4-mapped 169.254.169.254
		"::ffff:a00:1",                         // IPv4-mapped 10.0.0.1
		"::ffff:192.168.1.1",                   // IPv4-mapped, dotted
		"64:ff9b::7f00:1",                      // NAT64 127.0.0.1
		"2002:a9fe:a9fe::",                     // 6to4 169.254.169.254
		"2001:0:4136:e378:8000:63bf:80ff:fffe", // Teredo, client 127.0.0.1
		"::7f00:1",                             // IPv4-compatible 127.0.0.1
	}
	allowed := []string{
		"1.1.1.1", "8.8.8.8", "93.184.216.34",
		"9.255.255.255", "11.0.0.0",
		"100.63.255.255", "100.128.0.0",
		"126.255.255.255", "128.0.0.0",
		"169.253.255.255", "169.255.0.0",
		"172.15.255.255", "172.32.0.0",
		"192.0.1.0", "192.0.3.0",
		"192.167.255.255", "192.169.0.0",
		"198.17.255.255", "198.20.0.0",
		"198.51.99.255", "198.51.101.0",
		"203.0.112.255", "203.0.114.0",
		"223.255.255.255",
		"::2", "fbff::1", "fec0::1", "feff::1",
		"2001:db9::1", "2606:4700:4700::1111",
		"::ffff:808:808",    // IPv4-mapped 8.8.8.8
		"64:ff9b::808:808",  // NAT64 8.8.8.8
		"2002:808:808::1",   // 6to4 8.8.8.8
		"::808:808",         // IPv4-compatible 8.8.8.8
		"64:ff9b:1::7f00:1", // not the well-known NAT64 prefix
	}
	for _, addr := range blocked {
		if !IsIPBlocked(netip.MustParseAddr(addr)) {
			t.Errorf("IsIPBlocked(%s) = false, want true", addr)
		}
	}
	for _, addr := range allowed {
		if IsIPBlocked(netip.MustParseAddr(addr)) {
			t.Errorf("IsIPBlocked(%s) = true, want false", addr)
		}
	}
	if !IsIPBlocked(netip.Addr{}) {
		t.Error("IsIPBlocked(invalid) = false, want true")
	}
}

func unsafeMessage(err error) string {
	var unsafe *UnsafeURLError
	if errors.As(err, &unsafe) {
		return unsafe.Message
	}
	return ""
}

func TestCheckURL(t *testing.T) {
	notFound := func(string, int) ([]netip.Addr, error) {
		return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
	}
	temporary := func(string, int) ([]netip.Addr, error) {
		return nil, &net.DNSError{Err: "try again", IsTemporary: true}
	}
	broken := func(string, int) ([]netip.Addr, error) { return nil, errors.New("boom") }
	empty := func(string, int) ([]netip.Addr, error) { return nil, nil }

	for _, tc := range []struct {
		name, url string
		resolver  *fakeResolver
		want      string // UnsafeURLError message, "" for allowed
	}{
		{"public host", "https://example.com", resolveTo("93.184.216.34"), ""},
		{"public host, every address public", "https://example.com/x?y#z", resolveTo("93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"), ""},
		{"host resolving to a private IP", "https://example.com", resolveTo("10.0.0.8"), msgBlockedIP},
		{"one of the addresses private", "https://example.com", resolveTo("93.184.216.34", "127.0.0.1"), msgBlockedIP},
		{"host resolving to an IPv4-mapped private IP", "https://example.com", resolveTo("::ffff:a9fe:a9fe"), msgBlockedIP},
		{"IPv6 loopback literal", "http://[::1]/", nil, msgBlockedHostname},
		{"public IPv6 literal (rejected like the TS code)", "http://[2606:4700:4700::1111]/", nil, msgBlockedHostname},
		{"private IPv4 literal", "http://127.0.0.1:3000/", nil, msgBlockedIP},
		{"metadata IP", "http://169.254.169.254/latest/meta-data", nil, msgBlockedIP},
		{"hex IPv4", "http://0x7f.1/", nil, msgBlockedIP},
		{"decimal IPv4", "http://2130706433/", nil, msgBlockedIP},
		{"public IPv4 literal", "http://8.8.8.8/", nil, ""},
		{"special scheme without slashes", "http:example.com", resolveTo("93.184.216.34"), ""},
		{"special scheme with backslashes", `https:\\example.com\a`, resolveTo("93.184.216.34"), ""},
		{"localhost without slashes", "http:localhost", nil, msgBlockedHostname},
		{"private IP after backslashes", `http:\\127.0.0.1\x`, nil, msgBlockedIP},
		{"localhost", "http://localhost:3000/", nil, msgBlockedHostname},
		{"uppercase localhost with trailing dot", "http://LOCALHOST./", nil, msgBlockedHostname},
		{"single label", "http://postgres:5432/", nil, msgBlockedHostname},
		{"internal suffix", "https://metadata.google.internal/", nil, msgBlockedHostname},
		{"not found", "https://nope.example", &fakeResolver{answer: notFound}, msgNotResolved},
		{"temporary failure", "https://nope.example", &fakeResolver{answer: temporary}, msgNotResolved},
		{"lookup error", "https://nope.example", &fakeResolver{answer: broken}, msgLookupFailed},
		{"no addresses", "https://nope.example", &fakeResolver{answer: empty}, msgNoAddress},
		{"ftp", "ftp://example.com/file", nil, msgProtocol},
		{"javascript", "javascript:alert(1)", nil, msgProtocol},
		{"file", "file:///etc/passwd", nil, msgProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Client{Resolver: tc.resolver}
			if tc.resolver == nil {
				c.Resolver = &fakeResolver{answer: func(host string, _ int) ([]netip.Addr, error) {
					t.Errorf("unexpected lookup of %q", host)
					return nil, errors.New("unexpected")
				}}
			}
			err := c.CheckURL(context.Background(), tc.url)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("CheckURL(%q) = %v, want nil", tc.url, err)
				}
				return
			}
			if got := unsafeMessage(err); got != tc.want {
				t.Fatalf("CheckURL(%q) = %v, want UnsafeURLError %q", tc.url, err, tc.want)
			}
			if c.IsURLSafe(context.Background(), tc.url) {
				t.Fatalf("IsURLSafe(%q) = true", tc.url)
			}
		})
	}
}

func TestCheckURLInvalid(t *testing.T) {
	c := &Client{Resolver: resolveTo("93.184.216.34")}
	for _, raw := range []string{"", "example.com", "/relative", "http://", "http://exa mple.com/", "http://[::1/", "http://[1.2.3.4]/", "http://1.2.3.256/", "http://foo.09/"} {
		err := c.CheckURL(context.Background(), raw)
		if !errors.Is(err, ErrInvalidURL) {
			t.Errorf("CheckURL(%q) = %v, want ErrInvalidURL", raw, err)
		}
		if c.IsURLSafe(context.Background(), raw) {
			t.Errorf("IsURLSafe(%q) = true", raw)
		}
	}
}

func TestCheckURLResolvesTheWHATWGHost(t *testing.T) {
	r := resolveTo("93.184.216.34")
	c := &Client{Resolver: r}
	for _, raw := range []string{"https://Example.COM./", "https://münchen.de/", " https://ex\tample.org/\n"} {
		if err := c.CheckURL(context.Background(), raw); err != nil {
			t.Fatalf("CheckURL(%q) = %v", raw, err)
		}
	}
	want := []string{"example.com", "xn--mnchen-3ya.de", "example.org"}
	got := r.calls()
	if len(got) != len(want) {
		t.Fatalf("lookups = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("lookups = %q, want %q", got, want)
		}
	}
}

func TestCheckURLAllowPrivateNetworkAccess(t *testing.T) {
	r := resolveTo("10.0.0.1")
	c := &Client{AllowPrivateNetworkAccess: true, Resolver: r}
	for _, raw := range []string{"http://localhost:3000/", "http://127.0.0.1/", "http://[::1]/", "https://example.com/"} {
		if err := c.CheckURL(context.Background(), raw); err != nil {
			t.Errorf("CheckURL(%q) = %v, want nil", raw, err)
		}
	}
	if got := unsafeMessage(c.CheckURL(context.Background(), "ftp://localhost/")); got != msgProtocol {
		t.Errorf("ftp with private access = %q, want %q", got, msgProtocol)
	}
	if calls := r.calls(); len(calls) != 0 {
		t.Errorf("unexpected lookups %q", calls)
	}
}

// The archive proxy passes IPv6 literals without brackets.
func TestResolveBareIPv6Literal(t *testing.T) {
	c := &Client{Resolver: resolveTo("93.184.216.34")}
	for host, want := range map[string]string{
		"::ffff:7f00:1":      msgBlockedIP,
		"::ffff:127.0.0.1":   msgBlockedIP,
		"fe80::1%eth0":       msgBlockedIP,
		"::1":                msgBlockedIP,
		"2606:4700::1111":    "",
		"64:ff9b::808:808":   "",
		"64:ff9b::127.0.0.1": msgBlockedIP,
	} {
		_, err := c.resolve(context.Background(), host)
		if got := unsafeMessage(err); got != want || (want == "" && err != nil) {
			t.Errorf("resolve(%q) = %v, want %q", host, err, want)
		}
	}
}
