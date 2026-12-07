package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/mail"
)

const testBaseURL = "http://localhost:3000"

// mailbox stands in for mail.Sender: it keeps the codes and reset links, and
// fails every send while fail is set.
type mailbox struct {
	fakeMailer
	mu     sync.Mutex
	resets []sentReset
	fail   error
}

type sentReset struct {
	To   string
	Data mail.PasswordReset
}

func (m *mailbox) failing(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fail = err
}

func (m *mailbox) err() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fail
}

func (m *mailbox) SendVerificationCode(ctx context.Context, to, code string) error {
	if err := m.err(); err != nil {
		return err
	}
	return m.fakeMailer.SendVerificationCode(ctx, to, code)
}

func (m *mailbox) SendPasswordReset(_ context.Context, to string, data mail.PasswordReset) error {
	if err := m.err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resets = append(m.resets, sentReset{to, data})
	return nil
}

// resetsTo returns the reset emails sent to any spelling of the address.
func (m *mailbox) resetsTo(email string) []sentReset {
	m.mu.Lock()
	defer m.mu.Unlock()
	var sent []sentReset
	for _, r := range m.resets {
		if strings.EqualFold(r.To, email) {
			sent = append(sent, r)
		}
	}
	return sent
}

// emailApp serves the Email routes next to the sign-in routes of app, with
// email enabled.
type emailApp struct {
	*app
	email   *Email
	mailbox *mailbox
	demo    bool
}

func newEmailApp(t *testing.T, pool *pgxpool.Pool) *emailApp {
	t.Helper()
	e := &emailApp{app: newApp(t, pool), mailbox: &mailbox{}}
	e.credentials.Mailer = e.mailbox
	e.email = &Email{
		Store:       e.store,
		Credentials: e.credentials,
		BaseURL:     testBaseURL,
		DemoBlocked: func(w http.ResponseWriter) bool {
			if e.demo {
				httpx.Response(w, http.StatusBadRequest, "This action is disabled because this is a read-only demo of LinkVault.")
			}
			return e.demo
		},
		Now: e.clock.Now,
	}
	e.mux.HandleFunc("POST /api/v1/auth/forgot-password", e.email.ForgotPassword)
	e.mux.HandleFunc("POST /api/v1/auth/reset-password", e.email.ResetPassword)
	e.mux.HandleFunc("POST /api/v1/auth/verify-email", e.email.VerifyEmail)
	e.mux.HandleFunc("POST /api/v1/auth/request-verification-email", e.email.RequestVerificationEmail)
	return e
}

// post sends body as JSON and returns the status and the response message
// (the whole body when it isn't {"response": "..."}).
func (e *emailApp) post(path string, body any) (int, string) {
	e.t.Helper()
	rec := e.serve(jsonRequest(http.MethodPost, path, body))
	return rec.Code, message(e.t, rec)
}

func message(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if text, ok := responseOf(t, rec)["response"].(string); ok {
		return text
	}
	return rec.Body.String()
}

// forgot requests a reset link and waits for it to be stored and sent.
func (e *emailApp) forgot(email string) (int, string) {
	e.t.Helper()
	code, text := e.post("/api/v1/auth/forgot-password", map[string]any{"email": email})
	e.email.Wait()
	return code, text
}

func (e *emailApp) reset(token, password string) (int, string) {
	e.t.Helper()
	return e.post("/api/v1/auth/reset-password", map[string]any{"token": token, "password": password})
}

// lastReset returns the reset email last sent to any spelling of email and
// the token of its link.
func (e *emailApp) lastReset(email string) (sentReset, string) {
	e.t.Helper()
	sent := e.mailbox.resetsTo(email)
	if len(sent) == 0 {
		e.t.Fatalf("no reset email to %s", email)
	}
	last := sent[len(sent)-1]
	token, ok := strings.CutPrefix(last.Data.URL, testBaseURL+"/auth/reset-password?token=")
	if !ok || len(token) != 64 {
		e.t.Fatalf("reset link %q", last.Data.URL)
	}
	return last, token
}

// forgetTokens removes the reset and verification tokens of these addresses
// when the test ends; they don't belong to a user.
func forgetTokens(t *testing.T, pool *pgxpool.Pool, identifiers ...string) {
	t.Cleanup(func() {
		ctx := context.Background()
		pool.Exec(ctx, `DELETE FROM "PasswordResetToken" WHERE identifier = ANY($1)`, identifiers)
		pool.Exec(ctx, `DELETE FROM "VerificationToken" WHERE identifier = ANY($1)`, identifiers)
		pool.Exec(ctx, `DELETE FROM "EmailVerificationCode" WHERE identifier = ANY($1)`, identifiers)
	})
}

var errSMTP = errors.New("550 5.1.1 Mailbox unavailable")
