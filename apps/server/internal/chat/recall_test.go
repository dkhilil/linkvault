package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// pastThread adds an earlier thread of userID whose summary (and the text
// its embedding is made of) is text; answered gives it an answer, without
// which it is never recalled.
func (e env) pastThread(userID int, text string, answered bool) int {
	e.T.Helper()
	id := e.id(`INSERT INTO "ChatThread" ("userId", title, summary, "summaryEmbedding", "updatedAt")
		VALUES ($1, $2, $2, $3::vector, now()) RETURNING id`, userID, text, vectorLiteral(embedWords(text)))
	e.Exec(`INSERT INTO "ChatMessage" ("threadId", role, content) VALUES ($1, 'user', $2)`, id, text)
	if answered {
		e.Exec(`INSERT INTO "ChatMessage" ("threadId", role, content) VALUES ($1, 'assistant', 'An answer.')`, id)
	}
	return id
}

func TestRecallStaysWithTheUser(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.User("recall-alice"), e.User("recall-bob")
	e.ask(bob.Token, question("How long should I boil fresh pasta?"))
	_, events, _ := e.ask(alice.Token, question("How long should I boil fresh pasta?"))
	own := events[0].Thread.ID

	_, events, _ = e.ask(alice.Token, question("How long should I boil fresh pasta in water?"))
	recalled := events.find(t, "recalled").Threads
	if len(recalled) != 1 || recalled[0].ID != own {
		t.Errorf("recalled %+v, want only Alice's thread %d", recalled, own)
	}
	if system := e.fake.lastStreamed()[0].Content; strings.Count(system, "How long should I boil fresh pasta?") != 1 {
		t.Errorf("system prompt %q", system)
	}
}

func TestRecallNearestFirst(t *testing.T) {
	e := newEnv(t)
	u := e.User("recall-order")
	three := e.pastThread(u.ID, "alpha beta gamma", true)
	six := e.pastThread(u.ID, "alpha beta gamma delta epsilon zeta", true)
	four := e.pastThread(u.ID, "alpha beta gamma delta", true)
	e.pastThread(u.ID, "alpha beta gamma delta epsilon zeta", false) // never answered
	five := e.pastThread(u.ID, "alpha beta gamma delta epsilon", true)

	_, events, _ := e.ask(u.Token, question("alpha beta gamma delta epsilon zeta"))
	recalled := events.find(t, "recalled").Threads
	if got, want := fmt.Sprint(threadIDs(recalled)), fmt.Sprint([]int{six, five, four}); got != want {
		t.Errorf("recalled %s, want %s (not %d)", got, want, three)
	}
}

func threadIDs(threads []RecalledThread) []int {
	ids := make([]int, len(threads))
	for i, t := range threads {
		ids[i] = t.ID
	}
	return ids
}

// summaryRequests are the user messages of the summary updates asked for.
func (f *fakeProvider) summaryRequests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var prompts []string
	for _, chat := range f.chats {
		if chat[0].Content == summaryInstructions {
			prompts = append(prompts, chat[len(chat)-1].Content)
		}
	}
	return prompts
}

func TestSummaryUpdates(t *testing.T) {
	e := newEnv(t)
	u := e.User("summary-updates")
	_, events, _ := e.ask(u.Token, question("Turn one"))
	thread := events[0].Thread.ID
	first := events.find(t, "done").stored(t).ID
	e.Exec(`UPDATE "ChatThread" SET summary = 'Previous summary marker.' WHERE id = $1`, thread)

	// The update reads the summary so far and only the messages after it.
	_, events, _ = e.ask(u.Token, followUp(thread, "Turn two"))
	second := events.find(t, "done").stored(t).ID
	prompts := e.fake.summaryRequests()
	last := prompts[len(prompts)-1]
	if !strings.Contains(last, "Previous summary marker.") || !strings.Contains(last, "User: Turn two") ||
		strings.Contains(last, "Turn one") {
		t.Errorf("summary update read %q", last)
	}
	summary := func() (string, int) {
		var s string
		var through int
		e.Deps.Pool.QueryRow(context.Background(), `SELECT summary, "summarizedThroughId" FROM "ChatThread" WHERE id = $1`, thread).
			Scan(&s, &through)
		return s, through
	}
	newer, through := summary()
	if newer != "The user asked: Turn two" || through != second {
		t.Fatalf("summary %q through %d, want through %d", newer, through, second)
	}

	// An update for an earlier answer finishing late leaves the newer one.
	if err := summarize(context.Background(), e.Deps.Pool, e.fake.provider(), thread, first); err != nil {
		t.Fatal(err)
	}
	if got, through := summary(); got != newer || through != second {
		t.Errorf("after a late update: %q through %d", got, through)
	}
}

