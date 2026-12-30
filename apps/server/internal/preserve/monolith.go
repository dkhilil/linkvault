package preserve

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	// monolithTempDir, under the system's temporary directory, holds a
	// directory per monolith run for its temporary files.
	monolithTempDir = "linkvault-monolith"
	// staleRunAge is when a run directory left by a killed run is removed.
	staleRunAge = time.Hour
	// monolithWaitDelay bounds the wait for monolith's output once it is
	// killed, should a child of it hold the pipes open.
	monolithWaitDelay = 5 * time.Second
)

// saveMonolith is handleMonolith: the page's HTML, stripped of references
// to internal addresses, made a single file by monolith, which fetches the
// resources through the SSRF-checking proxy, then slimmed (SlimPage).
// monolith is killed when ctx ends.
func (w *Worker) saveMonolith(ctx context.Context, l *link, content string) error {
	page := w.sanitizeForMonolith(ctx, content, l.URL)

	env := os.Environ()
	if !w.Fetch.AllowPrivateNetworkAccess {
		proxy, err := w.ProxyURL(ctx)
		if err != nil {
			return err
		}
		for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
			env = append(env, name+"="+proxy)
		}
		env = append(env, "NO_PROXY=", "no_proxy=")
	}
	removeStaleRunDirs()
	if dir, ok := createRunDir(); ok {
		defer os.RemoveAll(dir)
		env = append(env, "TMPDIR="+dir)
	}

	args := append([]string{"-", "-I", "-b", l.URL}, w.Settings.MonolithOptions...)
	cmd := exec.CommandContext(ctx, "monolith", append(args, "-o", "-")...)
	// exec keeps the last of duplicate variables, so these win.
	cmd.Env = env
	cmd.Stdin = strings.NewReader(page)
	cmd.Stderr = os.Stderr
	out := &cappedBuffer{max: 1024 * 1024 * w.Settings.MonolithMaxMB}
	cmd.Stdout = out
	cmd.WaitDelay = monolithWaitDelay
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("monolith: %w", err)
	}
	switch {
	case out.over:
		return errors.New("monolith's output exceeded the buffer limit")
	case len(out.data) == 0:
		return errors.New("monolith produced an empty file")
	}
	return w.store(ctx, l.ID, "monolith", fmt.Sprintf("archives/%d/%d.html", l.CollectionID, l.ID), SlimPage(out.data))
}

// cappedBuffer keeps what is written up to max bytes (NaN: no limit) and
// then only notes that there was more, so the writer isn't blocked.
type cappedBuffer struct {
	max  float64
	data []byte
	over bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if !b.over {
		if float64(len(b.data)+len(p)) > b.max {
			b.over = true
			b.data = nil
		} else {
			b.data = append(b.data, p...)
		}
	}
	return len(p), nil
}

// createRunDir makes a directory for one run's temporary files; ok is false
// when the temporary directory is read-only or full, and monolith uses its
// default.
func createRunDir() (string, bool) {
	root := filepath.Join(os.TempDir(), monolithTempDir)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", false
	}
	dir, err := os.MkdirTemp(root, "run-")
	return dir, err == nil
}

// removeStaleRunDirs removes the run directories of runs that were killed
// before they could clean up.
func removeStaleRunDirs() {
	root := filepath.Join(os.TempDir(), monolithTempDir)
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-staleRunAge)
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && info.ModTime().Before(cutoff) {
			os.RemoveAll(filepath.Join(root, entry.Name()))
		}
	}
}
