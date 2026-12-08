// Package backuptest is a stand-in for Google (OAuth consent, token and
// revoke endpoints, and the Drive v3 REST calls the backup makes), for tests
// and for trying the backup without a Google account. It serves Google's
// paths, so backup.EndpointsAt(fake.URL) points the backup at it.
package backuptest

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// File is a file on the fake Drive.
type File struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	MimeType      string            `json:"mimeType"`
	Parents       []string          `json:"parents"`
	AppProperties map[string]string `json:"appProperties,omitempty"`
	Trashed       bool              `json:"trashed"`
	Content       []byte            `json:"-"`
	seq           int
}

func (f *File) json() map[string]any {
	m := map[string]any{"id": f.ID, "name": f.Name, "mimeType": f.MimeType, "parents": f.Parents, "trashed": f.Trashed}
	if f.AppProperties != nil {
		m["appProperties"] = f.AppProperties
	}
	if f.MimeType != folderType {
		m["size"] = strconv.Itoa(len(f.Content))
	}
	return m
}

const folderType = "application/vnd.google-apps.folder"

// Fake is a stand-in for Google with one account.
type Fake struct {
	URL          string
	ClientID     string
	ClientSecret string
	Email        string

	// PageSize, when set, is the most files a list answers at once.
	PageSize int
	// HoldBack makes a resumable upload keep only half of each chunk but
	// the last, as a session that lost part of a request.
	HoldBack bool
	// RotateRefresh hands out a new refresh token with every refresh,
	// revoking the one used.
	RotateRefresh bool

	server *httptest.Server

	mu       sync.Mutex
	seq      int
	codes    map[string]grant
	refresh  map[string]bool   // live refresh tokens
	access   map[string]string // access token: its refresh token
	files    map[string]*File
	sessions map[string]*session
	failures []*failure
	uploads  []string
	revoked  []string
}

type grant struct{ challenge, redirectURI string }

type session struct {
	fileID string // the file an update replaces
	meta   map[string]any
	size   int
	data   []byte
	done   *File
}

type failure struct {
	match  func(*http.Request) bool
	status int
	reason string
	left   int
}

// New starts a fake Google on a local port.
func New() *Fake {
	f := newFake()
	f.server = httptest.NewServer(f)
	f.URL = f.server.URL
	return f
}

// NewAt starts a fake Google listening on addr (host:port), for manual
// checks that need a known address.
func NewAt(addr string) (*Fake, error) {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	f := newFake()
	f.server = httptest.NewUnstartedServer(f)
	f.server.Listener.Close()
	f.server.Listener = l
	f.server.Start()
	f.URL = f.server.URL
	return f, nil
}

func newFake() *Fake {
	return &Fake{
		ClientID: "fake-client.apps.googleusercontent.com", ClientSecret: "fake-client-secret", Email: "backup.user@gmail.test",
		codes: map[string]grant{}, refresh: map[string]bool{}, access: map[string]string{},
		files: map[string]*File{}, sessions: map[string]*session{},
	}
}

func (f *Fake) Close() { f.server.Close() }

// Fail answers the next n Drive requests match accepts (all when nil) with
// status, and reason in the error body (e.g. "rateLimitExceeded").
func (f *Fake) Fail(n, status int, reason string, match func(*http.Request) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures = append(f.failures, &failure{match: match, status: status, reason: reason, left: n})
}

// RevokeAll revokes every token, as a user removing the app's access.
func (f *Fake) RevokeAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.refresh)
	clear(f.access)
}

// Revoked are the tokens revoked through the revoke endpoint.
func (f *Fake) Revoked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.revoked)
}

// TakeUploads returns the names of the files whose content was uploaded
// since the last call, in order.
func (f *Fake) TakeUploads() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.uploads
	f.uploads = nil
	return u
}

// Files are the files on the fake Drive, in creation order.
func (f *Fake) Files() []File {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sorted()
}

func (f *Fake) sorted() []File {
	files := make([]File, 0, len(f.files))
	for _, file := range f.files {
		files = append(files, *file)
	}
	slices.SortFunc(files, func(a, b File) int { return a.seq - b.seq })
	return files
}

