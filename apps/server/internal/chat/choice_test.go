package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dkhilil/linkvault/apps/server/internal/validate/zodtest"
)

func TestUpdateModelSchemaMatchesZod(t *testing.T) {
	zodtest.Compare(t, zodtest.Case{
		JS: `S.UpdateChatModelSchema`,
		Go: updateModelSchema,
		Inputs: []string{
			`null`, `{}`, `{"kind": "chat"}`, `{"kind": "chat", "model": null}`, `{"kind": "rerank", "model": " a/b "}`,
			`{"kind": "embedding", "model": "a/b"}`, `{"kind": "chat", "model": ""}`, `{"kind": "chat", "model": "   "}`,
			`{"kind": "chat", "model": 5}`, `{"kind": "chat", "model": "` + strings.Repeat("m", 201) + `"}`,
			`{"kind": "chat", "model": "` + strings.Repeat("m", 200) + `", "extra": true}`,
		},
	})
}

type pickerBody struct {
	Models   []ModelInfo
	Selected *string
	Default  *string
}

type modelsBody struct {
	Chat, Rerank pickerBody
}

// modelEnv is the chat's env with the model list served from the recorded
// fixture and the administrator's choice stored.
func modelEnv(t *testing.T) (env, *modelServer) {
	e := newEnv(t)
	s := newModelServer(t)
	e.h.Catalog = &Catalog{URL: s.srv.URL}
	e.h.Provider.Choice = &ModelChoice{Pool: e.Deps.Pool}
	clear := func() { e.Exec(`DELETE FROM "InstanceSetting" WHERE key IN ('chatModel', 'chatRerankModel')`) }
	clear()
	t.Cleanup(clear)
	return e, s
}

func (e env) models(token string) (modelsBody, int) {
	e.T.Helper()
	r := e.Request("GET", "/api/v1/chat/models", nil, token)
	return decodeModels(e.T, r.Code, r.Body)
}

func (e env) setModel(token string, body any) (modelsBody, int, string) {
	e.T.Helper()
	r := e.Request("PUT", "/api/v1/chat/models", body, token)
	if r.Code != http.StatusOK {
		msg, _ := r.Response().(string)
		return modelsBody{}, r.Code, msg
	}
	b, code := decodeModels(e.T, r.Code, r.Body)
	return b, code, ""
}

func decodeModels(t testing.TB, code int, data []byte) (modelsBody, int) {
	t.Helper()
	var body struct{ Response modelsBody }
	if code == http.StatusOK {
		if err := json.Unmarshal(data, &body); err != nil {
			t.Fatal(err)
		}
	}
	return body.Response, code
}

func str(p *string) string {
	if p == nil {
		return "<null>"
	}
	return *p
}

