package migration

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/dkhilil/linkvault/apps/server/internal/api"
	"github.com/dkhilil/linkvault/apps/server/internal/httpx"
	"github.com/dkhilil/linkvault/apps/server/internal/js"
	"github.com/dkhilil/linkvault/apps/server/internal/models"
)

// The backup is the user row as Prisma returned it (without id and
// password), with the user's collections, their RSS subscriptions and links
// (with tags, without the text and the preserved files' paths), the links
// the user pinned, and the user's chats with their messages. Rows are
// listed by id.

type backup struct {
	UUID                    string             `json:"uuid"`
	Name                    *string            `json:"name"`
	Username                *string            `json:"username"`
	Email                   *string            `json:"email"`
	EmailVerified           *js.Time           `json:"emailVerified"`
	UnverifiedNewEmail      *string            `json:"unverifiedNewEmail"`
	Image                   *string            `json:"image"`
	Locale                  string             `json:"locale"`
	CollectionOrder         []int              `json:"collectionOrder"`
	LinksRouteTo            string             `json:"linksRouteTo"`
	Theme                   string             `json:"theme"`
	ReadableFontFamily      *string            `json:"readableFontFamily"`
	ReadableFontSize        *string            `json:"readableFontSize"`
	ReadableLineHeight      *string            `json:"readableLineHeight"`
	ReadableLineWidth       *string            `json:"readableLineWidth"`
	PreventDuplicateLinks   bool               `json:"preventDuplicateLinks"`
	ArchiveAsScreenshot     bool               `json:"archiveAsScreenshot"`
	ArchiveAsMonolith       bool               `json:"archiveAsMonolith"`
	ArchiveAsPDF            bool               `json:"archiveAsPDF"`
	ArchiveAsReadable       bool               `json:"archiveAsReadable"`
	ArchiveAsWaybackMachine bool               `json:"archiveAsWaybackMachine"`
	HideCookieBannersAndAds bool               `json:"hideCookieBannersAndAds"`
	ChatRecall              bool               `json:"chatRecall"`
	LastPickedAt            *js.Time           `json:"lastPickedAt"`
	ShareUsageAnalytics     bool               `json:"shareUsageAnalytics"`
	SessionVersion          int                `json:"sessionVersion"`
	PasswordRetries         int                `json:"passwordRetries"`
	PasswordRetryAt         *js.Time           `json:"passwordRetryAt"`
	CreatedAt               js.Time            `json:"createdAt"`
	UpdatedAt               js.Time            `json:"updatedAt"`
	Collections             []backupCollection `json:"collections"`
	PinnedLinks             []pinnedLink       `json:"pinnedLinks"`
	Chats                   []backupChat       `json:"chats"`
}

type backupCollection struct {
	models.Collection
	RSSSubscriptions []rssSubscription `json:"rssSubscriptions"`
	Links            []backupLink      `json:"links"`
}

type rssSubscription struct {
	ID            int      `json:"id"`
	URL           string   `json:"url"`
	Name          string   `json:"name"`
	LastBuildDate *js.Time `json:"lastBuildDate"`
	CollectionID  int      `json:"collectionId"`
	OwnerID       int      `json:"ownerId"`
	CreatedAt     js.Time  `json:"createdAt"`
	UpdatedAt     js.Time  `json:"updatedAt"`
}

// backupLink is a link without textContent, preview, image, readable,
// monolith and pdf, with its tags.
type backupLink struct {
	ID              int          `json:"id"`
	Name            string       `json:"name"`
	Type            string       `json:"type"`
	Description     string       `json:"description"`
	CreatedByID     *int         `json:"createdById"`
	CollectionID    int          `json:"collectionId"`
	CollectionOrder float64      `json:"collectionOrder"`
	Icon            *string      `json:"icon"`
	IconWeight      *string      `json:"iconWeight"`
	Color           *string      `json:"color"`
	URL             *string      `json:"url"`
	ClientSide      bool         `json:"clientSide"`
	MetaDescription *string      `json:"metaDescription"`
	IndexVersion    *int         `json:"indexVersion"`
	LastPreserved   *js.Time     `json:"lastPreserved"`
	ImportDate      *js.Time     `json:"importDate"`
	CreatedAt       js.Time      `json:"createdAt"`
	UpdatedAt       js.Time      `json:"updatedAt"`
	Tags            []models.Tag `json:"tags"`
}

