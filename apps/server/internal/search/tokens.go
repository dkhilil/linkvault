package search

import (
	"math"
	"strings"
)

// Token is one part of a search query: general text, or a filter on a field
// (url, name, description, type, collection, pinned, public, before, after,
// tag), possibly negated with a leading "!".
type Token struct {
	Field    string
	Value    string
	Negative bool
}

// General is the Field of tokens that aren't filters.
const General = "general"

var fields = []string{"url", "name", "description", "type", "collection", "pinned", "public", "before", "after", "tag"}

// ParseTokens splits a search query like parseSearchTokens of the former
// apps/web/lib/api/searchQueryBuilder.ts, which the web UI, the mobile app
// and the browser extension were written against: words are separated by
// spaces, quotes (" or ') group words and are dropped, a backslash escapes
// the next character, and "field:value" or "!field:value" is a filter.
// filterLimit is Number(SEARCH_FILTER_LIMIT): when it isn't 0 or NaN,
// general tokens come first, followed by at most that many filters.
func ParseTokens(query string, filterLimit float64) []Token {
	var tokens []Token
	for _, raw := range splitQuery(query) {
		negative := false
		if rest, ok := strings.CutPrefix(raw, "!"); ok && fieldPrefix(rest) != "" {
			negative, raw = true, rest
		}
		token := Token{Field: General, Value: raw, Negative: negative}
		if field := fieldPrefix(raw); field != "" && len(raw) > len(field)+1 {
			token.Field, token.Value = field, raw[len(field)+1:]
		}
		tokens = append(tokens, token)
	}

	if filterLimit == 0 || math.IsNaN(filterLimit) {
		return tokens
	}
	var general, filters []Token
	for _, t := range tokens {
		if t.Field == General {
			general = append(general, t)
		} else {
			filters = append(filters, t)
		}
	}
	return append(general, filters[:sliceEnd(len(filters), filterLimit)]...)
}

// fieldPrefix is the field s starts with ("field:"), or "".
func fieldPrefix(s string) string {
	for _, f := range fields {
		if len(s) > len(f) && s[len(f)] == ':' && strings.HasPrefix(s, f) {
			return f
		}
	}
	return ""
}

// splitQuery is the reduce over searchQueryString.match(/\\?.|^$/g): "." skips
// line terminators, so they vanish, and a backslash before one stays a
// backslash. The result has at least one (possibly empty) token.
func splitQuery(query string) []string {
	var tokens []string
	var token strings.Builder
	quoted := false
	runes := []rune(query)
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		if lineTerminator(c) {
			continue
		}
		if c == '\\' && i+1 < len(runes) && !lineTerminator(runes[i+1]) {
			i++
			token.WriteRune(runes[i])
			continue
		}
		switch {
		case c == '"' || c == '\'':
			quoted = !quoted
		case c == ' ' && !quoted:
			tokens = append(tokens, token.String())
			token.Reset()
		default:
			token.WriteRune(c)
		}
	}
	return append(tokens, token.String())
}

func lineTerminator(c rune) bool {
	return c == '\n' || c == '\r' || c == '\u2028' || c == '\u2029'
}

// sliceEnd is where Array.prototype.slice(0, end) stops in a list of n.
func sliceEnd(n int, end float64) int {
	end = math.Trunc(end)
	if end < 0 {
		end += float64(n)
	}
	return int(math.Max(0, math.Min(end, float64(n))))
}
