package preserve

import (
	"regexp"
	"strings"
	"unicode/utf16"
)

// shortenText is s cut to at most n UTF-16 units, JavaScript's length,
// leaving out a character the cut would split (half of an emoji is text the
// database refuses).
func shortenText(s string, n int) string {
	units := 0
	for i, r := range s {
		units += utf16.RuneLen(r)
		if units > n {
			return s[:i]
		}
	}
	return s
}

// jsLength is a string's JavaScript length, in UTF-16 units.
func jsLength(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// isJSSpace is JavaScript's white space and line terminators, what trim()
// and \s take.
func isJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', '\u00a0', '\u1680', '\u2028', '\u2029', '\u202f', '\u205f', '\u3000', '\ufeff':
		return true
	}
	return '\u2000' <= r && r <= '\u200a'
}

// jsTrim is String.prototype.trim.
func jsTrim(s string) string { return strings.TrimFunc(s, isJSSpace) }

var (
	repeatedSpaces = regexp.MustCompile(`  +`)
	lineBreaks     = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")
)

// cleanText is how the reader text is kept for search: runs of spaces made
// one, then each line break a space.
func cleanText(s string) string {
	return lineBreaks.Replace(repeatedSpaces.ReplaceAllString(s, " "))
}
