package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"testing"
	"time"
)

// testdata/deepinfra-models.json is a recorded part of
// https://api.deepinfra.com/models/list (2026-12-29): current and retired
// (or about to be) text-generation models with and without the json and
// can-disable-reasoning tags, the five rerankers, an embedding model and an
// image model.
func modelListFixture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/deepinfra-models.json")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func modelIDs(models []ModelInfo) []string {
	out := make([]string, len(models))
	for i, m := range models {
		out[i] = m.ID
	}
	return out
}

func price(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestParseModelList(t *testing.T) {
	list, err := parseModelList(modelListFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	// By id, without the retired GLM-5.1, Ling-3.2-flash (retired in a few
	// days), the embedding and the image models.
	wantChat := []string{"ByteDance/Seed-2.0-code", "deepseek-ai/DeepSeek-V4-Flash", "google/gemma-4-26B-A4B-it",
		"mistralai/Mistral-Small-3.2-24B-Instruct-2506", "moonshotai/Kimi-K3.1-Pro", "Qwen/Qwen3.5-397B-A17B",
		"Qwen/Qwen4-35B-A3B", "zai-org/GLM-4.7"}
	if got := modelIDs(list.Chat); !slices.Equal(got, wantChat) {
		t.Errorf("chat models %q\nwant %q", got, wantChat)
	}
	wantRerank := []string{"nvidia/llama-nemotron-rerank-vl-1b-v2", "nvidia/Nemotron-3.5-Rerank-8B-BF16",
		"Qwen/Qwen3-Reranker-0.6B", "Qwen/Qwen3-Reranker-4B", "Qwen/Qwen3-Reranker-8B"}
	if got := modelIDs(list.Rerank); !slices.Equal(got, wantRerank) {
		t.Errorf("rerankers %q\nwant %q", got, wantRerank)
	}

	qwen, _ := findModel(list.Chat, "Qwen/Qwen4-35B-A3B")
	if price(qwen.InputPrice) != 0.06 || price(qwen.OutputPrice) != 0.36 || qwen.Context != 1048576 || !qwen.Compatible ||
		!slices.Contains(qwen.Tags, "reasoning") {
		t.Errorf("Qwen4 %+v (input %v, output %v)", qwen, price(qwen.InputPrice), price(qwen.OutputPrice))
	}
	reranker, _ := findModel(list.Rerank, "Qwen/Qwen3-Reranker-4B")
	if price(reranker.InputPrice) != 0.025 || reranker.OutputPrice != nil || reranker.Context != 32768 || !reranker.Compatible {
		t.Errorf("reranker %+v", reranker)
	}

	// LinkVault asks for JSON and turns reasoning off.
	compatible := map[string]bool{}
	for _, m := range list.Chat {
		compatible[m.ID] = m.Compatible
	}
	for id, want := range map[string]bool{
		"deepseek-ai/DeepSeek-V4-Flash": true, "moonshotai/Kimi-K3.1-Pro": true, "zai-org/GLM-4.7": true,
		// reasoning that can't be turned off
		"Qwen/Qwen3.5-397B-A17B": false,
		// no reasoning, but not marked as able to turn it off
		"mistralai/Mistral-Small-3.2-24B-Instruct-2506": false,
		// no JSON
		"ByteDance/Seed-2.0-code": false,
	} {
		if compatible[id] != want {
			t.Errorf("%s compatible %v, want %v", id, compatible[id], want)
		}
	}

	if _, err := parseModelList([]byte(`{"error": "down"}`)); err == nil {
		t.Error("an object read as a list")
	}
}

// modelServer serves the recorded model list, or 503 while down.
type modelServer struct {
	mu      sync.Mutex
	down    bool
	fetches int
	srv     *httptest.Server
}

func newModelServer(t *testing.T) *modelServer {
	data := modelListFixture(t)
	s := &modelServer{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.fetches++
		if s.down {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(data)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *modelServer) set(down bool) (fetches int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
	return s.fetches
}

func TestCatalogRefresh(t *testing.T) {
	s := newModelServer(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	c := &Catalog{URL: s.srv.URL, Now: func() time.Time { return now }}
	ctx := context.Background()
	list := func() (int, error) {
		t.Helper()
		l, err := c.List(ctx)
		return len(l.Chat), err
	}

	// Not loaded until asked for; a first failure is an error.
	s.set(true)
	if n, err := list(); err == nil || n != 0 {
		t.Fatalf("with DeepInfra down at first: %d models, %v", n, err)
	}
	s.set(false)
	if n, err := list(); err != nil || n != 8 {
		t.Fatalf("first load: %d models, %v", n, err)
	}
	fetches := s.set(false)
	now = now.Add(23 * time.Hour)
	if n, err := list(); err != nil || n != 8 || s.set(false) != fetches {
		t.Fatalf("within a day: %d models, %v, %d fetches", n, err, s.set(false)-fetches)
	}

	// A failed refresh keeps the list, and is tried again only after a while.
	s.set(true)
	now = now.Add(2 * time.Hour)
	if n, err := list(); err != nil || n != 8 || s.set(true) != fetches+1 {
		t.Fatalf("failed refresh: %d models, %v, %d fetches", n, err, s.set(true)-fetches)
	}
	now = now.Add(time.Minute)
	if _, err := list(); err != nil || s.set(false) != fetches+1 {
		t.Fatalf("right after a failed refresh: %v, %d fetches", err, s.set(false)-fetches)
	}
	now = now.Add(catalogRetry)
	if n, err := list(); err != nil || n != 8 || s.set(false) != fetches+2 {
		t.Fatalf("refreshed: %d models, %v, %d fetches", n, err, s.set(false)-fetches)
	}
}
