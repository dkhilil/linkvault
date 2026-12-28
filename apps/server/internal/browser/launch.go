package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"

	"github.com/coder/websocket"
)

// executableNames are looked up on PATH, in this order, when
// PLAYWRIGHT_LAUNCH_OPTIONS_EXECUTABLE_PATH is unset: the headless shells
// first (Debian's package, Playwright's build, Chrome for Testing's), then
// full browsers, which run headless with --headless.
var executableNames = []string{"chromium-headless-shell", "headless_shell", "chrome-headless-shell", "chromium", "google-chrome"}

func findExecutable(path string) (string, error) {
	if path != "" {
		return path, nil
	}
	for _, name := range executableNames {
		if found, err := exec.LookPath(name); err == nil {
			return found, nil
		}
	}
	return "", fmt.Errorf("browser: none of %s found on PATH; set PLAYWRIGHT_LAUNCH_OPTIONS_EXECUTABLE_PATH", strings.Join(executableNames, ", "))
}

// siteIsolationFeatures put frames from other sites in their own processes,
// out of reach of their page's session. Cookie banners are often in a
// consent tool's frame, so they're off: each page is a throwaway context
// with no signed-in sites, which site isolation exists to protect.
var siteIsolationFeatures = []string{"IsolateOrigins", "site-per-process"}

// disabledFeatures are Playwright's (chromiumSwitches.ts), which keep
// headless pages deterministic and stop background downloads, and
// siteIsolationFeatures.
var disabledFeatures = append([]string{
	"AcceptCHFrame",
	"AvoidUnnecessaryBeforeUnloadCheckSync",
	"DestroyProfileOnBrowserClose",
	"DialMediaRouteProvider",
	"GlobalMediaControls",
	// Would retry http:// navigations as https:// first.
	"HttpsUpgrades",
	"LensOverlay",
	"MediaRouter",
	"PaintHolding",
	"ThirdPartyStoragePartitioning",
	"Translate",
	"AutoDeElevate",
	"RenderDocument",
	"OptimizationHints",
}, siteIsolationFeatures...)

// launchArgs are the Chromium switches of Playwright's chromium.launch()
// with its defaults (headless, chromiumSandbox: false), plus the ones that
// keep every connection on the SSRF proxy.
func launchArgs(proxyURL, userDataDir string) []string {
	return []string{
		// Playwright's chromiumSwitches.
		"--disable-field-trial-config",
		"--disable-background-networking",
		"--disable-background-timer-throttling",
		"--disable-backgrounding-occluded-windows",
		"--disable-back-forward-cache",
		"--disable-breakpad",
		"--disable-client-side-phishing-detection",
		"--disable-component-extensions-with-background-pages",
		"--disable-component-update",
		"--no-default-browser-check",
		"--disable-default-apps",
		// /dev/shm is 64 MB in a default container; Chromium would crash
		// on big pages.
		"--disable-dev-shm-usage",
		"--disable-extensions",
		"--disable-features=" + strings.Join(disabledFeatures, ","),
		"--enable-features=CDPScreenshotNewSurface",
		"--allow-pre-commit-input",
		"--disable-hang-monitor",
		"--disable-ipc-flooding-protection",
		"--disable-popup-blocking",
		"--disable-prompt-on-repost",
		"--disable-renderer-backgrounding",
		"--force-color-profile=srgb",
		"--metrics-recording-only",
		"--no-first-run",
		"--password-store=basic",
		"--use-mock-keychain",
		"--no-service-autorun",
		"--export-tagged-pdf",
		"--disable-search-engine-choice-screen",
		"--unsafely-disable-devtools-self-xss-warnings",
		"--enable-automation",
		"--disable-infobars",
		"--disable-sync",
		// Playwright's headless switches.
		"--headless",
		"--hide-scrollbars",
		"--mute-audio",
		"--blink-settings=primaryHoverType=2,availableHoverTypes=2,primaryPointerType=4,availablePointerTypes=4",
		// The worker runs as root in its container, where Chromium's
		// sandbox can't start; Playwright passes this by default.
		"--no-sandbox",
		"--user-data-dir=" + userDataDir,
		"--remote-debugging-pipe",
		"--no-startup-window",

		// SSRF containment. Each page's browser context names the proxy
		// too; setting it browser-wide also covers whatever runs outside
		// those contexts. "<-loopback>" removes Chromium's implicit bypass
		// for localhost and loopback IPs, which would otherwise be fetched
		// directly.
		"--proxy-server=" + proxyURL,
		"--proxy-bypass-list=<-loopback>",
		// WebRTC may only use UDP through a proxy, which an HTTP proxy
		// can't carry, so no peer or STUN/TURN packet leaves directly.
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--enforce-webrtc-ip-permission-check",
		// QUIC is UDP and never goes through an HTTP proxy.
		"--disable-quic",
		// Chromium resolves nothing itself: proxied requests carry the host
		// name to the proxy, so a failed lookup only stops traffic that tried
		// to go around it (DNS prefetch and preconnect included).
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
		"--dns-prefetch-disable",
		// Network error logging and domain reliability reports would be
		// uploaded by the browser on its own.
		"--disable-domain-reliability",

		// Frames from other sites stay in their page's process, where the
		// page's session reaches them (see siteIsolationFeatures).
		"--disable-site-isolation-trials",
	}
}

