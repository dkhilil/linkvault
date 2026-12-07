package archives

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
)

type env struct {
	*apitest.Env
	h   *Handler
	dir string // the storage folder
}

func newEnv(t *testing.T) env {
	t.Helper()
	e := apitest.New(t)
	h := &Handler{Deps: e.Deps, Fetch: &safefetch.Client{}, Settings: Settings{MaxFileMB: 10, MaxLinksPerUser: 30000, PreviewMaxMB: 10}}
	h.Register(e.Mux)
	return env{e, h, e.Deps.Config.Storage.Dir}
}

func (e env) id(sql string, args ...any) int {
	e.T.Helper()
	var id int
	if err := e.Deps.Pool.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		e.T.Fatal(err)
	}
	return id
}

func (e env) collection(ownerID int, public bool) int {
	return e.id(`INSERT INTO "Collection" (name, "ownerId", "createdById", "isPublic", "updatedAt") VALUES ('c', $1, $1, $2, now()) RETURNING id`, ownerID, public)
}

func (e env) share(userID, collectionID int, create, update bool) {
	e.Exec(`INSERT INTO "UsersAndCollections" ("userId", "collectionId", "canCreate", "canUpdate", "canDelete", "updatedAt")
		VALUES ($1, $2, $3, $4, false, now())`, userID, collectionID, create, update)
}

// link adds a link created by createdBy.
func (e env) link(collectionID, createdBy int) int {
	return e.id(`INSERT INTO "Link" (name, url, "collectionId", "createdById", "collectionOrder", "updatedAt")
		VALUES ('l', 'https://example.com', $1, $2, 1, now()) RETURNING id`, collectionID, createdBy)
}

// put writes a file into the storage folder.
func (e env) put(path string, data []byte) {
	e.T.Helper()
	full := filepath.Join(e.dir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		e.T.Fatal(err)
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		e.T.Fatal(err)
	}
}

// stored reads a file of the storage folder, nil when missing.
func (e env) stored(path string) []byte {
	data, err := os.ReadFile(filepath.Join(e.dir, path))
	if err != nil {
		return nil
	}
	return data
}

func column[T any](e env, linkID int, name string) T {
	e.T.Helper()
	var v T
	if err := e.Deps.Pool.QueryRow(context.Background(), `SELECT `+name+` FROM "Link" WHERE id = $1`, linkID).Scan(&v); err != nil {
		e.T.Fatal(err)
	}
	return v
}

// part is a part of a multipart body; no contentType makes it a field.
type part struct {
	name, filename, contentType string
	data                        []byte
	header                      map[string]string
}

func file(contentType string, data []byte) part {
	return part{name: "file", filename: "upload", contentType: contentType, data: data}
}

// multipartBody encodes parts like a browser's FormData.
func multipartBody(t testing.TB, parts ...part) ([]byte, http.Header) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for _, p := range parts {
		h := textproto.MIMEHeader{}
		disposition := `form-data; name="` + p.name + `"`
		if p.filename != "" {
			disposition += `; filename="` + p.filename + `"`
		}
		h.Set("Content-Disposition", disposition)
		if p.contentType != "" {
			h.Set("Content-Type", p.contentType)
		}
		for k, v := range p.header {
			h.Set(k, v)
		}
		pw, err := w.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		pw.Write(p.data)
	}
	w.Close()
	return b.Bytes(), http.Header{"Content-Type": {w.FormDataContentType()}}
}

// upload posts parts to path with a bearer token.
func (e env) upload(path, token string, parts ...part) *apitest.Response {
	e.T.Helper()
	body, header := multipartBody(e.T, parts...)
	return e.Request("POST", path, body, token, header)
}

var pdf = []byte("%PDF-1.4\nuploaded\n%%EOF\n")

// pngImage is a w×h PNG.
func pngImage(w, h int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	img.SetNRGBA(0, 0, color.NRGBA{R: 255, A: 255})
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

func obj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func num(v any) int {
	f, _ := v.(float64)
	return int(f)
}
