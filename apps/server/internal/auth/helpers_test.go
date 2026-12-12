package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"github.com/hankeybannister/linkvault/apps/server/internal/db"
	"github.com/hankeybannister/linkvault/apps/server/internal/nextauth"
)

const (
	testSecret   = "go-auth-test-secret"
	testPassword = "Corr3ct-horse"
	authURL      = "http://127.0.0.1:3000/api/v1/auth"
	origin       = "http://127.0.0.1:3000"
	waitMessage  = "Too many incorrect passwords. Please try again in 25 seconds."
	invalidLogin = "Invalid credentials. You might need to reset your password if you're sure you already signed up with the current username/email."
)

// testPool is the database of DATABASE_URL, nil when it isn't set.
var testPool *pgxpool.Pool

func TestMain(m *testing.M) {
	// Expected failures (a deleted account, an unreachable database) are logged.
	slog.SetDefault(slog.New(slog.DiscardHandler))

	if databaseURL := os.Getenv("DATABASE_URL"); databaseURL != "" {
		pool, err := db.Open(context.Background(), databaseURL)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		testPool = pool
	}

	code := m.Run()
	if testPool != nil {
		testPool.Close()
	}
	os.Exit(code)
}

func needDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if testPool == nil {
		t.Skip("DATABASE_URL is not set")
	}
	return testPool
}

// clock is a settable time, so retry and code timing needs no sleeping.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func (c *clock) Add(d time.Duration) { c.Set(c.Now().Add(d)) }

// fakeMailer records the codes it is asked to send.
type fakeMailer struct {
	mu    sync.Mutex
	codes map[string][]string
}

func (m *fakeMailer) SendVerificationCode(_ context.Context, to, code string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.codes == nil {
		m.codes = map[string][]string{}
	}
	m.codes[to] = append(m.codes[to], code)
	return nil
}

func (m *fakeMailer) sent(to string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.codes[to]...)
}

// app wires the session API and the web routes like server.New does, with a
// fixed clock (Prisma keeps milliseconds, so it starts on one).
type app struct {
	t           *testing.T
	store       *Store
	codec       *nextauth.Codec
	cookies     nextauth.Cookies
	tokens      *Tokens
	credentials *Credentials
	mailer      *fakeMailer
	clock       *clock
	mux         *http.ServeMux
}

func newApp(t *testing.T, pool *pgxpool.Pool) *app {
	t.Helper()
	codec, err := nextauth.NewCodec(testSecret)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{
		t:      t,
		store:  NewStore(pool),
		codec:  codec,
		mailer: &fakeMailer{},
		clock:  &clock{now: time.Now().UTC().Truncate(time.Millisecond)},
		mux:    http.NewServeMux(),
	}
	a.credentials = &Credentials{Store: a.store, Secret: testSecret, Now: a.clock.Now}
	a.tokens = &Tokens{Codec: codec, Cookies: a.cookies, Store: a.store, Now: a.clock.Now}
	base, _ := url.Parse(authURL)

	(&SessionAPI{Codec: codec, Tokens: a.tokens, Credentials: a.credentials, Store: a.store, Now: a.clock.Now}).Register(a.mux)
	(&Web{
		Codec:       codec,
		Cookies:     a.cookies,
		CSRF:        nextauth.CSRF{Cookies: a.cookies, Secret: testSecret},
		Tokens:      a.tokens,
		Credentials: a.credentials,
		Store:       a.store,
		AuthURL:     base,
		Now:         a.clock.Now,
	}).Register(a.mux)
	return a
}

// withEmail turns on email verification, as EMAIL_FROM and EMAIL_SERVER do.
func (a *app) withEmail() *app {
	a.credentials.Mailer = a.mailer
	return a
}

func (a *app) serve(r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	a.mux.ServeHTTP(rec, r)
	return rec
}

