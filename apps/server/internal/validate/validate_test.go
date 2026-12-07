package validate_test

import (
	"strings"
	"testing"

	v "github.com/hankeybannister/linkvault/apps/server/internal/validate"
	"github.com/hankeybannister/linkvault/apps/server/internal/validate/zodtest"
)

// Every building block against the zod schema it copies.
func TestSchemasMatchZod(t *testing.T) {
	notObjects := []string{`null`, `"text"`, `[]`, `5`, `true`}
	long := strings.Repeat("a", 51)

	zodtest.Compare(t,
		zodtest.Case{
			JS: `z.object({ a: z.string().trim().toLowerCase().min(3).max(50).regex(/^[a-z0-9_-]{3,50}$/) })`,
			Go: v.Object(v.Field{Name: "a", Schema: v.String().Trim().Lower().Min(3).Max(50).Regex(`/^[a-z0-9_-]{3,50}$/`)}),
			Inputs: append(notObjects,
				`{}`, `{"a": null}`, `{"a": 5}`, `{"a": {}}`, `{"a": []}`, `{"a": true}`,
				`{"a": "A"}`, `{"a": "  Abc  "}`, `{"a": "a b c"}`, `{"a": "`+long+`"}`,
				// zod counts code points: two emoji are 2 characters (4 in JavaScript's length).
				`{"a": "😀😀"}`, `{"a": "😀😀😀"}`, `{"a": "ÉÉÉ"}`, `{"a": "abc", "extra": 1}`),
		},
		zodtest.Case{
			JS: `z.object({ e: z.string().trim().email().toLowerCase() })`,
			Go: v.Object(v.Field{Name: "e", Schema: v.String().Trim().Email().Lower()}),
			Inputs: []string{`{"e": " A@B.CO "}`, `{"e": "nope"}`, `{"e": "a@b"}`, `{"e": "a..b@c.de"}`, `{"e": ".a@c.de"}`,
				`{"e": "a.b+c@d-e.fg"}`, `{"e": "a@-b.cd"}`, `{"e": ""}`},
		},
		zodtest.Case{
			JS: `z.object({ n: z.number(), i: z.number().int().optional(), m: z.number().min(1).max(5).optional() })`,
			Go: v.Object(
				v.Field{Name: "n", Schema: v.Number()},
				v.Field{Name: "i", Schema: v.Optional(v.Number().Int())},
				v.Field{Name: "m", Schema: v.Optional(v.Number().Min(1).Max(5))},
			),
			Inputs: []string{`{}`, `{"n": "1"}`, `{"n": 1.5}`, `{"n": -0.25e3}`, `{"n": 1, "i": 1.5}`, `{"n": 1, "i": 1e20}`,
				`{"n": 1, "i": -1e20}`, `{"n": 1, "i": 3}`, `{"n": 1, "i": null}`, `{"n": 1, "m": 0}`, `{"n": 1, "m": 6}`, `{"n": 1, "m": 2.5}`},
		},
		zodtest.Case{
			JS: `z.object({ b: z.boolean(), c: z.boolean().nullish(), e: z.enum(["x", "y"]), one: z.enum(["only"]).optional(), l: z.literal("root").optional() })`,
			Go: v.Object(
				v.Field{Name: "b", Schema: v.Bool()},
				v.Field{Name: "c", Schema: v.Nullish(v.Bool())},
				v.Field{Name: "e", Schema: v.Enum("x", "y")},
				v.Field{Name: "one", Schema: v.Optional(v.Enum("only"))},
				v.Field{Name: "l", Schema: v.Optional(v.Literal("root"))},
			),
			Inputs: []string{`{}`, `{"b": "true"}`, `{"b": true}`, `{"b": false, "e": "z"}`, `{"b": false, "e": 1}`, `{"b": true, "e": "x"}`,
				`{"b": true, "c": null, "e": "y"}`, `{"b": true, "c": "x", "e": "y"}`, `{"b": true, "e": "y", "one": "two"}`,
				`{"b": true, "e": "y", "l": "x"}`, `{"b": true, "e": "y", "l": "root", "one": "only"}`},
		},
		zodtest.Case{
			JS: `z.object({ a: z.array(z.object({ id: z.number().optional(), name: z.string().trim().min(1) })).min(1).max(2) })`,
			Go: v.Object(v.Field{Name: "a", Schema: v.Array(v.Object(
				v.Field{Name: "id", Schema: v.Optional(v.Number())},
				v.Field{Name: "name", Schema: v.String().Trim().Min(1)},
			)).Min(1).Max(2)}),
			Inputs: []string{`{"a": 5}`, `{"a": []}`, `{"a": [{"name": " x "}]}`, `{"a": [{"name": "x"}, {"name": 1}]}`,
				`{"a": [{"name": "x"}, {"name": "y"}, {"name": "z"}]}`, `{"a": [{"name": "x"}, {"name": "y"}, 5]}`, `{"a": [{"id": "1", "name": " "}]}`},
		},
		zodtest.Case{
			JS: `z.object({ p: z.union([z.number().int(), z.literal("root")]).nullish(), s: z.string().nullish(), o: z.string().optional() })`,
			Go: v.Object(
				v.Field{Name: "p", Schema: v.Nullish(v.Union(v.Number().Int(), v.Literal("root")))},
				v.Field{Name: "s", Schema: v.Nullish(v.String())},
				v.Field{Name: "o", Schema: v.Optional(v.String())},
			),
			Inputs: []string{`{}`, `{"p": "x"}`, `{"p": 1.5}`, `{"p": 2}`, `{"p": "root"}`, `{"p": null, "s": null}`, `{"s": 5}`, `{"o": null}`, `{"o": "x", "s": "y"}`,
				`{"p": 99999999999999999}`, `{"p": -99999999999999999}`},
		},
		// A union reports the problem of the one option whose type matched but
		// failed a check, and "Invalid input" when no option or several did.
		zodtest.Case{
			JS: `z.union([z.string().trim().max(3), z.number().min(1).max(5), z.array(z.string()).min(2), z.object({ a: z.string().email() }), z.literal("long-literal")])`,
			Go: v.Union(v.String().Trim().Max(3), v.Number().Min(1).Max(5), v.Array(v.String()).Min(2),
				v.Object(v.Field{Name: "a", Schema: v.String().Email()}), v.Literal("long-literal")),
			Inputs: []string{`" ab "`, `"abcd"`, `"long-literal"`, `3`, `0`, `9`, `true`, `null`, `[]`, `["a"]`, `["a", 1]`, `["a", "b"]`,
				`{"a": "x"}`, `{"a": "a@b.co"}`, `{}`},
		},
		zodtest.Case{
			JS:     `z.object({ u: z.union([z.string().min(5), z.string().max(1), z.number()]), w: z.union([z.string().url(), z.number().int()]).optional() })`,
			Go:     v.Object(v.Field{Name: "u", Schema: v.Union(v.String().Min(5), v.String().Max(1), v.Number())}, v.Field{Name: "w", Schema: v.Optional(v.Union(v.URL(v.String()), v.Number().Int()))}),
			Inputs: []string{`{"u": "abc"}`, `{"u": "abcdef"}`, `{"u": "a"}`, `{"u": 1, "w": "nope"}`, `{"u": 1, "w": 1.5}`, `{"u": 1, "w": "https://x.co"}`, `{"u": false}`},
		},
		zodtest.Case{
			JS:     `z.array(z.object({ t: z.enum(["A", "B"]), on: z.boolean() }))`,
			Go:     v.Array(v.Object(v.Field{Name: "t", Schema: v.Enum("A", "B")}, v.Field{Name: "on", Schema: v.Bool()})),
			Inputs: []string{`{}`, `null`, `[]`, `[{"t": "C"}]`, `[{"t": "A"}]`, `[{"t": "A", "on": true}, {"t": "B", "on": 1}]`},
		},
	)
}
