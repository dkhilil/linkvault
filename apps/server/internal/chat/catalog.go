package chat

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// catalogRefresh is how long a fetched model list is used: DeepInfra
	// adds and retires models every few weeks, not by the hour.
	catalogRefresh = 24 * time.Hour
	// catalogRetry spaces the attempts while the list can't be refreshed,
	// so a DeepInfra outage doesn't cost every request a failing fetch.
	catalogRetry = 10 * time.Minute
	// catalogMaxBytes bounds the list read (about 0.5 MB for 430 models).
	catalogMaxBytes = 16 << 20
)

// ModelInfo is a model of DeepInfra's list as the administrator's model
// pickers show it.
type ModelInfo struct {
	ID string `json:"id"`
	// InputPrice and OutputPrice are US dollars per million tokens, null
	// when not charged by the token that way (rerankers have no output).
	InputPrice  *float64 `json:"inputPrice"`
	OutputPrice *float64 `json:"outputPrice"`
	// Context is the context length in tokens, 0 when the list has none.
	Context int      `json:"context"`
	Tags    []string `json:"tags"`
	// Compatible is whether LinkVault can use it in this role. A chat model
	// must answer in JSON (titles, summaries, suggestions ask for an object)
	// and let reasoning be turned off (every call sends reasoning_effort
	// "none"). Every reranker takes the inference API's queries/documents.
	Compatible bool `json:"compatible"`
}

// ModelList is the current models of DeepInfra's list that can answer the
// chat (text generation) and that can rerank its passages, by id.
type ModelList struct {
	Chat   []ModelInfo
	Rerank []ModelInfo
}

func findModel(models []ModelInfo, id string) (ModelInfo, bool) {
	i := slices.IndexFunc(models, func(m ModelInfo) bool { return m.ID == id })
	if i < 0 {
		return ModelInfo{}, false
	}
	return models[i], true
}

// deepInfraModel is an entry of GET https://api.deepinfra.com/models/list.
type deepInfraModel struct {
	Name    string   `json:"model_name"`
	Type    string   `json:"type"`
	Tags    []string `json:"tags"`
	Pricing struct {
		// "tokens" (input and output), "input_tokens", "image_units", ...
		Type   string   `json:"type"`
		Input  *float64 `json:"cents_per_input_token"`
		Output *float64 `json:"cents_per_output_token"`
	} `json:"pricing"`
	MaxTokens *int `json:"max_tokens"`
	// Deprecated is when the model is (or was) retired, a Unix time; null
	// for a current model. A model about to be retired is no better a
	// choice than a retired one, so either is left out.
	Deprecated *float64 `json:"deprecated"`
}

// perMillion turns cents per token into dollars per million tokens, rounded
// past the float noise of the conversion.
func perMillion(cents *float64) *float64 {
	if cents == nil {
		return nil
	}
	v := math.Round(*cents*1e4*1e6) / 1e6
	return &v
}

// parseModelList reads DeepInfra's model list.
func parseModelList(data []byte) (ModelList, error) {
	var entries []deepInfraModel
	if err := json.Unmarshal(data, &entries); err != nil {
		return ModelList{}, fmt.Errorf("reading the model list: %w", err)
	}
	var list ModelList
	for _, e := range entries {
		if e.Deprecated != nil || e.Name == "" {
			continue
		}
		m := ModelInfo{ID: e.Name, InputPrice: perMillion(e.Pricing.Input), Tags: e.Tags}
		if m.Tags == nil {
			m.Tags = []string{}
		}
		if e.MaxTokens != nil {
			m.Context = *e.MaxTokens
		}
		switch e.Type {
		case "text-generation":
			m.OutputPrice = perMillion(e.Pricing.Output)
			m.Compatible = slices.Contains(e.Tags, "json") && slices.Contains(e.Tags, "can-disable-reasoning")
			list.Chat = append(list.Chat, m)
		case "reranker":
			m.Compatible = true
			list.Rerank = append(list.Rerank, m)
		}
	}
	byID := func(a, b ModelInfo) int { return cmp.Compare(strings.ToLower(a.ID), strings.ToLower(b.ID)) }
	slices.SortFunc(list.Chat, byID)
	slices.SortFunc(list.Rerank, byID)
	return list, nil
}

// Catalog keeps DeepInfra's model list in memory: fetched on first use and
// again once it is catalogRefresh old. A failed refresh keeps the list it
// had.
type Catalog struct {
	// URL is CHAT_MODELS_URL.
	URL string
	// HTTP fetches the list; nil means a client with a 15 s timeout.
	HTTP *http.Client
	// Now is time.Now outside tests.
	Now func() time.Time

	mu      sync.Mutex
	list    *ModelList
	fetched time.Time
	tried   time.Time
}

var catalogHTTP = &http.Client{Timeout: 15 * time.Second}

// List is the model list, fetched when it is missing or stale.
func (c *Catalog) List(ctx context.Context) (ModelList, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.list != nil && (now.Sub(c.fetched) < catalogRefresh || now.Sub(c.tried) < catalogRetry) {
		return *c.list, nil
	}
	c.tried = now
	list, err := c.fetch(ctx)
	if err != nil {
		if c.list != nil {
			slog.Warn("refreshing the chat's model list failed, keeping the previous one", "error", err)
			return *c.list, nil
		}
		return ModelList{}, err
	}
	c.list, c.fetched = &list, now
	return list, nil
}

func (c *Catalog) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Catalog) fetch(ctx context.Context) (ModelList, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL, nil)
	if err != nil {
		return ModelList{}, err
	}
	client := c.HTTP
	if client == nil {
		client = catalogHTTP
	}
	resp, err := client.Do(req)
	if err != nil {
		return ModelList{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ModelList{}, fmt.Errorf("the model list answered %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, catalogMaxBytes))
	if err != nil {
		return ModelList{}, err
	}
	list, err := parseModelList(data)
	if err == nil && len(list.Chat) == 0 {
		// A changed format would read as no models; keeping the previous
		// list beats leaving the pickers empty.
		err = fmt.Errorf("the model list has no text-generation models")
	}
	return list, err
}
