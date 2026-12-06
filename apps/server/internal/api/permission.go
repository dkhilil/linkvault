package api

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/js"
)

// Member is a row of UsersAndCollections: a user a collection is shared with.
type Member struct {
	UserID       int     `json:"userId"`
	CollectionID int     `json:"collectionId"`
	CanCreate    bool    `json:"canCreate"`
	CanUpdate    bool    `json:"canUpdate"`
	CanDelete    bool    `json:"canDelete"`
	CreatedAt    js.Time `json:"createdAt"`
	UpdatedAt    js.Time `json:"updatedAt"`
}

// CollectionAccess is what getPermission returned: a collection with its
// members, for deciding what a user may do in it.
type CollectionAccess struct {
	ID       int
	OwnerID  int
	IsPublic bool
	ParentID *int
	Members  []Member
}

// Member returns userID's membership, nil when the collection isn't shared
// with them.
func (c *CollectionAccess) Member(userID int) *Member {
	for i := range c.Members {
		if c.Members[i].UserID == userID {
			return &c.Members[i]
		}
	}
	return nil
}

// CanCreate, CanUpdate and CanDelete: the owner may do anything, members
// what their membership allows.
func (c *CollectionAccess) CanCreate(userID int) bool {
	m := c.Member(userID)
	return c.OwnerID == userID || (m != nil && m.CanCreate)
}

func (c *CollectionAccess) CanUpdate(userID int) bool {
	m := c.Member(userID)
	return c.OwnerID == userID || (m != nil && m.CanUpdate)
}

func (c *CollectionAccess) CanDelete(userID int) bool {
	m := c.Member(userID)
	return c.OwnerID == userID || (m != nil && m.CanDelete)
}

// CollectionPermission is getPermission({userId, collectionId}): the
// collection when userID owns it or is a member, nil otherwise.
func CollectionPermission(ctx context.Context, q Querier, userID, collectionID int) (*CollectionAccess, error) {
	return loadAccess(ctx, q, `
		SELECT c.id, c."ownerId", c."isPublic", c."parentId" FROM "Collection" c
		WHERE c.id = $1 AND (c."ownerId" = $2 OR EXISTS (
			SELECT 1 FROM "UsersAndCollections" m WHERE m."collectionId" = c.id AND m."userId" = $2))`,
		collectionID, userID)
}

// LinkPermission is getPermission({linkId}): the collection holding the
// link, whoever asks, nil when there is no such link. Callers check the user.
func LinkPermission(ctx context.Context, q Querier, linkID int) (*CollectionAccess, error) {
	return loadAccess(ctx, q, `
		SELECT c.id, c."ownerId", c."isPublic", c."parentId" FROM "Collection" c
		JOIN "Link" l ON l."collectionId" = c.id WHERE l.id = $1`,
		linkID)
}

func loadAccess(ctx context.Context, q Querier, sql string, args ...any) (*CollectionAccess, error) {
	var c CollectionAccess
	err := q.QueryRow(ctx, sql, args...).Scan(&c.ID, &c.OwnerID, &c.IsPublic, &c.ParentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	rows, err := q.Query(ctx, `
		SELECT "userId", "collectionId", "canCreate", "canUpdate", "canDelete", "createdAt", "updatedAt"
		FROM "UsersAndCollections" WHERE "collectionId" = $1`, c.ID)
	if err != nil {
		return nil, err
	}
	c.Members, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Member, error) {
		var m Member
		err := row.Scan(&m.UserID, &m.CollectionID, &m.CanCreate, &m.CanUpdate, &m.CanDelete, &m.CreatedAt, &m.UpdatedAt)
		return m, err
	})
	return &c, err
}

// CollectionIDs are the collections a user can reach.
type CollectionIDs struct {
	Owned      []int // owned by the user
	Member     []int // shared with the user
	Accessible []int // either, each once
}

// AccessibleCollectionIDs is getAccessibleCollectionIds. Link queries
// should filter on "collectionId" = ANY(Accessible), which uses the
// Link.collectionId index.
func AccessibleCollectionIDs(ctx context.Context, q Querier, userID int) (CollectionIDs, error) {
	var ids CollectionIDs
	rows, err := q.Query(ctx, `
		SELECT id, true FROM "Collection" WHERE "ownerId" = $1
		UNION ALL
		SELECT "collectionId", false FROM "UsersAndCollections" WHERE "userId" = $1`, userID)
	if err != nil {
		return ids, err
	}
	defer rows.Close()

	seen := map[int]bool{}
	for rows.Next() {
		var id int
		var owned bool
		if err := rows.Scan(&id, &owned); err != nil {
			return ids, err
		}
		if owned {
			ids.Owned = append(ids.Owned, id)
		} else {
			ids.Member = append(ids.Member, id)
		}
		if !seen[id] {
			seen[id] = true
			ids.Accessible = append(ids.Accessible, id)
		}
	}
	// Never nil, so "= ANY($1)" gets an empty array rather than NULL.
	ids.Owned, ids.Member, ids.Accessible = orEmpty(ids.Owned), orEmpty(ids.Member), orEmpty(ids.Accessible)
	return ids, rows.Err()
}

func orEmpty(ids []int) []int {
	if ids == nil {
		return []int{}
	}
	return ids
}
