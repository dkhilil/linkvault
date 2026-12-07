package archives

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
	"github.com/hankeybannister/linkvault/apps/server/internal/searchindex"
)

const tooLarge = "Sorry, we couldn't process your file. Please ensure it doesn't exceed 10MB."

// An uploaded file becomes a link in the user's Unorganized collection.
func TestUploadLink(t *testing.T) {
	e := newEnv(t)
	u := e.User("uploader")
	html := []byte("<html><head><title>Uploaded page</title></head></html>")

	res := e.upload("/api/v1/archives?format=2", u.Token, file("application/pdf", pdf))
	if res.Code != 200 {
		t.Fatalf("pdf: %d %s", res.Code, res.Body)
	}
	link := obj(res.Response())
	id, collection := num(link["id"]), num(link["collectionId"])
	path := fmt.Sprintf("archives/%d/%d.pdf", collection, id)
	_, hasTags := link["tags"]
	_, hasCollection := link["collection"]
	if link["pdf"] != path || link["preview"] != "unavailable" || link["image"] != nil || link["monolith"] != nil || link["clientSide"] != true ||
		link["name"] != "" || link["url"] != nil || link["lastPreserved"] != nil || link["indexVersion"] != nil || link["type"] != "url" ||
		link["collectionOrder"] != float64(65536) || num(link["createdById"]) != u.ID || hasTags || hasCollection {
		t.Errorf("pdf link %v", link)
	}
	if _, ok := link["textContent"]; !ok {
		t.Error("no textContent")
	}
	if got := e.stored(path); string(got) != string(pdf) {
		t.Errorf("stored %q", got)
	}
	var name string
	var parent *int
	if err := e.Deps.Pool.QueryRow(t.Context(), `SELECT name, "parentId" FROM "Collection" WHERE id = $1 AND "ownerId" = $2`, collection, u.ID).Scan(&name, &parent); err != nil || name != "Unorganized" || parent != nil {
		t.Errorf("collection %q %v %v", name, parent, err)
	}
	// Searchable at once; the response is the link as updated.
	if v := column[*int](e, id, `"indexVersion"`); v == nil || *v != searchindex.Version {
		t.Errorf("indexVersion %v", v)
	}

	// An image gets a preview; a page is named after its title.
	res = e.upload("/api/v1/archives?format=0", u.Token, file("image/png", pngImage(20, 10)))
	link = obj(res.Response())
	id = num(link["id"])
	if res.Code != 200 || link["image"] != fmt.Sprintf("archives/%d/%d.png", collection, id) || link["preview"] != fmt.Sprintf("archives/preview/%d/%d.jpeg", collection, id) ||
		link["pdf"] != nil || link["collectionOrder"] != float64(2*65536) {
		t.Errorf("png: %d %v", res.Code, link)
	}
	if e.stored(fmt.Sprintf("archives/preview/%d/%d.jpeg", collection, id)) == nil || len(e.stored(fmt.Sprintf("archives/%d/%d.png", collection, id))) == 0 {
		t.Error("png files missing")
	}

	// Not fetched (a private address), named from the uploaded page.
	res = e.upload("/api/v1/archives?format=4", u.Token, file("text/html", html), part{name: "url", data: []byte("http://127.0.0.1/page")})
	link = obj(res.Response())
	id = num(link["id"])
	if res.Code != 200 || link["name"] != "Uploaded page" || link["url"] != "http://127.0.0.1/page" || link["monolith"] != fmt.Sprintf("archives/%d/%d.html", collection, id) || link["preview"] != nil {
		t.Errorf("html: %d %v", res.Code, link)
	}
	if string(e.stored(fmt.Sprintf("archives/%d/%d.html", collection, id))) != string(html) {
		t.Error("html not stored")
	}

	// Only a preview: nothing but the preview is stored.
	res = e.upload("/api/v1/archives?format=1&preview=true", u.Token, file("image/jpeg", jpegImage(t)))
	link = obj(res.Response())
	id = num(link["id"])
	if res.Code != 200 || link["image"] != nil || link["preview"] != fmt.Sprintf("archives/preview/%d/%d.jpeg", collection, id) || e.stored(fmt.Sprintf("archives/%d/%d.jpeg", collection, id)) != nil {
		t.Errorf("preview only: %d %v", res.Code, link)
	}
}

