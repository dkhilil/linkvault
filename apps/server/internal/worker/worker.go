// Package worker serves the administrator's view of the background worker:
// /api/v1/worker (how many links wait for preservation and indexing) and
// /api/v1/worker/preservation (deleting preserved files so the worker
// preserves the links again).
package worker

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/searchindex"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

type Handler struct{ *api.Deps }

func (h *Handler) Register(mux *http.ServeMux) {
	api.Handle(mux, "/api/v1/worker", api.Methods{"GET": h.stats})
	api.Handle(mux, "/api/v1/worker/preservation", api.Methods{"DELETE": h.deletePreservations})
}

func (h *Handler) now() time.Time { return h.Now().UTC().Truncate(time.Millisecond) }

// admin is the signed-in user when it is the instance's administrator.
func (h *Handler) admin(w http.ResponseWriter, r *http.Request) (*api.User, bool) {
	user, ok := h.User(w, r)
	if !ok {
		return nil, false
	}
	if !h.IsAdmin(user.ID) {
		httpx.Response(w, http.StatusForbidden, "Forbidden.")
		return nil, false
	}
	return user, true
}

type linkStats struct {
	Pending int `json:"pending"`
	Done    int `json:"done"`
	Failed  int `json:"failed"`
}

type searchStats struct {
	Pending int `json:"pending"`
	Done    int `json:"done"`
}

type workerStats struct {
	Link   linkStats   `json:"link"`
	Search searchStats `json:"search"`
}

// stats is GET /api/v1/worker (getWorkerStats). Prisma's `not` doesn't
// match NULL, hence the plain <> below.
func (h *Handler) stats(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.admin(w, r); !ok {
		return
	}
	s, err := countStats(r.Context(), h.Pool)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, struct {
		Data    workerStats `json:"data"`
		Success bool        `json:"success"`
		Message string      `json:"message"`
	}{s, true, "Worker stats fetched successfully."})
}

func countStats(ctx context.Context, q api.Querier) (workerStats, error) {
	var s workerStats
	err := q.QueryRow(ctx, `SELECT
			count(*) FILTER (WHERE url IS NOT NULL AND "lastPreserved" IS NULL),
			count(*) FILTER (WHERE "lastPreserved" IS NOT NULL
				AND (image <> 'unavailable' OR pdf <> 'unavailable' OR readable <> 'unavailable' OR monolith <> 'unavailable')),
			count(*) FILTER (WHERE url IS NOT NULL AND "lastPreserved" IS NOT NULL
				AND image = 'unavailable' AND pdf = 'unavailable' AND readable = 'unavailable' AND monolith = 'unavailable'),
			count(*) FILTER (WHERE "indexVersion" <> $1 OR "indexVersion" IS NULL),
			count(*) FILTER (WHERE "indexVersion" = $1)
		FROM "Link"`, searchindex.Version).
		Scan(&s.Link.Pending, &s.Link.Done, &s.Link.Failed, &s.Search.Pending, &s.Search.Done)
	return s, err
}

// deletePreservationsSchema is DeletePreservationsSchema.
var deletePreservationsSchema = validate.Object(
	validate.Field{Name: "action", Schema: validate.Enum("allAndRePreserve", "allBroken")},
)

// deletePreservations is DELETE /api/v1/worker/preservation, for the links in
// the administrator's own collections: "allAndRePreserve" deletes every
// preserved file and queues the links again; "allBroken" queues again the
// formats that failed but are wanted.
func (h *Handler) deletePreservations(w http.ResponseWriter, r *http.Request) {
	b, ok := httpx.ReadBody(w, r)
	if !ok {
		return
	}
	user, ok := h.admin(w, r)
	if !ok || h.DemoBlocked(w) {
		return
	}
	parsed, problem := validate.Parse(deletePreservationsSchema, b)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}

	var err error
	if parsed.(map[string]any)["action"] == "allAndRePreserve" {
		err = h.preserveAllAgain(r.Context(), user.ID)
	} else {
		err = h.preserveBrokenAgain(r.Context(), user.ID)
	}
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, "Success.")
}

