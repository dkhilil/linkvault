package archives

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"testing"
)

func TestSuffix(t *testing.T) {
	for format, want := range map[float64]string{0: ".png", 1: ".jpeg", 2: ".pdf", 3: "_readability.json", 4: ".html", 5: "", -1: "", 1.5: "", math.NaN(): ""} {
		if got := suffix(format); got != want {
			t.Errorf("%v: %q", format, got)
		}
	}
}

func TestLoadSettings(t *testing.T) {
	for _, c := range []struct {
		file, links, preview string
		want                 Settings
	}{
		{"", "", "", Settings{10, 30000, 10}},
		{"25", "5", "0.5", Settings{25, 5, 0.5}},
		// Number(x || 10): a set value is taken as is, even 0.
		{"0", "0", " 2 ", Settings{0, 0, 2}},
	} {
		env := map[string]string{"NEXT_PUBLIC_MAX_FILE_BUFFER": c.file, "MAX_LINKS_PER_USER": c.links, "PREVIEW_MAX_BUFFER": c.preview}
		if got := LoadSettings(func(k string) string { return env[k] }); got != c.want {
			t.Errorf("%v: %+v", env, got)
		}
	}
	if s := LoadSettings(func(string) string { return "x" }); !math.IsNaN(s.MaxFileMB) {
		t.Errorf("%+v", s)
	}
}

// resolveAccessibleArchive.test.ts, and members.
func TestResolveAccessibleArchive(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner, member, stranger := e.User("owner"), e.User("member"), e.User("stranger")
	private, public := e.collection(owner.ID, false), e.collection(owner.ID, true)
	e.share(member.ID, private, false, false)
	mine, open := e.link(private, owner.ID), e.link(public, owner.ID)

	resolve := func(link, format float64, preview bool, user int) (*archive, string) {
		t.Helper()
		a, message, err := resolveAccessibleArchive(ctx, e.Deps.Pool, link, format, preview, user)
		if err != nil {
			t.Fatal(err)
		}
		return a, message
	}

	a, _ := resolve(float64(mine), formatMonolith, false, owner.ID)
	want := archive{FilePath: fmt.Sprintf("archives/%d/%d.html", private, mine), CollectionID: private, LinkID: float64(mine), Format: formatMonolith}
	if a == nil || *a != want {
		t.Errorf("owner: %+v", a)
	}
	if a, _ := resolve(float64(mine), formatPDF, true, member.ID); a == nil || a.FilePath != fmt.Sprintf("archives/preview/%d/%d.jpeg", private, mine) || !a.IsPreview {
		t.Errorf("member preview: %+v", a)
	}
	// Public access without a signed-in user.
	if a, _ := resolve(float64(open), formatPDF, false, 0); a == nil || a.FilePath != fmt.Sprintf("archives/%d/%d.pdf", public, open) {
		t.Errorf("public: %+v", a)
	}
	for _, user := range []int{stranger.ID, 0} {
		if _, message := resolve(float64(mine), formatJPEG, false, user); message != "You don't have access to this collection." {
			t.Errorf("user %d: %q", user, message)
		}
	}
	for _, c := range []struct{ link, format float64 }{{float64(mine), 999}, {0, formatPDF}, {math.NaN(), formatPDF}, {float64(mine), math.NaN()}} {
		if _, message := resolve(c.link, c.format, false, owner.ID); message != "Invalid parameters." {
			t.Errorf("%v: %q", c, message)
		}
	}
	// Prisma cut a fraction to the link's id; the path keeps it.
	if a, _ := resolve(float64(mine)+0.5, formatPDF, false, owner.ID); a == nil || a.FilePath != fmt.Sprintf("archives/%d/%d.5.pdf", private, mine) {
		t.Errorf("fraction: %+v", a)
	}
	if _, _, err := resolveAccessibleArchive(ctx, e.Deps.Pool, 1e10, formatPDF, false, owner.ID); !isIntRange(err) {
		t.Errorf("1e10: %v", err)
	}
}

