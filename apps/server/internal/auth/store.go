package auth

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store runs the auth queries against the Prisma-managed schema. Prisma
// stores DateTime columns as UTC timestamps without a time zone and sets
// "updatedAt" itself, so every time written here is UTC and updates set it.
type Store struct {
	pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

type User struct {
	ID             int
	Username       *string
	Email          *string
	Password       *string
	EmailVerified  *time.Time
	SessionVersion int
}

const userColumns = `id, username, email, password, "emailVerified", "sessionVersion"`

func scanUser(row pgx.Row) (*User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.Email, &u.Password, &u.EmailVerified, &u.SessionVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &u, err
}

// FindLoginUser finds the user signing in with login, a lowercase username
// (or email address when byEmail). It returns nil when there is none.
func (s *Store) FindLoginUser(ctx context.Context, login string, byEmail bool) (*User, error) {
	query := `SELECT ` + userColumns + ` FROM "User" WHERE username = $1`
	if byEmail {
		query += ` OR email = $1`
	}
	return scanUser(s.pool.QueryRow(ctx, query+` LIMIT 1`, login))
}

func (s *Store) FindUser(ctx context.Context, id int) (*User, error) {
	return scanUser(s.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM "User" WHERE id = $1`, id))
}

func (s *Store) SetUsername(ctx context.Context, id int, username string, now time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE "User" SET username = $2, "updatedAt" = $3 WHERE id = $1`, id, username, now.UTC())
	return err
}

// PasswordAttempt is what CountPasswordAttempt found.
type PasswordAttempt struct {
	Counted bool
	Found   bool          // false when the user no longer exists
	Wait    time.Duration // until an attempt is counted again, when not Counted
}

// CountPasswordAttempt records a password attempt unless the account is
// waiting out the retry delay. The times come from the database's clock, so
// servers whose clocks disagree still share one limit.
func (s *Store) CountPasswordAttempt(ctx context.Context, id int) (PasswordAttempt, error) {
	var a PasswordAttempt
	var last *time.Time
	var now time.Time
	// The main query sees the row as it was before the update, which is the
	// last attempt an uncounted one has to wait after.
	err := s.pool.QueryRow(ctx, `
		WITH clock AS (SELECT (statement_timestamp() AT TIME ZONE 'UTC')::timestamp(3) AS now),
		attempt AS (
			UPDATE "User"
			SET "passwordRetries" = "passwordRetries" + 1, "passwordRetryAt" = clock.now, "updatedAt" = clock.now
			FROM clock
			WHERE id = $1 AND (
				"passwordRetries" < $2
				OR "passwordRetryAt" IS NULL
				OR "passwordRetryAt" <= clock.now - $3 * interval '1 millisecond'
				-- Only the database's clock going back can leave a time this far ahead, so it shouldn't lock the account
				OR "passwordRetryAt" > clock.now + $3 * interval '1 millisecond'
			)
			RETURNING id
		)
		SELECT EXISTS (SELECT FROM attempt), u.id IS NOT NULL, u."passwordRetryAt", clock.now
		FROM clock LEFT JOIN "User" u ON u.id = $1`,
		id, MaxPasswordRetries, PasswordRetryDelay.Milliseconds()).Scan(&a.Counted, &a.Found, &last, &now)
	if err != nil || a.Counted || last == nil {
		return a, err
	}
	a.Wait = last.Add(PasswordRetryDelay).Sub(now)
	return a, nil
}

func (s *Store) ResetPasswordRetries(ctx context.Context, id int, now time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE "User" SET "passwordRetries" = 0, "passwordRetryAt" = NULL, "updatedAt" = $2 WHERE id = $1`, id, now.UTC())
	return err
}

// TokenRevoked looks up an access token (API key, app session or signed out
// web session) by its stored value.
func (s *Store) TokenRevoked(ctx context.Context, token string) (revoked, found bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT revoked FROM "AccessToken" WHERE token = $1`, token).Scan(&revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	return revoked, err == nil, err
}

// SessionVersion returns the user's current session version; found is false
// when the user no longer exists.
func (s *Store) SessionVersion(ctx context.Context, id int) (version int, found bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT "sessionVersion" FROM "User" WHERE id = $1`, id).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return version, err == nil, err
}

// CreateAppSession stores an app session token by its jti.
func (s *Store) CreateAppSession(ctx context.Context, userID int, name, jti string, expires, now time.Time) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO "AccessToken" (name, "userId", token, "isSession", expires, "createdAt", "updatedAt")
		VALUES ($1, $2, $3, true, $4, $5, $5)`,
		name, userID, jti, expires.UTC(), now.UTC())
	return err
}

