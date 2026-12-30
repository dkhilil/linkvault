package preserve

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/dkhilil/linkvault/apps/server/internal/browser"
)

// Choosing an image of a <picture> or srcset without a browser: the media
// queries and sizes a page gives are evaluated for the window pages are
// captured in. What these functions can't evaluate never matches, so a
// page's unusual queries fall back to the image it offers everyone.

const (
	viewWidth  = float64(browser.ViewportWidth)
	viewHeight = float64(browser.ViewportHeight)
	// fontSize is the browser's default, what em and rem in media
	// queries and sizes refer to.
	fontSize = 16
)

// matchMedia tells whether a media query list matches the capture window;
// an empty list matches.
func matchMedia(list string) bool {
	if strings.TrimSpace(list) == "" {
		return true
	}
	for _, query := range splitTopLevel(strings.ToLower(list), ',') {
		if matchQuery(strings.TrimSpace(query)) {
			return true
		}
	}
	return false
}

// matchQuery is one query of a list: "screen and (min-width: 768px)".
// A query with a part it can't evaluate doesn't match, negated or not.
func matchQuery(query string) bool {
	negate := false
	if rest, ok := strings.CutPrefix(query, "not "); ok {
		negate, query = true, rest
	} else if rest, ok := strings.CutPrefix(query, "only "); ok {
		query = rest
	}
	parts, ok := splitAnd(query)
	if !ok {
		return false
	}
	all := true
	for _, part := range parts {
		matches, known := matchPart(strings.TrimSpace(part))
		if !known {
			return false
		}
		all = all && matches
	}
	return all != negate
}

// splitAnd splits a query at its top-level "and"s; ok is false for an
// "or", which only nested conditions of newer pages use.
func splitAnd(query string) ([]string, bool) {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(query); i++ {
		switch query[i] {
		case '(':
			depth++
		case ')':
			depth--
		default:
			if depth != 0 || (i > 0 && !isCSSSpace(query[i-1]) && query[i-1] != ')') {
				continue
			}
			word := ""
			for _, w := range []string{"and", "or"} {
				end := i + len(w)
				if strings.HasPrefix(query[i:], w) && (end == len(query) || isCSSSpace(query[end]) || query[end] == '(') {
					word = w
					break
				}
			}
			switch word {
			case "or":
				return nil, false
			case "and":
				parts = append(parts, query[start:i])
				start = i + len(word)
				i = start - 1
			}
		}
	}
	return append(parts, query[start:]), true
}

// matchPart is a media type or one parenthesised feature.
func matchPart(part string) (matches, known bool) {
	switch part {
	case "all", "screen":
		return true, true
	case "print", "speech", "tty", "tv", "projection", "handheld", "braille", "embossed", "aural":
		return false, true
	}
	inner, ok := strings.CutPrefix(part, "(")
	if !ok {
		return false, false
	}
	inner, ok = strings.CutSuffix(inner, ")")
	if !ok {
		return false, false
	}
	inner = strings.TrimSpace(inner)
	if name, value, ok := strings.Cut(inner, ":"); ok {
		return matchFeature(strings.TrimSpace(name), strings.TrimSpace(value))
	}
	if m := featureRange.FindStringSubmatch(inner); m != nil {
		return matchRange(m[1:])
	}
	switch inner {
	case "color", "hover", "any-hover", "pointer", "any-pointer":
		return true, true
	case "monochrome", "grid":
		return false, true
	}
	return false, false
}

// featureRange is the range form of a feature: "width >= 768px",
// "768px <= width" or "400px < width < 900px".
var featureRange = regexp.MustCompile(`^([a-z0-9.-]+)\s*(<=|>=|<|>|=)\s*([a-z0-9.-]+)(?:\s*(<=|>=|<|>|=)\s*([a-z0-9.-]+))?$`)

// matchRange evaluates the submatches of featureRange.
func matchRange(m []string) (matches, known bool) {
	terms := []string{m[0], m[2]}
	ops := []string{m[1]}
	if m[3] != "" {
		terms, ops = append(terms, m[4]), append(ops, m[3])
	}
	// The feature is one term, the others are lengths.
	values := make([]float64, len(terms))
	feature := -1
	for i, term := range terms {
		switch term {
		case "width":
			values[i], feature = viewWidth, i
		case "height":
			values[i], feature = viewHeight, i
		default:
			v, ok := cssLength(term)
			if !ok {
				return false, false
			}
			values[i] = v
		}
	}
	if feature < 0 {
		return false, false
	}
	for i, op := range ops {
		a, b := values[i], values[i+1]
		var holds bool
		switch op {
		case "<":
			holds = a < b
		case "<=":
			holds = a <= b
		case ">":
			holds = a > b
		case ">=":
			holds = a >= b
		case "=":
			holds = a == b
		}
		if !holds {
			return false, true
		}
	}
	return true, true
}

