package preserve

import (
	"bytes"
	"encoding/base64"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// A preserved page is viewed in a window like the one it was captured in,
// so of the images a <picture> or srcset offers it keeps the one that
// window shows: monolith would inline every size and pixel density, five
// to ten versions of each photo on a news site. And an image the page's
// styles use more than once is stored once, in a custom property the uses
// refer to. An image repeated in <img> elements stays repeated: the only
// way to share one without scripts, which preserved pages don't run, is to
// draw it as a background, which distorts cropped (object-fit) images.

// SlimPage is a preserved page with one image per <picture> and srcset and
// its styles' repeated images stored once; the page itself, byte for byte,
// when there is nothing to slim or it doesn't parse.
func SlimPage(page []byte) []byte {
	doc, err := html.Parse(bytes.NewReader(page))
	if err != nil {
		return page
	}
	picked := pickImages(doc)
	if !shareRepeatedImages(doc) && !picked {
		return page
	}
	var b bytes.Buffer
	b.Grow(len(page))
	if err := html.Render(&b, doc); err != nil {
		return page
	}
	return b.Bytes()
}

// pickImages leaves each <picture> its <img>, showing the image the
// capture window shows, and each <img> srcset its one image; it tells
// whether it changed anything.
func pickImages(n *html.Node) bool {
	changed := false
	if n.Type == html.ElementNode && n.Namespace == "" {
		switch n.DataAtom {
		case atom.Picture:
			changed = pickPicture(n)
		case atom.Img:
			changed = pickSrcset(n)
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		changed = pickImages(c) || changed
	}
	return changed
}

// pickPicture takes the image of the first <source> before the <img> whose
// media and type the browser accepts, else the <img>'s own, and removes
// the <source>s.
func pickPicture(picture *html.Node) bool {
	var img *html.Node
	for c := picture.FirstChild; c != nil; c = c.NextSibling {
		if isElement(c, atom.Img) {
			img = c
			break
		}
	}
	if img == nil {
		return false
	}
	chosen, found := "", false
	for c := picture.FirstChild; c != img && !found; c = c.NextSibling {
		if isElement(c, atom.Source) && matchMedia(attr(c, "media")) && shownType(attr(c, "type")) {
			chosen, found = pickCandidate(attr(c, "srcset"), attr(c, "sizes"), "")
		}
	}
	for c := picture.FirstChild; c != nil; {
		next := c.NextSibling
		if isElement(c, atom.Source) {
			picture.RemoveChild(c)
		}
		c = next
	}
	if !found {
		pickSrcset(img)
		return true
	}
	setAttr(img, "src", chosen)
	removeAttrs(img, "srcset", "sizes")
	return true
}

// pickSrcset makes an <img>'s srcset choice its src.
func pickSrcset(img *html.Node) bool {
	srcset := attr(img, "srcset")
	if srcset == "" {
		return false
	}
	if chosen, ok := pickCandidate(srcset, attr(img, "sizes"), attr(img, "src")); ok {
		setAttr(img, "src", chosen)
	}
	removeAttrs(img, "srcset", "sizes")
	return true
}

// shownType tells whether Chromium shows images of a <source>'s type.
func shownType(mime string) bool {
	mime, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(mime)), ";")
	switch strings.TrimSpace(mime) {
	case "", "image/avif", "image/webp", "image/png", "image/apng", "image/jpeg", "image/jpg", "image/gif",
		"image/svg+xml", "image/bmp", "image/x-icon", "image/vnd.microsoft.icon":
		return true
	}
	return false
}

// srcCandidate is one image of a srcset: a width ("800w") or a pixel
// density ("2x", the default).
type srcCandidate struct {
	url     string
	width   float64
	density float64
}

// pickCandidate is the image a browser at one device pixel per CSS pixel
// takes from a srcset: the lowest density of at least 1, else the highest.
// src is the <img>'s own, a 1x candidate unless the srcset has one or uses
// widths.
func pickCandidate(srcset, sizes, src string) (string, bool) {
	candidates := parseSrcset(srcset)
	usesWidths, hasOne := false, false
	for _, c := range candidates {
		usesWidths = usesWidths || c.width > 0
		hasOne = hasOne || (c.width == 0 && c.density == 1)
	}
	if usesWidths {
		slot := slotWidth(sizes)
		for i, c := range candidates {
			if c.width > 0 {
				candidates[i].density = c.width / slot
			}
		}
	} else if !hasOne && strings.TrimSpace(src) != "" {
		candidates = append(candidates, srcCandidate{url: strings.TrimSpace(src), density: 1})
	}
	best := -1
	for i, c := range candidates {
		switch {
		case best < 0:
			best = i
		case c.density >= 1 && (candidates[best].density < 1 || c.density < candidates[best].density):
			best = i
		case c.density < 1 && candidates[best].density < 1 && c.density > candidates[best].density:
			best = i
		}
	}
	if best < 0 {
		return "", false
	}
	return candidates[best].url, true
}

