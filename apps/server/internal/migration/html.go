package migration

import (
	"context"
	"errors"
	stdhtml "html"
	"strings"

	"github.com/jackc/pgx/v5"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// importHTML is importFromHTMLFile.ts: a Netscape bookmarks file, as browsers
// and bookmarking services export them. Folders (a DT with an H3) become
// collections nested as in the file, found again by name where they exist;
// links outside any folder go into "Imports". A link keeps its TAGS,
// ADD_DATE and the DD after it.
//
// The controller parsed the file with jsdom, removed META and P elements,
// serialised the document again and parsed that with himalaya, whose tree
// it walked. The same steps run here (an HTML5 parser, parse5's serialiser,
// a port of himalaya), so files are read the same way, with two of its bugs
// fixed: names and descriptions kept their entities ("Fish &amp; Chips"),
// and only links in the outermost lists kept their DD.
func (h *Handler) importHTML(ctx context.Context, userID int, raw any) (result, error) {
	// The parser refuses more than 512 open elements (some 250 nested
	// folders), which also bounds the recursion below. jsdom ran out of
	// stack a little deeper.
	doc, err := html.ParseWithOptions(strings.NewReader(jsString(raw)), html.ParseOptionEnableScripting(false))
	if err != nil {
		return result{}, err
	}
	root := documentElement(doc)

	// META, then P elements give way to their content, as setting their
	// outerHTML to their innerHTML did.
	for _, match := range []func(*html.Node) bool{
		func(n *html.Node) bool { return n.Data == "meta" },
		func(n *html.Node) bool { return n.Namespace == "" && n.DataAtom == atom.P },
	} {
		for _, n := range selectAll(doc, match) {
			if err := replaceWithContent(doc, n); err != nil {
				return result{}, err
			}
		}
	}

	total := len(selectAll(doc, func(n *html.Node) bool { return n.Namespace == "" && n.DataAtom == atom.A }))
	if passed, err := h.passedLimit(ctx, userID, float64(total)); err != nil || passed {
		return tooMany, err
	}

	var serialized strings.Builder
	serialize(&serialized, root)
	nodes, err := himalayaParse(serialized.String())
	if err != nil {
		return result{}, err
	}
	processNodes(nodes)

	// Collections are created as the file is read, links once all of them
	// are known, so they go in oldest first.
	b := bookmarks{h: h, ctx: ctx, userID: userID}
	for _, n := range nodes {
		if err := b.process(n, 0); err != nil {
			return result{}, err
		}
	}
	sorted, _ := oldestFirst(b.links, h.Now(), func(l htmlLink) (float64, bool, error) {
		return l.date, l.dated, nil
	})
	for _, l := range sorted {
		if err := b.createLink(l); err != nil {
			return result{}, err
		}
	}
	return success, nil
}

func documentElement(doc *html.Node) *html.Node {
	for c := doc.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			return c
		}
	}
	return nil
}

// selectAll is querySelectorAll: the elements under n that match, in
// document order, leaving out the content of templates as the DOM does.
func selectAll(n *html.Node, match func(*html.Node) bool) []*html.Node {
	var found []*html.Node
	var visit func(*html.Node)
	visit = func(n *html.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode {
				continue
			}
			if match(c) {
				found = append(found, c)
			}
			if !(c.Namespace == "" && c.DataAtom == atom.Template) {
				visit(c)
			}
		}
	}
	visit(n)
	return found
}

// replaceWithContent is `e.outerHTML = e.innerHTML`: e's markup parsed again
// in the place of e. An element no longer in the document, inside one
// replaced before, changes nothing anyone sees.
func replaceWithContent(doc, e *html.Node) error {
	for a := e.Parent; a != doc; a = a.Parent {
		if a == nil {
			return nil
		}
	}
	parent := e.Parent
	var inner strings.Builder
	if !isVoid(e) {
		serializeChildren(&inner, e)
	}
	nodes, err := html.ParseFragmentWithOptions(strings.NewReader(inner.String()), parent, html.ParseOptionEnableScripting(false))
	if err != nil {
		return err
	}
	for _, n := range nodes {
		parent.InsertBefore(n, e)
	}
	parent.RemoveChild(e)
	return nil
}

