// Package models holds the rows the API returns as Prisma did: every scalar
// column, with the relations the Next.js controllers included.
package models

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
)

// Collection is every column of a Collection row.
type Collection struct {
	ID          int     `json:"id"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Icon        *string `json:"icon"`
	IconWeight  *string `json:"iconWeight"`
	Color       string  `json:"color"`
	ParentID    *int    `json:"parentId"`
	IsPublic    bool    `json:"isPublic"`
	OwnerID     int     `json:"ownerId"`
	CreatedByID *int    `json:"createdById"`
	CreatedAt   js.Time `json:"createdAt"`
	UpdatedAt   js.Time `json:"updatedAt"`
}

// CollectionColumns selects a Collection aliased c, in the order of Dest.
const CollectionColumns = `c.id, c.name, c.description, c.icon, c."iconWeight", c.color, c."parentId",
	c."isPublic", c."ownerId", c."createdById", c."createdAt", c."updatedAt"`

// Dest is the scan destination for CollectionColumns.
func (c *Collection) Dest() []any {
	return []any{&c.ID, &c.Name, &c.Description, &c.Icon, &c.IconWeight, &c.Color, &c.ParentID,
		&c.IsPublic, &c.OwnerID, &c.CreatedByID, &c.CreatedAt, &c.UpdatedAt}
}

// Tag is every column of a Tag row.
type Tag struct {
	ID                      int     `json:"id"`
	Name                    string  `json:"name"`
	OwnerID                 int     `json:"ownerId"`
	ArchiveAsScreenshot     *bool   `json:"archiveAsScreenshot"`
	ArchiveAsMonolith       *bool   `json:"archiveAsMonolith"`
	ArchiveAsPDF            *bool   `json:"archiveAsPDF"`
	ArchiveAsReadable       *bool   `json:"archiveAsReadable"`
	ArchiveAsWaybackMachine *bool   `json:"archiveAsWaybackMachine"`
	CreatedAt               js.Time `json:"createdAt"`
	UpdatedAt               js.Time `json:"updatedAt"`
}

// TagColumns selects a Tag aliased t, in the order of Dest.
const TagColumns = `t.id, t.name, t."ownerId", t."archiveAsScreenshot", t."archiveAsMonolith", t."archiveAsPDF",
	t."archiveAsReadable", t."archiveAsWaybackMachine", t."createdAt", t."updatedAt"`

// Dest is the scan destination for TagColumns.
func (t *Tag) Dest() []any {
	return []any{&t.ID, &t.Name, &t.OwnerID, &t.ArchiveAsScreenshot, &t.ArchiveAsMonolith, &t.ArchiveAsPDF,
		&t.ArchiveAsReadable, &t.ArchiveAsWaybackMachine, &t.CreatedAt, &t.UpdatedAt}
}

// PinnedBy is a user who pinned a link; the controllers only ever selected
// the signed-in user.
type PinnedBy struct {
	ID int `json:"id"`
}

// Link is a Link row with its tags and collection, as the controllers
// included them. TextContent is left out where the controller omitted it;
// PinnedBy where it wasn't included.
type Link struct {
	ID              int         `json:"id"`
	Name            string      `json:"name"`
	Type            string      `json:"type"`
	Description     string      `json:"description"`
	CreatedByID     *int        `json:"createdById"`
	CollectionID    int         `json:"collectionId"`
	CollectionOrder float64     `json:"collectionOrder"`
	Icon            *string     `json:"icon"`
	IconWeight      *string     `json:"iconWeight"`
	Color           *string     `json:"color"`
	URL             *string     `json:"url"`
	TextContent     **string    `json:"textContent,omitempty"`
	Preview         *string     `json:"preview"`
	Image           *string     `json:"image"`
	PDF             *string     `json:"pdf"`
	Readable        *string     `json:"readable"`
	Monolith        *string     `json:"monolith"`
	ClientSide      bool        `json:"clientSide"`
	MetaDescription *string     `json:"metaDescription"`
	IndexVersion    *int        `json:"indexVersion"`
	LastPreserved   *js.Time    `json:"lastPreserved"`
	ImportDate      *js.Time    `json:"importDate"`
	CreatedAt       js.Time     `json:"createdAt"`
	UpdatedAt       js.Time     `json:"updatedAt"`
	Tags            []Tag       `json:"tags"`
	Collection      Collection  `json:"collection"`
	PinnedBy        *[]PinnedBy `json:"pinnedBy,omitempty"`
}

// LinkQuery describes a findMany on links with tags and collection included.
type LinkQuery struct {
	Where    string // condition on the link "l" and its collection "c", may use $1...
	Args     []any
	OrderBy  string
	Limit    int // 0 for no limit
	WithText bool
	PinnedBy int // include pinnedBy filtered to this user; 0 leaves it out
}

// LoadLinks runs lq: the links in order, each with its tags (by id) and
// collection.
func LoadLinks(ctx context.Context, q api.Querier, lq LinkQuery) ([]Link, error) {
	sql := `SELECT l.id, l.name, l.type, l.description, l."createdById", l."collectionId", l."collectionOrder",
		l.icon, l."iconWeight", l.color, l.url, l."textContent", l.preview, l.image, l.pdf, l.readable, l.monolith,
		l."clientSide", l."metaDescription", l."indexVersion", l."lastPreserved", l."importDate", l."createdAt", l."updatedAt",
		` + CollectionColumns + `
		FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId"
		WHERE ` + lq.Where
	if lq.OrderBy != "" {
		sql += " ORDER BY " + lq.OrderBy
	}
	args := lq.Args
	if lq.Limit > 0 {
		args = append(append([]any(nil), args...), lq.Limit)
		sql += " LIMIT $" + strconv.Itoa(len(args))
	}
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Link, error) {
		var l Link
		var text *string
		dest := append([]any{&l.ID, &l.Name, &l.Type, &l.Description, &l.CreatedByID, &l.CollectionID, &l.CollectionOrder,
			&l.Icon, &l.IconWeight, &l.Color, &l.URL, &text, &l.Preview, &l.Image, &l.PDF, &l.Readable, &l.Monolith,
			&l.ClientSide, &l.MetaDescription, &l.IndexVersion, &l.LastPreserved, &l.ImportDate, &l.CreatedAt, &l.UpdatedAt},
			l.Collection.Dest()...)
		err := row.Scan(dest...)
		if lq.WithText {
			l.TextContent = &text
		}
		l.Tags = []Tag{}
		if lq.PinnedBy != 0 {
			l.PinnedBy = &[]PinnedBy{}
		}
		return l, err
	})
	if err != nil || len(links) == 0 {
		return links, err
	}

	ids := make([]int, len(links))
	index := make(map[int]int, len(links))
	for i, l := range links {
		ids[i] = l.ID
		index[l.ID] = i
	}

	rows, err = q.Query(ctx, `SELECT lt."A", `+TagColumns+`
		FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B" WHERE lt."A" = ANY($1) ORDER BY t.id`, ids)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var linkID int
		var t Tag
		if err := rows.Scan(append([]any{&linkID}, t.Dest()...)...); err != nil {
			rows.Close()
			return nil, err
		}
		l := &links[index[linkID]]
		l.Tags = append(l.Tags, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if lq.PinnedBy != 0 {
		rows, err = q.Query(ctx, `SELECT "A" FROM "_PinnedLinks" WHERE "A" = ANY($1) AND "B" = $2`, ids, lq.PinnedBy)
		if err != nil {
			return nil, err
		}
		pinned, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			return nil, err
		}
		for _, id := range pinned {
			l := &links[index[id]]
			*l.PinnedBy = append(*l.PinnedBy, PinnedBy{ID: lq.PinnedBy})
		}
	}
	return links, nil
}
