package preserve

import (
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

// purify is DOMPurify.sanitize(document) with its default configuration
// (DOMPurify 3.4): the inner HTML of the document's body, with only the
// allow-listed elements and attributes left. Scripts, frames, event
// handlers and javascript: URLs go; what a disallowed element holds stays,
// unless it is one whose content is dropped with it (scripts, styles, ...).
// The reader view shows the readable file's content after sanitizing it
// again in the browser; this keeps the stored file free of active content.
//
// Not ported: DOMPurify's DOM clobbering checks of id and name values, its
// namespace checks (x/net/html already parses foreign content like a
// browser does) and its handling of custom elements, which the default
// configuration removes anyway.
func purify(doc *html.Node) string {
	body := findElement(doc, "body")
	if body == nil {
		return ""
	}
	purifyChildren(body)
	var b strings.Builder
	for c := body.FirstChild; c != nil; c = c.NextSibling {
		html.Render(&b, c)
	}
	return b.String()
}

func findElement(n *html.Node, name string) *html.Node {
	if n.Type == html.ElementNode && n.Data == name && n.Namespace == "" {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findElement(c, name); found != nil {
			return found
		}
	}
	return nil
}

func purifyChildren(n *html.Node) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		switch {
		case c.Type == html.TextNode:
		case c.Type != html.ElementNode:
			// Comments, doctypes and the like aren't allow-listed.
			n.RemoveChild(c)
		case unsafeElement(c):
			n.RemoveChild(c)
		case !allowedTags[strings.ToLower(c.Data)]:
			// The content is kept in its place and sanitized in turn.
			if !forbidContents[strings.ToLower(c.Data)] && c.FirstChild != nil {
				next = c.FirstChild
				for gc := c.FirstChild; gc != nil; {
					following := gc.NextSibling
					c.RemoveChild(gc)
					n.InsertBefore(gc, c)
					gc = following
				}
			}
			n.RemoveChild(c)
		default:
			purifyAttributes(c)
			purifyChildren(c)
		}
		c = next
	}
}

// markupProbe is DOMPurify's ELEMENT_MARKUP_PROBE.
var markupProbe = regexp.MustCompile(`<[/\w!]`)

// unsafeElement is DOMPurify's mutation XSS guard for the raw text
// elements left by the allow-list: a style whose text holds markup.
func unsafeElement(n *html.Node) bool {
	if strings.ToLower(n.Data) != "style" {
		return false
	}
	var text strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			return true
		}
		if c.Type == html.TextNode {
			text.WriteString(c.Data)
		}
	}
	return markupProbe.MatchString(text.String())
}

var (
	dataAttr = regexp.MustCompile(`^data-[\-\w.\x{00B7}-\x{10FFFF}]+$`)
	ariaAttr = regexp.MustCompile(`^aria-[\-\w]+$`)
	// allowedURI is DOMPurify's IS_ALLOWED_URI: known safe schemes, or no
	// scheme at all.
	allowedURI     = regexp.MustCompile(`(?i)^(?:(?:(?:f|ht)tps?|mailto|tel|callto|sms|cid|xmpp|matrix):|[^a-z]|[a-z+.\-]+(?:[^a-z+.\-:]|$))`)
	attrWhitespace = regexp.MustCompile(`[\x{0000}-\x{0020}\x{00A0}\x{1680}\x{180E}\x{2000}-\x{2029}\x{205F}\x{3000}]`)
	// unsafeAttrValue closes comments or raw text elements, which a parser
	// reading the markup again could take for markup.
	unsafeAttrValue = regexp.MustCompile(`(?i)((--!?|])>)|</(style|script|title|xmp|textarea|noscript|iframe|noembed|noframes)`)
)

func purifyAttributes(n *html.Node) {
	tag := strings.ToLower(n.Data)
	kept := n.Attr[:0]
	for _, a := range n.Attr {
		name := a.Key
		if a.Namespace != "" {
			name = a.Namespace + ":" + a.Key
		}
		name = strings.ToLower(name)
		value := a.Val
		if name != "value" {
			value = jsTrim(value)
		}
		if unsafeAttrValue.MatchString(value) || name == "attributename" && strings.Contains(value, "href") ||
			name == "patchsrc" || name == "for" && tag != "label" && tag != "output" ||
			!validAttribute(tag, name, value) {
			continue
		}
		a.Val = value
		kept = append(kept, a)
	}
	n.Attr = kept
}

// validAttribute is DOMPurify's _isValidAttribute.
func validAttribute(tag, name, value string) bool {
	if dataAttr.MatchString(name) || ariaAttr.MatchString(name) {
		return true
	}
	if !allowedAttrs[name] {
		return false
	}
	if uriSafeAttrs[name] || allowedURI.MatchString(attrWhitespace.ReplaceAllString(value, "")) {
		return true
	}
	if (name == "src" || name == "xlink:href" || name == "href") && tag != "script" && strings.HasPrefix(value, "data:") && dataURITags[tag] {
		return true
	}
	return value == ""
}

func set(lists ...string) map[string]bool {
	m := map[string]bool{}
	for _, list := range lists {
		for _, name := range strings.Fields(list) {
			m[strings.ToLower(name)] = true
		}
	}
	return m
}

