// Package rss serves RSS: the user's feed subscriptions (/api/v1/rss), whose
// items become links, and the feed of a public collection
// (/public/collections/{id}/rss, also under /api/v1).
package rss

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/links"
	"github.com/hankeybannister/linkvault/apps/server/internal/models"
	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// Settings are the environment variables the RSS routes read.
type Settings struct {
	// SubscriptionLimit is Number(RSS_SUBSCRIPTION_LIMIT_PER_USER) || 20.
	SubscriptionLimit float64
	// MaxLinksPerUser is Number(MAX_LINKS_PER_USER) || 30000.
	MaxLinksPerUser float64
}

// LoadSettings reads the settings with getenv (os.Getenv outside tests).
func LoadSettings(getenv func(string) string) Settings {
	return Settings{
		SubscriptionLimit: numberOr(getenv("RSS_SUBSCRIPTION_LIMIT_PER_USER"), 20),
		MaxLinksPerUser:   numberOr(getenv("MAX_LINKS_PER_USER"), 30000),
	}
}

// numberOr is Number(s) || fallback.
func numberOr(s string, fallback float64) float64 {
	if n := js.Number(s); n != 0 && !math.IsNaN(n) {
		return n
	}
	return fallback
}

const (
	// feedTimeout bounds reading a feed, as the worker's polling does.
	feedTimeout = 30 * time.Second
	// maxFeedBytes bounds the feed held in memory.
	maxFeedBytes = 20 << 20
)

type Handler struct {
	*api.Deps
	// Fetch reads the feeds and checks the items' links.
	Fetch    *safefetch.Client
	Settings Settings
}

func (h *Handler) Register(mux *http.ServeMux) {
	api.Handle(mux, "/api/v1/rss", api.Methods{"GET": h.list, "POST": h.create})
	api.Handle(mux, "/api/v1/rss/{id}", api.Methods{"DELETE": h.delete})
	// Feed readers know the address without /api/v1, which Next.js rewrote.
	api.Handle(mux, "/api/v1/public/collections/{id}/rss", api.Methods{"GET": h.collectionFeed})
	api.Handle(mux, "/public/collections/{id}/rss", api.Methods{"GET": h.collectionFeed})
}

func (h *Handler) now() time.Time { return h.Now().UTC().Truncate(time.Millisecond) }

// subscription is every column of an RssSubscription row.
type subscription struct {
	ID            int      `json:"id"`
	URL           string   `json:"url"`
	Name          string   `json:"name"`
	LastBuildDate *js.Time `json:"lastBuildDate"`
	CollectionID  int      `json:"collectionId"`
	OwnerID       int      `json:"ownerId"`
	CreatedAt     js.Time  `json:"createdAt"`
	UpdatedAt     js.Time  `json:"updatedAt"`
}

const subscriptionColumns = `s.id, s.url, s.name, s."lastBuildDate", s."collectionId", s."ownerId", s."createdAt", s."updatedAt"`

func (s *subscription) dest() []any {
	return []any{&s.ID, &s.URL, &s.Name, &s.LastBuildDate, &s.CollectionID, &s.OwnerID, &s.CreatedAt, &s.UpdatedAt}
}

type collectionName struct {
	Name string `json:"name"`
}

// listed is a subscription with its collection's name.
type listed struct {
	subscription
	Collection collectionName `json:"collection"`
}

