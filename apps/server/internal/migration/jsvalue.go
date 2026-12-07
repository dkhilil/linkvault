package migration

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/hankeybannister/linkvault/apps/server/internal/js"
)

// The importers read files users made with other tools, so they took any
// JSON and ran into JavaScript's rules where a value wasn't what they
// expected: a missing property is undefined, `x?.trim()` skips null and
// undefined but throws on a number, `a || b` goes by truthiness. What such
// an error did (skip the link, stop the import, fail the request) is part of
// what they answered, so the values here follow those rules.
//
// Values are nil (null), undefined, bool, float64, string, []any and object.
// Strings are WTF-8: a lone surrogate escape such as "\ud83d" stays a
// surrogate as in JavaScript, which shortenText leaves out at the end of a
// text and the database refuses anywhere else.

type undefinedType struct{}

// undefined is what reading a property an object doesn't have gives.
var undefined any = undefinedType{}

// object is a parsed JSON object.
type object map[string]any

// errType is a TypeError the controllers threw.
type errType struct{ message string }

func (e errType) Error() string { return "TypeError: " + e.message }

func typeError(message string) error { return errType{message} }

// get is v[key] for the properties the importers read: an object's own
// properties, and the length of arrays and strings.
func get(v any, key string) (any, error) {
	switch v := v.(type) {
	case nil, undefinedType:
		return nil, typeError("Cannot read properties of " + jsString(v) + " (reading '" + key + "')")
	case object:
		if value, ok := v[key]; ok {
			return value, nil
		}
	case []any:
		if key == "length" {
			return float64(len(v)), nil
		}
	case string:
		if key == "length" {
			return float64(utf16Len(v)), nil
		}
	}
	return undefined, nil
}

// at is v[0], v[1]...
func at(v any, i int) (any, error) {
	switch v := v.(type) {
	case nil, undefinedType:
		return nil, typeError("Cannot read properties of " + jsString(v) + " (reading '" + strconv.Itoa(i) + "')")
	case object:
		return get(v, strconv.Itoa(i))
	case []any:
		if i < len(v) {
			return v[i], nil
		}
	case string:
		units := utf16Units(v)
		if i < len(units) {
			return unitsString(units[i : i+1]), nil
		}
	}
	return undefined, nil
}

// truthy is JavaScript's Boolean(v).
func truthy(v any) bool {
	switch v := v.(type) {
	case nil, undefinedType:
		return false
	case bool:
		return v
	case float64:
		return v != 0 && !math.IsNaN(v)
	case string:
		return v != ""
	}
	return true
}

// optionalTrim is v?.trim(): undefined for null and undefined.
func optionalTrim(v any) (any, error) {
	switch v := v.(type) {
	case nil, undefinedType:
		return undefined, nil
	case string:
		return jsTrim(v), nil
	}
	return nil, typeError("trim is not a function")
}

// trim is v.trim().
func trim(v any) (string, error) {
	switch v := v.(type) {
	case nil, undefinedType:
		return "", typeError("Cannot read properties of " + jsString(v) + " (reading 'trim')")
	case string:
		return jsTrim(v), nil
	}
	return "", typeError("trim is not a function")
}

// shorten is shortenText of packages/lib/shortenText.ts on a string or
// undefined.
func shorten(v any, length int) any {
	if s, ok := v.(string); ok {
		return shortenText(s, length)
	}
	return undefined
}

// shortenText cuts s to at most length UTF-16 units, like .slice(0,
// length), and leaves out a first half of a surrogate pair at the end: a
// character the cut went through, or a lone one the text ended with.
func shortenText(s string, length int) string {
	units, end, lastSize := 0, 0, 0
	lastHigh := false
	for end < len(s) {
		r, size := decodeWTF8(s[end:])
		n := 1
		if r > 0xFFFF {
			n = 2
		}
		if units+n > length {
			if units < length {
				// The cut goes through a pair and keeps its first half,
				// which is then left out.
				return s[:end]
			}
			break
		}
		units += n
		end += size
		lastSize = size
		lastHigh = r >= 0xD800 && r <= 0xDBFF
	}
	if lastHigh {
		end -= lastSize
	}
	return s[:end]
}

// stringOr is `v || alternative` for a string or undefined v.
func stringOr(v any, alternative string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return alternative
}

