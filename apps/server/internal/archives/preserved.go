package archives

import (
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/nextauth"
	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// Preserved formats are served on the user content domain
// (NEXT_PUBLIC_USER_CONTENT_DOMAIN) through short-lived signed URLs, so the
// user-controlled HTML of a monolith page never runs on the app's origin.

const (
	preservedScope = "preserved-format"
	preservedTTL   = 300 * time.Second
)

var errNoUserContentDomain = errors.New("User content domain is not configured.")

// createPreservedFormatURL is createPreservedFormatUrl: the view URL of a
// file on the user content domain, with a token (a next-auth JWE) valid
// for five minutes.
func (h *Handler) createPreservedFormatURL(linkID float64, filePath string, format float64) (string, error) {
	domain := h.Config.Public.UserContentDomain
	if domain == "" {
		return "", errNoUserContentDomain
	}
	if s := suffix(format); s == "" || !strings.HasSuffix(filePath, s) {
		return "", errors.New("Invalid archived format.")
	}
	token, err := h.Tokens.Codec.Encode(nextauth.Token{
		"id":       0,
		"scope":    preservedScope,
		"linkId":   linkID,
		"filePath": filePath,
		"format":   format,
	}, preservedTTL)
	if err != nil {
		return "", err
	}
	return domain + "/api/v1/preserved/view?token=" + url.QueryEscape(token), nil
}

// preservedToken is a decoded view token.
type preservedToken struct {
	LinkID   float64
	FilePath string
	Format   float64
	Exp      float64
}

// decodePreservedFormatToken is decodePreservedFormatToken: the token's
// claims when it decrypts, hasn't expired (with next-auth's tolerance) and
// has the shape createPreservedFormatURL gives it; nil otherwise.
func decodePreservedFormatToken(codec *nextauth.Codec, token string) *preservedToken {
	claims, err := codec.Decode(token)
	if err != nil {
		return nil
	}
	number := func(key string) (float64, bool) {
		n, ok := claims[key].(json.Number)
		if !ok {
			return 0, false
		}
		f, err := n.Float64()
		return f, err == nil
	}
	linkID, okLink := number("linkId")
	format, okFormat := number("format")
	_, okIat := number("iat")
	exp, okExp := number("exp")
	filePath, okPath := claims["filePath"].(string)
	scope, _ := claims["scope"].(string)
	s := ""
	if okFormat {
		s = suffix(format)
	}
	if scope != preservedScope || !okLink || math.IsInf(linkID, 0) || !okPath || s == "" || !strings.HasSuffix(filePath, s) || !okIat || !okExp {
		return nil
	}
	return &preservedToken{LinkID: linkID, FilePath: filePath, Format: format, Exp: exp}
}

// preservedToken answers the signed view URL of a format the user may see.
func (h *Handler) preservedToken(w http.ResponseWriter, r *http.Request) {
	if h.Config.Public.UserContentDomain == "" {
		httpx.Response(w, http.StatusBadRequest, errNoUserContentDomain.Error())
		return
	}
	ctx := r.Context()
	fail := func(err error) {
		slog.Error("could not create an archived format URL", "error", err)
		httpx.Response(w, http.StatusInternalServerError, err.Error())
	}

	userID, err := h.userID(r)
	if err != nil {
		fail(err)
		return
	}
	format := float64(formatMonolith)
	if values := r.URL.Query()["format"]; len(values) > 0 {
		format = js.Number(values[0])
	}
	a, message, err := resolveAccessibleArchive(ctx, h.Pool, api.QueryNumber(r, "linkId"), format, false, userID)
	if err != nil {
		fail(err)
		return
	}
	if message != "" {
		httpx.Response(w, http.StatusUnauthorized, message)
		return
	}

	exists, err := h.Storage.Exists(ctx, a.FilePath)
	if err != nil {
		fail(err)
		return
	}
	if !exists {
		httpx.Response(w, http.StatusNotFound, "Archived format not found.")
		return
	}
	u, err := h.createPreservedFormatURL(a.LinkID, a.FilePath, a.Format)
	if err != nil {
		fail(err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.Response(w, http.StatusOK, map[string]any{"url": u})
}

// preservedView serves the file of a view token, only on the user content
// domain.
func (h *Handler) preservedView(w http.ResponseWriter, r *http.Request) {
	origin := h.Config.Public.UserContentDomain
	if origin == "" {
		httpx.Response(w, http.StatusBadRequest, errNoUserContentDomain.Error())
		return
	}
	scheme, host, ok := splitURL(origin)
	if !ok {
		httpx.ServerError(w, r, errors.New("NEXT_PUBLIC_USER_CONTENT_DOMAIN is not a URL"))
		return
	}
	contentHost, ok := normalizeHost(host, scheme)
	if requestHost, okRequest := requestHost(r, scheme); !ok || !okRequest || requestHost != contentHost {
		httpx.Response(w, http.StatusForbidden, "Invalid user content host.")
		return
	}

	query := r.URL.Query()
	encoded := query.Get("token")
	if encoded == "" {
		httpx.Response(w, http.StatusUnauthorized, "Missing archived format token.")
		return
	}
	token := decodePreservedFormatToken(h.Tokens.Codec, encoded)
	if token == nil || token.Exp <= float64(h.Now().Unix()) {
		httpx.Response(w, http.StatusUnauthorized, "Invalid archived format token.")
		return
	}

	body, contentType, status, err := h.readFile(r.Context(), token.FilePath)
	if err != nil {
		slog.Error("could not load an archived format", "error", err)
		httpx.Response(w, http.StatusInternalServerError, "Failed to load archived format.")
		return
	}
	if body == nil {
		// Sent as is, without the headers below.
		sendText(w, status, "", fileNotFound)
		return
	}

	isDownload := query.Get("download") == "1"
	header := w.Header()
	if contentType == "text/html" {
		header.Set("Content-Type", "text/html; charset=utf-8")
	} else {
		header.Set("Content-Type", contentType)
	}
	header.Set("Cache-Control", "private, no-store")
	header.Set("X-Robots-Tag", "noindex, nofollow")
	header.Set("X-Content-Type-Options", "nosniff")
	// Keeps user-controlled HTML shown inline from running scripts; a
	// download isn't rendered as a document.
	if !isDownload && strings.HasPrefix(contentType, "text/html") {
		header.Set("Content-Security-Policy", "sandbox")
	}
	if isDownload {
		header.Set("Content-Disposition", `attachment; filename="`+downloadFilename(token.Format, token.FilePath)+`"`)
	}
	send(w, http.StatusOK, body)
}

// downloadFilename names a downloaded format.
func downloadFilename(format float64, filePath string) string {
	switch format {
	case formatMonolith:
		return "Webpage.html"
	case formatPDF:
		return "PDF.pdf"
	case formatPNG, formatJPEG:
		return "Screenshot" + path.Ext(filePath)
	case formatReadability:
		return "Readable.json"
	}
	return path.Base(filePath)
}

// requestHost is the host the request was sent to: the first
// X-Forwarded-Host, else the host of the first Forwarded entry, else Host;
// normalized like the user content domain's.
func requestHost(r *http.Request, scheme string) (string, bool) {
	if forwarded := strings.Join(r.Header.Values("X-Forwarded-Host"), ", "); forwarded != "" {
		first, _, _ := strings.Cut(forwarded, ",")
		return normalizeHost(first, scheme)
	}
	if host := forwardedHost(strings.Join(r.Header.Values("Forwarded"), ", ")); host != "" {
		return normalizeHost(host, scheme)
	}
	if r.Host == "" {
		return "", false
	}
	return normalizeHost(r.Host, scheme)
}

var forwardedHostParam = regexp.MustCompile(`(?i)(?:^|;)\s*host=("[^"]+"|[^;]+)`)

// forwardedHost is the host parameter of the first entry of a Forwarded
// header (RFC 7239).
func forwardedHost(header string) string {
	first, _, _ := strings.Cut(header, ",")
	m := forwardedHostParam.FindStringSubmatch(first)
	if m == nil {
		return ""
	}
	return jsTrim(strings.TrimSuffix(strings.TrimPrefix(m[1], `"`), `"`))
}

// defaultPorts are the special schemes' ports the URL parser leaves out.
var defaultPorts = map[string]string{"http:": "80", "https:": "443", "ws:": "80", "wss:": "443", "ftp:": "21"}

// normalizeHost is the host (lowercase, with the port unless it's the
// scheme's default) of value, a host or a URL; scheme ("https:") is used
// for a bare host. ok is false when the URL parser would refuse it.
func normalizeHost(value, scheme string) (string, bool) {
	value = jsTrim(value)
	if value == "" {
		return "", false
	}
	if !strings.Contains(value, "://") {
		value = scheme + "//" + value
	}
	scheme, host, ok := splitURL(value)
	if !ok {
		return "", false
	}

	hostname, port := host, ""
	if i := strings.LastIndexByte(host, ':'); i >= 0 && !strings.Contains(host[i:], "]") {
		hostname, port = host[:i], host[i+1:]
	}
	if _, special := defaultPorts[scheme]; special || scheme == "file:" {
		parsed, err := safefetch.ParseHost(hostname)
		if err != nil {
			return "", false
		}
		hostname = parsed
	}
	hostname = strings.ToLower(hostname)
	if port != "" {
		for _, c := range port {
			if c < '0' || c > '9' {
				return "", false
			}
		}
		port = strings.TrimLeft(port, "0")
		if port == "" {
			port = "0"
		}
		if len(port) > 5 || (len(port) == 5 && port > "65535") {
			return "", false
		}
	}
	if port == "" || port == defaultPorts[scheme] {
		return hostname, true
	}
	return hostname + ":" + port, true
}

// splitURL is the scheme ("https:") and the host[:port] of an absolute URL
// the way the WHATWG parser reads them; ok is false when it wouldn't parse.
func splitURL(raw string) (scheme, host string, ok bool) {
	raw = jsTrim(raw)
	if !validate.CanParseURL(raw) {
		return "", "", false
	}
	raw = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(raw)
	colon := strings.IndexByte(raw, ':')
	scheme = strings.ToLower(raw[:colon+1])
	rest := raw[colon+1:]
	_, special := defaultPorts[scheme]
	if special {
		rest = strings.TrimLeft(rest, `/\`)
	} else if after, found := strings.CutPrefix(rest, "//"); found {
		rest = after
	} else {
		return scheme, "", true
	}
	end := len(rest)
	for i := range len(rest) {
		if c := rest[i]; c == '/' || c == '?' || c == '#' || (special && c == '\\') {
			end = i
			break
		}
	}
	authority := rest[:end]
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		authority = authority[at+1:]
	}
	return scheme, authority, true
}

// jsTrim is String.prototype.trim.
func jsTrim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '\ufeff' })
}
