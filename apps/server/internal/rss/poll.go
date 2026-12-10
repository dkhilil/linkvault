package rss

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// defaultPollingInterval is NEXT_PUBLIC_RSS_POLLING_INTERVAL_MINUTES's
// default.
const defaultPollingInterval = time.Hour

// Run is the background RSS polling: every
// NEXT_PUBLIC_RSS_POLLING_INTERVAL_MINUTES, starting now, every
// subscription's feed is read and its new items added, until ctx is
// cancelled.
func (h *Handler) Run(ctx context.Context) {
	interval := defaultPollingInterval
	if m := h.Config.Public.RSSPollingIntervalMinutes; m != nil && *m > 0 {
		interval = time.Duration(*m * float64(time.Minute))
	}
	slog.Info("starting RSS polling", "interval", interval)
	for {
		subs, err := h.subscriptions(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("could not read the RSS subscriptions", "error", err)
		}
		h.poll(ctx, subs)
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func (h *Handler) subscriptions(ctx context.Context) ([]subscription, error) {
	rows, err := h.Pool.Query(ctx, `SELECT `+subscriptionColumns+` FROM "RssSubscription" s`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (subscription, error) {
		var s subscription
		err := row.Scan(s.dest()...)
		return s, err
	})
}

// poll reads the feeds of subs at once, each within feedTimeout, and adds
// their new items; a feed failing is logged.
func (h *Handler) poll(ctx context.Context, subs []subscription) {
	var wg sync.WaitGroup
	for i := range subs {
		sub := &subs[i]
		wg.Go(func() {
			f, err := h.readFeed(ctx, sub.URL)
			if err == nil {
				err = h.importItems(ctx, sub, f)
			}
			if err != nil {
				slog.Error("could not process an RSS feed", "url", sub.URL, "error", err)
			}
		})
	}
	wg.Wait()
}
