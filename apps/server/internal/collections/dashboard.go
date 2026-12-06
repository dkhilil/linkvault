package collections

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/models"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// Sort values of LinkRequestQuery.sort.
const (
	sortDateOldestFirst = 1
	sortNameAZ          = 2
	sortNameZA          = 3
)

const pinnedByUser = `EXISTS (SELECT 1 FROM "_PinnedLinks" p WHERE p."A" = l.id AND p."B" = $2)`

// dashboardV1 is getDashboardData: up to 10 pinned and 10 recent links,
// newest first.
func (h *Handler) dashboardV1(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	ctx := r.Context()

	order := "l.id DESC"
	switch api.QueryNumber(r, "sort") {
	case sortDateOldestFirst:
		order = "l.id ASC"
	case sortNameAZ:
		order = "l.name ASC"
	case sortNameZA:
		order = "l.name DESC"
	}

	ids, err := api.AccessibleCollectionIDs(ctx, h.Pool, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	query := models.LinkQuery{Args: []any{ids.Accessible, user.ID}, OrderBy: order, Limit: 10, WithText: true, PinnedBy: user.ID}
	pinnedQuery := query
	pinnedQuery.Where = `l."collectionId" = ANY($1) AND ` + pinnedByUser
	pinned, err := models.LoadLinks(ctx, h.Pool, pinnedQuery)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	query.Where, query.Args = `l."collectionId" = ANY($1)`, []any{ids.Accessible}
	recent, err := models.LoadLinks(ctx, h.Pool, query)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, newestFirst(recent, pinned))
}

// newestFirst merges link lists, each link once, newest (highest id) first.
func newestFirst(lists ...[]models.Link) []models.Link {
	merged := []models.Link{}
	seen := map[int]bool{}
	for _, list := range lists {
		for _, l := range list {
			if !seen[l.ID] {
				seen[l.ID] = true
				merged = append(merged, l)
			}
		}
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].ID > merged[j].ID })
	return merged
}

type dashboardData struct {
	Links               []models.Link          `json:"links"`
	CollectionLinks     *map[int][]models.Link `json:"collectionLinks,omitempty"`
	NumberOfPinnedLinks int                    `json:"numberOfPinnedLinks"`
	NumberOfTags        int                    `json:"numberOfTags"`
}

type dashboardResponse struct {
	Data       dashboardData `json:"data"`
	Message    string        `json:"message"`
	StatusCode *int          `json:"statusCode,omitempty"`
	Success    bool          `json:"success"`
}

func (h *Handler) dashboardV2(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	data, err := dashboardV2Data(r.Context(), h.Pool, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, dashboardResponse{Data: data, Message: "Dashboard data fetched successfully.", Success: true})
}

