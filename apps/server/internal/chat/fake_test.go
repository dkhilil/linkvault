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
// chat model streams answer back in two pieces.
type fakeProvider struct {
	mu sync.Mutex
	// embedded counts the inputs embedded.
	embedded int
	// chats are the messages of each chat request.
	chats [][]Message
	// fail makes every request answer 500.
	fail   bool
	answer []string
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
		EmbeddingModel: "embed-model", Interval: time.Millisecond}}
}

func embedWords(text string) []float32 {
	v := make([]float32, Dimensions)
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !('a' <= r && r <= 'z' || '0' <= r && r <= '9')
	}) {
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
	switch r.URL.Path {
	case "/embeddings":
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
	case "/chat/completions":
		var req struct {
			Messages []Message `json:"messages"`
			Stream   bool      `json:"stream"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.chats = append(f.chats, req.Messages)
		pick := f.pick
		f.mu.Unlock()
		if !req.Stream {
			content := `{"collection": 0, "alternatives": [], "tags": [], "sure": false}`
			if pick != nil {
				content = pick(req.Messages[len(req.Messages)-1].Content)
			}
			json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, piece := range f.answer {
			data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": piece}}}})
			fmt.Fprintf(w, "data: %s\n\n", data)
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

func (f *fakeProvider) setFail(fail bool) {
	f.mu.Lock()
	f.fail = fail
	f.mu.Unlock()
}