// parseSrcset reads a srcset the way the HTML standard does: a URL runs to
// whitespace, so the commas of a data: URL stay in it.
func parseSrcset(s string) []srcCandidate {
	var candidates []srcCandidate
	for i := 0; ; {
		for i < len(s) && (isCSSSpace(s[i]) || s[i] == ',') {
			i++
		}
		if i >= len(s) {
			return candidates
		}
		start := i
		for i < len(s) && !isCSSSpace(s[i]) {
			i++
		}
		url, descriptors := s[start:i], ""
		if strings.HasSuffix(url, ",") {
			url = strings.TrimRight(url, ",")
		} else {
			start = i
			for depth := 0; i < len(s) && (s[i] != ',' || depth > 0); i++ {
				switch s[i] {
				case '(':
					depth++
				case ')':
					depth--
				}
			}
			descriptors = s[start:i]
		}
		c, valid := srcCandidate{url: url, density: 1}, url != ""
		for _, d := range strings.Fields(descriptors) {
			v, err := strconv.ParseFloat(d[:len(d)-1], 64)
			if err != nil || v <= 0 {
				valid = false
				continue
			}
			switch d[len(d)-1] {
			case 'w':
				c.width = v
			case 'x':
				c.density = v
			case 'h':
			default:
				valid = false
			}
		}
		if valid {
			candidates = append(candidates, c)
		}
	}
}

// minSharedImage is the shortest data: URL worth a custom property.
const minSharedImage = 128

// sharedImagePrefix names the custom properties: --lv-img-1, --lv-img-2.
const sharedImagePrefix = "--lv-img-"

// shareRepeatedImages moves each data: image that the page's style sheets
// (<style>, and <link>s to data: style sheets, monolith's form of a linked
// one) and style attributes use more than once into a custom property on
// the root, which the uses refer to with var(), and tells whether there
// were any. Custom properties inherit into every element and shadow tree
// of the document; frames are documents of their own and keep theirs.
func shareRepeatedImages(doc *html.Node) bool {
	// cssText is a style sheet or declaration list and how to put back
	// its new text.
	type cssText struct {
		text string
		set  func(string)
	}
	var texts []cssText
	var head *html.Node
	var collect func(n *html.Node)
	collect = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if n.DataAtom == atom.Head && n.Namespace == "" && head == nil {
				head = n
			}
			for i := range n.Attr {
				a := &n.Attr[i]
				switch {
				case a.Namespace != "":
				case a.Key == "style":
					texts = append(texts, cssText{a.Val, func(s string) { a.Val = s }})
				case a.Key == "href" && n.DataAtom == atom.Link && isStylesheetLink(n):
					if css, encode, ok := decodeCSSDataURL(a.Val); ok {
						texts = append(texts, cssText{css, func(s string) { a.Val = encode(s) }})
					}
				}
			}
			if n.DataAtom == atom.Style {
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					if c.Type == html.TextNode {
						texts = append(texts, cssText{c.Data, func(s string) { c.Data = s }})
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collect(c)
		}
	}
	collect(doc)
	if head == nil {
		return false
	}

	refs := make([][]cssRef, len(texts))
	uses := map[string]int{}
	for i, t := range texts {
		refs[i] = cssImageURLs(t.text)
		for _, r := range refs[i] {
			uses[r.url]++
		}
	}
	names := map[string]string{}
	var definitions strings.Builder
	for i := range texts {
		for _, r := range refs[i] {
			if uses[r.url] < 2 || len(r.url) < minSharedImage || names[r.url] != "" {
				continue
			}
			name := sharedImagePrefix + strconv.Itoa(len(names)+1)
			names[r.url] = name
			definitions.WriteString(name + `:url("` + r.url + `");`)
		}
	}
	if len(names) == 0 {
		return false
	}
	for i, t := range texts {
		var b strings.Builder
		last := 0
		for _, r := range refs[i] {
			if name := names[r.url]; name != "" {
				b.WriteString(t.text[last:r.start])
				b.WriteString("var(" + name + ")")
				last = r.end
			}
		}
		if last > 0 {
			b.WriteString(t.text[last:])
			t.set(b.String())
		}
	}
	// At the end of the head: a <meta charset> must stay in the page's
	// first 1024 bytes for a browser to see it.
	style := &html.Node{Type: html.ElementNode, Data: "style", DataAtom: atom.Style}
	style.AppendChild(&html.Node{Type: html.TextNode, Data: ":root{" + definitions.String() + "}"})
	head.AppendChild(style)
	return true
}

// isStylesheetLink tells whether a <link>'s rel names a style sheet.
func isStylesheetLink(link *html.Node) bool {
	for _, rel := range strings.Fields(attr(link, "rel")) {
		if strings.EqualFold(rel, "stylesheet") {
			return true
		}
	}
	return false
}