func jsonRequest(method, path string, body any) *http.Request {
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func bearer(r *http.Request, token string) *http.Request {
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

// apiLogin posts to /api/v1/session; extra adds or replaces body fields.
func (a *app) apiLogin(username, password string, extra ...map[string]any) *httptest.ResponseRecorder {
	body := map[string]any{"username": username, "password": password}
	for _, e := range extra {
		for k, v := range e {
			body[k] = v
		}
	}
	return a.serve(jsonRequest(http.MethodPost, "/api/v1/session", body))
}

func (a *app) failAPILogins(username string, count int) {
	a.t.Helper()
	for i := range count {
		if rec := a.apiLogin(username, fmt.Sprintf("wrong-password-%d", i)); rec.Code != http.StatusBadRequest {
			a.t.Fatalf("wrong password %d: %d %s", i, rec.Code, rec.Body)
		}
	}
}

// appSession signs in through the session API and returns the bearer token.
func (a *app) appSession(username, name string) string {
	a.t.Helper()
	rec := a.apiLogin(username, testPassword, map[string]any{"sessionName": name})
	if rec.Code != http.StatusOK {
		a.t.Fatalf("app session: %d %s", rec.Code, rec.Body)
	}
	return responseOf(a.t, rec)["response"].(map[string]any)["token"].(string)
}

// webSession is the cookie value next-auth gives a browser that signed in.
func (a *app) webSession(userID int, extra nextauth.Token) string {
	a.t.Helper()
	claims := nextauth.Token{"id": userID, "sub": userID, "sessionId": nextauth.NewUUID(), "sessionVersion": 0}
	for k, v := range extra {
		claims[k] = v
	}
	token, err := a.codec.Encode(claims, SessionMaxAge)
	if err != nil {
		a.t.Fatal(err)
	}
	return token
}

// apiKey stores an access token like the Next.js app's postToken.
func (a *app) apiKey(pool *pgxpool.Pool, userID int) string {
	a.t.Helper()
	token, err := a.codec.Encode(nextauth.Token{"id": userID}, 30*24*time.Hour)
	if err != nil {
		a.t.Fatal(err)
	}
	claims, _ := a.codec.Decode(token)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO "AccessToken" (name, "userId", token, expires, "updatedAt")
		VALUES ($1, $2, $3, $4, $4)`,
		"key-"+randomHex(4), userID, claims.String("jti"), time.Now().UTC().Add(30*24*time.Hour))
	if err != nil {
		a.t.Fatal(err)
	}
	return token
}

// signedIn reports whether an API route would accept the request's token.
func (a *app) signedIn(r *http.Request) bool {
	a.t.Helper()
	token, _, err := a.tokens.Verify(r)
	if err != nil {
		a.t.Fatal(err)
	}
	return token != nil
}

func withCookie(name, value string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: name, Value: value})
	return r
}

func responseOf(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response %d %q: %v", rec.Code, rec.Body, err)
	}
	return body
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

type testUser struct {
	ID              int
	Username, Email string
}

type userOptions struct {
	noPassword, unverified, noUsername bool
}

var passwordHash = sync.OnceValue(func() string {
	hash, _ := bcrypt.GenerateFromPassword([]byte(testPassword), bcrypt.MinCost)
	return string(hash)
})

// createUser adds a user with a unique username and email, removed when the test ends.
func createUser(t *testing.T, pool *pgxpool.Pool, label string, opts userOptions) testUser {
	t.Helper()
	u := testUser{Username: "gotest-" + label + "-" + randomHex(4)}
	u.Email = u.Username + "@lab.test"

	var username, password *string
	var verified *time.Time
	if !opts.noUsername {
		username = &u.Username
	}
	if !opts.noPassword {
		hash := passwordHash()
		password = &hash
	}
	if !opts.unverified {
		now := time.Now().UTC()
		verified = &now
	}

	ctx := context.Background()
	err := pool.QueryRow(ctx, `
		INSERT INTO "User" (uuid, username, email, "emailVerified", password, "updatedAt")
		VALUES (gen_random_uuid(), $1, $2, $3, $4, $5) RETURNING id`,
		username, u.Email, verified, password, time.Now().UTC(),
	).Scan(&u.ID)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		pool.Exec(ctx, `DELETE FROM "EmailVerificationCode" WHERE identifier = $1`, u.Email)
		pool.Exec(ctx, `DELETE FROM "User" WHERE id = $1`, u.ID)
	})
	return u
}

func execSQL(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func retries(t *testing.T, pool *pgxpool.Pool, id int) (count int, at *time.Time) {
	t.Helper()
	err := pool.QueryRow(context.Background(), `SELECT "passwordRetries", "passwordRetryAt" FROM "User" WHERE id = $1`, id).Scan(&count, &at)
	if err != nil {
		t.Fatal(err)
	}
	return count, at
}

// lockOut sets the retry count to the limit with the last attempt ago before
// now by the database's clock, which the limit goes by (negative: ahead).
func lockOut(t *testing.T, pool *pgxpool.Pool, id int, ago time.Duration) {
	t.Helper()
	execSQL(t, pool, `UPDATE "User" SET "passwordRetries" = $2,
		"passwordRetryAt" = (statement_timestamp() AT TIME ZONE 'UTC')::timestamp(3) - $3 * interval '1 millisecond'
		WHERE id = $1`, id, MaxPasswordRetries, ago.Milliseconds())
}

// passTime moves the last password attempt d into the past, as if d had passed.
func passTime(t *testing.T, pool *pgxpool.Pool, id int, d time.Duration) {
	t.Helper()
	execSQL(t, pool, `UPDATE "User" SET "passwordRetryAt" = "passwordRetryAt" - $2 * interval '1 millisecond' WHERE id = $1`, id, d.Milliseconds())
}

type accessToken struct {
	Name, Token        string
	Revoked, IsSession bool
	Expires            time.Time
}

func accessTokens(t *testing.T, pool *pgxpool.Pool, userID int) []accessToken {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT name, token, revoked, "isSession", expires FROM "AccessToken" WHERE "userId" = $1 ORDER BY id`, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var tokens []accessToken
	for rows.Next() {
		var a accessToken
		if err := rows.Scan(&a.Name, &a.Token, &a.Revoked, &a.IsSession, &a.Expires); err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return tokens
}
