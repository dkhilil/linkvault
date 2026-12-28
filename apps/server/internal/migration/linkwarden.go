package migration

import (
	"context"

	"github.com/dkhilil/linkvault/apps/server/internal/validate"
)

// importLinkwarden is importFromLinkwarden.ts: a backup from GET
// /api/v1/migration. Collections are created in the order the backup lists
// them (without their nesting), then the links of all of them oldest first,
// each collection numbering its links one step apart, and then the chats a
// LinkVault backup has. ids records which rows the backup's collections and
// links became.
func (h *Handler) importLinkwarden(ctx context.Context, userID int, raw any, ids *ImportedIDs) (result, error) {
	data, err := parseJSON(jsString(raw))
	if err != nil {
		return result{}, err
	}
	collections, err := get(data, "collections")
	if err != nil {
		return result{}, err
	}
	list, ok := collections.([]any)
	if !ok {
		return result{}, typeError("data.collections.forEach is not a function")
	}
	var total any = 0.0
	for _, c := range list {
		links, err := get(c, "links")
		if err != nil {
			return result{}, err
		}
		length, err := get(links, "length")
		if err != nil {
			return result{}, err
		}
		total = add(total, length)
	}

	if passed, err := h.passedLimit(ctx, userID, total); err != nil || passed {
		return tooMany, err
	}

	added := 0
	stopped := func(err error) (result, error) { return stop("Linkwarden", added, total, err) }

	type entry struct {
		link         any
		collectionID int
	}
	var entries []entry
	for _, e := range list {
		name, err := get(e, "name")
		if err != nil {
			return stopped(err)
		}
		trimmed, err := trim(name)
		if err != nil {
			return stopped(err)
		}
		c := newCollection{name: shortenText(trimmed, 254)}
		for _, field := range []struct {
			key    string
			length int
			to     **string
		}{{"description", 254, &c.description}, {"color", 50, &c.color}} {
			v, _ := get(e, field.key)
			t, err := optionalTrim(v)
			if err != nil {
				return stopped(err)
			}
			if s, ok := shorten(t, field.length).(string); ok {
				*field.to = &s
			}
		}
		id, err := h.createCollection(ctx, userID, c)
		if err != nil {
			return stopped(err)
		}
		ids.collection(e, id)
		links, _ := get(e, "links")
		items, err := iterate(links)
		if err != nil {
			return stopped(err)
		}
		for _, link := range items {
			entries = append(entries, entry{link, id})
		}
	}

	// new Date(link.importDate || link.createdAt)
	dateOf := func(link any) (float64, error) {
		v, err := get(link, "importDate")
		if err != nil {
			return 0, err
		}
		if !truthy(v) {
			v, _ = get(link, "createdAt")
		}
		return newDate(v), nil
	}
	sorted, err := oldestFirst(entries, h.Now(), func(e entry) (float64, bool, error) {
		ms, err := dateOf(e.link)
		return ms, true, err
	})
	if err != nil {
		return stopped(err)
	}

	// The collections were just created, so their links are numbered as
	// they are read.
	orders := map[int]float64{}
	pins, _ := get(data, "pinnedLinks")
	for _, e := range sorted {
		url, _ := get(e.link, "url")
		if truthy(url) {
			if s, ok := url.(string); !ok || !validate.CanParseURL(jsTrim(s)) {
				continue
			}
		}
		order := orders[e.collectionID] + collectionOrderStep

		l := newLink{collectionID: e.collectionID, order: order}
		fields := []struct {
			key    string
			length int
			to     **string
		}{{"url", 2047, &l.url}, {"name", 254, &l.name}, {"description", 254, &l.description}}
		for _, field := range fields {
			v, _ := get(e.link, field.key)
			t, err := optionalTrim(v)
			if err != nil {
				return stopped(err)
			}
			if s, ok := shorten(t, field.length).(string); ok {
				*field.to = &s
			}
		}
		ms, _ := dateOf(e.link)
		if l.importDate, err = importDate(ms); err != nil {
			return stopped(err)
		}
		tags, _ := get(e.link, "tags")
		tagList, ok := tags.([]any)
		if !ok {
			return stopped(typeError("link.tags.map is not a function"))
		}
		for _, tag := range tagList {
			name, err := get(tag, "name")
			if err != nil {
				return stopped(err)
			}
			t, err := optionalTrim(name)
			if err != nil {
				return stopped(err)
			}
			// Looked up by the name it's created with, so names that differ
			// only by spaces around them find the same tag.
			s, ok := shorten(t, 49).(string)
			if !ok {
				return stopped(typeError("Argument `name` is missing."))
			}
			l.tags = append(l.tags, s)
		}

		id, err := h.createLink(ctx, userID, l)
		if err != nil {
			return stopped(err)
		}
		ids.link(e.link, id)
		orders[e.collectionID] = order
		added++

		// data?.pinnedLinks.some((pinnedLink) => pinnedLink.url === newLink.url)
		pinList, ok := pins.([]any)
		if !ok {
			return stopped(typeError("data.pinnedLinks.some is not a function"))
		}
		for _, p := range pinList {
			pinURL, err := get(p, "url")
			if err != nil {
				return stopped(err)
			}
			if sameURL(pinURL, l.url) {
				if err := h.pin(ctx, userID, id); err != nil {
					return stopped(err)
				}
				break
			}
		}
	}
	if err := h.importChats(ctx, userID, data, ids); err != nil {
		return stopped(err)
	}
	return success, nil
}

// sameURL is v === url for a link's stored url (nil for none).
func sameURL(v any, url *string) bool {
	if url == nil {
		return v == nil
	}
	s, ok := v.(string)
	return ok && s == *url
}

// iterate is what `for (const x of v)` goes through: an array's items or a
// string's characters.
func iterate(v any) ([]any, error) {
	switch v := v.(type) {
	case []any:
		return v, nil
	case string:
		var chars []any
		for i := 0; i < len(v); {
			_, size := decodeWTF8(v[i:])
			chars = append(chars, v[i:i+size])
			i += size
		}
		return chars, nil
	}
	return nil, typeError(jsString(v) + " is not iterable")
}
