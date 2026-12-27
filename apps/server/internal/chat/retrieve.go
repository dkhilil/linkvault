package chat

import (
	"context"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// vectorTake and keywordTake are how many candidates each search
	// contributes before they are merged.
	vectorTake, keywordTake = 40, 20
	// rrfK damps the weight of rank in reciprocal rank fusion (the usual 60).
	rrfK = 60
	// perLink is the most passages one link contributes, so one long page
	// can't crowd out the others.
	perLink = 2
)

// Found is a passage given to the chat model, with its link.
type Found struct {
	PassageID, LinkID, Position int
	Content                     string
	Name, URL                   string
	CollectionID                int
	Collection                  string
}

// Retrieve finds the passages of links in collectionIDs that best answer
// query, at most limit: the nearest by embedding and the links that match its
// words, merged by reciprocal rank fusion. Words matter for names, codes and
// rare terms that embeddings blur.
func Retrieve(ctx context.Context, pool *pgxpool.Pool, provider *Provider, collectionIDs []int, query string, limit int) ([]Found, error) {
	vectors, err := provider.Embed(ctx, []string{query})
	if err != nil {
		return nil, err
	}
	q := vectorLiteral(vectors[0])

	var nearest, keyword []int
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// With a collection filter the index alone could return fewer than
		// vectorTake rows; an iterative scan keeps looking.
		if _, err := tx.Exec(ctx, `SET LOCAL hnsw.iterative_scan = relaxed_order`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SET LOCAL hnsw.ef_search = 100`); err != nil {
			return err
		}
		// relaxed_order may return rows slightly out of distance order; the
		// fusion below ranks by position.
		rows, err := tx.Query(ctx, `
			WITH nearest AS MATERIALIZED (
				SELECT p.id, p.embedding <=> $1::vector AS distance
				FROM "LinkPassage" p JOIN "Link" l ON l.id = p."linkId"
				WHERE l."collectionId" = ANY($2)
				ORDER BY p.embedding <=> $1::vector
				LIMIT $3)
			SELECT id FROM nearest ORDER BY distance`, q, collectionIDs, vectorTake)
		if err != nil {
			return err
		}
		if nearest, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
			return err
		}
		// Any of the question's words (the longer ones also as prefixes, for
		// inflected forms), folded like the search vector; each matching link
		// stands for its passage nearest the question.
		rows, err = tx.Query(ctx, `
			WITH words AS (
				SELECT DISTINCT lexeme FROM unnest(to_tsvector('simple', link_search_words($1)))
				WHERE length(lexeme) >= 3
			), q AS (
				SELECT to_tsquery('simple', string_agg('''' || replace(replace(lexeme, '\', '\\'), '''', '''''') || ''''
					|| CASE WHEN length(lexeme) >= 5 THEN ':*' ELSE '' END, ' | ')) AS q
				FROM words
			), links AS (
				SELECT l.id, ts_rank_cd(l."searchVector", q.q) AS rank
				FROM "Link" l, q
				WHERE q.q IS NOT NULL AND l."collectionId" = ANY($2) AND l."searchVector" @@ q.q
				ORDER BY rank DESC, l.id DESC
				LIMIT $4
			)
			SELECT best.id FROM links
			CROSS JOIN LATERAL (
				SELECT p.id FROM "LinkPassage" p WHERE p."linkId" = links.id ORDER BY p.embedding <=> $3::vector LIMIT 1
			) best
			ORDER BY links.rank DESC, links.id DESC`, query, collectionIDs, q, keywordTake)
		if err != nil {
			return err
		}
		keyword, err = pgx.CollectRows(rows, pgx.RowTo[int])
		return err
	})
	if err != nil {
		return nil, err
	}

	ids := fuse(limit, nearest, keyword)
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := pool.Query(ctx, `
		SELECT p.id, p."linkId", p.position, p.content, l.name, COALESCE(l.url, ''), c.id, c.name
		FROM "LinkPassage" p JOIN "Link" l ON l.id = p."linkId" JOIN "Collection" c ON c.id = l."collectionId"
		WHERE p.id = ANY($1)
		ORDER BY array_position($1::int[], p.id)`, ids)
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Found, error) {
		var f Found
		err := row.Scan(&f.PassageID, &f.LinkID, &f.Position, &f.Content, &f.Name, &f.URL, &f.CollectionID, &f.Collection)
		return f, err
	})
	if err != nil {
		return nil, err
	}
	found := make([]Found, 0, limit)
	taken := map[int]int{}
	for _, f := range all {
		if len(found) == limit {
			break
		}
		if taken[f.LinkID] < perLink {
			taken[f.LinkID]++
			found = append(found, f)
		}
	}
	return found, nil
}

// fuse merges ranked passage ids by reciprocal rank fusion, best first, at
// most limit; perLink is applied later, when the links are known.
func fuse(limit int, lists ...[]int) []int {
	score := map[int]float64{}
	var order []int
	for _, list := range lists {
		for rank, id := range list {
			if _, seen := score[id]; !seen {
				order = append(order, id)
			}
			score[id] += 1 / float64(rrfK+rank+1)
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return score[order[i]] > score[order[j]] })
	// Room for the passages perLink drops.
	return order[:min(len(order), limit*perLink)]
}