// pinnedLink is every column of a link.
type pinnedLink struct {
	ID              int      `json:"id"`
	Name            string   `json:"name"`
	Type            string   `json:"type"`
	Description     string   `json:"description"`
	CreatedByID     *int     `json:"createdById"`
	CollectionID    int      `json:"collectionId"`
	CollectionOrder float64  `json:"collectionOrder"`
	Icon            *string  `json:"icon"`
	IconWeight      *string  `json:"iconWeight"`
	Color           *string  `json:"color"`
	URL             *string  `json:"url"`
	TextContent     *string  `json:"textContent"`
	Preview         *string  `json:"preview"`
	Image           *string  `json:"image"`
	PDF             *string  `json:"pdf"`
	Readable        *string  `json:"readable"`
	Monolith        *string  `json:"monolith"`
	ClientSide      bool     `json:"clientSide"`
	MetaDescription *string  `json:"metaDescription"`
	IndexVersion    *int     `json:"indexVersion"`
	LastPreserved   *js.Time `json:"lastPreserved"`
	ImportDate      *js.Time `json:"importDate"`
	CreatedAt       js.Time  `json:"createdAt"`
	UpdatedAt       js.Time  `json:"updatedAt"`
}

func (h *Handler) export(w http.ResponseWriter, r *http.Request) {
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	data, err := exportData(r.Context(), h.Pool, user.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Deleted since it signed in; Next.js left the request unanswered.
		httpx.Response(w, http.StatusNotFound, "User not found.")
		return
	}
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	w.Header().Set("Content-Disposition", "attachment; filename=backup.json")
	httpx.WriteJSON(w, http.StatusOK, data)
}

