package rss

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/js"
)

// The feeds are read the way rss-parser (3.13, on xml2js) reads them, so
// they import as they did before, keeping what importItems uses: the feed's
// lastBuildDate and each item's title, link and pubDate, in RSS 2.0, 0.9x,
// 1.0 (RDF) and Atom.
// encoding/xml stands in for xml2js's sax parser; a vetted feed library
// (gofeed) would read more feeds, and differently: it fills pubDate from
// dc:date, trims text, and guesses at broken dates.

// errNotFeed is rss-parser's answer to XML that isn't a feed.
var errNotFeed = errors.New("Feed not recognized as RSS 1 or 2.")

// feed is what importItems reads of a parsed feed.
type feed struct {
	lastBuildDate value
	items         []item
}

type item struct {
	title, link value
	pubDate     *jsDate // nil when falsy
}

// value is what xml2js makes of an element, or nothing (set false, for
// undefined): a string (isText), or an object, which JavaScript turns into
// an Invalid Date or a URL that doesn't parse.
type value struct {
	set, isText bool
	text        string
}

func (v value) truthy() bool { return v.set && (!v.isText || v.text != "") }

// jsDate is a JavaScript Date; valid false is an Invalid Date.
type jsDate struct {
	t     time.Time
	valid bool
}

// newDate is `new Date(v)`.
func newDate(v value) jsDate {
	if !v.isText {
		return jsDate{}
	}
	t, ok := js.ParseDate(v.text, time.Local)
	return jsDate{t: t, valid: ok}
}

// node is an element: its qualified name as written, its attributes, the
// character data directly inside it and its child elements.
type node struct {
	name     string
	attrs    map[string]string
	text     strings.Builder
	children []*node
}

// raw is the element as xml2js returns it: its text when it has neither
// attributes nor children, else an object.
func (n *node) raw() value {
	if n.attrs == nil && n.children == nil {
		return value{set: true, isText: true, text: n.text.String()}
	}
	return value{set: true}
}

// unwrapped is the element after rss-parser's copyFromXML: an object's text
// ("_") when it has some that isn't blank. (xml2js also keeps blank text
// that came from CDATA, which encoding/xml doesn't tell apart.)
func (n *node) unwrapped() value {
	v := n.raw()
	if !v.isText && strings.TrimFunc(n.text.String(), js.IsSpace) != "" {
		return value{set: true, isText: true, text: n.text.String()}
	}
	return v
}

func (n *node) all(name string) []*node {
	var found []*node
	for _, c := range n.children {
		if c.name == name {
			found = append(found, c)
		}
	}
	return found
}

func (n *node) first(name string) *node {
	for _, c := range n.children {
		if c.name == name {
			return c
		}
	}
	return nil
}

// field is copyFromXML of one field: the unwrapped first element called name.
func (n *node) field(name string) value {
	if c := n.first(name); c != nil {
		return c.unwrapped()
	}
	return value{}
}

// parseFeed is rss-parser's parseString of the response text.
func parseFeed(text string) (*feed, error) {
	root, err := parseXML(text)
	if err != nil {
		return nil, err
	}
	version := root.attrs["version"]
	switch {
	case root.name == "feed" && root.raw().truthy():
		return atomFeed(root)
	case root.name == "rss" && strings.HasPrefix(version, "2"):
		return rssFeed(root.first("channel"), nil)
	case root.name == "rdf:RDF" && root.raw().truthy():
		return rssFeed(root.first("channel"), root)
	case root.name == "rss" && strings.Contains(version, "0.9"):
		return rssFeed(root.first("channel"), nil)
	}
	return nil, errNotFeed
}

// rssFeed is buildRSS; RDF feeds (rdf) keep their items next to the channel.
func rssFeed(channel, rdf *node) (*feed, error) {
	if channel == nil {
		return nil, errors.New("the feed has no channel")
	}
	itemsIn := channel
	if rdf != nil {
		itemsIn = rdf
	}
	f := &feed{lastBuildDate: channel.field("lastBuildDate")}
	for _, n := range itemsIn.all("item") {
		it := item{title: n.field("title"), link: n.field("link")}
		if !it.title.set {
			it.title = n.field("dc:title")
		}
		if pubDate := n.field("pubDate"); pubDate.truthy() {
			d := newDate(pubDate)
			it.pubDate = &d
		}
		f.items = append(f.items, it)
	}
	return f, nil
}

