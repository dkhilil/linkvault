package httpx

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// What a Next.js API route gets as req.body for the same request.
func TestBodyLikeNextJS(t *testing.T) {
	cases := []struct {
		contentType, body string
		want              any
	}{
		{"application/json", `{"a": 1, "b": [true, null]}`, map[string]any{"a": json.Number("1"), "b": []any{true, nil}}},
		{"application/json; charset=utf-8", `"text"`, "text"},
		{"application/json", ``, map[string]any{}},
		{"application/json", `null`, nil},
		{"application/x-www-form-urlencoded", `a=1&b=x+y&a=2`, map[string]any{"a": "2", "b": "x y"}},
		{"application/x-www-form-urlencoded", ``, map[string]any{}},
		{"text/plain", `hello`, "hello"},
		{"", ``, ""},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
		r.Header.Set("Content-Type", tc.contentType)
		got, err := Body(httptest.NewRecorder(), r)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s %q: got %#v, %v", tc.contentType, tc.body, got, err)
		}
	}
}

func TestBodyRejectsInvalidJSON(t *testing.T) {
	for _, body := range []string{`{`, `{} {}`, `nope`} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if _, err := Body(httptest.NewRecorder(), r); !errors.Is(err, ErrInvalidJSON) {
			t.Errorf("%q: err = %v", body, err)
		}
	}
}

// Clients tell an over-limit body (413, as Next.js sent) from a bad one (400).
func TestReadBodyAnswersFailures(t *testing.T) {
	cases := []struct {
		body       string
		wantStatus int
		wantBody   string
	}{
		{`{`, http.StatusBadRequest, `{"response":"Invalid JSON"}`},
		{`"` + strings.Repeat("a", MaxBodyBytes) + `"`, http.StatusRequestEntityTooLarge, `{"response":"Body exceeded 1mb limit"}`},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		if _, ok := ReadBody(rec, r); ok || rec.Code != tc.wantStatus || rec.Body.String() != tc.wantBody {
			t.Errorf("%.10q: ok=%v %d %s", tc.body, ok, rec.Code, rec.Body.String())
		}
	}

	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":true}`))
	r.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	if got, ok := ReadBody(rec, r); !ok || !reflect.DeepEqual(got, map[string]any{"a": true}) || rec.Body.Len() != 0 {
		t.Errorf("valid body: %#v %v %q", got, ok, rec.Body.String())
	}
}

func TestWriteJSONLikeJSONStringify(t *testing.T) {
	rec := httptest.NewRecorder()
	Response(rec, http.StatusTeapot, "<a & b>")

	if rec.Code != http.StatusTeapot || rec.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if got := rec.Body.String(); got != `{"response":"<a & b>"}` {
		t.Fatalf("body %q", got)
	}
}
