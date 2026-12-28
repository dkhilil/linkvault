// Package adblock reads the filter lists ad blockers use (EasyList, uBlock
// Origin's and Peter Lowe's) to tell which of a page's resources are ads and
// which of its elements to hide, so pages can be archived without them. It
// never blocks a request, so it keeps only what that needs: the network
// filters that would block a resource (to take out the elements loading it)
// and the element hiding filters. Filters that rewrite requests or responses,
// HTML filters, scriptlets and procedural selectors are left out.
package adblock

import (
	"regexp"
	"strings"
)

// ResourceType is what a request is for, in the lists' terms.
type ResourceType uint16

const (
	// Document is a page in the main frame.
	Document ResourceType = 1 << iota
	// Subdocument is a page in a frame.
	Subdocument
	Script
	Image
	Stylesheet
	Object
	Media
	Font
	XHR
	Ping
	WebSocket
	Other

	anyType = Document | Subdocument | Script | Image | Stylesheet | Object | Media | Font | XHR | Ping | WebSocket | Other
)

var typeOptions = map[string]ResourceType{
	"document": Document, "doc": Document,
	"subdocument": Subdocument, "frame": Subdocument,
	"script":     Script,
	"image":      Image,
	"stylesheet": Stylesheet, "css": Stylesheet,
	"object":         Object,
	"media":          Media,
	"font":           Font,
	"xmlhttprequest": XHR, "xhr": XHR,
	"ping":      Ping,
	"websocket": WebSocket,
	"other":     Other,
	"all":       anyType,
}

// party is which requests a filter applies to by whose they are.
type party uint8

const (
	firstParty party = 1 << iota
	thirdParty
	// strict parties compare whole hostnames rather than sites.
	strictFirstParty
	strictThirdParty
)

// networkFilter is one network filter. Its pattern is matched against the
// URL (lowercased unless caseSensitive): * is any run of characters, ^ a
// separator character or the end of the URL.
type networkFilter struct {
	exception, important bool
	types                ResourceType
	parties              party
	// hostAnchor (||) starts the match at the start of a label of the URL's
	// hostname, leftAnchor (|) at the start of the URL, rightAnchor (|)
	// ends it at the end of the URL.
	hostAnchor, leftAnchor, rightAnchor bool
	pattern                             string
	re                                  *regexp.Regexp
	caseSensitive                       bool
	// from is $domain: the page the request is made from. to is $to and
	// $denyallow: the request's own hostname.
	from, to *domains

	// Switches of exception filters for the pages they match: elemhide
	// turns off element hiding, generichide only the generic filters,
	// specifichide only the site-specific ones.
	elemhide, generichide, specifichide bool
}

