package adblock

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

const listsBase = "https://raw.githubusercontent.com/ghostery/adblocker/master/packages/adblocker/assets/"

// Lists are the ad lists of Ghostery's adblocker (its adsLists), the ones
// Linkwarden hides ads with.
var Lists = []string{
	listsBase + "easylist/easylist.txt",
	listsBase + "peter-lowe/serverlist.txt",
	listsBase + "ublock-origin/badware.txt",
	listsBase + "ublock-origin/filters-2020.txt",
	listsBase + "ublock-origin/filters-2021.txt",
	listsBase + "ublock-origin/filters-2022.txt",
	listsBase + "ublock-origin/filters-2023.txt",
	listsBase + "ublock-origin/filters-2024.txt",
	listsBase + "ublock-origin/filters.txt",
	listsBase + "ublock-origin/quick-fixes.txt",
	listsBase + "ublock-origin/resource-abuse.txt",
	listsBase + "ublock-origin/unbreak.txt",
}

const (
	// listTimeout bounds downloading all the lists.
	listTimeout = 60 * time.Second
	// retryAfter is how long to wait before downloading the lists again
	// after a failure.
	retryAfter = 10 * time.Minute
	// refreshAfter: the lists change often, so a long-running server
	// downloads them again daily.
	refreshAfter = 24 * time.Hour
	// maxListBytes bounds one list; the largest is a few MB.
	maxListBytes = 32 << 20
)

// Fetcher downloads a URL (safefetch.Client).
type Fetcher interface {
	Get(ctx context.Context, url string) (*http.Response, error)
}

// Loader downloads the lists when they're first needed and keeps an engine
// built from them.
type Loader struct {
	Fetch Fetcher
	URLs  []string
	Now   func() time.Time

	mu       sync.Mutex
	engine   *Engine
	loadedAt time.Time
	failedAt time.Time
	// loading is closed when the download under way ends.
	loading chan struct{}
}

// Engine returns the engine, downloading the lists the first time (waiting
// for that at most until ctx ends). Pages keep using the lists they have
// while newer ones download. It's nil while the lists can't be had, so
// archiving goes on with ads left in; a failed download is tried again
// after retryAfter.
func (l *Loader) Engine(ctx context.Context) *Engine {
	l.mu.Lock()
	now := l.Now()
	canRetry := l.failedAt.IsZero() || now.Sub(l.failedAt) >= retryAfter
	if l.engine != nil {
		if now.Sub(l.loadedAt) >= refreshAfter && canRetry {
			l.startLocked()
		}
		e := l.engine
		l.mu.Unlock()
		return e
	}
	if !canRetry {
		l.mu.Unlock()
		return nil
	}
	done := l.startLocked()
	l.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.engine
}

// Current is the engine as it is, without downloading anything: nil before
// the lists were first downloaded.
func (l *Loader) Current() *Engine {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.engine
}

// startLocked starts a download unless one is under way.
func (l *Loader) startLocked() chan struct{} {
	if l.loading != nil {
		return l.loading
	}
	done := make(chan struct{})
	l.loading = done
	go func() {
		defer close(done)
		e, err := l.load()
		l.mu.Lock()
		defer l.mu.Unlock()
		l.loading = nil
		if err != nil {
			l.failedAt = l.Now()
			slog.Error("could not download the ad filter lists", "error", err)
			return
		}
		l.engine, l.loadedAt = e, l.Now()
	}()
	return done
}

func (l *Loader) load() (*Engine, error) {
	ctx, cancel := context.WithTimeout(context.Background(), listTimeout)
	defer cancel()
	texts := make([]string, len(l.URLs))
	errs := make([]error, len(l.URLs))
	var wg sync.WaitGroup
	for i, u := range l.URLs {
		wg.Go(func() {
			texts[i], errs[i] = l.download(ctx, u)
			if errs[i] != nil {
				// The lists are only used all together.
				cancel()
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return New(texts...), nil
}

// download reads a list. An error page isn't a list, so a status other than
// 200 is a failure.
func (l *Loader) download(ctx context.Context, url string) (string, error) {
	resp, err := l.Fetch.Get(ctx, url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s from %s", resp.Status, url)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxListBytes+1))
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", url, err)
	}
	if len(data) > maxListBytes {
		return "", fmt.Errorf("%s is larger than %d MB", url, maxListBytes>>20)
	}
	return string(data), nil
}
