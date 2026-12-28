package chat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/dkhilil/linkvault/apps/server/internal/api"
	"github.com/dkhilil/linkvault/apps/server/internal/httpx"
	"github.com/dkhilil/linkvault/apps/server/internal/js"
	"github.com/dkhilil/linkvault/apps/server/internal/validate"
)

const (
	threadNotFound          = "Chat not found."
	collectionNotAccessible = "Collection is not accessible."
	// maxMessageLength bounds a question, maxTitleLength a title the user
	// gives a thread.
	maxMessageLength, maxTitleLength = 8000, 120
)

// postChatSchema is PostChatSchema of packages/lib/schemaValidation.ts.
var postChatSchema = validate.Object(
	validate.Field{Name: "threadId", Schema: validate.Optional(validate.Number().Int())},
	validate.Field{Name: "content", Schema: validate.String().Trim().Min(1).Max(maxMessageLength)},
	validate.Field{Name: "collectionId", Schema: validate.Nullish(validate.Number().Int())},
)

// updateThreadSchema is UpdateChatThreadSchema.
var updateThreadSchema = validate.Object(
	validate.Field{Name: "title", Schema: validate.Optional(validate.String().Trim().Min(1).Max(maxTitleLength))},
	validate.Field{Name: "pinned", Schema: validate.Optional(validate.Bool())},
	validate.Field{Name: "collectionId", Schema: validate.Nullish(validate.Number().Int())},
)

// Thread is a saved chat.
type Thread struct {
	ID     int    `json:"id"`
	Title  string `json:"title"`
	Pinned bool   `json:"pinned"`
	// CollectionID is the chat's collection filter; nil searches every
	// accessible collection.
	CollectionID *int    `json:"collectionId"`
	CreatedAt    js.Time `json:"createdAt"`
	// UpdatedAt is the last activity: when a message was last stored.
	UpdatedAt js.Time `json:"updatedAt"`
}

const threadColumns = `id, title, pinned, "collectionId", "createdAt", "updatedAt"`

func scanThread(row pgx.Row) (Thread, error) {
	var t Thread
	err := row.Scan(&t.ID, &t.Title, &t.Pinned, &t.CollectionID, &t.CreatedAt, &t.UpdatedAt)
	return t, err
}

// ThreadMessage is a stored question or answer.
type ThreadMessage struct {
	ID      int    `json:"id"`
	Role    string `json:"role"`
	Content string `json:"content"`
	// Sources and Recalled are an answer's sources and the earlier threads
	// recalled for it.
	Sources  []Source         `json:"sources"`
	Recalled []RecalledThread `json:"recalled"`
	// Stopped marks a partial answer, stopped by the user or cut by an error.
	Stopped   bool    `json:"stopped"`
	CreatedAt js.Time `json:"createdAt"`
}

const messageColumns = `id, role, content, sources, recalled, stopped, "createdAt"`

func scanMessage(row pgx.Row) (ThreadMessage, error) {
	var m ThreadMessage
	err := row.Scan(&m.ID, &m.Role, &m.Content, &m.Sources, &m.Recalled, &m.Stopped, &m.CreatedAt)
	return m, err
}

// threadID reads the path's id; false for one no thread can have.
func threadID(r *http.Request) (int, bool) {
	n := js.Number(r.PathValue("id"))
	return int(n), api.PrismaInt(n)
}

