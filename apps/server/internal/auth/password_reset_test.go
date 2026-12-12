package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"github.com/hankeybannister/linkvault/apps/server/internal/validate/zodtest"
)

const (
	resetAnswer  = "If an account exists for that email, a reset link has been sent."
	tooManyReset = "Too many requests. Please try again later."
	resetDone    = "Password has been reset successfully."
	invalidToken = "Invalid token."
	newPassword  = "N3w-password"
)

func TestEmailSchemasMatchZod(t *testing.T) {
	zodtest.Compare(t,
		zodtest.Case{
			JS: `S.ForgotPasswordSchema`,
			Go: forgotPasswordSchema,
			Inputs: []string{
				`null`, `"text"`, `[]`, `{}`, `{"email": null}`, `{"email": 42}`, `{"email": ""}`, `{"email": "not an email"}`,
				`{"email": "a@b"}`, `{"email": "  Known@Example.com  "}`, `{"email": " \n user@lab.test\t", "extra": 1}`,
				`{"email": "ü@example.com"}`, `{"email": "first.last+tag@sub.example.co"}`,
			},
		},
		zodtest.Case{
			JS: `S.ResetPasswordSchema`,
			Go: resetPasswordSchema,
			Inputs: []string{
				`null`, `[]`, `{}`, `{"token": "t"}`, `{"password": "12345678"}`, `{"token": 1, "password": "12345678"}`,
				`{"token": "t", "password": "1234567"}`, `{"token": "t", "password": 12345678}`,
				`{"token": "", "password": "😀😀😀😀"}`, `{"token": " t ", "password": " 123456 "}`,
			},
		},
		zodtest.Case{
			JS:     `S.VerifyEmailSchema`,
			Go:     verifyEmailSchema,
			Inputs: []string{`{}`, `{"token": ["a", "b"]}`, `{"token": ""}`, `{"token": " abc "}`},
		},
	)
}

func setEmail(t *testing.T, pool *pgxpool.Pool, user *testUser, email string) {
	t.Helper()
	execSQL(t, pool, `UPDATE "User" SET email = $2 WHERE id = $1`, user.ID, email)
	user.Email = email
}