// optionalString is a Prisma String field given v: nil leaves the field
// out (undefined), so the column default applies; a value that isn't a
// string is refused, as Prisma's validation did.
func optionalString(v any, field string) (*string, error) {
	switch v := v.(type) {
	case undefinedType:
		return nil, nil
	case string:
		return &v, nil
	}
	return nil, errors.New("Invalid value for argument `" + field + "`: expected a string")
}

// toNumber is JavaScript's Number(v).
func toNumber(v any) float64 {
	switch v := v.(type) {
	case nil:
		return 0
	case bool:
		if v {
			return 1
		}
		return 0
	case float64:
		return v
	case string:
		return js.Number(v)
	case []any:
		return js.Number(jsString(v))
	}
	return math.NaN()
}

// add is a + b.
func add(a, b any) any {
	stringy := func(v any) bool {
		switch v.(type) {
		case string, []any, object:
			return true
		}
		return false
	}
	if stringy(a) || stringy(b) {
		return jsString(a) + jsString(b)
	}
	return toNumber(a) + toNumber(b)
}

// jsString is String(v).
func jsString(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case undefinedType:
		return "undefined"
	case bool:
		if v {
			return "true"
		}
		return "false"
	case float64:
		return numberString(v)
	case string:
		return v
	case []any:
		parts := make([]string, len(v))
		for i, item := range v {
			if item != nil && item != undefined {
				parts[i] = jsString(item)
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

// numberString is Number.prototype.toString() in base 10.
func numberString(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		return "0"
	}
	sign := ""
	if f < 0 {
		sign = "-"
		f = -f
	}
	// The shortest digits that read back as f, and where the point goes.
	e := strconv.FormatFloat(f, 'e', -1, 64)
	mantissa, exponent, _ := strings.Cut(e, "e")
	digits := strings.Replace(mantissa, ".", "", 1)
	n, _ := strconv.Atoi(exponent)
	n++
	k := len(digits)
	switch {
	case k <= n && n <= 21:
		return sign + digits + strings.Repeat("0", n-k)
	case 0 < n && n <= 21:
		return sign + digits[:n] + "." + digits[n:]
	case -6 < n && n <= 0:
		return sign + "0." + strings.Repeat("0", -n) + digits
	}
	exp := "e+"
	if n-1 < 0 {
		exp = "e-"
	}
	frac := ""
	if k > 1 {
		frac = "." + digits[1:]
	}
	return sign + digits[:1] + frac + exp + strconv.Itoa(abs(n-1))
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// jsTrim is String.prototype.trim.
func jsTrim(s string) string {
	start := 0
	for start < len(s) {
		r, size := decodeWTF8(s[start:])
		if !js.IsSpace(r) {
			break
		}
		start += size
	}
	end := len(s)
	for end > start {
		r, size := lastWTF8(s[start:end])
		if !js.IsSpace(r) {
			break
		}
		end -= size
	}
	return s[start:end]
}

// decodeWTF8 is utf8.DecodeRuneInString that also reads surrogates.
func decodeWTF8(s string) (rune, int) {
	if len(s) >= 3 && s[0] == 0xED && s[1] >= 0xA0 && s[1] <= 0xBF && s[2] >= 0x80 && s[2] <= 0xBF {
		return 0xD000 | rune(s[1]&0x3F)<<6 | rune(s[2]&0x3F), 3
	}
	return utf8.DecodeRuneInString(s)
}

// lastWTF8 is utf8.DecodeLastRuneInString that also reads surrogates.
func lastWTF8(s string) (rune, int) {
	if n := len(s); n >= 3 {
		if r, size := decodeWTF8(s[n-3:]); size == 3 && r >= 0xD800 && r <= 0xDFFF {
			return r, 3
		}
	}
	return utf8.DecodeLastRuneInString(s)
}

// appendWTF8 appends r, which may be a surrogate.
func appendWTF8(b []byte, r rune) []byte {
	if r >= 0xD800 && r <= 0xDFFF {
		return append(b, 0xED, byte(0x80|(r>>6)&0x3F), byte(0x80|r&0x3F))
	}
	return utf8.AppendRune(b, r)
}

// utf16Units is s as JavaScript holds it.
func utf16Units(s string) []uint16 {
	units := make([]uint16, 0, len(s))
	for i := 0; i < len(s); {
		r, size := decodeWTF8(s[i:])
		i += size
		if r > 0xFFFF {
			r -= 0x10000
			units = append(units, uint16(0xD800+(r>>10)), uint16(0xDC00+(r&0x3FF)))
		} else {
			units = append(units, uint16(r))
		}
	}
	return units
}

func utf16Len(s string) int {
	n := 0
	for i := 0; i < len(s); {
		r, size := decodeWTF8(s[i:])
		i += size
		n++
		if r > 0xFFFF {
			n++
		}
	}
	return n
}

// unitsString turns UTF-16 units back into WTF-8, pairing surrogates.
func unitsString(units []uint16) string {
	b := make([]byte, 0, len(units))
	for i := 0; i < len(units); i++ {
		u := rune(units[i])
		if u >= 0xD800 && u <= 0xDBFF && i+1 < len(units) && units[i+1] >= 0xDC00 && units[i+1] <= 0xDFFF {
			b = utf8.AppendRune(b, 0x10000+(u-0xD800)<<10+(rune(units[i+1])-0xDC00))
			i++
			continue
		}
		b = appendWTF8(b, u)
	}
	return string(b)
}

// decodeUTF8 is Buffer.toString("utf8"): every invalid sequence (the
// longest start of a valid one, or a single byte) becomes U+FFFD, as the
// WHATWG decoder does.
func decodeUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	out := make([]byte, 0, len(b)+8)
	for i := 0; i < len(b); {
		c := b[i]
		if c < 0x80 {
			out = append(out, c)
			i++
			continue
		}
		need, lower, upper := 0, byte(0x80), byte(0xBF)
		switch {
		case c >= 0xC2 && c <= 0xDF:
			need = 1
		case c >= 0xE0 && c <= 0xEF:
			need = 2
			if c == 0xE0 {
				lower = 0xA0
			} else if c == 0xED {
				upper = 0x9F
			}
		case c >= 0xF0 && c <= 0xF4:
			need = 3
			if c == 0xF0 {
				lower = 0x90
			} else if c == 0xF4 {
				upper = 0x8F
			}
		default:
			out = utf8.AppendRune(out, utf8.RuneError)
			i++
			continue
		}
		j := i + 1
		for range need {
			if j >= len(b) || b[j] < lower || b[j] > upper {
				break
			}
			lower, upper = 0x80, 0xBF
			j++
		}
		if j-i == need+1 {
			out = append(out, b[i:j]...)
		} else {
			out = utf8.AppendRune(out, utf8.RuneError)
		}
		i = j
	}
	return string(out)
}

// maxJSONDepth bounds nesting, which V8 parses to any depth: deeper input
// is answered like JSON that doesn't parse rather than risking the stack.
const maxJSONDepth = 10000

var errSyntax = errors.New("SyntaxError: invalid JSON")

// parseJSON is JSON.parse(text).
func parseJSON(text string) (any, error) {
	p := jsonParser{s: text}
	p.space()
	v, err := p.value(0)
	if err != nil {
		return nil, err
	}
	p.space()
	if p.i != len(p.s) {
		return nil, errSyntax
	}
	return v, nil
}

type jsonParser struct {
	s string
	i int
}

func (p *jsonParser) space() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

func (p *jsonParser) literal(word string, v any) (any, error) {
	if !strings.HasPrefix(p.s[p.i:], word) {
		return nil, errSyntax
	}
	p.i += len(word)
	return v, nil
}

func (p *jsonParser) value(depth int) (any, error) {
	if depth > maxJSONDepth || p.i >= len(p.s) {
		return nil, errSyntax
	}
	switch c := p.s[p.i]; {
	case c == '{':
		p.i++
		obj := object{}
		p.space()
		if p.i < len(p.s) && p.s[p.i] == '}' {
			p.i++
			return obj, nil
		}
		for {
			p.space()
			if p.i >= len(p.s) || p.s[p.i] != '"' {
				return nil, errSyntax
			}
			key, err := p.str()
			if err != nil {
				return nil, err
			}
			p.space()
			if p.i >= len(p.s) || p.s[p.i] != ':' {
				return nil, errSyntax
			}
			p.i++
			p.space()
			v, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			obj[key] = v
			p.space()
			if p.i >= len(p.s) {
				return nil, errSyntax
			}
			if p.s[p.i] == '}' {
				p.i++
				return obj, nil
			}
			if p.s[p.i] != ',' {
				return nil, errSyntax
			}
			p.i++
		}
	case c == '[':
		p.i++
		arr := []any{}
		p.space()
		if p.i < len(p.s) && p.s[p.i] == ']' {
			p.i++
			return arr, nil
		}
		for {
			p.space()
			v, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
			p.space()
			if p.i >= len(p.s) {
				return nil, errSyntax
			}
			if p.s[p.i] == ']' {
				p.i++
				return arr, nil
			}
			if p.s[p.i] != ',' {
				return nil, errSyntax
			}
			p.i++
		}
	case c == '"':
		return p.str()
	case c == 't':
		return p.literal("true", true)
	case c == 'f':
		return p.literal("false", false)
	case c == 'n':
		return p.literal("null", nil)
	case c == '-' || c >= '0' && c <= '9':
		return p.number()
	}
	return nil, errSyntax
}

func (p *jsonParser) number() (any, error) {
	start := p.i
	digits := func() int {
		n := 0
		for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
			p.i++
			n++
		}
		return n
	}
	if p.s[p.i] == '-' {
		p.i++
	}
	if p.i < len(p.s) && p.s[p.i] == '0' {
		p.i++
	} else if digits() == 0 {
		return nil, errSyntax
	}
	if p.i < len(p.s) && p.s[p.i] == '.' {
		p.i++
		if digits() == 0 {
			return nil, errSyntax
		}
	}
	if p.i < len(p.s) && (p.s[p.i] == 'e' || p.s[p.i] == 'E') {
		p.i++
		if p.i < len(p.s) && (p.s[p.i] == '+' || p.s[p.i] == '-') {
			p.i++
		}
		if digits() == 0 {
			return nil, errSyntax
		}
	}
	// Out of range reads as ±Infinity or 0, as in JavaScript.
	f, _ := strconv.ParseFloat(p.s[start:p.i], 64)
	return f, nil
}

func (p *jsonParser) str() (string, error) {
	p.i++ // the opening quote
	start := p.i
	for p.i < len(p.s) && p.s[p.i] != '"' && p.s[p.i] != '\\' && p.s[p.i] >= 0x20 {
		p.i++
	}
	if p.i < len(p.s) && p.s[p.i] == '"' {
		p.i++
		return p.s[start : p.i-1], nil
	}
	b := []byte(p.s[start:p.i])
	for {
		if p.i >= len(p.s) {
			return "", errSyntax
		}
		c := p.s[p.i]
		switch {
		case c == '"':
			p.i++
			return string(b), nil
		case c < 0x20:
			return "", errSyntax
		case c != '\\':
			b = append(b, c)
			p.i++
			continue
		}
		p.i++
		if p.i >= len(p.s) {
			return "", errSyntax
		}
		e := p.s[p.i]
		p.i++
		switch e {
		case '"', '\\', '/':
			b = append(b, e)
		case 'b':
			b = append(b, '\b')
		case 'f':
			b = append(b, '\f')
		case 'n':
			b = append(b, '\n')
		case 'r':
			b = append(b, '\r')
		case 't':
			b = append(b, '\t')
		case 'u':
			u, ok := p.hex4()
			if !ok {
				return "", errSyntax
			}
			if u >= 0xD800 && u <= 0xDBFF && strings.HasPrefix(p.s[p.i:], `\u`) {
				save := p.i
				p.i += 2
				if low, ok := p.hex4(); ok && low >= 0xDC00 && low <= 0xDFFF {
					b = utf8.AppendRune(b, 0x10000+(u-0xD800)<<10+(low-0xDC00))
					continue
				}
				p.i = save
			}
			b = appendWTF8(b, u)
		default:
			return "", errSyntax
		}
	}
}

func (p *jsonParser) hex4() (rune, bool) {
	if p.i+4 > len(p.s) {
		return 0, false
	}
	n, err := strconv.ParseUint(p.s[p.i:p.i+4], 16, 32)
	if err != nil {
		return 0, false
	}
	p.i += 4
	return rune(n), true
}
