package auth

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/nextauth"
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
	raw := ""
	if scheme, value, _ := strings.Cut(r.Header.Get("Authorization"), " "); scheme == "Bearer" {
		value, _, _ = strings.Cut(value, " ")
		decoded, err := url.PathUnescape(value)
		if err != nil {
			return nil
		}
		raw = decoded
	} else {
		raw = t.Cookies.SessionToken(r)
	}
	if raw == "" {
		return nil
	}

	token, err := t.Codec.Decode(raw)
	if err != nil {
		return nil
	}
	return token
}

// Verify returns the request's token, or the message for a 401 response.
func (t *Tokens) Verify(r *http.Request) (nextauth.Token, string, error) {
	token := t.FromRequest(r)
	if token == nil || token.UserID() == 0 {
		return nil, "You must be logged in.", nil
	}

	const expired = "Your session has expired, please log in again."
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
