package accounts

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/auth"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// postUserSchema is PostUserSchema(), which depends on whether email is enabled.
func postUserSchema(emailEnabled bool) validate.Schema {
	email := validate.Nullish(validate.String())
	username := validate.Schema(validate.String().Trim().Lower().Min(3).Max(50).Regex("/^[a-z0-9_-]{3,50}$/"))
	if emailEnabled {
		email = validate.String().Trim().Email().Lower()
		username = validate.Optional(validate.String())
	}
	return validate.Object(
		validate.Field{Name: "name", Schema: validate.Optional(validate.String().Trim().Min(1).Max(50))},
		validate.Field{Name: "password", Schema: validate.Optional(validate.String().Min(8).Max(2048))},
		validate.Field{Name: "email", Schema: email},
		validate.Field{Name: "username", Schema: username},
	)
}

// user is every column of a User but the password, as Prisma returns it.
type user struct {
	ID                      int      `json:"id"`
	UUID                    string   `json:"uuid"`
	Name                    *string  `json:"name"`
	Username                *string  `json:"username"`
	Email                   *string  `json:"email"`
	EmailVerified           *js.Time `json:"emailVerified"`
	UnverifiedNewEmail      *string  `json:"unverifiedNewEmail"`
	Image                   *string  `json:"image"`
	Locale                  string   `json:"locale"`
	CollectionOrder         []int32  `json:"collectionOrder"`
	LinksRouteTo            string   `json:"linksRouteTo"`
	Theme                   string   `json:"theme"`
	ReadableFontFamily      *string  `json:"readableFontFamily"`
	ReadableFontSize        *string  `json:"readableFontSize"`
	ReadableLineHeight      *string  `json:"readableLineHeight"`
	ReadableLineWidth       *string  `json:"readableLineWidth"`
	PreventDuplicateLinks   bool     `json:"preventDuplicateLinks"`
	ArchiveAsScreenshot     bool     `json:"archiveAsScreenshot"`
	ArchiveAsMonolith       bool     `json:"archiveAsMonolith"`
	ArchiveAsPDF            bool     `json:"archiveAsPDF"`
	ArchiveAsReadable       bool     `json:"archiveAsReadable"`
	ArchiveAsWaybackMachine bool     `json:"archiveAsWaybackMachine"`
	LastPickedAt            *js.Time `json:"lastPickedAt"`
	ShareUsageAnalytics     bool     `json:"shareUsageAnalytics"`
	SessionVersion          int      `json:"sessionVersion"`
	PasswordRetries         int      `json:"passwordRetries"`
	PasswordRetryAt         *js.Time `json:"passwordRetryAt"`
	CreatedAt               js.Time  `json:"createdAt"`
	UpdatedAt               js.Time  `json:"updatedAt"`
}

const userColumns = `id, uuid::text, name, username, email, "emailVerified", "unverifiedNewEmail", image, locale,
	"collectionOrder", "linksRouteTo"::text, theme::text, "readableFontFamily", "readableFontSize", "readableLineHeight",
	"readableLineWidth", "preventDuplicateLinks", "archiveAsScreenshot", "archiveAsMonolith", "archiveAsPDF",
	"archiveAsReadable", "archiveAsWaybackMachine", "lastPickedAt", "shareUsageAnalytics", "sessionVersion",
	"passwordRetries", "passwordRetryAt", "createdAt", "updatedAt", password IS NOT NULL`

// scanUser reads userColumns and reports whether the user has a password.
func scanUser(row pgx.Row) (user, bool, error) {
	var u user
	var hasPassword bool
	err := row.Scan(&u.ID, &u.UUID, &u.Name, &u.Username, &u.Email, &u.EmailVerified, &u.UnverifiedNewEmail, &u.Image,
		&u.Locale, &u.CollectionOrder, &u.LinksRouteTo, &u.Theme, &u.ReadableFontFamily, &u.ReadableFontSize,
		&u.ReadableLineHeight, &u.ReadableLineWidth, &u.PreventDuplicateLinks, &u.ArchiveAsScreenshot,
		&u.ArchiveAsMonolith, &u.ArchiveAsPDF, &u.ArchiveAsReadable, &u.ArchiveAsWaybackMachine, &u.LastPickedAt,
		&u.ShareUsageAnalytics, &u.SessionVersion, &u.PasswordRetries, &u.PasswordRetryAt, &u.CreatedAt, &u.UpdatedAt,
		&hasPassword)
	if u.CollectionOrder == nil {
		u.CollectionOrder = []int32{}
	}
	return u, hasPassword, err
}

