package chat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// neighbourPassages is how many of the nearest passages are looked at,
	// and neighbourLinks how many of their links vote for a collection.
	neighbourPassages, neighbourLinks = 80, 10
	// The nearest filed links agree with the model's collection when at
	// least agreeLinks of them are in it and its vote is at least
	// agreeShare of the leading collection's. Collections often overlap (a
	// "Python" under two parents), so the model's pick needn't lead.
	agreeLinks, agreeShare = 2, 0.5
	// sureTagLinks is how many of the nearest links' tags count as sure.
	sureTagLinks = 3
	// maxSuggested is how many collections and tags are suggested.
	maxSuggested = 4
	// maxListed bounds the collections and tags put in front of the model.
	maxListed = 600
	// pageExcerpt is how much page text the model and the embedding read.
	pageExcerpt = 2000
	// Each collection is shown to the model with up to exampleTitles titles
	// of its links, each cut to exampleLength. Names like "!!_temp" or
	// "Bookmarks" say little; on 300 filed links the examples raised the
	// model's right first picks from 43% to 53%, and the links it could
	// file on its own from 33% to 43%, with fewer of them wrong.
	exampleTitles, exampleLength = 4, 80
)

// Suggestion is where a link could be filed: the owner's collections best
// first and their tags that fit it.
type Suggestion struct {
	Collections []SuggestedCollection `json:"collections"`
	Tags        []SuggestedTag        `json:"tags"`
	// Clear is the model and the nearest filed links agreeing on the first
	// collection, with the model sure of it: the link may be filed there
	// without asking.
	Clear bool `json:"clear"`
	// What Clear was decided from, for the log.
	modelPick, modelSure, nearestAgree bool
}

type SuggestedCollection struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	// Path is the collection with its parents, "Travel / Estonia".
	Path string `json:"path"`
}

type SuggestedTag struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	// Sure is the tag also being on one of the few nearest filed links;
	// filing automatically adds only these.
	Sure bool `json:"sure"`
}

// target is a collection a link may be filed into.
type target struct {
	ID         int
	Name, Path string
}

// suggest finds where the page described by l belongs among the
// collections ownerID owns (other than Unorganized), leaving out link
// exclude (the link itself, 0 for a page not saved yet) and collection
// sortingOut (a catch-all its links are being sorted out of, 0 for none),
// which is never suggested and whose links neither vote nor serve as
// examples: they say nothing about where a link belongs.
func suggest(ctx context.Context, pool *pgxpool.Pool, provider *Provider, ownerID, exclude, sortingOut int, l linkText) (Suggestion, error) {
	targets, err := ownTargets(ctx, pool, ownerID)
	if err != nil {
		return Suggestion{}, err
	}
	targets = slices.DeleteFunc(targets, func(t target) bool { return t.ID == sortingOut })
	if len(targets) == 0 {
		return Suggestion{}, nil
	}
	tags, err := ownTags(ctx, pool, ownerID)
	if err != nil {
		return Suggestion{}, err
	}
	byID := make(map[int]target, len(targets))
	ids := make([]int, len(targets))
	for i, t := range targets {
		byID[t.ID], ids[i] = t, t.ID
	}

	vectors, err := provider.Embed(ctx, []string{l.query()})
	if err != nil {
		return Suggestion{}, err
	}
	votes, neighbourTags, err := neighbours(ctx, pool, vectorLiteral(vectors[0]), ids, exclude)
	if err != nil {
		return Suggestion{}, err
	}

	examples, err := collectionExamples(ctx, pool, ids, exclude)
	if err != nil {
		return Suggestion{}, err
	}
	pick, err := askModel(ctx, provider, targets, examples, tags, l)
	if errors.Is(err, ErrBadAnswer) {
		// The neighbours' collections alone, never clear.
		slog.Warn("the model's collection choice was unreadable", "error", err)
		pick = modelPick{}
	} else if err != nil {
		return Suggestion{}, err
	}

	var s Suggestion
	seen := map[int]bool{}
	add := func(id int) {
		if t, ok := byID[id]; ok && !seen[id] && len(s.Collections) < maxSuggested {
			seen[id] = true
			s.Collections = append(s.Collections, SuggestedCollection{ID: t.ID, Name: t.Name, Path: t.Path})
		}
	}
	add(pick.Collection)
	for _, id := range pick.Alternatives {
		add(id)
	}
	for _, v := range votes {
		add(v.collection)
	}

	_, known := byID[pick.Collection]
	s.modelPick, s.modelSure, s.nearestAgree = known, pick.Sure, agree(votes, pick.Collection)
	s.Clear = s.modelPick && s.modelSure && s.nearestAgree

	tagID := make(map[string]int, len(tags))
	for _, t := range tags {
		tagID[strings.ToLower(t.Name)] = t.ID
	}
	names := make(map[int]string, len(tags))
	for _, t := range tags {
		names[t.ID] = t.Name
	}
	for _, name := range pick.Tags {
		id, ok := tagID[strings.ToLower(strings.TrimSpace(name))]
		if !ok || slices.ContainsFunc(s.Tags, func(t SuggestedTag) bool { return t.ID == id }) || len(s.Tags) == maxSuggested {
			continue
		}
		s.Tags = append(s.Tags, SuggestedTag{ID: id, Name: names[id], Sure: neighbourTags[id]})
	}
	if s.Collections == nil {
		s.Collections = []SuggestedCollection{}
	}
	if s.Tags == nil {
		s.Tags = []SuggestedTag{}
	}
	return s, nil
}