// decodeCSSDataURL is the style sheet of a data:text/css URL, and how to
// encode a changed one the same way, base64 or percent-encoded.
func decodeCSSDataURL(u string) (css string, encode func(string) string, ok bool) {
	header, body, ok := strings.Cut(u, ",")
	if !ok || len(header) < len("data:text/css") || !strings.EqualFold(header[:len("data:text/css")], "data:text/css") {
		return "", nil, false
	}
	if strings.HasSuffix(strings.ToLower(header), ";base64") {
		data, err := base64.StdEncoding.DecodeString(strings.Map(dropCSSSpace, body))
		if err != nil {
			return "", nil, false
		}
		return string(data), func(s string) string { return header + "," + base64.StdEncoding.EncodeToString([]byte(s)) }, true
	}
	css, err := url.PathUnescape(body)
	if err != nil {
		return "", nil, false
	}
	return css, func(s string) string { return header + "," + percentEncodeCSS(s) }, true
}

func dropCSSSpace(r rune) rune {
	if r < 0x80 && isCSSSpace(byte(r)) {
		return -1
	}
	return r
}

// percentEncodeCSS escapes what monolith escapes in a data: style sheet:
// what would end or change the URL ("%", "#", quotes, angle brackets),
// control characters and non-ASCII bytes.
func percentEncodeCSS(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c >= 0x7f || c == '%' || c == '#' || c == '"' || c == '<' || c == '>' {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// cssRef is a url() token, css[start:end], that refers to a data: image.
type cssRef struct {
	start, end int
	url        string
}

// cssImageURLs finds the url(data:image/…;base64,…) tokens of a style
// sheet or declaration list, outside comments and strings. A url() inside
// another one's quoted data, an SVG's say, is part of that one and isn't
// seen.
func cssImageURLs(css string) []cssRef {
	var refs []cssRef
	for i := 0; i < len(css); {
		c := css[i]
		switch {
		case c == '\\':
			i += 2
		case c == '/' && strings.HasPrefix(css[i:], "/*"):
			end := strings.Index(css[i+2:], "*/")
			if end < 0 {
				return refs
			}
			i += end + 4
		case c == '"' || c == '\'':
			i = skipCSSString(css, i)
		case (c == 'u' || c == 'U') && (i == 0 || !isCSSNameByte(css[i-1])) && len(css)-i >= 4 && strings.EqualFold(css[i:i+4], "url("):
			ref, end := readCSSURL(css, i)
			if ref.url != "" {
				refs = append(refs, ref)
			}
			i = end
		default:
			i++
		}
	}
	return refs
}

// readCSSURL reads the url() token at css[start:], returning where it
// ends; the ref's url is empty unless the token is a whole data: image.
func readCSSURL(css string, start int) (cssRef, int) {
	i := start + len("url(")
	for i < len(css) && isCSSSpace(css[i]) {
		i++
	}
	var url string
	if i < len(css) && (css[i] == '"' || css[i] == '\'') {
		end := skipCSSString(css, i)
		if end-i < 2 || css[end-1] != css[i] {
			return cssRef{}, end
		}
		url, i = css[i+1:end-1], end
	} else {
		from := i
		for i < len(css) && css[i] != ')' && !isCSSSpace(css[i]) {
			i++
		}
		url = css[from:i]
	}
	for i < len(css) && isCSSSpace(css[i]) {
		i++
	}
	if i >= len(css) || css[i] != ')' {
		return cssRef{}, i
	}
	if !isDataImage(url) {
		return cssRef{}, i + 1
	}
	return cssRef{start: start, end: i + 1, url: url}, i + 1
}

// skipCSSString returns where the string starting at css[start] ends; an
// unclosed one ends at its line's end, as in CSS.
func skipCSSString(css string, start int) int {
	quote := css[start]
	for i := start + 1; i < len(css); i++ {
		switch css[i] {
		case '\\':
			i++
		case quote, '\n':
			return i + 1
		}
	}
	return len(css)
}

// isDataImage tells whether a URL is a base64 data: image with nothing in
// it that needs escaping when it is written into url("…") again.
func isDataImage(url string) bool {
	if len(url) < len("data:image/") || !strings.EqualFold(url[:len("data:image/")], "data:image/") {
		return false
	}
	header, data, ok := strings.Cut(url, ";base64,")
	if !ok || strings.ContainsAny(header, "\"'()\\ \t\n\r\f,") {
		return false
	}
	for i := 0; i < len(data); i++ {
		c := data[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '=') {
			return false
		}
	}
	return true
}

func isElement(n *html.Node, a atom.Atom) bool {
	return n.Type == html.ElementNode && n.Namespace == "" && n.DataAtom == a
}

// attr is an attribute's value, "" when it's missing.
func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Namespace == "" && a.Key == key {
			return a.Val
		}
	}
	return ""
}

func setAttr(n *html.Node, key, value string) {
	for i, a := range n.Attr {
		if a.Namespace == "" && a.Key == key {
			n.Attr[i].Val = value
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: value})
}

func removeAttrs(n *html.Node, keys ...string) {
	kept := n.Attr[:0]
	for _, a := range n.Attr {
		if a.Namespace != "" || !contains(keys, a.Key) {
			kept = append(kept, a)
		}
	}
	n.Attr = kept
}
