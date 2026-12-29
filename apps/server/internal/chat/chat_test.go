package chat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
	// Summaries still being written when a test ends finish before the
	// fake provider closes.
	t.Cleanup(h.background.Wait)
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
	Type    string           `json:"type"`
	Thread  Thread           `json:"thread"`
	Threads []RecalledThread `json:"threads"`
	Sources []Source         `json:"sources"`
	Text    string           `json:"text"`
	Title   string           `json:"title"`
	// Message is the stored message of user and done, the problem of error.
	Message json.RawMessage `json:"message"`
}

func (ev event) stored(t testing.TB) ThreadMessage {
	t.Helper()
	var m ThreadMessage
	if err := json.Unmarshal(ev.Message, &m); err != nil {
		t.Fatalf("%s event's message %s: %v", ev.Type, ev.Message, err)
	}
	return m
}

func types(events []event) string {
	names := make([]string, len(events))
	for i, ev := range events {
		names[i] = ev.Type
	}
	return strings.Join(names, ",")
}

func (events answer) find(t testing.TB, kind string) event {
	t.Helper()
	for _, ev := range events {
		if ev.Type == kind {
			return ev
		}
	}
	t.Fatalf("no %s event in %s", kind, types(events))
	return event{}
}

type answer []event

// cancelWriter cancels the request, as a client going away does, once it
// has written an event of type on.
type cancelWriter struct {
	*httptest.ResponseRecorder
	on     string
	cancel context.CancelFunc
}

func (c cancelWriter) Write(b []byte) (int, error) {
	n, err := c.ResponseRecorder.Write(b)
	if c.on != "" && bytes.Contains(b, []byte(`"type":"`+c.on+`"`)) {
		c.cancel()
	}
	return n, err
}

func (e env) ask(token string, body any) (int, answer, string) {
	e.T.Helper()
	return e.askUntil(token, body, "")
}

// askUntil asks, going away after the event cancelOn ("" stays to the end),
// and waits for what the answer does in the background.
func (e env) askUntil(token string, body any, cancelOn string) (int, answer, string) {
	e.T.Helper()
	data, _ := json.Marshal(body)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/chat", bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.Mux.ServeHTTP(cancelWriter{rec, cancelOn, cancel}, req)
	e.h.background.Wait()
	if rec.Code != http.StatusOK {
		return rec.Code, nil, rec.Body.String()
	}
	var events answer
	scanner := bufio.NewScanner(rec.Body)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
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

func question(q string) map[string]any { return map[string]any{"content": q} }

func followUp(threadID int, q string) map[string]any {
	return map[string]any{"threadId": threadID, "content": q}
}

// messages are a thread's stored messages, oldest first.
func (e env) messages(threadID int) []ThreadMessage {
	e.T.Helper()
	rows, err := e.Deps.Pool.Query(context.Background(), `SELECT `+messageColumns+` FROM "ChatMessage" WHERE "threadId" = $1 ORDER BY id`, threadID)
	if err != nil {
		e.T.Fatal(err)
	}
	messages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ThreadMessage, error) { return scanMessage(row) })
	if err != nil {
		e.T.Fatal(err)
	}
	return messages
}

