package accounts

import (
	"strings"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/validate/zodtest"
)

func TestPostTokenSchema(t *testing.T) {
	zodtest.Compare(t, zodtest.Case{
		JS: `S.PostTokenSchema`,
		Go: postTokenSchema,
		Inputs: []string{
			`null`, `"text"`, `{}`, `{"name": "key"}`, `{"name": null, "expires": 0}`, `{"name": 5, "expires": 0}`,
			`{"name": "` + strings.Repeat("n", 51) + `", "expires": 0}`, `{"name": "` + strings.Repeat("n", 50) + `", "expires": 4}`,
			`{"name": "", "expires": 1}`, `{"name": " key ", "expires": 2, "extra": true}`, `{"name": "key", "expires": 3.0}`,
			`{"name": "key", "expires": 5}`, `{"name": "key", "expires": -1}`, `{"name": "key", "expires": 1.5}`,
			`{"name": "key", "expires": "1"}`, `{"name": "key", "expires": "oneMonth"}`, `{"name": "key", "expires": null}`,
			`{"name": "key", "expires": true}`,
		},
	})
}

var postUserInputs = []string{
	`null`, `"text"`, `[]`, `{}`,
	`{"username": "abc"}`, `{"username": "abc", "password": "12345678"}`,
	`{"username": " ABC_d-e ", "password": "12345678", "name": " Jane ", "email": " Jane@Example.COM "}`,
	`{"username": "ab", "password": "12345678"}`, `{"username": "` + strings.Repeat("a", 51) + `", "password": "12345678"}`,
	`{"username": "a b c", "password": "12345678"}`, `{"username": "abc!", "password": "12345678"}`,
	`{"username": 5, "password": "12345678"}`, `{"username": null, "password": "12345678"}`,
	`{"username": "abc", "password": "1234567"}`, `{"username": "abc", "password": "` + strings.Repeat("p", 2049) + `"}`,
	`{"username": "abc", "password": 12345678}`, `{"username": "abc", "password": null}`,
	`{"username": "abc", "password": "12345678", "name": ""}`, `{"username": "abc", "password": "12345678", "name": "   "}`,
	`{"username": "abc", "password": "12345678", "name": "` + strings.Repeat("n", 51) + `"}`,
	`{"username": "abc", "password": "12345678", "name": null}`, `{"username": "abc", "password": "12345678", "name": 1}`,
	`{"username": "abc", "password": "12345678", "email": null}`, `{"username": "abc", "password": "12345678", "email": "not an email"}`,
	`{"username": "abc", "password": "12345678", "email": 5}`, `{"email": "jane@example.com"}`,
	`{"email": " Jane@Example.com ", "username": " Mixed Case "}`, `{"email": "jane@example.com", "username": 5}`,
	`{"email": "", "password": "12345678"}`,
}

func TestPostUserSchemaWithoutEmail(t *testing.T) {
	zodtest.Compare(t, zodtest.Case{JS: `S.PostUserSchema()`, Go: postUserSchema(false), Inputs: postUserInputs})
}

func TestPostUserSchemaWithEmail(t *testing.T) {
	zodtest.Compare(t, zodtest.Case{
		JS:     `S.PostUserSchema()`,
		Go:     postUserSchema(true),
		Env:    map[string]string{"EMAIL_FROM": "noreply@lab.test", "EMAIL_SERVER": "smtp://127.0.0.1:2525"},
		Inputs: postUserInputs,
	})
}
