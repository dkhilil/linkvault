package pageclean

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/dkhilil/linkvault/apps/server/internal/adblock"
	"github.com/dkhilil/linkvault/apps/server/internal/browser"
)

// Ads are hidden with what the lists name, without blocking anything on the
// network: requests aren't intercepted, since some sites refuse any browser
// that does that. Before each capture, each frame gets a stylesheet hiding
// the elements the lists name, and the page loses the elements whose
// resource the lists would block. The stylesheet is part of the document, so
// the single-file copy hides the same elements.

const (
	// maxFrames is how many frames besides the page itself get ads hidden,
	// since a page can keep adding them.
	maxFrames = 100
	// maxKeys bounds the classes and ids read from a document.
	maxKeys = 5000
	// maxElements bounds the resources looked at in the page.
	maxElements = 5000
)

// keysJS reads what generic hiding filters need: the document's address and
// the classes and ids its elements have.
var keysJS = `(() => {
	const classes = new Set(), ids = new Set();
	for (const el of document.querySelectorAll("[id], [class]")) {
		if (el.id && ids.size < ` + strconv.Itoa(maxKeys) + `) ids.add(el.id);
		for (const c of el.classList) if (classes.size < ` + strconv.Itoa(maxKeys) + `) classes.add(c);
	}
	return { url: location.href, classes: [...classes], ids: [...ids] };
})()`

// hideJS puts the selectors the browser understands in the document's own
// stylesheet, replacing what an earlier call put there. Each rule is
// separate, so a selector the browser doesn't know only loses its own.
const hideJS = `((selectors) => {
	const valid = selectors.filter((s) => {
		try {
			return CSS.supports("selector(" + s + ")");
		} catch {
			return false;
		}
	});
	let style = document.querySelector("style[data-linkvault-hidden-ads]");
	if (!style) {
		style = document.createElement("style");
		style.setAttribute("data-linkvault-hidden-ads", "");
		(document.head || document.documentElement).appendChild(style);
	}
	style.textContent = valid.map((s) => s + "{display:none!important}").join("\n");
	return valid.length;
})`

// resourcesSelector are the elements that load a resource.
const resourcesSelector = `script[src], iframe[src], frame[src], img, source[src], video[src], audio[src], embed[src], object[data], link[href]`

// resourcesJS reads the resources of the page's elements, in the lists'
// terms: stylesheets, preloads and icons of <link>, the rest by tag.
var resourcesJS = `(() => {
	const rels = ["stylesheet", "preload", "modulepreload", "prefetch", "icon"];
	const preloadTypes = { image: "image", script: "script", style: "stylesheet", font: "font" };
	const resources = [];
	const seen = new Set();
	for (const el of document.querySelectorAll("` + resourcesSelector + `")) {
		if (resources.length >= ` + strconv.Itoa(maxElements) + `) break;
		// Such as a <link> inside an SVG
		if (!(el instanceof HTMLElement)) continue;
		let url = "";
		let type = "other";
		const tag = el.tagName.toLowerCase();
		if (tag === "script") {
			url = el.src;
			type = "script";
		} else if (tag === "iframe" || tag === "frame") {
			url = el.src;
			type = "subdocument";
		} else if (tag === "img") {
			url = el.currentSrc || el.src;
			type = "image";
		} else if (tag === "link") {
			const rel = el.rel.toLowerCase().split(/\s+/);
			if (!rel.some((r) => rels.includes(r))) continue;
			url = el.href;
			if (rel.includes("stylesheet")) type = "stylesheet";
			else if (rel.includes("modulepreload")) type = "script";
			else type = preloadTypes[el.as] ?? "other";
		} else if (tag === "object") {
			url = el.data;
			type = "object";
		} else {
			url = el.src;
			type = "media";
		}
		if (!/^https?:/.test(url) || seen.has(url)) continue;
		seen.add(url);
		resources.push({ url, type });
	}
	return resources;
})()`

// removeJS takes out the elements loading one of the given URLs and says
// how many it took out.
const removeJS = `((ads) => {
	const urls = new Set(ads);
	let removed = 0;
	for (const el of document.querySelectorAll("` + resourcesSelector + `")) {
		if (!(el instanceof HTMLElement)) continue;
		const url = el.currentSrc || el.src || el.href || el.data;
		if (url && urls.has(url)) {
			el.remove();
			removed++;
		}
	}
	return removed;
})`

var resourceTypes = map[string]adblock.ResourceType{
	"script":      adblock.Script,
	"subdocument": adblock.Subdocument,
	"image":       adblock.Image,
	"stylesheet":  adblock.Stylesheet,
	"font":        adblock.Font,
	"object":      adblock.Object,
	"media":       adblock.Media,
	"other":       adblock.Other,
}

func isWebURL(url string) bool {
	return strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://")
}

// HideAds hides the ads of the page and its frames, and takes the elements
// loading them out of the page: ad frames and images, so they're not in the
// screenshot or PDF, and ad scripts and styles, since monolith downloads
// everything the page's HTML still names. A page the lists leave alone (an
// ad company's own site) is left as it is.
func HideAds(ctx context.Context, page *browser.Page, e *adblock.Engine) {
	frames, err := page.Frames(ctx)
	if err != nil || len(frames) == 0 {
		return
	}
	keys, ok := readKeys(ctx, page, frames[0].ID)
	if !ok {
		return
	}
	top := e.Page(keys.URL)
	if top.Allowed() {
		return
	}
	hide(ctx, page, frames[0].ID, top, keys)
	for _, f := range frames[1:min(len(frames), maxFrames+1)] {
		if keys, ok := readKeys(ctx, page, f.ID); ok && isWebURL(keys.URL) {
			hide(ctx, page, f.ID, e.Page(keys.URL), keys)
		}
	}
	removeAdElements(ctx, page, top, frames[0].ID)
}

// documentKeys are what keysJS reads.
type documentKeys struct {
	URL     string   `json:"url"`
	Classes []string `json:"classes"`
	IDs     []string `json:"ids"`
}

func readKeys(ctx context.Context, page *browser.Page, frameID string) (documentKeys, bool) {
	ctx, cancel := context.WithTimeout(ctx, evaluateTimeout)
	defer cancel()
	var keys documentKeys
	err := page.EvaluateInFrame(ctx, frameID, keysJS, &keys)
	return keys, err == nil
}

// hide gives a frame's document the stylesheet hiding what the lists name.
func hide(ctx context.Context, page *browser.Page, frameID string, p *adblock.Page, keys documentKeys) {
	selectors := p.HideSelectors(keys.Classes, keys.IDs)
	if len(selectors) == 0 {
		return
	}
	arg, err := json.Marshal(selectors)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, evaluateTimeout)
	defer cancel()
	page.EvaluateInFrame(ctx, frameID, hideJS+"("+string(arg)+")", nil)
}

func removeAdElements(ctx context.Context, page *browser.Page, top *adblock.Page, frameID string) {
	ctx, cancel := context.WithTimeout(ctx, evaluateTimeout)
	defer cancel()
	var found []struct {
		URL  string `json:"url"`
		Type string `json:"type"`
	}
	if page.EvaluateInFrame(ctx, frameID, resourcesJS, &found) != nil {
		return
	}
	var ads []string
	for _, r := range found {
		if top.IsAd(r.URL, resourceTypes[r.Type]) {
			ads = append(ads, r.URL)
		}
	}
	if len(ads) == 0 {
		return
	}
	arg, err := json.Marshal(ads)
	if err != nil {
		return
	}
	page.EvaluateInFrame(ctx, frameID, removeJS+"("+string(arg)+")", nil)
}