func jpegImage(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 3, 3)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestUploadLinkRefused(t *testing.T) {
	e := newEnv(t)
	u := e.User("refused")
	pdfFile := file("application/pdf", pdf)

	cases := []struct {
		name    string
		path    string
		parts   []part
		code    int
		message string
	}{
		{"missing format", "/api/v1/archives", []part{pdfFile}, 401, "Missing format"},
		{"unknown format", "/api/v1/archives?format=7", []part{pdfFile}, 401, "Missing format"},
		{"readability", "/api/v1/archives?format=3", []part{pdfFile}, 400, "This format cannot be uploaded."},
		{"no file", "/api/v1/archives?format=2", []part{{name: "url", data: []byte("https://example.com")}}, 400, tooLarge},
		{"another name", "/api/v1/archives?format=2", []part{{name: "upload", filename: "a.pdf", contentType: "application/pdf", data: pdf}}, 400, tooLarge},
		{"two files", "/api/v1/archives?format=2", []part{pdfFile, pdfFile}, 400, tooLarge},
		{"two fields", "/api/v1/archives?format=2", []part{pdfFile, {name: "url", data: []byte("https://a.example")}, {name: "x", data: []byte("y")}}, 400, tooLarge},
		{"empty file", "/api/v1/archives?format=2", []part{file("application/pdf", nil)}, 400, tooLarge},
		{"bad encoding", "/api/v1/archives?format=2", []part{{name: "file", contentType: "application/pdf", data: pdf, header: map[string]string{"Content-Transfer-Encoding": "quoted-printable"}}}, 400, tooLarge},
		{"type not accepted", "/api/v1/archives?format=2", []part{file("image/gif", pdf)}, 400, "Error: Only image/jpeg, image/jpg, image/png, application/pdf, text/plain, text/html files are accepted. [file]"},
		{"type of another format", "/api/v1/archives?format=2", []part{file("text/plain", pdf)}, 400, "Sorry, we couldn't process your file. Please ensure it's in [application/pdf] format and doesn't exceed 10MB."},
		{"jpeg as png", "/api/v1/archives?format=0", []part{file("image/jpeg", pdf)}, 400, "Sorry, we couldn't process your file. Please ensure it's in [image/png] format and doesn't exceed 10MB."},
		// The SSRF check threw before the schema ran.
		{"bad url", "/api/v1/archives?format=2", []part{pdfFile, {name: "url", data: []byte("not a url")}}, 400, "Invalid URL"},
		{"blank url", "/api/v1/archives?format=2", []part{pdfFile, {name: "url", data: []byte("   ")}}, 400, "Invalid URL"},
		{"bad url and type", "/api/v1/archives?format=2", []part{file("image/gif", pdf), {name: "url", data: []byte("nope")}}, 400, "Invalid URL"},
		{"empty url", "/api/v1/archives?format=2", []part{pdfFile, {name: "url", data: []byte("")}}, 400, "Error: Invalid URL [url]"},
		{"long url", "/api/v1/archives?format=2", []part{pdfFile, {name: "url", data: []byte("https://1.1.1.1/" + strings.Repeat("a", 2048))}}, 400, "Error: Too big: expected string to have <=2048 characters [url]"},
	}
	for _, c := range cases {
		res := e.upload(c.path, u.Token, c.parts...)
		if res.Code != c.code || res.Response() != c.message {
			t.Errorf("%s: %d %s", c.name, res.Code, res.Body)
		}
	}

	// Bodies that aren't a form with a file.
	for _, c := range []struct {
		contentType, body, message string
	}{
		{"application/json", `{"file": "x"}`, tooLarge},
		{"application/x-www-form-urlencoded", "file=x", tooLarge},
		{"text/plain", "x", tooLarge},
		{"", "x", tooLarge},
		{"multipart/form-data", "x", tooLarge},
		{"multipart/form-data; boundary=zzz", "garbage", tooLarge},
		{"application/octet-stream", "%PDF", "Error: Only image/jpeg, image/jpg, image/png, application/pdf, text/plain, text/html files are accepted. [file]"},
	} {
		res := e.Request("POST", "/api/v1/archives?format=2", c.body, u.Token, http.Header{"Content-Type": {c.contentType}})
		if res.Code != 400 || res.Response() != c.message {
			t.Errorf("%q: %d %s", c.contentType, res.Code, res.Body)
		}
	}
	if res := e.Request("POST", "/api/v1/archives?format=2", nil, u.Token); res.Code != 400 || res.Response() != tooLarge {
		t.Errorf("no body: %d %s", res.Code, res.Body)
	}

	// Over NEXT_PUBLIC_MAX_FILE_BUFFER.
	e.h.Settings.MaxFileMB = 0.00001
	if res := e.upload("/api/v1/archives?format=2", u.Token, pdfFile); res.Code != 400 || res.Response() != "Sorry, we couldn't process your file. Please ensure it doesn't exceed 0.00001MB." {
		t.Errorf("too large: %d %s", res.Code, res.Body)
	}
	e.h.Settings.MaxFileMB = 10

	// The limit counts the links in the user's own collections.
	e.h.Settings.MaxLinksPerUser = 1
	c := e.collection(u.ID, false)
	e.link(c, u.ID)
	if res := e.upload("/api/v1/archives?format=2", u.Token, pdfFile); res.Code != 200 {
		t.Errorf("at the limit: %d %s", res.Code, res.Body)
	}
	if res := e.upload("/api/v1/archives?format=2", u.Token, pdfFile); res.Code != 400 || res.Response() != "Each collection owner can only have a maximum of 1 Links." {
		t.Errorf("over the limit: %d %s", res.Code, res.Body)
	}
	e.h.Settings.MaxLinksPerUser = 30000

	if res := e.upload("/api/v1/archives?format=2", "", pdfFile); res.Code != 401 || res.Response() != "You must be logged in." {
		t.Errorf("signed out: %d %s", res.Code, res.Body)
	}
	e.Deps.Config.Public.Demo = true
	if res := e.upload("/api/v1/archives?format=2", u.Token, pdfFile); res.Code != 400 || res.Response() != "This action is disabled because this is a read-only demo of LinkVault." {
		t.Errorf("demo: %d %s", res.Code, res.Body)
	}
	e.Deps.Config.Public.Demo = false

	// Nothing refused left a link behind (two were made).
	var count int
	e.Deps.Pool.QueryRow(t.Context(), `SELECT count(*) FROM "Link" WHERE "createdById" = $1`, u.ID).Scan(&count)
	if count != 2 {
		t.Errorf("%d links", count)
	}
}