// list is GET /api/v1/rss: the user's subscriptions, in the order the
// database keeps them, as Prisma's findMany without orderBy.
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	rows, err := h.Pool.Query(r.Context(), `SELECT `+subscriptionColumns+`, c.name FROM "RssSubscription" s
		JOIN "Collection" c ON c.id = s."collectionId" WHERE s."ownerId" = $1`, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	subscriptions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (listed, error) {
		var l listed
		err := row.Scan(append(l.dest(), &l.Collection.Name)...)
		return l, err
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if subscriptions == nil {
		subscriptions = []listed{}
	}
	httpx.Response(w, http.StatusOK, subscriptions)
}

// postSubscriptionSchema is PostRssSubscriptionSchema.
var postSubscriptionSchema = validate.Object(
	validate.Field{Name: "name", Schema: validate.String().Max(50)},
	validate.Field{Name: "url", Schema: validate.URLThen(validate.String(), validate.String().Max(2048))},
	validate.Field{Name: "collectionId", Schema: validate.Optional(validate.Number())},
	validate.Field{Name: "collectionName", Schema: validate.Optional(validate.String().Max(50))},
)

// notAFeed answers a URL that doesn't give a feed. The Next.js route
// subscribed first and then failed with a 500, leaving a subscription the
// worker could never read.
const notAFeed = "Could not read an RSS or Atom feed at this URL."

// create is POST /api/v1/rss: subscribe to a feed, whose current items are
// added at once.
func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	b, ok := httpx.ReadBody(w, r)
	if !ok {
		return
	}
	user, ok := h.User(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	parsed, problem := validate.Parse(postSubscriptionSchema, b)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	body := parsed.(map[string]any)
	name, feedURL := body["name"].(string), body["url"].(string)
	collectionID, _ := body["collectionId"].(float64)
	newCollectionName, _ := body["collectionName"].(string)
	ctx := r.Context()

	var count int
	if err := h.Pool.QueryRow(ctx, `SELECT count(*) FROM "RssSubscription" WHERE "ownerId" = $1`, user.ID).Scan(&count); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if float64(count) >= h.Settings.SubscriptionLimit {
		httpx.Response(w, http.StatusForbidden, "You have reached the limit of "+strconv.FormatFloat(h.Settings.SubscriptionLimit, 'f', -1, 64)+" RSS subscriptions.")
		return
	}

	if err := h.Fetch.CheckURL(ctx, feedURL); err != nil {
		httpx.Response(w, http.StatusBadRequest, err.Error())
		return
	}

	// An existing collection is checked first, as in the TS code; a new one
	// is only made once the feed has been read.
	var collection *models.Collection
	if collectionID != 0 {
		c, err := links.SetCollection(ctx, h.Deps, user.ID, collectionID, newCollectionName)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		if c == nil {
			httpx.Response(w, http.StatusForbidden, "You do not have permission to add a link to this collection")
			return
		}
		collection = c
	}

	var exists bool
	err := h.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM "RssSubscription" WHERE name = $1 AND "ownerId" = $2)`, name, user.ID).Scan(&exists)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if exists {
		httpx.Response(w, http.StatusBadRequest, "RSS Subscription with that name already exists")
		return
	}

	f, err := h.readFeed(ctx, feedURL)
	if err != nil {
		var unsafe *safefetch.UnsafeURLError
		if errors.As(err, &unsafe) {
			httpx.Response(w, http.StatusBadRequest, unsafe.Message)
			return
		}
		slog.Info("RSS feed could not be read", "url", feedURL, "error", err)
		httpx.Response(w, http.StatusBadRequest, notAFeed)
		return
	}

	if collection == nil {
		collection, err = links.SetCollection(ctx, h.Deps, user.ID, 0, newCollectionName)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
	}

	var sub subscription
	now := h.now()
	err = h.Pool.QueryRow(ctx, `INSERT INTO "RssSubscription" AS s (name, url, "ownerId", "collectionId", "createdAt", "updatedAt")
		VALUES ($1, $2, $3, $4, $5, $5) RETURNING `+subscriptionColumns, name, feedURL, user.ID, collection.ID, now).Scan(sub.dest()...)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	// The response is the subscription as created; failing to add the items
	// doesn't fail the request (the worker tries again on its next poll).
	imported := sub
	if err := h.importItems(ctx, &imported, f); err != nil {
		slog.Error("could not add the RSS feed's items", "url", sub.URL, "error", err)
	}
	httpx.Response(w, http.StatusOK, sub)
}

// readFeed fetches and parses a feed. Like fetch's text(), the body is read
// as UTF-8 whatever its declared encoding.
func (h *Handler) readFeed(ctx context.Context, feedURL string) (*feed, error) {
	ctx, cancel := context.WithTimeout(ctx, feedTimeout)
	defer cancel()
	resp, err := h.Fetch.Get(ctx, feedURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxFeedBytes {
		return nil, errors.New("the feed is too large")
	}
	text := string(body)
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "\uFFFD")
	}
	return parseFeed(text)
}

// delete is DELETE /api/v1/rss/{id}.
func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	id := js.Number(r.PathValue("id"))
	if !api.PrismaRange(id) {
		// Prisma refused NaN and numbers beyond 32 bits for the id.
		httpx.ServerError(w, r, fmt.Errorf("invalid RSS subscription id %q", r.PathValue("id")))
		return
	}
	ctx := r.Context()
	var ownerID int
	err := pgx.ErrNoRows
	// A fraction matches no row.
	if api.PrismaInt(id) {
		err = h.Pool.QueryRow(ctx, `SELECT "ownerId" FROM "RssSubscription" WHERE id = $1`, int(id)).Scan(&ownerID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Response(w, http.StatusNotFound, "RSS subscription not found.")
		return
	}
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if ownerID != user.ID {
		httpx.Response(w, http.StatusForbidden, "Permission denied.")
		return
	}
	if _, err := h.Pool.Exec(ctx, `DELETE FROM "RssSubscription" WHERE id = $1`, int(id)); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, "RSS subscription deleted.")
}
