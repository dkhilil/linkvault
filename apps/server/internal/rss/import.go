package rss

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hankeybannister/linkvault/apps/server/internal/links"
	"github.com/hankeybannister/linkvault/apps/server/internal/searchindex"
)

// collectionOrderStep is COLLECTION_ORDER_STEP of packages/lib/linkOrder.ts.
const collectionOrderStep = 65536

// importItems is rssHandler of packages/lib/rssHandler.ts, which the worker
// still runs on every poll: the feed's items published after the
// subscription's lastBuildDate become links in its collection. Unlike the
// TS code, the new links are indexed for search at once, as every link the
// Go server creates.
func (h *Handler) importItems(ctx context.Context, sub *subscription, f *feed) error {
	// Access was checked when subscribing; the subscriber may have lost it.
	var canAddLinks bool
	err := h.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM "Collection" c WHERE c.id = $1 AND (c."ownerId" = $2 OR EXISTS (
			SELECT 1 FROM "UsersAndCollections" m WHERE m."collectionId" = c.id AND m."userId" = $2 AND m."canCreate")))`,
		sub.CollectionID, sub.OwnerID).Scan(&canAddLinks)
	if err != nil {
		return err
	}
	if !canAddLinks {
		slog.Info("RSS subscriber can no longer add links to the collection; deleting the subscription",
			"userId", sub.OwnerID, "collectionId", sub.CollectionID, "subscription", sub.Name)
		_, err := h.Pool.Exec(ctx, `DELETE FROM "RssSubscription" WHERE id = $1`, sub.ID)
		return err
	}

	// The feed's lastBuildDate as is (a string, maybe not a date at all), or
	// its latest item.
	var lastPublished jsDate
	if f.lastBuildDate.set {
		if !f.lastBuildDate.truthy() {
			return fmt.Errorf("No lastBuildDate or pubDate found in the following RSS feed: %s", sub.URL)
		}
		lastPublished = newDate(f.lastBuildDate)
	} else {
		lastPublished = jsDate{t: time.UnixMilli(0), valid: true}
		for _, it := range f.items {
			if it.pubDate != nil && it.pubDate.valid && it.pubDate.t.After(lastPublished.t) {
				lastPublished = *it.pubDate
			}
		}
	}
	if sub.LastBuildDate != nil && !(lastPublished.valid && sub.LastBuildDate.Before(lastPublished.t)) {
		return nil
	}

	// Without a lastBuildDate, JavaScript compares the dates with null, as 0.
	since := time.UnixMilli(0)
	if sub.LastBuildDate != nil {
		since = sub.LastBuildDate.Time
	}
	var newItems []item
	for _, it := range f.items {
		if it.pubDate != nil && it.pubDate.valid && it.pubDate.t.After(since) {
			newItems = append(newItems, it)
		}
	}

	var linkCount int
	if err := h.Pool.QueryRow(ctx, `SELECT count(*) FROM "Link" WHERE "createdById" = $1`, sub.OwnerID).Scan(&linkCount); err != nil {
		return err
	}
	if h.Settings.MaxLinksPerUser-float64(len(newItems)+linkCount) < 0 {
		slog.Info("RSS subscriber has too many links; skipping the new items", "userId", sub.OwnerID)
		return nil
	}

	type newLink struct {
		position int
		name     string
		url      string
	}
	var accepted []newLink
	// Prisma refused an object for a link's name, failing the whole update
	// after creating the other links.
	var refused error
	for i, it := range newItems {
		if !it.link.truthy() || !it.link.isText || h.Fetch.CheckURL(ctx, it.link.text) != nil {
			continue
		}
		if it.title.set && !it.title.isText {
			refused = errors.New("an item's title is not text")
			continue
		}
		accepted = append(accepted, newLink{position: i, name: it.title.text, url: it.link.text})
	}

	// The links stay when the subscription can't be updated, as in the TS code.
	failure := refused
	if failure == nil && !lastPublished.valid {
		failure = fmt.Errorf("invalid lastBuildDate in %s", sub.URL)
	}
	err = pgx.BeginFunc(ctx, h.Pool, func(tx pgx.Tx) error {
		// One lookup for the whole batch, each item a step above the last.
		base, err := links.NextCollectionOrder(ctx, tx, sub.CollectionID)
		if err != nil {
			return err
		}
		now := h.now()
		ids := make([]int, 0, len(accepted))
		for _, l := range accepted {
			var id int
			err := tx.QueryRow(ctx, `INSERT INTO "Link" (name, url, type, "collectionOrder", "createdById", "collectionId", "createdAt", "updatedAt")
				VALUES ($1, $2, 'url', $3, $4, $5, $6, $6) RETURNING id`,
				l.name, l.url, base+float64(l.position*collectionOrderStep), sub.OwnerID, sub.CollectionID, now).Scan(&id)
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		if err := searchindex.Refresh(ctx, tx, ids); err != nil || failure != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE "RssSubscription" SET "lastBuildDate" = $2, "updatedAt" = $3 WHERE id = $1`,
			sub.ID, lastPublished.t.UTC().Truncate(time.Millisecond), now)
		return err
	})
	if err != nil {
		return err
	}
	return failure
}
