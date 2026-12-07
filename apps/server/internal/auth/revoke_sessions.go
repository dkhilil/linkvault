package auth

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// RevokeUserSessions signs the user out everywhere: web sessions issued
// before the version bump stop working, and every access token (app sessions
// included) is revoked. It runs in the transaction that changes the password.
func RevokeUserSessions(ctx context.Context, tx pgx.Tx, userID int, now time.Time) error {
	now = now.UTC()
	if _, err := tx.Exec(ctx, `UPDATE "User" SET "sessionVersion" = "sessionVersion" + 1, "updatedAt" = $2 WHERE id = $1`, userID, now); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE "AccessToken" SET revoked = true, "updatedAt" = $2 WHERE "userId" = $1 AND revoked = false`, userID, now)
	return err
}
