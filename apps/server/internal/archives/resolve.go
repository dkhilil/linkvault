package archives

import (
	"context"
	"errors"
	"math"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
)

// archive is a preserved file a user may read.
type archive struct {
	FilePath     string
	CollectionID int
	LinkID       float64
	Format       float64
	IsPreview    bool
}

// resolveAccessibleArchive (lib/api/archives/resolveAccessibleArchive.ts)
// finds the file of a link's format, or its preview, in a collection the
// user owns, is a member of, or that is public; userID 0 is nobody. It
// answers 401 with the reason when there is none; err is a failed query.
func resolveAccessibleArchive(ctx context.Context, q api.Querier, linkID, format float64, isPreview bool, userID int) (a *archive, message string, err error) {
	suffix := suffix(format)
	if linkID == 0 || math.IsNaN(linkID) || suffix == "" {
		return nil, "Invalid parameters.", nil
	}
	id, err := prismaID(linkID)
	if err != nil {
		return nil, "", err
	}
	if userID == 0 {
		userID = -1
	}

	var collectionID int
	err = q.QueryRow(ctx, `
		SELECT c.id FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId"
		WHERE l.id = $1 AND (c."ownerId" = $2 OR c."isPublic" OR EXISTS (
			SELECT 1 FROM "UsersAndCollections" m WHERE m."collectionId" = c.id AND m."userId" = $2))`,
		id, userID).Scan(&collectionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "You don't have access to this collection.", nil
	}
	if err != nil {
		return nil, "", err
	}

	// The path keeps the id as given, fraction and all, as `${linkId}` did.
	collection := strconv.Itoa(collectionID)
	filePath := "archives/" + collection + "/" + jsString(linkID) + suffix
	if isPreview {
		filePath = "archives/preview/" + collection + "/" + jsString(linkID) + ".jpeg"
	}
	return &archive{FilePath: filePath, CollectionID: collectionID, LinkID: linkID, Format: format, IsPreview: isPreview}, "", nil
}
