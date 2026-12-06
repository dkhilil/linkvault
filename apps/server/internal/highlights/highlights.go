// Package highlights serves the reader's highlights: /api/v1/highlights and
// /api/v1/links/{id}/highlights.
package highlights

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// postHighlightSchema is PostHighlightSchema of packages/lib/schemaValidation.ts.
var postHighlightSchema = validate.Object(
	validate.Field{Name: "color", Schema: validate.String().Trim().Max(50)},
	validate.Field{Name: "comment", Schema: validate.Nullish(validate.String().Trim().Max(2048))},
	validate.Field{Name: "startOffset", Schema: validate.Number()},
	validate.Field{Name: "endOffset", Schema: validate.Number()},
	validate.Field{Name: "text", Schema: validate.String().Trim().Max(2048)},
	validate.Field{Name: "linkId", Schema: validate.Number()},
)

const columns = `id, color, comment, "linkId", "userId", "startOffset", "endOffset", text, "createdAt", "updatedAt"`

// Highlight is a Highlight row as Prisma returns it.
type Highlight struct {
	ID          int     `json:"id"`
	Color       string  `json:"color"`
	Comment     *string `json:"comment"`
	LinkID      int     `json:"linkId"`
	UserID      int     `json:"userId"`
	StartOffset int     `json:"startOffset"`
	EndOffset   int     `json:"endOffset"`
	Text        string  `json:"text"`
	CreatedAt   js.Time `json:"createdAt"`
	UpdatedAt   js.Time `json:"updatedAt"`
}

func scan(row pgx.Row) (Highlight, error) {
	var h Highlight
	err := row.Scan(&h.ID, &h.Color, &h.Comment, &h.LinkID, &h.UserID, &h.StartOffset, &h.EndOffset, &h.Text, &h.CreatedAt, &h.UpdatedAt)
	return h, err
}

type Handler struct {
	*api.Deps
}

func (h *Handler) Register(mux *http.ServeMux) {
	api.Handle(mux, "/api/v1/highlights", api.Methods{"POST": h.post})
	api.Handle(mux, "/api/v1/highlights/{id}", api.Methods{"DELETE": h.delete})
	api.Handle(mux, "/api/v1/links/{id}/highlights", api.Methods{"GET": h.list})
}

// prismaInt converts a number for an Int column like Prisma: fractions are
// dropped, and anything else outside 32 bits (NaN, infinities) is rejected,
// which the route answered with 500.
func prismaInt(f float64) (int, error) {
	f = math.Trunc(f)
	if !(f >= math.MinInt32 && f <= math.MaxInt32) {
		return 0, errors.New("not a 32-bit integer: " + strconv.FormatFloat(f, 'g', -1, 64))
	}
	return int(f), nil
}

func (h *Handler) post(w http.ResponseWriter, r *http.Request) {
	b, err := httpx.Body(w, r)
	if errors.Is(err, httpx.ErrInvalidJSON) {
		httpx.Response(w, http.StatusBadRequest, "Invalid JSON")
		return
	} else if err != nil {
		httpx.Response(w, http.StatusBadRequest, err.Error())
		return
	}
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	parsed, problem := validate.Parse(postHighlightSchema, b)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	fields := parsed.(map[string]any)
	linkID, err := prismaInt(fields["linkId"].(float64))
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	ctx := r.Context()

	collection, err := api.LinkPermission(ctx, h.Pool, linkID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if collection == nil || !collection.CanUpdate(user.ID) {
		httpx.Response(w, http.StatusBadRequest, "Collection not accessible")
		return
	}

	start, err := prismaInt(fields["startOffset"].(float64))
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	end, err := prismaInt(fields["endOffset"].(float64))
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	now := h.Now().UTC().Truncate(time.Millisecond)
	comment, hasComment := fields["comment"]

	var existing int
	err = h.Pool.QueryRow(ctx, `SELECT id FROM "Highlight"
		WHERE "userId" = $1 AND "linkId" = $2 AND "startOffset" = $3 AND "endOffset" = $4 ORDER BY id LIMIT 1`,
		user.ID, linkID, start, end).Scan(&existing)
	var highlight Highlight
	switch {
	case err == nil:
		// A missing comment leaves the stored one, as Prisma skips undefined.
		highlight, err = scan(h.Pool.QueryRow(ctx, `UPDATE "Highlight"
			SET color = $2, comment = CASE WHEN $3 THEN $4 ELSE comment END, "updatedAt" = $5
			WHERE id = $1 RETURNING `+columns, existing, fields["color"], hasComment, comment, now))
	case errors.Is(err, pgx.ErrNoRows):
		highlight, err = scan(h.Pool.QueryRow(ctx, `INSERT INTO "Highlight"
			("userId", "linkId", "startOffset", "endOffset", color, text, comment, "createdAt", "updatedAt")
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8) RETURNING `+columns,
			user.ID, linkID, start, end, fields["color"], fields["text"], comment, now))
	}
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, highlight)
}

func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	n := js.Number(r.PathValue("id"))
	if n == 0 || math.IsNaN(n) {
		httpx.Response(w, http.StatusUnauthorized, "Please choose a valid highlight.")
		return
	}
	id, err := prismaInt(n)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	// Prisma's delete threw for a highlight that isn't there or isn't the
	// user's, which the route answered with 500.
	var deleted int
	err = h.Pool.QueryRow(r.Context(), `DELETE FROM "Highlight" WHERE id = $1 AND "userId" = $2 RETURNING id`, id, user.ID).Scan(&deleted)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, deleted)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	linkID, err := prismaInt(js.Number(r.PathValue("id")))
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	rows, err := h.Pool.Query(r.Context(), `SELECT `+columns+` FROM "Highlight" WHERE "linkId" = $1 AND "userId" = $2 ORDER BY id`, linkID, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	highlights, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Highlight, error) { return scan(row) })
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if highlights == nil {
		highlights = []Highlight{}
	}
	httpx.Response(w, http.StatusOK, highlights)
}
