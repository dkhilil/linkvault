// Package apitest runs API handlers against the database of DATABASE_URL
// (with the Prisma schema applied) for tests: users with tokens, requests,
// and a stand-in for PostHog.
package apitest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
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

	"github.com/hankeybannister/linkvault/apps/server/internal/analytics"
	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/auth"
	"github.com/hankeybannister/linkvault/apps/server/internal/config"
	"github.com/hankeybannister/linkvault/apps/server/internal/db"
	"github.com/hankeybannister/linkvault/apps/server/internal/nextauth"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
)

const (
	Secret   = "go-api-test-secret"
	Password = "Corr3ct-horse"
)

var (
	poolOnce sync.Once
	pool     *pgxpool.Pool
	poolErr  error
)

// Pool is the test database; the test is skipped when DATABASE_URL isn't set.
func Pool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL is not set")
	}
	poolOnce.Do(func() { pool, poolErr = db.Open(context.Background(), url) })
	if poolErr != nil {
		t.Fatal(poolErr)
	}
	return pool
}

// Env is a set of handler dependencies on the test database. Change
// Deps.Config (demo mode, admin, email) before serving requests.
type Env struct {
	T     testing.TB
	Deps  *api.Deps
	Codec *nextauth.Codec
	Mux   *http.ServeMux
}

// New returns an Env with an empty mux for the handlers under test. The
// administrator is user 1, as when NEXT_PUBLIC_ADMIN isn't set.
func New(t testing.TB) *Env {
	t.Helper()
	p := Pool(t)
	codec, err := nextauth.NewCodec(Secret)
	if err != nil {
		t.Fatal(err)
	}
	authURL, _ := url.Parse("http://127.0.0.1:3000/api/v1/auth")
	files := t.TempDir()
	cfg := &config.Config{Secret: Secret, AuthURL: authURL, AdminID: 1, PaginationTake: 50, Version: "v0.0.0-test",
		Storage: config.StorageConfig{Dir: files}}
	store := auth.NewStore(p)
	tokens := &auth.Tokens{Codec: codec, Store: store, Now: time.Now}
	return &Env{
		T: t,
		Deps: &api.Deps{
			Pool:        p,
			Tokens:      tokens,
			Credentials: &auth.Credentials{Store: store, Secret: Secret, Now: time.Now},
			Config:      cfg,
			Storage:     storage.Local{Root: files},
			Now:         time.Now,
		},
		Codec: codec,
		Mux:   http.NewServeMux(),
	}
}

// User is a test user and a bearer token for it.
type User struct {
	ID       int
	Username string
	Email    string
	Token    string
}

// UserOptions change the user New creates.
type UserOptions struct {
	NoUsername  bool
	Unverified  bool
	NoPassword  bool
	NoAnalytics bool // shareUsageAnalytics false
}

var passwordHash = sync.OnceValue(func() string {
	hash, _ := bcrypt.GenerateFromPassword([]byte(Password), bcrypt.MinCost)
	return string(hash)
})

