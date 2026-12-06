package accounts

import (
	"errors"
	"math"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/nextauth"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// TokenExpiry values of @linkwarden/types.
const (
	expirySevenDays = iota
	expiryOneMonth
	expiryTwoMonths
	expiryThreeMonths
	expiryNever
)

var postTokenSchema = validate.Object(
	validate.Field{Name: "name", Schema: validate.String().Max(50)},
	validate.Field{Name: "expires", Schema: validate.NumberEnum(expirySevenDays, expiryOneMonth, expiryTwoMonths, expiryThreeMonths, expiryNever)},
)

type listedToken struct {
	ID        int     `json:"id"`
	Name      string  `json:"name"`
	IsSession bool    `json:"isSession"`
	Expires   js.Time `json:"expires"`
	CreatedAt js.Time `json:"createdAt"`
}

type accessToken struct {
	ID         int      `json:"id"`
	Name       string   `json:"name"`
	UserID     int      `json:"userId"`
	Token      string   `json:"token"`
	Revoked    bool     `json:"revoked"`
	IsSession  bool     `json:"isSession"`
	Expires    js.Time  `json:"expires"`
	LastUsedAt *js.Time `json:"lastUsedAt"`
	CreatedAt  js.Time  `json:"createdAt"`
	UpdatedAt  js.Time  `json:"updatedAt"`
}

const accessTokenColumns = `id, name, "userId", token, revoked, "isSession", expires, "lastUsedAt", "createdAt", "updatedAt"`

func scanAccessToken(row pgx.Row) (accessToken, error) {
	var t accessToken
	err := row.Scan(&t.ID, &t.Name, &t.UserID, &t.Token, &t.Revoked, &t.IsSession, &t.Expires, &t.LastUsedAt, &t.CreatedAt, &t.UpdatedAt)
	return t, err
}

func (h *Handler) listTokens(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
		return
	}

	rows, err := h.Pool.Query(r.Context(),
		`SELECT id, name, "isSession", expires, "createdAt" FROM "AccessToken" WHERE "userId" = $1 AND revoked = false`, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	tokens, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (listedToken, error) {
		var t listedToken
		err := row.Scan(&t.ID, &t.Name, &t.IsSession, &t.Expires, &t.CreatedAt)
		return t, err
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if tokens == nil {
		tokens = []listedToken{}
	}
	httpx.Response(w, http.StatusOK, tokens)
}

func (h *Handler) createToken(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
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
	parsed, message := validate.Parse(postTokenSchema, body)
	if message != "" {
		httpx.Response(w, http.StatusBadRequest, message)
		return
	}
	data := parsed.(map[string]any)
	name := data["name"].(string)

	var exists bool
	err = h.Pool.QueryRow(r.Context(),
		`SELECT EXISTS (SELECT 1 FROM "AccessToken" WHERE name = $1 AND revoked = false AND "userId" = $2)`,
		name, user.ID).Scan(&exists)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if exists {
		httpx.Response(w, http.StatusBadRequest, "Token with that name already exists.")
		return
	}

	// The key itself lives a little longer than its row says for "never",
	// as in the Next.js app.
	days, keyDays := 7, 7
	switch data["expires"].(float64) {
	case expiryOneMonth:
		days, keyDays = 30, 30
	case expiryTwoMonths:
		days, keyDays = 60, 60
	case expiryThreeMonths:
		days, keyDays = 90, 90
	case expiryNever:
		days, keyDays = 73000, 73050
	}
	now := h.Now().UTC().Truncate(time.Millisecond)

	secretKey, err := h.Tokens.Codec.Encode(nextauth.Token{"id": user.ID}, time.Duration(keyDays)*24*time.Hour)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	claims, err := h.Tokens.Codec.Decode(secretKey)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	token, err := scanAccessToken(h.Pool.QueryRow(r.Context(), `
		INSERT INTO "AccessToken" (name, "userId", token, expires, "createdAt", "updatedAt")
		VALUES ($1, $2, $3, $4, $5, $5) RETURNING `+accessTokenColumns,
		name, user.ID, claims.String("jti"), now.AddDate(0, 0, days), now))
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, map[string]any{"secretKey": secretKey, "token": token})
}

func (h *Handler) revokeToken(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}

	id := js.Number(r.PathValue("id"))
	if id == 0 || math.IsNaN(id) {
		httpx.Response(w, http.StatusUnauthorized, "Please choose a valid token.")
		return
	}
	// Prisma rejects ids that aren't 32-bit integers, and the Next.js route
	// failed the same way when the token wasn't the user's.
	if id != math.Trunc(id) || id > math.MaxInt32 || id < math.MinInt32 {
		httpx.ServerError(w, r, errors.New("token id is not a 32-bit integer"))
		return
	}

	token, err := scanAccessToken(h.Pool.QueryRow(r.Context(), `
		UPDATE "AccessToken" SET revoked = true, "updatedAt" = $3
		WHERE id = $1 AND "userId" = $2 RETURNING `+accessTokenColumns,
		int(id), user.ID, h.Now().UTC().Truncate(time.Millisecond)))
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, token)
}
