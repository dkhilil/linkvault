package storage

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/config"
)

// fakeS3 keeps objects in memory and records every request, to check what
// the client sends S3-compatible services (packages/filesystem/s3Client.test.ts).
type fakeS3 struct {
	mu       sync.Mutex
	objects  map[string][]byte
	requests []fakeRequest
}

type fakeRequest struct {
	method, path string
	header       http.Header
	body         []byte
}

var deleteKey = regexp.MustCompile(`<Key>([^<]*)</Key>`)

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, fakeRequest{r.Method, r.URL.Path, r.Header.Clone(), body})

	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if bucket != "linkvault" {
		http.Error(w, "unexpected bucket "+bucket, http.StatusBadRequest)
		return
	}
	notFound := func() {
		w.WriteHeader(http.StatusNotFound)
		if r.Method != http.MethodHead {
			fmt.Fprintf(w, `<Error><Code>NoSuchKey</Code><Key>%s</Key></Error>`, key)
		}
	}
	switch {
	case r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "":
		_, src, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("X-Amz-Copy-Source"), "/"), "/")
		data, ok := f.objects[src]
		if !ok {
			notFound()
			return
		}
		f.objects[key] = data
		fmt.Fprint(w, `<CopyObjectResult><ETag>"etag"</ETag></CopyObjectResult>`)
	case r.Method == http.MethodPut:
		f.objects[key] = body
		w.Header().Set("ETag", `"etag"`)
	case r.Method == http.MethodHead || r.Method == http.MethodGet && key != "":
		data, ok := f.objects[key]
		if !ok {
			notFound()
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		w.Header().Set("ETag", `"etag"`)
		w.Header().Set("Last-Modified", "Sun, 06 Dec 2026 12:00:00 GMT")
		if r.Method == http.MethodGet {
			w.Write(data)
		}
	case r.Method == http.MethodGet:
		prefix := r.URL.Query().Get("prefix")
		var keys []string
		for k := range f.objects {
			if strings.HasPrefix(k, prefix) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		fmt.Fprint(w, `<ListBucketResult><Name>linkvault</Name><IsTruncated>false</IsTruncated>`)
		for _, k := range keys {
			fmt.Fprintf(w, `<Contents><Key>%s</Key><Size>%d</Size></Contents>`, k, len(f.objects[k]))
		}
		fmt.Fprintf(w, `<KeyCount>%d</KeyCount></ListBucketResult>`, len(keys))
	case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
		fmt.Fprint(w, `<DeleteResult>`)
		for _, m := range deleteKey.FindAllSubmatch(body, -1) {
			delete(f.objects, string(m[1]))
			fmt.Fprintf(w, `<Deleted><Key>%s</Key></Deleted>`, m[1])
		}
		fmt.Fprint(w, `</DeleteResult>`)
	case r.Method == http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}
}

// take returns the requests so far and forgets them.
func (f *fakeS3) take() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.requests
	f.requests = nil
	return r
}

func (f *fakeS3) put(key, data string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[key] = []byte(data)
}

func (f *fakeS3) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var keys []string
	for k := range f.objects {
		keys = append(keys, k)
	}
	return keys
}

func checksumHeaders(h http.Header) []string {
	var names []string
	for name := range h {
		if n := strings.ToLower(name); strings.HasPrefix(n, "x-amz-checksum") || strings.HasPrefix(n, "x-amz-sdk-checksum") {
			names = append(names, name)
		}
	}
	return names
}

func md5Base64(data []byte) string {
	sum := md5.Sum(data)
	return base64.StdEncoding.EncodeToString(sum[:])
}

func TestS3Requests(t *testing.T) {
	t.Parallel()
	fake := &fakeS3{objects: map[string][]byte{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	// No SPACES_FORCE_PATH_STYLE: an IP endpoint still gets path-style
	// requests (/linkvault/<key>), as with the AWS SDK.
	s, err := New(config.StorageConfig{S3: &config.S3Config{
		Endpoint: srv.URL, Region: "us-east-1", Key: "key", Secret: "secret", Bucket: "linkvault",
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	t.Run("uploads with Content-MD5 and no newer checksum headers", func(t *testing.T) {
		if err := s.Write(ctx, "archives/1/1.html", []byte("<p>hi</p>")); err != nil {
			t.Fatal(err)
		}
		reqs := fake.take()
		if len(reqs) != 1 || reqs[0].method != http.MethodPut || reqs[0].path != "/linkvault/archives/1/1.html" {
			t.Fatalf("requests = %+v", reqs)
		}
		put := reqs[0]
		if got := put.header.Get("Content-Md5"); got != md5Base64([]byte("<p>hi</p>")) {
			t.Errorf("Content-MD5 = %q", got)
		}
		if h := checksumHeaders(put.header); len(h) != 0 {
			t.Errorf("checksum headers %v", h)
		}
		// A plain body, not aws-chunked with chunk signatures.
		if !bytes.Equal(put.body, []byte("<p>hi</p>")) || put.header.Get("Content-Encoding") != "" {
			t.Errorf("body = %q, Content-Encoding %q", put.body, put.header.Get("Content-Encoding"))
		}
	})

	t.Run("reads without asking for checksum validation", func(t *testing.T) {
		fake.put("archives/2/2.html", "<p>hello</p>")
		if !exists(t, s, "archives/2/2.html") || exists(t, s, "archives/2/missing.html") {
			t.Error("wrong Exists")
		}
		if got := read(t, s, "archives/2/2.html"); got != "<p>hello</p>" {
			t.Errorf("read = %q", got)
		}
		if got := read(t, s, "archives/2/missing.html"); got != "<missing>" {
			t.Errorf("read missing = %q", got)
		}
		for _, r := range fake.take() {
			if r.header.Get("X-Amz-Checksum-Mode") != "" {
				t.Errorf("%s %s asks for checksum validation", r.method, r.path)
			}
		}
	})

	t.Run("deletes a folder with Content-MD5 instead of a CRC32 checksum", func(t *testing.T) {
		fake.put("archives/3/3.html", "html")
		fake.put("archives/3/3.pdf", "pdf")
		if err := s.RemoveFolder(ctx, "archives/3"); err != nil {
			t.Fatal(err)
		}
		var deletes int
		for _, r := range fake.take() {
			if r.method != http.MethodPost {
				continue
			}
			deletes++
			if got := r.header.Get("Content-Md5"); got != md5Base64(r.body) {
				t.Errorf("Content-MD5 = %q, want %q", got, md5Base64(r.body))
			}
			if h := checksumHeaders(r.header); len(h) != 0 {
				t.Errorf("checksum headers %v", h)
			}
		}
		if deletes != 1 {
			t.Errorf("%d multi-object deletes, want 1", deletes)
		}
		if keys := fake.keys(); len(keys) != 2 { // archives/1/1.html and archives/2/2.html
			t.Errorf("objects left: %v", keys)
		}
	})
}
