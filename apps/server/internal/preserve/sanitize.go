package preserve

import (
	"context"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"

	"github.com/dkhilil/linkvault/apps/server/internal/safefetch"
)

// resourceAttributes are the attributes, by element ("" for any), that make
// monolith fetch a resource. An anchor's href isn't fetched. <base href> is
// not fetched either, but monolith resolves the page's other references
// against it.
var resourceAttributes = map[string][]string{
	"img": {"src"}, "script": {"src"}, "iframe": {"src"}, "frame": {"src"}, "embed": {"src"}, "input": {"src"},
	"audio": {"src"}, "video": {"src", "poster"}, "source": {"src"}, "track": {"src"}, "object": {"data"},
	"link": {"href"}, "base": {"href"},
	// SVG resources, in either the plain or the legacy namespaced form.
	"image": {"href", "xlink:href"}, "use": {"href", "xlink:href"},
	"": {"background"},
}

var srcsetElements = map[string]bool{"img": true, "source": true}

var (
	// cssURL and cssImport are url("x"), url('x'), url(x) and @import "x";
	// RE2 has no back references, so each quote is its own alternative.
	cssURL    = regexp.MustCompile(`(?i)url\(\s*(?:"([^'")]+)"|'([^'")]+)'|([^'")]+))\s*\)`)
	cssImport = regexp.MustCompile(`(?i)@import\s+(?:"([^'"]+)"|'([^'"]+)')`)
)

// neutralURL stands in for a CSS reference monolith may not fetch.
const neutralURL = "url(about:invalid)"

// monolithSanitizer is sanitizeHtmlForMonolith. monolith fetches every
// resource a page refers to with its own HTTP client; the browser's
// requests were checked, but the page's HTML still names whatever it
// likes, internal services included. References to addresses the server
// may not fetch are removed, before monolith sees the page.
type monolithSanitizer struct {
	ctx   context.Context
	fetch *safefetch.Client
	base  *url.URL
	// safe is by host: the checks depend on nothing else.
	safe map[string]bool
}

func (w *Worker) sanitizeForMonolith(ctx context.Context, page, pageURL string) string {
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		return page
	}
	base, err := url.Parse(pageURL)
	if err != nil {
		return page
	}
	s := &monolithSanitizer{ctx: ctx, fetch: w.Fetch, base: base, safe: map[string]bool{}}
	s.walk(doc)
	// After the checks, so only a safe image can be picked, and before
	// monolith, which would fetch every size and density offered.
	pickImages(doc)
	var b strings.Builder
	if err := html.Render(&b, doc); err != nil {
		return page
	}
	return b.String()
}

func (s *monolithSanitizer) walk(n *html.Node) {
	if n.Type == html.ElementNode {
		s.element(n)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		s.walk(c)
	}
}

func (s *monolithSanitizer) element(n *html.Node) {
	resources := resourceAttributes[n.Data]
	kept := n.Attr[:0]
	for _, a := range n.Attr {
		name := qualifiedName(a)
		switch {
		case a.Val != "" && (name == "background" || contains(resources, name)):
			if !s.safeTarget(a.Val) {
				continue
			}
		case name == "srcset" && srcsetElements[n.Data] && a.Val != "":
			a.Val = s.srcset(a.Val)
			if a.Val == "" {
				continue
			}
		case name == "style" && a.Val != "":
			a.Val = s.css(a.Val)
		}
		kept = append(kept, a)
	}
	n.Attr = kept

	if n.Data == "style" {
		var text strings.Builder
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.TextNode {
				text.WriteString(c.Data)
			}
		}
		if text.Len() > 0 {
			for n.FirstChild != nil {
				n.RemoveChild(n.FirstChild)
			}
			n.AppendChild(&html.Node{Type: html.TextNode, Data: s.css(text.String())})
		}
	}
}

func qualifiedName(a html.Attribute) string {
	if a.Namespace != "" {
		return a.Namespace + ":" + a.Key
	}
	return a.Key
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// srcset keeps the candidates of a srcset monolith may fetch; "" when none.
func (s *monolithSanitizer) srcset(value string) string {
	var kept []string
	for candidate := range strings.SplitSeq(value, ",") {
		candidate = jsTrim(candidate)
		fields := strings.FieldsFunc(candidate, isJSSpace)
		if len(fields) == 0 {
			continue
		}
		if s.safeTarget(fields[0]) {
			kept = append(kept, candidate)
		}
	}
	return strings.Join(kept, ", ")
}

// css neutralises the url() and @import targets monolith may not fetch,
// everywhere they appear in the style sheet.
func (s *monolithSanitizer) css(css string) string {
	type reference struct{ match, target string }
	var references []reference
	for _, re := range []*regexp.Regexp{cssURL, cssImport} {
		for _, m := range re.FindAllStringSubmatch(css, -1) {
			references = append(references, reference{m[0], m[1] + m[2] + m[len(m)-1]})
		}
	}
	for _, r := range references {
		if !s.safeTarget(r.target) {
			css = strings.ReplaceAll(css, r.match, neutralURL)
		}
	}
	return css
}

// safeTarget is resolvesToSafeTarget: whether monolith may fetch what raw
// refers to from the page. References that aren't http(s), data: and
// fragments say, are left alone, and so is what doesn't parse as a URL:
// monolith, which reads URLs the WHATWG way too, can't fetch it either.
// What Go's stricter parser refuses but has an http(s) scheme or authority
// is treated as unsafe, as monolith may still read it.
func (s *monolithSanitizer) safeTarget(raw string) bool {
	target, err := safefetch.ResolveReference(s.base, jsTrim(raw))
	if err != nil {
		return !namesHost(raw)
	}
	if target.Scheme != "http" && target.Scheme != "https" {
		return true
	}
	safe, ok := s.safe[target.Host]
	if !ok {
		safe = s.fetch.IsURLSafe(s.ctx, target.String())
		s.safe[target.Host] = safe
	}
	return safe
}

// namesHost tells whether a reference may name a host of its own: it has an
// http(s) scheme or starts with two slashes, either way round.
var namesHost = regexp.MustCompile(`(?i)^[\x00- ]*(?:https?:|[/\\][\t\n\r]*[/\\])`).MatchString
