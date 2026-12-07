package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// verifyEmailSchema is VerifyEmailSchema of packages/lib/schemaValidation.ts.
var verifyEmailSchema = validate.Object(
	validate.Field{Name: "token", Schema: validate.String()},
)

// VerifyEmail serves POST /api/v1/auth/verify-email?token=...: the link
// emailed to a new address (see accounts' requestEmailChange) makes it the
// account's email. Signing up is verified with emailed codes instead.
func (h *Email) VerifyEmail(w http.ResponseWriter, r *http.Request) {
	if _, ok := httpx.ReadBody(w, r); !ok || h.DemoBlocked(w) {
		return
	}

	// Next.js gave a repeated parameter as an array.
	query := map[string]any{}
	switch values := r.URL.Query()["token"]; len(values) {
	case 0:
	case 1:
		query["token"] = values[0]
	default:
		list := make([]any, len(values))
		for i, v := range values {
			list[i] = v
		}
		query["token"] = list
	}
	parsed, problem := validate.Parse(verifyEmailSchema, query)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	token := parsed.(map[string]any)["token"].(string)

	problem, err := h.Store.changeEmail(r.Context(), token, h.now())
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	httpx.Response(w, http.StatusOK, token)
}

// changeEmail moves the account the token was issued for to its pending
// email. It returns the problem when it can't.
func (s *Store) changeEmail(ctx context.Context, token string, now time.Time) (string, error) {
	now = now.UTC()
	const invalidToken = "Invalid token."

	var oldEmail string
	err := s.pool.QueryRow(ctx, `SELECT identifier FROM "VerificationToken" WHERE token = $1 AND expires > $2`, token, now).Scan(&oldEmail)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && oldEmail == "") {
		return invalidToken, nil
	}
	if err != nil {
		return "", err
	}

	problem := ""
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		// Locking the account orders this after a concurrent email change
		// request, which updates the account first.
		var newEmail *string
		err := tx.QueryRow(ctx, `SELECT "unverifiedNewEmail" FROM "User" WHERE email = $1 FOR UPDATE`, oldEmail).Scan(&newEmail)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (newEmail == nil || *newEmail == "")) {
			problem = "No unverified emails found."
			return errRollback
		}
		if err != nil {
			return err
		}

		var inUse bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM "User" WHERE email = $1)`, *newEmail).Scan(&inUse); err != nil {
			return err
		}
		if inUse {
			problem = "Email is already in use."
			return errRollback
		}

		// Use up the token now that the pending email has been read. A newer
		// email change request deletes this token, so if one landed in the
		// meantime, newEmail may not be the address this token was sent to.
		consumed, err := tx.Exec(ctx, `DELETE FROM "VerificationToken" WHERE token = $1 AND identifier = $2`, token, oldEmail)
		if err != nil {
			return err
		}
		if consumed.RowsAffected() == 0 {
			problem = invalidToken
			return errRollback
		}

		if _, err := tx.Exec(ctx, `UPDATE "User" SET email = $2, "unverifiedNewEmail" = NULL, "updatedAt" = $3 WHERE email = $1`,
			oldEmail, strings.TrimSpace(strings.ToLower(*newEmail)), now); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM "VerificationToken" WHERE identifier = $1`, oldEmail)
		return err
	})
	return problem, err
}
