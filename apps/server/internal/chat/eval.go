package chat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The evaluation measures whether the chat's retrieval finds the link that
// answers a question, with and without the reranking model, on a user's own
// links: MakeQuestions has the chat model write questions from sampled
// passages, Evaluate runs retrieval for each both ways.

const (
	// evalMinPassage is the shortest passage a question is written from; the
	// last piece of a page can be a line or two that answers nothing.
	evalMinPassage = 300
	// evalConcurrency is how many questions the chat model writes at once.
	evalConcurrency = 4
)

// rerankPrices are DeepInfra's prices of the reranking models in dollars per
// million input tokens, for the evaluation's cost estimate.
var rerankPrices = map[string]float64{
	"Qwen/Qwen3-Reranker-0.6B": 0.01,
	"Qwen/Qwen3-Reranker-4B":   0.025,
	"Qwen/Qwen3-Reranker-8B":   0.05,
}

// EvalQuestion is a question of the evaluation and the links answering it.
type EvalQuestion struct {
	Question string `json:"question"`
	// LinkID and PassageID are the passage a generated question was written
	// from.
	LinkID    int `json:"linkId,omitempty"`
	PassageID int `json:"passageId,omitempty"`
	// ExpectedLinkIDs are the links answering a hand-written question, any
	// of which counts as found; without them LinkID is the one.
	ExpectedLinkIDs []int `json:"expectedLinkIds,omitempty"`
}

// Expected is the links that count as answering the question.
func (q EvalQuestion) Expected() []int {
	if len(q.ExpectedLinkIDs) > 0 {
		return q.ExpectedLinkIDs
	}
	if q.LinkID > 0 {
		return []int{q.LinkID}
	}
	return nil
}

const questionInstructions = `You write test questions for the search of a person's saved web pages.
You get one passage of a page. Write one question the person might ask later, from vague memory, that this passage answers.
Write it in the language of the passage. Use your own everyday words: don't copy the passage's distinctive phrases, rare word combinations or headings, and don't quote the page's title. Don't mention "the passage", "the article", "the page" or "the text".
Answer with one JSON object: {"question": "the question"}`

// MakeQuestions has the chat model write n questions, each from a passage
// (not a link's details) of a different link in collectionIDs. The links and
// passages are drawn at random from seed, so the same seed on the same data
// draws the same ones. Passages whose question the model fails to write are
// reported to log and replaced by the next link's.
func MakeQuestions(ctx context.Context, pool *pgxpool.Pool, provider *Provider, collectionIDs []int, n int, seed uint64, log io.Writer) ([]EvalQuestion, error) {
	rows, err := pool.Query(ctx, `
		SELECT p."linkId", p.id FROM "LinkPassage" p JOIN "Link" l ON l.id = p."linkId"
		WHERE l."collectionId" = ANY($1) AND p.position > 0 AND length(p.content) >= $2
		ORDER BY p."linkId", p.position`, collectionIDs, evalMinPassage)
	if err != nil {
		return nil, err
	}
	var links []int
	passages := map[int][]int{}
	var linkID, passageID int
	_, err = pgx.ForEachRow(rows, []any{&linkID, &passageID}, func() error {
		if len(passages[linkID]) == 0 {
			links = append(links, linkID)
		}
		passages[linkID] = append(passages[linkID], passageID)
		return nil
	})
	if err != nil {
		return nil, err
	}
	rng := rand.New(rand.NewPCG(seed, seed))
	rng.Shuffle(len(links), func(i, j int) { links[i], links[j] = links[j], links[i] })
	candidates := make([]EvalQuestion, len(links))
	for i, l := range links {
		candidates[i] = EvalQuestion{LinkID: l, PassageID: passages[l][rng.IntN(len(passages[l]))]}
	}

	var out []EvalQuestion
	for next := 0; len(out) < n && next < len(candidates); {
		batch := candidates[next:min(next+n-len(out), len(candidates))]
		next += len(batch)
		if err := writeQuestions(ctx, pool, provider, batch, log); err != nil {
			return nil, err
		}
		for _, q := range batch {
			if q.Question != "" {
				out = append(out, q)
			}
		}
		fmt.Fprintf(log, "wrote %d of %d questions\n", len(out), n)
	}
	if len(out) < n {
		fmt.Fprintf(log, "only %d links have a passage to write a question from\n", len(out))
	}
	return out, nil
}

