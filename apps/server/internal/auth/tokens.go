package auth

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dkhilil/linkvault/apps/server/internal/nextauth"
)

// Tokens resolves the session or API token of a request.
type Tokens struct {
	Codec   *nextauth.Codec
	Cookies nextauth.Cookies
	Store   *Store
	Now     func() time.Time
}

// FromRequest decodes the request's token, nil when it has none or it is
// invalid. A Bearer token wins over the session cookie, so a stale cookie in
// an app's cookie jar can't outrank the token the app sends.
func (t *Tokens) FromRequest(r *http.Request) nextauth.Token {
	token, _ := t.decode(r)
	return token
}

// decode is FromRequest with the reason a token was refused.
func (t *Tokens) decode(r *http.Request) (nextauth.Token, error) {
	raw := ""
	if scheme, value, _ := strings.Cut(r.Header.Get("Authorization"), " "); scheme == "Bearer" {
		value, _, _ = strings.Cut(value, " ")
		decoded, err := url.PathUnescape(value)
		if err != nil {
			return nil, err
		}
		raw = decoded
	} else {
		raw = t.Cookies.SessionToken(r)
	}
	if raw == "" {
		return nil, nil
	}
	return t.Codec.Decode(raw)
}

// Verify returns the request's token, or the message for a 401 response.
func (t *Tokens) Verify(r *http.Request) (nextauth.Token, string, error) {
	const expired = "Your session has expired, please log in again."
	token, err := t.decode(r)
	// An API key past its expiry date fails decoding; saying so tells the
	// app (such as the browser extension) to ask for a new one, where "not
	// logged in" sent users looking for a network problem.
	if errors.Is(err, nextauth.ErrExpired) {
		return nil, expired, nil
	}
	if token == nil || token.UserID() == 0 {
		return nil, "You must be logged in.", nil
	}
	if token.Expires().Before(t.Now()) {
		return nil, expired, nil
	}

	revoked, err := t.Revoked(r.Context(), token)
	if err != nil {
		return nil, "", err
	}
	if revoked {
		return nil, expired, nil
	}
	return token, "", nil
}

// Revoked reports whether a token was revoked. Access tokens and app
// sessions are stored by their jti, web sessions only once signed out (by
// session id); all web sessions of a user are revoked at once by bumping
// their session version, e.g. on a password change.
func (t *Tokens) Revoked(ctx context.Context, token nextauth.Token) (bool, error) {
	key := token.String("sessionId")
	if key == "" {
		key = token.String("jti")
	}

	revoked, found, err := t.Store.TokenRevoked(ctx, key)
	if err != nil || found {
		return revoked, err
	}

	version, found, err := t.Store.SessionVersion(ctx, token.UserID())
	if err != nil {
		return false, err
	}
	return found && version != token.SessionVersion(), nil
}
