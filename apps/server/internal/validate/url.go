package validate

import (
	"strings"

	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
)

type urlSchema struct{ inner *StringSchema }

// URL is .url() at the end of a z.string() chain: the string must be a URL
// JavaScript's URL.canParse accepts, and tabs and newlines are removed from
// the parsed value, as zod does.
func URL(inner *StringSchema) Schema { return urlSchema{inner: inner} }

func (s urlSchema) parse(v any, present bool, path []any) (any, *Issue) {
	parsed, issue := s.inner.parse(v, present, path)
	if issue != nil {
		return nil, issue
	}
	trimmed := strings.TrimSpace(parsed.(string))
	if !CanParseURL(trimmed) {
		return nil, checkFailed("Invalid URL", path)
	}
	return stripTabAndNewline(trimmed), nil
}

func stripTabAndNewline(s string) string {
	return strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(s)
}

var specialSchemes = map[string]bool{"http": true, "https": true, "ws": true, "wss": true, "ftp": true, "file": true}

// CanParseURL is JavaScript's URL.canParse(input) (no base): whether the
// WHATWG URL parser accepts input. Only the steps that can fail are taken;
// paths, queries and fragments never make it fail.
func CanParseURL(input string) bool {
	input = strings.TrimFunc(input, func(r rune) bool { return r <= 0x20 })
	input = stripTabAndNewline(input)

	colon := strings.IndexByte(input, ':')
	if colon < 1 || !isASCIIAlpha(input[0]) {
		return false
	}
	for i := 1; i < colon; i++ {
		c := input[i]
		if !isASCIIAlpha(c) && !(c >= '0' && c <= '9') && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	scheme := strings.ToLower(input[:colon])
	rest := input[colon+1:]

	switch {
	case scheme == "file":
		// file://host/... is the only form with a host; a Windows drive
		// letter in its place is a path.
		if len(rest) < 2 || !isSlash(rest[0], true) || !isSlash(rest[1], true) {
			return true
		}
		host := rest[2:]
		host = host[:authorityEnd(host, true)]
		if host == "" || isWindowsDriveLetter(host) {
			return true
		}
		_, err := safefetch.ParseHost(host)
		return err == nil
	case specialSchemes[scheme]:
		// Any run of slashes, or none, leads to the authority.
		rest = strings.TrimLeft(rest, `/\`)
		return validAuthority(rest[:authorityEnd(rest, true)], true)
	case strings.HasPrefix(rest, "//"):
		rest = rest[2:]
		return validAuthority(rest[:authorityEnd(rest, false)], false)
	}
	// A path, opaque or not: nothing left can fail.
	return true
}

func isASCIIAlpha(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

func isSlash(c byte, special bool) bool { return c == '/' || (special && c == '\\') }

func isWindowsDriveLetter(s string) bool {
	return len(s) == 2 && isASCIIAlpha(s[0]) && (s[1] == ':' || s[1] == '|')
}

// authorityEnd is where the authority ends: at the path, query or fragment.
func authorityEnd(s string, special bool) int {
	for i := range len(s) {
		if isSlash(s[i], special) || s[i] == '?' || s[i] == '#' {
			return i
		}
	}
	return len(s)
}

// validAuthority checks [credentials@]host[:port].
func validAuthority(authority string, special bool) bool {
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		authority = authority[at+1:]
		if authority == "" {
			return false
		}
	}

	host, port, hasPort := authority, "", false
	inBrackets := false
	for i := range len(authority) {
		if c := authority[i]; c == '[' {
			inBrackets = true
		} else if c == ']' {
			inBrackets = false
		} else if c == ':' && !inBrackets {
			host, port, hasPort = authority[:i], authority[i+1:], true
			break
		}
	}
	if hasPort {
		if host == "" {
			return false
		}
		value := 0
		for i := range len(port) {
			if port[i] < '0' || port[i] > '9' {
				return false
			}
			if value = value*10 + int(port[i]-'0'); value > 65535 {
				return false
			}
		}
	}

	if special {
		if host == "" {
			return false
		}
		_, err := safefetch.ParseHost(host)
		return err == nil
	}
	return validOpaqueHost(host)
}

// validOpaqueHost is the opaque-host parser of non-special schemes.
func validOpaqueHost(host string) bool {
	if strings.HasPrefix(host, "[") {
		if !strings.HasSuffix(host, "]") {
			return false
		}
		// The IPv6 parser is the same for every scheme.
		_, err := safefetch.ParseHost(host)
		return err == nil
	}
	return !strings.ContainsAny(host, "\x00\t\n\r #/:<>?@[\\]^|")
}
