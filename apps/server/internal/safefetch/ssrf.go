// Package safefetch fetches user-supplied URLs from the server without letting
// them reach internal services (SSRF). It is the Go port of packages/lib/ssrf.ts,
// packages/lib/safeFetch.ts and apps/web/lib/shared/fetchTitleAndHeaders.ts,
// which the worker still uses; keep the rules in sync.
package safefetch

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"unicode"
)

// UnsafeURLError is the TS UnsafeUrlError: the URL may not be fetched from the
// server. Its messages are the TS ones, word for word.
type UnsafeURLError struct{ Message string }

func (e *UnsafeURLError) Error() string { return e.Message }

const (
	msgProtocol        = "Only http:// and https:// URLs can be archived."
	msgBlockedHostname = "URL resolves to a blocked internal hostname."
	msgBlockedIP       = "URL resolves to a blocked internal IP address."
	msgNotResolved     = "URL hostname could not be resolved."
	msgLookupFailed    = "URL hostname lookup failed."
	msgNoAddress       = "URL hostname did not resolve to a public IP."
)

// ErrInvalidURL is `new URL()` throwing: the input is not an absolute URL. It
// is not an UnsafeURLError, as in the TS code.
var ErrInvalidURL = errors.New("Invalid URL")

// Resolver is the DNS lookup; *net.Resolver implements it.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

var blockedHostnames = map[string]bool{
	"localhost":             true,
	"localhost.localdomain": true,
	"ip6-localhost":         true,
	"ip6-loopback":          true,
	"broadcasthost":         true,
}

var blockedHostnameSuffixes = []string{".localhost", ".local", ".localdomain", ".internal"}

var ipv4BlockedPrefixes = mustPrefixes(
	"0.0.0.0/8",
	"10.0.0.0/8",
	"100.64.0.0/10",
	"127.0.0.0/8",
	"169.254.0.0/16",
	"172.16.0.0/12",
	"192.0.0.0/24",
	"192.0.2.0/24",
	"192.168.0.0/16",
	"198.18.0.0/15",
	"198.51.100.0/24",
	"203.0.113.0/24",
	"224.0.0.0/4",
	"240.0.0.0/4",
)

var ipv6BlockedPrefixes = mustPrefixes(
	"::/128",
	"::1/128",
	"fc00::/7",
	"fe80::/10",
	"ff00::/8",
	"2001:db8::/32",
)

func mustPrefixes(cidrs ...string) []netip.Prefix {
	prefixes := make([]netip.Prefix, len(cidrs))
	for i, cidr := range cidrs {
		prefixes[i] = netip.MustParsePrefix(cidr)
	}
	return prefixes
}

