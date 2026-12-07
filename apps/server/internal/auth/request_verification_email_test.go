package auth

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

const codeSent = "Verification code sent."

func (e *emailApp) requestCode(body any) (int, string) {
	e.t.Helper()
	return e.post("/api/v1/auth/request-verification-email", body)
}

func TestRequestVerificationEmail(t *testing.T) {
	pool := needDB(t)

	t.Run("refuses when email isn't configured", func(t *testing.T) {
		e := newEmailApp(t, pool)
		e.credentials.Mailer = nil
		user := createUser(t, pool, "code-no-email", userOptions{unverified: true})

		if code, text := e.requestCode(map[string]any{"email": user.Email}); code != http.StatusBadRequest || text != "Email is not configured." {
			t.Fatalf("%d %q", code, text)
		}
	})

	t.Run("refuses an unknown email", func(t *testing.T) {
		e := newEmailApp(t, pool)
		for _, body := range []any{
			map[string]any{"email": "gotest-nobody-" + randomHex(4) + "@lab.test"},
			map[string]any{"email": 42}, map[string]any{"email": "   "}, map[string]any{}, "text", nil,
		} {
			if code, text := e.requestCode(body); code != http.StatusBadRequest || text != "Invalid email." {
				t.Errorf("%v: %d %q", body, code, text)
			}
		}
	})

	t.Run("refuses an email that is already verified", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "code-verified", userOptions{})

		if code, text := e.requestCode(map[string]any{"email": user.Email}); code != http.StatusBadRequest || text != "Email is already verified." {
			t.Fatalf("%d %q", code, text)
		}
		if sent := e.mailbox.sent(user.Email); len(sent) != 0 {
			t.Fatalf("sent %v", sent)
		}
	})

	t.Run("normalizes the email before looking it up", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "code-normalize", userOptions{unverified: true})

		if code, text := e.requestCode(map[string]any{"email": "  " + strings.ToUpper(user.Email) + " "}); code != http.StatusOK || text != codeSent {
			t.Fatalf("%d %q", code, text)
		}
		if sent := e.mailbox.sent(user.Email); len(sent) != 1 {
			t.Fatalf("sent %v", sent)
		}
	})

	t.Run("accepts a username and sends the code to that account's email", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "code-username", userOptions{unverified: true})

		if code, _ := e.requestCode(map[string]any{"email": strings.ToUpper(user.Username)}); code != http.StatusOK || len(e.mailbox.sent(user.Email)) != 1 {
			t.Fatalf("%d, sent %v", code, e.mailbox.sent(user.Email))
		}
	})

	t.Run("prefers the account with that email over one with that username", func(t *testing.T) {
		e := newEmailApp(t, pool)
		byEmail := createUser(t, pool, "code-by-email", userOptions{unverified: true})
		byUsername := createUser(t, pool, "code-by-username", userOptions{unverified: true})
		execSQL(t, pool, `UPDATE "User" SET username = $2 WHERE id = $1`, byUsername.ID, byEmail.Email)

		if code, _ := e.requestCode(map[string]any{"email": byEmail.Email}); code != http.StatusOK {
			t.Fatalf("%d", code)
		}
		if len(e.mailbox.sent(byEmail.Email)) != 1 || len(e.mailbox.sent(byUsername.Email)) != 0 {
			t.Fatalf("sent %v", e.mailbox.codes)
		}
	})

	t.Run("passes on why no code was sent", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "code-limits", userOptions{unverified: true})
		body := map[string]any{"email": user.Email}

		e.requestCode(body)
		if code, text := e.requestCode(body); code != http.StatusTooManyRequests || text != "Please wait a minute before requesting a new code." {
			t.Fatalf("cooldown: %d %q", code, text)
		}

		execSQL(t, pool, `UPDATE "EmailVerificationCode" SET attempts = $2 WHERE identifier = $1`, user.Email, MaxEmailCodeAttempts)
		e.clock.Add(EmailCodeResendCooldown)
		if code, text := e.requestCode(body); code != http.StatusTooManyRequests || text != "Too many incorrect codes. Please try again later." {
			t.Fatalf("attempts: %d %q", code, text)
		}

		e.clock.Add(EmailCodeAttemptWindow)
		e.mailbox.failing(errSMTP)
		if code, text := e.requestCode(body); code != http.StatusInternalServerError || text != "The verification email couldn't be sent. Please try again later." {
			t.Fatalf("bounce: %d %q", code, text)
		}
		if len(e.mailbox.sent(user.Email)) != 1 {
			t.Fatalf("sent %v", e.mailbox.sent(user.Email))
		}
	})
}

