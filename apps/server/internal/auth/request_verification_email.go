package auth

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
)

// RequestVerificationEmail serves POST
// /api/v1/auth/request-verification-email: it emails a new code to an
// unverified account. The code is only accepted together with the account's
// password (see Credentials.Verify).
func (h *Email) RequestVerificationEmail(w http.ResponseWriter, r *http.Request) {
	body, ok := httpx.ReadBody(w, r)
	if !ok {
		return
	}
	if h.Credentials.Mailer == nil {
		httpx.Response(w, http.StatusBadRequest, "Email is not configured.")
		return
	}

	// People can log in with their username too, so accept one here as well.
	identifier := ""
	if fields, ok := body.(map[string]any); ok {
		if email, ok := fields["email"].(string); ok {
			identifier = strings.TrimSpace(strings.ToLower(email))
		}
	}

	ctx := r.Context()
	var user *User
	if identifier != "" {
		var err error
		user, err = h.Store.userByEmail(ctx, identifier)
		if err == nil && user == nil {
			user, err = h.Store.userByUsername(ctx, identifier)
		}
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
	}

	if user == nil || user.Email == nil || *user.Email == "" {
		httpx.Response(w, http.StatusBadRequest, "Invalid email.")
		return
	}
	if user.EmailVerified != nil {
		httpx.Response(w, http.StatusBadRequest, "Email is already verified.")
		return
	}

	switch err := h.Credentials.SendEmailCode(ctx, *user.Email); {
	case err == nil:
		httpx.Response(w, http.StatusOK, "Verification code sent.")
	case errors.Is(err, ErrCodeCooldown):
		httpx.Response(w, http.StatusTooManyRequests, "Please wait a minute before requesting a new code.")
	case errors.Is(err, ErrCodeAttempts):
		httpx.Response(w, http.StatusTooManyRequests, "Too many incorrect codes. Please try again later.")
	default:
		slog.Error("could not send verification code", "error", err)
		httpx.Response(w, http.StatusInternalServerError, "The verification email couldn't be sent. Please try again later.")
	}
}
