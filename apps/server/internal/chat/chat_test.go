package chat

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dkhilil/linkvault/apps/server/internal/api/apitest"
)

type env struct {
	*apitest.Env
	fake *fakeProvider
	h    *Handler
	ix   *Indexer
}

func newEnv(t *testing.T) env {
	t.Helper()
	e := apitest.New(t)
	fake := newFakeProvider(t)
	h := &Handler{Deps: e.Deps, Provider: fake.provider()}
	h.Register(e.Mux)
	// Other tests' links are in the same database; the indexer works on
	// all of them, so it starts from a clean slate of passages.
	e.Exec(`DELETE FROM "LinkPassageSource"`)
	e.Exec(`DELETE FROM "LinkPassage"`)
	return env{e, fake, h, &Indexer{Pool: e.Deps.Pool, Provider: fake.provider(), Now: time.Now}}
}

func (e env) id(sql string, args ...any) int {
	e.T.Helper()
	var id int
	if err := e.Deps.Pool.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		e.T.Fatal(err)
	}
	return id
}

func (e env) collection(owner int, name string) int {
	return e.id(`INSERT INTO "Collection" (name, "ownerId", "createdById", "updatedAt") VALUES ($1, $2, $2, now()) RETURNING id`, name, owner)
}

// link adds a preserved link with page text.
func (e env) link(collection int, name, text string) int {
	return e.id(`INSERT INTO "Link" (name, url, "collectionId", "collectionOrder", "textContent", "lastPreserved", "updatedAt")
		VALUES ($1, 'https://example.com/' || md5($1), $2, 0, $3, now(), now()) RETURNING id`, name, collection, text)
}

// indexAll runs the indexer until it has nothing left, and only on the
// test's links (others share the database).
func (e env) indexAll() {
	e.T.Helper()
	// The database keeps other tests' links, so how many batches it takes
	// grows with it, and other packages' tests add links meanwhile.
	batches := 2*e.id(`SELECT count(*) FROM "Link" WHERE "lastPreserved" IS NOT NULL`)/indexTake + 50
	for range batches {
		n, err := e.ix.indexBatch(context.Background())
		if err != nil {
			e.T.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
	e.T.Fatal("indexing doesn't finish")
}

func (e env) passages(linkID int) int {
	return e.id(`SELECT count(*) FROM "LinkPassage" WHERE "linkId" = $1`, linkID)
}

func TestIndexer(t *testing.T) {
	e := newEnv(t)
	u := e.User("chat-index")
	c := e.collection(u.ID, "Reading")
	text := strings.Repeat("PostgreSQL full text search uses tsvector columns. ", 60) // about 3,000 characters
	l := e.link(c, "Postgres search", text)
	waiting := e.id(`INSERT INTO "Link" (name, url, "collectionId", "collectionOrder", "updatedAt")
		VALUES ('Waiting', 'https://example.com/waiting', $1, 0, now()) RETURNING id`, c)

	e.indexAll()
	if n := e.passages(l); n < 3 {
		t.Fatalf("%d passages, want the details and the text in pieces", n)
	}
	if n := e.passages(waiting); n != 0 {
		t.Errorf("a link waiting for preservation got %d passages", n)
	}

	// A change that leaves the text alone (a pin, a move) costs nothing.
	before := e.fake.embeddedCount()
	e.Exec(`UPDATE "Link" SET "updatedAt" = now() + interval '1 second' WHERE id = $1`, l)
	e.indexAll()
	if e.fake.embeddedCount() != before {
		t.Error("an unchanged link was embedded again")
	}

	// New text replaces the passages.
	e.Exec(`UPDATE "Link" SET "textContent" = 'Short new text.', "updatedAt" = now() + interval '2 seconds' WHERE id = $1`, l)
	e.indexAll()
	if n := e.passages(l); n != 2 {
		t.Errorf("%d passages after the text changed, want 2", n)
	}
	var content string
	e.Deps.Pool.QueryRow(context.Background(), `SELECT content FROM "LinkPassage" WHERE "linkId" = $1 AND position = 1`, l).Scan(&content)
	if content != "Short new text." {
		t.Errorf("passage 1 is %q", content)
	}

	// The provider being down fails the batch without losing anything.
	e.Exec(`UPDATE "Link" SET "textContent" = 'Other text.', "updatedAt" = now() + interval '3 seconds' WHERE id = $1`, l)
	e.fake.setFail(true)
	if _, err := e.ix.indexBatch(context.Background()); err == nil {
		t.Error("no error with the provider down")
	}
	if n := e.passages(l); n != 2 {
		t.Errorf("%d passages after a failed batch", n)
	}
}

// event is one server-sent event of an answer.
type event struct {
	Type    string   `json:"type"`
	Sources []Source `json:"sources"`
	Text    string   `json:"text"`
	Message string   `json:"message"`
}

func (e env) ask(token string, body any) (int, []event, string) {
	e.T.Helper()
	data, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/v1/chat", strings.NewReader(string(data)))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.Mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return rec.Code, nil, rec.Body.String()
	}
	var events []event
	scanner := bufio.NewScanner(rec.Body)
	for scanner.Scan() {
		if data, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
			var ev event
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				e.T.Fatalf("event %q: %v", data, err)
			}
			events = append(events, ev)
		}
	}
	return rec.Code, events, rec.Header().Get("Content-Type")
}