func TestEmailCodes(t *testing.T) {
	pool := needDB(t)

	t.Run("emails a 6-digit code and stores only its hash", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "code-hash", userOptions{unverified: true})

		e.requestCode(map[string]any{"email": user.Email})
		sent := e.mailbox.sent(user.Email)
		if len(sent) != 1 || len(strings.Trim(sent[0], "0123456789")) != 0 || len(sent[0]) != 6 {
			t.Fatalf("sent %v", sent)
		}
		stored, err := e.store.EmailCode(t.Context(), user.Email)
		if err != nil || stored == nil {
			t.Fatalf("%+v %v", stored, err)
		}
		if strings.Contains(stored.Code, sent[0]) || stored.Code != e.credentials.hashCode(user.Email, sent[0]) {
			t.Fatalf("stored %q for %s", stored.Code, sent[0])
		}
		if !stored.Expires.Equal(e.clock.Now().Add(EmailCodeTTL)) || stored.Attempts != 0 {
			t.Fatalf("stored %+v", stored)
		}
	})

	t.Run("keeps counting failed attempts across resends", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "code-keep-count", userOptions{unverified: true})
		now := e.clock.Now()
		storeEmailCode(t, pool, user.Email, 3, now.Add(-time.Minute), now.Add(-30*time.Minute))

		if code, _ := e.requestCode(map[string]any{"email": user.Email}); code != http.StatusOK {
			t.Fatalf("%d", code)
		}
		stored, _ := e.store.EmailCode(t.Context(), user.Email)
		if stored.Attempts != 3 || !stored.CreatedAt.Equal(now.Add(-30*time.Minute)) {
			t.Fatalf("stored %+v", stored)
		}
	})

	t.Run("puts back the last code when the email can't be sent", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "code-restore", userOptions{unverified: true})
		now := e.clock.Now()
		storeEmailCode(t, pool, user.Email, 2, now.Add(5*time.Minute), now.Add(-15*time.Minute))
		e.mailbox.failing(errSMTP)

		if code, _ := e.requestCode(map[string]any{"email": user.Email}); code != http.StatusInternalServerError {
			t.Fatalf("%d", code)
		}
		// With the old expiry, the resend cooldown counts from the last real send.
		stored, _ := e.store.EmailCode(t.Context(), user.Email)
		if stored.Code != "previous-hash" || !stored.Expires.Equal(now.Add(5*time.Minute)) || stored.Attempts != 2 {
			t.Fatalf("stored %+v", stored)
		}
	})

	t.Run("doesn't keep a code it couldn't send to a new address", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "code-bounce", userOptions{unverified: true})
		e.mailbox.failing(errSMTP)

		if code, _ := e.requestCode(map[string]any{"email": user.Email}); code != http.StatusInternalServerError {
			t.Fatalf("%d", code)
		}
		if stored, _ := e.store.EmailCode(t.Context(), user.Email); stored != nil {
			t.Fatalf("stored %+v", stored)
		}
	})

	t.Run("rejects a wrong code and counts the attempt", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "code-wrong", userOptions{unverified: true})
		e.requestCode(map[string]any{"email": user.Email})
		wrong := "000000"
		if e.mailbox.sent(user.Email)[0] == wrong {
			wrong = "000001"
		}

		rec := e.apiLogin(user.Username, testPassword, map[string]any{"code": wrong})
		if got := responseOf(t, rec); rec.Code != http.StatusBadRequest || got["response"] != invalidCode {
			t.Fatalf("%d %v", rec.Code, got)
		}
		if stored, _ := e.store.EmailCode(t.Context(), user.Email); stored.Attempts != 1 {
			t.Fatalf("attempts %d", stored.Attempts)
		}
	})

	t.Run("rejects a code that isn't a string without counting an attempt", func(t *testing.T) {
		e := newEmailApp(t, pool)
		user := createUser(t, pool, "code-type", userOptions{unverified: true})
		e.requestCode(map[string]any{"email": user.Email})

		for _, code := range []any{[]any{e.mailbox.sent(user.Email)[0]}, map[string]any{"code": "123456"}, 123456, true} {
			result, err := e.credentials.Verify(t.Context(), user.Username, testPassword, code)
			if err != nil || result.Status != LoginInvalidCode || result.Message != invalidCode {
				t.Fatalf("%v: %+v %v", code, result, err)
			}
		}
		if stored, _ := e.store.EmailCode(t.Context(), user.Email); stored.Attempts != 0 {
			t.Fatalf("attempts %d", stored.Attempts)
		}
	})

	t.Run("doesn't accept a code issued for another email", func(t *testing.T) {
		e := newEmailApp(t, pool)
		victim := createUser(t, pool, "code-victim", userOptions{unverified: true})
		attacker := createUser(t, pool, "code-attacker", userOptions{unverified: true})
		e.requestCode(map[string]any{"email": victim.Email})
		code := e.mailbox.sent(victim.Email)[0]
		// The attacker's stored code is the hash the victim's code got.
		execSQL(t, pool, `
			INSERT INTO "EmailVerificationCode" (identifier, code, expires, "updatedAt")
			SELECT $2, code, expires, "updatedAt" FROM "EmailVerificationCode" WHERE identifier = $1`,
			victim.Email, attacker.Email)

		rec := e.apiLogin(attacker.Username, testPassword, map[string]any{"code": code})
		if got := responseOf(t, rec); rec.Code != http.StatusBadRequest || got["response"] != invalidCode {
			t.Fatalf("%d %v", rec.Code, got)
		}
	})
}
