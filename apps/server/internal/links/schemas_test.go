package links

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/validate/zodtest"
)

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// urls are written the way users paste them, and the forms the WHATWG URL
// parser accepts or refuses that a simpler parser would get wrong.
var urls = []string{
	"https://example.com/", "  https://example.com/a?b=c#d  ", "http://loc\talhost/x\n", "HTTPS://EXAMPLE.COM", "http:example.com",
	"http:/example.com", `http:\\example.com`, "https:////example.com", "http://", "http:", "http://user@/", "http://@host/", "http://a@b@c/",
	"http://host:/", "http://host:80", "http://host:65535/", "http://host:65536/", "http://host:8a/", "http://:80/", "http://a b.com/",
	"http://a<b.com/", "http://a%zz.com/", "http://%41.com/", "http://a%20b.com/", "http://1.2.3.4/", "http://1.2.3.256/", "http://0x7f.1/",
	"http://1.2.3.4.5/", "http://999999999999/", "http://[::1]/", "http://[::1]:8080/", "http://[::1/", "http://[::g]/", "http://[1:2:3:4:5:6:7:8:9]/",
	"http://[::ffff:1.2.3.4]/", "http://ü.example/", "http://xn--nxasmq6b.example/", "http://exa_mple.com/", "http://exa^mple.com/",
	"file:///etc/passwd", "file://host/share", "file://a b/", "file://c:/x", "file:x", "javascript:alert(1)", "mailto:a@b.c", "urn:isbn:123",
	"foo://a b/", "foo://a:b/", "foo://[::1]/", "foo://[x]/", "foo://h:99999/", "foo://", "foo:", "foo:/x", "1http://x.com/", "-x:y",
	"ht~tp://x/", "a+b.c-d:x", "not a url", "example.com", "/relative", "", " ", "ws://x/", "wss://x:1/", "ftp://x/",
}

func TestSchemas(t *testing.T) {
	long := strings.Repeat("n", 2049)
	postInputs := []string{
		`{}`, `{"url": "https://example.com/", "name": " n ", "description": " d ", "type": "pdf", "image": "png",
			"collection": {"id": 3, "name": " c "}, "tags": [{"name": " t "}, {"id": 2, "name": "u"}], "extra": 1}`,
		`{"type": null}`, `{"type": "video"}`, `{"type": 1}`,
		`{"url": 5}`, `{"url": null}`, `{"url": "https://e.com/` + strings.Repeat("x", 2040) + `"}`,
		`{"name": ` + quote(long) + `}`, `{"name": 1}`, `{"description": ` + quote(long) + `}`, `{"description": null}`,
		`{"image": "gif"}`, `{"image": null}`,
		`{"collection": null}`, `{"collection": {}}`, `{"collection": {"id": "1"}}`, `{"collection": {"id": 1.5, "name": 2}}`,
		`{"collection": {"name": ` + quote(long) + `}}`, `{"collection": []}`,
		`{"tags": null}`, `{"tags": "a"}`, `{"tags": [{}]}`, `{"tags": [{"name": ` + quote(strings.Repeat("t", 51)) + `}]}`,
		`{"tags": [{"name": "a", "id": "1"}]}`, `{"tags": ["a"]}`,
		`"text"`, `null`, `[]`,
	}
	for _, u := range urls {
		postInputs = append(postInputs, `{"url": `+quote(u)+`}`)
	}

	zodtest.Compare(t,
		zodtest.Case{JS: "S.PostLinkSchema", Go: postLinkSchema, Inputs: postInputs},
		zodtest.Case{JS: "S.UpdateLinkSchema", Go: updateLinkSchema, Inputs: []string{
			`{"id": 1, "collection": {"id": 2, "ownerId": 3}, "tags": []}`,
			`{"id": 1, "name": " n ", "url": " not a url ", "description": " d ", "icon": " i ", "iconWeight": " w ", "color": " c ",
				"collection": {"id": 2, "ownerId": 3, "name": "x"}, "tags": [{"name": " t "}, {"id": 4, "name": "u"}],
				"pinnedBy": [{"id": 5}, {}], "extra": true}`,
			`{"id": 1, "name": null, "url": null, "description": null, "icon": null, "iconWeight": null, "color": null,
				"collection": {"id": 2, "ownerId": 3}, "tags": []}`,
			`{"collection": {"id": 2, "ownerId": 3}, "tags": []}`, `{"id": "1", "collection": {"id": 2, "ownerId": 3}, "tags": []}`,
			`{"id": 1, "name": ` + quote(long) + `, "collection": {"id": 2, "ownerId": 3}, "tags": []}`,
			`{"id": 1, "url": ` + quote(long) + `, "collection": {"id": 2, "ownerId": 3}, "tags": []}`,
			`{"id": 1, "description": 5, "collection": {"id": 2, "ownerId": 3}, "tags": []}`,
			`{"id": 1, "icon": ` + quote(strings.Repeat("i", 51)) + `, "collection": {"id": 2, "ownerId": 3}, "tags": []}`,
			`{"id": 1, "iconWeight": 1, "collection": {"id": 2, "ownerId": 3}, "tags": []}`,
			`{"id": 1, "color": ` + quote(strings.Repeat("c", 51)) + `, "collection": {"id": 2, "ownerId": 3}, "tags": []}`,
			`{"id": 1, "tags": []}`, `{"id": 1, "collection": {"id": 2}, "tags": []}`, `{"id": 1, "collection": {"ownerId": 2}, "tags": []}`,
			`{"id": 1, "collection": null, "tags": []}`, `{"id": 1, "collection": {"id": 2, "ownerId": 3}}`,
			`{"id": 1, "collection": {"id": 2, "ownerId": 3}, "tags": [{"name": null}]}`,
			`{"id": 1, "collection": {"id": 2, "ownerId": 3}, "tags": [], "pinnedBy": [null]}`,
			`{"id": 1, "collection": {"id": 2, "ownerId": 3}, "tags": [], "pinnedBy": [{"id": "5"}]}`,
			`{"id": 1, "collection": {"id": 2, "ownerId": 3}, "tags": [], "pinnedBy": {}}`,
			`{"id": 1, "collection": {"id": 2, "ownerId": 3}, "tags": [], "pinnedBy": []}`,
			`null`, `"x"`,
		}},
		zodtest.Case{JS: "S.UpdateLinkOrderSchema", Go: updateLinkOrderSchema, Inputs: []string{
			`{}`, `{"beforeId": 3}`, `{"beforeId": 1.5}`, `{"beforeId": "3"}`, `{"beforeId": null}`, `null`, `"x"`,
		}},
		zodtest.Case{JS: "S.LinkArchiveActionSchema", Go: linkArchiveActionSchema, Inputs: []string{
			`{}`, `{"linkIds": [1, 2.5]}`, `{"linkIds": []}`, `{"linkIds": ["1"]}`, `{"linkIds": 1}`, `{"linkIds": null}`, `null`,
		}},
	)
}