// Trash moves a file to the trash.
func (f *Fake) Trash(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if file, ok := f.files[id]; ok {
		file.Trashed = true
	}
}

// Delete deletes a file for good, as its owner can in Drive.
func (f *Fake) Delete(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, id)
}

// Consent answers the consent page at authURL (where the connect route
// sends the browser) like the user would, and returns where Google sends
// the browser back to.
func (f *Fake) Consent(authURL string, allow bool) (string, error) {
	u, err := url.Parse(authURL)
	if err != nil {
		return "", err
	}
	form := u.Query()
	form.Set("decision", "deny")
	if allow {
		form.Set("decision", "allow")
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.PostForm(f.URL+"/o/oauth2/v2/auth", form)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("consent: %d %s", resp.StatusCode, body)
	}
	return resp.Header.Get("Location"), nil
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case p == "/o/oauth2/v2/auth":
		f.consent(w, r)
	case p == "/token" && r.Method == http.MethodPost:
		f.token(w, r)
	case p == "/revoke" && r.Method == http.MethodPost:
		f.revoke(w, r)
	case p == "/_fake/files":
		f.mu.Lock()
		files := f.sorted()
		f.mu.Unlock()
		list := make([]map[string]any, len(files))
		for i := range files {
			list[i] = files[i].json()
		}
		writeJSON(w, http.StatusOK, list)
	case strings.HasPrefix(p, "/drive/v3/") || strings.HasPrefix(p, "/upload/drive/v3/"):
		f.drive(w, r)
	default:
		http.NotFound(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func driveError(w http.ResponseWriter, status int, reason, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{
		"code": status, "message": message, "errors": []map[string]string{{"reason": reason, "message": message}},
	}})
}

func randomToken(prefix string) string { return prefix + rand.Text() }

// OAuth.

