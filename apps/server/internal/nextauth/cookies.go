package nextauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Browsers drop cookies over 4096 bytes, so like next-auth a long session
// token is split over numbered cookies (name.0, name.1, ...).
const chunkSize = 4096 - 163

// Cookies names and writes next-auth's cookies. Secure cookies (and their
// __Secure-/__Host- prefixes) are used when NEXTAUTH_URL is https.
type Cookies struct {
	Secure bool
}

func (c Cookies) SessionName() string {
	if c.Secure {
		return "__Secure-next-auth.session-token"
	}
	return "next-auth.session-token"
}

func (c Cookies) CSRFName() string {
	if c.Secure {
		return "__Host-next-auth.csrf-token"
	}
	return "next-auth.csrf-token"
}

func (c Cookies) cookie(name, value string) *http.Cookie {
	return &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   c.Secure,
	}
}

// SessionToken joins the session cookie chunks of a request, in order.
func (c Cookies) SessionToken(r *http.Request) string {
	chunks := c.sessionChunks(r)
	if len(chunks) == 0 {
		return ""
	}

	suffix := func(name string) int {
		n, _ := strconv.Atoi(name[strings.LastIndex(name, ".")+1:])
		return n
	}
	sort.SliceStable(chunks, func(i, j int) bool { return suffix(chunks[i].Name) < suffix(chunks[j].Name) })

	var token strings.Builder
	for _, chunk := range chunks {
		token.WriteString(chunk.Value)
	}
	return token.String()
}

func (c Cookies) sessionChunks(r *http.Request) []*http.Cookie {
	var chunks []*http.Cookie
	for _, cookie := range r.Cookies() {
		if strings.HasPrefix(cookie.Name, c.SessionName()) {
			chunks = append(chunks, cookie)
		}
	}
	return chunks
}

// SetSession replaces the request's session cookies with token, removing
// chunks the new token no longer needs.
func (c Cookies) SetSession(w http.ResponseWriter, r *http.Request, token string, expires time.Time) {
	count := (len(token) + chunkSize - 1) / chunkSize
	written := make(map[string]bool, count)

	for i := range count {
		name := c.SessionName()
		if count > 1 {
			name += "." + strconv.Itoa(i)
		}
		cookie := c.cookie(name, token[i*chunkSize:min((i+1)*chunkSize, len(token))])
		cookie.Expires = expires
		http.SetCookie(w, cookie)
		written[name] = true
	}

	for _, old := range c.sessionChunks(r) {
		if !written[old.Name] {
			c.expire(w, old.Name)
		}
	}
}

// ClearSession removes every session cookie chunk of the request.
func (c Cookies) ClearSession(w http.ResponseWriter, r *http.Request) {
	for _, old := range c.sessionChunks(r) {
		c.expire(w, old.Name)
	}
}

func (c Cookies) expire(w http.ResponseWriter, name string) {
	cookie := c.cookie(name, "")
	cookie.MaxAge = -1
	http.SetCookie(w, cookie)
}

// CSRF implements next-auth's double-submit CSRF token: the cookie holds the
// token and a hash of it with the secret, the form posts the token back.
type CSRF struct {
	Cookies Cookies
	Secret  string
}

func (c CSRF) hash(token string) string {
	sum := sha256.Sum256([]byte(token + c.Secret))
	return hex.EncodeToString(sum[:])
}

// cookieToken returns the token of a valid CSRF cookie, or "".
func (c CSRF) cookieToken(r *http.Request) string {
	cookie, err := r.Cookie(c.Cookies.CSRFName())
	if err != nil {
		return ""
	}
	token, hash, ok := strings.Cut(cookie.Value, "|")
	if !ok || subtle.ConstantTimeCompare([]byte(hash), []byte(c.hash(token))) != 1 {
		return ""
	}
	return token
}

// Token returns the request's CSRF token, issuing a new cookie when it has no
// valid one.
func (c CSRF) Token(w http.ResponseWriter, r *http.Request) string {
	if token := c.cookieToken(r); token != "" {
		return token
	}

	var b [32]byte
	rand.Read(b[:])
	token := hex.EncodeToString(b[:])
	http.SetCookie(w, c.Cookies.cookie(c.Cookies.CSRFName(), token+"|"+c.hash(token)))
	return token
}

// Verify checks a posted token against the request's CSRF cookie.
func (c CSRF) Verify(r *http.Request, posted string) bool {
	token := c.cookieToken(r)
	return token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(posted)) == 1
}
