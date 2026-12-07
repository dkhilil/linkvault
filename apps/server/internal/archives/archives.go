// Package archives serves the preserved files of links and takes uploaded
// ones: /api/v1/archives (a file as a new link), /api/v1/archives/{linkId}
// (read a format, upload one), the signed URLs of the user content domain
// (/api/v1/preserved/token and /view) and avatars (/api/v1/avatar/{id}).
package archives

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/preview"
	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
)

// Settings are the environment variables these routes read.
type Settings struct {
	// MaxFileMB is Number(NEXT_PUBLIC_MAX_FILE_BUFFER || 10), the largest
	// upload in MB.
	MaxFileMB float64
	// MaxLinksPerUser is Number(MAX_LINKS_PER_USER || 30000).
	MaxLinksPerUser float64
	// PreviewMaxMB is Number(PREVIEW_MAX_BUFFER || 10).
	PreviewMaxMB float64
}

// LoadSettings reads the settings with getenv (os.Getenv outside tests).
func LoadSettings(getenv func(string) string) Settings {
	number := func(key, fallback string) float64 {
		if v := getenv(key); v != "" {
			return js.Number(v)
		}
		return js.Number(fallback)
	}
	return Settings{
		MaxFileMB:       number("NEXT_PUBLIC_MAX_FILE_BUFFER", "10"),
		MaxLinksPerUser: number("MAX_LINKS_PER_USER", "30000"),
		PreviewMaxMB:    number("PREVIEW_MAX_BUFFER", "10"),
	}
}

type Handler struct {
	*api.Deps
	// Fetch fetches the pages of uploaded files' URLs for their titles.
	Fetch    *safefetch.Client
	Settings Settings
}

func (h *Handler) Register(mux *http.ServeMux) {
	api.Handle(mux, "/api/v1/archives", api.Methods{"POST": h.uploadLink})
	api.Handle(mux, "/api/v1/archives/{linkId}", api.Methods{"GET": h.get, "POST": h.upload})
	api.Handle(mux, "/api/v1/preserved/token", api.Methods{"GET": h.preservedToken})
	api.Handle(mux, "/api/v1/preserved/view", api.Methods{"GET": h.preservedView})
	api.Handle(mux, "/api/v1/avatar/{id}", api.Methods{"GET": h.avatar})
}

func (h *Handler) now() time.Time { return h.Now().UTC().Truncate(time.Millisecond) }

func (h *Handler) previews() preview.Generator {
	return preview.Generator{DB: h.Pool, Storage: h.Storage, MaxMB: h.Settings.PreviewMaxMB, Now: h.Now}
}

// ArchivedFormat of packages/types/global.ts.
const (
	formatPNG         = 0
	formatJPEG        = 1
	formatPDF         = 2
	formatReadability = 3
	formatMonolith    = 4
)

// suffix is getSuffixFromFormat: the end of a format's file name, "" for
// anything else.
func suffix(format float64) string {
	switch format {
	case formatPNG:
		return ".png"
	case formatJPEG:
		return ".jpeg"
	case formatPDF:
		return ".pdf"
	case formatReadability:
		return "_readability.json"
	case formatMonolith:
		return ".html"
	}
	return ""
}

// queryBool is Boolean(req.query[key]): a repeated parameter is an array,
// which is true.
func queryBool(r *http.Request, key string) bool {
	values := r.URL.Query()[key]
	return len(values) > 1 || (len(values) == 1 && values[0] != "")
}

// jsString is String(n) for the numbers these routes put in paths and
// messages.
func jsString(n float64) string {
	switch {
	case math.IsNaN(n):
		return "NaN"
	case math.IsInf(n, 1):
		return "Infinity"
	case math.IsInf(n, -1):
		return "-Infinity"
	}
	return strconv.FormatFloat(n, 'f', -1, 64)
}

// errIntRange is a number Prisma couldn't fit in an Int column. The Next.js
// routes answered with Prisma's error message, whose gist this keeps.
type errIntRange float64

func (e errIntRange) Error() string {
	return fmt.Sprintf("Unable to fit integer value '%s' into an INT4 (32-bit signed integer).", jsString(math.Trunc(float64(e))))
}

// prismaID is a link or user id as Prisma used it in a filter: fractions
// were cut to their integer part, numbers beyond 32 bits failed the query.
func prismaID(n float64) (int, error) {
	if !api.PrismaRange(n) {
		return 0, errIntRange(n)
	}
	return int(math.Trunc(n)), nil
}

func isIntRange(err error) bool {
	var e errIntRange
	return errors.As(err, &e)
}