func (f *Fake) consent(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	q := r.Form
	var problems []string
	for key, want := range map[string]string{"client_id": f.ClientID, "response_type": "code", "access_type": "offline",
		"prompt": "consent", "include_granted_scopes": "true", "code_challenge_method": "S256",
		"scope": "https://www.googleapis.com/auth/drive.file"} {
		if q.Get(key) != want {
			problems = append(problems, fmt.Sprintf("%s is %q, want %q", key, q.Get(key), want))
		}
	}
	if q.Get("redirect_uri") == "" || q.Get("state") == "" || q.Get("code_challenge") == "" {
		problems = append(problems, "redirect_uri, state and code_challenge are required")
	}
	if len(problems) > 0 {
		http.Error(w, "invalid request: "+strings.Join(problems, "; "), http.StatusBadRequest)
		return
	}

	if r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><title>Fake Google: sign in</title></head><body style="font-family:sans-serif;max-width:32rem;margin:4rem auto">
<h1>Fake Google</h1><p>LinkVault wants to see, create and delete the Google Drive files it creates, for <b>%s</b>.</p><form method="post">`, html.EscapeString(f.Email))
		for key, values := range q {
			for _, v := range values {
				fmt.Fprintf(w, `<input type="hidden" name="%s" value="%s">`, html.EscapeString(key), html.EscapeString(v))
			}
		}
		fmt.Fprint(w, `<button name="decision" value="deny" data-testid="fake-google-deny">Cancel</button> <button name="decision" value="allow" data-testid="fake-google-allow">Allow</button></form></body></html>`)
		return
	}

	back, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	params := url.Values{"state": {q.Get("state")}}
	if q.Get("decision") == "allow" {
		code := randomToken("code-")
		f.mu.Lock()
		f.codes[code] = grant{challenge: q.Get("code_challenge"), redirectURI: q.Get("redirect_uri")}
		f.mu.Unlock()
		params.Set("code", code)
		params.Set("scope", q.Get("scope"))
	} else {
		params.Set("error", "access_denied")
	}
	back.RawQuery = params.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func tokenError(w http.ResponseWriter, status int, code, description string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": description})
}

func (f *Fake) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		tokenError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	id, secret, ok := r.BasicAuth()
	if !ok {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if id != f.ClientID || secret != f.ClientSecret {
		tokenError(w, http.StatusUnauthorized, "invalid_client", "The OAuth client was not found.")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var refresh string
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		g, ok := f.codes[r.PostForm.Get("code")]
		delete(f.codes, r.PostForm.Get("code"))
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		switch {
		case !ok:
			tokenError(w, http.StatusBadRequest, "invalid_grant", "Malformed auth code.")
			return
		case g.redirectURI != r.PostForm.Get("redirect_uri"):
			tokenError(w, http.StatusBadRequest, "redirect_uri_mismatch", "Bad Request")
			return
		case base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge:
			tokenError(w, http.StatusBadRequest, "invalid_grant", "Invalid code verifier.")
			return
		}
		refresh = randomToken("refresh-")
		f.refresh[refresh] = true
	case "refresh_token":
		refresh = r.PostForm.Get("refresh_token")
		if !f.refresh[refresh] {
			tokenError(w, http.StatusBadRequest, "invalid_grant", "Token has been expired or revoked.")
			return
		}
		if f.RotateRefresh {
			delete(f.refresh, refresh)
			refresh = randomToken("refresh-")
			f.refresh[refresh] = true
		}
	default:
		tokenError(w, http.StatusBadRequest, "unsupported_grant_type", "Invalid grant_type.")
		return
	}
	access := randomToken("access-")
	f.access[access] = refresh
	body := map[string]any{"access_token": access, "expires_in": 3599, "token_type": "Bearer",
		"scope": "https://www.googleapis.com/auth/drive.file"}
	if r.PostForm.Get("grant_type") == "authorization_code" || f.RotateRefresh {
		body["refresh_token"] = refresh
	}
	writeJSON(w, http.StatusOK, body)
}

func (f *Fake) revoke(w http.ResponseWriter, r *http.Request) {
	token := r.FormValue("token")
	f.mu.Lock()
	defer f.mu.Unlock()
	refresh := token
	if rt, ok := f.access[token]; ok {
		refresh = rt
	}
	if !f.refresh[refresh] {
		tokenError(w, http.StatusBadRequest, "invalid_token", "Token expired or revoked")
		return
	}
	delete(f.refresh, refresh)
	for a, rt := range f.access {
		if rt == refresh {
			delete(f.access, a)
		}
	}
	f.revoked = append(f.revoked, token)
	w.WriteHeader(http.StatusOK)
}

// Drive.

func (f *Fake) drive(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, fail := range f.failures {
		if fail.left > 0 && (fail.match == nil || fail.match(r)) {
			fail.left--
			io.Copy(io.Discard, r.Body)
			if fail.status == http.StatusTooManyRequests || fail.status == http.StatusServiceUnavailable {
				w.Header().Set("Retry-After", "0")
			}
			driveError(w, fail.status, fail.reason, "Injected failure.")
			return
		}
	}
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if refresh, ok := f.access[token]; !ok || !f.refresh[refresh] {
		driveError(w, http.StatusUnauthorized, "authError", "Invalid Credentials")
		return
	}

	p := r.URL.Path
	q := r.URL.Query()
	switch {
	case p == "/drive/v3/about" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"user": map[string]any{"emailAddress": f.Email}})
	case p == "/drive/v3/files" && r.Method == http.MethodGet:
		f.list(w, r)
	case p == "/drive/v3/files" && r.Method == http.MethodPost:
		var meta map[string]any
		if err := json.NewDecoder(r.Body).Decode(&meta); err != nil {
			driveError(w, http.StatusBadRequest, "parseError", err.Error())
			return
		}
		file, ok := f.create(w, meta, "", nil)
		if ok {
			writeJSON(w, http.StatusOK, file.json())
		}
	case strings.HasPrefix(p, "/drive/v3/files/"):
		file, ok := f.files[strings.TrimPrefix(p, "/drive/v3/files/")]
		if !ok {
			driveError(w, http.StatusNotFound, "notFound", "File not found: "+strings.TrimPrefix(p, "/drive/v3/files/")+".")
			return
		}
		switch {
		case r.Method == http.MethodDelete:
			delete(f.files, file.ID)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && q.Get("alt") == "media":
			w.Header().Set("Content-Type", file.MimeType)
			w.Write(file.Content)
		case r.Method == http.MethodGet:
			writeJSON(w, http.StatusOK, file.json())
		default:
			driveError(w, http.StatusMethodNotAllowed, "badMethod", r.Method)
		}
	case strings.HasPrefix(p, "/upload/drive/v3/files"):
		f.upload(w, r)
	default:
		driveError(w, http.StatusNotFound, "notFound", "No such call.")
	}
}

var (
	inParents = regexp.MustCompile(`'([^']*)' in parents`)
	hasProp   = regexp.MustCompile(`appProperties has \{ key='([^']*)' and value='([^']*)' \}`)
	isType    = regexp.MustCompile(`mimeType = '([^']*)'`)
)

