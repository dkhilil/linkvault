package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Every password check of an account shares one counter. The first
// MaxPasswordRetries wrong passwords go through right away, then each attempt
// has to wait PasswordRetryDelay after the last one. A correct password
// resets the counter. The Next.js app enforces the same rule for its password
// prompts (apps/web/lib/api/checkPassword.ts).
const (
	MaxPasswordRetries = 15
	PasswordRetryDelay = 25 * time.Second
)

// Email verification codes (see apps/web/lib/api/emailVerificationCode.ts).
const (
	EmailCodeTTL            = 20 * time.Minute
	EmailCodeResendCooldown = time.Minute
	EmailCodeAttemptWindow  = time.Hour
	MaxEmailCodeAttempts    = 10
)

// Mailer sends the verification code email.
type Mailer interface {
	SendVerificationCode(ctx context.Context, to, code string) error
}

// Credentials checks usernames and passwords.
type Credentials struct {
	Store  *Store
	Mailer Mailer // nil when email is disabled
	Secret string // NEXTAUTH_SECRET, keys the stored code hashes
	// The demo account's password is public, so it is never rate limited.
	DemoUsername string
	Now          func() time.Time
}

type LoginStatus int

const (
	LoginSuccess LoginStatus = iota
	LoginInvalidCredentials
	LoginEmailNotVerified
	LoginInvalidCode
	LoginTooManyAttempts
)

type LoginResult struct {
	Status     LoginStatus
	User       *User
	Message    string // for LoginInvalidCode and LoginTooManyAttempts
	RetryAfter int    // seconds, for LoginTooManyAttempts
}

// Verify checks a login. With email enabled, an unverified account also
// needs the code emailed to it; without a code one is sent. code is any JSON
// value because next-auth passed the posted value through: a falsy one counts
// as no code and any other non-string one as a wrong code.
func (c *Credentials) Verify(ctx context.Context, username, password string, code any) (LoginResult, error) {
	login := strings.ToLower(username)
	user, err := c.Store.FindLoginUser(ctx, login, c.Mailer != nil)
	if err != nil {
		return LoginResult{}, err
	}
	if user == nil || user.Password == nil {
		return LoginResult{Status: LoginInvalidCredentials}, nil
	}

	var check LoginResult
	if c.DemoUsername != "" && user.Username != nil && *user.Username == strings.ToLower(c.DemoUsername) {
		check.Status = LoginInvalidCredentials
		if password != "" && passwordMatches(*user.Password, password) {
			check.Status = LoginSuccess
		}
	} else if check, err = c.checkPassword(ctx, user, password); err != nil {
		return LoginResult{}, err
	}
	if check.Status != LoginSuccess {
		return check, nil
	}

	if c.Mailer != nil && user.EmailVerified == nil {
		if !truthy(code) {
			if user.Email != nil {
				// A code that was just sent, or too many wrong ones, is not a failure worth logging.
				err := c.SendEmailCode(ctx, *user.Email)
				if err != nil && !errors.Is(err, ErrCodeCooldown) && !errors.Is(err, ErrCodeAttempts) {
					slog.Error("could not send verification code", "error", err)
				}
			}
			return LoginResult{Status: LoginEmailNotVerified, User: user}, nil
		}

		text, ok := code.(string)
		if !ok {
			return LoginResult{Status: LoginInvalidCode, Message: invalidCode}, nil
		}
		message, err := c.verifyEmailCode(ctx, user, text)
		if err != nil {
			return LoginResult{}, err
		}
		if message != "" {
			return LoginResult{Status: LoginInvalidCode, Message: message}, nil
		}
	}

	return LoginResult{Status: LoginSuccess, User: user}, nil
}

// truthy mirrors JavaScript truthiness for decoded JSON and form values.
func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case json.Number:
		f, err := v.Float64()
		return err != nil || f != 0
	default:
		return true
	}
}

const invalidCode = "Invalid or expired code."