func TestChatModels(t *testing.T) {
	e, s := modelEnv(t)
	admin, user := e.User("models-admin"), e.User("models-user")
	e.Deps.Config.AdminID = float64(admin.ID)

	for _, r := range []struct {
		method string
		body   any
	}{{"GET", nil}, {"PUT", map[string]any{"kind": "chat", "model": "deepseek-ai/DeepSeek-V4-Flash"}}} {
		if res := e.Request(r.method, "/api/v1/chat/models", r.body, user.Token); res.Code != http.StatusForbidden {
			t.Errorf("%s by another user: %d", r.method, res.Code)
		}
		if res := e.Request(r.method, "/api/v1/chat/models", r.body, ""); res.Code != http.StatusUnauthorized {
			t.Errorf("%s signed out: %d", r.method, res.Code)
		}
	}

	got, code := e.models(admin.Token)
	if code != http.StatusOK || len(got.Chat.Models) != 8 || len(got.Rerank.Models) != 5 ||
		got.Chat.Selected != nil || str(got.Chat.Default) != "chat-model" ||
		got.Rerank.Selected != nil || str(got.Rerank.Default) != "rerank-model" {
		t.Fatalf("%d %+v", code, got)
	}

	for _, c := range []struct {
		body   map[string]any
		status int
		msg    string
	}{
		{map[string]any{"kind": "chat", "model": "nobody/Nothing-1B"}, http.StatusBadRequest, modelNotListed},
		// retired
		{map[string]any{"kind": "chat", "model": "zai-org/GLM-5.1"}, http.StatusBadRequest, modelNotListed},
		// a reranker isn't a chat model, nor the other way round
		{map[string]any{"kind": "chat", "model": "Qwen/Qwen3-Reranker-4B"}, http.StatusBadRequest, modelNotListed},
		{map[string]any{"kind": "rerank", "model": "deepseek-ai/DeepSeek-V4-Flash"}, http.StatusBadRequest, modelNotListed},
		// reasoning can't be turned off
		{map[string]any{"kind": "chat", "model": "Qwen/Qwen3.5-397B-A17B"}, http.StatusBadRequest, modelIncompatible},
		// no JSON
		{map[string]any{"kind": "chat", "model": "ByteDance/Seed-2.0-code"}, http.StatusBadRequest, modelIncompatible},
		{map[string]any{"kind": "embedding", "model": "BAAI/bge-m3"}, http.StatusBadRequest, ""},
	} {
		if _, code, msg := e.setModel(admin.Token, c.body); code != c.status || c.msg != "" && msg != c.msg {
			t.Errorf("%v: %d %q", c.body, code, msg)
		}
	}
	if got, _ := e.models(admin.Token); got.Chat.Selected != nil || got.Rerank.Selected != nil {
		t.Fatalf("a refused choice was stored: %+v", got)
	}

	got, code, msg := e.setModel(admin.Token, map[string]any{"kind": "chat", "model": " deepseek-ai/DeepSeek-V4-Flash "})
	if code != http.StatusOK || str(got.Chat.Selected) != "deepseek-ai/DeepSeek-V4-Flash" || got.Rerank.Selected != nil {
		t.Fatalf("choosing the chat model: %d %q %+v", code, msg, got)
	}
	got, code, msg = e.setModel(admin.Token, map[string]any{"kind": "rerank", "model": "Qwen/Qwen3-Reranker-4B"})
	if code != http.StatusOK || str(got.Rerank.Selected) != "Qwen/Qwen3-Reranker-4B" || str(got.Chat.Selected) != "deepseek-ai/DeepSeek-V4-Flash" {
		t.Fatalf("choosing the reranker: %d %q %+v", code, msg, got)
	}

	// The chosen models answer, title and rerank at once, in place of the
	// environment's.
	c := e.collection(admin.ID, "Models")
	e.link(c, "Lasagna", "Bake the lasagna in a hot oven.")
	e.indexAll()
	if code, events, _ := e.ask(admin.Token, question("How hot is the lasagna oven?")); code != http.StatusOK ||
		!strings.HasSuffix(types(events), ",done") {
		t.Fatalf("chat %d %v", code, types(events))
	}
	e.fake.mu.Lock()
	models, rerankModels := slices.Clone(e.fake.models), slices.Clone(e.fake.rerankModels)
	e.fake.mu.Unlock()
	if len(models) < 2 || slices.ContainsFunc(models, func(m string) bool { return m != "deepseek-ai/DeepSeek-V4-Flash" }) {
		t.Errorf("chat requests for %q", models)
	}
	if !slices.Equal(rerankModels, []string{"Qwen/Qwen3-Reranker-4B"}) {
		t.Errorf("reranking calls with %q", rerankModels)
	}

	// Another process (the background jobs) sees the change once its read
	// of the choice is choiceTTL old.
	now := time.Now()
	jobs := &Provider{Settings: e.h.Provider.Settings, Choice: &ModelChoice{Pool: e.Deps.Pool, Now: func() time.Time { return now }}}
	ctx := context.Background()
	if m := jobs.Model(ctx); m != "deepseek-ai/DeepSeek-V4-Flash" {
		t.Errorf("jobs' model %q", m)
	}

	// Null goes back to the environment's model.
	got, code, msg = e.setModel(admin.Token, map[string]any{"kind": "chat", "model": nil})
	if code != http.StatusOK || got.Chat.Selected != nil || str(got.Rerank.Selected) != "Qwen/Qwen3-Reranker-4B" {
		t.Fatalf("going back to the default: %d %q %+v", code, msg, got)
	}
	if m := e.h.Provider.Model(ctx); m != "chat-model" {
		t.Errorf("model after the reset %q", m)
	}
	if m := jobs.Model(ctx); m != "deepseek-ai/DeepSeek-V4-Flash" {
		t.Errorf("jobs' model %q before its read expires", m)
	}
	now = now.Add(choiceTTL)
	if m, r := jobs.Model(ctx), jobs.RerankModel(ctx); m != "chat-model" || r != "Qwen/Qwen3-Reranker-4B" {
		t.Errorf("jobs' models %q, %q after its read expires", m, r)
	}

	// With the list unreachable and never loaded, nothing can be chosen.
	e.h.Catalog = &Catalog{URL: s.srv.URL}
	s.set(true)
	if _, code := e.models(admin.Token); code != http.StatusBadGateway {
		t.Errorf("list down: %d", code)
	}
	if _, code, msg := e.setModel(admin.Token, map[string]any{"kind": "chat", "model": "deepseek-ai/DeepSeek-V4-Flash"}); code != http.StatusBadGateway || msg != modelListFailed {
		t.Errorf("choosing with the list down: %d %q", code, msg)
	}
}