func question(q string) map[string]any {
	return map[string]any{"messages": []Message{{Role: "user", Content: q}}}
}

func TestChat(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.User("chat-alice"), e.User("chat-bob")
	reading := e.collection(alice.ID, "Reading")
	cooking := e.collection(alice.ID, "Cooking")
	bobs := e.collection(bob.ID, "Bob's")
	pg := e.link(reading, "Postgres search", "PostgreSQL full text search ranks documents with ts_rank.")
	e.link(cooking, "Pasta", "Boil the pasta in salted water for nine minutes.")
	e.link(bobs, "Bob's postgres notes", "PostgreSQL full text search secrets of Bob.")
	e.indexAll()

	code, events, contentType := e.ask(alice.Token, question("How does PostgreSQL full text search rank results?"))
	if code != http.StatusOK || contentType != "text/event-stream" {
		t.Fatalf("%d %s", code, contentType)
	}
	if len(events) != 4 || events[0].Type != "sources" || events[1].Text != "Found it " || events[2].Text != "in [1]." || events[3].Type != "done" {
		t.Fatalf("events %+v", events)
	}
	sources := events[0].Sources
	if len(sources) == 0 || sources[0].LinkID != pg || sources[0].N != 1 || sources[0].CollectionName != "Reading" {
		t.Errorf("sources %+v", sources)
	}
	// Bob's link is never read, though it matches best.
	system := e.fake.chats[0][0]
	if system.Role != "system" || !strings.Contains(system.Content, "ranks documents with ts_rank") {
		t.Errorf("system prompt %q", system.Content)
	}
	for _, s := range sources {
		if s.CollectionID == bobs {
			t.Errorf("Bob's link in Alice's sources: %+v", s)
		}
	}
	if strings.Contains(system.Content, "secrets of Bob") {
		t.Error("Bob's passage reached the model")
	}

	// A collection narrows the search.
	_, events, _ = e.ask(alice.Token, map[string]any{"messages": []Message{{Role: "user", Content: "PostgreSQL search"}}, "collectionId": cooking})
	for _, s := range events[0].Sources {
		if s.CollectionID != cooking {
			t.Errorf("source outside the collection: %+v", s)
		}
	}
	// Someone else's collection can't be chosen.
	if code, _, body := e.ask(alice.Token, map[string]any{"messages": []Message{{Role: "user", Content: "x"}}, "collectionId": bobs}); code != http.StatusUnauthorized {
		t.Errorf("Bob's collection: %d %s", code, body)
	}

	// The conversation must end with the user's question.
	if code, _, _ := e.ask(alice.Token, map[string]any{"messages": []Message{{Role: "user", Content: "a"}, {Role: "assistant", Content: "b"}}}); code != http.StatusBadRequest {
		t.Errorf("ending with the assistant: %d", code)
	}
	if code, _, _ := e.ask(alice.Token, map[string]any{"messages": []Message{{Role: "system", Content: "a"}}}); code != http.StatusBadRequest {
		t.Errorf("a system message: %d", code)
	}

	// The provider being down is a 502 before anything streams.
	e.fake.setFail(true)
	if code, _, _ := e.ask(alice.Token, question("anything")); code != http.StatusBadGateway {
		t.Errorf("provider down: %d", code)
	}
	e.fake.setFail(false)

	r := e.Request("GET", "/api/v1/chat/status", nil, alice.Token)
	if got, _ := json.Marshal(r.Response()); string(got) != `{"indexed":2,"links":2,"withText":2}` {
		t.Errorf("status %s", got)
	}
}

func TestChatDisabled(t *testing.T) {
	e := newEnv(t)
	e.h.Provider = &Provider{}
	u := e.User("chat-off")
	if code, _, _ := e.ask(u.Token, question("x")); code != http.StatusNotFound {
		t.Errorf("chat: %d", code)
	}
	if r := e.Request("GET", "/api/v1/chat/status", nil, u.Token); r.Code != http.StatusNotFound {
		t.Errorf("status: %d", r.Code)
	}
}