// query is what is embedded to find the page's neighbours: its details
// without a collection (a new link's is Unorganized, which says nothing
// about it) and the start of its text.
func (l linkText) query() string {
	l.Collection, l.Tags = "", nil
	q := l.details()
	if text := excerpt(l.Text, pageExcerpt); text != "" {
		q += "\n\n" + text
	}
	return q
}

func excerpt(text string, n int) string {
	text = strings.TrimSpace(text)
	if r := []rune(text); len(r) > n {
		return string(r[:n])
	}
	return text
}

// ownTargets are the collections ownerID owns with their paths, except the
// top-level Unorganized, where links wait to be filed.
func ownTargets(ctx context.Context, pool *pgxpool.Pool, ownerID int) ([]target, error) {
	rows, err := pool.Query(ctx, `
		WITH RECURSIVE tree AS (
			SELECT id, name, "parentId", name AS path FROM "Collection" WHERE "ownerId" = $1 AND "parentId" IS NULL
			UNION ALL
			SELECT c.id, c.name, c."parentId", tree.path || ' / ' || c.name
			FROM "Collection" c JOIN tree ON c."parentId" = tree.id
			WHERE c."ownerId" = $1
		)
		SELECT id, name, path FROM tree
		WHERE NOT (name = 'Unorganized' AND "parentId" IS NULL)
		ORDER BY path, id
		LIMIT $2`, ownerID, maxListed)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (target, error) {
		var t target
		err := row.Scan(&t.ID, &t.Name, &t.Path)
		return t, err
	})
}

// collectionExamples are the titles of the newest links in each of
// collections (up to exampleTitles), leaving out link exclude.
func collectionExamples(ctx context.Context, pool *pgxpool.Pool, collections []int, exclude int) (map[int][]string, error) {
	rows, err := pool.Query(ctx, `
		SELECT "collectionId", name FROM (
			SELECT "collectionId", name, row_number() OVER (PARTITION BY "collectionId" ORDER BY id DESC) AS n
			FROM "Link"
			WHERE "collectionId" = ANY($1) AND id <> $2 AND btrim(name) <> '') x
		WHERE n <= $3
		ORDER BY "collectionId", n`, collections, exclude, exampleTitles)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	examples := map[int][]string{}
	for rows.Next() {
		var id int
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		examples[id] = append(examples[id], excerpt(strings.Join(strings.Fields(name), " "), exampleLength))
	}
	return examples, rows.Err()
}

type ownTag struct {
	ID   int
	Name string
}

// ownTags are ownerID's tags, the most used first.
func ownTags(ctx context.Context, pool *pgxpool.Pool, ownerID int) ([]ownTag, error) {
	rows, err := pool.Query(ctx, `
		SELECT t.id, t.name FROM "Tag" t LEFT JOIN "_LinkToTag" lt ON lt."B" = t.id
		WHERE t."ownerId" = $1
		GROUP BY t.id
		ORDER BY count(lt."A") DESC, t.name
		LIMIT $2`, ownerID, maxListed)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ownTag, error) {
		var t ownTag
		err := row.Scan(&t.ID, &t.Name)
		return t, err
	})
}

// vote is a collection's share of the nearest filed links.
type vote struct {
	collection int
	links      int
	weight     float64
}

// agree reports whether votes (best first) back collection.
func agree(votes []vote, collection int) bool {
	for _, v := range votes {
		if v.collection == collection {
			return v.links >= agreeLinks && v.weight >= agreeShare*votes[0].weight
		}
	}
	return false
}

