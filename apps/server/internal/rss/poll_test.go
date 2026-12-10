package rss

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// subscriptionsOf are the subscriptions of the given users.
func (e env) subscriptionsOf(userIDs ...int) []subscription {
	e.T.Helper()
	rows, err := e.Deps.Pool.Query(context.Background(), `SELECT `+subscriptionColumns+` FROM "RssSubscription" s WHERE s."ownerId" = ANY($1) ORDER BY s.id`, userIDs)
	if err != nil {
		e.T.Fatal(err)
	}
	subs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (subscription, error) {
		var s subscription
		return s, row.Scan(s.dest()...)
	})
	if err != nil {
		e.T.Fatal(err)
	}
	return subs
}

func TestPoll(t *testing.T) {
	e := newEnv(t)
	feeds := feedServer(t)
	owner, viewer := e.User("poll-owner"), e.User("poll-viewer")
	collection := e.collection(owner.ID, "Feeds")
	// The viewer can no longer add links to the collection it subscribed for.
	e.share(viewer.ID, collection, false)
	subscribe := func(userID int, name, path string) int {
		return e.id(`INSERT INTO "RssSubscription" (name, url, "ownerId", "collectionId", "updatedAt") VALUES ($1, $2, $3, $4, now()) RETURNING id`,
			name, feeds.URL+path, userID, collection)
	}
	news := subscribe(owner.ID, "News", "/feed.xml")
	subscribe(owner.ID, "Gone", "/missing.xml")
	viewed := subscribe(viewer.ID, "Viewed", "/feed.xml")

	// A feed that can't be read doesn't keep the others from being polled.
	e.h.poll(t.Context(), e.subscriptionsOf(owner.ID, viewer.ID))
	names := func(userID int) []string {
		var names []string
		for _, l := range e.links(userID) {
			names = append(names, l.url)
		}
		return names
	}
	want := []string{"https://1.1.1.1/first", "https://1.1.1.1/untitled", "https://1.1.1.1/last"}
	if got := names(owner.ID); !slices.Equal(got, want) {
		t.Errorf("links %v, want %v", got, want)
	}
	if date, ok := e.lastBuildDate(news); !ok || date == nil {
		t.Errorf("lastBuildDate %v", date)
	}
	if _, ok := e.lastBuildDate(viewed); ok || len(names(viewer.ID)) != 0 {
		t.Errorf("the viewer's subscription is still there, with links %v", names(viewer.ID))
	}

	// The next poll finds nothing new.
	e.h.poll(t.Context(), e.subscriptionsOf(owner.ID))
	if got := names(owner.ID); len(got) != len(want) {
		t.Errorf("links after the second poll %v", got)
	}
}
