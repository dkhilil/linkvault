package preserve

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
)

// fakeMonolith puts a monolith on PATH that records its arguments,
// environment and input in a folder, and prints a page (or fails, with
// FAKE_MONOLITH_FAIL set).
func fakeMonolith(t *testing.T) (record string) {
	t.Helper()
	bin, record := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
printf '%s\n' "$@" > "$FAKE_MONOLITH_RECORD/args"
env > "$FAKE_MONOLITH_RECORD/env"
cat > "$FAKE_MONOLITH_RECORD/stdin"
[ -n "$FAKE_MONOLITH_FAIL" ] && exit 3
printf '<html><body>archived</body></html>'
`
	if err := os.WriteFile(filepath.Join(bin, "monolith"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_MONOLITH_RECORD", record)
	// The worker's temporary folders go here.
	t.Setenv("TMPDIR", t.TempDir())
	return record
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

const monolithPage = `<html><head></head><body><p>Story</p><img src="http://10.0.0.1/secret.png"><img src="https://cdn.example.com/ok.png"></body></html>`

func TestMonolith(t *testing.T) {
	record := fakeMonolith(t)
	runs := filepath.Join(os.TempDir(), monolithTempDir)
	stale := filepath.Join(runs, "run-old")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	os.Chtimes(stale, old, old)

	f := newFixture(t, monolithPage)
	// The server may not fetch internal addresses, so monolith goes through
	// the proxy.
	f.w.Fetch = &safefetch.Client{Resolver: &resolver{}}
	proxy := "http://127.0.0.1:4567"
	f.w.ProxyURL = func(context.Context) (string, error) { return proxy, nil }
	pageURL := "https://news.example.com/story"
	l := f.link(linkOptions{url: pageURL, preview: &unavailable, archive: archiveSettings{Monolith: true}})

	if err := f.w.archive(t.Context(), l); err != nil {
		t.Fatal(err)
	}

	if args, want := readLines(t, filepath.Join(record, "args")), []string{"-", "-I", "-b", pageURL, "-j", "-F", "-q", "-o", "-"}; !slices.Equal(args, want) {
		t.Errorf("args %q, want %q", args, want)
	}
	env := readLines(t, filepath.Join(record, "env"))
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		if !slices.Contains(env, name+"="+proxy) {
			t.Errorf("no %s=%s in %q", name, proxy, env)
		}
	}
	if !slices.Contains(env, "NO_PROXY=") || !slices.Contains(env, "no_proxy=") {
		t.Errorf("NO_PROXY not cleared: %q", env)
	}
	var tmpdir string
	for _, v := range env {
		if dir, ok := strings.CutPrefix(v, "TMPDIR="); ok {
			tmpdir = dir
		}
	}
	if filepath.Dir(tmpdir) != runs {
		t.Errorf("TMPDIR %q", tmpdir)
	}
	// Its own run folder and the stale one are gone, nothing else.
	if entries, err := os.ReadDir(runs); err != nil || len(entries) != 0 {
		t.Errorf("left in %s: %v %v", runs, entries, err)
	}

	stdin, err := os.ReadFile(filepath.Join(record, "stdin"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(stdin), "<p>Story</p>") || !strings.Contains(string(stdin), "https://cdn.example.com/ok.png") || strings.Contains(string(stdin), "10.0.0.1") {
		t.Errorf("monolith was given %s", stdin)
	}

	path := fmt.Sprintf("archives/%d/%d.html", l.CollectionID, l.ID)
	if s := f.saved(l.ID); str(s.Monolith) != path || string(f.file(path)) != "<html><body>archived</body></html>" {
		t.Errorf("monolith %q", str(s.Monolith))
	}
}

// monolith failing doesn't fail the link: the format is unavailable.
func TestMonolithFails(t *testing.T) {
	fakeMonolith(t)
	t.Setenv("FAKE_MONOLITH_FAIL", "1")
	f := newFixture(t, monolithPage)
	l := f.link(linkOptions{preview: &unavailable, archive: archiveSettings{Monolith: true}})

	if err := f.w.archive(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	if s := f.saved(l.ID); str(s.Monolith) != unavailable || s.LastPreserved == nil {
		t.Errorf("monolith %q, last preserved %v", str(s.Monolith), s.LastPreserved)
	}
}

// With ALLOW_PRIVATE_NETWORK_ACCESS, monolith connects directly.
func TestMonolithPrivateNetworkAccess(t *testing.T) {
	record := fakeMonolith(t)
	f := newFixture(t, monolithPage)
	f.w.ProxyURL = func(context.Context) (string, error) {
		t.Error("asked for the proxy")
		return "", nil
	}
	l := f.link(linkOptions{preview: &unavailable, archive: archiveSettings{Monolith: true}})

	if err := f.w.archive(t.Context(), l); err != nil {
		t.Fatal(err)
	}
	stdin, err := os.ReadFile(filepath.Join(record, "stdin"))
	if err != nil {
		t.Fatal(err)
	}
	// The sanitizer allows every address then.
	if !strings.Contains(string(stdin), "10.0.0.1") || str(f.saved(l.ID).Monolith) == unavailable {
		t.Errorf("monolith given %s", stdin)
	}
}

func TestCappedBuffer(t *testing.T) {
	b := &cappedBuffer{max: 5}
	for _, chunk := range []string{"abc", "de", "f", "gh"} {
		if n, err := b.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatal(n, err)
		}
	}
	if !b.over || b.data != nil {
		t.Errorf("over %v, data %q", b.over, b.data)
	}
}
