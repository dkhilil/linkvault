package safefetch

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// titleRegexp is the TS /<title.*>([^<]*)<\/title>/, quirks included
// (case-sensitive, greedy, matches <titlefoo>); a JavaScript "." matches
// anything but line terminators.
var titleRegexp = regexp.MustCompile(`<title[^\n\r\x{2028}\x{2029}]*>([^<]*)</title>`)

// titleTimeout bounds getting the response, as the TS Promise.race does;
// reading the body is bounded by ctx only.
var titleTimeout = 10 * time.Second

// TitleAndHeaders is fetchTitleAndHeaders: the page title and the response
// headers of rawURL fetched with c, or, when content is not empty, the title
// found in content and nil headers. Any failure gives "" and nil; so does a
// rawURL not starting with http:// or https:// (case-sensitive).
func TitleAndHeaders(ctx context.Context, c *Client, rawURL string, content string) (title string, header http.Header) {
	if content != "" {
		return findTitle([]byte(content)), nil
	}
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		return "", nil
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	timer := time.AfterFunc(titleTimeout, cancel)
	resp, err := c.Get(ctx, rawURL)
	if !timer.Stop() {
		if err == nil {
			resp.Body.Close()
		}
		return "", nil
	}
	if err != nil {
		return "", nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", nil
	}
	return findTitle(body), resp.Header
}

func findTitle(text []byte) string {
	m := titleRegexp.FindSubmatchIndex(text)
	if m == nil {
		return ""
	}
	return decodeUTF8(text[m[2]:m[3]])
}

// decodeUTF8 decodes like Node's Buffer#toString: each maximal invalid
// subsequence becomes one U+FFFD.
func decodeUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if r != utf8.RuneError || size > 1 {
			sb.Write(b[:size])
			b = b[size:]
			continue
		}
		sb.WriteRune(utf8.RuneError)
		b = b[invalidPrefixLen(b):]
	}
	return sb.String()
}

// invalidPrefixLen is the length of the maximal subpart of an ill-formed
// sequence at the start of b (Unicode 3.9, WHATWG UTF-8 decoder).
func invalidPrefixLen(b []byte) int {
	lo, hi := byte(0x80), byte(0xbf)
	var need int
	switch c := b[0]; {
	case c >= 0xc2 && c <= 0xdf:
		need = 1
	case c == 0xe0:
		need, lo = 2, 0xa0
	case c == 0xed:
		need, hi = 2, 0x9f
	case c >= 0xe1 && c <= 0xef:
		need = 2
	case c == 0xf0:
		need, lo = 3, 0x90
	case c == 0xf4:
		need, hi = 3, 0x8f
	case c >= 0xf1 && c <= 0xf3:
		need = 3
	default:
		return 1
	}
	n := 1
	for ; n <= need && n < len(b); n++ {
		if b[n] < lo || b[n] > hi {
			break
		}
		lo, hi = 0x80, 0xbf
	}
	return n
}