func (e env) threadCount(userID int) int {
	return e.id(`SELECT count(*) FROM "ChatThread" WHERE "userId" = $1`, userID)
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

	// The first question makes the thread.
	q1 := "How does PostgreSQL full text search rank results?"
	code, events, contentType := e.ask(alice.Token, question(q1))
	if code != http.StatusOK || contentType != "text/event-stream" {
		t.Fatalf("%d %s", code, contentType)
	}
	if got := types(events); got != "thread,user,sources,delta,delta,title,done" {
		t.Fatalf("events %s", got)
	}
	thread := events[0].Thread
	if thread.ID == 0 || thread.Title != "" || thread.CollectionID != nil {
		t.Errorf("thread %+v", thread)
	}
	if asked := events[1].stored(t); asked.Role != "user" || asked.Content != q1 || asked.ID == 0 || len(asked.Sources) != 0 {
		t.Errorf("question %+v", asked)
	}
	if events[3].Text != "Found it " || events[4].Text != "in [1]." {
		t.Errorf("deltas %+v", events[3:5])
	}
	// The model's title, without its quotes and period.
	if events[5].Title != "Fake title" {
		t.Errorf("title %q", events[5].Title)
	}
	sources := events[2].Sources
	if len(sources) == 0 || sources[0].LinkID != pg || sources[0].N != 1 || sources[0].CollectionName != "Reading" {
		t.Errorf("sources %+v", sources)
	}
	done := events[6].stored(t)
	if done.Role != "assistant" || done.Content != "Found it in [1]." || done.Stopped || len(done.Sources) != len(sources) ||
		done.Sources[0] != sources[0] {
		t.Errorf("answer %+v", done)
	}
	stored := e.messages(thread.ID)
	if len(stored) != 2 || stored[0].Content != q1 || stored[1].ID != done.ID || stored[1].Sources[0] != sources[0] {
		t.Errorf("stored %+v", stored)
	}
	if title, _, _ := loadThread(context.Background(), e.Deps.Pool, alice.ID, thread.ID); title.Title != "Fake title" {
		t.Errorf("stored title %q", title.Title)
	}
	// Bob's link is never read, though it matches best.
	system := e.fake.lastStreamed()[0]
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

	// A follow-up reads the thread's earlier turns from the database.
	q2 := "And with ts_rank_cd?"
	_, events, _ = e.ask(alice.Token, followUp(thread.ID, q2))
	if got := types(events); got != "thread,user,sources,delta,delta,done" {
		t.Fatalf("follow-up events %s", got)
	}
	if events[0].Thread.ID != thread.ID || events[0].Thread.Title != "Fake title" {
		t.Errorf("follow-up thread %+v", events[0].Thread)
	}
	sent := e.fake.lastStreamed()
	if len(sent) != 4 || sent[1] != (Message{Role: "user", Content: q1}) ||
		sent[2] != (Message{Role: "assistant", Content: "Found it in [1]."}) || sent[3] != (Message{Role: "user", Content: q2}) {
		t.Errorf("model got %+v", sent[1:])
	}
	if n := len(e.messages(thread.ID)); n != 4 {
		t.Errorf("%d messages after the follow-up", n)
	}

	// A collection narrows a new thread's search, and stays the thread's:
	// a follow-up's collectionId is ignored.
	_, events, _ = e.ask(alice.Token, map[string]any{"content": "PostgreSQL search", "collectionId": cooking})
	narrowed := events.find(t, "thread").Thread
	if narrowed.CollectionID == nil || *narrowed.CollectionID != cooking {
		t.Errorf("thread %+v", narrowed)
	}
	_, events, _ = e.ask(alice.Token, map[string]any{"threadId": narrowed.ID, "content": "PostgreSQL search again", "collectionId": reading})
	for _, s := range events.find(t, "sources").Sources {
		if s.CollectionID != cooking {
			t.Errorf("source outside the thread's collection: %+v", s)
		}
	}
	// Someone else's collection can't be chosen, nor someone else's thread
	// continued.
	if code, _, body := e.ask(alice.Token, map[string]any{"content": "x", "collectionId": bobs}); code != http.StatusUnauthorized ||
		!strings.Contains(body, "Collection is not accessible.") {
		t.Errorf("Bob's collection: %d %s", code, body)
	}
	if code, _, body := e.ask(bob.Token, followUp(thread.ID, "x")); code != http.StatusNotFound || !strings.Contains(body, "Chat not found.") {
		t.Errorf("Alice's thread for Bob: %d %s", code, body)
	}
	if code, _, _ := e.ask(alice.Token, followUp(1<<40, "x")); code != http.StatusNotFound {
		t.Errorf("a thread id beyond Int: %d", code)
	}
	if n := len(e.messages(thread.ID)); n != 4 {
		t.Errorf("%d messages after Bob's try", n)
	}

	// Blank and missing questions are refused.
	for _, body := range []any{question("   "), map[string]any{}, map[string]any{"messages": []Message{{Role: "user", Content: "x"}}}} {
		if code, _, _ := e.ask(alice.Token, body); code != http.StatusBadRequest {
			t.Errorf("%v: %d", body, code)
		}
	}

	// The provider being down is a 502 before anything streams or is stored.
	threads := e.threadCount(alice.ID)
	e.fake.setFail(true)
	if code, _, _ := e.ask(alice.Token, question("anything")); code != http.StatusBadGateway {
		t.Errorf("provider down: %d", code)
	}
	e.fake.setFail(false)
	if n := e.threadCount(alice.ID); n != threads {
		t.Errorf("%d threads after the provider failed, want %d", n, threads)
	}

	r := e.Request("GET", "/api/v1/chat/status", nil, alice.Token)
	if got, _ := json.Marshal(r.Response()); string(got) != `{"indexed":2,"links":2,"withText":2}` {
		t.Errorf("status %s", got)
	}
}

