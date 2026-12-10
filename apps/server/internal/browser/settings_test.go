package browser

import (
	"testing"
	"time"
)

func TestLoadSettings(t *testing.T) {
	defaults := Settings{Lifecycle: OnDemand, IdleTimeout: time.Minute, MaxAge: 30 * time.Minute}
	for name, tc := range map[string]struct {
		env  map[string]string
		want func(*Settings)
	}{
		"defaults": {nil, func(*Settings) {}},
		// The value is lowercased, and anything but "on-demand" is
		// persistent.
		"on-demand any case": {map[string]string{"BROWSER_LIFECYCLE": "On-Demand"}, func(*Settings) {}},
		"persistent":         {map[string]string{"BROWSER_LIFECYCLE": "persistent"}, func(s *Settings) { s.Lifecycle = Persistent }},
		"unknown lifecycle":  {map[string]string{"BROWSER_LIFECYCLE": "always"}, func(s *Settings) { s.Lifecycle = Persistent }},
		"local executable": {map[string]string{"PLAYWRIGHT_LAUNCH_OPTIONS_EXECUTABLE_PATH": "/usr/bin/chromium-headless-shell"},
			func(s *Settings) { s.ExecutablePath = "/usr/bin/chromium-headless-shell" }},
		// The executable is ignored when connecting to a remote browser.
		"remote browser": {map[string]string{"PLAYWRIGHT_WS_URL": "ws://browser:3000", "PLAYWRIGHT_LAUNCH_OPTIONS_EXECUTABLE_PATH": "/x"},
			func(s *Settings) { s.WSURL = "ws://browser:3000" }},
		"insecure TLS":        {map[string]string{"ALLOW_INSECURE_TLS": "true"}, func(s *Settings) { s.IgnoreHTTPSErrors = true }},
		"ignore HTTPS errors": {map[string]string{"IGNORE_HTTPS_ERRORS": "true"}, func(s *Settings) { s.IgnoreHTTPSErrors = true }},
		"proxy": {map[string]string{"PROXY": "http://proxy:3128", "PROXY_BYPASS": "*.lan", "PROXY_USERNAME": "u", "PROXY_PASSWORD": "p"},
			func(s *Settings) { s.Proxy = ProxySettings{"http://proxy:3128", "*.lan", "u", "p"} }},
		// Without PROXY the other proxy variables mean nothing.
		"proxy credentials alone": {map[string]string{"PROXY_USERNAME": "u"}, func(*Settings) {}},
	} {
		want := defaults
		tc.want(&want)
		if got := LoadSettings(func(k string) string { return tc.env[k] }); got != want {
			t.Errorf("%s: got %+v, want %+v", name, got, want)
		}
	}
}
