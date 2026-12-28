package adblock

import "strings"

// cosmeticFilter is an element hiding filter: hide (or, as an exception,
// don't hide) what selector matches, on the sites of domains or, without
// them, everywhere.
type cosmeticFilter struct {
	selector  string
	exception bool
	domains   *domains
}

// procedural are the selector extensions of uBlock Origin and Adblock Plus,
// which aren't CSS.
var procedural = []string{
	":-abp-", ":has-text(", ":xpath(", ":upward(", ":matches-css", ":matches-path(", ":matches-attr(",
	":matches-prop(", ":matches-media(", ":min-text-length(", ":watch-attr(", ":remove(", ":remove-attr(",
	":remove-class(", ":style(", ":others(", ":if(", ":if-not(", ":nth-ancestor(", ":contains(", ":shadow(",
	":spath(",
}

// cosmeticSeparator finds a cosmetic filter's separator (##, #@# and the
// extended ones), whose left side is a list of sites; at is -1 for a
// network filter.
func cosmeticSeparator(line string) (at int, separator string) {
	for i := strings.IndexByte(line, '#'); i >= 0; {
		rest := line[i:]
		for _, sep := range []string{"##", "#@#", "#?#", "#@?#", "#$#", "#@$#", "#%#", "#@%#"} {
			if strings.HasPrefix(rest, sep) {
				// Site lists hold only names, commas, ~ and *.
				if strings.ContainsAny(line[:i], "/$|^@=") {
					return -1, ""
				}
				return i, sep
			}
		}
		next := strings.IndexByte(line[i+1:], '#')
		if next < 0 {
			break
		}
		i += 1 + next
	}
	return -1, ""
}

// parseCosmetic reads a cosmetic filter line split at its separator; ok is
// false for what isn't plain element hiding with a CSS selector.
func parseCosmetic(line string, at int, separator string) (*cosmeticFilter, bool) {
	if separator != "##" && separator != "#@#" {
		// Procedural filters, scriptlets and style injection.
		return nil, false
	}
	selector := strings.TrimSpace(line[at+len(separator):])
	if selector == "" || strings.HasPrefix(selector, "+js(") || strings.HasPrefix(selector, "^") ||
		strings.ContainsAny(selector, "{}") || strings.Contains(selector, "/*") {
		return nil, false
	}
	for _, p := range procedural {
		if strings.Contains(selector, p) {
			return nil, false
		}
	}
	f := &cosmeticFilter{selector: selector, exception: separator == "#@#"}
	if list := line[:at]; list != "" && list != "*" {
		d, ok := parseDomains(list, ",")
		if !ok {
			return nil, false
		}
		f.domains = d
	}
	return f, true
}

// key is the id ("#ad") or class (".banner") an element must have for a
// generic selector to match it, so the selector is only used on pages that
// have one; "" for a selector without one.
func (f *cosmeticFilter) key() string {
	s := f.selector
	if s[0] != '#' && s[0] != '.' || strings.ContainsRune(s, ',') {
		return ""
	}
	i := 1
	for i < len(s) && (s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z' || s[i] >= '0' && s[i] <= '9' || s[i] == '_' || s[i] == '-') {
		i++
	}
	if i == 1 || i < len(s) && s[i] == '\\' {
		// An escaped character is part of the name, which the key would cut.
		return ""
	}
	return s[:i]
}
