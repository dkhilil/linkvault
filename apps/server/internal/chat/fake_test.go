package chat

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeProvider is an OpenAI-compatible API: embeddings are bags of words
// (each word lights one dimension), so texts sharing words are near; the
// chat model streams answer back in two pieces. Asked for a chat's title it
// answers `"Fake title."`, for a chat's summary the user's questions in it,
// for an evaluation question the passage's first words. The reranking
// model scores a document by the share of the query's words it has, so,
// unlike the embeddings, a long passage loses nothing for its other words.
type fakeProvider struct {
	mu sync.Mutex
	// embedded counts the inputs embedded, reranked the reranking calls.
	embedded, reranked int
	// failRerank makes the reranking calls answer 500.
	failRerank bool
	// chats are the messages of each chat request, streamed those of the
	// streamed ones (the answers).
	chats, streamed [][]Message
	// models are the models of the chat requests (JSON and streamed) and
	// rerankModels those of the reranking calls, in order.
	models, rerankModels []string
	// fail makes every request answer 500, failStream the streamed ones
	// and failJSON those for a JSON object.
	fail, failStream, failJSON bool
	// cut ends a streamed answer with an error after its first piece; hold
	// keeps it waiting after its first piece until the request is
	// cancelled.
	cut, hold bool
	answer    []string
	// pick answers a request for a JSON object (choosing a collection) from
	// the user message; nil answers that nothing fits.
	pick func(prompt string) string
	srv  *httptest.Server
}

func newFakeProvider(t *testing.T) *fakeProvider {
	f := &fakeProvider{answer: []string{"Found it ", "in [1]."}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeProvider) provider() *Provider {
	return &Provider{Settings: Settings{APIKey: "test-key", BaseURL: f.srv.URL, Model: "chat-model",
		EmbeddingModel: "embed-model", RerankModel: "rerank-model", RerankURL: f.srv.URL + "/inference",
		Interval: time.Millisecond}}
}

func words(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !('a' <= r && r <= 'z' || '0' <= r && r <= '9')
	})
}

// overlap is the share of query's distinct words that document has.
func overlap(query, document string) float64 {
	has := map[string]bool{}
	for _, w := range words(document) {
		has[w] = true
	}
	asked := map[string]bool{}
	found := 0
	for _, w := range words(query) {
		if !asked[w] {
			asked[w] = true
			if has[w] {
				found++
			}
		}
	}
	if len(asked) == 0 {
		return 0
	}
	return float64(found) / float64(len(asked))
}

func embedWords(text string) []float32 {
	v := make([]float32, Dimensions)
	for _, w := range words(text) {
		h := fnv.New32a()
		h.Write([]byte(w))
		v[h.Sum32()%Dimensions]++
	}
	var norm float64
	for _, x := range v {
		norm += float64(x * x)
	}
	if norm == 0 {
		v[0] = 1
		return v
	}
	for i := range v {
		v[i] /= float32(math.Sqrt(norm))
	}
	return v
}

func (f *fakeProvider) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	fail := f.fail
	f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer test-key" {
		http.Error(w, "no key", http.StatusUnauthorized)
		return
	}
	if fail {
		http.Error(w, `{"error":"down"}`, http.StatusInternalServerError)
		return
	}
	f.mu.Lock()
	failStream, failJSON, cut, hold, failRerank := f.failStream, f.failJSON, f.cut, f.hold, f.failRerank
	f.mu.Unlock()
	rerankModel, reranking := strings.CutPrefix(r.URL.Path, "/inference/")
	switch {
	case reranking:
		var req struct {
			Queries   []string `json:"queries"`
			Documents []string `json:"documents"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.reranked++
		f.rerankModels = append(f.rerankModels, rerankModel)
		f.mu.Unlock()
		if failRerank {
			http.Error(w, `{"error":"down"}`, http.StatusInternalServerError)
			return
		}
		scores := make([]float64, len(req.Documents))
		tokens := 0
		for i, d := range req.Documents {
			scores[i] = overlap(req.Queries[0], d)
			tokens += len(words(req.Queries[0])) + len(words(d))
		}
		json.NewEncoder(w).Encode(map[string]any{"scores": scores, "input_tokens": tokens})
	case r.URL.Path == "/embeddings":
		var req struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		data := make([]map[string]any, len(req.Input))
		for i, in := range req.Input {
			data[i] = map[string]any{"index": i, "embedding": embedWords(in)}
		}
		f.mu.Lock()
		f.embedded += len(req.Input)
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	case r.URL.Path == "/chat/completions":
		var req struct {
			Model    string    `json:"model"`
			Messages []Message `json:"messages"`
			Stream   bool      `json:"stream"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.chats = append(f.chats, req.Messages)
		f.models = append(f.models, req.Model)
		if req.Stream {
			f.streamed = append(f.streamed, req.Messages)
		}
		pick := f.pick
		f.mu.Unlock()
		if !req.Stream {
			if failJSON {
				http.Error(w, `{"error":"down"}`, http.StatusInternalServerError)
				return
			}
			last := req.Messages[len(req.Messages)-1].Content
			content := `{"collection": 0, "alternatives": [], "tags": [], "sure": false}`
			switch {
			case req.Messages[0].Content == titleInstructions:
				content = `{"title": " \"Fake title.\" "}`
			case req.Messages[0].Content == questionInstructions:
				passage := words(last[strings.Index(last, "Passage:"):])[1:]
				data, _ := json.Marshal(map[string]string{"question": strings.Join(passage[:min(len(passage), 6)], " ") + "?"})
				content = string(data)
			case req.Messages[0].Content == summaryInstructions:
				var asked []string
				for _, line := range strings.Split(last, "\n") {
					if q, ok := strings.CutPrefix(line, "User: "); ok {
						asked = append(asked, q)
					}
				}
				data, _ := json.Marshal(map[string]string{"summary": "The user asked: " + strings.Join(asked, " ")})
				content = string(data)
			case pick != nil:
				content = pick(last)
			}
			json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
			return
		}
		if failStream {
			http.Error(w, `{"error":"down"}`, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for i, piece := range f.answer {
			data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": piece}}}})
			fmt.Fprintf(w, "data: %s\n\n", data)
			if i > 0 {
				continue
			}
			if cut {
				fmt.Fprint(w, "data: {\"error\": {\"message\": \"overloaded\"}}\n\n")
				return
			}
			if hold {
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
				}
				return
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeProvider) embeddedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.embedded
}

func (f *fakeProvider) rerankCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reranked
}

func (f *fakeProvider) setFail(fail bool) {
	f.mu.Lock()
	f.fail = fail
	f.mu.Unlock()
}

// set changes the fake's behaviour between requests.
func (f *fakeProvider) set(change func(f *fakeProvider)) {
	f.mu.Lock()
	change(f)
	f.mu.Unlock()
}

// lastStreamed is the messages of the latest answer asked for.
func (f *fakeProvider) lastStreamed() []Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.streamed) == 0 {
		return nil
	}
	return f.streamed[len(f.streamed)-1]
}
