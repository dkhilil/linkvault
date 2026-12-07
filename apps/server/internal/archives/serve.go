package archives

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/httpx"
	"github.com/hankeybannister/linkvault/apps/server/internal/js"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
)

// contentType is the Content-Type readFile (packages/filesystem) gave a
// file, by the end of its path.
func contentType(path string) string {
	switch {
	case strings.HasSuffix(path, ".pdf"):
		return "application/pdf"
	case strings.HasSuffix(path, ".png"):
		return "image/png"
	case strings.HasSuffix(path, "_readability.json"):
		return "application/json"
	case strings.HasSuffix(path, ".html"):
		return "text/html"
	}
	return "image/jpeg"
}

// fileNotFound is the text readFile answered for a missing file.
const fileNotFound = "File not found."

// readFile opens a stored file like readFile: the file, its Content-Type
// and status 200, or no file, text/plain and the status of a missing one.
func (h *Handler) readFile(ctx context.Context, path string) (io.ReadCloser, string, int, error) {
	body, err := h.Storage.Read(ctx, path)
	if errors.Is(err, storage.ErrNotExist) {
		return nil, "text/plain", storage.NotFoundStatus(h.Storage), nil
	}
	if err != nil {
		return nil, "", 0, err
	}
	return body, contentType(path), http.StatusOK, nil
}

// send streams a file with the headers already set, adding its length.
func send(w http.ResponseWriter, status int, body io.ReadCloser) {
	defer body.Close()
	if size, ok := storage.Size(body); ok {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	w.WriteHeader(status)
	if _, err := io.Copy(w, body); err != nil {
		slog.Warn("could not send a file", "error", err)
	}
}

// sendText is res.send(text) of a Next.js route: the Content-Type set
// before, none when contentType is empty.
func sendText(w http.ResponseWriter, status int, contentType, text string) {
	if contentType == "" {
		// Kept from net/http, which would otherwise sniff one.
		w.Header()["Content-Type"] = nil
	} else {
		w.Header().Set("Content-Type", contentType)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(text)))
	w.WriteHeader(status)
	io.WriteString(w, text)
}

// userID is verifyToken's user, 0 when the request has no valid token.
func (h *Handler) userID(r *http.Request) (int, error) {
	token, _, err := h.Tokens.Verify(r)
	if err != nil || token == nil {
		return 0, err
	}
	return token.UserID(), nil
}

// get serves a format of a link, or its preview, to whoever may see the
// link. With a user content domain, monolith pages (user-controlled HTML)
// are only served there, except to API clients sending a bearer token.
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	linkID := js.Number(r.PathValue("linkId"))
	format := api.QueryNumber(r, "format")
	isPreview := queryBool(r, "preview")
	bearer := strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Authorization"))), "bearer ")

	if format == formatMonolith && h.Config.Public.UserContentDomain != "" && !bearer {
		httpx.Response(w, http.StatusForbidden, "Monolith archive access must use the user content domain when it is configured.")
		return
	}

	ctx := r.Context()
	userID, err := h.userID(r)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	a, message, err := resolveAccessibleArchive(ctx, h.Pool, linkID, format, isPreview, userID)
	if isIntRange(err) {
		httpx.Response(w, http.StatusBadRequest, err.Error())
		return
	} else if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if message != "" {
		httpx.Response(w, http.StatusUnauthorized, message)
		return
	}

	body, contentType, status, err := h.readFile(ctx, a.FilePath)
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	header := w.Header()
	header.Set("Content-Type", contentType)
	header.Set("Cache-Control", "private, max-age=31536000, immutable")
	header.Set("X-Content-Type-Options", "nosniff")
	if strings.HasPrefix(contentType, "text/html") {
		header.Set("Content-Security-Policy", "sandbox")
	}
	if body == nil {
		sendText(w, status, contentType, fileNotFound)
		return
	}
	send(w, status, body)
}

// avatar serves a user's profile photo to anyone; the answers are plain
// text, as in the Next.js route.
func (h *Handler) avatar(w http.ResponseWriter, r *http.Request) {
	id := js.Number(r.PathValue("id"))
	if id == 0 || math.IsNaN(id) {
		sendText(w, http.StatusUnauthorized, "text/plain", "Invalid parameters.")
		return
	}
	ctx := r.Context()
	userID, err := prismaID(id)
	if err != nil {
		// The query threw and Next.js answered its bare 500.
		slog.Error("request failed", "path", r.URL.Path, "error", err)
		sendText(w, http.StatusInternalServerError, "", "Internal Server Error")
		return
	}
	var exists bool
	if err := h.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM "User" WHERE id = $1)`, userID).Scan(&exists); err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if !exists {
		sendText(w, http.StatusBadRequest, "text/plain", "File inaccessible.")
		return
	}

	body, contentType, status, err := h.readFile(ctx, "uploads/avatar/"+jsString(id)+".jpg")
	if err != nil {
		httpx.ServerError(w, r, err)
		return
	}
	if body == nil {
		sendText(w, status, contentType, fileNotFound)
		return
	}
	w.Header().Set("Content-Type", contentType)
	send(w, status, body)
}
