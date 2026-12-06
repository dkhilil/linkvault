package validate

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The fields of PostSessionSchema (packages/lib/schemaValidation.ts).
var sessionFields = []String{
	{Name: "username", Min: 3, Max: 50},
	{Name: "password", Min: 8},
	{Name: "code", Optional: true, Trim: true, Max: 20},
	{Name: "sessionName", Optional: true, Trim: true, Max: 50},
}

func body(t *testing.T, raw string) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// Each want is what zod 4 answers for PostSessionSchema.safeParse(body), as
// `Error: ${issues[0].message} [${issues[0].path.join(", ")}]`.
func TestObjectMessagesMatchZod(t *testing.T) {
	cases := []struct {
		body string
		want string
	}{
		{`null`, "Error: Invalid input: expected object, received null []"},
		{`"text"`, "Error: Invalid input: expected object, received string []"},
		{`[]`, "Error: Invalid input: expected object, received array []"},
		{`5`, "Error: Invalid input: expected object, received number []"},
		{`true`, "Error: Invalid input: expected object, received boolean []"},
		{`{}`, "Error: Invalid input: expected string, received undefined [username]"},
		{`{"password": "12345678"}`, "Error: Invalid input: expected string, received undefined [username]"},
		{`{"username": null, "password": "12345678"}`, "Error: Invalid input: expected string, received null [username]"},
		{`{"username": 5, "password": "12345678"}`, "Error: Invalid input: expected string, received number [username]"},
		{`{"username": true, "password": "12345678"}`, "Error: Invalid input: expected string, received boolean [username]"},
		{`{"username": {}, "password": "12345678"}`, "Error: Invalid input: expected string, received object [username]"},
		{`{"username": [], "password": "12345678"}`, "Error: Invalid input: expected string, received array [username]"},
		// The first field's problem wins.
		{`{"username": "ab", "password": "1"}`, "Error: Too small: expected string to have >=3 characters [username]"},
		{`{"username": "` + strings.Repeat("a", 51) + `", "password": "12345678"}`, "Error: Too big: expected string to have <=50 characters [username]"},
		// zod counts code points: two emoji are 2 characters (4 in JavaScript's length).
		{`{"username": "😀😀", "password": "12345678"}`, "Error: Too small: expected string to have >=3 characters [username]"},
		{`{"username": "a😀", "password": "12345678"}`, "Error: Too small: expected string to have >=3 characters [username]"},
		{`{"username": "abc", "password": "1234567"}`, "Error: Too small: expected string to have >=8 characters [password]"},
		{`{"username": "abc", "password": "12345678", "code": " ` + strings.Repeat("1", 21) + ` "}`, "Error: Too big: expected string to have <=20 characters [code]"},
		{`{"username": "abc", "password": "12345678", "code": null}`, "Error: Invalid input: expected string, received null [code]"},
		{`{"username": "abc", "password": "12345678", "sessionName": "` + strings.Repeat("n", 51) + `"}`, "Error: Too big: expected string to have <=50 characters [sessionName]"},
	}
	for _, tc := range cases {
		values, got := Object(body(t, tc.body), sessionFields...)
		if got != tc.want || values != nil {
			t.Errorf("%s:\n got %q\nwant %q", tc.body, got, tc.want)
		}
	}

	if _, got := Object(nil, sessionFields...); got != "Error: Invalid input: expected object, received null []" {
		t.Errorf("nil body: %q", got)
	}
}

func TestObjectValues(t *testing.T) {
	cases := []struct {
		body string
		want map[string]string
	}{
		{`{"username": "abc", "password": "12345678"}`, map[string]string{"username": "abc", "password": "12345678"}},
		// Only optional fields are trimmed, and length counts after trimming.
		{`{"username": " ab ", "password": " 1234567 ", "code": "  ` + strings.Repeat("1", 20) + `  ", "sessionName": " Phone ", "extra": 1}`,
			map[string]string{"username": " ab ", "password": " 1234567 ", "code": strings.Repeat("1", 20), "sessionName": "Phone"}},
		{`{"username": "😀😀😀", "password": "12345678", "sessionName": ""}`, map[string]string{"username": "😀😀😀", "password": "12345678", "sessionName": ""}},
		{`{"username": "` + strings.Repeat("é", 50) + `", "password": "12345678"}`, map[string]string{"username": strings.Repeat("é", 50), "password": "12345678"}},
	}
	for _, tc := range cases {
		values, problem := Object(body(t, tc.body), sessionFields...)
		if problem != "" || !reflect.DeepEqual(values, tc.want) {
			t.Errorf("%s: got %q, %q", tc.body, values, problem)
		}
	}
}
