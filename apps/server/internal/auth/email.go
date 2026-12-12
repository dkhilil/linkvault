package auth

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Email serves the routes under /api/v1/auth that work through what is
// emailed to the user: resetting a forgotten password, confirming a new email
// address and sending a verification code.
type Email struct {
	Store       *Store
	Credentials *Credentials // sends the codes; its Mailer is nil when email is disabled
	BaseURL     string       // BASE_URL, which the emailed links start with
	// DemoBlocked answers a read-only demo instance and reports true
	// (api.Deps.DemoBlocked, which this package can't import).
	DemoBlocked func(http.ResponseWriter) bool
	Now         func() time.Time

	background    sync.WaitGroup
	resetRequests resetRequests
}

// Wait waits for the reset emails that are still being sent.
func (h *Email) Wait() { h.background.Wait() }

// now is the time to store: Prisma keeps milliseconds.
func (h *Email) now() time.Time { return h.Now().UTC().Truncate(time.Millisecond) }

// userByEmail finds the user whose email is exactly email, nil when there is none.
func (s *Store) userByEmail(ctx context.Context, email string) (*User, error) {
	return scanUser(s.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM "User" WHERE email = $1`, email))
}

// userByUsername finds the user with that username, nil when there is none.
func (s *Store) userByUsername(ctx context.Context, username string) (*User, error) {
	return scanUser(s.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM "User" WHERE username = $1`, username))
}

// errRollback ends a transaction that found nothing to change.
var errRollback = errors.New("rollback")

// inTx runs fn in a transaction; fn returns errRollback to undo it without an error.
func (s *Store) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	err := pgx.BeginFunc(ctx, s.pool, fn)
	if errors.Is(err, errRollback) {
		return nil
	}
	return err
}
