package chat

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dkhilil/linkvault/apps/server/internal/api"
	"github.com/dkhilil/linkvault/apps/server/internal/httpx"
	"github.com/dkhilil/linkvault/apps/server/internal/validate"
)

// The InstanceSetting keys of the administrator's choice of models.
const (
	chatModelKey   = "chatModel"
	rerankModelKey = "chatRerankModel"
)

// choiceTTL is how long a read of the stored choice is used: a change made
// on another replica, or seen by the background jobs, takes effect within
// it. The handler that stores a change uses it at once.
const choiceTTL = 30 * time.Second

const (
	modelListFailed   = "Couldn't load DeepInfra's model list; try again later."
	modelNotListed    = "This model isn't in DeepInfra's current list."
	modelIncompatible = "LinkVault needs a chat model that can answer in JSON and have its reasoning turned off."
)

// ModelChoice is the administrator's choice of the chat's models, stored in
// InstanceSetting. A model not chosen is the environment's (Settings).
type ModelChoice struct {
	Pool api.Querier
	// Now is time.Now outside tests.
	Now func() time.Time

	mu            sync.Mutex
	read          time.Time
	model, rerank string
}

func (c *ModelChoice) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// readChoice is the stored choice, "" for a model not chosen.
func readChoice(ctx context.Context, q api.Querier) (model, rerank string, err error) {
	rows, err := q.Query(ctx, `SELECT key, value FROM "InstanceSetting" WHERE key = ANY($1)`,
		[]string{chatModelKey, rerankModelKey})
	if err != nil {
		return "", "", err
	}
	var key, value string
	_, err = pgx.ForEachRow(rows, []any{&key, &value}, func() error {
		if key == chatModelKey {
			model = value
		} else {
			rerank = value
		}
		return nil
	})
	return model, rerank, err
}

// get is the stored choice, read again once choiceTTL old. While the
// database can't be read the last choice read stays, the environment's
// models before any.
func (c *ModelChoice) get(ctx context.Context) (model, rerank string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if !c.read.IsZero() && now.Sub(c.read) < choiceTTL {
		return c.model, c.rerank
	}
	model, rerank, err := readChoice(ctx, c.Pool)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("reading the chosen chat models failed", "error", err)
		}
		return c.model, c.rerank
	}
	c.model, c.rerank, c.read = model, rerank, now
	return model, rerank
}

// set stores the model chosen under key, or forgets it for "".
func (c *ModelChoice) set(ctx context.Context, key, model string) error {
	var err error
	if model == "" {
		_, err = c.Pool.Exec(ctx, `DELETE FROM "InstanceSetting" WHERE key = $1`, key)
	} else {
		_, err = c.Pool.Exec(ctx, `INSERT INTO "InstanceSetting" (key, value, "updatedAt") VALUES ($1, $2, $3)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, "updatedAt" = EXCLUDED."updatedAt"`,
			key, model, c.now().UTC().Truncate(time.Millisecond))
	}
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.read = time.Time{}
	c.mu.Unlock()
	return nil
}

// updateModelSchema is UpdateChatModelSchema.
var updateModelSchema = validate.Object(
	validate.Field{Name: "kind", Schema: validate.Enum("chat", "rerank")},
	validate.Field{Name: "model", Schema: validate.Nullable(validate.String().Trim().Min(1).Max(200))},
)

// modelPicker is what a picker of the administrator's settings shows: the
// models to choose from, the one chosen (null for the environment's) and
// the environment's (null when reranking is off).
type modelPicker struct {
	Models   []ModelInfo `json:"models"`
	Selected *string     `json:"selected"`
	Default  *string     `json:"default"`
}

type modelsResponse struct {
	Chat   modelPicker `json:"chat"`
	Rerank modelPicker `json:"rerank"`
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// admin reports whether the signed-in user is the instance's administrator,
// answering otherwise.
func (h *Handler) admin(w http.ResponseWriter, r *http.Request) bool {
	user, ok := h.User(w, r)
	if !ok {
		return false
	}
	if !h.IsAdmin(user.ID) {
		httpx.Response(w, http.StatusForbidden, "Forbidden.")
		return false
	}
	return true
}

// models is GET /api/v1/chat/models, the administrator's choice of the
// answering and reranking models among DeepInfra's.
func (h *Handler) models(w http.ResponseWriter, r *http.Request) {
	if !h.enabled(w) || !h.admin(w, r) {
		return
	}
	list, err := h.Catalog.List(r.Context())
	if err != nil {
		slog.Warn("loading the chat's model list failed", "error", err)
		httpx.Response(w, http.StatusBadGateway, modelListFailed)
		return
	}
	h.writeModels(w, r, list)
}

func (h *Handler) writeModels(w http.ResponseWriter, r *http.Request, list ModelList) {
	model, rerank, err := readChoice(r.Context(), h.Pool)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	s := h.Provider.Settings
	httpx.Response(w, http.StatusOK, modelsResponse{
		Chat:   modelPicker{Models: nonNil(list.Chat), Selected: nullable(model), Default: nullable(s.Model)},
		Rerank: modelPicker{Models: nonNil(list.Rerank), Selected: nullable(rerank), Default: nullable(s.RerankModel)},
	})
}

// setModel is PUT /api/v1/chat/models: chooses the answering ("chat") or
// reranking ("rerank") model, or goes back to the environment's for null.
// It answers with the choice as GET does.
func (h *Handler) setModel(w http.ResponseWriter, r *http.Request) {
	if !h.enabled(w) || !h.admin(w, r) || h.DemoBlocked(w) {
		return
	}
	body, ok := httpx.ReadBody(w, r)
	if !ok {
		return
	}
	parsed, problem := validate.Parse(updateModelSchema, body)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	data := parsed.(map[string]any)
	model, _ := data["model"].(string)
	ctx := r.Context()
	list, err := h.Catalog.List(ctx)
	if err != nil {
		slog.Warn("loading the chat's model list failed", "error", err)
		httpx.Response(w, http.StatusBadGateway, modelListFailed)
		return
	}
	key, models := chatModelKey, list.Chat
	if data["kind"] == "rerank" {
		key, models = rerankModelKey, list.Rerank
	}
	if model != "" {
		m, ok := findModel(models, model)
		if !ok {
			httpx.Response(w, http.StatusBadRequest, modelNotListed)
			return
		}
		if !m.Compatible {
			httpx.Response(w, http.StatusBadRequest, modelIncompatible)
			return
		}
	}
	if err := h.Provider.Choice.set(ctx, key, model); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	h.writeModels(w, r, list)
}
