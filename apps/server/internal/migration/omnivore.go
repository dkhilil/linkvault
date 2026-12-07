package migration

import (
	"context"
	"errors"
)

// importOmnivore is importFromOmnivore.ts: the items of an Omnivore export
// (the web app joins the metadata files of its zip into one JSON array)
// into a new "Omnivore Imports" collection, oldest first.
func (h *Handler) importOmnivore(ctx context.Context, userID int, raw any) (result, error) {
	backup, err := entriesWithURL(raw)
	if err != nil {
		return result{}, err
	}
	total := float64(len(backup))
	if passed, err := h.passedLimit(ctx, userID, total); err != nil || passed {
		return tooMany, err
	}

	added := 0
	stopped := func(err error) (result, error) { return stop("Omnivore", added, total, err) }

	collectionID, err := h.createCollection(ctx, userID, newCollection{name: "Omnivore Imports"})
	if err != nil {
		return stopped(err)
	}
	sorted, err := oldestFirst(backup, h.Now(), datedBy("savedAt"))
	if err != nil {
		return stopped(err)
	}
	for _, item := range sorted {
		url, ok := validURL(item)
		if !ok {
			continue
		}
		l := newLink{collectionID: collectionID, order: collectionOrderStep, url: &url}
		name, err := trimmedText(item, "title", 254)
		if err != nil {
			return stopped(err)
		}
		description, err := trimmedText(item, "description", 2047)
		if err != nil {
			return stopped(err)
		}
		// item.thumbnail || ""
		image := ""
		if thumbnail, _ := get(item, "thumbnail"); truthy(thumbnail) {
			s, ok := thumbnail.(string)
			if !ok {
				return stopped(errors.New("Invalid value for argument `image`: expected a string"))
			}
			image = s
		}
		l.name, l.description, l.image = &name, &description, &image
		if l.importDate, err = dateField(item, "savedAt"); err != nil {
			return stopped(err)
		}

		// item.labels && item.labels.length > 0 ? item.labels.map(...) : no tags
		labels, _ := get(item, "labels")
		if truthy(labels) {
			length, _ := get(labels, "length")
			if toNumber(length) > 0 {
				if l.tags, err = tagNames(labels, 49); err != nil {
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
