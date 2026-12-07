package accounts

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/nextauth"
)

func loadDashboardSections(ctx context.Context, q api.Querier, userID int) ([]dashboardSection, error) {
	rows, err := q.Query(ctx, `
		SELECT id, "userId", "collectionId", type::text, "order", "createdAt", "updatedAt"
		FROM "DashboardSection" WHERE "userId" = $1`, userID)
	if err != nil {
		return nil, err
	}
	sections, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dashboardSection, error) {
		var s dashboardSection
		err := row.Scan(&s.ID, &s.UserID, &s.CollectionID, &s.Type, &s.Order, &s.CreatedAt, &s.UpdatedAt)
		return s, err
	})
	if sections == nil {
		sections = []dashboardSection{}
	}
	return sections, err
}

// accountUser is a user as getUserById and updateUserById return it.
type accountUser struct {
	user
	DashboardSections []dashboardSection `json:"dashboardSections"`
	HasPassword       bool               `json:"hasPassword"`
}

// writeUser answers getUserById.
func (h *Handler) writeUser(w http.ResponseWriter, r *http.Request, id int) {
	u, hasPassword, err := scanUser(h.Pool.QueryRow(r.Context(), `SELECT `+userColumns+` FROM "User" WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Response(w, http.StatusNotFound, "User not found.")
		return
	}
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	sections, err := loadDashboardSections(r.Context(), h.Pool, u.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, accountUser{u, sections, hasPassword})
}

// queryIDOf is Number(req.query.id), false when it is 0 or NaN ("Invalid request.").
func queryIDOf(r *http.Request) (float64, bool) {
	id := js.Number(r.PathValue("id"))
	return id, id == id && id != 0
}

type itemToken struct {
	nextauth.Token
	UserID  int
	IsAdmin bool
}

// itemRequest is what the /api/v1/users/{id} route reads before each method:
// the path's id, the token's user and whether that user is the admin. It
// answers the request itself and reports false when the id is invalid or the
// token isn't.
func (h *Handler) itemRequest(w http.ResponseWriter, r *http.Request) (queryID float64, token itemToken, ok bool) {
	id, valid := queryIDOf(r)
	if !valid {
		httpx.Response(w, http.StatusBadRequest, "Invalid request.")
		return 0, itemToken{}, false
	}
	t, ok := h.Token(w, r)
	if !ok {
		return 0, itemToken{}, false
	}

	var exists bool
	if err := h.Pool.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM "User" WHERE id = $1)`, t.UserID()).Scan(&exists); err != nil {
		httpx.ServerError(w, r, err)
		return 0, itemToken{}, false
	}
	return id, itemToken{Token: t, UserID: t.UserID(), IsAdmin: exists && h.IsAdmin(t.UserID())}, true
}

func (h *Handler) getUser(w http.ResponseWriter, r *http.Request) {
	id, t, ok := h.itemRequest(w, r)
	if !ok {
		return
	}
	if float64(t.UserID) != id && !t.IsAdmin {
		httpx.Response(w, http.StatusUnauthorized, "Permission denied.")
		return
	}
	// Even the admin gets their own account here, as from the Next.js route.
	h.writeUser(w, r, t.UserID)
}
