// Package migration serves /api/v1/migration: the signed-in user's data as a
// backup file (GET), and importing bookmarks (POST) from an HTML bookmarks
// file, a LinkVault/Linkwarden backup, or a Wallabag, Omnivore or Pocket
// export.
package migration

import (
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/links"
)

// Settings are the environment variables the route reads.
type Settings struct {
	// MaxLinksPerUser is Number(MAX_LINKS_PER_USER) || 30000.
	MaxLinksPerUser float64
	// ImportLimit is IMPORT_LIMIT as set ("" when not): the largest import
	// in MB, 10 by default.
	ImportLimit string
}

// LoadSettings reads the settings with getenv (os.Getenv outside tests).
func LoadSettings(getenv func(string) string) Settings {
	return Settings{
		MaxLinksPerUser: links.LoadSettings(getenv).MaxLinksPerUser,
		ImportLimit:     getenv("IMPORT_LIMIT"),
	}
}

type Handler struct {
	*api.Deps
	Settings Settings
}

func (h *Handler) Register(mux *http.ServeMux) {
	api.Handle(mux, "/api/v1/migration", api.Methods{"GET": h.export, "POST": h.importFile})
}

// MigrationFormat of packages/types/global.ts, by number.
var formats = map[float64]string{0: "linkwarden", 1: "htmlFile", 2: "wallabag", 3: "omnivore", 4: "pocket"}

// result is what an importer answers.
type result struct {
	status   int
	response string
}

func (h *Handler) importFile(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}

	// The route reads the body itself, with its own limit and messages,
	// rather than through Next's body parser.
	var reader io.Reader = r.Body
	if limit, ok := h.importLimitBytes(); ok {
		reader = http.MaxBytesReader(w, r.Body, limit)
	}
	raw, err := io.ReadAll(reader)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		limit := h.Settings.ImportLimit
		if limit == "" {
			limit = "10"
		}
		httpx.Response(w, http.StatusRequestEntityTooLarge, "Import file exceeds the "+limit+"MB size limit.")
		return
	}
	var request any = object{}
	if err == nil && len(raw) > 0 {
		request, err = parseJSON(decodeUTF8(raw))
	}
	if err != nil {
		httpx.Response(w, http.StatusBadRequest, "Invalid request body provided.")
		return
	}

	format, err := get(request, "format")
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	number, _ := format.(float64)
	name, known := formats[number]
	if _, isNumber := format.(float64); !isNumber || !known {
		// Next.js left the request unanswered.
		httpx.Response(w, http.StatusBadRequest, "Invalid request body provided.")
		return
	}
	data, _ := get(request, "data")

	ctx := r.Context()
	var res result
	switch name {
	case "htmlFile":
		res, err = h.importHTML(ctx, user.ID, data)
	case "linkwarden":
		res, err = h.importLinkwarden(ctx, user.ID, data, nil)
	case "wallabag":
		res, err = h.importWallabag(ctx, user.ID, data)
	case "omnivore":
		res, err = h.importOmnivore(ctx, user.ID, data)
	case "pocket":
		res, err = h.importPocket(ctx, user.ID, data)
	}
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	if res.status == http.StatusOK {
		h.Analytics.Capture(r, user.ID, user.ShareUsageAnalytics, "bookmarks_imported", map[string]any{"format": name})
	}
	httpx.Response(w, res.status, res.response)
}

// importLimitBytes is parseInt(IMPORT_LIMIT, 10) MB, 10 when unset; ok is
// false when there's no limit, as for a limit that isn't a number.
func (h *Handler) importLimitBytes() (int64, bool) {
	mb := 10.0
	if h.Settings.ImportLimit != "" {
		mb = parseInt(h.Settings.ImportLimit)
	}
	bytes := mb * 1024 * 1024
	if math.IsNaN(bytes) || bytes >= 1<<62 {
		return 0, false
	}
	return int64(math.Max(bytes, 0)), true
}

// parseInt is JavaScript's parseInt(s, 10).
func parseInt(s string) float64 {
	s = jsTrim(s)
	sign := 1.0
	if s != "" && (s[0] == '+' || s[0] == '-') {
		if s[0] == '-' {
			sign = -1
		}
		s = s[1:]
	}
	n, digits := 0.0, 0
	for ; digits < len(s) && s[digits] >= '0' && s[digits] <= '9'; digits++ {
		n = n*10 + float64(s[digits]-'0')
	}
	if digits == 0 {
		return math.NaN()
	}
	return sign * n
}

// stop answers an import that failed partway, as the importers' catch did.
func stop(format string, added int, total any, err error) (result, error) {
	slog.Error("Error during "+format+" import", "error", err)
	return result{http.StatusInternalServerError,
		"The import stopped after adding " + numberString(float64(added)) + " of " + jsString(total) + " links."}, nil
}

var (
	success = result{http.StatusOK, "Success."}
	tooMany = result{http.StatusBadRequest, "You have reached the maximum number of links allowed."}
)