// dashboardV2Data is getDashboardDataV2: the links of the sections the user
// put on the dashboard (16 each, newest first, without text content) and
// the pinned link and tag counts.
func dashboardV2Data(ctx context.Context, q api.Querier, userID int) (dashboardData, error) {
	var data dashboardData
	ids, err := api.AccessibleCollectionIDs(ctx, q, userID)
	if err != nil {
		return data, err
	}

	rows, err := q.Query(ctx, `SELECT type::text, "collectionId" FROM "DashboardSection" WHERE "userId" = $1`, userID)
	if err != nil {
		return data, err
	}
	var viewPinned, viewRecent bool
	var collectionIDs []int
	for rows.Next() {
		var typ string
		var collectionID *int
		if err := rows.Scan(&typ, &collectionID); err != nil {
			rows.Close()
			return data, err
		}
		switch typ {
		case "PINNED_LINKS":
			viewPinned = true
		case "RECENT_LINKS":
			viewRecent = true
		case "COLLECTION":
			if collectionID != nil {
				collectionIDs = append(collectionIDs, *collectionID)
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return data, err
	}

	err = q.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM "Link" l WHERE l."collectionId" = ANY($1) AND `+pinnedByUser+`),
			(SELECT count(*) FROM "Tag" t WHERE t."ownerId" = $2 OR EXISTS (
				SELECT 1 FROM "_LinkToTag" lt JOIN "Link" l ON l.id = lt."A"
				WHERE lt."B" = t.id AND l."collectionId" = ANY($3)))`,
		ids.Accessible, userID, ids.Member,
	).Scan(&data.NumberOfPinnedLinks, &data.NumberOfTags)
	if err != nil {
		return data, err
	}

	data.Links = []models.Link{}
	if !viewPinned && !viewRecent && len(collectionIDs) == 0 {
		return data, nil
	}

	query := models.LinkQuery{OrderBy: "l.id DESC", Limit: 16, PinnedBy: userID}
	var pinned, recent []models.Link
	if viewPinned {
		query.Where, query.Args = `l."collectionId" = ANY($1) AND `+pinnedByUser, []any{ids.Accessible, userID}
		if pinned, err = models.LoadLinks(ctx, q, query); err != nil {
			return data, err
		}
	}
	if viewRecent {
		query.Where, query.Args = `l."collectionId" = ANY($1)`, []any{ids.Accessible}
		if recent, err = models.LoadLinks(ctx, q, query); err != nil {
			return data, err
		}
	}
	collectionLinks := map[int][]models.Link{}
	data.CollectionLinks = &collectionLinks
	for _, id := range collectionIDs {
		links := []models.Link{}
		if slices.Contains(ids.Accessible, id) {
			query.Where, query.Args = `l."collectionId" = $1`, []any{id}
			if links, err = models.LoadLinks(ctx, q, query); err != nil {
				return data, err
			}
		}
		collectionLinks[id] = links
	}
	data.Links = newestFirst(recent, pinned)
	return data, nil
}

var updateDashboardLayoutSchema = validate.Array(validate.Object(
	validate.Field{Name: "type", Schema: validate.Enum("STATS", "RECENT_LINKS", "PINNED_LINKS", "COLLECTION")},
	validate.Field{Name: "collectionId", Schema: validate.Optional(validate.Number())},
	validate.Field{Name: "enabled", Schema: validate.Bool()},
	validate.Field{Name: "order", Schema: validate.Optional(validate.Number())},
))

// errInvalidSection is a value Prisma refused (an id or order that isn't a
// 32-bit integer, a missing order), which Next.js answered with a 500.
var errInvalidSection = errors.New("dashboard section with an invalid collectionId or order")

// updateLayout is updateDashboardLayout: replaces the user's sections with
// the enabled ones, dropping sections of collections the user can't reach,
// and answers with the new dashboard.
func (h *Handler) updateLayout(w http.ResponseWriter, r *http.Request) {
	body, err := httpx.Body(w, r)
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
	parsed, problem := validate.Parse(updateDashboardLayoutSchema, body)
	if problem != "" {
		// The controller's response, a bare string here, is the whole body.
		httpx.WriteJSON(w, http.StatusBadRequest, problem)
		return
	}
	ctx := r.Context()

	sections := parsed.([]any)
	var requested []int
	for _, s := range sections {
		if id, ok := s.(map[string]any)["collectionId"].(float64); ok {
			if !api.PrismaRange(id) {
				httpx.ServerError(w, r, errInvalidSection)
				return
			}
			// A fraction matches no collection, so its section is dropped.
			if api.PrismaInt(id) {
				requested = append(requested, int(id))
			}
		}
	}
	var reachable []int
	if len(requested) > 0 {
		rows, err := h.Pool.Query(ctx, `
			SELECT c.id FROM "Collection" c WHERE c.id = ANY($1) AND (c."ownerId" = $2 OR EXISTS (
				SELECT 1 FROM "UsersAndCollections" m WHERE m."collectionId" = c.id AND m."userId" = $2))`,
			requested, user.ID)
		if err == nil {
			reachable, err = pgx.CollectRows(rows, pgx.RowTo[int])
		}
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
	}

	type row struct {
		typ          string
		collectionID *int
		order        int
	}
	var keep []row
	for _, s := range sections {
		fields := s.(map[string]any)
		var collectionID *int
		if id, _ := fields["collectionId"].(float64); id != 0 {
			if !api.PrismaInt(id) || !slices.Contains(reachable, int(id)) {
				continue
			}
			n := int(id)
			collectionID = &n
		}
		if !fields["enabled"].(bool) {
			continue
		}
		// Prisma drops the fraction of an order.
		order, ok := fields["order"].(float64)
		if !ok || !api.PrismaRange(order) {
			httpx.ServerError(w, r, errInvalidSection)
			return
		}
		keep = append(keep, row{fields["type"].(string), collectionID, int(order)})
	}

	err = pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM "DashboardSection" WHERE "userId" = $1`, user.ID); err != nil {
			return err
		}
		now := h.Now().UTC().Truncate(time.Millisecond)
		for _, s := range keep {
			_, err := tx.Exec(ctx, `
				INSERT INTO "DashboardSection" ("userId", "collectionId", type, "order", "createdAt", "updatedAt")
				VALUES ($1, $2, $3::"DashboardSectionType", $4, $5, $5)`, user.ID, s.collectionID, s.typ, s.order, now)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}

	data, err := dashboardV2Data(ctx, h.Pool, user.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	// Unlike GET, the controller answered with the whole result, statusCode
	// included.
	status := http.StatusOK
	httpx.WriteJSON(w, http.StatusOK, dashboardResponse{Data: data, Message: "Dashboard data fetched successfully.", StatusCode: &status, Success: true})
}