// The serialisation of parse5 (jsdom's outerHTML), with scripting off as in
// jsdom.

var voidElements = map[string]bool{"area": true, "base": true, "basefont": true, "bgsound": true, "br": true, "col": true,
	"embed": true, "frame": true, "hr": true, "img": true, "input": true, "keygen": true, "link": true, "meta": true,
	"param": true, "source": true, "track": true, "wbr": true}

var rawTextElements = map[string]bool{"style": true, "script": true, "xmp": true, "iframe": true, "noembed": true,
	"noframes": true, "plaintext": true}

func isVoid(n *html.Node) bool {
	return n.Type == html.ElementNode && n.Namespace == "" && voidElements[n.Data]
}

var (
	textEscaper      = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\u00a0", "&nbsp;")
	attributeEscaper = strings.NewReplacer("&", "&amp;", `"`, "&quot;", "\u00a0", "&nbsp;")
)

func serialize(b *strings.Builder, n *html.Node) {
	switch n.Type {
	case html.ElementNode:
		b.WriteString("<" + n.Data)
		for _, a := range n.Attr {
			b.WriteByte(' ')
			switch a.Namespace {
			case "":
			case "xmlns":
				if a.Key != "xmlns" {
					b.WriteString("xmlns:")
				}
			default:
				b.WriteString(a.Namespace + ":")
			}
			b.WriteString(a.Key + `="` + attributeEscaper.Replace(a.Val) + `"`)
		}
		b.WriteByte('>')
		if !isVoid(n) {
			serializeChildren(b, n)
			b.WriteString("</" + n.Data + ">")
		}
	case html.TextNode:
		if p := n.Parent; p != nil && p.Type == html.ElementNode && p.Namespace == "" && rawTextElements[p.Data] {
			b.WriteString(n.Data)
		} else {
			b.WriteString(textEscaper.Replace(n.Data))
		}
	case html.CommentNode:
		b.WriteString("<!--" + n.Data + "-->")
	case html.DoctypeNode:
		b.WriteString("<!DOCTYPE " + n.Data + ">")
	}
}

func serializeChildren(b *strings.Builder, n *html.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		serialize(b, c)
	}
}

// processNodes is the controller's processNodes: in every DL, the DD after a
// DT moves into the DT's link, as its description.
func processNodes(nodes []*hNode) {
	var find func(n *hNode)
	find = func(n *hNode) {
		if n.kind != "element" {
			return
		}
		if n.tagName != "dl" {
			for _, c := range n.children {
				find(c)
			}
			return
		}
		for i := 0; i < len(n.children); i++ {
			dt := n.children[i]
			if !dt.isElement("dt") || i+1 >= len(n.children) || !n.children[i+1].isElement("dd") {
				continue
			}
			for _, a := range dt.children {
				if a.isElement("a") {
					a.children = append(a.children, n.children[i+1])
					n.children = append(n.children[:i+1], n.children[i+2:]...)
					break
				}
			}
		}
		// A folder's own DL sits inside its DT.
		for _, c := range n.children {
			find(c)
		}
	}
	for _, n := range nodes {
		find(n)
	}
}

type htmlLink struct {
	url          string
	collectionID int
	name         any // string or undefined
	description  string
	tags         []string // nil without a TAGS attribute
	date         float64
	dated        bool
}

type bookmarks struct {
	h      *Handler
	ctx    context.Context
	userID int
	links  []htmlLink
}

