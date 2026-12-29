// Package chat answers questions about a user's bookmarks (retrieval
// augmented generation): the background Indexer cuts each link into passages
// and stores their embeddings with pgvector, and the Handler finds the
// passages nearest a question and has a chat model answer from them, citing
// its sources. Both models are reached through an OpenAI-compatible API
// (DeepInfra by default); a reranking model, through DeepInfra's inference
// API, orders the passages found before the model reads them.
package chat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/dkhilil/linkvault/apps/server/internal/js"
)

// Dimensions is the size of the embeddings LinkPassage.embedding holds
// (vector(1024)); the embedding model must produce it.
const Dimensions = 1024

// Settings are the environment variables the chat reads.
type Settings struct {
	// APIKey is CHAT_API_KEY; the chat is off without it.
	APIKey string
	// BaseURL is CHAT_API_URL, the OpenAI-compatible API
	// (https://api.deepinfra.com/v1/openai).
	BaseURL string
	// Model is CHAT_MODEL, the model that answers (Qwen/Qwen4-35B-A3B)
	// unless the administrator chose another (ModelChoice).
	Model string
	// EmbeddingModel is CHAT_EMBEDDING_MODEL (BAAI/bge-m3), which must make
	// vectors of Dimensions numbers. Changing it indexes every link again.
	EmbeddingModel string
	// RerankModel is CHAT_RERANK_MODEL (Qwen/Qwen3-Reranker-0.6B), empty when
	// the variable is "off": then the passages keep the order of the search.
	// On 100 questions about real bookmarks the 0.6B model ranked as well as
	// the 4B one (MRR 0.87 against 0.59 without reranking) at about 1 s
	// instead of 1.4 s (p90 1.4 s against 3.1 s), and never ran past the
	// timeout, which the 4B model did for 13 of them. The administrator's
	// choice (ModelChoice) overrides it.
	RerankModel string
	// RerankURL is CHAT_RERANK_URL, the inference API the reranking model is
	// called at, as RerankURL/RerankModel
	// (https://api.deepinfra.com/v1/inference).
	RerankURL string
	// ModelsURL is CHAT_MODELS_URL, DeepInfra's list of models the
	// administrator chooses from (https://api.deepinfra.com/models/list).
	ModelsURL string
	// Interval is ARCHIVE_SCRIPT_INTERVAL seconds (10), the indexing's pause
	// once every link is indexed.
	Interval time.Duration
	// AutoFile is AUTO_FILE (on unless "false"): a new link saved to
	// Unorganized is filed at once when its suggestion is clear.
	AutoFile bool
}

// LoadSettings reads the settings with getenv (os.Getenv outside tests).
func LoadSettings(getenv func(string) string) Settings {
	or := func(key, fallback string) string {
		if v := getenv(key); v != "" {
			return v
		}
		return fallback
	}
	interval := 10.0
	if n := js.Number(getenv("ARCHIVE_SCRIPT_INTERVAL")); n > 0 && n < 1e6 {
		interval = n
	}
	rerankModel := or("CHAT_RERANK_MODEL", "Qwen/Qwen3-Reranker-0.6B")
	if rerankModel == "off" {
		rerankModel = ""
	}
	return Settings{
		APIKey:         getenv("CHAT_API_KEY"),
		BaseURL:        strings.TrimSuffix(or("CHAT_API_URL", "https://api.deepinfra.com/v1/openai"), "/"),
		Model:          or("CHAT_MODEL", "Qwen/Qwen4-35B-A3B"),
		EmbeddingModel: or("CHAT_EMBEDDING_MODEL", "BAAI/bge-m3"),
		RerankModel:    rerankModel,
		RerankURL:      strings.TrimSuffix(or("CHAT_RERANK_URL", "https://api.deepinfra.com/v1/inference"), "/"),
		ModelsURL:      or("CHAT_MODELS_URL", "https://api.deepinfra.com/models/list"),
		Interval:       time.Duration(interval * float64(time.Second)),
		AutoFile:       getenv("AUTO_FILE") != "false",
	}
}

// Enabled reports whether a model provider is configured.
func (s Settings) Enabled() bool { return s.APIKey != "" }

// Reranks reports whether found passages are ordered by the reranking model
// of the environment.
func (s Settings) Reranks() bool { return s.RerankModel != "" }

// rerankTimeout bounds one reranking call: past it the chat answers from the
// search's order rather than keep the user waiting.
const rerankTimeout = 5 * time.Second

// Provider calls the OpenAI-compatible API.
type Provider struct {
	Settings Settings
	// HTTP makes the requests; nil means a client whose only limit is the
	// time to the response headers (answers stream for as long as they take).
	HTTP *http.Client
	// Choice is the administrator's choice of models; nil uses Settings'.
	Choice *ModelChoice
}

// Model is the model that answers: the administrator's choice, else
// CHAT_MODEL.
func (p *Provider) Model(ctx context.Context) string {
	if p.Choice != nil {
		if model, _ := p.Choice.get(ctx); model != "" {
			return model
		}
	}
	return p.Settings.Model
}