// RandomHex returns n random bytes as hex, for unique names.
func RandomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// User adds a user named gotest-<label>-<random> with password Password,
// deleted with everything it owns when the test ends.
func (e *Env) User(label string, opts ...UserOptions) User {
	e.T.Helper()
	var o UserOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	u := User{Username: "gotest-" + label + "-" + RandomHex(4)}
	u.Email = u.Username + "@lab.test"

	var username, password *string
	var verified *time.Time
	if !o.NoUsername {
		username = &u.Username
	}
	if !o.NoPassword {
		hash := passwordHash()
		password = &hash
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	if !o.Unverified {
		verified = &now
	}

	ctx := context.Background()
	err := e.Deps.Pool.QueryRow(ctx, `
		INSERT INTO "User" (uuid, username, email, "emailVerified", password, "shareUsageAnalytics", "createdAt", "updatedAt")
		VALUES (gen_random_uuid(), $1, $2, $3, $4, $5, $6, $6) RETURNING id`,
		username, u.Email, verified, password, !o.NoAnalytics, now,
	).Scan(&u.ID)
	if err != nil {
		e.T.Fatal(err)
	}
	e.T.Cleanup(func() {
		e.Deps.Pool.Exec(ctx, `DELETE FROM "EmailVerificationCode" WHERE identifier = $1`, u.Email)
		e.Deps.Pool.Exec(ctx, `DELETE FROM "User" WHERE id = $1`, u.ID)
	})
	u.Token = e.TokenFor(u.ID)
	return u
}

// TokenFor makes a web-session token for userID, valid while the user's
// session version is 0.
func (e *Env) TokenFor(userID int) string {
	e.T.Helper()
	token, err := e.Codec.Encode(nextauth.Token{"id": userID, "sub": userID, "sessionId": nextauth.NewUUID(), "sessionVersion": 0}, time.Hour)
	if err != nil {
		e.T.Fatal(err)
	}
	return token
}

// Exec runs SQL for test setup, failing the test on error.
func (e *Env) Exec(sql string, args ...any) {
	e.T.Helper()
	if _, err := e.Deps.Pool.Exec(context.Background(), sql, args...); err != nil {
		e.T.Fatal(err)
	}
}

// Response is a recorded response.
type Response struct {
	Code   int
	Header http.Header
	Body   []byte
	t      testing.TB
}

// JSON decodes the body into any (numbers as float64).
func (r *Response) JSON() any {
	r.t.Helper()
	var v any
	if err := json.Unmarshal(r.Body, &v); err != nil {
		r.t.Fatalf("response %d %q: %v", r.Code, r.Body, err)
	}
	return v
}

// Response is the "response" field of the usual {"response": ...} body.
func (r *Response) Response() any {
	r.t.Helper()
	obj, ok := r.JSON().(map[string]any)
	if !ok {
		r.t.Fatalf("response %d %q is not an object", r.Code, r.Body)
	}
	return obj["response"]
}

// Request sends a request through Mux. body is sent as JSON unless it is a
// string or []byte (sent as is); token, when set, as a bearer token.
func (e *Env) Request(method, path string, body any, token string, header ...http.Header) *Response {
	e.T.Helper()
	var reader io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		reader = strings.NewReader(b)
	case []byte:
		reader = bytes.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			e.T.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, path, reader)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	for _, h := range header {
		for k, v := range h {
			r.Header[k] = v
		}
	}
	rec := httptest.NewRecorder()
	e.Mux.ServeHTTP(rec, r)
	return &Response{Code: rec.Code, Header: rec.Header(), Body: rec.Body.Bytes(), t: e.T}
}

// Event is an event PostHog received.
type Event struct {
	Event      string         `json:"event"`
	DistinctID string         `json:"distinct_id"`
	Properties map[string]any `json:"properties"`
}

// PostHog stands in for PostHog and turns usage analytics on for Env.
type PostHog struct {
	mu     sync.Mutex
	events []Event
	client *analytics.Client
}

// PostHog starts a stand-in PostHog server and sets Deps.Analytics to it.
func (e *Env) PostHog() *PostHog {
	e.T.Helper()
	ph := &PostHog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			APIKey string  `json:"api_key"`
			Batch  []Event `json:"batch"`
		}
		if r.URL.Path != "/batch/" || json.NewDecoder(r.Body).Decode(&body) != nil || body.APIKey != "phc_test" {
			http.Error(w, fmt.Sprintf("unexpected %s %s", r.Method, r.URL.Path), http.StatusBadRequest)
			return
		}
		ph.mu.Lock()
		ph.events = append(ph.events, body.Batch...)
		ph.mu.Unlock()
		w.Write([]byte(`{"status":1}`))
	}))
	e.T.Cleanup(srv.Close)
	ph.client = analytics.New("phc_test", srv.URL)
	e.Deps.Analytics = ph.client
	return ph
}

// Events waits for the events sent so far and returns them.
func (p *PostHog) Events() []Event {
	p.client.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Event(nil), p.events...)
}