func (h *Handler) preserveAllAgain(ctx context.Context, ownerID int) error {
	type link struct{ id, collectionID int }
	rows, err := h.Pool.Query(ctx, `SELECT l.id, l."collectionId" FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId"
		WHERE c."ownerId" = $1 AND l.type = 'url' AND l.url IS NOT NULL ORDER BY l.id`, ownerID)
	if err != nil {
		return err
	}
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (link, error) {
		var l link
		err := row.Scan(&l.id, &l.collectionID)
		return l, err
	})
	if err != nil {
		return err
	}
	for _, l := range links {
		if err := storage.RemoveLinkFiles(ctx, h.Storage, l.id, l.collectionID); err != nil {
			return err
		}
		_, err := h.Pool.Exec(ctx, `UPDATE "Link" SET image = NULL, pdf = NULL, readable = NULL, monolith = NULL, preview = NULL,
			"lastPreserved" = NULL, "indexVersion" = NULL, "updatedAt" = $2 WHERE id = $1`, l.id, h.now())
		if err != nil {
			return err
		}
	}
	return nil
}

// brokenLink is a link with a format that couldn't be preserved, and the
// formats wanted for it: those of its archival tags (tags with any archiveAs*
// setting, see isArchivalTag) if it has some, else its creator's.
type brokenLink struct {
	id                             int
	image, pdf, readable, monolith *string
	screenshot, monolithWanted     bool
	pdfWanted, readableWanted      bool
}

func (h *Handler) preserveBrokenAgain(ctx context.Context, ownerID int) error {
	rows, err := h.Pool.Query(ctx, `SELECT l.id, l.image, l.pdf, l.readable, l.monolith,
			CASE WHEN tags.archival THEN tags.screenshot ELSE COALESCE(u."archiveAsScreenshot", false) END,
			CASE WHEN tags.archival THEN tags.monolith ELSE COALESCE(u."archiveAsMonolith", false) END,
			CASE WHEN tags.archival THEN tags.pdf ELSE COALESCE(u."archiveAsPDF", false) END,
			CASE WHEN tags.archival THEN tags.readable ELSE COALESCE(u."archiveAsReadable", false) END
		FROM "Link" l
		JOIN "Collection" c ON c.id = l."collectionId"
		LEFT JOIN "User" u ON u.id = l."createdById"
		CROSS JOIN LATERAL (
			SELECT COALESCE(bool_or(t."archiveAsScreenshot" IS NOT NULL OR t."archiveAsMonolith" IS NOT NULL OR t."archiveAsPDF" IS NOT NULL
					OR t."archiveAsReadable" IS NOT NULL OR t."archiveAsWaybackMachine" IS NOT NULL), false) AS archival,
				COALESCE(bool_or(t."archiveAsScreenshot"), false) AS screenshot,
				COALESCE(bool_or(t."archiveAsMonolith"), false) AS monolith,
				COALESCE(bool_or(t."archiveAsPDF"), false) AS pdf,
				COALESCE(bool_or(t."archiveAsReadable"), false) AS readable
			FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B" WHERE lt."A" = l.id
		) tags
		WHERE l.type = 'url' AND l.url IS NOT NULL AND c."ownerId" = $1
			AND (l.image = 'unavailable' OR l.pdf = 'unavailable' OR l.readable = 'unavailable'
				OR l.monolith = 'unavailable' OR l.preview = 'unavailable')
		ORDER BY l.id`, ownerID)
	if err != nil {
		return err
	}
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (brokenLink, error) {
		var l brokenLink
		err := row.Scan(&l.id, &l.image, &l.pdf, &l.readable, &l.monolith,
			&l.screenshot, &l.monolithWanted, &l.pdfWanted, &l.readableWanted)
		return l, err
	})
	if err != nil {
		return err
	}

	for _, l := range links {
		image, imageAgain := retry(l.image, l.screenshot)
		pdf, pdfAgain := retry(l.pdf, l.pdfWanted)
		readable, readableAgain := retry(l.readable, l.readableWanted)
		monolith, monolithAgain := retry(l.monolith, l.monolithWanted)
		if !imageAgain && !pdfAgain && !readableAgain && !monolithAgain {
			continue
		}
		_, err := h.Pool.Exec(ctx, `UPDATE "Link" SET image = $2, pdf = $3, readable = $4, monolith = $5,
			"lastPreserved" = NULL, "indexVersion" = NULL, "updatedAt" = $6 WHERE id = $1`,
			l.id, image, pdf, readable, monolith, h.now())
		if err != nil {
			return err
		}
	}
	return nil
}

// retry is the format's new value: cleared when it failed and is wanted.
func retry(format *string, wanted bool) (*string, bool) {
	if wanted && format != nil && *format == "unavailable" {
		return nil, true
	}
	return format, false
}
