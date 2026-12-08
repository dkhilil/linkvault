package backup

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/backup/backuptest"
	"github.com/hankeybannister/linkvault/apps/server/internal/config"
)

// clock is a settable time.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// testEnv is the backup on the test database, Google stood in by a fake.
type testEnv struct {
	*apitest.Env
	s     *Service
	fake  *backuptest.Fake
	clock *clock
}

func setup(t *testing.T, keep int) *testEnv {
	t.Helper()
	e := apitest.New(t)
	fake := backuptest.New()
	t.Cleanup(fake.Close)
	clk := &clock{now: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	e.Deps.Now = clk.Now
	s, err := New(e.Deps, config.BackupConfig{ClientID: fake.ClientID, ClientSecret: fake.ClientSecret, Schedule: "0 3 * * *", Keep: keep},
		EndpointsAt(fake.URL))
	if err != nil {
		t.Fatal(err)
	}
	// Server time is UTC here, whatever the machine's.
	s.sched, _ = ParseSchedule("0 3 * * *", time.UTC)
	s.retryDelay = time.Millisecond
	s.Register(e.Mux)
	t.Cleanup(s.Close)
	return &testEnv{Env: e, s: s, fake: fake, clock: clk}
}

// connect connects the user's Drive the way a browser does.
func (e *testEnv) connect(t *testing.T, user apitest.User) {
	t.Helper()
	if got := e.callback(t, user, true); got != "/settings/backup?connected=1" {
		t.Fatalf("callback sent the browser to %q", got)
	}
}

// callback goes through the consent page, allowing or denying, and returns
// where the callback sends the browser.
func (e *testEnv) callback(t *testing.T, user apitest.User, allow bool) string {
	t.Helper()
	res := e.Request("GET", "/api/v1/backup/google/connect", nil, user.Token)
	if res.Code != http.StatusFound {
		t.Fatalf("connect: %d %s", res.Code, res.Body)
	}
	back, err := e.fake.Consent(res.Header.Get("Location"), allow)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(back)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme+"://"+u.Host+u.Path != "http://127.0.0.1:3000/api/v1/backup/google/callback" {
		t.Fatalf("Google sent the browser to %s", back)
	}
	res = e.Request("GET", u.RequestURI(), nil, user.Token)
	if res.Code != http.StatusFound {
		t.Fatalf("callback: %d %s", res.Code, res.Body)
	}
	return res.Header.Get("Location")
}

// backup runs a backup of the user and returns the run.
func (e *testEnv) backup(t *testing.T, userID int) *runResult {
	t.Helper()
	if err := e.s.runUser(context.Background(), userID, triggerManual, nil); err != nil {
		t.Fatal(err)
	}
	run, err := e.s.lastRun(context.Background(), userID)
	if err != nil || run == nil {
		t.Fatalf("last run %v, %v", run, err)
	}
	return run
}

func (e *testEnv) status(t *testing.T, user apitest.User) map[string]any {
	t.Helper()
	res := e.Request("GET", "/api/v1/backup", nil, user.Token)
	if res.Code != http.StatusOK {
		t.Fatalf("status: %d %s", res.Code, res.Body)
	}
	return res.Response().(map[string]any)
}

// collection adds a collection owned by the user.
func (e *testEnv) collection(t *testing.T, userID int, name string) int {
	t.Helper()
	var id int
	if err := e.Deps.Pool.QueryRow(context.Background(), `INSERT INTO "Collection" (name, "ownerId", "createdById", "updatedAt")
		VALUES ($1, $2, $2, now()) RETURNING id`, name, userID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// link adds a link to a collection.
func (e *testEnv) link(t *testing.T, userID, collectionID int, url string) int {
	t.Helper()
	var id int
	if err := e.Deps.Pool.QueryRow(context.Background(), `INSERT INTO "Link" (name, url, "collectionId", "collectionOrder", "createdById", "updatedAt")
		VALUES ($1, $1, $2, 65536, $3, now()) RETURNING id`, url, collectionID, userID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (e *testEnv) write(t *testing.T, path, content string) {
	t.Helper()
	if err := e.Deps.Storage.Write(context.Background(), path, []byte(content)); err != nil {
		t.Fatal(err)
	}
}

// driveFiles are the files on the fake Drive by name, outside the trash.
func (e *testEnv) driveFiles() map[string]backuptest.File {
	files := map[string]backuptest.File{}
	for _, f := range e.fake.Files() {
		if !f.Trashed {
			files[f.Name] = f
		}
	}
	return files
}
