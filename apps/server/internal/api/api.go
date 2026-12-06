// Package api holds what every API handler ported from Next.js shares: who
// is signed in, the demo-mode and admin rules, and routing.
package api

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hankeybannister/linkvault/apps/server/internal/analytics"
	"github.com/hankeybannister/linkvault/apps/server/internal/auth"
	"github.com/hankeybannister/linkvault/apps/server/internal/config"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/nextauth"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
)

// Deps are the dependencies handlers share.
type Deps struct {
	Pool        *pgxpool.Pool
	Tokens      *auth.Tokens
	Credentials *auth.Credentials // passwords and emailed codes; Mailer is nil without email
	Config      *config.Config
	Analytics   *analytics.Client // nil unless PostHog is configured
	Storage     storage.Storage   // preserved files: local folder or S3
	Now         func() time.Time
}

// Querier runs queries on the pool or in a transaction.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// User is the signed-in user. Handlers query any other column themselves.
type User struct {
	ID                  int
	Username            string
	Email               *string
	EmailVerified       *time.Time
	ShareUsageAnalytics bool
}

// Token answers like verifyToken: the request's valid token, or a 401 with
// the reason.
func (d *Deps) Token(w http.ResponseWriter, r *http.Request) (nextauth.Token, bool) {
	token, message, err := d.Tokens.Verify(r)
	if err != nil {
		httpx.ServerError(w, r, err)
		return nil, false
	}
	if token == nil {
		httpx.Response(w, http.StatusUnauthorized, message)
		return nil, false
	}
	return token, true
}

// User answers like verifyUser: the signed-in user, or the error response
// for a missing token, a deleted user, a user without a username or, with
// email enabled, an unverified email.
func (d *Deps) User(w http.ResponseWriter, r *http.Request) (*User, bool) {
	token, ok := d.Token(w, r)
	if !ok {
		return nil, false
	}

	var u User
	var username *string
	err := d.Pool.QueryRow(r.Context(),
		`SELECT id, username, email, "emailVerified", "shareUsageAnalytics" FROM "User" WHERE id = $1`,
		token.UserID()).Scan(&u.ID, &username, &u.Email, &u.EmailVerified, &u.ShareUsageAnalytics)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Response(w, http.StatusNotFound, "User not found.")
		return nil, false
	}
	if err != nil {
		httpx.ServerError(w, r, err)
		return nil, false
	}
	if username == nil || *username == "" {
		httpx.Response(w, http.StatusUnauthorized, "Username not found.")
		return nil, false
	}
	u.Username = *username
	if u.EmailVerified == nil && d.Config.Public.EmailProvider {
		httpx.Response(w, http.StatusUnauthorized, "Email not verified, please verify your email to continue using LinkVault.")
		return nil, false
	}
	return &u, true
}

// DemoMessage answers changes on a read-only demo instance.
const DemoMessage = "This action is disabled because this is a read-only demo of LinkVault."

// DemoBlocked answers 400 and reports true on a demo instance.
func (d *Deps) DemoBlocked(w http.ResponseWriter) bool {
	if !d.Config.Public.Demo {
		return false
	}
	httpx.Response(w, http.StatusBadRequest, DemoMessage)
	return true
}

// IsAdmin tells whether userID is the instance's administrator.
func (d *Deps) IsAdmin(userID int) bool { return float64(userID) == d.Config.AdminID }

// Methods maps HTTP methods to the handlers of one path.
type Methods map[string]http.HandlerFunc

// Handle routes pattern (a ServeMux path pattern without a method) to
// methods. Other methods get 405, so they don't fall through to Next.js,
// which no longer has the route. Methods are told apart here rather than in
// ServeMux patterns: "GET /tags/{id}" next to "/tags/merge" would be an
// ambiguous pair that ServeMux refuses at startup.
func Handle(mux *http.ServeMux, pattern string, methods Methods) {
	allowed := make([]string, 0, len(methods))
	for method := range methods {
		allowed = append(allowed, method)
	}
	sort.Strings(allowed)
	allow := strings.Join(allowed, ", ")
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		h, ok := methods[r.Method]
		if !ok && r.Method == http.MethodHead {
			h, ok = methods[http.MethodGet]
		}
		if !ok {
			w.Header().Set("Allow", allow)
			httpx.Response(w, http.StatusMethodNotAllowed, "Method not allowed.")
			return
		}
		h(w, r)
	})
}