// RerankModel is the model that orders found passages: the administrator's
// choice, else CHAT_RERANK_MODEL; "" when reranking is off.
func (p *Provider) RerankModel(ctx context.Context) string {
	if p.Choice != nil {
		if _, rerank := p.Choice.get(ctx); rerank != "" {
			return rerank
		}
	}
	return p.Settings.RerankModel
}

var defaultHTTP = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	ResponseHeaderTimeout: 90 * time.Second,
	IdleConnTimeout:       90 * time.Second,
}}

func (p *Provider) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return defaultHTTP
}

// ProviderError is an answer from the API other than 200.
type ProviderError struct {
	Status  int
	Message string
}

func (e *ProviderError) Error() string {
	return fmt.Sprintf("model provider answered %d: %s", e.Status, e.Message)
}

// post sends body to path of the OpenAI-compatible API.
func (p *Provider) post(ctx context.Context, path string, body any) (*http.Response, error) {
	return p.postURL(ctx, p.Settings.BaseURL+path, body)
}

func (p *Provider) postURL(ctx context.Context, url string, body any) (*http.Response, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+p.Settings.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, &ProviderError{Status: resp.StatusCode, Message: strings.TrimSpace(string(msg))}
	}
	return resp, nil
}

// Embed returns the embedding of each input, in order.
func (p *Provider) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	resp, err := p.post(ctx, "/embeddings", map[string]any{
		"model": p.Settings.EmbeddingModel, "input": inputs, "encoding_format": "float",
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("reading the embeddings: %w", err)
	}
	vectors := make([][]float32, len(inputs))
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= len(inputs) || len(d.Embedding) != Dimensions {
			return nil, fmt.Errorf("embedding %d has %d numbers, want %d", d.Index, len(d.Embedding), Dimensions)
		}
		vectors[d.Index] = d.Embedding
	}
	for i, v := range vectors {
		if v == nil {
			return nil, fmt.Errorf("no embedding for input %d", i)
		}
	}
	return vectors, nil
}

// Rerank scores how well each document answers query with the reranking
// model given, higher better, in the documents' order; inputTokens is what
// the call is billed for.
func (p *Provider) Rerank(ctx context.Context, model, query string, documents []string) (scores []float64, inputTokens int, err error) {
	ctx, cancel := context.WithTimeout(ctx, rerankTimeout)
	defer cancel()
	resp, err := p.postURL(ctx, p.Settings.RerankURL+"/"+model, map[string]any{
		// One query is paired with every document.
		"queries": []string{query}, "documents": documents,
	})
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	var out struct {
		Scores      []float64 `json:"scores"`
		InputTokens int       `json:"input_tokens"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, 0, fmt.Errorf("reading the reranking: %w", err)
	}
	if len(out.Scores) != len(documents) {
		return nil, 0, fmt.Errorf("the reranking has %d scores for %d documents", len(out.Scores), len(documents))
	}
	return out.Scores, out.InputTokens, nil
}

// Message is one turn of a conversation.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ErrBadAnswer is an answer that isn't the JSON object asked for: asking
// again likely gives the same, unlike a provider failure.
var ErrBadAnswer = errors.New("the model's answer is not the JSON asked for")

// CompleteJSON has the chat model answer messages with one JSON object,
// decoded into out.
func (p *Provider) CompleteJSON(ctx context.Context, messages []Message, maxTokens int, out any) error {
	resp, err := p.post(ctx, "/chat/completions", map[string]any{
		"model":            p.Model(ctx),
		"messages":         messages,
		"response_format":  map[string]string{"type": "json_object"},
		"reasoning_effort": "none",
		"temperature":      0,
		"max_tokens":       maxTokens,
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var answer struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		return fmt.Errorf("reading the answer: %w", err)
	}
	if len(answer.Choices) == 0 {
		return fmt.Errorf("%w: no choices", ErrBadAnswer)
	}
	// Some models wrap the object in a Markdown code block anyway.
	content := answer.Choices[0].Message.Content
	start, end := strings.IndexByte(content, '{'), strings.LastIndexByte(content, '}')
	if start < 0 || end < start {
		return fmt.Errorf("%w: %.200q", ErrBadAnswer, content)
	}
	if err := json.Unmarshal([]byte(content[start:end+1]), out); err != nil {
		return fmt.Errorf("%w: %v", ErrBadAnswer, err)
	}
	return nil
}

// Stream has the chat model answer messages, passing each piece of the
// answer to onDelta as it arrives.
func (p *Provider) Stream(ctx context.Context, messages []Message, onDelta func(string) error) error {
	resp, err := p.post(ctx, "/chat/completions", map[string]any{
		"model":    p.Model(ctx),
		"messages": messages,
		"stream":   true,
		// Answers start at once instead of after a hidden reasoning pass;
		// retrieval already did the work of finding what to say.
		"reasoning_effort": "none",
		"temperature":      0.3,
		"max_tokens":       1500,
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			return nil
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return fmt.Errorf("reading the answer: %w", err)
		}
		if chunk.Error != nil {
			return &ProviderError{Status: http.StatusOK, Message: chunk.Error.Message}
		}
		for _, c := range chunk.Choices {
			if c.Delta.Content != "" {
				if err := onDelta(c.Delta.Content); err != nil {
					return err
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return errors.New("the answer ended without [DONE]")
}