// normalizeHostname is the TS trim().toLowerCase() minus trailing dots; JS
// trim() also removes the BOM.
func normalizeHostname(hostname string) string {
	hostname = strings.TrimFunc(hostname, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' })
	return strings.TrimRight(strings.ToLower(hostname), ".")
}

// IsHostnameBlocked reports whether the hostname names an internal host:
// localhost and friends, internal-only suffixes, and single-label names such
// as docker compose service names. IP addresses are left to IsIPBlocked.
func IsHostnameBlocked(hostname string) bool {
	normalized := normalizeHostname(hostname)
	if normalized == "" || blockedHostnames[normalized] {
		return true
	}
	for _, suffix := range blockedHostnameSuffixes {
		if strings.HasSuffix(normalized, suffix) {
			return true
		}
	}
	if strings.Contains(normalized, ".") {
		return false
	}
	_, err := netip.ParseAddr(normalized)
	return err != nil
}

// IsIPBlocked reports whether the address is private, loopback, link-local,
// reserved or multicast. IPv6 forms that carry an IPv4 destination are judged
// by that IPv4 address, so public destinations (e.g. on DNS64/NAT64 networks)
// keep working while private ones can't be reached through them.
func IsIPBlocked(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	ip = ip.WithZone("")
	if ip.Is4() || ip.Is4In6() {
		return ipv4Blocked(ip.Unmap())
	}
	if v4, ok := embeddedIPv4(ip.As16()); ok {
		return ipv4Blocked(v4)
	}
	for _, prefix := range ipv6BlockedPrefixes {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

func ipv4Blocked(ip netip.Addr) bool {
	for _, prefix := range ipv4BlockedPrefixes {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

func embeddedIPv4(b [16]byte) (netip.Addr, bool) {
	zero := func(from, to int) bool {
		for _, c := range b[from:to] {
			if c != 0 {
				return false
			}
		}
		return true
	}
	at := func(i int) netip.Addr { return netip.AddrFrom4([4]byte(b[i : i+4])) }
	switch {
	// IPv4-compatible ::a.b.c.d. Node prints these dotted (::127.0.0.1), and
	// the TS code judges a dotted tail as IPv4; ::0.0.0.x is printed as hex
	// (::1, ::2) and stays an IPv6 address there.
	case zero(0, 12) && (b[12] != 0 || b[13] != 0):
		return at(12), true
	// 64:ff9b::/96 (NAT64 well-known prefix, RFC 6052)
	case b[0] == 0 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && zero(4, 12):
		return at(12), true
	// 2002::/16 (6to4, RFC 3056)
	case b[0] == 0x20 && b[1] == 0x02:
		return at(2), true
	// 2001::/32 (Teredo, RFC 4380), which stores the client address inverted
	case b[0] == 0x20 && b[1] == 0x01 && b[2] == 0 && b[3] == 0:
		return netip.AddrFrom4([4]byte{b[12] ^ 0xff, b[13] ^ 0xff, b[14] ^ 0xff, b[15] ^ 0xff}), true
	}
	return netip.Addr{}, false
}

func (c *Client) resolver() Resolver {
	if c.Resolver != nil {
		return c.Resolver
	}
	return net.DefaultResolver
}

// resolve is resolveHostnameForServerSideFetch: the hostname's addresses,
// provided the name and every address it resolves to are allowed.
func (c *Client) resolve(ctx context.Context, hostname string) ([]netip.Addr, error) {
	normalized := normalizeHostname(hostname)
	if IsHostnameBlocked(normalized) {
		return nil, &UnsafeURLError{msgBlockedHostname}
	}
	if ip, err := netip.ParseAddr(normalized); err == nil {
		if IsIPBlocked(ip) {
			return nil, &UnsafeURLError{msgBlockedIP}
		}
		return []netip.Addr{ip}, nil
	}

	addrs, err := c.resolver().LookupNetIP(ctx, "ip", normalized)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var dnsErr *net.DNSError
		// ENOTFOUND / EAI_AGAIN in Node.
		if errors.As(err, &dnsErr) && (dnsErr.IsNotFound || dnsErr.IsTemporary || dnsErr.IsTimeout) {
			return nil, &UnsafeURLError{msgNotResolved}
		}
		return nil, &UnsafeURLError{msgLookupFailed}
	}
	if len(addrs) == 0 {
		return nil, &UnsafeURLError{msgNoAddress}
	}
	for _, addr := range addrs {
		if IsIPBlocked(addr) {
			return nil, &UnsafeURLError{msgBlockedIP}
		}
	}
	return addrs, nil
}

// ResolveHost is resolveHostnameForServerSideFetch for code that connects
// itself: the addresses of host (a hostname or an IP literal without
// brackets), each one allowed, or an UnsafeURLError. Connect only to the
// returned addresses, never to host again, so a second DNS answer can't
// point somewhere else. With ALLOW_PRIVATE_NETWORK_ACCESS nothing is
// checked.
func (c *Client) ResolveHost(ctx context.Context, host string) ([]netip.Addr, error) {
	if !c.AllowPrivateNetworkAccess {
		return c.resolve(ctx, host)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip}, nil
	}
	addrs, err := c.resolver().LookupNetIP(ctx, "ip", host)
	if err == nil && len(addrs) == 0 {
		err = &UnsafeURLError{msgNoAddress}
	}
	return addrs, err
}

// CheckURL is assertUrlIsSafeForServerSideFetch: nil when rawURL is an
// http(s) URL whose host is allowed and resolves only to allowed addresses
// (always, for http(s), with ALLOW_PRIVATE_NETWORK_ACCESS). It uses Default.
func CheckURL(ctx context.Context, rawURL string) error { return Default.CheckURL(ctx, rawURL) }

// IsURLSafe is isUrlSafeForServerSideFetch with Default. Unlike the TS
// function, an unparsable URL gives false instead of throwing.
func IsURLSafe(ctx context.Context, rawURL string) bool { return Default.IsURLSafe(ctx, rawURL) }

// CheckURL is the package CheckURL with this client's resolver and settings.
func (c *Client) CheckURL(ctx context.Context, rawURL string) error {
	_, err := c.checkURL(ctx, rawURL)
	return err
}

// IsURLSafe is the package IsURLSafe with this client's resolver and settings.
func (c *Client) IsURLSafe(ctx context.Context, rawURL string) bool {
	return c.CheckURL(ctx, rawURL) == nil
}

// checkURL returns the URL as fetched: its host in WHATWG form, as in the TS
// code where `new URL()` already normalised it.
func (c *Client) checkURL(ctx context.Context, rawURL string) (*url.URL, error) {
	u, err := parseURL(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, &UnsafeURLError{msgProtocol}
	}
	if c.AllowPrivateNetworkAccess {
		return u, nil
	}
	// The JS url.hostname of an IPv6 literal keeps its brackets, so the TS
	// code rejects every IPv6 literal URL as a single-label hostname; this
	// keeps that.
	if _, err := c.resolve(ctx, jsHostname(u)); err != nil {
		return nil, err
	}
	return u, nil
}