// process is processBookmarks: parent is the collection of the folder the
// node is in, 0 at the top.
func (b *bookmarks) process(n *hNode, parent int) error {
	if n.kind != "element" {
		return nil
	}
	for _, item := range n.children {
		switch {
		case item.isElement("dt"):
			collectionID := 0
			for _, h3 := range item.children {
				if !h3.isElement("h3") {
					continue
				}
				name := "Untitled Collection"
				if len(h3.children) > 0 {
					if decoded := stdhtml.UnescapeString(h3.children[0].content); decoded != "" {
						name = decoded
					}
				}
				var err error
				if collectionID, err = b.collection(name, parent); err != nil {
					return err
				}
				break
			}
			if collectionID == 0 {
				collectionID = parent
			}
			if err := b.process(item, collectionID); err != nil {
				return err
			}
		case item.isElement("a"):
			if err := b.link(item, parent); err != nil {
				return err
			}
			if err := b.process(item, parent); err != nil {
				return err
			}
		default:
			if err := b.process(item, parent); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *bookmarks) link(a *hNode, parent int) error {
	href, _ := a.attr(func(key string) bool { return strings.ToLower(key) == "href" })
	url := stdhtml.UnescapeString(deref(href))
	if url == "" {
		return nil
	}
	l := htmlLink{url: url, name: undefined}
	for _, c := range a.children {
		if c.kind == "text" {
			l.name = stdhtml.UnescapeString(c.content)
			break
		}
	}
	if value, found := a.attr(func(key string) bool { return key == "tags" }); found {
		if value == nil {
			return typeError("Cannot read properties of null (reading 'split')")
		}
		for _, tag := range strings.Split(*value, ",") {
			l.tags = append(l.tags, stdhtml.UnescapeString(tag))
		}
	}
	addDate, _ := a.attr(func(key string) bool { return strings.ToLower(key) == "add_date" })
	l.date, l.dated = dateFromAddDate(deref(addDate))
	for _, dd := range a.children {
		if dd.isElement("dd") {
			if len(dd.children) > 0 {
				l.description = stdhtml.UnescapeString(dd.children[0].content)
			}
			break
		}
	}

	l.collectionID = parent
	if parent == 0 {
		var err error
		if l.collectionID, err = b.collection("Imports", 0); err != nil {
			return err
		}
	}
	b.links = append(b.links, l)
	return nil
}

// dateFromAddDate reads ADD_DATE in seconds, or in milliseconds as some tools
// write it; dated is false for neither (or none).
func dateFromAddDate(value string) (ms float64, dated bool) {
	if value == "" {
		return 0, false
	}
	if seconds := js.TimeClip(js.Number(value) * 1000); storable(seconds) {
		return seconds, true
	}
	if milliseconds := js.TimeClip(js.Number(value)); storable(milliseconds) {
		return milliseconds, true
	}
	return 0, false
}

// collection is the controller's createCollection: the user's collection of
// that name under parent (under any parent for 0), made when there's none.
func (b *bookmarks) collection(name string, parent int) (int, error) {
	name = shortenText(jsTrim(name), 254)
	query := `SELECT id FROM "Collection" WHERE name = $1 AND "ownerId" = $2`
	args := []any{name, b.userID}
	if parent != 0 {
		query += ` AND "parentId" = $3`
		args = append(args, parent)
	}
	var id int
	err := b.h.Pool.QueryRow(b.ctx, query+` ORDER BY id LIMIT 1`, args...).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	return b.h.createCollection(b.ctx, b.userID, newCollection{name: name, parentID: parent})
}

// createLink is the controller's createLink: a url `new URL()` refuses is
// left out; the link goes on top of its collection's custom order.
func (b *bookmarks) createLink(l htmlLink) error {
	url := shortenText(jsTrim(l.url), 2047)
	if !validate.CanParseURL(url) {
		return nil
	}
	link := newLink{collectionID: l.collectionID, url: &url}
	name := ""
	if s, ok := l.name.(string); ok {
		name = shortenText(jsTrim(s), 254)
	}
	description := shortenText(jsTrim(l.description), 254)
	link.name, link.description = &name, &description
	// tags && tags[0]: a first tag cut to nothing means no tags at all.
	if len(l.tags) > 0 && shortenText(jsTrim(l.tags[0]), 49) != "" {
		for _, tag := range l.tags {
			link.tags = append(link.tags, jsTrim(shortenText(jsTrim(tag), 49)))
		}
	}
	if l.dated {
		t := msTime(l.date)
		link.importDate = &t
	}
	_, err := b.h.createLink(b.ctx, b.userID, link)
	return err
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
