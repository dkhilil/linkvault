package pageclean

import (
	"context"
	"time"

	"github.com/dkhilil/linkvault/apps/server/internal/adblock"
	"github.com/dkhilil/linkvault/apps/server/internal/browser"
)

// Cleaner clears cookie banners and hides ads with the lists it downloads.
type Cleaner struct {
	Lists *adblock.Loader
}

// Prepare downloads the ad lists the first time they're needed, waiting at
// most until ctx ends. It's called before a link's browser time starts, so
// the download doesn't count against it.
func (c *Cleaner) Prepare(ctx context.Context) { c.Lists.Engine(ctx) }

const (
	// settleLoad and settleIdle bound waiting for a page to finish loading
	// and go quiet, as consent tools show their banner once it has.
	settleLoad = 10 * time.Second
	settleIdle = 5 * time.Second
)

// CookieBanners is ClearCookieBanners once the page has settled, and waits
// for it to settle again after a banner was answered, since some pages
// reload then.
func (c *Cleaner) CookieBanners(ctx context.Context, page *browser.Page) bool {
	page.Settle(ctx, settleLoad, settleIdle)
	cleared := ClearCookieBanners(ctx, page)
	if cleared {
		page.Settle(ctx, settleLoad, settleIdle)
	}
	return cleared
}

// Ads is HideAds with the lists Prepare got; without them (the download
// failed) ads stay.
func (c *Cleaner) Ads(ctx context.Context, page *browser.Page) {
	if e := c.Lists.Current(); e != nil {
		HideAds(ctx, page, e)
	}
}