// parseNetwork reads a network filter line; ok is false for a filter this
// package doesn't use. badfilter reports a $badfilter line, whose text
// without that option names the filter it cancels.
func parseNetwork(line string) (f *networkFilter, badfilter string, ok bool) {
	f = &networkFilter{parties: firstParty | thirdParty}
	pattern := line
	if strings.HasPrefix(pattern, "@@") {
		f.exception = true
		pattern = pattern[2:]
	}
	positive, negative := ResourceType(0), anyType
	popup := false
	if i := strings.LastIndexByte(pattern, '$'); i >= 0 && !strings.HasPrefix(pattern[i+1:], "/") {
		options := pattern[i+1:]
		pattern = pattern[:i]
		var kept []string
		for option := range strings.SplitSeq(options, ",") {
			name, value, _ := strings.Cut(option, "=")
			negated := strings.HasPrefix(name, "~")
			name = strings.TrimPrefix(name, "~")
			if name == "badfilter" {
				badfilter = "x"
				continue
			}
			kept = append(kept, option)
			if t, isType := typeOptions[name]; isType {
				if negated {
					negative &^= t
				} else {
					positive |= t
				}
				continue
			}
			switch name {
			case "popup":
				// Popups are never asked about; a filter only for popups is
				// left out below.
				popup = !negated
			case "third-party", "3p":
				f.parties = thirdParty
				if negated {
					f.parties = firstParty
				}
			case "first-party", "1p":
				f.parties = firstParty
				if negated {
					f.parties = thirdParty
				}
			case "strict1p":
				f.parties = strictFirstParty
			case "strict3p":
				f.parties = strictThirdParty
			case "domain", "from":
				d, ok := parseDomains(value, "|")
				if !ok {
					return nil, "", false
				}
				f.from = d
			case "to":
				d, ok := parseDomains(value, "|")
				if !ok {
					return nil, "", false
				}
				f.to = f.to.merge(d)
			case "denyallow":
				d, ok := parseDomains(value, "|")
				if !ok {
					return nil, "", false
				}
				f.to = f.to.merge(&domains{exclude: d.include})
			case "match-case":
				f.caseSensitive = !negated
			case "important":
				f.important = true
			case "redirect", "empty", "mp4":
				// These block the resource and serve a stand-in, which for
				// finding ads is blocking. Exceptions to them only drop the
				// stand-in.
				if f.exception {
					return nil, "", false
				}
			case "elemhide", "ehide":
				f.elemhide = true
			case "generichide", "ghide":
				f.generichide = true
			case "specifichide", "shide":
				f.specifichide = true
			case "reason", "_":
				// Notes for people reading the list.
			default:
				// Filters that rewrite requests or responses (csp, removeparam,
				// redirect-rule, header, ...), or match what this package
				// can't see (method, ipaddress, cname, ...).
				return nil, "", false
			}
		}
		if badfilter != "" {
			badfilter = pattern + "$" + strings.Join(kept, ",")
			if len(kept) == 0 {
				badfilter = pattern
			}
			if f.exception {
				badfilter = "@@" + badfilter
			}
			return nil, badfilter, false
		}
	}

	switch {
	case positive == 0 && popup:
		return nil, badfilter, false
	case positive == 0:
		f.types = negative
	default:
		f.types = positive & negative
	}
	if f.elemhide || f.generichide || f.specifichide {
		// A switch applies to the pages its pattern matches.
		if !f.exception {
			return nil, badfilter, false
		}
		f.types = Document | Subdocument
	}
	if f.types == 0 {
		return nil, badfilter, false
	}

	if len(pattern) >= 2 && strings.HasPrefix(pattern, "/") && strings.HasSuffix(pattern, "/") {
		expr := pattern[1 : len(pattern)-1]
		if !f.caseSensitive {
			expr = "(?i)" + expr
		}
		// Lists are written for JavaScript's regular expressions; the few
		// Go's can't compile (lookarounds, backreferences) are left out.
		re, err := regexp.Compile(expr)
		if err != nil {
			return nil, badfilter, false
		}
		f.re = re
		return f, badfilter, true
	}

	switch {
	case strings.HasPrefix(pattern, "||"):
		f.hostAnchor = true
		pattern = pattern[2:]
	case strings.HasPrefix(pattern, "|"):
		f.leftAnchor = true
		pattern = pattern[1:]
	case isHostname(pattern):
		// A bare hostname is that host and its subdomains.
		f.hostAnchor = true
		pattern += "^"
	}
	if strings.HasSuffix(pattern, "|") {
		f.rightAnchor = true
		pattern = pattern[:len(pattern)-1]
	}
	// Leading and trailing wildcards change nothing.
	if !f.hostAnchor && !f.leftAnchor {
		pattern = strings.TrimLeft(pattern, "*")
	}
	if !f.rightAnchor {
		pattern = strings.TrimRight(pattern, "*")
	}
	if !f.caseSensitive {
		pattern = strings.ToLower(pattern)
	}
	f.pattern = pattern
	return f, badfilter, true
}

// isHostname tells a pattern that is nothing but a hostname, like
// "ads.example.com".
func isHostname(p string) bool {
	dot := false
	for i := range len(p) {
		c := p[i]
		switch {
		case c == '.':
			if i == 0 || i == len(p)-1 {
				return false
			}
			dot = true
		case c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z':
		default:
			return false
		}
	}
	return dot
}

// request is a resource asked about, with its URL in both cases.
type request struct {
	url, lower string
	// hostStart and hostEnd delimit the hostname in url.
	hostStart, hostEnd int
	host               string
	site               string
	typ                ResourceType
	source             *source
}

