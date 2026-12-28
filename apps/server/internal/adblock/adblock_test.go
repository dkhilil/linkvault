package adblock

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/dkhilil/linkvault/apps/server/internal/safefetch"
)

const testList = `[Adblock Plus 2.0]
! A comment
||ads.example.net^
||tracker.example.org^$third-party
/banner/*/img^
|https://cdn.example.com/ad.js|
@@||ads.example.net/allowed/
||bad.example.net^$important
@@||bad.example.net^
||scripts.example.net^$script
||frames.example.net^$subdocument,domain=news.example.com|~sport.news.example.com
/\/pop-[0-9]+\.js/
/(?<=x)lookbehind/
||cancelled.example.net^
||cancelled.example.net^$badfilter
||popup.example.net^$popup
||case.example.net/Ad$match-case
||rewrite.example.net^$removeparam=utm
promo.example.net
@@||allowed.example.com^$document
@@||nogeneric.example.com^$generichide
@@||nohide.example.com^$elemhide
##.ad-banner
##.ad-banner > div
###sponsored
##[id^="div-gpt-ad"]
##.ad, .advert
example.com##.site-promo
~shop.example.com##.everywhere-but-shop
google.*##.google-ad
example.com#@#.ad-banner
#@#.never-hide
##.never-hide
##.text:has-text(Sponsored)
example.com#?#.procedural
example.com##+js(nowebrtc)
!#if env_firefox
##.firefox-only
!#else
##.not-firefox
!#endif
!#if !cap_html_filtering
##.html-fallback
!#endif
`

var engine = New(testList)

func TestIsAd(t *testing.T) {
	page := engine.Page("https://news.example.com/story")
	cases := []struct {
		url  string
		typ  ResourceType
		want bool
	}{
		{"https://ads.example.net/a.js", Script, true},
		{"https://sub.ads.example.net/a.png", Image, true},
		{"https://notads.example.net/a.png", Image, false},
		{"https://ads.example.net/allowed/x.png", Image, false},
		{"https://bad.example.net/x.png", Image, true},
		{"https://tracker.example.org/t.gif", Image, true},
		{"https://cdn.example.com/ad.js", Script, true},
		{"https://cdn.example.com/ad.js?v=1", Script, false},
		{"https://img.example.org/banner/top/img/x.gif", Image, true},
		{"https://img.example.org/banner/top/img.gif", Image, false},
		{"https://img.example.org/banner/top/imgs/x.gif", Image, false},
		{"https://scripts.example.net/x.js", Script, true},
		{"https://scripts.example.net/x.png", Image, false},
		{"https://frames.example.net/f.html", Subdocument, true},
		{"https://frames.example.net/f.js", Script, false},
		{"https://cdn.example.org/pop-123.js", Script, true},
		{"https://cdn.example.org/xlookbehind", Script, false},
		{"https://cancelled.example.net/x.js", Script, false},
		{"https://popup.example.net/x.js", Script, false},
		{"https://case.example.net/Ad", Image, true},
		{"https://case.example.net/ad", Image, false},
		{"https://rewrite.example.net/x.js", Script, false},
		{"https://promo.example.net/x.png", Image, true},
		{"https://www.promo.example.net/x.png", Image, true},
	}
	for _, c := range cases {
		if got := page.IsAd(c.url, c.typ); got != c.want {
			t.Errorf("IsAd(%s) = %v, want %v", c.url, got, c.want)
		}
	}

	// $domain picks the pages, ~ leaves some out; $third-party leaves out
	// a site's own requests.
	if engine.Page("https://sport.news.example.com/").IsAd("https://frames.example.net/f.html", Subdocument) {
		t.Error("a ~domain page got its frame taken as an ad")
	}
	if engine.Page("https://other.example/").IsAd("https://frames.example.net/f.html", Subdocument) {
		t.Error("a frame was taken as an ad on a page its filter isn't for")
	}
	if engine.Page("https://www.tracker.example.org/").IsAd("https://tracker.example.org/t.gif", Image) {
		t.Error("a site's own request was taken as a third-party one")
	}
}

func TestPagesTheListsLeaveAlone(t *testing.T) {
	for _, u := range []string{"https://ads.example.net/", "https://allowed.example.com/page", "not a url"} {
		p := engine.Page(u)
		if !p.Allowed() {
			t.Errorf("%s isn't left alone", u)
		}
		if p.IsAd("https://ads.example.net/a.js", Script) || len(p.HideSelectors([]string{"ad-banner"}, nil)) > 0 {
			t.Errorf("%s got ads hidden", u)
		}
	}
}