// loadThread is the user's thread id; false when it is missing or someone
// else's.
func loadThread(ctx context.Context, q api.Querier, userID, id int) (Thread, bool, error) {
	t, err := scanThread(q.QueryRow(ctx, `SELECT `+threadColumns+` FROM "ChatThread" WHERE id = $1 AND "userId" = $2`, id, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return t, false, nil
	}
	return t, err == nil, err
}

// collectionArg reads a collectionId the body set (nil for null) and checks
// that the user can read it; false after answering 401.
func collectionArg(w http.ResponseWriter, v any, accessible []int) (*int, bool) {
	if v == nil {
		return nil, true
	}
	n := v.(float64)
	if !api.PrismaInt(n) || !slices.Contains(accessible, int(n)) {
		httpx.Response(w, http.StatusUnauthorized, collectionNotAccessible)
		return nil, false
	}
	id := int(n)
	return &id, true
}

// listThreads lists the user's threads that have messages, pinned first,
// then by last activity; q keeps those whose title or a message contains it.
func (h *Handler) listThreads(w http.ResponseWriter, r *http.Request) {
	if !h.enabled(w) {
		return
	}
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	q, _ := api.QueryString(r, "q")
	q = strings.TrimSpace(q)
	// LIKE's wildcards and its escape character match themselves.
	pattern := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
	rows, err := h.Pool.Query(r.Context(), `
		SELECT `+threadColumns+` FROM "ChatThread" t
		WHERE t."userId" = $1
			AND EXISTS (SELECT 1 FROM "ChatMessage" m WHERE m."threadId" = t.id)
			AND ($2 = '' OR t.title ILIKE $3
				OR EXISTS (SELECT 1 FROM "ChatMessage" m WHERE m."threadId" = t.id AND m.content ILIKE $3))
		ORDER BY t.pinned DESC, t."updatedAt" DESC, t.id DESC`, user.ID, q, pattern)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	threads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Thread, error) { return scanThread(row) })
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if threads == nil {
		threads = []Thread{}
	}
	httpx.Response(w, http.StatusOK, threads)
}

// getThread answers a thread with its messages. A source whose link was
// deleted, or moved where the user can't read it, is marked deleted.
func (h *Handler) getThread(w http.ResponseWriter, r *http.Request) {
	if !h.enabled(w) {
		return
	}
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	id, ok := threadID(r)
	thread, found := Thread{}, false
	if ok {
		var err error
		if thread, found, err = loadThread(ctx, h.Pool, user.ID, id); err != nil {
			httpx.ServerError(w, r, err)
			return
		}
	}
	if !found {
		httpx.Response(w, http.StatusNotFound, threadNotFound)
		return
	}
	rows, err := h.Pool.Query(ctx, `SELECT `+messageColumns+` FROM "ChatMessage" WHERE "threadId" = $1 ORDER BY id`, thread.ID)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	messages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ThreadMessage, error) { return scanMessage(row) })
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if messages == nil {
		messages = []ThreadMessage{}
	}
	if err := h.markDeletedSources(ctx, user.ID, messages); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	httpx.Response(w, http.StatusOK, map[string]any{"thread": thread, "messages": messages})
}

func (h *Handler) markDeletedSources(ctx context.Context, userID int, messages []ThreadMessage) error {
	var linkIDs []int
	for _, m := range messages {
		for _, s := range m.Sources {
			linkIDs = append(linkIDs, s.LinkID)
		}
	}
	if len(linkIDs) == 0 {
		return nil
	}
	ids, err := api.AccessibleCollectionIDs(ctx, h.Pool, userID)
	if err != nil {
		return err
	}
	rows, err := h.Pool.Query(ctx, `SELECT id FROM "Link" WHERE id = ANY($1) AND "collectionId" = ANY($2)`, linkIDs, ids.Accessible)
	if err != nil {
		return err
	}
	readable, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return err
	}
	for _, m := range messages {
		for i := range m.Sources {
			m.Sources[i].Deleted = !slices.Contains(readable, m.Sources[i].LinkID)
		}
	}
	return nil
}