func (c *Credentials) checkPassword(ctx context.Context, user *User, password string) (LoginResult, error) {
	now := c.Now()

	// Count the attempt before comparing, so parallel guesses can't get past the limit.
	counted, err := c.Store.CountPasswordAttempt(ctx, user.ID, now)
	if err != nil {
		return LoginResult{}, err
	}

	if !counted {
		lastAttempt, found, err := c.Store.PasswordRetryAt(ctx, user.ID)
		if err != nil {
			return LoginResult{}, err
		}
		// The account was deleted in the meantime.
		if !found {
			return LoginResult{Status: LoginInvalidCredentials}, nil
		}

		last := now
		if lastAttempt != nil {
			last = *lastAttempt
		}
		wait := math.Ceil(last.Add(PasswordRetryDelay).Sub(now).Seconds())
		retryAfter := int(min(max(wait, 1), PasswordRetryDelay.Seconds()))

		plural := "s"
		if retryAfter == 1 {
			plural = ""
		}
		return LoginResult{
			Status:     LoginTooManyAttempts,
			Message:    fmt.Sprintf("Too many incorrect passwords. Please try again in %d second%s.", retryAfter, plural),
			RetryAfter: retryAfter,
		}, nil
	}

	if !passwordMatches(*user.Password, password) {
		return LoginResult{Status: LoginInvalidCredentials}, nil
	}

	if err := c.Store.ResetPasswordRetries(ctx, user.ID, now); err != nil {
		return LoginResult{}, err
	}
	return LoginResult{Status: LoginSuccess}, nil
}

// passwordMatches compares like the bcrypt package of the Next.js app, which
// only looks at the first 72 bytes of a password.
func passwordMatches(hash, password string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(bcryptInput(password))) == nil
}

// HashPassword hashes a new password like the Next.js app (bcrypt, 10
// rounds). Passwords may be up to 2048 characters; like Node's bcrypt only
// the first 72 bytes count, where Go's bcrypt would refuse the password.
func HashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(bcryptInput(password)), 10)
	return string(hash), err
}

func bcryptInput(password string) string {
	if len(password) > 72 {
		return password[:72]
	}
	return password
}

func (c *Credentials) hashCode(identifier, code string) string {
	mac := hmac.New(sha256.New, []byte(c.Secret))
	mac.Write([]byte(identifier + ":" + code))
	return hex.EncodeToString(mac.Sum(nil))
}

// ErrCodeCooldown and ErrCodeAttempts explain why no new code was sent.
var (
	ErrCodeCooldown = fmt.Errorf("please wait a minute before requesting a new code")
	ErrCodeAttempts = fmt.Errorf("too many incorrect codes")
)

// SendEmailCode emails a new 6-digit verification code to email.
func (c *Credentials) SendEmailCode(ctx context.Context, email string) error {
	identifier := strings.ToLower(email)
	now := c.Now()

	existing, err := c.Store.EmailCode(ctx, identifier)
	if err != nil {
		return err
	}

	// The last code was sent EmailCodeTTL before it expires.
	if existing != nil && existing.Expires.Add(-EmailCodeTTL+EmailCodeResendCooldown).After(now) {
		return ErrCodeCooldown
	}

	newWindow := existing == nil || existing.CreatedAt.Add(EmailCodeAttemptWindow).Before(now)
	if !newWindow && existing.Attempts >= MaxEmailCodeAttempts {
		return ErrCodeAttempts
	}

	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return err
	}
	code := fmt.Sprintf("%06d", n.Int64())

	if err := c.Store.SaveEmailCode(ctx, identifier, c.hashCode(identifier, code), now.Add(EmailCodeTTL), newWindow, now); err != nil {
		return err
	}

	if err := c.Mailer.SendVerificationCode(ctx, identifier, code); err != nil {
		// Nothing was sent, so restore the last code and its resend cooldown.
		if restoreErr := c.Store.RestoreEmailCode(ctx, identifier, existing, now); restoreErr != nil {
			slog.Error("could not restore the previous verification code", "error", restoreErr)
		}
		return err
	}
	return nil
}

// verifyEmailCode checks the code of an unverified user and marks their email
// as verified. It returns the message to show when the code is wrong.
func (c *Credentials) verifyEmailCode(ctx context.Context, user *User, code string) (string, error) {
	if user.Email == nil {
		return invalidCode, nil
	}

	identifier := strings.ToLower(*user.Email)
	now := c.Now()

	existing, err := c.Store.EmailCode(ctx, identifier)
	if err != nil {
		return "", err
	}
	if existing == nil || existing.Expires.Before(now) {
		return invalidCode, nil
	}

	// Count the attempt before comparing, so parallel guesses can't exceed the limit.
	counted, err := c.Store.CountEmailCodeAttempt(ctx, identifier, now)
	if err != nil {
		return "", err
	}
	if !counted {
		return "Too many incorrect codes. Please try again later.", nil
	}

	if !hmac.Equal([]byte(existing.Code), []byte(c.hashCode(identifier, strings.TrimSpace(code)))) {
		return invalidCode, nil
	}

	return "", c.Store.MarkEmailVerified(ctx, user.ID, identifier, now)
}