// listedUser is what the admin sees of each user, and of a user they create.
type listedUser struct {
	ID            int      `json:"id"`
	Username      *string  `json:"username"`
	Email         *string  `json:"email"`
	EmailVerified *js.Time `json:"emailVerified"`
	CreatedAt     js.Time  `json:"createdAt"`
}

const listedUserColumns = `id, username, email, "emailVerified", "createdAt"`

func scanListedUser(row pgx.Row) (listedUser, error) {
	var u listedUser
	err := row.Scan(&u.ID, &u.Username, &u.Email, &u.EmailVerified, &u.CreatedAt)
	return u, err
}

func (h *Handler) listUsers(w http.ResponseWriter, r *http.Request) {
	u, ok := h.User(w, r)
	if !ok {
		return
	}
	if !h.IsAdmin(u.ID) {
		httpx.Response(w, http.StatusUnauthorized, "Permission denied.")
		return
	}

	rows, err := h.Pool.Query(r.Context(), `SELECT `+listedUserColumns+` FROM "User" ORDER BY id`)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	users, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (listedUser, error) { return scanListedUser(row) })
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if users == nil {
		users = []listedUser{}
	}
	httpx.Response(w, http.StatusOK, users)
}

// parentUser is isAuthenticatedRequest: the id of the existing user a valid
// token belongs to, 0 for anyone else.
func (h *Handler) parentUser(r *http.Request) (int, error) {
	token, _, err := h.Tokens.Verify(r)
	if err != nil || token == nil {
		return 0, err
	}
	var id int
	err = h.Pool.QueryRow(r.Context(), `SELECT id FROM "User" WHERE id = $1`, token.UserID()).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func autoUsername() string { return "user" + strconv.Itoa(int(math.Round(rand.Float64()*1e9))) }

func (h *Handler) createUser(w http.ResponseWriter, r *http.Request) {
	if h.DemoBlocked(w) {
		return
	}

	parentID, err := h.parentUser(r)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	isAdmin := parentID != 0 && h.IsAdmin(parentID)

	if h.Config.Public.DisableRegistration && !isAdmin {
		httpx.Response(w, http.StatusBadRequest, "Registration is disabled.")
		return
	}

	body, err := httpx.Body(w, r)
	if errors.Is(err, httpx.ErrInvalidJSON) {
		httpx.Response(w, http.StatusBadRequest, "Invalid JSON")
		return
	} else if err != nil {
		httpx.Response(w, http.StatusBadRequest, err.Error())
		return
	}
	emailEnabled := h.Config.EmailEnabled()
	parsed, message := validate.Parse(postUserSchema(emailEnabled), body)
	if message != "" {
		httpx.Response(w, http.StatusBadRequest, message)
		return
	}
	data := parsed.(map[string]any)
	name, _ := data["name"].(string)
	email, _ := data["email"].(string)
	password, _ := data["password"].(string)
	username, _ := data["username"].(string)
	if username == "" {
		username = autoUsername()
	}

	if !emailEnabled && password == "" {
		httpx.Response(w, http.StatusBadRequest, "Password is required.")
		return
	}

	// Without email, a given address isn't saved but still has to be free.
	var exists bool
	err = h.Pool.QueryRow(r.Context(), `
		SELECT EXISTS (SELECT 1 FROM "User" WHERE ($1 <> '' AND email = $1) OR username = $2)`,
		strings.ToLower(strings.TrimSpace(email)), strings.ToLower(strings.TrimSpace(username))).Scan(&exists)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if exists {
		httpx.Response(w, http.StatusBadRequest, "Email or Username already exists.")
		return
	}

	var hash *string
	if password != "" {
		h, err := auth.HashPassword(password)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		hash = &h
	}
	var savedEmail *string
	if emailEnabled {
		savedEmail = &email
	}
	now := h.Now().UTC().Truncate(time.Millisecond)
	var verified *time.Time
	if isAdmin {
		verified = &now
	}
	var savedName *string
	if name != "" {
		savedName = &name
	}

	var created user
	var listed listedUser
	err = pgx.BeginFunc(r.Context(), h.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(r.Context(), `
			INSERT INTO "User" (uuid, name, username, email, "emailVerified", password, "createdAt", "updatedAt")
			VALUES (gen_random_uuid(), $1, $2, $3, $4, $5, $6, $6) RETURNING `+userColumns,
			savedName, username, savedEmail, verified, hash, now)
		var err error
		if created, _, err = scanUser(row); err != nil {
			return err
		}
		listed = listedUser{ID: created.ID, Username: created.Username, Email: created.Email, EmailVerified: created.EmailVerified, CreatedAt: created.CreatedAt}
		return createDashboardSections(r.Context(), tx, created.ID, now)
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	// Accounts an admin creates aren't sign ups
	if parentID == 0 {
		h.Analytics.Capture(r, created.ID, created.ShareUsageAnalytics, "signed_up", map[string]any{"method": "credentials"})
	}

	if isAdmin {
		httpx.Response(w, http.StatusCreated, listed)
		return
	}
	httpx.Response(w, http.StatusCreated, created)
}

func createDashboardSections(ctx context.Context, q api.Querier, userID int, now time.Time) error {
	_, err := q.Exec(ctx, `
		INSERT INTO "DashboardSection" ("userId", "order", type, "createdAt", "updatedAt")
		VALUES ($1, 0, 'STATS', $2, $2), ($1, 1, 'RECENT_LINKS', $2, $2), ($1, 2, 'PINNED_LINKS', $2, $2)`,
		userID, now)
	return err
}

type dashboardSection struct {
	ID           int     `json:"id"`
	UserID       int     `json:"userId"`
	CollectionID *int    `json:"collectionId"`
	Type         string  `json:"type"`
	Order        int     `json:"order"`
	CreatedAt    js.Time `json:"createdAt"`
	UpdatedAt    js.Time `json:"updatedAt"`
}

// me answers getUserById for the token's user.
func (h *Handler) me(w http.ResponseWriter, r *http.Request) {
	token, ok := h.Token(w, r)
	if !ok {
		return
	}

	u, hasPassword, err := scanUser(h.Pool.QueryRow(r.Context(), `SELECT `+userColumns+` FROM "User" WHERE id = $1`, token.UserID()))
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Response(w, http.StatusNotFound, "User not found.")
		return
	}
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	rows, err := h.Pool.Query(r.Context(), `
		SELECT id, "userId", "collectionId", type::text, "order", "createdAt", "updatedAt"
		FROM "DashboardSection" WHERE "userId" = $1`, u.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	sections, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dashboardSection, error) {
		var s dashboardSection
		err := row.Scan(&s.ID, &s.UserID, &s.CollectionID, &s.Type, &s.Order, &s.CreatedAt, &s.UpdatedAt)
		return s, err
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if sections == nil {
		sections = []dashboardSection{}
	}

	httpx.Response(w, http.StatusOK, struct {
		user
		DashboardSections []dashboardSection `json:"dashboardSections"`
		HasPassword       bool               `json:"hasPassword"`
	}{u, sections, hasPassword})
}

type publicUser struct {
	ID                  int     `json:"id"`
	Name                *string `json:"name"`
	Username            *string `json:"username"`
	Image               *string `json:"image"`
	ArchiveAsScreenshot bool    `json:"archiveAsScreenshot"`
	ArchiveAsMonolith   bool    `json:"archiveAsMonolith"`
	ArchiveAsPDF        bool    `json:"archiveAsPDF"`
}

// publicUser looks a user up by id or username; signed-in requests may also
// look one up by email address.
func (h *Handler) publicUser(w http.ResponseWriter, r *http.Request) {
	lookup := r.PathValue("id")
	isID := strings.Trim(lookup, "0123456789") == ""

	token, _, err := h.Tokens.Verify(r)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	const columns = `SELECT id, name, username, image, "archiveAsScreenshot", "archiveAsMonolith", "archiveAsPDF" FROM "User" `
	var row pgx.Row
	switch {
	case isID:
		id := js.Number(lookup)
		// Prisma rejects ids that don't fit its 32-bit Int.
		if id > math.MaxInt32 {
			httpx.ServerError(w, r, errors.New("user id is not a 32-bit integer"))
			return
		}
		row = h.Pool.QueryRow(r.Context(), columns+`WHERE id = $1 LIMIT 1`, int(id))
	case token != nil:
		row = h.Pool.QueryRow(r.Context(), columns+`WHERE username = $1 OR email = $1 LIMIT 1`, lookup)
	default:
		row = h.Pool.QueryRow(r.Context(), columns+`WHERE username = $1 LIMIT 1`, lookup)
	}

	var u publicUser
	err = row.Scan(&u.ID, &u.Name, &u.Username, &u.Image, &u.ArchiveAsScreenshot, &u.ArchiveAsMonolith, &u.ArchiveAsPDF)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Response(w, http.StatusNotFound, "User not found.")
		return
	}
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, u)
}
