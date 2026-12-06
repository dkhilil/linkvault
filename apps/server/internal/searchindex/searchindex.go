// Package searchindex keeps Link."searchVector" current for the links the
// Go handlers write. The worker's indexing does the same for every link
// whose "indexVersion" is behind (apps/worker/workers/linkIndexing.ts), so
// links written elsewhere are found too, a little later.
package searchindex

import (
	"context"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
)

// Version is SEARCH_INDEX_VERSION of packages/lib/constants.ts: links with
// another "indexVersion" are indexed again by the worker.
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
