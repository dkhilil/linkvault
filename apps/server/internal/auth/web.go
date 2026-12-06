package auth

import (
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/nextauth"
)

// SessionMaxAge is how long a web session lasts without being refreshed.
const SessionMaxAge = 30 * 24 * time.Hour

// Web serves the browser sign-in routes under /api/v1/auth with next-auth's
// protocol (CSRF token, form posts answered with {"url": ...}), which the
// web app's session hooks use.
type Web struct {
	Codec       *nextauth.Codec
	Cookies     nextauth.Cookies
	CSRF        nextauth.CSRF
	Tokens      *Tokens
	Credentials *Credentials
	Store       *Store
	AuthURL     *url.URL // NEXTAUTH_URL, e.g. https://example.com/api/v1/auth
	Now         func() time.Time
}

func (h *Web) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/auth/csrf", h.csrf)
	mux.HandleFunc("GET /api/v1/auth/session", h.session)
	mux.HandleFunc("POST /api/v1/auth/callback/credentials", h.signIn)
	mux.HandleFunc("POST /api/v1/auth/signout", h.signOut)
}

func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "private, no-cache, no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")
}

func (h *Web) csrf(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"csrfToken": h.CSRF.Token(w, r)})
}

// session returns the signed in user and extends the session, or {} when
// nobody is signed in.
func (h *Web) session(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	empty := map[string]any{}

	raw := h.Cookies.SessionToken(r)
	if raw == "" {
		httpx.WriteJSON(w, http.StatusOK, empty)
		return
	}

	token, err := h.Codec.Decode(raw)
	if err != nil {
		h.Cookies.ClearSession(w, r)
		httpx.WriteJSON(w, http.StatusOK, empty)
		return
	}

	revoked, err := h.Tokens.Revoked(r.Context(), token)
	if err != nil {
		// A database error shouldn't sign anyone out; API requests check again once it's back.
		slog.Error("could not check if the session was revoked", "error", err)
	} else if revoked {
		h.Cookies.ClearSession(w, r)
		httpx.WriteJSON(w, http.StatusOK, empty)
		return
	}

	// Sessions from before session IDs existed get one on their next refresh.
	if token.String("sessionId") == "" {
		token["sessionId"] = nextauth.NewUUID()
	}

	expires := h.Now().Add(SessionMaxAge)
	refreshed, err := h.Codec.Encode(token, SessionMaxAge)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	h.Cookies.SetSession(w, r, refreshed, expires)

	user := map[string]any{}
	for claim, field := range map[string]string{"name": "name", "email": "email", "picture": "image", "id": "id"} {
		if v, ok := token[claim]; ok {
			user[field] = v
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"user":    user,
		"expires": expires.UTC().Format("2006-01-02T15:04:05.000Z"),
	})
}

func (h *Web) signIn(w http.ResponseWriter, r *http.Request) {
	form, raw, ok := h.form(w, r)
	if !ok {
		return
	}

	if !h.CSRF.Verify(r, form["csrfToken"]) {
		h.redirect(w, form, http.StatusForbidden, h.AuthURL.String()+"/signin?csrf=true")
		return
	}

	result, err := h.Credentials.Verify(r.Context(), form["username"], form["password"], raw["code"])
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	var failure string
	switch result.Status {
	case LoginSuccess:
	case LoginEmailNotVerified:
		failure = "Email not verified."
	case LoginInvalidCode, LoginTooManyAttempts:
		failure = result.Message
	default:
		failure = "Invalid credentials."
	}
	if failure != "" {
		h.redirect(w, form, http.StatusUnauthorized, h.AuthURL.String()+"/error?error="+url.QueryEscape(failure))
		return
	}

	user := result.User
	if user.Username == nil || *user.Username == "" {
		username := fmt.Sprintf("user%d", rand.IntN(1_000_000_001))
		if err := h.Store.SetUsername(r.Context(), user.ID, username, h.Now()); err != nil {
			httpx.ServerError(w, r, err)
			return
		}
	}

	token, err := h.Codec.Encode(nextauth.Token{
		"sub": user.ID,
		"id":  user.ID,
		// Stays the same across refreshes, so signing out can revoke every copy of this session.
		"sessionId":      nextauth.NewUUID(),
		"sessionVersion": user.SessionVersion,
	}, SessionMaxAge)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	h.Cookies.SetSession(w, r, token, h.Now().Add(SessionMaxAge))
	h.redirect(w, form, http.StatusOK, h.callbackURL(form["callbackUrl"]))
}

func (h *Web) signOut(w http.ResponseWriter, r *http.Request) {
	form, _, ok := h.form(w, r)
	if !ok {
		return
	}

	if !h.CSRF.Verify(r, form["csrfToken"]) {
		h.redirect(w, form, http.StatusForbidden, h.AuthURL.String()+"/signout?csrf=true")
		return
	}

	if raw := h.Cookies.SessionToken(r); raw != "" {
		// Web sessions aren't stored, so a signed out one is kept as a revoked token.
		if token, err := h.Codec.Decode(raw); err == nil && token.String("sessionId") != "" {
			if err := h.Store.RevokeWebSession(r.Context(), token.UserID(), token.String("sessionId"), token.Expires(), h.Now()); err != nil {
				slog.Error("could not revoke the web session", "error", err)
			}
		}
		h.Cookies.ClearSession(w, r)
	}

	h.redirect(w, form, http.StatusOK, h.callbackURL(form["callbackUrl"]))
}

// form reads the posted fields: the string ones in fields, every value in raw.
func (h *Web) form(w http.ResponseWriter, r *http.Request) (fields map[string]string, raw map[string]any, ok bool) {
	body, err := httpx.Body(w, r)
	if err != nil {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return nil, nil, false
	}

	fields = map[string]string{}
	raw, _ = body.(map[string]any)
	for k, v := range raw {
		if s, ok := v.(string); ok {
			fields[k] = s
		}
	}
	return fields, raw, true
}

// redirect answers like next-auth: JSON {"url": ...} when the form asked for
// it with json=true, a 302 otherwise.
func (h *Web) redirect(w http.ResponseWriter, form map[string]string, status int, location string) {
	if form["json"] == "true" {
		httpx.WriteJSON(w, status, map[string]string{"url": location})
		return
	}
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusFound)
}

// callbackURL keeps a callback URL on this site, as next-auth's default
// redirect callback does: relative paths are resolved, other origins dropped.
func (h *Web) callbackURL(callback string) string {
	origin := h.AuthURL.Scheme + "://" + h.AuthURL.Host
	if callback == "" {
		return origin
	}
	if callback[0] == '/' {
		return origin + callback
	}
	if u, err := url.Parse(callback); err == nil && u.Scheme+"://"+u.Host == origin {
		return callback
	}
	return origin
}