// An answer that fails before any text takes its question back; one cut
// short keeps what came as a stopped answer.
func TestChatFailures(t *testing.T) {
	e := newEnv(t)
	u := e.User("chat-fail")

	// The model failing on a new thread's question leaves no thread.
	e.fake.set(func(f *fakeProvider) { f.failStream = true })
	_, events, _ := e.ask(u.Token, question("Where is my lasagna recipe?"))
	if got := types(events); got != "thread,user,sources,error" {
		t.Fatalf("events %s", got)
	}
	var problem string
	json.Unmarshal(events[3].Message, &problem)
	if problem != "The model provider failed; try again later." {
		t.Errorf("error %q", problem)
	}
	if n := e.threadCount(u.ID); n != 0 {
		t.Errorf("%d threads left", n)
	}

	// On a thread with turns, only the question goes, and the thread's last
	// activity comes back.
	e.fake.set(func(f *fakeProvider) { f.failStream = false })
	_, events, _ = e.ask(u.Token, question("Where is my lasagna recipe?"))
	thread := events[0].Thread
	before, _, _ := loadThread(context.Background(), e.Deps.Pool, u.ID, thread.ID)
	e.fake.set(func(f *fakeProvider) { f.failStream = true })
	_, events, _ = e.ask(u.Token, followUp(thread.ID, "And the pasta?"))
	if got := types(events); got != "thread,user,sources,error" {
		t.Fatalf("follow-up events %s", got)
	}
	after, found, _ := loadThread(context.Background(), e.Deps.Pool, u.ID, thread.ID)
	if n := len(e.messages(thread.ID)); !found || n != 2 || !after.UpdatedAt.Equal(before.UpdatedAt.Time) {
		t.Errorf("thread %v with %d messages, updatedAt %v, was %v", found, n, after.UpdatedAt, before.UpdatedAt)
	}

	// The same when the client goes away before the answer starts.
	e.fake.set(func(f *fakeProvider) { f.failStream = false })
	e.askUntil(u.Token, question("Gone before the answer"), "sources")
	if n := e.threadCount(u.ID); n != 1 {
		t.Errorf("%d threads after the client went away", n)
	}

	// An error after some text keeps it, stopped; the new thread is named
	// in the background.
	e.fake.set(func(f *fakeProvider) { f.cut = true })
	_, events, _ = e.ask(u.Token, question("Cut short"))
	if got := types(events); got != "thread,user,sources,delta,error" {
		t.Fatalf("cut events %s", got)
	}
	cut := events[0].Thread.ID
	if m := e.messages(cut); len(m) != 2 || m[1].Role != "assistant" || m[1].Content != "Found it " || !m[1].Stopped {
		t.Errorf("cut answer %+v", m)
	}
	if got, _, _ := loadThread(context.Background(), e.Deps.Pool, u.ID, cut); got.Title != "Fake title" {
		t.Errorf("cut thread's title %q", got.Title)
	}

	// So does a client going away mid-answer: the request's context is
	// cancelled, the answer is stored all the same.
	e.fake.set(func(f *fakeProvider) { f.cut, f.hold = false, true })
	_, events, _ = e.askUntil(u.Token, question("Gone mid-answer"), "delta")
	if got := types(events); got != "thread,user,sources,delta" {
		t.Fatalf("gone events %s", got)
	}
	if m := e.messages(events[0].Thread.ID); len(m) != 2 || m[1].Content != "Found it " || !m[1].Stopped {
		t.Errorf("answer of a client gone %+v", m)
	}
	e.fake.set(func(f *fakeProvider) { f.hold = false })

	// Without a title from the model, the question cut at a word is the title.
	e.fake.set(func(f *fakeProvider) { f.failJSON = true })
	long := "Which of my saved articles explain how vector databases index embeddings for search?"
	_, events, _ = e.ask(u.Token, question(long))
	if got := events.find(t, "title").Title; got != "Which of my saved articles explain how vector databases" {
		t.Errorf("fallback title %q", got)
	}
}

