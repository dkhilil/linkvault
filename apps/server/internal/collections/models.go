package collections

import (
	"context"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
)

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
