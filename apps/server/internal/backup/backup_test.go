package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/config"
	"github.com/hankeybannister/linkvault/apps/server/internal/migration"
)

func TestNotConfigured(t *testing.T) {
	e := apitest.New(t)
	s, err := New(e.Deps, config.BackupConfig{Schedule: "not checked", Keep: 14}, Google)
	if err != nil {
		t.Fatal(err)
	}
	s.Register(e.Mux)
	user := e.User("backup-off")
	for _, r := range []struct{ method, path string }{
		{"GET", "/api/v1/backup"}, {"POST", "/api/v1/backup/run"}, {"DELETE", "/api/v1/backup/google"},
		{"GET", "/api/v1/backup/google/connect"}, {"GET", "/api/v1/backup/google/callback"},
	} {
		res := e.Request(r.method, r.path, nil, user.Token)
		if res.Code != http.StatusNotFound || res.Response() != "Google Drive backup is not configured." {
			t.Errorf("%s %s: %d %s", r.method, r.path, res.Code, res.Body)
		}
	}
}

func TestConnect(t *testing.T) {
	e := setup(t, 14)
	user := e.User("backup-connect")

	want := map[string]any{"connected": false, "email": nil, "running": false, "lastRun": nil, "nextRunAt": nil}
	if got := e.status(t, user); !reflect.DeepEqual(got, want) {
		t.Errorf("before connecting: %v", got)
	}

	res := e.Request("GET", "/api/v1/backup/google/connect", nil, "")
	if res.Code != http.StatusUnauthorized {
		t.Errorf("connect signed out: %d", res.Code)
	}
	res = e.Request("GET", "/api/v1/backup/google/connect", nil, user.Token)
	consent, _ := url.Parse(res.Header.Get("Location"))
	q := consent.Query()
	for key, value := range map[string]string{
		"access_type": "offline", "prompt": "consent", "include_granted_scopes": "true", "code_challenge_method": "S256",
		"scope": "https://www.googleapis.com/auth/drive.file", "redirect_uri": "http://127.0.0.1:3000/api/v1/backup/google/callback",
		"client_id": e.fake.ClientID, "response_type": "code",
	} {
		if q.Get(key) != value {
			t.Errorf("consent URL %s = %q, want %q", key, q.Get(key), value)
		}
	}
	if consent.Path != "/o/oauth2/v2/auth" || q.Get("state") == "" || q.Get("code_challenge") == "" {
		t.Errorf("consent URL %s", consent)
	}

	e.connect(t, user)
	want = map[string]any{"connected": true, "email": e.fake.Email, "running": false, "lastRun": nil,
		"nextRunAt": "2026-12-09T03:00:00.000Z"}
	if got := e.status(t, user); !reflect.DeepEqual(got, want) {
		t.Errorf("connected: %v", got)
	}

	// The refresh token is stored encrypted, for this user only.
	c, err := e.s.loadConnection(context.Background(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	token, err := e.s.openToken(c)
	if err != nil || !strings.HasPrefix(token, "refresh-") || strings.Contains(c.RefreshToken, token) {
		t.Errorf("stored token %q opens to %q, %v", c.RefreshToken, token, err)
	}
	moved := *c
	moved.UserID++
	if _, err := e.s.openToken(&moved); err == nil {
		t.Error("another user's row opens the token")
	}

	folders := func() []string {
		var names []string
		for _, f := range e.fake.Files() {
			names = append(names, f.Name+"="+f.AppProperties["linkvault"])
		}
		return names
	}
	if got := folders(); !slices.Equal(got, []string{"LinkVault backup=root", "files=files"}) {
		t.Errorf("Drive after connecting: %v", got)
	}

	// Connecting again, or from another server, uses the same folders.
	e.connect(t, user)
	if got := folders(); len(got) != 2 {
		t.Errorf("Drive after connecting again: %v", got)
	}

	if got := e.callback(t, user, false); got != "/settings/backup?error=access_denied" {
		t.Errorf("denied: %s", got)
	}

	// A state made for someone else, or expired, is refused.
	other := e.User("backup-other")
	res = e.Request("GET", "/api/v1/backup/google/connect", nil, other.Token)
	back, err := e.fake.Consent(res.Header.Get("Location"), true)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(back)
	if res := e.Request("GET", u.RequestURI(), nil, user.Token); res.Header.Get("Location") != "/settings/backup?error=invalid_state" {
		t.Errorf("another user's state: %d %s", res.Code, res.Header.Get("Location"))
	}
	e.clock.Advance(stateTTL + time.Second)
	if res := e.Request("GET", u.RequestURI(), nil, other.Token); res.Header.Get("Location") != "/settings/backup?error=invalid_state" {
		t.Errorf("expired state: %d %s", res.Code, res.Header.Get("Location"))
	}
	if res := e.Request("GET", "/api/v1/backup/google/callback?code=x&state=forged", nil, user.Token); res.Header.Get("Location") != "/settings/backup?error=invalid_state" {
		t.Errorf("forged state: %s", res.Header.Get("Location"))
	}
}

func TestBackupUploadsOnlyChanges(t *testing.T) {
	e := setup(t, 14)
	user := e.User("backup-incremental")
	other := e.User("backup-incremental-other")
	col := e.collection(t, user.ID, "Reading")
	link := e.link(t, user.ID, col, "https://example.com/a")
	paths := []string{
		fmt.Sprintf("archives/%d/%d.pdf", col, link),
		fmt.Sprintf("archives/%d/%d_readability.json", col, link),
		fmt.Sprintf("archives/preview/%d/%d.jpeg", col, link),
		fmt.Sprintf("uploads/avatar/%d.jpg", user.ID),
	}
	for _, p := range paths {
		e.write(t, p, "content of "+p)
	}
	otherCol := e.collection(t, other.ID, "Not mine")
	e.write(t, fmt.Sprintf("archives/%d/1.pdf", otherCol), "someone else's")
	e.write(t, fmt.Sprintf("uploads/avatar/%d.jpg", other.ID), "someone else's")
	e.connect(t, user)

	run := e.backup(t, user.ID)
	slices.Sort(paths)
	uploads := e.fake.TakeUploads()
	if run.ExportName == nil || !slices.Equal(uploads, append([]string{*run.ExportName}, paths...)) {
		t.Fatalf("first run uploaded %v (export %v)", uploads, run.ExportName)
	}
	var bytes int64
	for _, p := range paths {
		bytes += int64(len("content of " + p))
	}
	files := e.driveFiles()
	export := files[*run.ExportName]
	bytes += int64(len(export.Content))
	if run.Status != "success" || run.Error != nil || run.FilesUploaded != 5 || run.BytesUploaded != bytes || run.FilesDeleted != 0 {
		t.Errorf("first run: %+v", run)
	}
	want, err := migration.ExportJSON(context.Background(), e.Deps.Pool, user.ID)
	if err != nil || string(export.Content) != string(want) || export.MimeType != "application/json" {
		t.Errorf("backup file %s (%s), want the export", export.Content, export.MimeType)
	}
	for _, p := range paths {
		if f := files[p]; string(f.Content) != "content of "+p || f.AppProperties["path"] != p {
			t.Errorf("%s on Drive: %+v", p, f)
		}
	}

	// Nothing changed: only a new backup file.
	e.clock.Advance(24 * time.Hour)
	run = e.backup(t, user.ID)
	if uploads := e.fake.TakeUploads(); !slices.Equal(uploads, []string{*run.ExportName}) || run.FilesUploaded != 1 {
		t.Errorf("unchanged run uploaded %v, %+v", uploads, run)
	}

	// A changed file goes up again, to the same Drive file, and a new one.
	e.write(t, paths[0], "changed")
	added := fmt.Sprintf("archives/%d/%d.html", col, link)
	e.write(t, added, "<p>new</p>")
	e.clock.Advance(24 * time.Hour)
	run = e.backup(t, user.ID)
	uploads = e.fake.TakeUploads()
	wantUploads := []string{*run.ExportName, paths[0], added}
	slices.Sort(wantUploads[1:])
	if !slices.Equal(uploads, wantUploads) || run.FilesUploaded != 3 {
		t.Errorf("run after changes uploaded %v, %+v", uploads, run)
	}
	after := e.driveFiles()
	if f := after[paths[0]]; f.ID != files[paths[0]].ID || string(f.Content) != "changed" {
		t.Errorf("changed file on Drive: %+v (was %s)", f, files[paths[0]].ID)
	}

	// Connected again (or from a new server): what's on Drive counts as
	// uploaded, read a page at a time.
	e.fake.PageSize = 2
	e.connect(t, user)
	run = e.backup(t, user.ID)
	if uploads := e.fake.TakeUploads(); !slices.Equal(uploads, []string{*run.ExportName}) {
		t.Errorf("run after connecting again uploaded %v", uploads)
	}
}

func TestDeletedFilesStayForKeepDays(t *testing.T) {
	e := setup(t, 3)
	user := e.User("backup-deleted")
	col := e.collection(t, user.ID, "Reading")
	gone := fmt.Sprintf("archives/%d/1.pdf", col)
	back := fmt.Sprintf("archives/%d/2.pdf", col)
	e.write(t, gone, "pdf")
	e.write(t, back, "pdf 2")
	e.connect(t, user)
	e.backup(t, user.ID)

	for _, p := range []string{gone, back} {
		if err := e.Deps.Storage.Remove(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
	e.backup(t, user.ID)
	e.clock.Advance(2 * 24 * time.Hour)
	e.write(t, back, "pdf 2")
	run := e.backup(t, user.ID)
	if _, ok := e.driveFiles()[gone]; !ok || run.FilesDeleted != 0 {
		t.Fatalf("deleted before 3 days: %+v", run)
	}

	e.clock.Advance(24 * time.Hour)
	run = e.backup(t, user.ID)
	files := e.driveFiles()
	// The file, and the backup file beyond the 3 kept.
	if _, ok := files[gone]; ok || run.FilesDeleted != 2 {
		t.Errorf("not deleted after 3 days: %+v", run)
	}
	if _, ok := files[back]; !ok {
		t.Error("a file back in storage was deleted")
	}
	known, err := e.s.loadFiles(context.Background(), user.ID)
	if err != nil || len(known) != 1 || known[back] == nil || known[back].MissingSince != nil {
		t.Errorf("file state %v, %v", known, err)
	}
}

func TestExportRetention(t *testing.T) {
	e := setup(t, 2)
	user := e.User("backup-retention")
	e.connect(t, user)
	var names []string
	for range 4 {
		run := e.backup(t, user.ID)
		names = append(names, *run.ExportName)
		e.clock.Advance(24 * time.Hour)
	}
	run, _ := e.s.lastRun(context.Background(), user.ID)
	if run.FilesDeleted != 1 {
		t.Errorf("last run deleted %d files", run.FilesDeleted)
	}
	var kept []string
	for name := range e.driveFiles() {
		if strings.HasPrefix(name, exportPrefix) {
			kept = append(kept, name)
		}
	}
	slices.Sort(kept)
	if !slices.Equal(kept, names[2:]) {
		t.Errorf("kept %v of %v", kept, names)
	}
	if names[0] != "linkvault-backup-2026-12-08T12-00-00.000Z.json" {
		t.Errorf("backup file name %s", names[0])
	}
}

func TestRevokedAccess(t *testing.T) {
	e := setup(t, 14)
	user := e.User("backup-revoked")
	e.connect(t, user)
	e.fake.RevokeAll()

	run := e.backup(t, user.ID)
	if run.Status != "failed" || run.Error == nil || *run.Error != msgRevoked {
		t.Errorf("run: %+v", run)
	}
	status := e.status(t, user)
	if status["connected"] != false || status["email"] != nil || status["nextRunAt"] != nil {
		t.Errorf("status %v", status)
	}
	last := status["lastRun"].(map[string]any)
	if last["status"] != "failed" || last["error"] != msgRevoked {
		t.Errorf("last run %v", last)
	}
	if res := e.Request("POST", "/api/v1/backup/run", nil, user.Token); res.Code != http.StatusBadRequest ||
		res.Response() != "Google Drive is not connected." {
		t.Errorf("run when broken: %d %s", res.Code, res.Body)
	}

	// Connecting again mends it.
	e.connect(t, user)
	if run := e.backup(t, user.ID); run.Status != "success" {
		t.Errorf("after connecting again: %+v", run)
	}
}

func TestRetries(t *testing.T) {
	e := setup(t, 14)
	user := e.User("backup-retries")
	col := e.collection(t, user.ID, "Reading")
	e.write(t, fmt.Sprintf("archives/%d/1.pdf", col), "pdf")
	e.connect(t, user)

	// An access token Drive turns down is replaced once.
	e.fake.Fail(1, http.StatusUnauthorized, "authError", nil)
	e.fake.Fail(1, http.StatusTooManyRequests, "rateLimitExceeded", nil)
	e.fake.Fail(1, http.StatusForbidden, "userRateLimitExceeded", nil)
	e.fake.Fail(2, http.StatusInternalServerError, "backendError", func(r *http.Request) bool { return r.Method == http.MethodPost })
	if run := e.backup(t, user.ID); run.Status != "success" || run.FilesUploaded != 2 {
		t.Errorf("run with retried failures: %+v", run)
	}

	e.fake.Fail(1, http.StatusForbidden, "storageQuotaExceeded", func(r *http.Request) bool { return r.Method == http.MethodPost })
	if run := e.backup(t, user.ID); run.Status != "failed" || *run.Error != msgQuota {
		t.Errorf("run with a full Drive: %+v", run)
	}
	e.fake.Fail(1, http.StatusForbidden, "insufficientFilePermissions", nil)
	if run := e.backup(t, user.ID); run.Status != "failed" || *run.Error != "Google Drive answered 403: Injected failure." {
		t.Errorf("run with a refusal: %+v", run)
	}
	// Retried at most `attempts` times.
	e.fake.Fail(100, http.StatusServiceUnavailable, "backendError", nil)
	if run := e.backup(t, user.ID); run.Status != "failed" || *run.Error != "Google Drive answered 503: Injected failure." {
		t.Errorf("run while Drive is down: %+v", run)
	}
}

func TestResumableUpload(t *testing.T) {
	e := setup(t, 14)
	e.s.resumableAbove = 1000
	e.s.chunkSize = 256
	e.fake.HoldBack = true
	user := e.User("backup-resumable")
	col := e.collection(t, user.ID, "Reading")
	big := fmt.Sprintf("archives/%d/1.html", col)
	content := rand.Text() + rand.Text()
	for len(content) < 2500 {
		content += content
	}
	e.write(t, big, content)
	e.connect(t, user)
	// The third chunk fails once, mid-upload.
	chunks := 0
	e.fake.Fail(1, http.StatusServiceUnavailable, "backendError", func(r *http.Request) bool {
		if r.Method == http.MethodPut && r.Header.Get("Content-Range") != "" && !strings.HasPrefix(r.Header.Get("Content-Range"), "bytes */") {
			chunks++
			return chunks == 3
		}
		return false
	})

	run := e.backup(t, user.ID)
	if run.Status != "success" {
		t.Fatalf("run: %+v", run)
	}
	f := e.driveFiles()[big]
	if !bytes.Equal(f.Content, []byte(content)) || f.MimeType != "text/html; charset=utf-8" {
		t.Errorf("uploaded %d bytes (%s), want %d", len(f.Content), f.MimeType, len(content))
	}

	// Replacing it goes through a session too.
	e.write(t, big, strings.ToUpper(content))
	e.backup(t, user.ID)
	if after := e.driveFiles()[big]; after.ID != f.ID || string(after.Content) != strings.ToUpper(content) {
		t.Errorf("replaced: %d bytes, id %s (was %s)", len(after.Content), after.ID, f.ID)
	}
}

func TestRunRoute(t *testing.T) {
	e := setup(t, 14)
	user := e.User("backup-run")
	if res := e.Request("POST", "/api/v1/backup/run", nil, user.Token); res.Code != http.StatusBadRequest {
		t.Errorf("not connected: %d %s", res.Code, res.Body)
	}
	e.connect(t, user)

	lock, ok, err := e.s.tryLock(context.Background(), user.ID)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if res := e.Request("POST", "/api/v1/backup/run", nil, user.Token); res.Code != http.StatusConflict ||
		res.Response() != "A backup is already running." {
		t.Errorf("while running: %d %s", res.Code, res.Body)
	}
	if status := e.status(t, user); status["running"] != true {
		t.Errorf("status while running: %v", status)
	}
	lock.release()

	res := e.Request("POST", "/api/v1/backup/run", nil, user.Token)
	if res.Code != http.StatusAccepted || res.Response() != "Backup started." {
		t.Fatalf("run: %d %s", res.Code, res.Body)
	}
	e.s.wg.Wait()
	status := e.status(t, user)
	last := status["lastRun"].(map[string]any)
	if status["running"] != false || last["status"] != "success" || last["filesUploaded"] != 1.0 || last["startedAt"] != "2026-12-08T12:00:00.000Z" {
		t.Errorf("status after the run: %v", status)
	}
}

func TestScheduledRunOncePerTime(t *testing.T) {
	e := setup(t, 14)
	user := e.User("backup-scheduled")
	e.connect(t, user)
	at := time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)
	for range 2 {
		if err := e.s.runUser(context.Background(), user.ID, triggerSchedule, &at); err != nil {
			t.Fatal(err)
		}
	}
	var runs int
	if err := e.Deps.Pool.QueryRow(context.Background(), `SELECT count(*) FROM "BackupRun" WHERE "userId" = $1`, user.ID).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if runs != 1 {
		t.Errorf("%d runs for one scheduled time", runs)
	}
}

func TestInterruptedRun(t *testing.T) {
	e := setup(t, 14)
	user := e.User("backup-interrupted")
	e.connect(t, user)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runID, err := e.s.startRun(context.Background(), user.ID, triggerManual, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.s.execute(ctx, runID, user.ID)
	if run, _ := e.s.lastRun(context.Background(), user.ID); run.Status != "failed" || *run.Error != msgInterrupted {
		t.Errorf("cancelled run: %+v", run)
	}

	// A run a stopped server left "running" is closed by the next one.
	if _, err := e.s.startRun(context.Background(), user.ID, triggerManual, nil); err != nil {
		t.Fatal(err)
	}
	e.backup(t, user.ID)
	var stale int
	e.Deps.Pool.QueryRow(context.Background(), `SELECT count(*) FROM "BackupRun" WHERE "userId" = $1 AND status = 'running'`, user.ID).Scan(&stale)
	if stale != 0 {
		t.Errorf("%d runs left running", stale)
	}
}

func TestFoldersDeletedOnDrive(t *testing.T) {
	e := setup(t, 14)
	user := e.User("backup-trashed")
	col := e.collection(t, user.ID, "Reading")
	p := fmt.Sprintf("archives/%d/1.pdf", col)
	e.write(t, p, "pdf")
	e.connect(t, user)
	e.backup(t, user.ID)
	for _, f := range e.fake.Files() {
		if f.Name == "LinkVault backup" {
			e.fake.Trash(f.ID)
		}
	}
	e.fake.TakeUploads()
	if run := e.backup(t, user.ID); run.Status != "success" || run.FilesUploaded != 2 {
		t.Errorf("run after the folder was trashed: %+v", run)
	}
	if f, ok := e.driveFiles()[p]; !ok || string(f.Content) != "pdf" {
		t.Errorf("file not uploaded again: %+v", f)
	}

	// A file deleted on Drive is uploaded again when it changes.
	e.fake.Delete(e.driveFiles()[p].ID)
	e.write(t, p, "pdf v2")
	if run := e.backup(t, user.ID); run.Status != "success" || string(e.driveFiles()[p].Content) != "pdf v2" {
		t.Errorf("run after the file was deleted on Drive: %+v", run)
	}
}

func TestDisconnect(t *testing.T) {
	e := setup(t, 14)
	user := e.User("backup-disconnect")
	col := e.collection(t, user.ID, "Reading")
	e.write(t, fmt.Sprintf("archives/%d/1.pdf", col), "pdf")
	e.connect(t, user)
	e.backup(t, user.ID)
	c, _ := e.s.loadConnection(context.Background(), user.ID)
	token, _ := e.s.openToken(c)

	res := e.Request("DELETE", "/api/v1/backup/google", nil, user.Token)
	if res.Code != http.StatusOK || res.Response() != "Disconnected." {
		t.Fatalf("disconnect: %d %s", res.Code, res.Body)
	}
	if revoked := e.fake.Revoked(); !slices.Equal(revoked, []string{token}) {
		t.Errorf("revoked %v", revoked)
	}
	var connections, files int
	e.Deps.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM "BackupConnection" WHERE "userId" = $1),
		(SELECT count(*) FROM "BackupFile" WHERE "userId" = $1)`, user.ID).Scan(&connections, &files)
	if connections != 0 || files != 0 {
		t.Errorf("left %d connections, %d files", connections, files)
	}
	if len(e.driveFiles()) != 4 { // folders, backup file, pdf
		t.Errorf("Drive after disconnecting: %v", e.driveFiles())
	}
	if status := e.status(t, user); status["connected"] != false || status["lastRun"] == nil {
		t.Errorf("status %v", status)
	}
	if res := e.Request("DELETE", "/api/v1/backup/google", nil, user.Token); res.Code != http.StatusOK {
		t.Errorf("disconnect again: %d", res.Code)
	}
}

// A refresh token Google replaces is stored for the next run.
func TestRotatedRefreshToken(t *testing.T) {
	e := setup(t, 14)
	user := e.User("backup-rotated")
	e.connect(t, user)
	e.fake.RotateRefresh = true
	stored := func() string {
		c, _ := e.s.loadConnection(context.Background(), user.ID)
		token, err := e.s.openToken(c)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	before := stored()
	for range 2 {
		if run := e.backup(t, user.ID); run.Status != "success" {
			t.Fatalf("run: %+v", run)
		}
	}
	if stored() == before {
		t.Error("the new refresh token wasn't stored")
	}
}
