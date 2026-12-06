package search

import (
	"math"
	"reflect"
	"testing"
	"time"
)

// Expected tokens are what parseSearchTokens (the former
// apps/web/lib/api/searchQueryBuilder.ts) returned for the same input.
func TestParseTokens(t *testing.T) {
	g := func(v string) Token { return Token{Field: General, Value: v} }
	cases := []struct {
		query string
		want  []Token
	}{
		{"", []Token{g("")}},
		{" ", []Token{g(""), g("")}},
		{"a  b", []Token{g("a"), g(""), g("b")}},
		{"hello world", []Token{g("hello"), g("world")}},
		{`"quoted phrase" x`, []Token{g("quoted phrase"), g("x")}},
		{"'single' q", []Token{g("single"), g("q")}},
		{`a"b c"d`, []Token{g("ab cd")}},
		{`\"alice@example.com\"`, []Token{g(`"alice@example.com"`)}},
		{"it's a test", []Token{g("its a test")}},
		{`""`, []Token{g("")}},
		{`x "" y`, []Token{g("x"), g(""), g("y")}},
		{`unterminated "quote here`, []Token{g("unterminated"), g("quote here")}},
		{`a\ b`, []Token{g("a b")}},
		{`a\\b`, []Token{g(`a\b`)}},
		{`trail\`, []Token{g(`trail\`)}},
		{"line\nbreak", []Token{g("linebreak")}},
		{"cr\r\u2028x", []Token{g("crx")}},
		{"back\\\nslash", []Token{g(`back\slash`)}},
		{"tab\tx", []Token{g("tab\tx")}},
		{`emoji 😀 \😀`, []Token{g("emoji"), g("😀"), g("😀")}},
		{"name:foo", []Token{{"name", "foo", false}}},
		{"!name:foo", []Token{{"name", "foo", true}}},
		{"name:a:b", []Token{{"name", "a:b", false}}},
		{"!foo", []Token{g("!foo")}},
		{"!", []Token{g("!")}},
		{"!!name:x", []Token{g("!!name:x")}},
		{"name:", []Token{g("name:")}},
		{"url:", []Token{g("url:")}},
		{"!name:", []Token{{General, "name:", true}}},
		{"NAME:Foo", []Token{g("NAME:Foo")}},
		{`tag:"two words"`, []Token{{"tag", "two words", false}}},
		{`tag:x\ y`, []Token{{"tag", "x y", false}}},
		{"url:https://x.y", []Token{{"url", "https://x.y", false}}},
		{"pinned:true public:true", []Token{{"pinned", "true", false}, {"public", "true", false}}},
		{"before:2024-01-01 after:2023-01-01", []Token{{"before", "2024-01-01", false}, {"after", "2023-01-01", false}}},
		{"collection:Work type:pdf description:x", []Token{{"collection", "Work", false}, {"type", "pdf", false}, {"description", "x", false}}},
		{"!tag:a !pinned:false", []Token{{"tag", "a", true}, {"pinned", "false", true}}},
	}
	for _, c := range cases {
		if got := ParseTokens(c.query, 0); !reflect.DeepEqual(got, c.want) {
			t.Errorf("ParseTokens(%q) = %v, want %v", c.query, got, c.want)
		}
	}
}

// SEARCH_FILTER_LIMIT keeps the general tokens, then the first filters, as
// Array.prototype.slice(0, limit) did.
func TestParseTokensFilterLimit(t *testing.T) {
	const query = "a name:x tag:y b url:z !public:true"
	a, b := Token{General, "a", false}, Token{General, "b", false}
	name, tag, url := Token{"name", "x", false}, Token{"tag", "y", false}, Token{"url", "z", false}
	public := Token{"public", "true", true}
	cases := []struct {
		limit float64
		want  []Token
	}{
		{math.NaN(), []Token{a, name, tag, b, url, public}},
		{0, []Token{a, name, tag, b, url, public}},
		{2, []Token{a, b, name, tag}},
		{1.5, []Token{a, b, name}},
		{-1, []Token{a, b, name, tag, url}},
		{10, []Token{a, b, name, tag, url, public}},
		{math.Inf(1), []Token{a, b, name, tag, url, public}},
		{math.Inf(-1), []Token{a, b}},
	}
	for _, c := range cases {
		if got := ParseTokens(query, c.limit); !reflect.DeepEqual(got, c.want) {
			t.Errorf("limit %v: got %v, want %v", c.limit, got, c.want)
		}
	}
}

func TestLiteral(t *testing.T) {
	for token, want := range map[string]bool{
		"rust": false, "café": false, "日本": false, "100": false, "😀": false, "x²": false,
		"c++": true, "100%": true, "%41": true, "#1": true, "wikipedia.org": true, "&": true,
		"a_b": true, `a\b`: true, "{x}": true, "~": true, "`": true, "@": true,
	} {
		if got := Literal(token); got != want {
			t.Errorf("Literal(%q) = %v", token, got)
		}
	}
}

// Expected times are Date.parse in Node, with TZ=Europe/Riga for the local
// ones (UTC+2 in March).
func TestParseDate(t *testing.T) {
	riga := time.FixedZone("EET", 2*3600)
	cases := map[string]int64{
		"2024":                          1704067200000,
		"2024-03":                       1709251200000,
		"2024-03-05":                    1709596800000,
		"2024-03-05Z":                   1709596800000,
		"2024-03-05T10:20":              1709626800000,
		"2024-03-05T10:20:30":           1709626830000,
		"2024-03-05T10:20:30.123":       1709626830123,
		"2024-03-05T10:20:30.1234567":   1709626830123,
		"2024-03-05T10:20:30.5Z":        1709634030500,
		"2024-03-05T10:20:30Z":          1709634030000,
		"2024-03-05T10:20Z":             1709634000000,
		"2024-03-05t10:20z":             1709634000000,
		"2024-03-05T10:20:30+02:00":     1709626830000,
		"2024-03-05T10:20:30-0530":      1709653830000,
		"2024-03-05T10:20+0100":         1709630400000,
		"2024-03-05T10:20:30.123+05:30": 1709614230123,
		"2024-03-05 10:20":              1709626800000,
		"2024-03-05 10:20:30Z":          1709634030000,
		"2024-03-05 10:20:30.5":         1709626830500,
		"2024-03-05T24:00":              1709676000000,
		"2024-02-30":                    1709251200000,
		"2024-02-31":                    1709337600000,
		"0000-01-01":                    -62167219200000,
	}
	for s, want := range cases {
		got, ok := parseDate(s, riga)
		if !ok || got.UnixMilli() != want {
			t.Errorf("parseDate(%q) = %v %v, want %d", s, got.UnixMilli(), ok, want)
		}
	}
	// NaN in Node, or free-form text V8 guesses at, which isn't ported.
	for _, s := range []string{"", "yesterday", "1700000000", "20240305", "2024-13-01", "2024-00-10",
		"2024-03-05T10", "2024-03-05T24:00:01", "2024-03-05T10:20:60", "2024-03-05T25:00",
		"2024-03-05T10:20:30.Z", "2024-03-05T10:20:30+02", "2024-03-05T10:20:30 +02:00",
		"March 5, 2024", "2024/03/05"} {
		if got, ok := parseDate(s, riga); ok {
			t.Errorf("parseDate(%q) = %v, want invalid", s, got)
		}
	}
}
