package adblock

import (
	"bufio"
	"net/url"
	"slices"
	"strings"
)

// Engine answers from the lists it was built from. It's read-only, so pages
// can share it.
type Engine struct {
	blocks, important, exceptions, switches networkIndex
	// allowPages are the exceptions for whole pages ($document).
	allowPages networkIndex

	// Generic hiding filters by the id or class they need, and those that
	// need none.
	keyed   map[string][]*cosmeticFilter
	unkeyed []*cosmeticFilter
	// specific are the site-specific hiding filters by site (see
	// domainKeys); unhide the exceptions by site, and unhideEverywhere the
	// selectors never to hide.
	specific         map[string][]*cosmeticFilter
	unhide           map[string][]*cosmeticFilter
	unhideEverywhere map[string]bool
}

// networkIndex finds the filters that may match a URL by its tokens.
type networkIndex struct {
	byToken map[string][]*networkFilter
	// untokenized are checked against every URL.
	untokenized []*networkFilter
}

func (ix *networkIndex) match(r *request, tokens []string) *networkFilter {
	for _, t := range tokens {
		for _, f := range ix.byToken[t] {
			if f.matches(r) {
				return f
			}
		}
	}
	for _, f := range ix.untokenized {
		if f.matches(r) {
			return f
		}
	}
	return nil
}

// envTrue are the conditions of the lists' !#if directives that hold here: a
// desktop Chromium, without uBlock Origin's HTML filtering, so the lists'
// fallbacks for it apply.
var envTrue = map[string]bool{"true": true, "env_chromium": true}

// New builds an engine from the text of filter lists.
func New(lists ...string) *Engine {
	type parsed struct {
		f   *networkFilter
		raw string
	}
	var network []parsed
	var cosmetic []*cosmeticFilter
	cancelled := map[string]bool{}
	for _, list := range lists {
		// Lines of skipped !#if blocks, nested ones included.
		var active []bool
		scanner := bufio.NewScanner(strings.NewReader(list))
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			switch {
			case strings.HasPrefix(line, "!#if "):
				active = append(active, condition(strings.TrimPrefix(line, "!#if ")))
				continue
			case strings.HasPrefix(line, "!#else") && len(active) > 0:
				active[len(active)-1] = !active[len(active)-1]
				continue
			case strings.HasPrefix(line, "!#endif") && len(active) > 0:
				active = active[:len(active)-1]
				continue
			}
			if slices.Contains(active, false) || line == "" || line[0] == '!' || line[0] == '[' {
				continue
			}
			if at, sep := cosmeticSeparator(line); at >= 0 {
				if f, ok := parseCosmetic(line, at, sep); ok {
					cosmetic = append(cosmetic, f)
				}
				continue
			}
			f, badfilter, ok := parseNetwork(line)
			if badfilter != "" {
				cancelled[badfilter] = true
			}
			if ok {
				network = append(network, parsed{f, line})
			}
		}
	}

	// Each filter goes under its least common token, so the URLs it's
	// checked against are few.
	counts := map[string]int{}
	for _, p := range network {
		for _, t := range p.f.tokens() {
			counts[t]++
		}
	}
	e := &Engine{
		blocks:           networkIndex{byToken: map[string][]*networkFilter{}},
		important:        networkIndex{byToken: map[string][]*networkFilter{}},
		exceptions:       networkIndex{byToken: map[string][]*networkFilter{}},
		switches:         networkIndex{byToken: map[string][]*networkFilter{}},
		allowPages:       networkIndex{byToken: map[string][]*networkFilter{}},
		keyed:            map[string][]*cosmeticFilter{},
		specific:         map[string][]*cosmeticFilter{},
		unhide:           map[string][]*cosmeticFilter{},
		unhideEverywhere: map[string]bool{},
	}
	for _, p := range network {
		if cancelled[p.raw] {
			continue
		}
		ix := &e.blocks
		switch {
		case p.f.elemhide || p.f.generichide || p.f.specifichide:
			ix = &e.switches
		case p.f.exception && p.f.types == Document:
			ix = &e.allowPages
		case p.f.exception:
			ix = &e.exceptions
		case p.f.important:
			ix = &e.important
		}
		token, best := "", 0
		for _, t := range p.f.tokens() {
			if token == "" || counts[t] < best {
				token, best = t, counts[t]
			}
		}
		if token == "" {
			ix.untokenized = append(ix.untokenized, p.f)
		} else {
			ix.byToken[token] = append(ix.byToken[token], p.f)
		}
	}
	for _, f := range cosmetic {
		switch {
		case f.exception && f.domains == nil:
			e.unhideEverywhere[f.selector] = true
		case f.exception:
			for _, d := range f.domains.include {
				e.unhide[d] = append(e.unhide[d], f)
			}
		case f.domains == nil || len(f.domains.include) == 0:
			if k := f.key(); k != "" {
				e.keyed[k] = append(e.keyed[k], f)
			} else {
				e.unkeyed = append(e.unkeyed, f)
			}
		default:
			for _, d := range f.domains.include {
				e.specific[d] = append(e.specific[d], f)
			}
		}
	}
	return e
}

// condition evaluates an !#if expression: names joined with !, && and ||,
// grouped with parentheses.
func condition(expr string) bool {
	c := &conditionParser{s: strings.ReplaceAll(expr, " ", "")}
	return c.or()
}

type conditionParser struct {
	s string
	i int
}

