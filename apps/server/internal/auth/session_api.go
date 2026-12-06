package auth

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/nextauth"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// App sessions (the mobile app and the browser extension) are bearer tokens
// that last until they are revoked.
const (
	appSessionMaxAge = 73050 * 24 * time.Hour // token expiry, about 200 years
	appSessionDays   = 73000                  // stored expiry
)

// SessionAPI serves /api/v1/session: signing in for a bearer token, and
// revoking it.
type SessionAPI struct {
	Codec       *nextauth.Codec
	Tokens      *Tokens
	Credentials *Credentials
	Store       *Store
	Now         func() time.Time
}

func (h *SessionAPI) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/session", h.create)
	mux.HandleFunc("DELETE /api/v1/session", h.delete)
}

func (h *SessionAPI) create(w http.ResponseWriter, r *http.Request) {
	body, err := httpx.Body(w, r)
	if errors.Is(err, httpx.ErrInvalidJSON) {
		httpx.Response(w, http.StatusBadRequest, "Invalid JSON")
		return
	} else if err != nil {
		httpx.Response(w, http.StatusBadRequest, err.Error())
		return
	}

	fields, problem := validate.Object(body,
		validate.String{Name: "username", Min: 3, Max: 50},
		validate.String{Name: "password", Min: 8},
		validate.String{Name: "code", Optional: true, Trim: true, Max: 20},
		validate.String{Name: "sessionName", Optional: true, Trim: true, Max: 50},
	)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}

	result, err := h.Credentials.Verify(r.Context(), fields["username"], fields["password"], fields["code"])
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	switch result.Status {
	case LoginSuccess:
	case LoginEmailNotVerified:
		httpx.WriteJSON(w, http.StatusUnauthorized, map[string]any{
			"response": "Please verify your email address before logging in.",
			"code":     "EMAIL_NOT_VERIFIED",
			"email":    result.User.Email,
		})
		return
	case LoginInvalidCode:
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"response": result.Message,
			"code":     "INVALID_VERIFICATION_CODE",
		})
		return
	case LoginTooManyAttempts:
		w.Header().Set("Retry-After", strconv.Itoa(result.RetryAfter))
		httpx.WriteJSON(w, http.StatusTooManyRequests, map[string]any{
			"response": result.Message,
			"code":     "TOO_MANY_ATTEMPTS",
		})
		return
	default:
		httpx.Response(w, http.StatusBadRequest,
			"Invalid credentials. You might need to reset your password if you're sure you already signed up with the current username/email.")
		return
	}

	name := fields["sessionName"]
	if name == "" {
		name = "Unknown Device"
	}

	token, err := h.Codec.Encode(nextauth.Token{"id": result.User.ID}, appSessionMaxAge)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	claims, err := h.Codec.Decode(token)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	now := h.Now()
	if err := h.Store.CreateAppSession(r.Context(), result.User.ID, name, claims.String("jti"), now.AddDate(0, 0, appSessionDays), now); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, map[string]string{"token": token})
}

// delete revokes the app session the request is signed in with. API keys are
// not sessions and stay valid.
func (h *SessionAPI) delete(w http.ResponseWriter, r *http.Request) {
	token, problem, err := h.Tokens.Verify(r)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if token == nil {
		httpx.Response(w, http.StatusUnauthorized, problem)
		return
	}

	revoked, err := h.Store.RevokeAppSession(r.Context(), token.UserID(), token.String("jti"), h.Now())
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if !revoked {
		httpx.Response(w, http.StatusNotFound, "Session not found.")
		return
	}
	httpx.Response(w, http.StatusOK, "Session revoked.")
}