// matchFeature is "(name: value)".
func matchFeature(name, value string) (matches, known bool) {
	compare := func(actual float64, v float64, ok bool, prefix string) (bool, bool) {
		if !ok {
			return false, false
		}
		switch prefix {
		case "min-":
			return actual >= v, true
		case "max-":
			return actual <= v, true
		}
		return actual == v, true
	}
	prefix := ""
	base := name
	for _, p := range []string{"-webkit-min-", "-webkit-max-", "min-", "max-"} {
		if rest, ok := strings.CutPrefix(name, p); ok {
			prefix, base = strings.TrimPrefix(p, "-webkit-"), rest
			break
		}
	}
	switch base {
	case "width":
		v, ok := cssLength(value)
		return compare(viewWidth, v, ok, prefix)
	case "height":
		v, ok := cssLength(value)
		return compare(viewHeight, v, ok, prefix)
	case "aspect-ratio":
		w, h, ok := strings.Cut(value, "/")
		if !ok {
			return false, false
		}
		a, errA := strconv.ParseFloat(strings.TrimSpace(w), 64)
		b, errB := strconv.ParseFloat(strings.TrimSpace(h), 64)
		if errA != nil || errB != nil || b == 0 {
			return false, false
		}
		return compare(viewWidth/viewHeight, a/b, true, prefix)
	case "device-pixel-ratio":
		v, err := strconv.ParseFloat(value, 64)
		return compare(1, v, err == nil, prefix)
	case "resolution":
		v, ok := resolution(value)
		return compare(1, v, ok, prefix)
	}
	if prefix != "" {
		return false, false
	}
	switch name + ":" + value {
	case "orientation:landscape", "prefers-color-scheme:light", "prefers-reduced-motion:no-preference",
		"hover:hover", "any-hover:hover", "pointer:fine", "any-pointer:fine", "scripting:none":
		return true, true
	case "orientation:portrait", "prefers-color-scheme:dark", "prefers-reduced-motion:reduce",
		"hover:none", "any-hover:none", "pointer:coarse", "pointer:none", "any-pointer:coarse", "any-pointer:none",
		"scripting:enabled", "scripting:initial-only":
		return false, true
	}
	return false, false
}

// resolution is a resolution in dots per CSS pixel: 2dppx, 2x, 192dpi.
func resolution(value string) (float64, bool) {
	// Longest first: "2dppx" ends in "x" too.
	for _, unit := range []struct {
		suffix string
		scale  float64
	}{{"dppx", 1}, {"dpcm", 2.54 / 96}, {"dpi", 1.0 / 96}, {"x", 1}} {
		if number, ok := strings.CutSuffix(value, unit.suffix); ok {
			v, err := strconv.ParseFloat(number, 64)
			return v * unit.scale, err == nil
		}
	}
	return 0, false
}

// cssLength is a length in CSS pixels, for the units media queries and
// sizes use; vw is the capture window's width.
func cssLength(value string) (float64, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "0" {
		return 0, true
	}
	for _, unit := range []struct {
		suffix string
		scale  float64
	}{{"rem", fontSize}, {"em", fontSize}, {"px", 1}, {"vw", viewWidth / 100}, {"vh", viewHeight / 100}} {
		if number, ok := strings.CutSuffix(value, unit.suffix); ok {
			v, err := strconv.ParseFloat(number, 64)
			return v * unit.scale, err == nil
		}
	}
	return 0, false
}

// slotWidth is the width a sizes attribute gives an image in the capture
// window: its first entry whose condition matches. A length it can't
// evaluate, calc() say, counts as the whole window, which picks an image
// at least as large as the one the browser showed.
func slotWidth(sizes string) float64 {
	for _, entry := range splitTopLevel(sizes, ',') {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		condition, length := splitSizesEntry(entry)
		if condition != "" && !matchMedia(condition) {
			continue
		}
		if w, ok := cssLength(length); ok && w > 0 {
			return w
		}
		return viewWidth
	}
	return viewWidth
}

// splitSizesEntry splits "(min-width: 992px) 33vw" into its condition and
// its length; a length that is a function, calc(...), runs from the
// function's name.
func splitSizesEntry(entry string) (condition, length string) {
	start := strings.LastIndexFunc(entry, func(r rune) bool { return r < 0x80 && isCSSSpace(byte(r)) }) + 1
	if strings.HasSuffix(entry, ")") {
		depth := 0
		for i := len(entry) - 1; i >= 0; i-- {
			switch entry[i] {
			case ')':
				depth++
			case '(':
				depth--
			}
			if depth == 0 {
				start = i
				for start > 0 && isCSSNameByte(entry[start-1]) {
					start--
				}
				break
			}
		}
	}
	return strings.TrimSpace(entry[:start]), entry[start:]
}

// splitTopLevel splits at sep outside parentheses.
func splitTopLevel(s string, sep byte) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
		case sep:
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, s[start:])
}

func isCSSSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

func isCSSNameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c >= 0x80
}
