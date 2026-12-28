package chat

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestEvalSummary(t *testing.T) {
	report := EvalReport{Model: "Qwen/Qwen3-Reranker-4B", Names: map[int]string{30: "Thirty", 31: "Thirty-one", 40: "Forty"}, Results: []EvalResult{
		{Question: EvalQuestion{Question: "q1", LinkID: 10}, Fusion: []int{10, 11}, Reranked: []int{10},
			Rerank: RerankStats{Reranked: true, Duration: 100 * time.Millisecond, InputTokens: 1000}},
		{Question: EvalQuestion{Question: "q2", LinkID: 20}, Fusion: []int{21, 22, 20}, Reranked: []int{20, 21},
			Rerank: RerankStats{Reranked: true, Duration: 300 * time.Millisecond, InputTokens: 2000}},
		// Hand-written: either link counts.
		{Question: EvalQuestion{Question: "q3", ExpectedLinkIDs: []int{30, 31}}, Fusion: []int{32, 33, 34, 35}, Reranked: []int{31},
			Rerank: RerankStats{Reranked: true, Duration: 200 * time.Millisecond, InputTokens: 3000}},
		// A failed reranking's time is left out of the latency.
		{Question: EvalQuestion{Question: "q4", LinkID: 40}, Fusion: []int{41, 40}, Reranked: []int{42},
			Rerank: RerankStats{Reranked: true, Duration: 5 * time.Second, InputTokens: 500, Err: errors.New("down")}},
	}}
	s := report.Summary()
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
	// Fusion ranks 1, 3, -, 2; reranked 1, 1, 1, -.
	if f := s.Fusion; !near(f.Hit1, 0.25) || !near(f.Hit3, 0.75) || !near(f.Hit8, 0.75) || !near(f.MRR, (1+1.0/3+0.5)/4) {
		t.Errorf("fusion %+v", f)
	}
	if r := s.Reranked; !near(r.Hit1, 0.75) || !near(r.Hit3, 0.75) || !near(r.Hit8, 0.75) || !near(r.MRR, 0.75) {
		t.Errorf("reranked %+v", r)
	}
	if s.Questions != 4 || s.Reranks != 4 || s.Failures != 1 || s.Median != 200*time.Millisecond || s.P90 != 300*time.Millisecond ||
		s.InputTokens != 6500 || !near(s.Cost, 6500*0.025/1e6) {
		t.Errorf("summary %+v", s)
	}

	var out bytes.Buffer
	report.WriteText(&out)
	text := out.String()
	for _, want := range []string{
		"hit@1       0.250     0.750",
		"MRR         0.458     0.750",
		"median 200ms, p90 300ms",
		"6500 in total, 1625 per question",
		"\n3. [- / 1] q3\n   expected: 30 Thirty\n   expected: 31 Thirty-one\n",
		"\n4. [2 / -] q4\n   expected: 40 Forty\n   reranking failed: down\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("report lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "] q1") || strings.Contains(text, "] q2") {
		t.Errorf("report lists questions found both ways:\n%s", text)
	}

	// Past the eighth link is a miss for hit@8 but still counts for MRR.
	if m := metricsOf([]int{9}); m.Hit8 != 0 || !near(m.MRR, 1.0/9) {
		t.Errorf("rank 9: %+v", m)
	}
	if got := foundLinks([]Found{{LinkID: 1}, {LinkID: 2}, {LinkID: 1}, {LinkID: 3}}); !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("links %v", got)
	}
}

func TestEval(t *testing.T) {
	e := newEnv(t)
	u := e.User("chat-eval")
	c := e.collection(u.ID, "Notes")
	other := e.collection(e.User("chat-eval-other").ID, "Other")
	topics := []string{
		"Sourdough starter needs flour water warmth patience feeding daily. ",
		"Kubernetes pods restart when liveness probes fail repeatedly overnight. ",
		"Sailing upwind requires trimming sails tightly against shifting breezes. ",
	}
	links := make([]int, len(topics))
	for i, topic := range topics {
		links[i] = e.link(c, "Note "+string(rune('A'+i)), strings.Repeat(topic, 6))
	}
	hidden := e.link(other, "Hidden", strings.Repeat("Hidden passage about something else entirely. ", 10))
	e.indexAll()
	ctx := context.Background()

	made, err := MakeQuestions(ctx, e.Deps.Pool, e.fake.provider(), []int{c}, 2, 7, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	again, err := MakeQuestions(ctx, e.Deps.Pool, e.fake.provider(), []int{c}, 2, 7, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(made) != 2 || !reflect.DeepEqual(made, again) || made[0].LinkID == made[1].LinkID {
		t.Fatalf("questions %+v, again %+v", made, again)
	}
	for _, q := range made {
		var position int
		e.Deps.Pool.QueryRow(ctx, `SELECT position FROM "LinkPassage" WHERE id = $1 AND "linkId" = $2`, q.PassageID, q.LinkID).Scan(&position)
		if !slices.Contains(links, q.LinkID) || position < 1 || q.Question == "" {
			t.Errorf("question %+v from passage %d", q, position)
		}
	}
	if all, _ := MakeQuestions(ctx, e.Deps.Pool, e.fake.provider(), []int{c}, 10, 7, io.Discard); len(all) != len(topics) {
		t.Errorf("%d questions from %d links", len(all), len(topics))
	}

	questions := append(made,
		EvalQuestion{Question: "Why do pods restart overnight?", ExpectedLinkIDs: []int{hidden, links[1]}},
		// Not in the user's collections.
		EvalQuestion{Question: "Hidden passage", LinkID: hidden})
	report, err := Evaluate(ctx, e.Deps.Pool, e.fake.provider(), []int{c}, questions, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Results) != 3 || report.Skipped != 1 {
		t.Fatalf("%d results, %d skipped", len(report.Results), report.Skipped)
	}
	for _, r := range report.Results {
		if r.FusionRank() != 1 || r.RerankedRank() != 1 || !r.Rerank.Reranked || r.Rerank.Err != nil {
			t.Errorf("result %+v", r)
		}
	}
}
