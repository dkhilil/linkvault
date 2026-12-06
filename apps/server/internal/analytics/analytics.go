// Package analytics sends the server-side usage events of LinkVault Cloud to
// PostHog, like posthog-node did in the Next.js app. Self-hosted instances
// don't set POSTHOG_KEY and POSTHOG_HOST, so they never send anything.
package analytics

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Client sends events in the background. A nil *Client sends nothing.
type Client struct {
	key, host string
	http      *http.Client
	now       func() time.Time
	pending   sync.WaitGroup
}

// New returns a client, or nil unless both key and host are set.
func New(key, host string) *Client {
	if key == "" || host == "" {
		return nil
	}
	return &Client{
		key:  key,
		host: strings.TrimSuffix(host, "/"),
		http: &http.Client{Timeout: 10 * time.Second},
		now:  time.Now,
	}
}

// The mobile app's requests carry the native HTTP client's user agent, while
// the browser extension and other integrations send a bearer token.
var mobileAgent = regexp.MustCompile(`(?i)CFNetwork|okhttp`)

// Platform tells where a request came from: mobile, api or web.
func Platform(r *http.Request) string {
	if mobileAgent.MatchString(r.UserAgent()) {
		return "mobile"
	}
	if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return "api" // posthog-node got the same answer from the header
	}
	return "web"
}

// Capture records event for a user who shares usage analytics. Never pass
// anything the user wrote or saved, like URLs, titles or names.
func (c *Client) Capture(r *http.Request, userID int, shareUsageAnalytics bool, event string, properties map[string]any) {
	if c == nil || !shareUsageAnalytics {
		return
	}

	props := map[string]any{
		"platform": Platform(r),
		"$lib":     "linkvault-server",
		// As posthog-node with disableGeoip: PostHog doesn't look up where the server's IP is.
		"$geoip_disable": true,
	}
	for k, v := range properties {
		props[k] = v
	}
	body, err := json.Marshal(map[string]any{
		"api_key": c.key,
		"batch": []map[string]any{{
			"type":        "capture",
			"event":       event,
			"distinct_id": strconv.Itoa(userID),
			"properties":  props,
			"timestamp":   c.now().UTC().Format(time.RFC3339Nano),
		}},
	})
	if err != nil {
		slog.Error("could not encode analytics event", "event", event, "error", err)
		return
	}

	c.pending.Add(1)
	go func() {
		defer c.pending.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.host+"/batch/", bytes.NewReader(body))
		if err != nil {
			slog.Error("could not send analytics event", "event", event, "error", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := c.http.Do(req)
		if err != nil {
			slog.Warn("could not send analytics event", "event", event, "error", err)
			return
		}
		res.Body.Close()
		if res.StatusCode >= 300 {
			slog.Warn("PostHog refused an analytics event", "event", event, "status", res.StatusCode)
		}
	}()
}

// Wait blocks until the events sent so far are delivered or have failed.
func (c *Client) Wait() {
	if c != nil {
		c.pending.Wait()
	}
}
