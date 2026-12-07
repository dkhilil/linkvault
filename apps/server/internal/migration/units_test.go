package migration

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// testdata/js.json holds what papaparse 5, himalaya 1 and Number#toString
// gave in Node for the same inputs.
type jsFixtures struct {
	CSV []struct {
		Input string
		Rows  []map[string]any
	}
	HTML []struct {
		Input string
		Nodes []any
	}
	Numbers []struct {
		N float64
		S string
	}
}

func loadFixtures(t *testing.T) jsFixtures {
	t.Helper()
	raw, err := os.ReadFile("testdata/js.json")
	if err != nil {
		t.Fatal(err)
	}
	var f jsFixtures
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

// roundTrip is v as encoding/json reads it back.
func roundTrip(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	json.Unmarshal(raw, &out)
	return out
}

func TestParseCSVLikePapaparse(t *testing.T) {
	for _, c := range loadFixtures(t).CSV {
		rows := []map[string]any{}
		for _, row := range parseCSV(c.Input) {
			rows = append(rows, map[string]any(row))
		}
		if got, want := roundTrip(t, rows), roundTrip(t, c.Rows); !reflect.DeepEqual(got, want) {
			t.Errorf("%q:\n got %v\nwant %v", c.Input, got, want)
		}
	}
}

func TestHimalayaParse(t *testing.T) {
	var shape func(nodes []*hNode) []any
	shape = func(nodes []*hNode) []any {
		out := []any{}
		for _, n := range nodes {
			if n.kind != "element" {
				node := map[string]any{"type": n.kind}
				if n.kind != "tag-end" {
					node["content"] = n.content
				}
				out = append(out, node)
				continue
			}
			attrs := []any{}
			for _, a := range n.attrs {
				var value any
				if a.value != nil {
					value = *a.value
				}
				attrs = append(attrs, map[string]any{"key": a.key, "value": value})
			}
			out = append(out, map[string]any{"type": "element", "tagName": n.tagName, "attributes": attrs, "children": shape(n.children)})
		}
		return out
	}
	for _, c := range loadFixtures(t).HTML {
		nodes, err := himalayaParse(c.Input)
		if err != nil {
			t.Errorf("%q: %v", c.Input, err)
			continue
		}
		if got, want := roundTrip(t, shape(nodes)), roundTrip(t, c.Nodes); !reflect.DeepEqual(got, want) {
			t.Errorf("%q:\n got %v\nwant %v", c.Input, got, want)
		}
	}
}

func TestNumberString(t *testing.T) {
	for _, c := range loadFixtures(t).Numbers {
		equal(t, c.S, numberString(c.N), c.S)
	}
}

func TestShortenText(t *testing.T) {
	high := string(appendWTF8(nil, 0xD83D))
	for _, c := range []struct {
		in     string
		length int
		want   string
	}{
		{"abc", 2, "ab"},
		{"abc", 5, "abc"},
		{"a😀b", 2, "a"},  // through the pair
		{"a😀b", 3, "a😀"}, // after it
		{"half " + high, 254, "half "},
		{high + "😀", 2, high}, // a lone first half kept, the cut one left out
		{high + "x", 1, ""},
		{"日本語", 2, "日本"},
	} {
		equal(t, c.in, shortenText(c.in, c.length), c.want)
	}
}

func TestParseJSON(t *testing.T) {
	v, err := parseJSON(`{"a":"x\ud83d","b":"\ud83d\ude00","c":[1e400,-0,null,true],"a":"last"}`)
	if err != nil {
		t.Fatal(err)
	}
	obj := v.(object)
	equal(t, "duplicate key", obj["a"], any("last"))
	equal(t, "pair", obj["b"], any("😀"))
	equal(t, "length", utf16Len(jsString(obj["c"])), len("Infinity,0,,true"))

	v, _ = parseJSON(`"x\ud83dy"`)
	equal(t, "lone surrogate", utf16Units(v.(string)), []uint16{'x', 0xD83D, 'y'})

	for _, bad := range []string{"", "{", `{"a":1,}`, "[1,]", "01", `"\x"`, "\"a\nb\"", "1 2", "nul", "\uFEFF{}"} {
		if _, err := parseJSON(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestDecodeUTF8(t *testing.T) {
	// Each invalid sequence, as long as it started out valid, is one U+FFFD.
	equal(t, "truncated", decodeUTF8([]byte{'a', 0xE2, 0x82, 'b'}), "a\uFFFDb")
	equal(t, "surrogate", decodeUTF8([]byte{0xED, 0xA0, 0x80}), "\uFFFD\uFFFD\uFFFD")
	equal(t, "valid", decodeUTF8([]byte("ok ✓")), "ok ✓")
}
