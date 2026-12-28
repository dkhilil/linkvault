package preserve

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dkhilil/linkvault/apps/server/internal/api"
)

// link is a link to preserve: LinkWithCollectionOwnerAndTags, down to what
// archiveHandler reads. Missing formats are "".
type link struct {
	ID, CollectionID int
	// OwnerID owns the link's collection, whose archive settings apply.
	OwnerID                                 int
	URL                                     string
	Image, PDF, Readable, Monolith, Preview string
	Archive                                 archiveSettings
	// HideCookieBannersAndAds is the owner's setting.
	HideCookieBannersAndAds bool
}

// archiveSettings are the formats to keep: those of the link's archival
// tags (isArchivalTag: one with any archiveAs* set) if it has any, each on
// when one of them turns it on, else its collection owner's.
type archiveSettings struct {
	Screenshot, Monolith, PDF, Readable, Wayback bool
}

// fairBatchSQL is getLinkBatchFairly: the users waiting longest since their
// links were last picked ($1 at most, lastPickedAt nulls first, then id)
// take turns, each turn a share of $1 (at least one) of their newest links
// not preserved yet, until $1 are picked; every user taking part gets
// lastPickedAt $3 (and updatedAt, which Prisma's updateMany set). With $2,
// users without a verified email are left out.
const fairBatchSQL = `
WITH users AS (
	SELECT u.id, row_number() OVER (ORDER BY u."lastPickedAt" ASC NULLS FIRST, u.id) AS turn
	FROM "User" u
	WHERE EXISTS (SELECT 1 FROM "Link" l WHERE l."createdById" = u.id AND l.url IS NOT NULL AND l."lastPreserved" IS NULL)
		AND (NOT $2 OR u."emailVerified" IS NOT NULL)
	ORDER BY u."lastPickedAt" ASC NULLS FIRST, u.id
	LIMIT $1
), share AS (
	SELECT GREATEST(1, $1 / NULLIF(count(*), 0)) AS per_user FROM users
), ranked AS (
	SELECT l.id, u.id AS user_id, u.turn,
		row_number() OVER (PARTITION BY u.id ORDER BY l."createdAt" DESC, l.id DESC) AS rank
	FROM users u JOIN "Link" l ON l."createdById" = u.id
	WHERE l.url IS NOT NULL AND l."lastPreserved" IS NULL
), picked AS (
	SELECT r.id, r.user_id, row_number() OVER (ORDER BY (r.rank - 1) / s.per_user, r.turn, r.rank) AS position
	FROM ranked r CROSS JOIN share s
	WHERE r.rank <= $1
	ORDER BY position
	LIMIT $1
), touched AS (
	UPDATE "User" SET "lastPickedAt" = $3, "updatedAt" = $3 WHERE id IN (SELECT id FROM users)
)
SELECT id, user_id FROM picked ORDER BY position`

// pick is getLinkBatchFairly with TakeCount links at most, in the order
// picked.
func (w *Worker) pick(ctx context.Context) ([]*link, error) {
	return pickFairly(ctx, w.Pool, w.Settings.TakeCount, w.Settings.EmailProvider, w.now())
}

func pickFairly(ctx context.Context, q api.Querier, take int, verifiedOnly bool, now time.Time) ([]*link, error) {
	if take <= 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, fairBatchSQL, take, verifiedOnly, now)
	if err != nil {
		return nil, err
	}
	var ids, users []int
	seen := map[int]bool{}
	var id, userID int
	_, err = pgx.ForEachRow(rows, []any{&id, &userID}, func() error {
		ids = append(ids, id)
		if !seen[userID] {
			seen[userID] = true
			users = append(users, userID)
		}
		return nil
	})
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	slog.Info("processing "+plural(len(ids), "link"), "userIds", users)
	return loadLinks(ctx, q, ids)
}

// loadLinks reads links with their archive settings, in the order of ids;
// links deleted meanwhile are left out.
func loadLinks(ctx context.Context, q api.Querier, ids []int) ([]*link, error) {
	rows, err := q.Query(ctx, `
		SELECT l.id, l."collectionId", c."ownerId", COALESCE(l.url, ''), COALESCE(l.image, ''), COALESCE(l.pdf, ''),
			COALESCE(l.readable, ''), COALESCE(l.monolith, ''), COALESCE(l.preview, ''),
			CASE WHEN t.archival THEN t.screenshot ELSE o."archiveAsScreenshot" END,
			CASE WHEN t.archival THEN t.monolith ELSE o."archiveAsMonolith" END,
			CASE WHEN t.archival THEN t.pdf ELSE o."archiveAsPDF" END,
			CASE WHEN t.archival THEN t.readable ELSE o."archiveAsReadable" END,
			CASE WHEN t.archival THEN t.wayback ELSE o."archiveAsWaybackMachine" END,
			o."hideCookieBannersAndAds"
		FROM "Link" l
		JOIN "Collection" c ON c.id = l."collectionId"
		JOIN "User" o ON o.id = c."ownerId"
		CROSS JOIN LATERAL (
			SELECT count(*) > 0 AS archival,
				COALESCE(bool_or(tag."archiveAsScreenshot"), false) AS screenshot,
				COALESCE(bool_or(tag."archiveAsMonolith"), false) AS monolith,
				COALESCE(bool_or(tag."archiveAsPDF"), false) AS pdf,
				COALESCE(bool_or(tag."archiveAsReadable"), false) AS readable,
				COALESCE(bool_or(tag."archiveAsWaybackMachine"), false) AS wayback
			FROM "_LinkToTag" lt JOIN "Tag" tag ON tag.id = lt."B"
			WHERE lt."A" = l.id AND (tag."archiveAsScreenshot" IS NOT NULL OR tag."archiveAsMonolith" IS NOT NULL
				OR tag."archiveAsPDF" IS NOT NULL OR tag."archiveAsReadable" IS NOT NULL OR tag."archiveAsWaybackMachine" IS NOT NULL)
		) t
		WHERE l.id = ANY($1)
		ORDER BY array_position($1::int[], l.id)`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (*link, error) {
		var l link
		a := &l.Archive
		err := row.Scan(&l.ID, &l.CollectionID, &l.OwnerID, &l.URL, &l.Image, &l.PDF, &l.Readable, &l.Monolith, &l.Preview,
			&a.Screenshot, &a.Monolith, &a.PDF, &a.Readable, &a.Wayback, &l.HideCookieBannersAndAds)
		return &l, err
	})
}