// DOMPurify's default allow-lists.
var (
	allowedTags = set(
		// HTML
		`a abbr acronym address area article aside audio b bdi bdo big blink blockquote body br button canvas caption
		center cite code col colgroup content data datalist dd decorator del details dfn dialog dir div dl dt element em
		fieldset figcaption figure font footer form h1 h2 h3 h4 h5 h6 head header hgroup hr html i img input ins kbd
		label legend li main map mark marquee menu menuitem meter nav nobr ol optgroup option output p picture pre
		progress q rp rt ruby s samp search section select shadow slot small source spacer span strike strong style sub
		summary sup table tbody td template textarea tfoot th thead time tr track tt u ul var video wbr`,
		// SVG
		`svg a altglyph altglyphdef altglyphitem animatecolor animatemotion animatetransform circle clippath defs desc
		ellipse enterkeyhint exportparts filter font g glyph glyphref hkern image inputmode line lineargradient marker
		mask metadata mpath part path pattern polygon polyline radialgradient rect stop style switch symbol text
		textpath title tref tspan view vkern`,
		// SVG filters
		`feBlend feColorMatrix feComponentTransfer feComposite feConvolveMatrix feDiffuseLighting feDisplacementMap
		feDistantLight feDropShadow feFlood feFuncA feFuncB feFuncG feFuncR feGaussianBlur feImage feMerge feMergeNode
		feMorphology feOffset fePointLight feSpecularLighting feSpotLight feTile feTurbulence`,
		// MathML
		`math menclose merror mfenced mfrac mglyph mi mlabeledtr mmultiscripts mn mo mover mpadded mphantom mroot mrow
		ms mspace msqrt mstyle msub msup msubsup mtable mtd mtext mtr munder munderover mprescripts`,
	)
	allowedAttrs = set(
		// HTML
		`accept action align alt autocapitalize autocomplete autopictureinpicture autoplay background bgcolor border
		capture cellpadding cellspacing checked cite class clear color cols colspan command commandfor controls
		controlslist coords crossorigin datetime decoding default dir disabled disablepictureinpicture
		disableremoteplayback download draggable enctype enterkeyhint exportparts face for headers height hidden high
		href hreflang id inert inputmode integrity ismap kind label lang list loading loop low max maxlength media
		method min minlength multiple muted name nonce noshade novalidate nowrap open optimum part pattern placeholder
		playsinline popover popovertarget popovertargetaction poster preload pubdate radiogroup readonly rel required
		rev reversed role rows rowspan spellcheck scope selected shape size sizes slot span srclang start src srcset
		step style summary tabindex title translate type usemap valign value width wrap xmlns`,
		// SVG
		`accent-height accumulate additive alignment-baseline amplitude ascent attributename attributetype azimuth
		basefrequency baseline-shift begin bias by class clip clippathunits clip-path clip-rule color
		color-interpolation color-interpolation-filters color-profile color-rendering cx cy d dx dy diffuseconstant
		direction display divisor dominant-baseline dur edgemode elevation end exponent fill fill-opacity fill-rule
		filter filterunits flood-color flood-opacity font-family font-size font-size-adjust font-stretch font-style
		font-variant font-weight fx fy g1 g2 glyph-name glyphref gradientunits gradienttransform height href id
		image-rendering in in2 intercept k k1 k2 k3 k4 kerning keypoints keysplines keytimes lang lengthadjust
		letter-spacing kernelmatrix kernelunitlength lighting-color local marker-end marker-mid marker-start
		markerheight markerunits markerwidth maskcontentunits maskunits max mask mask-type media method mode min name
		numoctaves offset operator opacity order orient orientation origin overflow paint-order path pathlength
		patterncontentunits patterntransform patternunits pointer-events points preservealpha preserveaspectratio
		primitiveunits r rx ry radius refx refy repeatcount repeatdur restart result rotate scale seed shape-rendering
		slope specularconstant specularexponent spreadmethod startoffset stddeviation stitchtiles stop-color
		stop-opacity stroke-dasharray stroke-dashoffset stroke-linecap stroke-linejoin stroke-miterlimit
		stroke-opacity stroke stroke-width style surfacescale systemlanguage tabindex tablevalues targetx targety
		transform transform-origin text-anchor text-decoration text-orientation text-rendering textlength type u1 u2
		unicode values vector-effect viewbox visibility version vert-adv-y vert-origin-x vert-origin-y width
		word-spacing wrap writing-mode xchannelselector ychannelselector x x1 x2 xmlns y y1 y2 z zoomandpan`,
		// MathML
		`accent accentunder align bevelled close columnalign columnlines columnspacing columnspan denomalign depth dir
		display displaystyle encoding fence frame height href id largeop length linethickness lquote lspace
		mathbackground mathcolor mathsize mathvariant maxsize minsize movablelimits notation numalign open rowalign
		rowlines rowspacing rowspan rspace rquote scriptlevel scriptminsize scriptsizemultiplier selection separator
		separators stretchy subscriptshift supscriptshift symmetric voffset width xmlns`,
		// XML
		`xlink:href xml:id xlink:title xml:space xmlns:xlink`,
	)
	// forbidContents are dropped with their content when not allowed.
	forbidContents = set(`annotation-xml audio colgroup desc foreignobject head iframe math mi mn mo ms mtext noembed
		noframes noscript plaintext script selectedcontent style svg template thead title video xmp`)
	// uriSafeAttrs take any value.
	uriSafeAttrs = set(`alt class for id label name pattern placeholder role summary title value style xmlns`)
	// dataURITags may load a data: URL.
	dataURITags = set(`audio video img source image track`)
)