func exportData(ctx context.Context, q api.Querier, userID int) (*backup, error) {
	var b backup
	err := q.QueryRow(ctx, `SELECT uuid::text, name, username, email, "emailVerified", "unverifiedNewEmail", image, locale,
		"collectionOrder", "linksRouteTo"::text, theme::text, "readableFontFamily", "readableFontSize", "readableLineHeight",
		"readableLineWidth", "preventDuplicateLinks", "archiveAsScreenshot", "archiveAsMonolith", "archiveAsPDF",
		"archiveAsReadable", "archiveAsWaybackMachine", "hideCookieBannersAndAds", "chatRecall", "lastPickedAt",
		"shareUsageAnalytics", "sessionVersion", "passwordRetries", "passwordRetryAt", "createdAt", "updatedAt"
		FROM "User" WHERE id = $1`, userID).Scan(&b.UUID, &b.Name, &b.Username, &b.Email, &b.EmailVerified,
		&b.UnverifiedNewEmail, &b.Image, &b.Locale, &b.CollectionOrder, &b.LinksRouteTo, &b.Theme, &b.ReadableFontFamily,
		&b.ReadableFontSize, &b.ReadableLineHeight, &b.ReadableLineWidth, &b.PreventDuplicateLinks, &b.ArchiveAsScreenshot,
		&b.ArchiveAsMonolith, &b.ArchiveAsPDF, &b.ArchiveAsReadable, &b.ArchiveAsWaybackMachine, &b.HideCookieBannersAndAds,
		&b.ChatRecall, &b.LastPickedAt,
		&b.ShareUsageAnalytics, &b.SessionVersion, &b.PasswordRetries, &b.PasswordRetryAt, &b.CreatedAt, &b.UpdatedAt)
	if err != nil {
		return nil, err
	}

	rows, err := q.Query(ctx, `SELECT `+models.CollectionColumns+` FROM "Collection" c WHERE c."ownerId" = $1 ORDER BY c.id`, userID)
	if err != nil {
		return nil, err
	}
	b.Collections, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (backupCollection, error) {
		c := backupCollection{RSSSubscriptions: []rssSubscription{}, Links: []backupLink{}}
		err := row.Scan(c.Dest()...)
		return c, err
	})
	if err != nil {
		return nil, err
	}
	ids := make([]int, len(b.Collections))
	index := make(map[int]*backupCollection, len(b.Collections))
	for i := range b.Collections {
		ids[i] = b.Collections[i].ID
		index[ids[i]] = &b.Collections[i]
	}

	rows, err = q.Query(ctx, `SELECT id, url, name, "lastBuildDate", "collectionId", "ownerId", "createdAt", "updatedAt"
		FROM "RssSubscription" WHERE "collectionId" = ANY($1) ORDER BY id`, ids)
	if err != nil {
		return nil, err
	}
	subscriptions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (rssSubscription, error) {
		var s rssSubscription
		err := row.Scan(&s.ID, &s.URL, &s.Name, &s.LastBuildDate, &s.CollectionID, &s.OwnerID, &s.CreatedAt, &s.UpdatedAt)
		return s, err
	})
	if err != nil {
		return nil, err
	}
	for _, s := range subscriptions {
		c := index[s.CollectionID]
		c.RSSSubscriptions = append(c.RSSSubscriptions, s)
	}

	rows, err = q.Query(ctx, `SELECT id, name, type, description, "createdById", "collectionId", "collectionOrder", icon,
		"iconWeight", color, url, "clientSide", "metaDescription", "indexVersion", "lastPreserved", "importDate",
		"createdAt", "updatedAt"
		FROM "Link" WHERE "collectionId" = ANY($1) ORDER BY id`, ids)
	if err != nil {
		return nil, err
	}
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (backupLink, error) {
		l := backupLink{Tags: []models.Tag{}}
		err := row.Scan(&l.ID, &l.Name, &l.Type, &l.Description, &l.CreatedByID, &l.CollectionID, &l.CollectionOrder,
			&l.Icon, &l.IconWeight, &l.Color, &l.URL, &l.ClientSide, &l.MetaDescription, &l.IndexVersion, &l.LastPreserved,
			&l.ImportDate, &l.CreatedAt, &l.UpdatedAt)
		return l, err
	})
	if err != nil {
		return nil, err
	}
	linkIDs := make([]int, len(links))
	linkIndex := make(map[int]int, len(links))
	for i, l := range links {
		linkIDs[i] = l.ID
		linkIndex[l.ID] = i
	}
	rows, err = q.Query(ctx, `SELECT lt."A", `+models.TagColumns+`
		FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B" WHERE lt."A" = ANY($1) ORDER BY t.id`, linkIDs)
	if err != nil {
		return nil, err
	}
	type linkTag struct {
		linkID int
		tag    models.Tag
	}
	tags, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (linkTag, error) {
		var lt linkTag
		err := row.Scan(append([]any{&lt.linkID}, lt.tag.Dest()...)...)
		return lt, err
	})
	if err != nil {
		return nil, err
	}
	for _, lt := range tags {
		l := &links[linkIndex[lt.linkID]]
		l.Tags = append(l.Tags, lt.tag)
	}
	for _, l := range links {
		c := index[l.CollectionID]
		c.Links = append(c.Links, l)
	}

	rows, err = q.Query(ctx, `SELECT l.id, l.name, l.type, l.description, l."createdById", l."collectionId",
		l."collectionOrder", l.icon, l."iconWeight", l.color, l.url, l."textContent", l.preview, l.image, l.pdf,
		l.readable, l.monolith, l."clientSide", l."metaDescription", l."indexVersion", l."lastPreserved",
		l."importDate", l."createdAt", l."updatedAt"
		FROM "Link" l JOIN "_PinnedLinks" p ON p."A" = l.id WHERE p."B" = $1 ORDER BY l.id`, userID)
	if err != nil {
		return nil, err
	}
	b.PinnedLinks, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (pinnedLink, error) {
		var l pinnedLink
		err := row.Scan(&l.ID, &l.Name, &l.Type, &l.Description, &l.CreatedByID, &l.CollectionID, &l.CollectionOrder,
			&l.Icon, &l.IconWeight, &l.Color, &l.URL, &l.TextContent, &l.Preview, &l.Image, &l.PDF, &l.Readable,
			&l.Monolith, &l.ClientSide, &l.MetaDescription, &l.IndexVersion, &l.LastPreserved, &l.ImportDate,
			&l.CreatedAt, &l.UpdatedAt)
		return l, err
	})
	if err != nil {
		return nil, err
	}
	if b.PinnedLinks == nil {
		b.PinnedLinks = []pinnedLink{}
	}
	if b.Chats, err = exportChats(ctx, q, userID); err != nil {
		return nil, err
	}
	if b.Collections == nil {
		b.Collections = []backupCollection{}
	}
	if b.CollectionOrder == nil {
		b.CollectionOrder = []int{}
	}
	return &b, nil
}