// usageAnalytics.integration.test.ts, POST /api/v1/archives
func TestUploadLinkAnalytics(t *testing.T) {
	e := newEnv(t)
	ph := e.PostHog()
	cookie := func(u apitest.User) http.Header {
		return http.Header{"Cookie": {"next-auth.session-token=" + u.Token}}
	}
	post := func(format string, header http.Header, parts ...part) int {
		body, h := multipartBody(t, parts...)
		for k, v := range header {
			h[k] = v
		}
		return e.Request("POST", "/api/v1/archives?format="+format, body, "", h).Code
	}

	u := e.User("analytics")
	html := []byte("<html><head><title>Uploaded secret page</title></head></html>")
	for format, p := range map[string]part{"2": file("application/pdf", pdf), "0": file("image/png", pngImage(1, 1)), "4": file("text/html", html)} {
		if code := post(format, cookie(u), p); code != 200 {
			t.Fatalf("format %s: %d", format, code)
		}
	}
	var types []string
	for _, ev := range ph.Events() {
		if ev.Event != "link_created" || ev.DistinctID != fmt.Sprint(u.ID) || ev.Properties["platform"] != "web" {
			t.Errorf("event %+v", ev)
		}
		types = append(types, ev.Properties["type"].(string))
		for _, secret := range []string{"uploaded", "Uploaded secret", "upload"} {
			if strings.Contains(fmt.Sprint(ev.Properties), secret) {
				t.Errorf("event carries %q", secret)
			}
		}
	}
	slices.Sort(types)
	if !slices.Equal(types, []string{"image", "pdf", "webpage"}) {
		t.Errorf("types %v", types)
	}

	// From the mobile app.
	phone := e.User("phone")
	header := http.Header{"Authorization": {"Bearer " + phone.Token}, "User-Agent": {"Linkwarden/42 CFNetwork/3826.500.111 Darwin/25.0.0"}}
	if code := post("2", header, file("application/pdf", pdf)); code != 200 {
		t.Fatalf("phone: %d", code)
	}
	if events := ph.Events(); events[len(events)-1].Properties["platform"] != "mobile" || events[len(events)-1].Properties["type"] != "pdf" {
		t.Errorf("phone event %+v", events[len(events)-1])
	}

	// Nothing for a refused upload, nor for a user who turned analytics off.
	before := len(ph.Events())
	if code := post("2", cookie(u), file("text/plain", []byte("plain text"))); code != 400 {
		t.Errorf("refused: %d", code)
	}
	private := e.User("private", apitest.UserOptions{NoAnalytics: true})
	if code := post("2", cookie(private), file("application/pdf", pdf)); code != 200 {
		t.Errorf("analytics off: %d", code)
	}
	if after := len(ph.Events()); after != before {
		t.Errorf("%d more events", after-before)
	}

	// Self-hosted: no PostHog, uploads work all the same.
	e.Deps.Analytics = nil
	if code := post("2", cookie(u), file("application/pdf", pdf)); code != 200 {
		t.Errorf("self-hosted: %d", code)
	}
}