// RevokeAppSession revokes one of the user's app sessions; API keys are left
// alone. It reports whether a session was revoked.
func (s *Store) RevokeAppSession(ctx context.Context, userID int, jti string, now time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE "AccessToken" SET revoked = true, "updatedAt" = $3
		WHERE token = $1 AND "userId" = $2 AND "isSession" = true AND revoked = false`,
		jti, userID, now.UTC())
	return tag.RowsAffected() > 0, err
}

// RevokeWebSession keeps a signed out web session as a revoked token, since
// web sessions are not stored while they are valid.
func (s *Store) RevokeWebSession(ctx context.Context, userID int, sessionID string, expires, now time.Time) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO "AccessToken" (name, "userId", token, "isSession", revoked, expires, "createdAt", "updatedAt")
		VALUES ('Web Session', $1, $2, true, true, $3, $4, $4)
		ON CONFLICT (token) DO UPDATE SET revoked = true, "updatedAt" = $4`,
		userID, sessionID, expires.UTC(), now.UTC())
	return err
}

type EmailCode struct {
	Code      string
	Attempts  int
	Expires   time.Time
	CreatedAt time.Time
}

func (s *Store) EmailCode(ctx context.Context, identifier string) (*EmailCode, error) {
	var c EmailCode
	err := s.pool.QueryRow(ctx,
		`SELECT code, attempts, expires, "createdAt" FROM "EmailVerificationCode" WHERE identifier = $1`, identifier,
	).Scan(&c.Code, &c.Attempts, &c.Expires, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &c, err
}

// SaveEmailCode stores a new code; a new attempt window restarts the attempt count.
func (s *Store) SaveEmailCode(ctx context.Context, identifier, code string, expires time.Time, newWindow bool, now time.Time) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO "EmailVerificationCode" (identifier, code, expires, "createdAt", "updatedAt")
		VALUES ($1, $2, $3, $4, $4)
		ON CONFLICT (identifier) DO UPDATE SET
			code = $2, expires = $3, "updatedAt" = $4,
			attempts = CASE WHEN $5 THEN 0 ELSE "EmailVerificationCode".attempts END,
			"createdAt" = CASE WHEN $5 THEN $4 ELSE "EmailVerificationCode"."createdAt" END`,
		identifier, code, expires.UTC(), now.UTC(), newWindow)
	return err
}

// RestoreEmailCode puts back the previous code after a failed send.
func (s *Store) RestoreEmailCode(ctx context.Context, identifier string, previous *EmailCode, now time.Time) error {
	if previous == nil {
		_, err := s.pool.Exec(ctx, `DELETE FROM "EmailVerificationCode" WHERE identifier = $1`, identifier)
		return err
	}
	_, err := s.pool.Exec(ctx,
		`UPDATE "EmailVerificationCode" SET code = $2, expires = $3, "updatedAt" = $4 WHERE identifier = $1`,
		identifier, previous.Code, previous.Expires.UTC(), now.UTC())
	return err
}

// CountEmailCodeAttempt records a code attempt unless the limit is reached;
// it reports whether the attempt was counted.
func (s *Store) CountEmailCodeAttempt(ctx context.Context, identifier string, now time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE "EmailVerificationCode" SET attempts = attempts + 1, "updatedAt" = $3
		WHERE identifier = $1 AND attempts < $2`,
		identifier, MaxEmailCodeAttempts, now.UTC())
	return tag.RowsAffected() > 0, err
}

// MarkEmailVerified uses up the code and marks the user's email as verified.
func (s *Store) MarkEmailVerified(ctx context.Context, userID int, identifier string, now time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM "EmailVerificationCode" WHERE identifier = $1`, identifier); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE "User" SET "emailVerified" = $2, "updatedAt" = $2 WHERE id = $1`, userID, now.UTC())
		return err
	})
}
