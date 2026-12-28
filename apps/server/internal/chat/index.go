package chat

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// indexTake is how many links are indexed at once.
	indexTake = 20
	// embedBatch is how many passages go into one embeddings request.
	embedBatch = 64
)

// Indexer keeps every link's passages current, and embeds chat summaries
// that have no embedding.
type Indexer struct {
	Pool     *pgxpool.Pool
	Provider *Provider
	Now      func() time.Time
}

// Run indexes links and summaries until ctx is cancelled: newest first,
// without pausing while there are more waiting, and after a failure (the
// provider being down) again after the interval.
func (ix *Indexer) Run(ctx context.Context) {
	slog.Info("starting chat indexing", "model", ix.Provider.Settings.EmbeddingModel)
	for {
		links, linkErr := ix.indexBatch(ctx)
		if linkErr != nil && ctx.Err() == nil {
			slog.Error("could not index links for the chat", "error", linkErr)
		}
		threads, threadErr := ix.embedSummaries(ctx)
		if threadErr != nil && ctx.Err() == nil {
			slog.Error("could not embed chat summaries", "error", threadErr)
		}
		more := (linkErr == nil && links == indexTake) || (threadErr == nil && threads == indexTake)
		if more && ctx.Err() == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(ix.Provider.Settings.Interval):
		}
	}
}

// candidate is a link whose passages may be out of date.
type candidate struct {
	ID        int
	UpdatedAt time.Time
	Hash      string // "" when it has none yet
	Model     string
	Text      linkText
}

// indexBatch indexes up to indexTake links: new ones, ones changed since
// they were indexed and ones indexed with another model. Links waiting for
// preservation are left until it is done, so they're indexed once, with
// their page text. n is how many links were looked at.
func (ix *Indexer) indexBatch(ctx context.Context) (n int, err error) {
	rows, err := ix.Pool.Query(ctx, `
		SELECT l.id, l."updatedAt", COALESCE(s.hash, ''), COALESCE(s.model, ''),
			l.name, COALESCE(l.url, ''), l.description, COALESCE(l."metaDescription", ''), COALESCE(l."textContent", ''), c.name,
			COALESCE(ARRAY(SELECT t.name FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B" WHERE lt."A" = l.id ORDER BY t.name), '{}')
		FROM "Link" l
		JOIN "Collection" c ON c.id = l."collectionId"
		LEFT JOIN "LinkPassageSource" s ON s."linkId" = l.id
		WHERE l."lastPreserved" IS NOT NULL
			AND (s."linkId" IS NULL OR s.model <> $1 OR s."linkUpdatedAt" < l."updatedAt")
		ORDER BY l.id DESC
		LIMIT $2`, ix.Provider.Settings.EmbeddingModel, indexTake)
	if err != nil {
		return 0, err
	}
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		t := &c.Text
		err := row.Scan(&c.ID, &c.UpdatedAt, &c.Hash, &c.Model, &t.Name, &t.URL, &t.Description, &t.MetaDescription, &t.Text,
			&t.Collection, &t.Tags)
		return c, err
	})
	if err != nil || len(links) == 0 {
		return 0, err
	}

	// Links whose text is what their passages were made from only get
	// their date moved on (a pin or a move changes updatedAt, not the text).
	var changed []candidate
	for _, l := range links {
		if l.Hash == l.Text.hash() && l.Model == ix.Provider.Settings.EmbeddingModel {
			if _, err := ix.Pool.Exec(ctx, `UPDATE "LinkPassageSource" SET "linkUpdatedAt" = $2 WHERE "linkId" = $1`,
				l.ID, l.UpdatedAt); err != nil {
				return 0, err
			}
			continue
		}
		changed = append(changed, l)
	}

	passages := make([][]passage, len(changed))
	var inputs []string
	for i, l := range changed {
		passages[i] = l.Text.passages()
		for _, p := range passages[i] {
			inputs = append(inputs, p.Input)
		}
	}
	vectors := make([][]float32, 0, len(inputs))
	for start := 0; start < len(inputs); start += embedBatch {
		batch, err := ix.Provider.Embed(ctx, inputs[start:min(start+embedBatch, len(inputs))])
		if err != nil {
			return 0, err
		}
		vectors = append(vectors, batch...)
	}

	next := 0
	stored := 0
	for i, l := range changed {
		v := vectors[next : next+len(passages[i])]
		next += len(passages[i])
		if err := ix.store(ctx, l, passages[i], v); err != nil {
			return 0, err
		}
		stored++
	}
	if stored > 0 {
		slog.Info("indexed " + plural(stored, "link") + " for the chat")
	}
	return len(links), nil
}

