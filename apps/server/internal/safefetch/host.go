package safefetch

import (
	"errors"
	"math"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

var errInvalidHost = errors.New("invalid host")

// parseURL stands in for `new URL(value)`: Go's parser, with http(s) URLs
// read the WHATWG way (see specialAuthority) and their host normalised so
// that e.g. http://0x7f.1/ is checked (and fetched) as http://127.0.0.1/.
func parseURL(rawURL string) (*url.URL, error) {
	rawURL = cleanURLInput(rawURL)
	if scheme, rest, ok := splitScheme(rawURL); ok && isHTTP(scheme) {
		rawURL = scheme + "://" + specialAuthority(rest)
	}

	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" {
		return nil, ErrInvalidURL
	}
	if !isHTTP(u.Scheme) {
		return u, nil
	}
	if u.Host == "" {
		return nil, ErrInvalidURL
	}
	var host string
	if strings.HasPrefix(u.Host, "[") {
		host, err = ParseHost("[" + u.Hostname() + "]")
	} else {
		// Go has already percent-decoded the host.
		host, err = parseDomain(u.Hostname())
	}
	if err != nil {
		return nil, ErrInvalidURL
	}
	// WHATWG drops the scheme's default port.
	if port := u.Port(); port != "" && !(u.Scheme == "http" && port == "80" || u.Scheme == "https" && port == "443") {
		host = net.JoinHostPort(strings.Trim(host, "[]"), port)
	}
	u.Host = host
	return u, nil
}

// ResolveReference stands in for `new URL(ref, base)` with an http(s) base,
// for redirect locations and the resources of preserved pages; ErrInvalidURL
// where that throws (or Go's parser is stricter).
func ResolveReference(base *url.URL, ref string) (*url.URL, error) {
	ref = cleanURLInput(ref)
	if scheme, rest, ok := splitScheme(ref); ok {
		if scheme != base.Scheme {
			return parseURL(ref)
		}
		// "http:path" is relative to an http base.
		ref = rest
	}
	ref = specialPath(ref)
	// Two or more leading slashes or backslashes start an authority.
	if strings.HasPrefix(ref, "//") {
		return parseURL(base.Scheme + ":" + ref)
	}
	next, err := base.Parse(ref)
	if err != nil {
		return nil, ErrInvalidURL
	}
	return next, nil
}

func isHTTP(scheme string) bool { return scheme == "http" || scheme == "https" }

// cleanURLInput: WHATWG strips leading and trailing C0 controls and spaces
// and removes tabs and newlines anywhere; Go rejects them.
func cleanURLInput(s string) string {
	s = strings.TrimFunc(s, func(r rune) bool { return r <= ' ' })
	return strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(s)
}

// splitScheme returns the lowercased scheme of s and what follows its colon.
func splitScheme(s string) (scheme, rest string, ok bool) {
	for i := range len(s) {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z':
		case i > 0 && ('0' <= c && c <= '9' || c == '+' || c == '-' || c == '.'):
		case i > 0 && c == ':':
			return strings.ToLower(s[:i]), s[i+1:], true
		default:
			return "", "", false
		}
	}
	return "", "", false
}

