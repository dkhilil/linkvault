package auth

import (
	"strings"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/validate/zodtest"
)

func TestSchemasMatchZod(t *testing.T) {
	zodtest.Compare(t, zodtest.Case{
		JS: `S.PostSessionSchema`,
		Go: postSessionSchema,
		Inputs: []string{
			`null`, `"text"`, `{}`, `{"password": "12345678"}`, `{"username": null, "password": "12345678"}`,
			`{"username": 5, "password": "12345678"}`, `{"username": "ab", "password": "1"}`,
			`{"username": "` + strings.Repeat("a", 51) + `", "password": "12345678"}`,
			`{"username": "😀😀", "password": "12345678"}`, `{"username": "abc", "password": "1234567"}`,
			`{"username": "abc", "password": "12345678", "code": " ` + strings.Repeat("1", 21) + ` "}`,
			`{"username": "abc", "password": "12345678", "code": null}`,
			`{"username": "abc", "password": "12345678", "sessionName": "` + strings.Repeat("n", 51) + `"}`,
			// Only the optional fields are trimmed, and length counts after trimming.
			`{"username": " ab ", "password": " 1234567 ", "code": "  ` + strings.Repeat("1", 20) + `  ", "sessionName": " Phone ", "extra": 1}`,
			`{"username": "😀😀😀", "password": "12345678", "sessionName": ""}`,
		},
	})
}