// embedSummaries embeds up to indexTake chat summaries that have no
// embedding: those of chats imported from a backup, which leaves the
// embeddings out (a summary written here gets its embedding with it). n is
// how many it looked at.
func (ix *Indexer) embedSummaries(ctx context.Context) (n int, err error) {
	rows, err := ix.Pool.Query(ctx, `SELECT id, title, summary FROM "ChatThread"
		WHERE summary <> '' AND "summaryEmbedding" IS NULL ORDER BY id DESC LIMIT $1`, indexTake)
	if err != nil {
		return 0, err
	}
	type pending struct {
		id             int
		title, summary string
	}
	threads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pending, error) {
		var t pending
		err := row.Scan(&t.id, &t.title, &t.summary)
		return t, err
	})
	if err != nil || len(threads) == 0 {
		return 0, err
	}
	inputs := make([]string, len(threads))
	for i, t := range threads {
		inputs[i] = summaryInput(t.title, t.summary)
	}
	vectors, err := ix.Provider.Embed(ctx, inputs)
	if err != nil {
		return 0, err
	}
	for i, t := range threads {
		// Not over a summary written or a title given meanwhile: the
		// thread is then read again, or already has its embedding.
		if _, err := ix.Pool.Exec(ctx, `UPDATE "ChatThread" SET "summaryEmbedding" = $2::vector
			WHERE id = $1 AND "summaryEmbedding" IS NULL AND title = $3 AND summary = $4`,
			t.id, vectorLiteral(vectors[i]), t.title, t.summary); err != nil {
			return 0, err
		}
	}
	slog.Info("embedded chat summaries for recall", "count", len(threads))
	return len(threads), nil
}

// store replaces the link's passages. A link deleted meanwhile is skipped.
func (ix *Indexer) store(ctx context.Context, l candidate, passages []passage, vectors [][]float32) error {
	positions := make([]int, len(passages))
	contents := make([]string, len(passages))
	embeddings := make([]string, len(passages))
	for i, p := range passages {
		positions[i], contents[i], embeddings[i] = p.Position, p.Content, vectorLiteral(vectors[i])
	}
	err := pgx.BeginFunc(ctx, ix.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM "LinkPassage" WHERE "linkId" = $1`, l.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO "LinkPassage" ("linkId", position, content, embedding)
			SELECT $1, p, c, e::vector FROM unnest($2::int[], $3::text[], $4::text[]) AS t(p, c, e)`,
			l.ID, positions, contents, embeddings); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO "LinkPassageSource" ("linkId", hash, model, "linkUpdatedAt", "indexedAt")
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT ("linkId") DO UPDATE SET hash = $2, model = $3, "linkUpdatedAt" = $4, "indexedAt" = $5`,
			l.ID, l.Text.hash(), ix.Provider.Settings.EmbeddingModel, l.UpdatedAt, ix.Now().UTC().Truncate(time.Millisecond))
		return err
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return nil // the link was deleted
	}
	return err
}

// vectorLiteral is pgvector's text form, [1,2,3].
func vectorLiteral(v []float32) string {
	var b strings.Builder
	b.Grow(len(v) * 12)
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(strconv.AppendFloat(nil, float64(x), 'g', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}
