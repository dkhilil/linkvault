package chat

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dkhilil/linkvault/apps/server/internal/validate/zodtest"
)

func TestChatSchemasMatchZod(t *testing.T) {
	long := strings.Repeat("a", 121)
	zodtest.Compare(t, zodtest.Case{
		JS: `S.PostChatSchema`,
		Go: postChatSchema,
		Inputs: []string{
			`null`, `[]`, `"x"`, `{}`, `{"content": 5}`, `{"content": ""}`, `{"content": "   "}`, `{"content": " Why? "}`,
			`{"content": "` + strings.Repeat("q", 8001) + `"}`, `{"content": " ` + strings.Repeat("q", 8000) + ` "}`,
			`{"content": "x", "threadId": "1"}`, `{"content": "x", "threadId": 1.5}`, `{"content": "x", "threadId": null}`,
			`{"content": "x", "threadId": 3, "extra": true}`, `{"content": "x", "collectionId": null}`,
			`{"content": "x", "collectionId": 2.5}`, `{"content": "x", "collectionId": 1e20}`, `{"content": "x", "collectionId": 7}`,
		},
	}, zodtest.Case{
		JS: `S.UpdateChatThreadSchema`,
		Go: updateThreadSchema,
		Inputs: []string{
			`null`, `{}`, `{"title": ""}`, `{"title": "  "}`, `{"title": " Renamed "}`, `{"title": "` + long + `"}`,
			`{"title": " ` + long[1:] + ` "}`, `{"title": null}`, `{"pinned": "true"}`, `{"pinned": false}`, `{"pinned": null}`,
			`{"collectionId": null}`, `{"collectionId": "1"}`, `{"collectionId": 1.5}`, `{"collectionId": 4, "title": "x", "pinned": true}`,
		},
	})
}

func (e env) threads(token, q string) ([]Thread, int) {
	e.T.Helper()
	path := "/api/v1/chat/threads"
	if q != "" {
		path += "?q=" + q
	}
	r := e.Request("GET", path, nil, token)
	if r.Code != http.StatusOK {
		return nil, r.Code
	}
	var body struct{ Response []Thread }
	if err := json.Unmarshal(r.Body, &body); err != nil {
		e.T.Fatal(err)
	}
	return body.Response, r.Code
}

func ids(threads []Thread) string {
	s := make([]string, len(threads))
	for i, t := range threads {
		s[i] = fmt.Sprint(t.ID)
	}
	return strings.Join(s, ",")
}

func (e env) patch(token string, id int, body any) (Thread, int, string) {
	e.T.Helper()
	r := e.Request("PATCH", fmt.Sprintf("/api/v1/chat/threads/%d", id), body, token)
	var out struct{ Response json.RawMessage }
	json.Unmarshal(r.Body, &out)
	var t Thread
	if r.Code == http.StatusOK {
		json.Unmarshal(out.Response, &t)
	}
	return t, r.Code, string(out.Response)
}

