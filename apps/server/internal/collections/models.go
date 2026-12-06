package collections

import (
	"context"
	"math"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
)

// Collection is every column of a Collection row, as Prisma returns it.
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

const collectionColumns = `c.id, c.name, c.description, c.icon, c."iconWeight", c.color, c."parentId",
	c."isPublic", c."ownerId", c."createdById", c."createdAt", c."updatedAt"`

func (c *Collection) dest() []any {
	return []any{&c.ID, &c.Name, &c.Description, &c.Icon, &c.IconWeight, &c.Color, &c.ParentID,
		&c.IsPublic, &c.OwnerID, &c.CreatedByID, &c.CreatedAt, &c.UpdatedAt}
}

type linkCount struct {
	Links int `json:"links"`
}

// MemberUser is the user of a membership, with the image where the
// controller selected it.
type MemberUser struct {
	Username *string  `json:"username"`
	Name     *string  `json:"name"`
	Image    **string `json:"image,omitempty"`
}

type memberWithUser struct {
	api.Member
	User MemberUser `json:"user"`
}

// membersOf loads the memberships of collections with their users, keyed by
// collection id. withImage adds the user's image.
func membersOf(ctx context.Context, q api.Querier, ids []int, withImage bool) (map[int][]memberWithUser, error) {
	rows, err := q.Query(ctx, `
		SELECT m."userId", m."collectionId", m."canCreate", m."canUpdate", m."canDelete", m."createdAt", m."updatedAt",
			u.username, u.name, u.image
		FROM "UsersAndCollections" m JOIN "User" u ON u.id = m."userId"
		WHERE m."collectionId" = ANY($1) ORDER BY m."collectionId", m."userId"`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := map[int][]memberWithUser{}
	for rows.Next() {
		var m memberWithUser
		var image *string
		if err := rows.Scan(&m.UserID, &m.CollectionID, &m.CanCreate, &m.CanUpdate, &m.CanDelete, &m.CreatedAt, &m.UpdatedAt,
			&m.User.Username, &m.User.Name, &image); err != nil {
			return nil, err
		}
		if withImage {
			m.User.Image = &image
		}
		members[m.CollectionID] = append(members[m.CollectionID], m)
	}
	return members, rows.Err()
}

// orEmptyMembers keeps a collection without members as [] in JSON.
func orEmptyMembers(m []memberWithUser) []memberWithUser {
	if m == nil {
		return []memberWithUser{}
	}
	return m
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

const tagColumns = `t.id, t.name, t."ownerId", t."archiveAsScreenshot", t."archiveAsMonolith", t."archiveAsPDF",
	t."archiveAsReadable", t."archiveAsWaybackMachine", t."createdAt", t."updatedAt"`

func (t *Tag) dest() []any {
	return []any{&t.ID, &t.Name, &t.OwnerID, &t.ArchiveAsScreenshot, &t.ArchiveAsMonolith, &t.ArchiveAsPDF,
		&t.ArchiveAsReadable, &t.ArchiveAsWaybackMachine, &t.CreatedAt, &t.UpdatedAt}
}

type pinnedBy struct {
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
	PinnedBy        *[]pinnedBy `json:"pinnedBy,omitempty"`
}

// linkQuery describes a findMany on links with tags and collection included.
type linkQuery struct {
	where    string // condition on the link "l", may use $1...
	args     []any
	orderBy  string
	limit    int // 0 for no limit
	withText bool
	pinnedBy int // include pinnedBy filtered to this user; 0 leaves it out
}

func loadLinks(ctx context.Context, q api.Querier, lq linkQuery) ([]Link, error) {
	sql := `SELECT l.id, l.name, l.type, l.description, l."createdById", l."collectionId", l."collectionOrder",
		l.icon, l."iconWeight", l.color, l.url, l."textContent", l.preview, l.image, l.pdf, l.readable, l.monolith,
		l."clientSide", l."metaDescription", l."indexVersion", l."lastPreserved", l."importDate", l."createdAt", l."updatedAt",
		` + collectionColumns + `
		FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId"
		WHERE ` + lq.where
	if lq.orderBy != "" {
		sql += " ORDER BY " + lq.orderBy
	}
	args := lq.args
	if lq.limit > 0 {
		args = append(append([]any(nil), args...), lq.limit)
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
			l.Collection.dest()...)
		err := row.Scan(dest...)
		if lq.withText {
			l.TextContent = &text
		}
		l.Tags = []Tag{}
		if lq.pinnedBy != 0 {
			l.PinnedBy = &[]pinnedBy{}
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

	rows, err = q.Query(ctx, `SELECT lt."A", `+tagColumns+`
		FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B" WHERE lt."A" = ANY($1) ORDER BY t.id`, ids)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var linkID int
		var t Tag
		if err := rows.Scan(append([]any{&linkID}, t.dest()...)...); err != nil {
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

	if lq.pinnedBy != 0 {
		rows, err = q.Query(ctx, `SELECT "A" FROM "_PinnedLinks" WHERE "A" = ANY($1) AND "B" = $2`, ids, lq.pinnedBy)
		if err != nil {
			return nil, err
		}
		pinned, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			return nil, err
		}
		for _, id := range pinned {
			l := &links[index[id]]
			*l.PinnedBy = append(*l.PinnedBy, pinnedBy{ID: lq.pinnedBy})
		}
	}
	return links, nil
}

// queryNumber is Number(req.query[key]): NaN when the parameter is missing
// or repeated (Next.js then hands on undefined or an array).
func queryNumber(r *http.Request, key string) float64 {
	values := r.URL.Query()[key]
	if len(values) != 1 {
		return math.NaN()
	}
	return js.Number(values[0])
}

// queryString is req.query[key] when it is a single string.
func queryString(r *http.Request, key string) (string, bool) {
	values := r.URL.Query()[key]
	if len(values) != 1 {
		return "", false
	}
	return values[0], true
}

// prismaInt reports whether n fits Prisma's Int (a 32-bit integer).
func prismaInt(n float64) bool {
	return n == math.Trunc(n) && prismaRange(n)
}

// prismaRange reports whether Prisma takes n for an Int filter: it rejects
// NaN and numbers beyond 32 bits, so the Next.js routes failed with a 500,
// and lets a fraction through, matching nothing.
func prismaRange(n float64) bool {
	return n >= math.MinInt32 && n <= math.MaxInt32
}
