package migration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"

	"github.com/dkhilil/linkvault/apps/server/internal/api"
)

// What internal/backup needs: the backup file of the export route, and the
// Linkwarden importer telling which rows a backup file became.

// ExportJSON is the backup file GET /api/v1/migration answers for userID,
// byte for byte.
func ExportJSON(ctx context.Context, q api.Querier, userID int) ([]byte, error) {
	data, err := exportData(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(data); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// ImportedIDs maps the ids of a backup file's collections and links to the
// rows importing it created. Links the importer skipped aren't in Links.
type ImportedIDs struct {
	Collections map[int]int
	Links       map[int]int
}

func newImportedIDs() *ImportedIDs {
	return &ImportedIDs{Collections: map[int]int{}, Links: map[int]int{}}
}

func (ids *ImportedIDs) collection(row any, id int) { record(ids.Collections, row, id) }

func (ids *ImportedIDs) link(row any, id int) { record(ids.Links, row, id) }

func record(m map[int]int, row any, id int) {
	old, _ := get(row, "id")
	if n, ok := old.(float64); ok && n == math.Trunc(n) && n > 0 && n <= math.MaxInt32 {
		m[int(n)] = id
	}
}

// ImportBackup imports a backup file for userID exactly as POST
// /api/v1/migration imports one (format 0): new collections and links, tags
// by name, pins by URL, then chats. An import that stops partway keeps what
// it added and returns the importer's message as the error.
func (h *Handler) ImportBackup(ctx context.Context, userID int, file []byte) (*ImportedIDs, error) {
	ids := newImportedIDs()
	res, err := h.importLinkwarden(ctx, userID, decodeUTF8(file), ids)
	if err != nil {
		return ids, err
	}
	if res.status != http.StatusOK {
		return ids, errors.New(res.response)
	}
	return ids, nil
}
