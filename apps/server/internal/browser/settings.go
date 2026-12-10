package browser

import (
	"strings"
	"time"
)

// Lifecycle is BROWSER_LIFECYCLE.
type Lifecycle string

const (
	// OnDemand launches the browser when a page is needed and closes it
	// after IdleTimeout without open pages.
	OnDemand Lifecycle = "on-demand"
	// Persistent keeps the browser running between batches.
	Persistent Lifecycle = "persistent"
)

// Settings configure the Manager; LoadSettings reads them from the
// environment.
type Settings struct {
	Lifecycle Lifecycle
	// WSURL (PLAYWRIGHT_WS_URL) is a remote browser to connect to over CDP:
	// its ws:// debugger URL or its http:// endpoint. Empty launches a local
	// browser.
	WSURL string
	// ExecutablePath (PLAYWRIGHT_LAUNCH_OPTIONS_EXECUTABLE_PATH) is the
	// local browser binary; empty looks up the usual Chromium names on PATH.
	ExecutablePath string
	// IgnoreHTTPSErrors (ALLOW_INSECURE_TLS or IGNORE_HTTPS_ERRORS =true)
	// lets pages load over TLS with invalid certificates.
	IgnoreHTTPSErrors bool
	// Proxy (PROXY, PROXY_BYPASS, PROXY_USERNAME, PROXY_PASSWORD) is the
	// proxy pages of a remote browser go through. A local browser goes
	// through the SSRF proxy, which chains to PROXY by itself (see
	// safefetch.Client.Proxy).
	Proxy ProxySettings

	// IdleTimeout is how long an on-demand browser stays up without open
	// pages.
	IdleTimeout time.Duration
	// MaxAge is when a browser is replaced by a fresh one, so leaks in a
	// long-running browser don't pile up.
	MaxAge time.Duration
}

// ProxySettings is Playwright's proxy option.
type ProxySettings struct {
	Server, Bypass, Username, Password string
}

// LoadSettings reads Settings with the defaults: on-demand lifecycle, a
// 60-second idle timeout and a 30-minute maximum age.
func LoadSettings(getenv func(string) string) Settings {
	lifecycle := strings.ToLower(getenv("BROWSER_LIFECYCLE"))
	if lifecycle == "" {
		lifecycle = string(OnDemand)
	}
	s := Settings{
		Lifecycle:         Persistent,
		WSURL:             getenv("PLAYWRIGHT_WS_URL"),
		IgnoreHTTPSErrors: getenv("ALLOW_INSECURE_TLS") == "true" || getenv("IGNORE_HTTPS_ERRORS") == "true",
		IdleTimeout:       60 * time.Second,
		MaxAge:            30 * time.Minute,
	}
	// Anything but "on-demand" is persistent.
	if lifecycle == string(OnDemand) {
		s.Lifecycle = OnDemand
	}
	if s.WSURL == "" {
		s.ExecutablePath = getenv("PLAYWRIGHT_LAUNCH_OPTIONS_EXECUTABLE_PATH")
	}
	if server := getenv("PROXY"); server != "" {
		s.Proxy = ProxySettings{
			Server:   server,
			Bypass:   getenv("PROXY_BYPASS"),
			Username: getenv("PROXY_USERNAME"),
			Password: getenv("PROXY_PASSWORD"),
		}
	}
	return s
}
