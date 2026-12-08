package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

// drive is the user's Google Drive through the REST API (v3). Only the
// few calls a backup needs, so no Google client library.
type drive struct {
	s      *Service
	tokens *tokenSource
}

const folderType = "application/vnd.google-apps.folder"

// appProperties keys: what a file is to LinkVault ("root", "files",
// "export" or "file") and, for a mirrored file, its storage path and the
// version of the storage's copy that was uploaded.
const (
	propKind    = "linkvault"
	propPath    = "path"
	propVersion = "version"
)

type driveFile struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	MimeType      string            `json:"mimeType,omitempty"`
	Size          string            `json:"size,omitempty"`
	Trashed       bool              `json:"trashed,omitempty"`
	AppProperties map[string]string `json:"appProperties,omitempty"`
}

func (f driveFile) size() int64 {
	n, _ := strconv.ParseInt(f.Size, 10, 64)
	return n
}

// driveError is a request Drive refused.
type driveError struct {
	Status  int
	Reason  string
	Message string
}

func (e *driveError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("Google Drive answered %d", e.Status)
	}
	return fmt.Sprintf("Google Drive answered %d: %s", e.Status, e.Message)
}

func isNotFound(err error) bool {
	var de *driveError
	return errors.As(err, &de) && de.Status == http.StatusNotFound
}