func TestHideSelectors(t *testing.T) {
	sorted := func(s []string) []string { slices.Sort(s); return s }

	classes := []string{"ad-banner", "plain", "everywhere-but-shop", "not-firefox", "firefox-only", "html-fallback"}
	got := sorted(engine.Page("https://www.other.org/").HideSelectors(classes, []string{"sponsored"}))
	want := sorted([]string{".ad-banner", ".ad-banner > div", "#sponsored", `[id^="div-gpt-ad"]`, ".ad, .advert",
		".everywhere-but-shop", ".not-firefox", ".html-fallback"})
	if !slices.Equal(got, want) {
		t.Errorf("generic selectors = %q, want %q", got, want)
	}

	// Without the class or id a keyed selector needs, it's left out.
	if s := engine.Page("https://www.other.org/").HideSelectors(nil, nil); slices.Contains(s, ".ad-banner") || slices.Contains(s, "#sponsored") {
		t.Errorf("keyed selectors used without their key: %q", s)
	}

	s := engine.Page("https://www.example.com/").HideSelectors([]string{"ad-banner"}, nil)
	if !slices.Contains(s, ".site-promo") {
		t.Errorf("site selector missing on a subdomain: %q", s)
	}
	if slices.Contains(s, ".ad-banner") {
		t.Errorf("selector unhidden for the site still used: %q", s)
	}
	if !slices.Contains(s, ".ad-banner > div") {
		t.Errorf("a different selector got unhidden: %q", s)
	}
	if slices.Contains(engine.Page("https://shop.example.com/").HideSelectors(classes, nil), ".everywhere-but-shop") {
		t.Error("~domain selector used on its site")
	}
	if !slices.Contains(engine.Page("https://www.google.co.uk/").HideSelectors(nil, nil), ".google-ad") {
		t.Error("entity selector missing")
	}
	if slices.Contains(engine.Page("https://www.notgoogle.co.uk/").HideSelectors([]string{"google-ad"}, nil), ".google-ad") {
		t.Error("entity selector used on another name")
	}
	for _, p := range []string{"https://a.org/", "https://www.example.com/"} {
		for _, sel := range engine.Page(p).HideSelectors([]string{"never-hide", "text"}, nil) {
			switch sel {
			case ".never-hide", ".text:has-text(Sponsored)", ".procedural", "+js(nowebrtc)", ".firefox-only":
				t.Errorf("%s: unexpected selector %q", p, sel)
			}
		}
	}

	if s := engine.Page("https://nogeneric.example.com/").HideSelectors([]string{"ad-banner"}, nil); !slices.Equal(s, []string{".site-promo"}) {
		t.Errorf("$generichide page got %q, want only its site's selector", s)
	}
	if s := engine.Page("https://nohide.example.com/").HideSelectors([]string{"ad-banner"}, nil); len(s) != 0 {
		t.Errorf("$elemhide page got selectors: %q", s)
	}
}

func TestGlob(t *testing.T) {
	cases := []struct {
		pattern, s  string
		whole, want bool
	}{
		{"ads^", "ads/x", false, true},
		{"ads^", "ads", true, true},
		{"ads^", "adsx", false, false},
		{"a*c", "abbbc", true, true},
		{"a*c", "abbbcd", true, false},
		{"a*c^", "abc/x", false, true},
		{"a*c^", "abc.x", false, false},
		{"a*c^", "acxc/", false, true},
		{"^ad^", "/ad?", false, true},
	}
	for _, c := range cases {
		if got := glob(c.pattern, c.s, c.whole); got != c.want {
			t.Errorf("glob(%q, %q, %v) = %v", c.pattern, c.s, c.whole, got)
		}
	}
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.now = c.now.Add(d); c.mu.Unlock() }

func TestLoaderRetriesAndRefreshes(t *testing.T) {
	var mu sync.Mutex
	status, list, requests := http.StatusInternalServerError, "##.first", 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests++
		w.WriteHeader(status)
		fmt.Fprintln(w, list)
	}))
	defer srv.Close()
	c := &clock{now: time.Unix(0, 0)}
	l := &Loader{Fetch: &safefetch.Client{AllowPrivateNetworkAccess: true}, URLs: []string{srv.URL + "/a", srv.URL + "/b"}, Now: c.Now}
	ctx := context.Background()

	if l.Engine(ctx) != nil {
		t.Fatal("an error page was read as a list")
	}
	mu.Lock()
	status = http.StatusOK
	mu.Unlock()
	if l.Engine(ctx) != nil {
		t.Fatal("the lists were downloaded again right after a failure")
	}
	c.add(retryAfter)
	e := l.Engine(ctx)
	if e == nil || !slices.Contains(e.Page("https://a.org/").HideSelectors([]string{"first"}, nil), ".first") {
		t.Fatal("the lists weren't downloaded once the wait was over")
	}

	// A day later the old lists answer while the new ones download.
	mu.Lock()
	list = "##.second"
	mu.Unlock()
	c.add(refreshAfter)
	if l.Engine(ctx) != e {
		t.Fatal("the old lists weren't used while new ones downloaded")
	}
	deadline := time.Now().Add(10 * time.Second)
	for l.Engine(ctx) == e {
		if time.Now().After(deadline) {
			t.Fatal("the lists weren't refreshed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !slices.Contains(l.Engine(ctx).Page("https://a.org/").HideSelectors([]string{"second"}, nil), ".second") {
		t.Error("the refreshed lists aren't used")
	}
}
