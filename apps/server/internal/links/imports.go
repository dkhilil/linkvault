package links

import (
	"context"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
)

// What the migration package shares with link creation: imported links get
// their tags the way a posted one does.

// ConnectTags connects the tags named names, owned by ownerID, to a link,
// creating the ones that don't exist yet (Prisma's connectOrCreate). A name
// given twice is one tag.
func ConnectTags(ctx context.Context, q api.Querier, now time.Time, linkID, ownerID int, names []string) error {
	return connectTags(ctx, q, now, linkID, ownerID, names)
}
