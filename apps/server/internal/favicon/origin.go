package favicon

import (
	"strconv"
	"strings"

	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// parseOrigin is url.origin and url.hostname of `new URL(raw)` for http(s)
// URLs; false where `new URL` throws or the scheme is another one.
func parseOrigin(raw string) (origin, hostname string, ok bool) {
	if !validate.CanParseURL(raw) {
		return "", "", false
	}
	// What CanParseURL ignores: surrounding controls and spaces, and tabs
	// and newlines anywhere.
	raw = strings.TrimFunc(raw, func(r rune) bool { return r <= 0x20 })
	raw = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(raw)

	scheme, rest, _ := strings.Cut(raw, ":")
	scheme = strings.ToLower(scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", false
	}
	// Any run of slashes or backslashes leads to the authority, which ends
	// at the path, query or fragment.
	rest = strings.TrimLeft(rest, `/\`)
	if end := strings.IndexAny(rest, `/\?#`); end >= 0 {
		rest = rest[:end]
	}
	if at := strings.LastIndexByte(rest, '@'); at >= 0 {
		rest = rest[at+1:]
	}

	host, port := rest, ""
	inBrackets := false
	for i := range len(rest) {
		if c := rest[i]; c == '[' {
			inBrackets = true
		} else if c == ']' {
			inBrackets = false
		} else if c == ':' && !inBrackets {
			host, port = rest[:i], rest[i+1:]
			break
		}
	}
	hostname, err := safefetch.ParseHost(host)
	if err != nil {
		return "", "", false
	}
	origin = scheme + "://" + hostname
	if port != "" {
		// CanParseURL has checked it is a number up to 65535.
		n, _ := strconv.Atoi(port)
		if !(scheme == "http" && n == 80 || scheme == "https" && n == 443) {
			origin += ":" + strconv.Itoa(n)
		}
	}
	return origin, hostname, true
}
