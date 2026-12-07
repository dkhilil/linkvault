package auth

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// execer is the pool or a transaction.
type execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// requestEmailChange records what changing the email in the account settings
// (accounts' requestEmailChange) does: the pending address, and a token for
// the account's current email that replaces any earlier one. The token is
// emailed to the new address.
func requestEmailChange(t *testing.T, q execer, oldEmail, newEmail string, now time.Time) string {
	t.Helper()
	token := randomHex(32)
	ctx := context.Background()
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE "User" SET "unverifiedNewEmail" = lower($2) WHERE email = $1`, []any{oldEmail, newEmail}},
		{`DELETE FROM "VerificationToken" WHERE identifier = $1`, []any{oldEmail}},
		{`INSERT INTO "VerificationToken" (identifier, token, expires, "updatedAt") VALUES ($1, $2, $3, $4)`, []any{oldEmail, token, now.Add(24 * time.Hour).UTC(), now.UTC()}},
	} {
		if _, err := q.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatal(err)
		}
	}
	return token
}

func (e *emailApp) verify(token string) (int, string) {
	e.t.Helper()
	return e.post("/api/v1/auth/verify-email?token="+url.QueryEscape(token), nil)
}

type emailState struct {
	Email   string
	Pending *string
}

func emailOf(t *testing.T, pool *pgxpool.Pool, id int) emailState {
	t.Helper()
	var s emailState
	if err := pool.QueryRow(context.Background(), `SELECT email, "unverifiedNewEmail" FROM "User" WHERE id = $1`, id).Scan(&s.Email, &s.Pending); err != nil {
		t.Fatal(err)
	}
	return s
}

func verificationTokens(t *testing.T, pool *pgxpool.Pool, identifier string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM "VerificationToken" WHERE identifier = $1`, identifier).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestVerifyEmail(t *testing.T) {
	pool := needDB(t)

	// setup creates the account and the addresses it can move to.
	setup := func(t *testing.T, label string) (*emailApp, testUser, string, string) {
		e := newEmailApp(t, pool)
		owner := createUser(t, pool, label, userOptions{})
		controlled := "gotest-controlled-" + randomHex(4) + "@lab.test"
		victim := "gotest-victim-" + randomHex(4) + "@lab.test"
		forgetTokens(t, pool, owner.Email, controlled, victim)
		return e, owner, controlled, victim
	}

	t.Run("changes the email to the address the token was sent to", func(t *testing.T) {
		e, owner, controlled, _ := setup(t, "verify")
		token := requestEmailChange(t, pool, owner.Email, controlled, e.clock.Now())

		rec := e.serve(jsonRequest(http.MethodPost, "/api/v1/auth/verify-email?token="+token, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != `{"response":"`+token+`"}` {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		if got := emailOf(t, pool, owner.ID); got.Email != controlled || got.Pending != nil {
			t.Fatalf("%+v", got)
		}
		if n := verificationTokens(t, pool, owner.Email); n != 0 {
			t.Fatalf("%d tokens left", n)
		}
	})

	t.Run("changes the email of an account stored with capitals", func(t *testing.T) {
		e, owner, controlled, _ := setup(t, "verify-capitals")
		setEmail(t, pool, &owner, "Gotest-Owner-"+randomHex(4)+"@Lab.test")
		forgetTokens(t, pool, owner.Email)
		token := requestEmailChange(t, pool, owner.Email, controlled, e.clock.Now())

		if code, _ := e.verify(token); code != http.StatusOK {
			t.Fatalf("%d", code)
		}
		if got := emailOf(t, pool, owner.ID); got.Email != controlled || got.Pending != nil || verificationTokens(t, pool, owner.Email) != 0 {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("rejects an unknown or expired token", func(t *testing.T) {
		e, owner, controlled, _ := setup(t, "verify-invalid")
		token := requestEmailChange(t, pool, owner.Email, controlled, e.clock.Now())

		if code, text := e.verify("not-a-real-token"); code != http.StatusBadRequest || text != invalidToken {
			t.Fatalf("unknown: %d %q", code, text)
		}
		e.clock.Add(24 * time.Hour)
		if code, text := e.verify(token); code != http.StatusBadRequest || text != invalidToken {
			t.Fatalf("expired: %d %q", code, text)
		}
		if got := emailOf(t, pool, owner.ID); got.Email != owner.Email {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("rejects the change when the new email is already in use", func(t *testing.T) {
		e, owner, _, _ := setup(t, "verify-taken")
		other := createUser(t, pool, "verify-other", userOptions{})
		token := requestEmailChange(t, pool, owner.Email, other.Email, e.clock.Now())

		if code, text := e.verify(token); code != http.StatusBadRequest || text != "Email is already in use." {
			t.Fatalf("%d %q", code, text)
		}
		if got := emailOf(t, pool, owner.ID); got.Email != owner.Email || verificationTokens(t, pool, owner.Email) != 1 {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("rejects a token without a pending email", func(t *testing.T) {
		e, owner, controlled, _ := setup(t, "verify-nothing")
		token := requestEmailChange(t, pool, owner.Email, controlled, e.clock.Now())
		execSQL(t, pool, `UPDATE "User" SET "unverifiedNewEmail" = NULL WHERE id = $1`, owner.ID)

		if code, text := e.verify(token); code != http.StatusBadRequest || text != "No unverified emails found." {
			t.Fatalf("%d %q", code, text)
		}
	})

	t.Run("does not let a token sent to one address verify a later address", func(t *testing.T) {
		e, owner, controlled, victim := setup(t, "verify-later")
		first := requestEmailChange(t, pool, owner.Email, controlled, e.clock.Now())
		requestEmailChange(t, pool, owner.Email, victim, e.clock.Now())

		if code, text := e.verify(first); code != http.StatusBadRequest || text != invalidToken {
			t.Fatalf("%d %q", code, text)
		}
		if got := emailOf(t, pool, owner.ID); got.Email != owner.Email || got.Pending == nil || *got.Pending != victim {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("still accepts the token from the latest request", func(t *testing.T) {
		e, owner, controlled, victim := setup(t, "verify-latest")
		requestEmailChange(t, pool, owner.Email, controlled, e.clock.Now())
		latest := requestEmailChange(t, pool, owner.Email, victim, e.clock.Now())

		if code, _ := e.verify(latest); code != http.StatusOK || emailOf(t, pool, owner.ID).Email != victim {
			t.Fatalf("%d %+v", code, emailOf(t, pool, owner.ID))
		}
	})

	t.Run("rejects a token replaced by a newer request while it is being used", func(t *testing.T) {
		e, owner, controlled, victim := setup(t, "verify-race")
		first := requestEmailChange(t, pool, owner.Email, controlled, e.clock.Now())

		// The newer request is in progress (it holds the account) when the
		// token is looked up.
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		requestEmailChange(t, tx, owner.Email, victim, e.clock.Now())
		var holder int
		if err := tx.QueryRow(t.Context(), `SELECT pg_backend_pid()`).Scan(&holder); err != nil {
			t.Fatal(err)
		}

		type answer struct {
			code int
			text string
		}
		done := make(chan answer)
		go func() {
			code, text := e.verify(first)
			done <- answer{code, text}
		}()
		waitForLockWaiter(t, pool, holder)
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}

		if got := <-done; got.code != http.StatusBadRequest || got.text != invalidToken {
			t.Fatalf("%+v", got)
		}
		if got := emailOf(t, pool, owner.ID); got.Email != owner.Email || got.Pending == nil || *got.Pending != victim {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("needs one token in the query", func(t *testing.T) {
		e := newEmailApp(t, pool)
		for path, want := range map[string]string{
			"/api/v1/auth/verify-email":                 "Error: Invalid input: expected string, received undefined [token]",
			"/api/v1/auth/verify-email?token=a&token=b": "Error: Invalid input: expected string, received array [token]",
		} {
			if code, text := e.post(path, map[string]any{"token": "in-the-body"}); code != http.StatusBadRequest || text != want {
				t.Errorf("%s: %d %q", path, code, text)
			}
		}
	})
}

// waitForLockWaiter returns once another connection waits for a lock held
// by the backend holder.
func waitForLockWaiter(t *testing.T, pool *pgxpool.Pool, holder int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting bool
		err := pool.QueryRow(t.Context(),
			`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY (pg_blocking_pids(pid)))`, holder).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("nothing waits for the lock")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
