package links

import (
	"context"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/models"
)

// SetCollection is lib/api/setCollection.ts for the RSS subscriptions: the
// collection id (if not 0) when the user may add links to it, else nil; a
// new collection called name; or the user's Unorganized collection.
func SetCollection(ctx context.Context, d *api.Deps, userID int, id float64, name string) (*models.Collection, error) {
	return (&Handler{Deps: d}).setCollection(ctx, userID, id, name)
}