// [linkId].test.ts, and the files and headers served.
func TestGetArchive(t *testing.T) {
	e := newEnv(t)
	owner, stranger := e.User("owner"), e.User("stranger")
	c := e.collection(owner.ID, false)
	l := e.link(c, owner.ID)
	e.put(fmt.Sprintf("archives/%d/%d.html", c, l), []byte("<html>ok</html>"))
	e.put(fmt.Sprintf("archives/%d/%d.pdf", c, l), pdf)
	e.put(fmt.Sprintf("archives/preview/%d/%d.jpeg", c, l), []byte("jpeg"))
	path := func(query string) string { return fmt.Sprintf("/api/v1/archives/%d?%s", l, query) }

	e.Deps.Config.Public.UserContentDomain = "https://content.example.com"
	res := e.Request("GET", path("format=4"), nil, "", http.Header{"Cookie": {"next-auth.session-token=" + owner.Token}})
	if res.Code != 403 || res.Response() != "Monolith archive access must use the user content domain when it is configured." {
		t.Errorf("browser monolith: %d %s", res.Code, res.Body)
	}
	res = e.Request("GET", path("format=4"), nil, owner.Token)
	if res.Code != 200 || string(res.Body) != "<html>ok</html>" || res.Header.Get("Content-Type") != "text/html" ||
		res.Header.Get("Cache-Control") != "private, max-age=31536000, immutable" || res.Header.Get("Content-Security-Policy") != "sandbox" ||
		res.Header.Get("X-Content-Type-Options") != "nosniff" || res.Header.Get("Content-Length") != "15" {
		t.Errorf("bearer monolith: %d %v %s", res.Code, res.Header, res.Body)
	}
	e.Deps.Config.Public.UserContentDomain = ""

	res = e.Request("GET", path("format=4"), nil, "", http.Header{"Cookie": {"next-auth.session-token=" + owner.Token}})
	if res.Code != 200 || string(res.Body) != "<html>ok</html>" {
		t.Errorf("monolith without a content domain: %d %s", res.Code, res.Body)
	}
	res = e.Request("GET", path("format=2"), nil, owner.Token)
	if res.Code != 200 || string(res.Body) != string(pdf) || res.Header.Get("Content-Type") != "application/pdf" ||
		res.Header.Get("Content-Security-Policy") != "" || res.Header.Get("Content-Length") != fmt.Sprint(len(pdf)) {
		t.Errorf("pdf: %d %v %s", res.Code, res.Header, res.Body)
	}
	for _, query := range []string{"format=0&preview=true", "format=4&preview=1&preview="} {
		res = e.Request("GET", path(query), nil, owner.Token)
		if res.Code != 200 || string(res.Body) != "jpeg" || res.Header.Get("Content-Type") != "image/jpeg" {
			t.Errorf("%s: %d %s", query, res.Code, res.Body)
		}
	}
	// readFile's answer for a missing file, with the archive's headers.
	for _, query := range []string{"format=1", "format=1&preview=", "format=3"} {
		res = e.Request("GET", path(query), nil, owner.Token)
		if res.Code != 404 || string(res.Body) != "File not found." || res.Header.Get("Content-Type") != "text/plain" ||
			res.Header.Get("Cache-Control") != "private, max-age=31536000, immutable" {
			t.Errorf("%s: %d %v %s", query, res.Code, res.Header, res.Body)
		}
	}
	if res := e.Request("GET", path("format=2&preview=a"), nil, owner.Token); res.Code != 200 || string(res.Body) != "jpeg" {
		t.Errorf("preview=a is a preview: %d %s", res.Code, res.Body)
	}

	for _, c := range []struct {
		path, token string
		code        int
		message     string
	}{
		{path("format=2"), "", 401, "You don't have access to this collection."},
		{path("format=2"), stranger.Token, 401, "You don't have access to this collection."},
		{path("format=9"), owner.Token, 401, "Invalid parameters."},
		{path("format=2&format=2"), owner.Token, 401, "Invalid parameters."},
		{"/api/v1/archives/abc?format=2", owner.Token, 401, "Invalid parameters."},
		{"/api/v1/archives/1e10?format=2", owner.Token, 400, "Unable to fit integer value '10000000000' into an INT4 (32-bit signed integer)."},
	} {
		res := e.Request("GET", c.path, nil, c.token)
		if res.Code != c.code || res.Response() != c.message {
			t.Errorf("%s: %d %s", c.path, res.Code, res.Body)
		}
	}
	if res := e.Request("GET", fmt.Sprintf("/api/v1/archives/%d.7?format=2", l), nil, owner.Token); res.Code != 404 {
		t.Errorf("fraction: %d %s", res.Code, res.Body)
	}
}

func TestAvatar(t *testing.T) {
	e := newEnv(t)
	u, other := e.User("avatar"), e.User("plain")
	e.put(fmt.Sprintf("uploads/avatar/%d.jpg", u.ID), []byte("photo"))

	for _, c := range []struct {
		path        string
		code        int
		contentType string
		body        string
	}{
		{fmt.Sprintf("/api/v1/avatar/%d", u.ID), 200, "image/jpeg", "photo"},
		{fmt.Sprintf("/api/v1/avatar/%d", other.ID), 404, "text/plain", "File not found."},
		// Prisma found the user by the integer part; the path kept the fraction.
		{fmt.Sprintf("/api/v1/avatar/%d.5", u.ID), 404, "text/plain", "File not found."},
		{"/api/v1/avatar/0", 401, "text/plain", "Invalid parameters."},
		{"/api/v1/avatar/abc", 401, "text/plain", "Invalid parameters."},
		{"/api/v1/avatar/2147483000", 400, "text/plain", "File inaccessible."},
		{"/api/v1/avatar/1e10", 500, "", "Internal Server Error"},
	} {
		res := e.Request("GET", c.path, nil, "")
		if res.Code != c.code || res.Header.Get("Content-Type") != c.contentType || string(res.Body) != c.body {
			t.Errorf("%s: %d %q %q", c.path, res.Code, res.Header.Get("Content-Type"), res.Body)
		}
	}
	if res := e.Request("POST", fmt.Sprintf("/api/v1/avatar/%d", u.ID), nil, u.Token); res.Code != 405 {
		t.Errorf("POST: %d", res.Code)
	}
}