func readDriveError(resp *http.Response) *driveError {
	defer resp.Body.Close()
	var body struct {
		Error struct {
			Message string `json:"message"`
			Errors  []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	e := &driveError{Status: resp.StatusCode}
	if json.Unmarshal(raw, &body) == nil {
		e.Message = body.Error.Message
		if len(body.Error.Errors) > 0 {
			e.Reason = body.Error.Errors[0].Reason
		}
	}
	return e
}

// retryable is a refusal Google asks to retry with exponential backoff:
// rate limits and server errors.
func (e *driveError) retryable() bool {
	switch {
	case e.Status == http.StatusTooManyRequests, e.Status >= 500:
		return true
	case e.Status == http.StatusForbidden:
		return e.Reason == "rateLimitExceeded" || e.Reason == "userRateLimitExceeded"
	}
	return false
}

// wait sleeps before attempt (from 1), the Retry-After Google asked for or
// an exponential backoff with jitter.
func (s *Service) wait(ctx context.Context, attempt int, retryAfter string) error {
	delay := s.retryDelay << (attempt - 1)
	if delay > 32*time.Second || delay <= 0 {
		delay = 32 * time.Second
	}
	delay += time.Duration(rand.Int64N(int64(delay)/2 + 1))
	if secs, err := strconv.Atoi(retryAfter); err == nil && secs >= 0 {
		delay = time.Duration(secs) * time.Second
	}
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// send sends the request newRequest makes (once per attempt), with an
// access token. With retry, a rate limit, server error or failed connection
// is tried again with backoff. A 401 is tried once more with a new access
// token, then it's errRevoked. Answers of 400 and above come back as
// *driveError.
func (d *drive) send(ctx context.Context, retry bool, newRequest func() (*http.Request, error)) (*http.Response, error) {
	reauthorized := false
	for attempt := 1; ; attempt++ {
		token, err := d.tokens.Token()
		if err != nil {
			return nil, err
		}
		req, err := newRequest()
		if err != nil {
			return nil, err
		}
		req = req.WithContext(ctx)
		token.SetAuthHeader(req)
		resp, err := d.s.http.Do(req)
		if err != nil {
			if !retry || ctx.Err() != nil || attempt >= d.s.attempts {
				return nil, err
			}
			if err := d.s.wait(ctx, attempt, ""); err != nil {
				return nil, err
			}
			continue
		}
		if resp.StatusCode < 400 {
			return resp, nil
		}
		if resp.StatusCode == http.StatusUnauthorized {
			resp.Body.Close()
			if reauthorized {
				return nil, errRevoked
			}
			reauthorized = true
			d.tokens.invalidate()
			attempt--
			continue
		}
		de := readDriveError(resp)
		if !retry || !de.retryable() || attempt >= d.s.attempts {
			return nil, de
		}
		if err := d.s.wait(ctx, attempt, resp.Header.Get("Retry-After")); err != nil {
			return nil, err
		}
	}
}

// call sends a request with an optional JSON body and decodes a JSON
// answer into out (when not nil).
func (d *drive) call(ctx context.Context, method, rawURL string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	resp, err := d.send(ctx, true, func() (*http.Request, error) {
		req, err := http.NewRequest(method, rawURL, bytes.NewReader(payload))
		if err == nil && body != nil {
			req.Header.Set("Content-Type", "application/json; charset=UTF-8")
		}
		return req, err
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

const fileFields = "id,name,mimeType,size,trashed,appProperties"

func (d *drive) url(base, p string, query url.Values) string {
	return base + p + "?" + query.Encode()
}

// email is the Google account's address.
func (d *drive) email(ctx context.Context) (string, error) {
	var about struct {
		User struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"user"`
	}
	err := d.call(ctx, http.MethodGet, d.url(d.s.google.DriveURL, "/about", url.Values{"fields": {"user(emailAddress)"}}), nil, &about)
	return about.User.EmailAddress, err
}

// quote is a string literal of the Drive query language.
func quote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// kindQuery matches the files of one kind, optionally in one folder.
func kindQuery(parent, kind string) string {
	q := "appProperties has { key=" + quote(propKind) + " and value=" + quote(kind) + " } and trashed = false"
	if parent != "" {
		q = quote(parent) + " in parents and " + q
	}
	return q
}

// list returns every file q matches, oldest first.
func (d *drive) list(ctx context.Context, q string) ([]driveFile, error) {
	var files []driveFile
	query := url.Values{
		"q":        {q},
		"fields":   {"nextPageToken,files(" + fileFields + ")"},
		"pageSize": {"1000"},
		"orderBy":  {"createdTime"},
		"spaces":   {"drive"},
	}
	for {
		var page struct {
			NextPageToken string      `json:"nextPageToken"`
			Files         []driveFile `json:"files"`
		}
		if err := d.call(ctx, http.MethodGet, d.url(d.s.google.DriveURL, "/files", query), nil, &page); err != nil {
			return nil, err
		}
		files = append(files, page.Files...)
		if page.NextPageToken == "" {
			return files, nil
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

// folderUsable tells whether a folder is still there, out of the trash.
func (d *drive) folderUsable(ctx context.Context, id string) (bool, error) {
	var f driveFile
	err := d.call(ctx, http.MethodGet, d.url(d.s.google.DriveURL, "/files/"+url.PathEscape(id), url.Values{"fields": {fileFields}}), nil, &f)
	if isNotFound(err) {
		return false, nil
	}
	return err == nil && !f.Trashed, err
}

// folder finds the folder of a kind in parent ("" for any), or creates it
// named name; a folder made by an earlier connection (even from another
// LinkVault server with the same OAuth client) is used again.
func (d *drive) folder(ctx context.Context, parent, kind, name string) (string, error) {
	found, err := d.list(ctx, "mimeType = "+quote(folderType)+" and "+kindQuery(parent, kind))
	if err != nil {
		return "", err
	}
	if len(found) > 0 {
		return found[0].ID, nil
	}
	meta := driveFile{Name: name, MimeType: folderType, AppProperties: map[string]string{propKind: kind}}
	body := map[string]any{"name": meta.Name, "mimeType": meta.MimeType, "appProperties": meta.AppProperties}
	if parent != "" {
		body["parents"] = []string{parent}
	}
	var created driveFile
	err = d.call(ctx, http.MethodPost, d.url(d.s.google.DriveURL, "/files", url.Values{"fields": {"id"}}), body, &created)
	return created.ID, err
}

// folders returns the backup folder and its folder of mirrored files.
func (d *drive) folders(ctx context.Context) (root, files string, err error) {
	if root, err = d.folder(ctx, "", "root", "LinkVault backup"); err != nil {
		return "", "", err
	}
	files, err = d.folder(ctx, root, "files", "files")
	return root, files, err
}

func (d *drive) remove(ctx context.Context, id string) error {
	err := d.call(ctx, http.MethodDelete, d.url(d.s.google.DriveURL, "/files/"+url.PathEscape(id), nil), nil, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}

// download opens a file's content.
func (d *drive) download(ctx context.Context, id string) (io.ReadCloser, error) {
	resp, err := d.send(ctx, true, func() (*http.Request, error) {
		return http.NewRequest(http.MethodGet, d.url(d.s.google.DriveURL, "/files/"+url.PathEscape(id), url.Values{"alt": {"media"}}), nil)
	})
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// upload is a file to create, or to replace the content of (id set).
type upload struct {
	id     string
	name   string
	parent string
	props  map[string]string
	size   int64
	// open reads the content, size bytes.
	open func() (io.ReadCloser, error)
}

// errContentChanged is a file that changed while it was read.
var errContentChanged = errors.New("the file changed while it was uploaded")

// metadata is the JSON part of an upload; a file being replaced keeps its
// name and folder.
func (u upload) metadata() map[string]any {
	m := map[string]any{"appProperties": u.props}
	if u.id == "" {
		m["name"] = u.name
		m["parents"] = []string{u.parent}
	}
	return m
}

func (u upload) contentType() string {
	if t := mime.TypeByExtension(path.Ext(u.name)); t != "" {
		return t
	}
	return "application/octet-stream"
}

// target is the upload URL of u and its method.
func (d *drive) target(u upload, uploadType string) (method, rawURL string) {
	query := url.Values{"uploadType": {uploadType}, "fields": {"id"}}
	if u.id == "" {
		return http.MethodPost, d.url(d.s.google.UploadURL, "/files", query)
	}
	return http.MethodPatch, d.url(d.s.google.UploadURL, "/files/"+url.PathEscape(u.id), query)
}

// put uploads u and returns its file id: small files in one multipart
// request, large ones in a resumable upload.
func (d *drive) put(ctx context.Context, u upload) (string, error) {
	if u.size > d.s.resumableAbove {
		return d.putResumable(ctx, u)
	}
	f, err := u.open()
	if err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(f, d.s.resumableAbove+1))
	f.Close()
	if err != nil {
		return "", err
	}
	if int64(len(data)) != u.size {
		return "", errContentChanged
	}
	meta, err := json.Marshal(u.metadata())
	if err != nil {
		return "", err
	}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, _ := w.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/json; charset=UTF-8"}})
	part.Write(meta)
	part, _ = w.CreatePart(textproto.MIMEHeader{"Content-Type": {u.contentType()}})
	part.Write(data)
	w.Close()

	method, target := d.target(u, "multipart")
	resp, err := d.send(ctx, true, func() (*http.Request, error) {
		req, err := http.NewRequest(method, target, bytes.NewReader(body.Bytes()))
		if err == nil {
			req.Header.Set("Content-Type", "multipart/related; boundary="+w.Boundary())
		}
		return req, err
	})
	if err != nil {
		return "", err
	}
	return uploadedID(resp)
}

func uploadedID(resp *http.Response) (string, error) {
	defer resp.Body.Close()
	var f driveFile
	if err := json.NewDecoder(resp.Body).Decode(&f); err != nil {
		return "", err
	}
	if f.ID == "" {
		return "", errors.New("Google Drive answered an upload without a file id")
	}
	return f.ID, nil
}

// putResumable uploads u in chunks to an upload session. A chunk that
// fails is sent again, after asking the session how much of it arrived,
// from the first byte that didn't.
func (d *drive) putResumable(ctx context.Context, u upload) (string, error) {
	meta, err := json.Marshal(u.metadata())
	if err != nil {
		return "", err
	}
	method, target := d.target(u, "resumable")
	resp, err := d.send(ctx, true, func() (*http.Request, error) {
		req, err := http.NewRequest(method, target, bytes.NewReader(meta))
		if err == nil {
			req.Header.Set("Content-Type", "application/json; charset=UTF-8")
			req.Header.Set("X-Upload-Content-Type", u.contentType())
			req.Header.Set("X-Upload-Content-Length", strconv.FormatInt(u.size, 10))
		}
		return req, err
	})
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	session := resp.Header.Get("Location")
	if session == "" {
		return "", errors.New("Google Drive answered a resumable upload without a session")
	}

	f, err := u.open()
	if err != nil {
		return "", err
	}
	defer f.Close()
	chunk := make([]byte, d.s.chunkSize)
	var offset int64 // the bytes the session holds
	for {
		if offset >= u.size {
			return "", errors.New("Google Drive holds a whole upload without creating the file")
		}
		start := offset
		n, err := io.ReadFull(f, chunk[:min(int64(len(chunk)), u.size-start)])
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return "", errContentChanged
		}
		if err != nil {
			return "", err
		}
		end := start + int64(n)
		failures := 0
		for offset < end {
			resp, err := d.putChunk(ctx, session, chunk[offset-start:n], offset, u.size)
			if err != nil {
				if !uploadRetryable(ctx, err) || failures >= d.s.attempts {
					return "", err
				}
				failures++
				if err := d.s.wait(ctx, failures, ""); err != nil {
					return "", err
				}
				if resp, err = d.uploadStatus(ctx, session, u.size); err != nil {
					return "", err
				}
			}
			if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated {
				return uploadedID(resp)
			}
			confirmed, ok := confirmedBytes(resp.Header.Get("Range"))
			resp.Body.Close()
			if !ok || confirmed < start || confirmed > end {
				return "", fmt.Errorf("Google Drive holds %q of an upload sent up to byte %d", resp.Header.Get("Range"), end)
			}
			if confirmed <= offset {
				if failures++; failures > d.s.attempts {
					return "", errors.New("Google Drive keeps refusing part of an upload")
				}
			}
			offset = confirmed
		}
	}
}

// putChunk sends body as the bytes of an upload from offset on, without
// retrying: a failed chunk may have partly arrived.
func (d *drive) putChunk(ctx context.Context, session string, body []byte, offset, size int64) (*http.Response, error) {
	return d.send(ctx, false, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPut, session, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+int64(len(body))-1, size))
		}
		return req, err
	})
}

// uploadStatus asks an upload session how many bytes it holds.
func (d *drive) uploadStatus(ctx context.Context, session string, size int64) (*http.Response, error) {
	return d.send(ctx, true, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPut, session, nil)
		if err == nil {
			req.Header.Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		}
		return req, err
	})
}

// uploadRetryable is a chunk worth sending again: refused for a reason
// that passes, or lost on the way.
func uploadRetryable(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, errRevoked) {
		return false
	}
	var de *driveError
	if errors.As(err, &de) {
		return de.retryable()
	}
	return true
}

// confirmedBytes reads the Range header of a 308 answer ("bytes=0-1234"):
// how many bytes the session holds, 0 without the header.
func confirmedBytes(header string) (int64, bool) {
	if header == "" {
		return 0, true
	}
	_, last, ok := strings.Cut(strings.TrimPrefix(header, "bytes="), "-")
	n, err := strconv.ParseInt(last, 10, 64)
	return n + 1, ok && err == nil
}
