// Package favicon serves /api/v1/getFavicon: a site's icon from Google's or
// DuckDuckGo's favicon service, so browsers don't ask those services about
// every site in a user's links.
package favicon

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
)

const (
	// sourceTimeout bounds each service until it answers; the icon itself
	// then streams without a deadline.
	sourceTimeout = 1500 * time.Millisecond

	redirectCacheControl = "public, max-age=3600"
	iconCacheControl     = "public, max-age=86400, s-maxage=2592000, stale-while-revalidate=604800, immutable"
	noIconCacheControl   = "public, max-age=3600, s-maxage=86400, stale-while-revalidate=604800"
)

// Sources are the favicon services asked in turn for a site's origin and
// hostname (as the URL standard serialises them).
func Sources(origin, hostname string) []string {
	return []string{
		"https://t2.gstatic.com/faviconV2?client=SOCIAL&type=FAVICON&fallback_opts=TYPE,SIZE,URL&url=" + encodeURIComponent(origin) + "&size=64",
		"https://icons.duckduckgo.com/ip3/" + hostname + ".ico",
	}
}

type Handler struct {
	// Fetch asks the services; their redirects get the SSRF checks too.
	Fetch *safefetch.Client
	// Sources lists the services; nil means the package Sources.
	Sources func(origin, hostname string) []string
}

func (h *Handler) Register(mux *http.ServeMux) {
	api.Handle(mux, "/api/v1/getFavicon", api.Methods{"GET": h.get})
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	raw, ok := firstQueryValue(r.URL.RawQuery, "url")
	if !ok || raw == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	decoded, ok := decodeURIComponent(raw)
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	origin, hostname, ok := parseOrigin(decoded)
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// One URL per site, so caches hold one icon per site.
	canonical := "/api/v1/getFavicon?url=" + encodeURIComponent(origin)
	if r.RequestURI != canonical {
		w.Header().Set("Cache-Control", redirectCacheControl)
		w.Header().Set("Location", canonical)
		w.Header()["Content-Type"] = nil
		w.WriteHeader(http.StatusPermanentRedirect)
		io.WriteString(w, canonical)
		return
	}

	sources := h.Sources
	if sources == nil {
		sources = Sources
	}
	for _, src := range sources(origin, hostname) {
		resp, cancel := h.fetchImage(r.Context(), src)
		if resp == nil {
			continue
		}
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		w.Header().Set("Cache-Control", iconCacheControl)
		w.WriteHeader(http.StatusOK)
		io.Copy(w, resp.Body)
		resp.Body.Close()
		cancel()
		return
	}

	w.Header().Set("Cache-Control", noIconCacheControl)
	w.WriteHeader(http.StatusNoContent)
}

// fetchImage is a successful image response from src, or nil. Call cancel
// once the body has been read.
func (h *Handler) fetchImage(ctx context.Context, src string) (*http.Response, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(sourceTimeout, cancel)
	resp, err := h.Fetch.Get(ctx, src)
	// A timer that already fired has cancelled the request.
	if !timer.Stop() || err != nil {
		if err == nil {
			resp.Body.Close()
		}
		cancel()
		return nil, nil
	}
	contentType := resp.Header.Get("Content-Type")
	// Statuses without a body have a null body in fetch.
	if resp.StatusCode < 200 || resp.StatusCode > 299 || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusResetContent ||
		!strings.HasPrefix(strings.ToLower(contentType), "image/") {
		resp.Body.Close()
		cancel()
		return nil, nil
	}
	return resp, cancel
}

// firstQueryValue is the first value of key in a query string as Next.js
// parsed it (URLSearchParams): "+" is a space, and percent signs that don't
// start an escape stay as they are, unlike net/url, which drops such pairs.
func firstQueryValue(rawQuery, key string) (string, bool) {
	for pair := range strings.SplitSeq(rawQuery, "&") {
		name, value, _ := strings.Cut(pair, "=")
		if decodeFormComponent(name) == key {
			return decodeFormComponent(value), true
		}
	}
	return "", false
}

func decodeFormComponent(s string) string {
	s = strings.ReplaceAll(s, "+", " ")
	if !strings.Contains(s, "%") {
		return s
	}
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			b = append(b, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 2
			continue
		}
		b = append(b, s[i])
	}
	return strings.ToValidUTF8(string(b), "\uFFFD")
}

// decodeURIComponent is JavaScript's: false where it throws (a malformed
// escape or one that isn't UTF-8).
func decodeURIComponent(s string) (string, bool) {
	if !strings.Contains(s, "%") {
		return s, true
	}
	decoded, err := url.PathUnescape(s)
	if err != nil || !isValidUTF8(decoded) {
		return "", false
	}
	return decoded, true
}

func isValidUTF8(s string) bool { return strings.ToValidUTF8(s, "") == s }

// encodeURIComponent is JavaScript's for ASCII input (an origin always is).
func encodeURIComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c >= 'a':
		return c - 'a' + 10
	}
	return c - 'A' + 10
}