// writeQuestions fills in the question of each of batch, leaving it empty
// when the model's answer isn't one.
func writeQuestions(ctx context.Context, pool *pgxpool.Pool, provider *Provider, batch []EvalQuestion, log io.Writer) error {
	ids := make([]int, len(batch))
	for i, q := range batch {
		ids[i] = q.PassageID
	}
	rows, err := pool.Query(ctx, `
		SELECT p.id, l.name, p.content FROM "LinkPassage" p JOIN "Link" l ON l.id = p."linkId"
		WHERE p.id = ANY($1)`, ids)
	if err != nil {
		return err
	}
	prompts := map[int]string{}
	var id int
	var name, content string
	if _, err := pgx.ForEachRow(rows, []any{&id, &name, &content}, func() error {
		prompts[id] = "Page title: " + name + "\n\nPassage:\n" + content
		return nil
	}); err != nil {
		return err
	}

	errs := make([]error, len(batch))
	limit := make(chan struct{}, evalConcurrency)
	var wg sync.WaitGroup
	for i := range batch {
		wg.Go(func() {
			limit <- struct{}{}
			defer func() { <-limit }()
			var answer struct {
				Question string `json:"question"`
			}
			errs[i] = provider.CompleteJSON(ctx, []Message{
				{Role: "system", Content: questionInstructions},
				{Role: "user", Content: prompts[batch[i].PassageID]},
			}, 200, &answer)
			batch[i].Question = strings.TrimSpace(answer.Question)
		})
	}
	wg.Wait()
	for i, err := range errs {
		switch {
		case errors.Is(err, ErrBadAnswer):
			batch[i].Question = ""
			fmt.Fprintf(log, "no question for passage %d of link %d: %v\n", batch[i].PassageID, batch[i].LinkID, err)
		case err != nil:
			return err
		case batch[i].Question == "":
			fmt.Fprintf(log, "no question for passage %d of link %d: the answer was empty\n", batch[i].PassageID, batch[i].LinkID)
		}
	}
	return nil
}

// EvalResult is how one question fared.
type EvalResult struct {
	Question EvalQuestion
	// Fusion and Reranked are the links found, best first, without and with
	// the reranking model.
	Fusion, Reranked []int
	Rerank           RerankStats
}

// FusionRank and RerankedRank are the 1-based rank among the links found of
// the first link answering the question, 0 when none was found.
func (r EvalResult) FusionRank() int   { return linkRank(r.Fusion, r.Question.Expected()) }
func (r EvalResult) RerankedRank() int { return linkRank(r.Reranked, r.Question.Expected()) }

func linkRank(found, expected []int) int {
	for i, id := range found {
		if slices.Contains(expected, id) {
			return i + 1
		}
	}
	return 0
}

// foundLinks is the links of found in their order, each once.
func foundLinks(found []Found) []int {
	var links []int
	for _, f := range found {
		if !slices.Contains(links, f.LinkID) {
			links = append(links, f.LinkID)
		}
	}
	return links
}

// EvalReport is an evaluation's results.
type EvalReport struct {
	// Model is the reranking model.
	Model   string
	Results []EvalResult
	// Skipped is the questions none of whose links is in the collections
	// searched (deleted or not shared with the user any more).
	Skipped int
	// Names are the names of the links in Results.
	Names map[int]string
}

