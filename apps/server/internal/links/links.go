// Package links serves /api/v1/links: the legacy link list, creating,
// reading, editing, reordering, deleting links (one or in bulk), and asking
// for their preservation again.
package links

import (
	"context"
	"errors"
	"math"
	"net/http"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// Settings are the environment variables the link routes read.
type Settings struct {
	// DisableDeprecatedRoutes (DISABLE_DEPRECATED_ROUTES=true) turns the
	// legacy link list off in favour of /api/v1/search.
	DisableDeprecatedRoutes bool
	// MaxLinksPerUser is Number(MAX_LINKS_PER_USER) || 30000.
	MaxLinksPerUser float64
}

// LoadSettings reads the settings with getenv (os.Getenv outside tests).
func LoadSettings(getenv func(string) string) Settings {
	limit := js.Number(getenv("MAX_LINKS_PER_USER"))
	if limit == 0 || math.IsNaN(limit) {
		limit = 30000
	}
	return Settings{
		DisableDeprecatedRoutes: getenv("DISABLE_DEPRECATED_ROUTES") == "true",
		MaxLinksPerUser:         limit,
	}
}

type Handler struct {
	*api.Deps
	// Fetch fetches the pages of new links for their titles.
	Fetch    *safefetch.Client
	Settings Settings
}

// Register adds the routes. /api/v1/links/{id}/highlights is served by the
// highlights package.
func (h *Handler) Register(mux *http.ServeMux) {
	api.Handle(mux, "/api/v1/links", api.Methods{"GET": h.list, "POST": h.create, "PUT": h.updateMany, "DELETE": h.deleteMany})
	api.Handle(mux, "/api/v1/links/archive", api.Methods{"DELETE": h.deletePreservations})
	api.Handle(mux, "/api/v1/links/{id}", api.Methods{"GET": h.get, "PUT": h.update, "DELETE": h.delete})
	api.Handle(mux, "/api/v1/links/{id}/order", api.Methods{"PUT": h.order})
	api.Handle(mux, "/api/v1/links/{id}/archive", api.Methods{"PUT": h.preserveAgain})
}

func (h *Handler) now() time.Time { return h.Now().UTC().Truncate(time.Millisecond) }

// body reads the request body like Next.js did before the route ran.
func body(w http.ResponseWriter, r *http.Request) (any, bool) {
	b, err := httpx.Body(w, r)
	if errors.Is(err, httpx.ErrInvalidJSON) {
		httpx.Response(w, http.StatusBadRequest, "Invalid JSON")
		return nil, false
	} else if err != nil {
		httpx.Response(w, http.StatusBadRequest, err.Error())
		return nil, false
	}
	return b, true
}

// errOutOfRange is a number Prisma refused for an Int column (NaN, or beyond
// 32 bits): the Next.js routes failed with a 500.
var errOutOfRange = errors.New("number out of Prisma's Int range")

// prismaID is a number used as an Int filter, as Prisma took it: ok is
// false for a fraction, which matches no row; err for what Prisma refused.
func prismaID(n float64) (id int, ok bool, err error) {
	if !api.PrismaRange(n) {
		return 0, false, errOutOfRange
	}
	if !api.PrismaInt(n) {
		return 0, false, nil
	}
	return int(n), true, nil
}

// pathID is Number(req.query.id).
func pathID(r *http.Request) float64 { return js.Number(r.PathValue("id")) }

// linkAccess is getPermission({userId, linkId}): the collection holding the
// link, nil for a falsy linkId (0, NaN) or no such link.
func linkAccess(ctx context.Context, q api.Querier, linkID float64) (*api.CollectionAccess, error) {
	if linkID == 0 || math.IsNaN(linkID) {
		return nil, nil
	}
	id, ok, err := prismaID(linkID)
	if !ok {
		return nil, err
	}
	return api.LinkPermission(ctx, q, id)
}

// collectionAccess is getPermission({userId, collectionId}): the collection
// when the user owns it or is a member, nil for a falsy collectionId.
func collectionAccess(ctx context.Context, q api.Querier, userID int, collectionID float64) (*api.CollectionAccess, error) {
	if collectionID == 0 || math.IsNaN(collectionID) {
		return nil, nil
	}
	id, ok, err := prismaID(collectionID)
	if !ok {
		return nil, err
	}
	return api.CollectionPermission(ctx, q, userID, id)
}

// isMember is members.some(e => e.userId === userId).
func isMember(c *api.CollectionAccess, userID int) bool {
	return c != nil && c.Member(userID) != nil
}

// truthy is JavaScript's truthiness of a decoded JSON value.
func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	}
	if n, ok := validate.ToFloat(v); ok {
		return n != 0
	}
	return true
}
