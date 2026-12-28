package migration

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// importedChat is a chat as the import stored it.
type importedChat struct {
	ID           int
	Title        string
	Pinned       bool
	CollectionID *int
	Summary      string
	Through      *int
	Embedded     bool
	CreatedAt    time.Time
	UpdatedAt    time.Time
	Messages     []importedMessage
}

type importedMessage struct {
	ID       int
	Role     string
	Content  string
	Sources  []map[string]any
	Recalled []map[string]any
	Stopped  bool
	Created  time.Time
}

// chats are userID's chats by id, with their messages by id.
func (e env) chats(userID int) []importedChat {
	e.T.Helper()
	ctx := context.Background()
	rows, err := e.Deps.Pool.Query(ctx, `SELECT id, title, pinned, "collectionId", summary, "summarizedThroughId",
		"summaryEmbedding" IS NOT NULL, "createdAt", "updatedAt" FROM "ChatThread" WHERE "userId" = $1 ORDER BY id`, userID)
	if err != nil {
		e.T.Fatal(err)
	}
	var out []importedChat
	for rows.Next() {
		var c importedChat
		if err := rows.Scan(&c.ID, &c.Title, &c.Pinned, &c.CollectionID, &c.Summary, &c.Through, &c.Embedded, &c.CreatedAt, &c.UpdatedAt); err != nil {
			e.T.Fatal(err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		e.T.Fatal(err)
	}
	for i := range out {
		rows, err := e.Deps.Pool.Query(ctx, `SELECT id, role, content, sources, recalled, stopped, "createdAt"
			FROM "ChatMessage" WHERE "threadId" = $1 ORDER BY id`, out[i].ID)
		if err != nil {
			e.T.Fatal(err)
		}
		for rows.Next() {
			var m importedMessage
			if err := rows.Scan(&m.ID, &m.Role, &m.Content, &m.Sources, &m.Recalled, &m.Stopped, &m.Created); err != nil {
				e.T.Fatal(err)
			}
			out[i].Messages = append(out[i].Messages, m)
		}
		if err := rows.Err(); err != nil {
			e.T.Fatal(err)
		}
	}
	return out
}

// A backup lists the user's chats with their messages, and importing it
// brings them back pointing at the collections and links it created; a
// reference to a row the backup doesn't have is dropped.
func TestChatsRoundTrip(t *testing.T) {
	e := newEnv(t)
	source := e.User("chats-source")
	reading := e.collection(source.ID, "Reading", nil)
	e.collection(source.ID, "Empty", nil)
	pasta := e.link(source.ID, reading, "pasta", 65536)
	// Someone else's link and collection: not in the backup.
	other := e.User("chats-other")
	elsewhere := e.collection(other.ID, "Elsewhere", nil)
	foreign := e.link(other.ID, elsewhere, "foreign", 65536)

	older := e.id(`INSERT INTO "ChatThread" ("userId", title, "collectionId", "createdAt", "updatedAt")
		VALUES ($1, 'Older', $2, '2026-01-01T10:00:00Z', '2026-01-01T10:05:00Z') RETURNING id`, source.ID, elsewhere)
	e.Exec(`INSERT INTO "ChatMessage" ("threadId", role, content, recalled, stopped, "createdAt")
		VALUES ($1, 'assistant', 'Cut short', '[{"id":2147483000,"title":"Gone","updatedAt":"2025-01-01T00:00:00.000Z"}]', true, '2026-01-01T10:05:00Z')`, older)
	chat := e.id(`INSERT INTO "ChatThread" ("userId", title, pinned, "collectionId", summary, "createdAt", "updatedAt")
		VALUES ($1, 'Pasta', true, $2, 'The user asked about pasta.', '2026-02-01T10:00:00Z', '2026-02-01T10:01:00Z') RETURNING id`, source.ID, reading)
	e.Exec(`INSERT INTO "ChatMessage" ("threadId", role, content, "createdAt") VALUES ($1, 'user', 'How long do I boil pasta?', '2026-02-01T10:00:00Z')`, chat)
	sources := fmt.Sprintf(`[{"n":1,"linkId":%d,"name":"pasta","url":"https://example.com/pasta","collectionId":%d,"collectionName":"Reading"},
		{"n":2,"linkId":%d,"name":"foreign","url":"https://example.com/foreign","collectionId":%d,"collectionName":"Elsewhere"}]`,
		pasta, reading, foreign, elsewhere)
	recalled := fmt.Sprintf(`[{"id":%d,"title":"Older","updatedAt":"2026-01-01T10:05:00.000Z"}]`, older)
	answer := e.id(`INSERT INTO "ChatMessage" ("threadId", role, content, sources, recalled, "createdAt")
		VALUES ($1, 'assistant', 'Ten minutes [1], or [2].', $2::jsonb, $3::jsonb, '2026-02-01T10:01:00Z') RETURNING id`, chat, sources, recalled)
	// A summary of the first answer, then a question it doesn't cover yet.
	e.Exec(`UPDATE "ChatThread" SET "summarizedThroughId" = $2, "summaryEmbedding" = array_fill(0.5::real, ARRAY[1024])::vector WHERE id = $1`, chat, answer)
	e.Exec(`INSERT INTO "ChatMessage" ("threadId", role, content, "createdAt") VALUES ($1, 'user', 'And rice?', '2026-02-01T10:02:00Z')`, chat)

	r := e.Request("GET", "/api/v1/migration", nil, source.Token)
	equal(t, "export status", r.Code, 200)
	var file struct {
		Chats []map[string]any `json:"chats"`
	}
	if err := json.Unmarshal(r.Body, &file); err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, c := range file.Chats {
		listed = append(listed, fmt.Sprintf("%v %v messages", c["title"], len(c["messages"].([]any))))
		if _, ok := c["summaryEmbedding"]; ok {
			t.Error("the backup has a summary's embedding")
		}
	}
	equal(t, "exported chats", listed, []string{"Older 1 messages", "Pasta 3 messages"})

	target := e.User("chats-target")
	equal(t, "answer", e.importFile(target, linkwarden, string(r.Body)), ok200)
	links := e.links(target.ID)
	if len(links) != 1 || links[0].url() != "https://example.com/pasta" {
		t.Fatalf("links %+v", links)
	}
	restoredLink, restoredCollection := links[0].ID, links[0].CollectionID

	got := e.chats(target.ID)
	if len(got) != 2 {
		t.Fatalf("%d chats", len(got))
	}
	gotOlder, gotPasta := got[0], got[1]

	// Someone else's collection isn't the restored chat's filter.
	equal(t, "older", []any{gotOlder.Title, gotOlder.Pinned, gotOlder.CollectionID, gotOlder.Through, iso(gotOlder.CreatedAt), iso(gotOlder.UpdatedAt)},
		[]any{"Older", false, (*int)(nil), (*int)(nil), "2026-01-01T10:00:00.000Z", "2026-01-01T10:05:00.000Z"})
	if len(gotOlder.Messages) != 1 {
		t.Fatalf("older messages %+v", gotOlder.Messages)
	}
	m := gotOlder.Messages[0]
	equal(t, "older message", []any{m.Role, m.Content, m.Stopped, len(m.Recalled), len(m.Sources)}, []any{"assistant", "Cut short", true, 0, 0})

	if gotPasta.CollectionID == nil || *gotPasta.CollectionID != restoredCollection {
		t.Errorf("pasta's collection %v, want %d", gotPasta.CollectionID, restoredCollection)
	}
	equal(t, "pasta", []any{gotPasta.Title, gotPasta.Pinned, gotPasta.Summary, gotPasta.Embedded, iso(gotPasta.UpdatedAt)},
		[]any{"Pasta", true, "The user asked about pasta.", false, "2026-02-01T10:01:00.000Z"})
	var contents []string
	for _, m := range gotPasta.Messages {
		contents = append(contents, m.Role+": "+m.Content+" at "+iso(m.Created))
	}
	equal(t, "pasta messages", contents, []string{
		"user: How long do I boil pasta? at 2026-02-01T10:00:00.000Z",
		"assistant: Ten minutes [1], or [2]. at 2026-02-01T10:01:00.000Z",
		"user: And rice? at 2026-02-01T10:02:00.000Z",
	})
	restoredAnswer := gotPasta.Messages[1]
	if gotPasta.Through == nil || *gotPasta.Through != restoredAnswer.ID {
		t.Errorf("summarized through %v, want the answer %d", gotPasta.Through, restoredAnswer.ID)
	}
	// The source of a link the backup doesn't have stays, without the link.
	equal(t, "sources", restoredAnswer.Sources, []map[string]any{
		{"n": 1.0, "linkId": float64(restoredLink), "name": "pasta", "url": "https://example.com/pasta",
			"collectionId": float64(restoredCollection), "collectionName": "Reading"},
		{"n": 2.0, "linkId": 0.0, "name": "foreign", "url": "https://example.com/foreign", "collectionId": 0.0, "collectionName": "Elsewhere"},
	})
	equal(t, "recalled", restoredAnswer.Recalled, []map[string]any{
		{"id": float64(gotOlder.ID), "title": "Older", "updatedAt": "2026-01-01T10:05:00.000Z"},
	})
}