// Uploading a format of an existing link, and who may (e2e
// archive-upload-permissions.spec.ts).
func TestUpload(t *testing.T) {
	e := newEnv(t)
	owner, contributor, admin, viewer := e.User("owner"), e.User("contributor"), e.User("admin"), e.User("viewer")
	c := e.collection(owner.ID, false)
	e.share(contributor.ID, c, true, false)
	e.share(admin.ID, c, true, true)
	e.share(viewer.ID, c, false, false)
	ownersLink, contributorsLink := e.link(c, owner.ID), e.link(c, contributor.ID)
	e.Exec(`UPDATE "Link" SET "updatedAt" = '2020-01-01' WHERE id = $1`, ownersLink)

	pdfOf := func(content string) part { return file("application/pdf", []byte("%PDF-1.4\n"+content+"\n%%EOF\n")) }
	path := func(link int, query string) string { return fmt.Sprintf("/api/v1/archives/%d?%s", link, query) }
	stored := func(link int) string { return string(e.stored(fmt.Sprintf("archives/%d/%d.pdf", c, link))) }

	res := e.upload(path(ownersLink, "format=2"), owner.Token, pdfOf("OWNER_ORIGINAL"))
	link := obj(res.Response())
	if res.Code != 200 || link["pdf"] != fmt.Sprintf("archives/%d/%d.pdf", c, ownersLink) || link["preview"] != "unavailable" || link["clientSide"] != true ||
		link["name"] != "l" || link["url"] != "https://example.com" || strings.HasPrefix(fmt.Sprint(link["updatedAt"]), "2020") {
		t.Fatalf("owner: %d %v", res.Code, link)
	}
	if _, ok := link["tags"]; ok {
		t.Error("tags included")
	}
	if !strings.Contains(stored(ownersLink), "OWNER_ORIGINAL") {
		t.Error("not stored")
	}

	for _, c := range []struct {
		user apitest.User
		link int
	}{{contributor, ownersLink}, {viewer, ownersLink}, {viewer, contributorsLink}} {
		res := e.upload(path(c.link, "format=2"), c.user.Token, pdfOf("REPLACED"))
		if res.Code != 400 || res.Response() != "Collection is not accessible." {
			t.Errorf("%s on %d: %d %s", c.user.Username, c.link, res.Code, res.Body)
		}
	}
	if strings.Contains(stored(ownersLink), "REPLACED") {
		t.Error("replaced")
	}
	if res := e.upload(path(contributorsLink, "format=2"), contributor.Token, pdfOf("CONTRIBUTOR_OWN")); res.Code != 200 || !strings.Contains(stored(contributorsLink), "CONTRIBUTOR_OWN") {
		t.Errorf("contributor's own: %d %s", res.Code, res.Body)
	}
	if res := e.upload(path(ownersLink, "format=2"), admin.Token, pdfOf("ADMIN_REPLACEMENT")); res.Code != 200 || !strings.Contains(stored(ownersLink), "ADMIN_REPLACEMENT") {
		t.Errorf("admin: %d %s", res.Code, res.Body)
	}

	// A screenshot, then its preview only.
	res = e.upload(path(ownersLink, "format=0"), owner.Token, file("image/png", pngImage(40, 20)))
	link = obj(res.Response())
	if res.Code != 200 || link["image"] != fmt.Sprintf("archives/%d/%d.png", c, ownersLink) || link["preview"] != fmt.Sprintf("archives/preview/%d/%d.jpeg", c, ownersLink) {
		t.Errorf("png: %d %v", res.Code, link)
	}
	if res := e.upload(path(ownersLink, "format=1"), owner.Token, file("image/jpeg", jpegImage(t))); res.Code != 400 || res.Response() != "PNG or JPEG file already exists." {
		t.Errorf("jpeg after png: %d %s", res.Code, res.Body)
	}
	before := e.stored(fmt.Sprintf("archives/preview/%d/%d.jpeg", c, ownersLink))
	res = e.upload(path(ownersLink, "format=1&preview=true"), owner.Token, file("image/jpeg", jpegImage(t)))
	if res.Code != 200 || obj(res.Response())["image"] != fmt.Sprintf("archives/%d/%d.png", c, ownersLink) || e.stored(fmt.Sprintf("archives/%d/%d.jpeg", c, ownersLink)) != nil ||
		string(e.stored(fmt.Sprintf("archives/preview/%d/%d.jpeg", c, ownersLink))) == string(before) {
		t.Errorf("preview: %d %s", res.Code, res.Body)
	}
	// A preview can be any image, whatever the format says.
	if res := e.upload(path(ownersLink, "format=2&preview=1"), owner.Token, file("image/png", pngImage(2, 2))); res.Code != 200 {
		t.Errorf("preview as pdf format: %d %s", res.Code, res.Body)
	}
	if res := e.upload(path(ownersLink, "format=0&preview=1"), owner.Token, pdfOf("x")); res.Code != 400 ||
		res.Response() != "Sorry, we couldn't process your file. Please ensure it's in [image/png, image/jpg, image/jpeg] format and doesn't exceed 10MB." {
		t.Errorf("pdf as preview: %d %s", res.Code, res.Body)
	}

	for _, c := range []struct {
		path, token string
		code        int
		message     string
	}{
		{path(ownersLink, "format=9"), owner.Token, 401, "Invalid parameters."},
		{"/api/v1/archives/0?format=2", owner.Token, 401, "Invalid parameters."},
		{"/api/v1/archives/x?format=2", owner.Token, 401, "Invalid parameters."},
		// A fraction is refused (the Next.js route stored archives/c/<id>.5.pdf).
		{fmt.Sprintf("/api/v1/archives/%d.5?format=2", ownersLink), owner.Token, 401, "Invalid parameters."},
		{path(ownersLink, "format=3"), owner.Token, 400, "This format cannot be uploaded."},
		{path(ownersLink, "format=2"), "", 401, "You must be logged in."},
		{"/api/v1/archives/2147483000?format=2", owner.Token, 400, "Collection is not accessible."},
		{"/api/v1/archives/1e10?format=2", owner.Token, 400, "Unable to fit integer value '10000000000' into an INT4 (32-bit signed integer)."},
	} {
		res := e.upload(c.path, c.token, pdfOf("x"))
		if res.Code != c.code || res.Response() != c.message {
			t.Errorf("%s: %d %s", c.path, res.Code, res.Body)
		}
	}
	if res := e.Request("POST", path(ownersLink, "format=2"), nil, owner.Token); res.Code != 400 || res.Response() != tooLarge {
		t.Errorf("no file: %d %s", res.Code, res.Body)
	}
	e.h.Settings.MaxLinksPerUser = 1
	if res := e.upload(path(ownersLink, "format=2"), owner.Token, pdfOf("x")); res.Code != 400 || res.Response() != "Each collection owner can only have a maximum of 1 Links." {
		t.Errorf("limit: %d %s", res.Code, res.Body)
	}
	e.h.Settings.MaxLinksPerUser = 30000
	e.Deps.Config.Public.Demo = true
	if res := e.upload(path(ownersLink, "format=2"), owner.Token, pdfOf("x")); res.Code != 400 || res.Response() != "This action is disabled because this is a read-only demo of LinkVault." {
		t.Errorf("demo: %d %s", res.Code, res.Body)
	}
}

// The form is read the way formidable read it.
func TestParseFormEncodings(t *testing.T) {
	e := newEnv(t)
	u := e.User("encodings")
	encoded := base64.StdEncoding.EncodeToString(pdf)
	res := e.upload("/api/v1/archives?format=2", u.Token, part{name: "file", contentType: "application/pdf",
		data: []byte(encoded[:10] + "\r\n" + encoded[10:]), header: map[string]string{"Content-Transfer-Encoding": "BASE64"}})
	if res.Code != 200 {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	link := obj(res.Response())
	if got := e.stored(link["pdf"].(string)); string(got) != string(pdf) {
		t.Errorf("stored %q", got)
	}
	// A part without a file name is still a file when it has a type.
	if res := e.upload("/api/v1/archives?format=2", u.Token, part{name: "file", contentType: "application/pdf", data: pdf}); res.Code != 200 {
		t.Errorf("no file name: %d %s", res.Code, res.Body)
	}
}