// After an answer the thread's summary is updated in the background; later
// questions in other threads recall the threads whose summaries are near.
func TestChatRecall(t *testing.T) {
	e := newEnv(t)
	u := e.User("chat-recall")

	_, events, _ := e.ask(u.Token, question("How long should I boil fresh pasta?"))
	pasta := events[0].Thread
	done := events.find(t, "done").stored(t)
	var summary string
	var through *int
	var embedded bool
	e.Deps.Pool.QueryRow(context.Background(), `SELECT summary, "summarizedThroughId", "summaryEmbedding" IS NOT NULL
		FROM "ChatThread" WHERE id = $1`, pasta.ID).Scan(&summary, &through, &embedded)
	if summary != "The user asked: How long should I boil fresh pasta?" || through == nil || *through != done.ID || !embedded {
		t.Fatalf("summary %q through %v embedded %v", summary, through, embedded)
	}
	_, events, _ = e.ask(u.Token, question("Which PostgreSQL index types exist?"))
	postgres := events[0].Thread
	if got := types(events); strings.Contains(got, "recalled") {
		t.Errorf("an unrelated thread recalled: %s", got)
	}

	_, events, _ = e.ask(u.Token, question("How long should I boil fresh pasta in water?"))
	if got := types(events); got != "thread,user,recalled,sources,delta,delta,title,done" {
		t.Fatalf("events %s", got)
	}
	recalled := events[2].Threads
	if len(recalled) != 1 || recalled[0].ID != pasta.ID || recalled[0].Title != "Fake title" {
		t.Errorf("recalled %+v, want only %d, not %d", recalled, pasta.ID, postgres.ID)
	}
	if got := events.find(t, "done").stored(t).Recalled; len(got) != 1 || got[0].ID != pasta.ID {
		t.Errorf("stored recalled %+v", got)
	}
	system := e.fake.lastStreamed()[0].Content
	if !strings.Contains(system, "Earlier conversations") || !strings.Contains(system, summary) ||
		strings.Contains(system, "PostgreSQL index types") {
		t.Errorf("system prompt %q", system)
	}

	// Turned off, nothing is recalled.
	e.Exec(`UPDATE "User" SET "chatRecall" = false WHERE id = $1`, u.ID)
	_, events, _ = e.ask(u.Token, question("How long should I boil fresh pasta in water?"))
	if got := types(events); strings.Contains(got, "recalled") {
		t.Errorf("recalled with chatRecall off: %s", got)
	}
	if system := e.fake.lastStreamed()[0].Content; strings.Contains(system, "Earlier conversations") {
		t.Errorf("system prompt with chatRecall off %q", system)
	}
}

