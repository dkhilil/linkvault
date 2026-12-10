// Package searchindex keeps Link."searchVector" current: at once for the
// links the Go handlers write (Refresh), and in the background for every
// link whose "indexVersion" is behind (Run), so links written elsewhere are
// found too, a little later.
package searchindex

import (
	"context"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
)

// Version is the search index version: links with another "indexVersion"
// are indexed again by Run.
const Version = 2

// Refresh writes the search vector of links now, so they can be found as
// soon as the request that changed them is answered.
func Refresh(ctx context.Context, q api.Querier, linkIDs []int) error {
	if len(linkIDs) == 0 {
		return nil
	}
	_, err := q.Exec(ctx, `UPDATE "Link" SET "searchVector" = link_search_vector(id), "indexVersion" = $2 WHERE id = ANY($1)`,
		linkIDs, Version)
	return err
}
