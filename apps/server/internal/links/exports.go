package links

import (
	"context"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/models"
)

// What the archives package shares with link creation: an uploaded file
// becomes a link the way a posted one does.

// DefaultCollection is setCollection({userId}): the user's top-level
// Unorganized collection, made when there is none.
func DefaultCollection(ctx context.Context, d *api.Deps, userID int) (*models.Collection, error) {
	return (&Handler{Deps: d}).setCollection(ctx, userID, 0, "")
}

// NextCollectionOrder is nextCollectionOrder of packages/lib/linkOrder.ts:
// the order that puts a new link at the top of its collection.
func NextCollectionOrder(ctx context.Context, q api.Querier, collectionID int) (float64, error) {
	return nextCollectionOrder(ctx, q, collectionID)
}

// Scalars is l as Prisma returned a link without includes: no tags or
// collection.
func Scalars(l models.Link) any { return scalars{Link: l} }
