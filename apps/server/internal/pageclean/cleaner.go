package pageclean

import (
	"context"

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

// CookieBanners is ClearCookieBanners.
func (c *Cleaner) CookieBanners(ctx context.Context, page *browser.Page) bool {
	return ClearCookieBanners(ctx, page)
}

// Ads is HideAds with the lists Prepare got; without them (the download
// failed) ads stay.
func (c *Cleaner) Ads(ctx context.Context, page *browser.Page) {
	if e := c.Lists.Current(); e != nil {
		HideAds(ctx, page, e)
	}
}