// A summary without an embedding, as a chat imported from a backup has,
// gets one from the indexer, so the chat is recalled.
func TestIndexerEmbedsSummaries(t *testing.T) {
	e := newEnv(t)
	u := e.User("chat-summary-embed")
	imported := e.id(`INSERT INTO "ChatThread" ("userId", title, summary) VALUES ($1, 'Fresh pasta', 'The user asked: How long should I boil fresh pasta?')
		RETURNING id`, u.ID)
	e.Exec(`INSERT INTO "ChatMessage" ("threadId", role, content) VALUES ($1, 'assistant', 'Two minutes.')`, imported)
	unsummarized := e.id(`INSERT INTO "ChatThread" ("userId", title) VALUES ($1, 'No summary') RETURNING id`, u.ID)

	// Other tests' imported chats are in the same database.
	for range 50 {
		n, err := e.ix.embedSummaries(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	embedded := func(id int) bool {
		var ok bool
		e.Deps.Pool.QueryRow(context.Background(), `SELECT "summaryEmbedding" IS NOT NULL FROM "ChatThread" WHERE id = $1`, id).Scan(&ok)
		return ok
	}
	if !embedded(imported) || embedded(unsummarized) {
		t.Fatalf("embedded: imported %v, without a summary %v", embedded(imported), embedded(unsummarized))
	}

	_, events, _ := e.ask(u.Token, question("How long should I boil fresh pasta in water?"))
	recalled := events.find(t, "recalled").Threads
	if len(recalled) != 1 || recalled[0].ID != imported {
		t.Errorf("recalled %+v, want %d", recalled, imported)
	}
}

// The model reads a thread's last 10 turns as they are, and its summary
// only once there are turns before those.
func TestChatSummaryWindow(t *testing.T) {
	e := newEnv(t)
	u := e.User("chat-window")
	_, events, _ := e.ask(u.Token, question("Turn 1"))
	thread := events[0].Thread.ID
	for i := 2; i <= 10; i++ {
		e.Exec(`INSERT INTO "ChatMessage" ("threadId", role, content) VALUES ($1, 'user', $2), ($1, 'assistant', 'Answer')`,
			thread, "Turn "+strconv.Itoa(i))
	}
	e.Exec(`UPDATE "ChatThread" SET summary = 'Summary of the older turns.' WHERE id = $1`, thread)

	// 10 turns fit the window.
	e.ask(u.Token, followUp(thread, "Turn 11"))
	sent := e.fake.lastStreamed()
	if len(sent) != 22 || sent[1].Content != "Turn 1" || strings.Contains(sent[0].Content, "Earlier in this conversation") {
		t.Fatalf("model got %d messages, system prompt %q", len(sent), sent[0].Content)
	}

	// 11 turns: the first is left to the summary, which the last answer
	// updated.
	var summary string
	e.Deps.Pool.QueryRow(context.Background(), `SELECT summary FROM "ChatThread" WHERE id = $1`, thread).Scan(&summary)
	e.ask(u.Token, followUp(thread, "Turn 12"))
	sent = e.fake.lastStreamed()
	if len(sent) != 22 || sent[1].Content != "Turn 2" || !strings.Contains(sent[0].Content, "Earlier in this conversation") ||
		!strings.Contains(sent[0].Content, summary) {
		t.Errorf("model got %d messages, first %q, system prompt %q", len(sent), sent[1].Content, sent[0].Content)
	}
}

func TestChatDisabled(t *testing.T) {
	e := newEnv(t)
	e.h.Provider = &Provider{}
	u := e.User("chat-off")
	if code, _, _ := e.ask(u.Token, question("x")); code != http.StatusNotFound {
		t.Errorf("chat: %d", code)
	}
	for _, r := range []struct{ method, path string }{{"GET", "/api/v1/chat/status"}, {"GET", "/api/v1/chat/threads"},
		{"GET", "/api/v1/chat/threads/1"}, {"PATCH", "/api/v1/chat/threads/1"}, {"DELETE", "/api/v1/chat/threads/1"},
		{"GET", "/api/v1/chat/models"}, {"PUT", "/api/v1/chat/models"}} {
		if res := e.Request(r.method, r.path, nil, u.Token); res.Code != http.StatusNotFound ||
			!strings.Contains(string(res.Body), "Chat is not configured on this server.") {
			t.Errorf("%s %s: %d", r.method, r.path, res.Code)
		}
	}
}

func TestRerankSettings(t *testing.T) {
	env := func(vars map[string]string) func(string) string { return func(k string) string { return vars[k] } }
	s := LoadSettings(env(nil))
	if s.RerankModel != "Qwen/Qwen3-Reranker-0.6B" || s.RerankURL != "https://api.deepinfra.com/v1/inference" || !s.Reranks() {
		t.Errorf("defaults %q %q", s.RerankModel, s.RerankURL)
	}
	if s := LoadSettings(env(map[string]string{"CHAT_RERANK_MODEL": "off"})); s.Reranks() {
		t.Errorf("off reranks with %q", s.RerankModel)
	}
	if s := LoadSettings(env(map[string]string{"CHAT_RERANK_URL": "http://reranker/v1/"})); s.RerankURL != "http://reranker/v1" {
		t.Errorf("url %q", s.RerankURL)
	}
}

// The reranking model orders the fused candidates; failing or off, the
// fusion order stands.
func TestRetrieveRerank(t *testing.T) {
	e := newEnv(t)
	u := e.User("chat-rerank")
	c := e.collection(u.ID, "Kitchen")
	// The short passage is nearer the question by embedding (few other
	// words), the long one has all its words: the fake reranker prefers it.
	short := e.link(c, "Pasta note", "lasagna lasagna lasagna")
	long := e.link(c, "Baking guide", "Preheat the oven so the temperature is right before the lasagna goes in, "+
		"then bake it covered with foil for forty minutes and uncovered for fifteen more until the cheese browns and bubbles at the edges.")
	e.indexAll()
	query := "lasagna oven temperature"
	vector := embedWords(query)
	retrieve := func(opts RetrieveOptions) []int {
		t.Helper()
		found, err := Retrieve(context.Background(), e.Deps.Pool, []int{c}, query, vector, 2, opts)
		if err != nil {
			t.Fatal(err)
		}
		return foundLinks(found)
	}
	fusion := []int{short, long}
	provider := e.fake.provider()

	if got := retrieve(RetrieveOptions{}); !slices.Equal(got, fusion) || e.fake.rerankCount() != 0 {
		t.Fatalf("fusion order %v, want %v; %d reranking calls", got, fusion, e.fake.rerankCount())
	}
	var stats RerankStats
	if got := retrieve(RetrieveOptions{Rerank: provider, Stats: &stats}); !slices.Equal(got, []int{long, short}) {
		t.Errorf("reranked order %v, want %v", got, []int{long, short})
	}
	if !stats.Reranked || stats.Err != nil || stats.InputTokens == 0 || e.fake.rerankCount() != 1 {
		t.Errorf("stats %+v after %d calls", stats, e.fake.rerankCount())
	}

	e.fake.set(func(f *fakeProvider) { f.failRerank = true })
	stats = RerankStats{}
	if got := retrieve(RetrieveOptions{Rerank: provider, Stats: &stats}); !slices.Equal(got, fusion) || stats.Err == nil {
		t.Errorf("with the reranker failing %v, want %v; stats %+v", got, fusion, stats)
	}
	e.fake.set(func(f *fakeProvider) { f.failRerank = false })

	off := e.fake.provider()
	off.Settings.RerankModel = ""
	before := e.fake.rerankCount()
	stats = RerankStats{}
	if got := retrieve(RetrieveOptions{Rerank: off, Stats: &stats}); !slices.Equal(got, fusion) || stats.Reranked ||
		e.fake.rerankCount() != before {
		t.Errorf("with reranking off %v, want %v; %d reranking calls", got, fusion, e.fake.rerankCount()-before)
	}

	// The chat reranks with its provider's model.
	if code, _, _ := e.ask(u.Token, question(query)); code != http.StatusOK || e.fake.rerankCount() != before+1 {
		t.Errorf("chat answered %d after %d reranking calls", code, e.fake.rerankCount()-before)
	}
}