func passwordIs(t *testing.T, pool *pgxpool.Pool, id int, password string) bool {
	t.Helper()
	var hash string
	if err := pool.QueryRow(context.Background(), `SELECT password FROM "User" WHERE id = $1`, id).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func sessionVersion(t *testing.T, pool *pgxpool.Pool, id int) int {
	t.Helper()
	var version int
	if err := pool.QueryRow(context.Background(), `SELECT "sessionVersion" FROM "User" WHERE id = $1`, id).Scan(&version); err != nil {
		t.Fatal(err)
	}
	return version
}

type resetToken struct {
	Token              string
	Expires, CreatedAt time.Time
}

func resetTokens(t *testing.T, pool *pgxpool.Pool, identifier string) []resetToken {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT token, expires, "createdAt" FROM "PasswordResetToken" WHERE identifier = $1 ORDER BY "createdAt"`, identifier)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var tokens []resetToken
	for rows.Next() {
		var r resetToken
		if err := rows.Scan(&r.Token, &r.Expires, &r.CreatedAt); err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, r)
	}
	return tokens
}

func storeResetToken(t *testing.T, pool *pgxpool.Pool, identifier string, createdAt, expires time.Time) string {
	t.Helper()
	token := randomHex(32)
	execSQL(t, pool, `
		INSERT INTO "PasswordResetToken" (identifier, token, expires, "createdAt", "updatedAt") VALUES ($1, $2, $3, $4, $4)`,
		identifier, token, expires.UTC(), createdAt.UTC())
	return token
}

// storeEmailCode stores a verification code with that many wrong attempts.
func storeEmailCode(t *testing.T, pool *pgxpool.Pool, identifier string, attempts int, expires, createdAt time.Time) {
	t.Helper()
	execSQL(t, pool, `
		INSERT INTO "EmailVerificationCode" (identifier, code, attempts, expires, "createdAt", "updatedAt") VALUES ($1, 'previous-hash', $2, $3, $4, $4)`,
		identifier, attempts, expires.UTC(), createdAt.UTC())
}

func TestForgotPassword(t *testing.T) {
	pool := needDB(t)

	t.Run("answers the same whether or not the email is registered", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "forgot-known", userOptions{})
		unknown := "gotest-nobody-" + randomHex(4) + "@lab.test"
		forgetTokens(t, pool, user.Email, unknown)

		knownCode, knownText := e.forgot(user.Email)
		unknownCode, unknownText := e.forgot(unknown)
		if knownCode != http.StatusOK || knownText != resetAnswer || unknownCode != knownCode || unknownText != knownText {
			t.Fatalf("known %d %q, unknown %d %q", knownCode, knownText, unknownCode, unknownText)
		}
		if len(e.mailbox.resetsTo(user.Email)) != 1 || len(e.mailbox.resetsTo(unknown)) != 0 || len(resetTokens(t, pool, unknown)) != 0 {
			t.Fatalf("sent %+v", e.mailbox.resets)
		}
	})

	t.Run("finds the account however the email is capitalized or spaced", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "forgot-case", userOptions{})
		forgetTokens(t, pool, user.Email)
		execSQL(t, pool, `UPDATE "User" SET name = 'Known' WHERE id = $1`, user.ID)

		if code, text := e.forgot("  " + strings.ToUpper(user.Email) + "  "); code != http.StatusOK || text != resetAnswer {
			t.Fatalf("%d %q", code, text)
		}
		sent, token := e.lastReset(user.Email)
		if sent.To != user.Email || sent.Data.User != "Known" {
			t.Fatalf("sent %+v", sent)
		}

		// The link lasts a day.
		now := e.clock.Now()
		stored := resetTokens(t, pool, user.Email)
		if len(stored) != 1 || stored[0].Token != token || !stored[0].CreatedAt.Equal(now) || !stored[0].Expires.Equal(now.Add(PasswordResetTTL)) {
			t.Fatalf("stored %+v, now %v", stored, now)
		}
	})

	t.Run("greets an account without a name as LinkVault User", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "forgot-unnamed", userOptions{})
		forgetTokens(t, pool, user.Email)
		for _, name := range []*string{nil, new(string)} {
			execSQL(t, pool, `UPDATE "User" SET name = $2 WHERE id = $1`, user.ID, name)
			e.forgot(user.Email)
			if sent, _ := e.lastReset(user.Email); sent.Data.User != "LinkVault User" {
				t.Fatalf("name %v: greeted %q", name, sent.Data.User)
			}
		}
	})

	t.Run("prefers the account spelled exactly as typed", func(t *testing.T) {
		e := newEmailApp(t, pool)
		lower := createUser(t, pool, "twin-lower", userOptions{})
		upper := createUser(t, pool, "twin-upper", userOptions{})
		email := "gotest-twin-" + randomHex(4) + "@lab.test"
		setEmail(t, pool, &lower, email)
		setEmail(t, pool, &upper, "Gotest-Twin"+strings.TrimPrefix(email, "gotest-twin"))
		forgetTokens(t, pool, lower.Email, upper.Email)

		e.forgot(upper.Email)
		e.forgot(strings.ToUpper(email))
		if len(e.mailbox.resets) != 2 || e.mailbox.resets[0].To != upper.Email || e.mailbox.resets[1].To != lower.Email {
			t.Fatalf("sent %+v", e.mailbox.resets)
		}
	})

	t.Run("limits requests for every spelling of the email together", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "forgot-limit", userOptions{})
		unknown := "gotest-nobody-" + randomHex(4) + "@lab.test"
		forgetTokens(t, pool, user.Email, unknown)

		for _, spelling := range []string{user.Email, strings.ToUpper(user.Email), "Gotest" + strings.TrimPrefix(user.Email, "gotest")} {
			if code, text := e.forgot(spelling); code != http.StatusOK {
				t.Fatalf("%s: %d %q", spelling, code, text)
			}
		}
		if code, text := e.forgot("GoTest" + strings.TrimPrefix(user.Email, "gotest")); code != http.StatusBadRequest || text != tooManyReset {
			t.Fatalf("fourth: %d %q", code, text)
		}
		if sent, stored := len(e.mailbox.resetsTo(user.Email)), len(resetTokens(t, pool, user.Email)); sent != 3 || stored != 3 {
			t.Fatalf("%d sent, %d stored", sent, stored)
		}

		// An unknown address is limited the same, or the limit would tell
		// which addresses are registered.
		for i := range 3 {
			if code, _ := e.forgot(unknown); code != http.StatusOK {
				t.Fatalf("unknown %d: %d", i, code)
			}
		}
		if code, text := e.forgot(strings.ToUpper(unknown)); code != http.StatusBadRequest || text != tooManyReset {
			t.Fatalf("unknown, fourth: %d %q", code, text)
		}

		e.clock.Add(PasswordResetWindow)
		if code, _ := e.forgot(user.Email); code != http.StatusOK || len(e.mailbox.resetsTo(user.Email)) != 4 {
			t.Fatalf("after the window: %d, sent %d", code, len(e.mailbox.resetsTo(user.Email)))
		}
	})

	t.Run("refuses something that isn't an email", func(t *testing.T) {
		e := newEmailApp(t, pool)
		for _, body := range []any{map[string]any{"email": "not an email"}, map[string]any{"email": 42}, map[string]any{}, nil} {
			if code, text := e.post("/api/v1/auth/forgot-password", body); code != http.StatusBadRequest || !strings.HasPrefix(text, "Error: ") {
				t.Errorf("%v: %d %q", body, code, text)
			}
		}
	})

	t.Run("a mail that can't be sent answers the same", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "forgot-bounce", userOptions{})
		forgetTokens(t, pool, user.Email)
		e.mailbox.failing(errSMTP)

		if code, text := e.forgot(user.Email); code != http.StatusOK || text != resetAnswer {
			t.Fatalf("%d %q", code, text)
		}
	})
}

func TestResetPassword(t *testing.T) {
	pool := needDB(t)

	t.Run("sets the password and signs the account out everywhere", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "reset", userOptions{})
		forgetTokens(t, pool, user.Email)
		lockOut(t, pool, user.ID, 0)
		key := e.apiKey(pool, user.ID)
		web := e.webSession(user.ID, nil)
		// Wrong codes entered with the old password would keep new codes from being sent.
		storeEmailCode(t, pool, user.Email, MaxEmailCodeAttempts, e.clock.Now(), e.clock.Now())

		e.forgot(user.Email)
		_, token := e.lastReset(user.Email)
		e.clock.Add(time.Minute)
		if code, text := e.reset(token, newPassword); code != http.StatusOK || text != resetDone {
			t.Fatalf("%d %q", code, text)
		}

		if !passwordIs(t, pool, user.ID, newPassword) || passwordIs(t, pool, user.ID, testPassword) {
			t.Fatal("password not changed")
		}
		if count, at := retries(t, pool, user.ID); count != 0 || at != nil {
			t.Fatalf("retries %d at %v", count, at)
		}
		if v := sessionVersion(t, pool, user.ID); v != 1 {
			t.Fatalf("session version %d", v)
		}
		for _, tok := range accessTokens(t, pool, user.ID) {
			if !tok.Revoked {
				t.Fatalf("token %+v not revoked", tok)
			}
		}
		if e.signedIn(bearer(httptest.NewRequest(http.MethodGet, "/", nil), key)) || e.signedIn(bearer(httptest.NewRequest(http.MethodGet, "/", nil), web)) {
			t.Fatal("still signed in")
		}
		if stored, err := e.store.EmailCode(t.Context(), user.Email); err != nil || stored != nil {
			t.Fatalf("code kept: %+v, %v", stored, err)
		}

		// The link works once.
		if stored := resetTokens(t, pool, user.Email); len(stored) != 1 || !stored[0].Expires.Equal(e.clock.Now()) {
			t.Fatalf("stored %+v", stored)
		}
		if code, text := e.reset(token, "An0ther-password"); code != http.StatusBadRequest || text != invalidToken {
			t.Fatalf("again: %d %q", code, text)
		}
		if !passwordIs(t, pool, user.ID, newPassword) {
			t.Fatal("password changed again")
		}
	})

	t.Run("finds the account by the email the link was sent to", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "reset-capitals", userOptions{})
		setEmail(t, pool, &user, "Gotest-Owner-"+randomHex(4)+"@Lab.test")
		forgetTokens(t, pool, user.Email, strings.ToLower(user.Email))
		storeEmailCode(t, pool, strings.ToLower(user.Email), 3, e.clock.Now(), e.clock.Now())

		e.forgot(user.Email)
		sent, token := e.lastReset(user.Email)
		if sent.To != user.Email {
			t.Fatalf("sent to %s", sent.To)
		}
		if code, text := e.reset(token, newPassword); code != http.StatusOK || text != resetDone || !passwordIs(t, pool, user.ID, newPassword) {
			t.Fatalf("%d %q", code, text)
		}
		if stored, _ := e.store.EmailCode(t.Context(), strings.ToLower(user.Email)); stored != nil {
			t.Fatalf("code kept: %+v", stored)
		}
	})

	t.Run("accepts a link recorded with the email lowercased", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "reset-older", userOptions{})
		forgetTokens(t, pool, user.Email)
		token := storeResetToken(t, pool, strings.ToLower(user.Email), e.clock.Now(), e.clock.Now().Add(time.Hour))

		if code, _ := e.reset(token, newPassword); code != http.StatusOK || !passwordIs(t, pool, user.ID, newPassword) {
			t.Fatalf("%d", code)
		}
	})

	t.Run("refuses an expired link", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "reset-expired", userOptions{})
		forgetTokens(t, pool, user.Email)
		token := storeResetToken(t, pool, user.Email, e.clock.Now().Add(-PasswordResetTTL), e.clock.Now())

		if code, text := e.reset(token, newPassword); code != http.StatusBadRequest || text != invalidToken || passwordIs(t, pool, user.ID, newPassword) {
			t.Fatalf("%d %q", code, text)
		}
	})

	t.Run("refuses a link whose account is gone or changed its email", func(t *testing.T) {
		e := newEmailApp(t, pool)
		deleted := createUser(t, pool, "reset-deleted", userOptions{})
		moved := createUser(t, pool, "reset-moved", userOptions{})
		forgetTokens(t, pool, deleted.Email, moved.Email)
		storeEmailCode(t, pool, deleted.Email, 3, e.clock.Now(), e.clock.Now())

		e.forgot(deleted.Email)
		_, deletedToken := e.lastReset(deleted.Email)
		execSQL(t, pool, `DELETE FROM "User" WHERE id = $1`, deleted.ID)
		e.forgot(moved.Email)
		_, movedToken := e.lastReset(moved.Email)
		oldEmail := moved.Email
		setEmail(t, pool, &moved, "gotest-moved-"+randomHex(4)+"@lab.test")
		forgetTokens(t, pool, moved.Email)

		for _, token := range []string{deletedToken, movedToken} {
			if code, text := e.reset(token, newPassword); code != http.StatusBadRequest || text != invalidToken {
				t.Fatalf("%d %q", code, text)
			}
		}
		if passwordIs(t, pool, moved.ID, newPassword) || sessionVersion(t, pool, moved.ID) != 0 {
			t.Fatal("moved account changed")
		}
		if stored, _ := e.store.EmailCode(t.Context(), deleted.Email); stored == nil {
			t.Fatal("code of the deleted account removed")
		}
		// Nothing was used up.
		if stored := resetTokens(t, pool, oldEmail); len(stored) != 1 || !stored[0].Expires.After(e.clock.Now()) {
			t.Fatalf("stored %+v", stored)
		}
	})

	t.Run("leaves the account alone for an invalid token", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "reset-invalid", userOptions{})
		forgetTokens(t, pool, user.Email)
		lockOut(t, pool, user.ID, 0)
		storeEmailCode(t, pool, user.Email, 3, e.clock.Now(), e.clock.Now())

		if code, text := e.reset(randomHex(32), newPassword); code != http.StatusBadRequest || text != invalidToken {
			t.Fatalf("%d %q", code, text)
		}
		if count, _ := retries(t, pool, user.ID); count != MaxPasswordRetries || sessionVersion(t, pool, user.ID) != 0 || passwordIs(t, pool, user.ID, newPassword) {
			t.Fatal("account changed")
		}
		if stored, _ := e.store.EmailCode(t.Context(), user.Email); stored == nil {
			t.Fatal("code removed")
		}
	})

	t.Run("removes the older links and keeps the recent ones", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "reset-cleanup", userOptions{})
		forgetTokens(t, pool, user.Email)
		now := e.clock.Now()
		storeResetToken(t, pool, user.Email, now.Add(-PasswordResetWindow-time.Second), now.Add(time.Hour))
		recent := storeResetToken(t, pool, user.Email, now.Add(-time.Minute), now.Add(time.Hour))
		token := storeResetToken(t, pool, user.Email, now.Add(-2*time.Minute), now.Add(time.Hour))

		if code, _ := e.reset(token, newPassword); code != http.StatusOK {
			t.Fatalf("%d", code)
		}
		stored := resetTokens(t, pool, user.Email)
		if len(stored) != 2 || stored[0].Token != token || stored[1].Token != recent {
			t.Fatalf("stored %+v", stored)
		}
	})

	t.Run("parallel requests use a link once", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "reset-parallel", userOptions{})
		forgetTokens(t, pool, user.Email)
		token := storeResetToken(t, pool, user.Email, e.clock.Now(), e.clock.Now().Add(time.Hour))

		codes := make([]int, 5)
		var wg sync.WaitGroup
		for i := range codes {
			wg.Go(func() { codes[i], _ = e.reset(token, newPassword) })
		}
		wg.Wait()
		ok := 0
		for _, code := range codes {
			if code == http.StatusOK {
				ok++
			}
		}
		if ok != 1 || sessionVersion(t, pool, user.ID) != 1 {
			t.Fatalf("codes %v, session version %d", codes, sessionVersion(t, pool, user.ID))
		}
	})

	t.Run("refuses a short password before looking at the token", func(t *testing.T) {
		e := newEmailApp(t, pool)
		code, text := e.reset("anything", "short")
		if code != http.StatusBadRequest || text != "Error: Too small: expected string to have >=8 characters [password]" {
			t.Fatalf("%d %q", code, text)
		}
	})
}

func TestEmailRoutesInDemo(t *testing.T) {
	e := newEmailApp(t, testPool)
	e.demo = true
	for _, path := range []string{"/api/v1/auth/forgot-password", "/api/v1/auth/reset-password", "/api/v1/auth/verify-email?token=x"} {
		if code, text := e.post(path, map[string]any{"email": "user@lab.test", "token": "x", "password": newPassword}); code != http.StatusBadRequest ||
			text != "This action is disabled because this is a read-only demo of LinkVault." {
			t.Errorf("%s: %d %q", path, code, text)
		}
	}
}