// updateThread renames, pins or refilters a thread. It is no activity, so
// updatedAt stays.
func (h *Handler) updateThread(w http.ResponseWriter, r *http.Request) {
	if !h.enabled(w) {
		return
	}
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	body, ok := httpx.ReadBody(w, r)
	if !ok {
		return
	}
	parsed, problem := validate.Parse(updateThreadSchema, body)
	if problem != "" {
		httpx.Response(w, http.StatusBadRequest, problem)
		return
	}
	data := parsed.(map[string]any)
	ctx := r.Context()
	id, ok := threadID(r)
	thread, found := Thread{}, false
	if ok {
		var err error
		if thread, found, err = loadThread(ctx, h.Pool, user.ID, id); err != nil {
			httpx.ServerError(w, r, err)
			return
		}
	}
	if !found {
		httpx.Response(w, http.StatusNotFound, threadNotFound)
		return
	}

	var columns []string
	args := []any{thread.ID}
	set := func(column string, v any) {
		args = append(args, v)
		columns = append(columns, column+" = $"+strconv.Itoa(len(args)))
	}
	if title, ok := data["title"]; ok {
		set("title", title)
	}
	if pinned, ok := data["pinned"]; ok {
		set("pinned", pinned)
	}
	if v, ok := data["collectionId"]; ok {
		ids, err := api.AccessibleCollectionIDs(ctx, h.Pool, user.ID)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		collectionID, ok := collectionArg(w, v, ids.Accessible)
		if !ok {
			return
		}
		set(`"collectionId"`, collectionID)
	}
	if len(columns) > 0 {
		var err error
		thread, err = scanThread(h.Pool.QueryRow(ctx, `UPDATE "ChatThread" SET `+strings.Join(columns, ", ")+
			` WHERE id = $1 RETURNING `+threadColumns, args...))
		// Deleted meanwhile.
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Response(w, http.StatusNotFound, threadNotFound)
			return
		}
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
	}
	httpx.Response(w, http.StatusOK, thread)
}

// deleteThread deletes a thread with its messages.
func (h *Handler) deleteThread(w http.ResponseWriter, r *http.Request) {
	if !h.enabled(w) {
		return
	}
	user, ok := h.User(w, r)
	if !ok {
		return
	}
	id, ok := threadID(r)
	if ok {
		tag, err := h.Pool.Exec(r.Context(), `DELETE FROM "ChatThread" WHERE id = $1 AND "userId" = $2`, id, user.ID)
		if err != nil {
			httpx.ServerError(w, r, err)
			return
		}
		ok = tag.RowsAffected() == 1
	}
	if !ok {
		httpx.Response(w, http.StatusNotFound, threadNotFound)
		return
	}
	httpx.Response(w, http.StatusOK, map[string]int{"id": id})
}

// storeMessage stores a question or an answer of thread, which becomes its
// last activity, and returns them both. A nil thread is created first, for
// the user, filtered by collectionID.
func storeMessage(ctx context.Context, tx pgx.Tx, thread *Thread, userID int, collectionID *int, m ThreadMessage) (Thread, ThreadMessage, error) {
	var t Thread
	if thread == nil {
		var err error
		t, err = scanThread(tx.QueryRow(ctx, `INSERT INTO "ChatThread" ("userId", "collectionId", "createdAt", "updatedAt")
			VALUES ($1, $2, $3, $3) RETURNING `+threadColumns, userID, collectionID, m.CreatedAt))
		if err != nil {
			return t, m, err
		}
		thread = &t
	}
	sources, err := json.Marshal(m.Sources)
	if err != nil {
		return t, m, err
	}
	recalled, err := json.Marshal(m.Recalled)
	if err != nil {
		return t, m, err
	}
	stored, err := scanMessage(tx.QueryRow(ctx, `INSERT INTO "ChatMessage" ("threadId", role, content, sources, recalled, stopped, "createdAt")
		VALUES ($1, $2, $3, $4::jsonb, $5::jsonb, $6, $7) RETURNING `+messageColumns,
		thread.ID, m.Role, m.Content, string(sources), string(recalled), m.Stopped, m.CreatedAt))
	if err != nil {
		return t, m, err
	}
	t, err = scanThread(tx.QueryRow(ctx, `UPDATE "ChatThread" SET "updatedAt" = $2 WHERE id = $1 RETURNING `+threadColumns,
		thread.ID, m.CreatedAt))
	return t, stored, err
}