func TestThreads(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.User("threads-alice"), e.User("threads-bob")
	reading := e.collection(alice.ID, "Reading")
	bobs := e.collection(bob.ID, "Bob's")
	text := "Lasagna recipe: layer the lasagna sheets with ragù and béchamel."
	cited := e.link(reading, "Lasagna recipe", text)
	// Its passage directly: these tests need no indexer.
	e.Exec(`INSERT INTO "LinkPassage" ("linkId", position, content, embedding) VALUES ($1, 1, $2, $3::vector)`,
		cited, text, vectorLiteral(embedWords(text)))

	start := func(token, q string) Thread {
		_, events, _ := e.ask(token, question(q))
		return events.find(t, "thread").Thread
	}
	first := start(alice.Token, "Where is my lasagna recipe?")
	second := start(alice.Token, "Anything about 100% rye bread?")
	third := start(alice.Token, "Notes on sourdough starters")
	bobsThread := start(bob.Token, "Bob's question")
	// Activity an hour apart, oldest first.
	for i, id := range []int{first.ID, second.ID, third.ID} {
		e.Exec(`UPDATE "ChatThread" SET "updatedAt" = $2 WHERE id = $1`, id, time.Now().UTC().Add(time.Duration(i-3)*time.Hour))
	}
	// A thread without messages isn't listed.
	e.Exec(`INSERT INTO "ChatThread" ("userId", "updatedAt") VALUES ($1, now())`, alice.ID)

	list, _ := e.threads(alice.Token, "")
	if got, want := ids(list), ids([]Thread{third, second, first}); got != want {
		t.Errorf("threads %s, want %s", got, want)
	}

	// Pinning, renaming and refiltering aren't activity.
	before, _, _ := loadThread(t.Context(), e.Deps.Pool, alice.ID, first.ID)
	if got, code, body := e.patch(alice.Token, first.ID, map[string]any{"pinned": true, "title": "  Lasagna  ", "collectionId": reading}); code != http.StatusOK ||
		!got.Pinned || got.Title != "Lasagna" || got.CollectionID == nil || *got.CollectionID != reading || !got.UpdatedAt.Equal(before.UpdatedAt.Time) {
		t.Errorf("patch %d %s %+v", code, body, got)
	}
	if got, code, _ := e.patch(alice.Token, first.ID, map[string]any{"collectionId": nil}); code != http.StatusOK || got.CollectionID != nil ||
		!got.Pinned || got.Title != "Lasagna" {
		t.Errorf("clearing the collection: %d %+v", code, got)
	}
	if _, code, body := e.patch(alice.Token, first.ID, map[string]any{"collectionId": bobs}); code != http.StatusUnauthorized ||
		body != `"Collection is not accessible."` {
		t.Errorf("Bob's collection: %d %s", code, body)
	}
	for _, body := range []map[string]any{{"title": "  "}, {"title": strings.Repeat("t", 121)}, {"pinned": "yes"}} {
		if _, code, _ := e.patch(alice.Token, first.ID, body); code != http.StatusBadRequest {
			t.Errorf("%v: %d", body, code)
		}
	}
	after, _, _ := loadThread(t.Context(), e.Deps.Pool, alice.ID, first.ID)
	if !after.UpdatedAt.Equal(before.UpdatedAt.Time) || after.CollectionID != nil {
		t.Errorf("after the patches %+v, was %+v", after, before)
	}
	list, _ = e.threads(alice.Token, "")
	if got, want := ids(list), ids([]Thread{first, third, second}); got != want {
		t.Errorf("threads with one pinned %s, want %s", got, want)
	}

	// q matches titles and messages, ignoring case; LIKE's wildcards are
	// plain characters.
	for q, want := range map[string][]Thread{
		"lasagna":         {first},
		"%20%20SOURDOUGH": {third},
		"100%25":          {second},
		"%25":             {second},
		"_":               {},
		"found+it":        {first, third, second},
	} {
		got, code := e.threads(alice.Token, q)
		if code != http.StatusOK || ids(got) != ids(want) {
			t.Errorf("q=%s: %d %s, want %s", q, code, ids(got), ids(want))
		}
	}

	// A thread with its messages; a source whose link is gone shows as
	// deleted.
	e.Exec(`DELETE FROM "Link" WHERE id = $1`, cited)
	r := e.Request("GET", fmt.Sprintf("/api/v1/chat/threads/%d", first.ID), nil, alice.Token)
	var body struct {
		Response struct {
			Thread   Thread
			Messages []ThreadMessage
		}
	}
	json.Unmarshal(r.Body, &body)
	got := body.Response
	if r.Code != http.StatusOK || got.Thread.ID != first.ID || got.Thread.Title != "Lasagna" || len(got.Messages) != 2 ||
		got.Messages[0].Role != "user" || got.Messages[1].Role != "assistant" || len(got.Messages[1].Sources) == 0 {
		t.Fatalf("thread %d %s", r.Code, r.Body)
	}
	for _, s := range got.Messages[1].Sources {
		if s.LinkID == cited && !s.Deleted || s.LinkID != cited && s.Deleted {
			t.Errorf("source %+v", s)
		}
	}
	if !strings.Contains(string(r.Body), `"deleted":true`) {
		t.Errorf("no deleted source in %s", r.Body)
	}

	// Someone else's thread is not found, whatever is asked of it.
	for _, req := range []struct {
		method string
		body   any
	}{{"GET", nil}, {"PATCH", map[string]any{"title": "Mine"}}, {"DELETE", nil}} {
		for _, path := range []string{fmt.Sprintf("/api/v1/chat/threads/%d", bobsThread.ID), "/api/v1/chat/threads/x",
			"/api/v1/chat/threads/99999999999"} {
			if r := e.Request(req.method, path, req.body, alice.Token); r.Code != http.StatusNotFound ||
				string(r.Body) != `{"response":"Chat not found."}` {
				t.Errorf("%s %s: %d %s", req.method, path, r.Code, r.Body)
			}
		}
	}
	if got, _, _ := loadThread(t.Context(), e.Deps.Pool, bob.ID, bobsThread.ID); got.Title != "Fake title" {
		t.Errorf("Bob's thread became %+v", got)
	}

	// Deleting takes the messages along.
	r = e.Request("DELETE", fmt.Sprintf("/api/v1/chat/threads/%d", second.ID), nil, alice.Token)
	if got, _ := json.Marshal(r.Response()); r.Code != http.StatusOK || string(got) != fmt.Sprintf(`{"id":%d}`, second.ID) {
		t.Errorf("delete %d %s", r.Code, r.Body)
	}
	if n := e.id(`SELECT count(*) FROM "ChatMessage" WHERE "threadId" = $1`, second.ID); n != 0 {
		t.Errorf("%d messages left", n)
	}
	if r := e.Request("GET", fmt.Sprintf("/api/v1/chat/threads/%d", second.ID), nil, alice.Token); r.Code != http.StatusNotFound {
		t.Errorf("deleted thread: %d", r.Code)
	}
	if list, _ := e.threads(bob.Token, ""); ids(list) != ids([]Thread{bobsThread}) {
		t.Errorf("Bob's threads %s", ids(list))
	}
}