// specialAuthority rewrites what follows "http:" as "//authority/path...":
// any mix of slashes and backslashes after a special scheme starts the
// authority (http:example.com, http:\\x and https:////x all have host x),
// which ends at the first / \ ? or #.
func specialAuthority(rest string) string {
	rest = strings.TrimLeft(rest, `/\`)
	end := strings.IndexAny(rest, `/\?#`)
	if end < 0 {
		return rest
	}
	return rest[:end] + specialPath(rest[end:])
}

// specialPath turns backslashes in the path of a special URL (before any ?
// or #) into slashes.
func specialPath(s string) string {
	end := strings.IndexAny(s, "?#")
	if end < 0 {
		end = len(s)
	}
	return strings.ReplaceAll(s[:end], `\`, "/") + s[end:]
}

// jsHostname is the JS url.hostname: IPv6 literals keep their brackets.
func jsHostname(u *url.URL) string {
	if strings.HasPrefix(u.Host, "[") {
		return "[" + u.Hostname() + "]"
	}
	return u.Hostname()
}

// ParseHost is the WHATWG host parser for special schemes (http, https...):
// input is the host as written in the URL (percent-encoded, IPv6 literals in
// brackets, no port); the result is the host as `new URL()` serialises it:
// lowercase, international names in punycode, IPv4 in any of the forms the
// URL standard accepts (0x7f.1, 2130706433, 0177.0.0.1) as a.b.c.d, IPv6 as
// compressed lowercase hex in brackets. An error means `new URL()` throws.
//
// International names are lowercased and punycode-encoded label by label;
// the rest of the UTS #46 mapping (NFC, compatibility characters, ignored
// code points) is not applied.
func ParseHost(input string) (string, error) {
	if strings.HasPrefix(input, "[") {
		if !strings.HasSuffix(input, "]") {
			return "", errInvalidHost
		}
		ip, err := parseIPv6(input[1 : len(input)-1])
		if err != nil {
			return "", err
		}
		return "[" + serializeIPv6(ip) + "]", nil
	}
	decoded := percentDecode(input)
	if !utf8.ValidString(decoded) {
		return "", errInvalidHost
	}
	return parseDomain(decoded)
}

func percentDecode(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			n, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			b.WriteByte(byte(n))
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

// parseDomain is the WHATWG host parser after percent-decoding, for hosts
// that are not IPv6 literals.
func parseDomain(domain string) (string, error) {
	ascii, err := domainToASCII(domain)
	if err != nil {
		return "", err
	}
	for i := range len(ascii) {
		if isForbiddenDomainByte(ascii[i]) {
			return "", errInvalidHost
		}
	}
	if endsInNumber(ascii) {
		ip, err := parseIPv4(ascii)
		if err != nil {
			return "", err
		}
		return ip.String(), nil
	}
	return ascii, nil
}

func isForbiddenDomainByte(c byte) bool {
	if c <= 0x1f || c == 0x7f {
		return true
	}
	return strings.IndexByte(" #%/:<>?@[\\]^|", c) >= 0
}

func domainToASCII(domain string) (string, error) {
	isASCII := true
	for i := range len(domain) {
		if domain[i] >= utf8.RuneSelf {
			isASCII = false
			break
		}
	}
	if isASCII {
		if domain == "" {
			return "", errInvalidHost
		}
		return strings.ToLower(domain), nil
	}
	// UTS #46 maps the ideographic and full-width full stops to ".".
	domain = strings.NewReplacer("\u3002", ".", "\uff0e", ".", "\uff61", ".").Replace(domain)
	labels := strings.Split(strings.ToLower(domain), ".")
	for i, label := range labels {
		if strings.IndexFunc(label, func(r rune) bool { return r >= utf8.RuneSelf }) < 0 {
			continue
		}
		encoded, err := punycode(label)
		if err != nil {
			return "", err
		}
		labels[i] = "xn--" + encoded
	}
	return strings.Join(labels, "."), nil
}

func endsInNumber(host string) bool {
	parts := strings.Split(host, ".")
	if parts[len(parts)-1] == "" {
		if len(parts) == 1 {
			return false
		}
		parts = parts[:len(parts)-1]
	}
	last := parts[len(parts)-1]
	if last != "" && strings.Trim(last, "0123456789") == "" {
		return true
	}
	_, err := parseIPv4Number(last)
	return err == nil
}

// parseIPv4Number parses one dotted part: decimal, 0x hex or 0-prefixed
// octal. Values too large for an IPv4 address saturate; the caller rejects
// them.
func parseIPv4Number(s string) (uint64, error) {
	if s == "" {
		return 0, errInvalidHost
	}
	base := 10
	if len(s) >= 2 && (s[:2] == "0x" || s[:2] == "0X") {
		base, s = 16, s[2:]
	} else if len(s) >= 2 && s[0] == '0' {
		base, s = 8, s[1:]
	}
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(s, base, 64)
	if err != nil {
		var numErr *strconv.NumError
		if errors.As(err, &numErr) && numErr.Err == strconv.ErrRange {
			return math.MaxUint64, nil
		}
		return 0, errInvalidHost
	}
	return n, nil
}

func parseIPv4(host string) (netip.Addr, error) {
	parts := strings.Split(host, ".")
	if parts[len(parts)-1] == "" && len(parts) > 1 {
		parts = parts[:len(parts)-1]
	}
	if len(parts) > 4 {
		return netip.Addr{}, errInvalidHost
	}
	numbers := make([]uint64, len(parts))
	for i, part := range parts {
		n, err := parseIPv4Number(part)
		if err != nil {
			return netip.Addr{}, err
		}
		numbers[i] = n
	}
	last := len(numbers) - 1
	for _, n := range numbers[:last] {
		if n > 255 {
			return netip.Addr{}, errInvalidHost
		}
	}
	if numbers[last] >= 1<<(8*(5-len(numbers))) {
		return netip.Addr{}, errInvalidHost
	}
	ipv4 := numbers[last]
	for i, n := range numbers[:last] {
		ipv4 += n << (8 * (3 - i))
	}
	return netip.AddrFrom4([4]byte{byte(ipv4 >> 24), byte(ipv4 >> 16), byte(ipv4 >> 8), byte(ipv4)}), nil
}

func parseIPv6(s string) (netip.Addr, error) {
	if strings.Contains(s, "%") {
		return netip.Addr{}, errInvalidHost
	}
	ip, err := netip.ParseAddr(s)
	if err != nil || !ip.Is6() {
		return netip.Addr{}, errInvalidHost
	}
	return ip, nil
}

// serializeIPv6 is the WHATWG serialisation: the first longest run of two or
// more zero pieces compressed, never a dotted IPv4 tail.
func serializeIPv6(ip netip.Addr) string {
	b := ip.As16()
	var pieces [8]uint16
	for i := range pieces {
		pieces[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
	}
	compressStart, compressLen := -1, 1
	for i := 0; i < 8; {
		if pieces[i] != 0 {
			i++
			continue
		}
		j := i
		for j < 8 && pieces[j] == 0 {
			j++
		}
		if j-i > compressLen {
			compressStart, compressLen = i, j-i
		}
		i = j
	}
	var sb strings.Builder
	for i := 0; i < 8; i++ {
		if i == compressStart {
			sb.WriteString("::")
			i += compressLen - 1
			continue
		}
		if i > 0 && i != compressStart+compressLen {
			sb.WriteByte(':')
		}
		sb.WriteString(strconv.FormatUint(uint64(pieces[i]), 16))
	}
	return sb.String()
}

// punycode encodes a label (RFC 3492).
func punycode(label string) (string, error) {
	const (
		base        = 36
		tmin        = 1
		tmax        = 26
		skew        = 38
		damp        = 700
		initialBias = 72
		initialN    = 128
	)
	adapt := func(delta, numPoints int, first bool) int {
		if first {
			delta /= damp
		} else {
			delta /= 2
		}
		delta += delta / numPoints
		k := 0
		for delta > ((base-tmin)*tmax)/2 {
			delta /= base - tmin
			k += base
		}
		return k + (base-tmin+1)*delta/(delta+skew)
	}
	digit := func(d int) byte {
		if d < 26 {
			return byte('a' + d)
		}
		return byte('0' + d - 26)
	}

	runes := []rune(label)
	var out []byte
	for _, r := range runes {
		if r < 0x80 {
			out = append(out, byte(r))
		}
	}
	basic := len(out)
	handled := basic
	if basic > 0 {
		out = append(out, '-')
	}
	n, delta, bias := initialN, 0, initialBias
	for handled < len(runes) {
		m := math.MaxInt32
		for _, r := range runes {
			if int(r) >= n && int(r) < m {
				m = int(r)
			}
		}
		if (m - n) > (math.MaxInt32-delta)/(handled+1) {
			return "", errInvalidHost
		}
		delta += (m - n) * (handled + 1)
		n = m
		for _, r := range runes {
			if int(r) < n {
				delta++
			}
			if int(r) != n {
				continue
			}
			q := delta
			for k := base; ; k += base {
				t := k - bias
				if t < tmin {
					t = tmin
				} else if t > tmax {
					t = tmax
				}
				if q < t {
					break
				}
				out = append(out, digit(t+(q-t)%(base-t)))
				q = (q - t) / (base - t)
			}
			out = append(out, digit(q))
			bias = adapt(delta, handled+1, handled == basic)
			delta = 0
			handled++
		}
		delta++
		n++
	}
	return string(out), nil
}