// Evaluate runs retrieval for each question as the chat does, once with the
// fusion order and once reranked by provider's reranking model, within
// collectionIDs. Questions run one after another so the reranking's latency
// is that of a single chat. Progress goes to log.
func Evaluate(ctx context.Context, pool *pgxpool.Pool, provider *Provider, collectionIDs []int, questions []EvalQuestion, log io.Writer) (EvalReport, error) {
	report := EvalReport{Model: provider.Settings.RerankModel, Names: map[int]string{}}
	var expected []int
	for _, q := range questions {
		expected = append(expected, q.Expected()...)
	}
	rows, err := pool.Query(ctx, `SELECT id, name FROM "Link" WHERE id = ANY($1) AND "collectionId" = ANY($2)`, expected, collectionIDs)
	if err != nil {
		return report, err
	}
	var id int
	var name string
	if _, err := pgx.ForEachRow(rows, []any{&id, &name}, func() error {
		report.Names[id] = name
		return nil
	}); err != nil {
		return report, err
	}
	var kept []EvalQuestion
	for _, q := range questions {
		if q.Question != "" && slices.ContainsFunc(q.Expected(), func(id int) bool { _, ok := report.Names[id]; return ok }) {
			kept = append(kept, q)
		}
	}
	report.Skipped = len(questions) - len(kept)

	for start := 0; start < len(kept); start += embedBatch {
		batch := kept[start:min(start+embedBatch, len(kept))]
		inputs := make([]string, len(batch))
		for i, q := range batch {
			inputs[i] = q.Question
		}
		vectors, err := provider.Embed(ctx, inputs)
		if err != nil {
			return report, err
		}
		for i, q := range batch {
			r := EvalResult{Question: q}
			fusion, err := Retrieve(ctx, pool, collectionIDs, q.Question, vectors[i], passagesPerAnswer, RetrieveOptions{})
			if err != nil {
				return report, err
			}
			reranked, err := Retrieve(ctx, pool, collectionIDs, q.Question, vectors[i], passagesPerAnswer,
				RetrieveOptions{Rerank: provider, Stats: &r.Rerank})
			if err != nil {
				return report, err
			}
			for _, f := range slices.Concat(fusion, reranked) {
				report.Names[f.LinkID] = f.Name
			}
			r.Fusion, r.Reranked = foundLinks(fusion), foundLinks(reranked)
			report.Results = append(report.Results, r)
		}
		fmt.Fprintf(log, "evaluated %d of %d questions\n", len(report.Results), len(kept))
	}
	return report, nil
}

// EvalMetrics are link-level retrieval metrics: the share of questions
// whose link is the first found, among the first 3 and among the first 8,
// and the mean reciprocal rank (a miss counting 0).
type EvalMetrics struct {
	Hit1, Hit3, Hit8, MRR float64
}

func metricsOf(ranks []int) EvalMetrics {
	var m EvalMetrics
	if len(ranks) == 0 {
		return m
	}
	for _, rank := range ranks {
		if rank == 0 {
			continue
		}
		if rank == 1 {
			m.Hit1++
		}
		if rank <= 3 {
			m.Hit3++
		}
		if rank <= 8 {
			m.Hit8++
		}
		m.MRR += 1 / float64(rank)
	}
	n := float64(len(ranks))
	return EvalMetrics{Hit1: m.Hit1 / n, Hit3: m.Hit3 / n, Hit8: m.Hit8 / n, MRR: m.MRR / n}
}

// EvalSummary is the totals of a report.
type EvalSummary struct {
	Questions         int
	Fusion, Reranked  EvalMetrics
	Reranks, Failures int
	// Median and P90 are the latency of the successful rerankings (nearest
	// rank).
	Median, P90 time.Duration
	InputTokens int
	// Cost is the estimated dollars of InputTokens, -1 when the model's
	// price isn't known.
	Cost float64
}

// Summary totals the report.
func (r EvalReport) Summary() EvalSummary {
	s := EvalSummary{Questions: len(r.Results), Cost: -1}
	fusion, reranked := make([]int, len(r.Results)), make([]int, len(r.Results))
	var latencies []time.Duration
	for i, res := range r.Results {
		fusion[i], reranked[i] = res.FusionRank(), res.RerankedRank()
		if !res.Rerank.Reranked {
			continue
		}
		s.Reranks++
		s.InputTokens += res.Rerank.InputTokens
		if res.Rerank.Err != nil {
			s.Failures++
		} else {
			latencies = append(latencies, res.Rerank.Duration)
		}
	}
	s.Fusion, s.Reranked = metricsOf(fusion), metricsOf(reranked)
	slices.Sort(latencies)
	s.Median, s.P90 = percentile(latencies, 0.5), percentile(latencies, 0.9)
	if price, ok := rerankPrices[r.Model]; ok {
		s.Cost = float64(s.InputTokens) * price / 1e6
	}
	return s
}

