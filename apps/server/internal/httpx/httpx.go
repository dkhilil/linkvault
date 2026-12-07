// Package httpx holds the request and response helpers shared by handlers.
package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
)

// MaxBodyBytes caps the bodies of the JSON and form requests handled here.
const MaxBodyBytes = 1 << 20

// WriteJSON writes v as JSON. Like JSON.stringify, <, > and & are left as is.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		slog.Error("could not encode response", "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	w.Write(bytes.TrimSuffix(body.Bytes(), []byte("\n")))
}

// Response writes the API's usual {"response": ...} body.
func Response(w http.ResponseWriter, status int, response any) {
	WriteJSON(w, status, map[string]any{"response": response})
}

// ServerError logs err and answers 500.
func ServerError(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	Response(w, http.StatusInternalServerError, "Internal Server Error")
}

var ErrInvalidJSON = errors.New("invalid JSON")

// ReadBody reads the body with Body and, when that fails, answers the way the
// API does and reports false. Next.js answered an over-limit body with 413
// "Body exceeded 1mb limit"; clients key off that status.
func ReadBody(w http.ResponseWriter, r *http.Request) (any, bool) {
	body, err := Body(w, r)
	var tooLarge *http.MaxBytesError
	switch {
	case err == nil:
		return body, true
	case errors.Is(err, ErrInvalidJSON):
		Response(w, http.StatusBadRequest, "Invalid JSON")
	case errors.As(err, &tooLarge):
		Response(w, http.StatusRequestEntityTooLarge, "Body exceeded 1mb limit")
	default:
		Response(w, http.StatusBadRequest, err.Error())
	}
	return nil, false
}

// Body reads a JSON or form body the way Next.js API routes see it: JSON and
// forms become objects (form values are strings), anything else is the raw
// text. JSON null is nil.
func Body(w http.ResponseWriter, r *http.Request) (any, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBodyBytes))
	if err != nil {
		return nil, err
	}

	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch {
	case mediaType == "application/json" && len(raw) == 0:
		// Next.js reads an empty JSON body as {}.
		return map[string]any{}, nil
	case mediaType == "application/json":
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var v any
		if dec.Decode(&v) != nil || dec.More() {
			return nil, ErrInvalidJSON
		}
		return v, nil
	case mediaType == "application/x-www-form-urlencoded":
		values, err := url.ParseQuery(string(raw))
		if err != nil {
			return nil, fmt.Errorf("invalid form: %w", err)
		}
		form := make(map[string]any, len(values))
		for k, v := range values {
			form[k] = v[len(v)-1]
		}
		return form, nil
	}
	return string(raw), nil
}