// neighbours are the collections of the links nearest to the query vector
// q among collections, best first (by summed similarity), and the tags the
// sureTagLinks nearest links carry.
func neighbours(ctx context.Context, pool *pgxpool.Pool, q string, collections []int, exclude int) ([]vote, map[int]bool, error) {
	type hit struct {
		link, collection int
		similarity       float64
	}
	var hits []hit
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// As in Retrieve: with a collection filter the index alone could
		// return fewer rows; an iterative scan keeps looking.
		if _, err := tx.Exec(ctx, `SET LOCAL hnsw.iterative_scan = relaxed_order`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SET LOCAL hnsw.ef_search = 100`); err != nil {
			return err
		}
		// relaxed_order may return rows slightly out of distance order, and
		// which links are nearest decides the vote and the sure tags.
		rows, err := tx.Query(ctx, `
			WITH hits AS MATERIALIZED (
				SELECT p."linkId", l."collectionId", 1 - (p.embedding <=> $1::vector) AS similarity
				FROM "LinkPassage" p JOIN "Link" l ON l.id = p."linkId"
				WHERE l."collectionId" = ANY($2) AND p."linkId" <> $3
				ORDER BY p.embedding <=> $1::vector
				LIMIT $4)
			SELECT * FROM hits ORDER BY similarity DESC`, q, collections, exclude, neighbourPassages)
		if err != nil {
			return err
		}
		hits, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (hit, error) {
			var h hit
			err := row.Scan(&h.link, &h.collection, &h.similarity)
			return h, err
		})
		return err
	})
	if err != nil {
		return nil, nil, err
	}

	// Each link counts once, by its nearest passage; hits come nearest first.
	var nearest []hit
	seen := map[int]bool{}
	for _, h := range hits {
		if !seen[h.link] && len(nearest) < neighbourLinks {
			seen[h.link] = true
			nearest = append(nearest, h)
		}
	}
	byCollection := map[int]*vote{}
	linkIDs := make([]int, len(nearest))
	for i, h := range nearest {
		linkIDs[i] = h.link
		v := byCollection[h.collection]
		if v == nil {
			v = &vote{collection: h.collection}
			byCollection[h.collection] = v
		}
		v.links++
		v.weight += h.similarity
	}
	counted := make([]vote, 0, len(byCollection))
	for _, v := range byCollection {
		counted = append(counted, *v)
	}
	sort.Slice(counted, func(i, j int) bool {
		if counted[i].weight != counted[j].weight {
			return counted[i].weight > counted[j].weight
		}
		return counted[i].collection < counted[j].collection
	})

	tags := map[int]bool{}
	if len(linkIDs) > 0 {
		rows, err := pool.Query(ctx, `SELECT DISTINCT "B" FROM "_LinkToTag" WHERE "A" = ANY($1)`, linkIDs[:min(len(linkIDs), sureTagLinks)])
		if err != nil {
			return nil, nil, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			return nil, nil, err
		}
		for _, id := range ids {
			tags[id] = true
		}
	}
	return counted, tags, nil
}

// modelPick is the chat model's answer.
type modelPick struct {
	Collection   int      `json:"collection"`
	Alternatives []int    `json:"alternatives"`
	Tags         []string `json:"tags"`
	Sure         bool     `json:"sure"`
}

const fileInstructions = `You file a bookmark into one of the user's collections and pick tags for it.
Choose only from the lists given: a collection by its number, tags by their exact names. Never invent collections or tags.
Under a collection, "e.g." lists titles of bookmarks already in it, showing what it holds.
Prefer the most specific collection that fits. Pick only tags that clearly apply; none is fine.
Answer with one JSON object:
{"collection": number of the best collection, or 0 if none fits,
 "alternatives": [up to 2 numbers of other collections that could fit],
 "tags": [up to 4 tag names],
 "sure": true only if the collection obviously fits, else false}`

// askModel has the chat model pick a collection and tags for l, showing it
// each collection's examples.
func askModel(ctx context.Context, provider *Provider, targets []target, examples map[int][]string, tags []ownTag, l linkText) (modelPick, error) {
	var b strings.Builder
	b.WriteString("Collections:\n")
	for _, t := range targets {
		b.WriteString(strconv.Itoa(t.ID) + ": " + t.Path + "\n")
		if ex := examples[t.ID]; len(ex) > 0 {
			b.WriteString("   e.g. " + strings.Join(ex, "; ") + "\n")
		}
	}
	b.WriteString("\nTags: ")
	for i, t := range tags {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(t.Name)
	}
	if len(tags) == 0 {
		b.WriteString("(none)")
	}
	l.Collection, l.Tags = "", nil
	b.WriteString("\n\nBookmark:\n" + l.details())
	if text := excerpt(l.Text, pageExcerpt); text != "" {
		b.WriteString("\nPage text: " + text)
	}

	var pick modelPick
	err := provider.CompleteJSON(ctx, []Message{
		{Role: "system", Content: fileInstructions},
		{Role: "user", Content: b.String()},
	}, 200, &pick)
	if err != nil {
		return modelPick{}, fmt.Errorf("choosing a collection: %w", err)
	}
	return pick, nil
}