// A thread's collection that is no longer the user's: questions in it are
// refused, and its links show as deleted in the stored answers.
func TestUnsharedThreadCollection(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.User("unshared-alice"), e.User("unshared-bob")
	c := e.collection(alice.ID, "Recipes")
	text := "Lasagna recipe: layer the lasagna sheets with ragù and béchamel."
	link := e.link(c, "Lasagna recipe", text)
	e.Exec(`INSERT INTO "LinkPassage" ("linkId", position, content, embedding) VALUES ($1, 1, $2, $3::vector)`,
		link, text, vectorLiteral(embedWords(text)))
	_, events, _ := e.ask(alice.Token, map[string]any{"content": "Where is my lasagna recipe?", "collectionId": c})
	thread := events[0].Thread.ID
	if sources := events.find(t, "sources").Sources; len(sources) != 1 || sources[0].LinkID != link {
		t.Fatalf("sources %+v", sources)
	}

	e.Exec(`UPDATE "Collection" SET "ownerId" = $2 WHERE id = $1`, c, bob.ID)
	if code, _, body := e.ask(alice.Token, followUp(thread, "And the béchamel?")); code != http.StatusUnauthorized ||
		!strings.Contains(body, "Collection is not accessible.") {
		t.Errorf("question in an unshared collection: %d %s", code, body)
	}
	if n := len(e.messages(thread)); n != 2 {
		t.Errorf("%d messages after the refused question", n)
	}
	r := e.Request("GET", fmt.Sprintf("/api/v1/chat/threads/%d", thread), nil, alice.Token)
	var body struct {
		Response struct{ Messages []ThreadMessage }
	}
	json.Unmarshal(r.Body, &body)
	if m := body.Response.Messages; r.Code != http.StatusOK || len(m) != 2 || len(m[1].Sources) != 1 || !m[1].Sources[0].Deleted {
		t.Errorf("thread %d %s", r.Code, r.Body)
	}
}

// A client going away while the first title is being written leaves the
// model's title, not the question cut short.
func TestTitleOutlivesTheRequest(t *testing.T) {
	e := newEnv(t)
	u := e.User("title-gone")
	titling := make(chan struct{}, 1)
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if bytes.Contains(raw, []byte("You name a chat between")) {
			titling <- struct{}{}
			<-release
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		e.fake.serve(w, r)
	}))
	defer slow.Close()
	defer e.h.background.Wait()
	p := e.fake.provider()
	p.Settings.BaseURL = slow.URL
	e.h.Provider = p

	ctx, cancel := context.WithCancel(context.Background())
	data, _ := json.Marshal(question("Which bookmarks explain sourdough starters?"))
	req := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/chat", bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+u.Token)
	req.Header.Set("Content-Type", "application/json")
	served := make(chan struct{})
	go func() {
		e.Mux.ServeHTTP(httptest.NewRecorder(), req)
		close(served)
	}()
	<-titling
	cancel()
	close(release)
	<-served

	var title string
	e.Deps.Pool.QueryRow(context.Background(), `SELECT title FROM "ChatThread" WHERE "userId" = $1`, u.ID).Scan(&title)
	if title != "Fake title" {
		t.Errorf("title %q", title)
	}
}

// An unreachable provider is the provider failing, not the server.
func TestChatProviderUnreachable(t *testing.T) {
	e := newEnv(t)
	u := e.User("chat-unreachable")
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	p := e.fake.provider()
	p.Settings.BaseURL = down.URL
	e.h.Provider = p
	if code, _, body := e.ask(u.Token, question("Anything?")); code != http.StatusBadGateway ||
		!strings.Contains(body, "The model provider failed; try again later.") {
		t.Errorf("%d %s", code, body)
	}
	if n := e.threadCount(u.ID); n != 0 {
		t.Errorf("%d threads", n)
	}
}
