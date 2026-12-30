package preserve

import (
	"context"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"golang.org/x/net/html"

	"github.com/dkhilil/linkvault/apps/server/internal/safefetch"
)

// resolver answers DNS lookups without a network: hosts in internal
// resolve to a private address, any other to a public one.
type resolver struct {
	internal map[string]bool
	mu       sync.Mutex
	lookups  map[string]int
}

func (r *resolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lookups == nil {
		r.lookups = map[string]int{}
	}
	r.lookups[host]++
	if r.internal[host] {
		return []netip.Addr{netip.MustParseAddr("10.1.2.3")}, nil
	}
	return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
}

func TestSanitizeForMonolith(t *testing.T) {
	r := &resolver{internal: map[string]bool{"intranet.example.com": true}}
	w := &Worker{Fetch: &safefetch.Client{Resolver: r}}
	sanitize := func(body string) string {
		t.Helper()
		out := w.sanitizeForMonolith(t.Context(), "<!DOCTYPE html><html><head></head><body>"+body+"</body></html>", "https://news.example.com/a/page")
		doc, err := html.Parse(strings.NewReader(out))
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for c := findElement(doc, "body").FirstChild; c != nil; c = c.NextSibling {
			html.Render(&b, c)
		}
		return b.String()
	}

	for in, want := range map[string]string{
		// Resources on internal addresses lose the reference.
		`<img src="http://127.0.0.1/admin.png" alt="x">`:                             `<img alt="x"/>`,
		`<img src="http://intranet.example.com/a.png">`:                              `<img/>`,
		`<script src="//localhost:8080/x.js"></script>`:                              `<script></script>`,
		`<iframe src="http://169.254.169.254/latest/"></iframe>`:                     `<iframe></iframe>`,
		`<video src="http://10.0.0.1/v.mp4" poster="http://10.0.0.1/p.jpg"></video>`: `<video></video>`,
		`<object data="http://[::1]/x"></object>`:                                    `<object></object>`,
		`<link rel="stylesheet" href="http://0x7f.1/a.css">`:                         `<link rel="stylesheet"/>`,
		`<table background="http://192.168.1.1/bg.png"></table>`:                     `<table></table>`,
		`<img src="http:\\127.0.0.1\x.png">`:                                         `<img/>`,
		`<base href="http://127.0.0.1/">`:                                            `<base/>`,
		// Public, relative (on the page's own host) and non-network references stay.
		`<img src="https://cdn.example.com/a.png">`:  `<img src="https://cdn.example.com/a.png"/>`,
		`<img src="../b.png">`:                       `<img src="../b.png"/>`,
		`<img src="data:image/png;base64,AAAA">`:     `<img src="data:image/png;base64,AAAA"/>`,
		`<a href="http://127.0.0.1/">local</a>`:      `<a href="http://127.0.0.1/">local</a>`,
		`<img src="https://public.example.com/%zz">`: `<img/>`,
		// srcset keeps its safe candidates, of which the image shown
		// becomes the src.
		`<img srcset="http://127.0.0.1/a.png 1x, https://cdn.example.com/b.png 2x">`: `<img src="https://cdn.example.com/b.png"/>`,
		`<source srcset="http://10.0.0.1/a.png 1x">`:                                 `<source/>`,
		// SVG resources, plain and namespaced.
		`<svg><image href="http://127.0.0.1/a.svg"></image><use xlink:href="http://10.0.0.1/s.svg#i"></use><image href="https://cdn.example.com/ok.svg"></image></svg>`: `<svg><image></image><use></use><image href="https://cdn.example.com/ok.svg"></image></svg>`,
		// CSS in style attributes and style elements.
		`<div style="background: url('http://127.0.0.1/x.png'); color: red"></div>`:                                                      `<div style="background: url(about:invalid); color: red"></div>`,
		`<div style="background: url(https://cdn.example.com/x.png)"></div>`:                                                             `<div style="background: url(https://cdn.example.com/x.png)"></div>`,
		`<style>@import "http://10.0.0.1/a.css"; a { background: url( "http://localhost/b.png" ) } b { background: url(c.png) }</style>`: `<style>url(about:invalid); a { background: url(about:invalid) } b { background: url(c.png) }</style>`,
	} {
		if got := sanitize(in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}

	// The doctype survives the round trip.
	out := w.sanitizeForMonolith(t.Context(), "<!DOCTYPE html><p>x", "https://news.example.com/")
	if !strings.HasPrefix(out, "<!DOCTYPE html>") {
		t.Errorf("serialized %q", out)
	}

	// One lookup per host, however often a page names it.
	r.lookups = nil
	sanitize(strings.Repeat(`<img src="https://cdn.example.com/a.png"><img src="https://cdn.example.com/b.png">`, 5))
	if r.lookups["cdn.example.com"] != 1 {
		t.Errorf("lookups %v", r.lookups)
	}
}

func TestPurify(t *testing.T) {
	for in, want := range map[string]string{
		// The head goes: only the body's content is kept.
		`<html><head><title>T</title><meta name="description" content="d"></head><body><p>Hi</p></body></html>`: `<p>Hi</p>`,
		`<p>a<script>alert(1)</script>b</p>`:                                  `<p>ab</p>`,
		`<iframe src="https://example.com/"><p>fallback</p></iframe><p>x</p>`: `<p>x</p>`,
		`<noscript><p>no</p></noscript>`:                                      ``,
		`<img src="a.png" onerror="alert(1)" alt="A">`:                        `<img src="a.png" alt="A"/>`,
		`<a href="javascript:alert(1)" title="t">x</a>`:                       `<a title="t">x</a>`,
		`<a href=" JaVaScRiPt:alert(1)">x</a>`:                                `<a>x</a>`,
		`<img src="https://example.com/a.png" data-id="1" aria-label="l">`:    `<img src="https://example.com/a.png" data-id="1" aria-label="l"/>`,
		`<a href="/relative?q=1">x</a>`:                                       `<a href="/relative?q=1">x</a>`,
		`<img src="data:image/png;base64,AAAA">`:                              `<img src="data:image/png;base64,AAAA"/>`,
		`<a href="data:text/html,<script>alert(1)</script>">x</a>`:            `<a>x</a>`,
		// A disallowed element's content stays in its place.
		`<custom-card><p>kept</p></custom-card><object data="x.swf"><p>alt</p></object>`:                             `<p>kept</p><p>alt</p>`,
		`<form action="https://example.com/"><input type="text" value=" v "><button onclick="x()">b</button></form>`: `<form action="https://example.com/"><input type="text" value=" v "/><button>b</button></form>`,
		`<p><!-- comment -->text</p>`: `<p>text</p>`,
		`<p title="  spaced  ">x</p>`: `<p title="spaced">x</p>`,
		// A style before the body's content is in the head.
		`<style>p { color: red }</style><p>x</p>`:                                                                  `<p>x</p>`,
		`<p>x</p><style>p { color: red }</style ><style></style><style>a</style><style>x</p></style>`:              `<p>x</p><style>p { color: red }</style><style></style><style>a</style>`,
		`<svg><a xlink:href="javascript:alert(1)"><text>t</text></a><foreignObject><p>f</p></foreignObject></svg>`: `<svg><a><text>t</text></a></svg>`,
		`<p class="x" style="color: red" for="y" id="z">p</p><label for="i">l</label>`:                             `<p class="x" style="color: red" id="z">p</p><label for="i">l</label>`,
		`<p title="a&lt;/style&gt;b">p</p>`:                                                                        `<p>p</p>`,
	} {
		doc, err := html.Parse(strings.NewReader(in))
		if err != nil {
			t.Fatal(err)
		}
		if got := purify(doc); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}
