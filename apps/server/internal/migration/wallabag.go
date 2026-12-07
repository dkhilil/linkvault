package migration

import (
	"context"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/validate"
)

// importWallabag is importFromWallabag.ts: a Wallabag JSON export into a new
// "Imports" collection, oldest entry first; starred entries are pinned.
func (h *Handler) importWallabag(ctx context.Context, userID int, raw any) (result, error) {
	backup, err := entriesWithURL(raw)
	if err != nil {
		return result{}, err
	}
	total := float64(len(backup))
	if passed, err := h.passedLimit(ctx, userID, total); err != nil || passed {
		return tooMany, err
	}

	added := 0
	stopped := func(err error) (result, error) { return stop("Wallabag", added, total, err) }

	collectionID, err := h.createCollection(ctx, userID, newCollection{name: "Imports"})
	if err != nil {
		return stopped(err)
	}
	sorted, err := oldestFirst(backup, h.Now(), datedBy("created_at"))
	if err != nil {
		return stopped(err)
	}
	for _, link := range sorted {
		url, ok := validURL(link)
		if !ok {
			continue
		}
		l := newLink{collectionID: collectionID, order: collectionOrderStep, url: &url}
		starred, _ := get(link, "is_starred")
		l.pinned = truthy(starred)
		name, err := trimmedText(link, "title", 254)
		if err != nil {
			return stopped(err)
		}
		content, err := trimmedText(link, "content", 2047)
		if err != nil {
			return stopped(err)
		}
		l.name, l.textContent = &name, &content
		if l.importDate, err = dateField(link, "created_at"); err != nil {
			return stopped(err)
		}

		// link.tags && link.tags[0] ? link.tags.map(...) : no tags
		tags, _ := get(link, "tags")
		if truthy(tags) {
			first, _ := at(tags, 0)
			if truthy(first) {
				if l.tags, err = tagNames(tags, 49); err != nil {
					return stopped(err)
				}
			}
		}

		if _, err := h.createLink(ctx, userID, l); err != nil {
			return stopped(err)
		}
		added++
	}
	return success, nil
}

// entriesWithURL is JSON.parse(rawData).filter((e) => e.url).
func entriesWithURL(raw any) ([]any, error) {
	data, err := parseJSON(jsString(raw))
	if err != nil {
		return nil, err
	}
	list, ok := data.([]any)
	if !ok {
		return nil, typeError("data.filter is not a function")
	}
	var entries []any
	for _, e := range list {
		url, err := get(e, "url")
		if err != nil {
			return nil, err
		}
		if truthy(url) {
			entries = append(entries, e)
		}
	}
	return entries, nil
}

// datedBy dates an entry by field: new Date(entry[field]) when it's truthy,
// undated when not.
func datedBy(field string) func(any) (float64, bool, error) {
	return func(entry any) (float64, bool, error) {
		v, _ := get(entry, field)
		if !truthy(v) {
			return 0, false, nil
		}
		return newDate(v), true, nil
	}
}

// dateField is the import date of an entry dated by field, nil for none.
func dateField(entry any, field string) (*time.Time, error) {
	ms, dated, _ := datedBy(field)(entry)
	if !dated {
		return nil, nil
	}
	return importDate(ms)
}

// validURL is the entry's url, trimmed and cut to 2047, when
// `new URL(entry.url.trim())` takes it; the entries for which it throws are
// skipped.
func validURL(entry any) (string, bool) {
	url, _ := get(entry, "url")
	s, ok := url.(string)
	if !ok || !validate.CanParseURL(jsTrim(s)) {
		return "", false
	}
	return shortenText(jsTrim(s), 2047), true
}

// trimmedText is shortenText(entry[field]?.trim(), length) || "".
func trimmedText(entry any, field string, length int) (string, error) {
	v, _ := get(entry, field)
	t, err := optionalTrim(v)
	if err != nil {
		return "", err
	}
	return stringOr(shorten(t, length), ""), nil
}

// tagNames is list.map((tag) => shortenText(tag?.trim(), length)) as tag
// names; a missing name is refused, as Prisma did.
func tagNames(list any, length int) ([]string, error) {
	items, ok := list.([]any)
	if !ok {
		return nil, typeError("tags.map is not a function")
	}
	names := make([]string, 0, len(items))
	for _, item := range items {
		t, err := optionalTrim(item)
		if err != nil {
			return nil, err
		}
		name, ok := shorten(t, length).(string)
		if !ok {
			return nil, typeError("Argument `name` is missing.")
		}
		names = append(names, name)
	}
	return names, nil
}
