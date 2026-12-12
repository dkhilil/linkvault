package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/mail"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// A reset link lasts a day. An address, registered or not, is limited to
// PasswordResetLimit requests within PasswordResetWindow.
const (
	PasswordResetTTL    = 24 * time.Hour
	PasswordResetWindow = 5 * time.Minute
	PasswordResetLimit  = 3
)

// forgotPasswordSchema is ForgotPasswordSchema of packages/lib/schemaValidation.ts.
var forgotPasswordSchema = validate.Object(
	validate.Field{Name: "email", Schema: validate.String().Trim().Email()},
)

// resetPasswordSchema is ResetPasswordSchema of packages/lib/schemaValidation.ts.
var resetPasswordSchema = validate.Object(
	validate.Field{Name: "token", Schema: validate.String()},
	validate.Field{Name: "password", Schema: validate.String().Min(8)},
)

// passwordResetMailer is the mail.Sender behind Credentials.Mailer when email is enabled.
type passwordResetMailer interface {
	SendPasswordReset(ctx context.Context, to string, data mail.PasswordReset) error
}

// ForgotPassword serves POST /api/v1/auth/forgot-password: it emails a reset
// link when an account has the address, and answers the same either way.
func (h *Email) ForgotPassword(w http.ResponseWriter, r *http.Request) {
	body, ok := httpx.ReadBody(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	parsed, problem := validate.Parse(forgotPasswordSchema, body)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	email := parsed.(map[string]any)["email"].(string)
	lower := strings.ToLower(email)
	ctx := r.Context()

	if !h.resetRequests.allow(lower, h.now()) {
		httpx.Response(w, http.StatusBadRequest, "Too many requests. Please try again later.")
		return
	}

	// Emails are stored lowercase, so the email is found however it's
	// capitalized. One stored with capitals is found when typed exactly that
	// way, which also wins if two accounts' emails only differ in case.
	account, err := h.Store.findResetAccount(ctx, email)
	if err == nil && account == nil && email != lower {
		account, err = h.Store.findResetAccount(ctx, lower)
	}
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	// The link is stored and sent after answering, so the answer takes as
	// long whether or not the account exists.
	if account != nil {
		name := account.name
		if name == "" {
			name = "LinkVault User"
		}
		ctx := context.WithoutCancel(ctx)
		h.background.Go(func() { h.sendPasswordReset(ctx, account.email, name) })
	}

	httpx.Response(w, http.StatusOK, "If an account exists for that email, a reset link has been sent.")
}

// sendPasswordReset stores a reset token for the account's email as stored,
// which the reset looks the account up by, and emails the link to it.
func (h *Email) sendPasswordReset(ctx context.Context, email, name string) {
	b := make([]byte, 32)
	rand.Read(b)
	token := hex.EncodeToString(b)
	now := h.now()

	if err := h.Store.createPasswordReset(ctx, email, token, now.Add(PasswordResetTTL), now); err != nil {
		slog.Error("could not store the password reset token", "error", err)
		return
	}

	mailer, ok := h.Credentials.Mailer.(passwordResetMailer)
	if !ok {
		slog.Error("could not send the password reset email: email is not configured")
		return
	}
	data := mail.PasswordReset{User: name, URL: h.BaseURL + "/auth/reset-password?token=" + token}
	if err := mailer.SendPasswordReset(ctx, email, data); err != nil {
		slog.Error("could not send the password reset email", "error", err)
	}
}

// ResetPassword serves POST /api/v1/auth/reset-password: the token from a
// reset link sets a new password and signs the account out everywhere.
func (h *Email) ResetPassword(w http.ResponseWriter, r *http.Request) {
	body, ok := httpx.ReadBody(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	parsed, problem := validate.Parse(resetPasswordSchema, body)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	fields := parsed.(map[string]any)

	hash, err := HashPassword(fields["password"].(string))
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	reset, err := h.Store.resetPassword(r.Context(), fields["token"].(string), hash, h.now())
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if !reset {
		httpx.Response(w, http.StatusBadRequest, "Invalid token.")
		return
	}
	httpx.Response(w, http.StatusOK, "Password has been reset successfully.")
}

// resetRequests counts reset requests by address, registered or not: a limit
// that only registered addresses reach would tell which ones have an account.
// The counts live in memory, so a restart only lets PasswordResetLimit more
// requests through.
type resetRequests struct {
	mu        sync.Mutex
	times     map[string][]time.Time // by lowercase email, oldest first
	lastSweep time.Time
}

// allow records a request for email at now, unless the address already had
// PasswordResetLimit requests within PasswordResetWindow.
func (r *resetRequests) allow(email string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	since := now.Add(-PasswordResetWindow)

	// Forget addresses with no recent request once a window, so requests for
	// many addresses don't pile up.
	if r.times == nil || r.lastSweep.Before(since) {
		for key, times := range r.times {
			if !times[len(times)-1].After(since) {
				delete(r.times, key)
			}
		}
		if r.times == nil {
			r.times = map[string][]time.Time{}
		}
		r.lastSweep = now
	}

	recent := r.times[email]
	for len(recent) > 0 && !recent[0].After(since) {
		recent = recent[1:]
	}
	if len(recent) >= PasswordResetLimit {
		r.times[email] = recent
		return false
	}
	r.times[email] = append(recent, now)
	return true
}

type resetAccount struct{ email, name string }

// findResetAccount finds the account whose email is exactly email, nil when
// there is none.
func (s *Store) findResetAccount(ctx context.Context, email string) (*resetAccount, error) {
	var name *string
	err := s.pool.QueryRow(ctx, `SELECT name FROM "User" WHERE email = $1`, email).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	account := &resetAccount{email: email}
	if name != nil {
		account.name = *name
	}
	return account, nil
}

func (s *Store) createPasswordReset(ctx context.Context, identifier, token string, expires, now time.Time) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO "PasswordResetToken" (identifier, token, expires, "createdAt", "updatedAt") VALUES ($1, $2, $3, $4, $4)`,
		identifier, token, expires.UTC(), now.UTC())
	return err
}

// resetPassword sets the password hash of the account a valid reset token
// was sent to; it reports false when the token is invalid, expired or used,
// or its account is gone.
func (s *Store) resetPassword(ctx context.Context, token, hash string, now time.Time) (bool, error) {
	now = now.UTC()
	reset := false
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		// The token is used up first, so it works once however many requests
		// bring it at the same time.
		var email string
		err := tx.QueryRow(ctx, `
			UPDATE "PasswordResetToken" SET expires = $2, "updatedAt" = $2
			WHERE token = $1 AND expires > $2 RETURNING identifier`,
			token, now).Scan(&email)
		if errors.Is(err, pgx.ErrNoRows) {
			return errRollback
		}
		if err != nil {
			return err
		}

		// The account may have been deleted, or its email changed, since.
		var userID int
		err = tx.QueryRow(ctx, `SELECT id FROM "User" WHERE email = $1`, email).Scan(&userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errRollback
		}
		if err != nil {
			return err
		}

		// A new password starts with no wrong attempts.
		if _, err := tx.Exec(ctx, `
			UPDATE "User" SET password = $2, "passwordRetries" = 0, "passwordRetryAt" = NULL, "updatedAt" = $3 WHERE id = $1`,
			userID, hash, now); err != nil {
			return err
		}
		if err := RevokeUserSessions(ctx, tx, userID, now); err != nil {
			return err
		}
		// The reset proves the inbox is theirs, so drop any wrong verification
		// codes entered with the old password, which would keep new codes from
		// being sent.
		if _, err := tx.Exec(ctx, `DELETE FROM "EmailVerificationCode" WHERE identifier = $1`, strings.ToLower(email)); err != nil {
			return err
		}
		// Older tokens go; recent ones stay, since they count towards the request limit.
		if _, err := tx.Exec(ctx, `DELETE FROM "PasswordResetToken" WHERE identifier = $1 AND "createdAt" < $2`,
			email, now.Add(-PasswordResetWindow)); err != nil {
			return err
		}
		reset = true
		return nil
	})
	return reset, err
}
