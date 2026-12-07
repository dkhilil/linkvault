// Package spa serves the web UI, the Vite build of apps/ui: a single-page app
// whose client-side routes all load index.html. It answers like the Next.js
// server that served it before (its config and static file handling), so
// links, bookmarks and caches keep working:
//   - a path with a trailing slash is redirected (308) to the path without it;
//   - /api/... that no handler took is 404;
//   - /assets/... are Vite's fingerprinted files, cached for a year, 404 when missing;
//   - any other path is the file of that name in the build (favicon,
//     manifest, icons, index.html itself), or else index.html, revalidated on
//     every load so a new release is picked up.
//
// The build is read from a directory on each request rather than embedded:
// it lives outside the Go module, is built by Node in a separate Docker stage,
// and in development the server runs before (or without) a UI build.
package spa

import (
	"fmt"
	"net/http"
	"os"
	"path"
	"strings"

	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
)

const (
	cacheImmutable = "public, max-age=31536000, immutable"
	// Next.js's header for files in public/: cache, but revalidate every time.
	cacheRevalidate = "public, max-age=0"
)

// Content types Go's table lacks or names differently from Next.js; the rest
// come from mime.TypeByExtension.
var contentTypes = map[string]string{
	".webmanifest": "application/manifest+json",
	".ico":         "image/x-icon",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
}

// Handler serves the build in Dir.
type Handler struct {
	Dir string
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if p != "/" && strings.HasSuffix(p, "/") {
		// Trimming the leading slashes as well keeps "//host/" from becoming
		// a redirect to another site.
		target := "/" + strings.Trim(r.URL.EscapedPath(), "/")
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusPermanentRedirect)
		return
	}
	if strings.HasPrefix(p, "/api/") {
		httpx.Response(w, http.StatusNotFound, "Not Found")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	name := strings.TrimPrefix(path.Clean(p), "/")
	if strings.HasPrefix(name, "assets/") {
		if !h.serveFile(w, r, name, cacheImmutable) {
			http.NotFound(w, r)
		}
		return
	}
	cache := cacheRevalidate
	if name == "index.html" {
		cache = "no-cache"
	}
	if name != "" && h.serveFile(w, r, name, cache) {
		return
	}
	if !h.serveFile(w, r, "index.html", cacheRevalidate) {
		http.NotFound(w, r)
	}
}

// serveFile answers with the regular file name (slash-separated, relative to
// Dir) and reports whether there was one. os.OpenInRoot refuses names, and
// symlinks, that lead out of Dir; they are answered as missing.
func (h *Handler) serveFile(w http.ResponseWriter, r *http.Request, name, cache string) bool {
	f, err := os.OpenInRoot(h.Dir, name)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}

	header := w.Header()
	header.Set("Cache-Control", cache)
	// Next.js's weak ETag (size and modification time), so caches that
	// stored one revalidate with a 304.
	header.Set("ETag", fmt.Sprintf(`W/"%x-%x"`, info.Size(), info.ModTime().UnixMilli()))
	if t, ok := contentTypes[path.Ext(name)]; ok {
		header.Set("Content-Type", t)
	}
	http.ServeContent(w, r, name, info.ModTime(), f)
	return true
}