func (c *conditionParser) or() bool {
	v := c.and()
	for strings.HasPrefix(c.s[c.i:], "||") {
		c.i += 2
		v = c.and() || v
	}
	return v
}

func (c *conditionParser) and() bool {
	v := c.unary()
	for strings.HasPrefix(c.s[c.i:], "&&") {
		c.i += 2
		v = c.unary() && v
	}
	return v
}

func (c *conditionParser) unary() bool {
	if c.i < len(c.s) && c.s[c.i] == '!' {
		c.i++
		return !c.unary()
	}
	if c.i < len(c.s) && c.s[c.i] == '(' {
		c.i++
		v := c.or()
		if c.i < len(c.s) && c.s[c.i] == ')' {
			c.i++
		}
		return v
	}
	start := c.i
	for c.i < len(c.s) && !strings.ContainsRune("!()&|", rune(c.s[c.i])) {
		c.i++
	}
	return envTrue[c.s[start:c.i]]
}

// Page is what the lists say about one page (a frame's document).
type Page struct {
	e      *Engine
	source *source
	// allowed: the lists leave the page alone, as an ad company's own site
	// or one an exception lets through whole.
	allowed bool
	// What element hiding the page gets.
	noGeneric, noSpecific bool
}

// Page reads what the lists say about the page at pageURL.
func (e *Engine) Page(pageURL string) *Page {
	p := &Page{e: e}
	r, ok := newRequest(pageURL, Document, nil)
	if !ok {
		p.allowed = true
		return p
	}
	p.source = r.source
	tokens := urlTokens(r.lower)
	// @@||site^$document lets a whole page through, and an ad company's
	// own site is on the lists itself: left as it is, it keeps its own
	// styles, images and scripts.
	if e.allowPages.match(r, tokens) != nil ||
		e.important.match(r, tokens) != nil || e.blocks.match(r, tokens) != nil && e.exceptions.match(r, tokens) == nil {
		p.allowed = true
		return p
	}
	// Each switch of the exceptions matching the page counts, however many
	// there are.
	for _, t := range tokens {
		for _, f := range e.switches.byToken[t] {
			p.applySwitch(f, r)
		}
	}
	for _, f := range e.switches.untokenized {
		p.applySwitch(f, r)
	}
	return p
}

func (p *Page) applySwitch(f *networkFilter, r *request) {
	if !f.matches(r) {
		return
	}
	if f.elemhide {
		p.noGeneric, p.noSpecific = true, true
	}
	p.noGeneric = p.noGeneric || f.generichide
	p.noSpecific = p.noSpecific || f.specifichide
}

// Allowed tells a page the lists leave alone: nothing on it is an ad.
func (p *Page) Allowed() bool { return p.allowed }

// IsAd tells whether the lists block resourceURL, loaded as typ by the page.
func (p *Page) IsAd(resourceURL string, typ ResourceType) bool {
	if p.allowed {
		return false
	}
	r, ok := newRequest(resourceURL, typ, p.source)
	if !ok {
		return false
	}
	tokens := urlTokens(r.lower)
	if p.e.important.match(r, tokens) != nil {
		return true
	}
	return p.e.blocks.match(r, tokens) != nil && p.e.exceptions.match(r, tokens) == nil
}

// HideSelectors are the selectors of the elements to hide on the page,
// given the classes and ids its elements have: generic filters are only
// used where an element has the class or id they need.
func (p *Page) HideSelectors(classes, ids []string) []string {
	if p.allowed {
		return nil
	}
	host, entity := p.source.host, p.source.entityHost
	keys := domainKeys(host)
	unhidden := map[string]bool{}
	for _, k := range keys {
		for _, f := range p.e.unhide[k] {
			if f.domains.matches(host, entity) {
				unhidden[f.selector] = true
			}
		}
	}
	seen := map[string]bool{}
	var out []string
	add := func(f *cosmeticFilter) {
		s := f.selector
		if seen[s] || unhidden[s] || p.e.unhideEverywhere[s] || f.domains != nil && !f.domains.matches(host, entity) {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	if !p.noGeneric {
		for _, f := range p.e.unkeyed {
			add(f)
		}
		for _, c := range classes {
			for _, f := range p.e.keyed["."+c] {
				add(f)
			}
		}
		for _, id := range ids {
			for _, f := range p.e.keyed["#"+id] {
				add(f)
			}
		}
	}
	if !p.noSpecific {
		for _, k := range keys {
			for _, f := range p.e.specific[k] {
				add(f)
			}
		}
	}
	return out
}

// newRequest reads a request for rawURL; source nil makes it a page's own
// request (its own source). ok is false for a URL without a hostname.
func newRequest(rawURL string, typ ResourceType, src *source) (*request, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return nil, false
	}
	host := strings.ToLower(u.Hostname())
	lower := strings.ToLower(rawURL)
	scheme := strings.Index(lower, "://")
	if scheme < 0 {
		return nil, false
	}
	start := strings.Index(lower[scheme+3:], host)
	if start < 0 {
		return nil, false
	}
	start += scheme + 3
	r := &request{
		url: rawURL, lower: lower,
		hostStart: start, hostEnd: start + len(host),
		host: host, site: site(host), typ: typ, source: src,
	}
	if src == nil {
		r.source = &source{host: host, site: r.site, entityHost: entityHost(host)}
	}
	return r, true
}