func (f *Fake) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query := q.Get("q")
	var matches []*File
	for _, file := range f.files {
		if strings.Contains(query, "trashed = false") && file.Trashed {
			continue
		}
		if m := inParents.FindStringSubmatch(query); m != nil && !slices.Contains(file.Parents, m[1]) {
			continue
		}
		if m := hasProp.FindStringSubmatch(query); m != nil && file.AppProperties[m[1]] != m[2] {
			continue
		}
		if m := isType.FindStringSubmatch(query); m != nil && file.MimeType != m[1] {
			continue
		}
		matches = append(matches, file)
	}
	slices.SortFunc(matches, func(a, b *File) int { return a.seq - b.seq })
	size, _ := strconv.Atoi(q.Get("pageSize"))
	if size <= 0 || size > 1000 {
		size = 100
	}
	if f.PageSize > 0 {
		size = min(size, f.PageSize)
	}
	start, _ := strconv.Atoi(q.Get("pageToken"))
	start = min(start, len(matches))
	end := min(start+size, len(matches))
	page := make([]map[string]any, 0, end-start)
	for _, file := range matches[start:end] {
		page = append(page, file.json())
	}
	body := map[string]any{"files": page}
	if end < len(matches) {
		body["nextPageToken"] = strconv.Itoa(end)
	}
	writeJSON(w, http.StatusOK, body)
}

// create adds a file from upload metadata; ok is false after answering an
// error.
func (f *Fake) create(w http.ResponseWriter, meta map[string]any, contentType string, content []byte) (*File, bool) {
	name, _ := meta["name"].(string)
	file := &File{Name: name, Content: content}
	file.MimeType, _ = meta["mimeType"].(string)
	if file.MimeType == "" {
		file.MimeType = contentType
	}
	if file.MimeType == "" {
		file.MimeType = "application/octet-stream"
	}
	if parents, ok := meta["parents"].([]any); ok {
		for _, p := range parents {
			id, _ := p.(string)
			if _, exists := f.files[id]; !exists {
				driveError(w, http.StatusNotFound, "notFound", "File not found: "+id+".")
				return nil, false
			}
			file.Parents = append(file.Parents, id)
		}
	}
	setProps(file, meta)
	f.seq++
	file.seq = f.seq
	file.ID = fmt.Sprintf("file%04d%s", f.seq, strings.ToLower(rand.Text()[:6]))
	f.files[file.ID] = file
	return file, true
}

func setProps(file *File, meta map[string]any) {
	props, _ := meta["appProperties"].(map[string]any)
	for k, v := range props {
		if file.AppProperties == nil {
			file.AppProperties = map[string]string{}
		}
		if s, ok := v.(string); ok {
			file.AppProperties[k] = s
		} else {
			delete(file.AppProperties, k)
		}
	}
}

// store finishes an upload: a new file, or new content for fileID.
func (f *Fake) store(w http.ResponseWriter, fileID string, meta map[string]any, contentType string, content []byte) (*File, bool) {
	var file *File
	if fileID == "" {
		var ok bool
		if file, ok = f.create(w, meta, contentType, content); !ok {
			return nil, false
		}
	} else {
		var ok bool
		if file, ok = f.files[fileID]; !ok {
			driveError(w, http.StatusNotFound, "notFound", "File not found: "+fileID+".")
			return nil, false
		}
		if name, ok := meta["name"].(string); ok {
			file.Name = name
		}
		setProps(file, meta)
		file.Content = content
	}
	f.uploads = append(f.uploads, file.Name)
	return file, true
}