// launchLocal starts the browser with a DevTools pipe and a fresh profile.
func launchLocal(ctx context.Context, executable, proxyURL string) (*process, *conn, error) {
	dir, err := os.MkdirTemp("", "linkvault-chromium-")
	if err != nil {
		return nil, nil, fmt.Errorf("browser: %w", err)
	}
	// fd 3 is what the browser reads, fd 4 what it writes.
	childIn, ourOut, err := os.Pipe()
	if err != nil {
		os.RemoveAll(dir)
		return nil, nil, fmt.Errorf("browser: %w", err)
	}
	ourIn, childOut, err := os.Pipe()
	if err != nil {
		childIn.Close()
		ourOut.Close()
		os.RemoveAll(dir)
		return nil, nil, fmt.Errorf("browser: %w", err)
	}

	// Not CommandContext: the browser outlives the NewPage call that
	// launched it.
	cmd := exec.Command(executable, launchArgs(proxyURL, dir)...)
	cmd.ExtraFiles = []*os.File{childIn, childOut}
	stderr := &tailBuffer{max: 16 << 10}
	cmd.Stderr = stderr
	setProcAttr(cmd)
	err = cmd.Start()
	childIn.Close()
	childOut.Close()
	if err != nil {
		ourOut.Close()
		ourIn.Close()
		os.RemoveAll(dir)
		return nil, nil, fmt.Errorf("browser: launching %s: %w", executable, err)
	}

	p := &process{cmd: cmd, dir: dir, stderr: stderr, exited: make(chan struct{})}
	c := newConn(newPipeTransport(ourOut, ourIn))
	go func() {
		cmd.Wait()
		close(p.exited)
		// A child process may still hold the pipe; the browser is gone
		// either way.
		c.t.close()
	}()
	return p, c, nil
}

// process is a launched local browser.
type process struct {
	cmd    *exec.Cmd
	dir    string
	stderr *tailBuffer
	exited chan struct{}
}

// kill stops the browser and its helpers (renderers, GPU, zygote), waits
// for it and removes its profile.
func (p *process) kill() {
	killProcessGroup(p.cmd.Process)
	<-p.exited
	killProcessGroup(p.cmd.Process)
	os.RemoveAll(p.dir)
}

// dialRemote connects to PLAYWRIGHT_WS_URL. Like Playwright's
// connectOverCDP it takes the browser's ws:// debugger URL or its http://
// endpoint, whose /json/version names the debugger URL.
func dialRemote(ctx context.Context, rawURL string) (*conn, error) {
	wsURL := rawURL
	if u, err := url.Parse(rawURL); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		u.Path = strings.TrimSuffix(u.Path, "/") + "/json/version/"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, fmt.Errorf("browser: %w", err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("browser: reading the remote browser's endpoint: %w", err)
		}
		defer resp.Body.Close()
		var version struct {
			WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&version); err != nil || version.WebSocketDebuggerURL == "" {
			return nil, fmt.Errorf("browser: %s did not name a webSocketDebuggerUrl (status %s)", redactURL(rawURL), resp.Status)
		}
		wsURL = version.WebSocketDebuggerURL
	}
	// No Origin header: Chromium refuses DevTools connections from origins
	// not allowed by --remote-allow-origins.
	ws, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("browser: connecting to %s: %w", redactURL(rawURL), err)
	}
	// Screenshots and PDFs come back in one message.
	ws.SetReadLimit(-1)
	return newConn(wsTransport{ws}), nil
}

// redactURL drops credentials and query (browser services take tokens
// there) from a URL for logs and errors.
func redactURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "(invalid URL)"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// tailBuffer keeps the last max bytes written, for launch errors.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if over := len(t.b) - t.max; over > 0 {
		t.b = append(t.b[:0], t.b[over:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.b))
}

// launchError adds what the browser printed to a failed launch.
func launchError(err error, p *process) error {
	if p == nil {
		return err
	}
	if out := p.stderr.String(); out != "" {
		return fmt.Errorf("%w; browser output: %s", err, out)
	}
	return err
}

var errClosed = errors.New("browser: manager closed")