// atomFeed is buildAtomFeed: updated is taken as is, and an entry's
// published (else updated) must be a valid date, or the whole feed fails.
// A feed or entry that is mere text fails too: rss-parser reads its link as
// String.prototype.link.
func atomFeed(root *node) (*feed, error) {
	if root.raw().isText {
		return nil, errors.New("the feed is text")
	}
	f := &feed{}
	if links := root.all("link"); links != nil {
		if _, err := atomLink(links, "alternate", 0); err != nil {
			return nil, err
		}
		if _, err := atomLink(links, "self", 1); err != nil {
			return nil, err
		}
	}
	if updated := root.first("updated"); updated != nil {
		f.lastBuildDate = updated.raw()
	}
	for _, entry := range root.all("entry") {
		if entry.raw().isText {
			return nil, errors.New("an entry is text")
		}
		var it item
		if title := entry.first("title"); title != nil {
			if v := title.unwrapped(); v.truthy() {
				it.title = v
			}
		}
		if links := entry.all("link"); links != nil {
			href, err := atomLink(links, "alternate", 0)
			if err != nil {
				return nil, err
			}
			it.link = href
		}
		for _, name := range []string{"published", "updated"} {
			if it.pubDate != nil {
				break
			}
			el := entry.first(name)
			if el == nil {
				continue
			}
			if v := el.raw(); !v.isText || v.text == "" {
				continue
			}
			t, ok := js.ParseDate(el.text.String(), time.Local)
			if !ok {
				return nil, fmt.Errorf("invalid %s date %q", name, el.text.String())
			}
			it.pubDate = &jsDate{t: t, valid: true}
		}
		f.items = append(f.items, it)
	}
	return f, nil
}

// atomLink is utils.getLink: the href of the first link with rel, else of
// links[fallback]. Reading the rel of a link without attributes throws.
func atomLink(links []*node, rel string, fallback int) (value, error) {
	for _, l := range links {
		if l.attrs == nil {
			return value{}, errors.New("a link without attributes")
		}
		if r, ok := l.attrs["rel"]; ok && r == rel {
			return hrefOf(l), nil
		}
	}
	if fallback < len(links) {
		return hrefOf(links[fallback]), nil
	}
	return value{}, nil
}

func hrefOf(l *node) value {
	href, ok := l.attrs["href"]
	return value{set: ok, isText: ok, text: href}
}

// parseXML reads the document's root element like xml2js on sax in strict
// mode: well formed, XML and HTML entities, whatever follows the root
// ignored. The text is already UTF-8 (fetch's text()), whatever the
// declaration says.
func parseXML(text string) (*node, error) {
	d := xml.NewDecoder(strings.NewReader(strings.TrimPrefix(text, "\uFEFF")))
	d.Strict = true
	d.Entity = xml.HTMLEntity
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }

	var stack []*node
	for {
		tok, err := d.RawToken()
		if err == io.EOF {
			if len(stack) > 0 {
				return nil, fmt.Errorf("unclosed tag %s", stack[len(stack)-1].name)
			}
			return nil, errors.New("Unable to parse XML.")
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			n := &node{name: qualifiedName(t.Name)}
			if len(t.Attr) > 0 {
				n.attrs = make(map[string]string, len(t.Attr))
				for _, a := range t.Attr {
					n.attrs[qualifiedName(a.Name)] = a.Value
				}
			}
			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				parent.children = append(parent.children, n)
			}
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) == 0 || stack[len(stack)-1].name != qualifiedName(t.Name) {
				return nil, fmt.Errorf("unexpected close tag %s", qualifiedName(t.Name))
			}
			if len(stack) == 1 {
				return stack[0], nil
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].text.Write(t)
			} else if strings.TrimFunc(string(t), js.IsSpace) != "" {
				return nil, errors.New("text before the root element")
			}
		}
	}
}

func qualifiedName(n xml.Name) string {
	if n.Space == "" {
		return n.Local
	}
	return n.Space + ":" + n.Local
}