func (f *Fake) upload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	fileID := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/upload/drive/v3/files"), "/")
	switch {
	case r.Method == http.MethodPut && q.Get("upload_id") != "":
		f.chunk(w, r, q.Get("upload_id"))
		return
	case r.Method != http.MethodPost && r.Method != http.MethodPatch, r.Method == http.MethodPost && fileID != "",
		r.Method == http.MethodPatch && fileID == "":
		driveError(w, http.StatusBadRequest, "badRequest", "Unexpected upload request.")
		return
	}
	if fileID != "" {
		if _, ok := f.files[fileID]; !ok {
			driveError(w, http.StatusNotFound, "notFound", "File not found: "+fileID+".")
			return
		}
	}

	switch q.Get("uploadType") {
	case "multipart":
		mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "multipart/related" {
			driveError(w, http.StatusBadRequest, "badContent", "Want multipart/related.")
			return
		}
		mr := multipart.NewReader(r.Body, params["boundary"])
		part, err := mr.NextPart()
		var meta map[string]any
		if err != nil || json.NewDecoder(part).Decode(&meta) != nil {
			driveError(w, http.StatusBadRequest, "badContent", "Bad metadata part.")
			return
		}
		part, err = mr.NextPart()
		if err != nil {
			driveError(w, http.StatusBadRequest, "badContent", "No media part.")
			return
		}
		content, _ := io.ReadAll(part)
		if file, ok := f.store(w, fileID, meta, part.Header.Get("Content-Type"), content); ok {
			writeJSON(w, http.StatusOK, file.json())
		}
	case "resumable":
		var meta map[string]any
		if err := json.NewDecoder(r.Body).Decode(&meta); err != nil {
			driveError(w, http.StatusBadRequest, "parseError", err.Error())
			return
		}
		size, err := strconv.Atoi(r.Header.Get("X-Upload-Content-Length"))
		if err != nil {
			driveError(w, http.StatusBadRequest, "badRequest", "X-Upload-Content-Length is required.")
			return
		}
		if t := r.Header.Get("X-Upload-Content-Type"); t != "" && meta["mimeType"] == nil {
			meta["mimeType"] = t
		}
		id := randomToken("upload-")
		f.sessions[id] = &session{fileID: fileID, meta: meta, size: size}
		w.Header().Set("Location", f.URL+"/upload/drive/v3/files?uploadType=resumable&upload_id="+id)
		w.WriteHeader(http.StatusOK)
	default:
		driveError(w, http.StatusBadRequest, "badRequest", "Unknown uploadType.")
	}
}

var contentRange = regexp.MustCompile(`^bytes (?:(\d+)-(\d+)|\*)/(\d+)$`)

func (f *Fake) chunk(w http.ResponseWriter, r *http.Request, id string) {
	s, ok := f.sessions[id]
	if !ok {
		driveError(w, http.StatusNotFound, "notFound", "No such upload session.")
		return
	}
	body, _ := io.ReadAll(r.Body)
	m := contentRange.FindStringSubmatch(r.Header.Get("Content-Range"))
	if m == nil || m[3] != strconv.Itoa(s.size) {
		driveError(w, http.StatusBadRequest, "badRequest", "Bad Content-Range "+r.Header.Get("Content-Range"))
		return
	}
	if s.done != nil {
		writeJSON(w, http.StatusOK, s.done.json())
		return
	}
	if m[1] != "" {
		start, _ := strconv.Atoi(m[1])
		end, _ := strconv.Atoi(m[2])
		if start > len(s.data) || end-start+1 != len(body) || end >= s.size {
			driveError(w, http.StatusBadRequest, "badRequest", fmt.Sprintf("Range %d-%d with %d bytes held", start, end, len(s.data)))
			return
		}
		if f.HoldBack && end+1 < s.size && len(body) > 1 {
			body = body[:len(body)/2]
		}
		s.data = append(s.data[:start], body...)
	}
	if len(s.data) == s.size {
		file, ok := f.store(w, s.fileID, s.meta, "", s.data)
		if ok {
			s.done = file
			writeJSON(w, http.StatusOK, file.json())
		}
		return
	}
	if len(s.data) > 0 {
		w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", len(s.data)-1))
	}
	w.WriteHeader(http.StatusPermanentRedirect)
}