// source is the page a request is made from.
type source struct {
	host, site string
	// entityHost is host without its public suffix, for entity domains
	// like "google.*".
	entityHost string
}

func (r *request) thirdParty() bool { return r.site != r.source.site }

// matches tells whether the filter applies to the request.
func (f *networkFilter) matches(r *request) bool {
	if f.types&r.typ == 0 {
		return false
	}
	if f.parties != firstParty|thirdParty {
		switch {
		case f.parties&firstParty != 0 && r.thirdParty(),
			f.parties&thirdParty != 0 && !r.thirdParty(),
			f.parties&strictFirstParty != 0 && r.host != r.source.host,
			f.parties&strictThirdParty != 0 && r.host == r.source.host:
			return false
		}
	}
	if f.from != nil && !f.from.matches(r.source.host, r.source.entityHost) {
		return false
	}
	if f.to != nil && !f.to.matches(r.host, entityHost(r.host)) {
		return false
	}
	url := r.lower
	if f.caseSensitive {
		url = r.url
	}
	if f.re != nil {
		return f.re.MatchString(url)
	}
	switch {
	case f.hostAnchor:
		// At the start of the hostname or of any of its labels.
		for i := r.hostStart; i < r.hostEnd; i++ {
			if (i == r.hostStart || url[i-1] == '.') && glob(f.pattern, url[i:], f.rightAnchor) {
				return true
			}
		}
		return false
	case f.leftAnchor:
		return glob(f.pattern, url, f.rightAnchor)
	default:
		for i := 0; i <= len(url); i++ {
			if glob(f.pattern, url[i:], f.rightAnchor) {
				return true
			}
			if len(f.pattern) > 0 && f.pattern[0] != '*' && f.pattern[0] != '^' {
				// Skip ahead to the next place the first character is.
				next := strings.IndexByte(url[i+1:], f.pattern[0])
				if next < 0 {
					return false
				}
				i += next
			}
		}
		return false
	}
}

// isSeparator is the ^ of the lists: anything but a letter, a digit or one
// of _ - . %.
func isSeparator(c byte) bool {
	return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == '%')
}

// glob tells whether pattern matches the start of s, or with whole all of
// s. * matches any run of characters; ^ a separator or the end of s.
func glob(pattern, s string, whole bool) bool {
	p, i := 0, 0
	star, starAt := -1, 0
	for {
		if p == len(pattern) {
			if !whole || i == len(s) {
				return true
			}
		} else {
			switch c := pattern[p]; {
			case c == '*':
				star, starAt = p, i
				p++
				continue
			case i < len(s) && (c == s[i] || c == '^' && isSeparator(s[i])):
				p++
				i++
				continue
			case c == '^' && i == len(s):
				p++
				continue
			}
		}
		if star < 0 || starAt >= len(s) {
			return false
		}
		starAt++
		p, i = star+1, starAt
	}
}

// tokens are a filter's candidate index keys: runs of letters and digits in
// its pattern that are whole tokens of any URL it matches (not cut by a
// wildcard or an unanchored end).
func (f *networkFilter) tokens() []string {
	if f.re != nil {
		return nil
	}
	p := f.pattern
	var out []string
	for i := 0; i < len(p); {
		if !isTokenChar(p[i]) {
			i++
			continue
		}
		j := i
		for j < len(p) && isTokenChar(p[j]) {
			j++
		}
		startOK := i > 0 && p[i-1] != '*' || i == 0 && (f.hostAnchor || f.leftAnchor)
		endOK := j < len(p) && p[j] != '*' || j == len(p) && f.rightAnchor
		if startOK && endOK && j-i >= 2 {
			out = append(out, p[i:j])
		}
		i = j
	}
	return out
}

func isTokenChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c == '%'
}

// urlTokens are the distinct tokens of a lowercased URL.
func urlTokens(url string) []string {
	var out []string
	seen := map[string]bool{}
	for i := 0; i < len(url); {
		if !isTokenChar(url[i]) {
			i++
			continue
		}
		j := i
		for j < len(url) && isTokenChar(url[j]) {
			j++
		}
		if t := url[i:j]; j-i >= 2 && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
		i = j
	}
	return out
}