// percentile is the nearest-rank percentile p of sorted.
func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[max(int(math.Ceil(p*float64(len(sorted))))-1, 0)]
}

// WriteText writes the report for reading: the metrics side by side, the
// reranking's cost, and the questions whose link either way missed.
func (r EvalReport) WriteText(w io.Writer) {
	s := r.Summary()
	fmt.Fprintf(w, "%d questions", s.Questions)
	if r.Skipped > 0 {
		fmt.Fprintf(w, " (%d skipped: their links are gone or not accessible)", r.Skipped)
	}
	fmt.Fprintf(w, ", reranking model %s\n\n", r.Model)
	fmt.Fprintf(w, "%-8s %8s %9s\n", "", "fusion", "reranked")
	for _, row := range []struct {
		name   string
		fu, re float64
	}{
		{"hit@1", s.Fusion.Hit1, s.Reranked.Hit1},
		{"hit@3", s.Fusion.Hit3, s.Reranked.Hit3},
		{"hit@8", s.Fusion.Hit8, s.Reranked.Hit8},
		{"MRR", s.Fusion.MRR, s.Reranked.MRR},
	} {
		fmt.Fprintf(w, "%-8s %8.3f %9.3f\n", row.name, row.fu, row.re)
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "reranking latency: median %s, p90 %s\n", s.Median.Round(time.Millisecond), s.P90.Round(time.Millisecond))
	perQuestion := 0
	if s.Reranks > 0 {
		perQuestion = s.InputTokens / s.Reranks
	}
	fmt.Fprintf(w, "reranker input tokens: %d in total, %d per question\n", s.InputTokens, perQuestion)
	if s.Cost >= 0 {
		perThousand := 0.0
		if s.Reranks > 0 {
			perThousand = s.Cost / float64(s.Reranks) * 1000
		}
		fmt.Fprintf(w, "estimated cost: $%.4f, $%.4f per 1,000 questions\n", s.Cost, perThousand)
	} else {
		fmt.Fprintf(w, "estimated cost: unknown, no price for %s\n", r.Model)
	}
	if s.Failures > 0 {
		fmt.Fprintf(w, "reranking failed for %d questions (they kept the fusion order)\n", s.Failures)
	}

	missed := 0
	for i, res := range r.Results {
		fu, re := res.FusionRank(), res.RerankedRank()
		if fu > 0 && re > 0 {
			continue
		}
		if missed == 0 {
			fmt.Fprintf(w, "\nmissed by either (rank of the expected link: fusion / reranked, - for missed):\n")
		}
		missed++
		fmt.Fprintf(w, "\n%d. [%s / %s] %s\n", i+1, rankText(fu), rankText(re), res.Question.Question)
		for _, id := range res.Question.Expected() {
			fmt.Fprintf(w, "   expected: %d %s\n", id, r.Names[id])
		}
		if res.Rerank.Err != nil {
			fmt.Fprintf(w, "   reranking failed: %v\n", res.Rerank.Err)
		}
		if len(res.Fusion) > 0 {
			fmt.Fprintf(w, "   fusion first: %d %s\n", res.Fusion[0], r.Names[res.Fusion[0]])
		}
		if len(res.Reranked) > 0 {
			fmt.Fprintf(w, "   reranked first: %d %s\n", res.Reranked[0], r.Names[res.Reranked[0]])
		}
	}
	if missed == 0 {
		fmt.Fprintln(w, "\nno question missed its link either way")
	}
}

func rankText(rank int) string {
	if rank == 0 {
		return "-"
	}
	return fmt.Sprint(rank)
}
