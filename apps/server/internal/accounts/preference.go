package accounts

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// updateUserPreferenceSchema is UpdateUserPreferenceSchema.
var updateUserPreferenceSchema = validate.Object(
	validate.Field{Name: "theme", Schema: validate.Optional(validate.Enum("dark", "light", "auto"))},
	validate.Field{Name: "readableFontFamily", Schema: validate.Optional(validate.String().Trim().Max(100))},
	validate.Field{Name: "readableFontSize", Schema: validate.Optional(validate.String().Trim().Max(100))},
	validate.Field{Name: "readableLineHeight", Schema: validate.Optional(validate.String().Trim().Max(100))},
	validate.Field{Name: "readableLineWidth", Schema: validate.Optional(validate.String().Trim().Max(100))},
	validate.Field{Name: "shareUsageAnalytics", Schema: validate.Optional(validate.Bool())},
)

// updateSet collects the columns of an UPDATE, Prisma style: a column whose
// value was left out isn't touched.
type updateSet struct {
	columns []string
	args    []any
}

func (s *updateSet) set(column string, value any) {
	s.args = append(s.args, value)
	s.columns = append(s.columns, column+" = $"+strconv.Itoa(len(s.args)))
}

// setPresent sets column to data[key] when the parsed body has the key.
func (s *updateSet) setPresent(data map[string]any, key, column string) {
	if v, ok := data[key]; ok {
		s.set(column, v)
	}
}

// sql is the UPDATE of the user with this id, returning userColumns.
func (s *updateSet) sql(id int, now time.Time) (string, []any) {
	s.set(`"updatedAt"`, now)
	args := append(s.args, id)
	return `UPDATE "User" SET ` + strings.Join(s.columns, ", ") + ` WHERE id = $` + strconv.Itoa(len(args)) +
		` RETURNING ` + userColumns, args
}

func (h *Handler) updatePreference(w http.ResponseWriter, r *http.Request) {
	u, ok := h.User(w, r)
	if !ok {
		return
	}
	id, valid := queryIDOf(r)
	if !valid {
		httpx.Response(w, http.StatusBadRequest, "Invalid request.")
		return
	}
	if float64(u.ID) != id {
		httpx.Response(w, http.StatusUnauthorized, "Permission denied.")
		return
	}
	if h.DemoBlocked(w) {
		return
	}

	body, ok := httpx.ReadBody(w, r)
	if !ok {
		return
	}
	parsed, message := validate.Parse(updateUserPreferenceSchema, body)
	if message != "" {
		httpx.Response(w, http.StatusBadRequest, message)
		return
	}
	data := parsed.(map[string]any)

	var set updateSet
	if theme, ok := data["theme"]; ok {
		set.args = append(set.args, theme)
		set.columns = append(set.columns, `theme = $`+strconv.Itoa(len(set.args))+`::"Theme"`)
	}
	set.setPresent(data, "readableFontFamily", `"readableFontFamily"`)
	set.setPresent(data, "readableFontSize", `"readableFontSize"`)
	set.setPresent(data, "readableLineHeight", `"readableLineHeight"`)
	set.setPresent(data, "readableLineWidth", `"readableLineWidth"`)
	set.setPresent(data, "shareUsageAnalytics", `"shareUsageAnalytics"`)

	query, args := set.sql(u.ID, h.Now().UTC().Truncate(time.Millisecond))
	updated, _, err := scanUser(h.Pool.QueryRow(r.Context(), query, args...))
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
	httpx.Response(w, http.StatusOK, struct {
		user
		DashboardSections []dashboardSection `json:"dashboardSections"`
	}{updated, sections})
}
