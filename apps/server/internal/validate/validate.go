// Package validate checks request bodies against schemas built like the zod
// (v4) schemas of packages/lib/schemaValidation.ts, and words the first
// problem the way the Next.js routes did:
//
//	Error: <zod message> [<path joined by ", ">]
//
// API clients show these messages to users as is, so they must stay word for
// word what zod says; zodtest compares them against the real schemas.
//
// Parsed values use plain Go types: string, float64, bool, []any and
// map[string]any (holding only the schema's keys), nil for JSON null.
package validate

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Schema checks one value. present is false for a missing object key, which
// zod sees as undefined.
type Schema interface {
	parse(v any, present bool, path []any) (any, *Issue)
}

// Issue is a problem found at a path, like a zod issue.
type Issue struct {
	Message string
	Path    []any
	// check marks a failed check (size, format, pattern) after the type
	// matched: zod's issues with continue: true, which a union tells apart
	// from the type mismatches that abort.
	check bool
}

// Error words the issue like the Next.js routes.
func (i *Issue) Error() string {
	parts := make([]string, len(i.Path))
	for n, p := range i.Path {
		parts[n] = fmt.Sprint(p)
	}
	return fmt.Sprintf("Error: %s [%s]", i.Message, strings.Join(parts, ", "))
}

// Parse checks body against s. It returns the parsed value, or the message
// of the first problem.
func Parse(s Schema, body any) (any, string) {
	v, issue := s.parse(body, true, nil)
	if issue != nil {
		return nil, issue.Error()
	}
	return v, ""
}

func fail(message string, path []any) *Issue {
	return &Issue{Message: message, Path: append([]any(nil), path...)}
}

// checkFailed is fail for a failed check, which doesn't abort.
func checkFailed(message string, path []any) *Issue {
	issue := fail(message, path)
	issue.check = true
	return issue
}

func expected(want string, v any, present bool, path []any) *Issue {
	received := "undefined"
	if present {
		received = TypeName(v)
	}
	return fail("Invalid input: expected "+want+", received "+received, path)
}

// TypeName names the type of a decoded JSON value the way zod does.
func TypeName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case json.Number, float64:
		return "number"
	case bool:
		return "boolean"
	}
	return "unknown"
}

// ---- Strings

type stringOp struct {
	kind    string // trim, lower, min, max, email, regex
	n       int
	re      *regexp.Regexp
	pattern string
}

// StringSchema is z.string() with its checks and transforms, applied in the
// order they were added, as zod does.
type StringSchema struct{ ops []stringOp }

func String() *StringSchema { return &StringSchema{} }

func (s *StringSchema) with(op stringOp) *StringSchema {
	return &StringSchema{ops: append(append([]stringOp(nil), s.ops...), op)}
}

func (s *StringSchema) Trim() *StringSchema     { return s.with(stringOp{kind: "trim"}) }
func (s *StringSchema) Lower() *StringSchema    { return s.with(stringOp{kind: "lower"}) }
func (s *StringSchema) Min(n int) *StringSchema { return s.with(stringOp{kind: "min", n: n}) }
func (s *StringSchema) Max(n int) *StringSchema { return s.with(stringOp{kind: "max", n: n}) }
func (s *StringSchema) Email() *StringSchema    { return s.with(stringOp{kind: "email"}) }

// Regex adds .regex(); pattern is the JavaScript source shown in the message,
// like /^[a-z]+$/, and must also be a valid Go (RE2) pattern between the
// slashes.
func (s *StringSchema) Regex(pattern string) *StringSchema {
	body := strings.TrimPrefix(pattern[:strings.LastIndex(pattern, "/")], "/")
	return s.with(stringOp{kind: "regex", re: regexp.MustCompile(body), pattern: pattern})
}

// zod 4's default email pattern (zod/v4/core/regexes.js).
var emailPattern = regexp.MustCompile(`^(?:[A-Za-z0-9_'+\-]+\.)*[A-Za-z0-9_'+\-]*[A-Za-z0-9_+-]@(?:[A-Za-z0-9][A-Za-z0-9\-]*\.)+[A-Za-z]{2,}$`)

func (s *StringSchema) parse(v any, present bool, path []any) (any, *Issue) {
	str, ok := v.(string)
	if !ok {
		return nil, expected("string", v, present, path)
	}
	for _, op := range s.ops {
		switch op.kind {
		case "trim":
			// JavaScript's trim, which zod uses, strips the same white space as Go's.
			str = strings.TrimSpace(str)
		case "lower":
			str = strings.ToLower(str)
		case "min":
			// zod counts code points, not UTF-16 units like JavaScript's length.
			if utf8.RuneCountInString(str) < op.n {
				return nil, checkFailed(fmt.Sprintf("Too small: expected string to have >=%d characters", op.n), path)
			}
		case "max":
			if utf8.RuneCountInString(str) > op.n {
				return nil, checkFailed(fmt.Sprintf("Too big: expected string to have <=%d characters", op.n), path)
			}
		case "email":
			if !emailPattern.MatchString(str) {
				return nil, checkFailed("Invalid email address", path)
			}
		case "regex":
			if !op.re.MatchString(str) {
				return nil, checkFailed("Invalid string: must match pattern "+op.pattern, path)
			}
		}
	}
	return str, nil
}

// ---- Numbers

// NumberSchema is z.number(), optionally .int(), .min() and .max().
type NumberSchema struct {
	int      bool
	min, max *float64
}

func Number() *NumberSchema { return &NumberSchema{} }

func (s *NumberSchema) Int() *NumberSchema {
	c := *s
	c.int = true
	return &c
}

func (s *NumberSchema) Min(n float64) *NumberSchema {
	c := *s
	c.min = &n
	return &c
}

func (s *NumberSchema) Max(n float64) *NumberSchema {
	c := *s
	c.max = &n
	return &c
}

const maxSafeInteger = 1<<53 - 1

// ToFloat reads a decoded JSON number.
func ToFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case json.Number:
		f, err := strconv.ParseFloat(string(n), 64)
		return f, err == nil || math.IsInf(f, 0)
	}
	return 0, false
}

func (s *NumberSchema) parse(v any, present bool, path []any) (any, *Issue) {
	n, ok := ToFloat(v)
	if !ok || math.IsInf(n, 0) {
		return nil, expected("number", v, present, path)
	}
	kind := "number"
	if s.int {
		kind = "int"
		if n != math.Trunc(n) {
			return nil, expected("int", v, present, path)
		}
		if n > maxSafeInteger {
			return nil, checkFailed(fmt.Sprintf("Too big: expected int to be <=%d", int64(maxSafeInteger)), path)
		}
		if n < -maxSafeInteger {
			return nil, checkFailed(fmt.Sprintf("Too small: expected int to be >=%d", int64(-maxSafeInteger)), path)
		}
	}
	if s.min != nil && n < *s.min {
		return nil, checkFailed(fmt.Sprintf("Too small: expected %s to be >=%s", kind, formatNumber(*s.min)), path)
	}
	if s.max != nil && n > *s.max {
		return nil, checkFailed(fmt.Sprintf("Too big: expected %s to be <=%s", kind, formatNumber(*s.max)), path)
	}
	return n, nil
}

func formatNumber(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }

// ---- Booleans, enums and literals

type boolSchema struct{}

func Bool() Schema { return boolSchema{} }

func (boolSchema) parse(v any, present bool, path []any) (any, *Issue) {
	b, ok := v.(bool)
	if !ok {
		return nil, expected("boolean", v, present, path)
	}
	return b, nil
}

type enumSchema struct{ values []string }

// Enum is z.enum() of strings, like the Prisma enums.
func Enum(values ...string) Schema { return enumSchema{values: values} }

func (s enumSchema) parse(v any, present bool, path []any) (any, *Issue) {
	str, _ := v.(string)
	for _, want := range s.values {
		if v == any(want) {
			return str, nil
		}
	}
	quoted := make([]string, len(s.values))
	for i, want := range s.values {
		quoted[i] = strconv.Quote(want)
	}
	if len(quoted) == 1 {
		return nil, fail("Invalid input: expected "+quoted[0], path)
	}
	return nil, fail("Invalid option: expected one of "+strings.Join(quoted, "|"), path)
}

type literalSchema struct{ value string }

// Literal is z.literal() of a string.
func Literal(value string) Schema { return literalSchema{value: value} }

func (s literalSchema) parse(v any, present bool, path []any) (any, *Issue) {
	if v != any(s.value) {
		return nil, fail("Invalid input: expected "+strconv.Quote(s.value), path)
	}
	return s.value, nil
}

// ---- Arrays

// ArraySchema is z.array(), optionally .min() and .max().
type ArraySchema struct {
	item     Schema
	min, max int // -1 means no limit
}

func Array(item Schema) *ArraySchema { return &ArraySchema{item: item, min: -1, max: -1} }

func (s *ArraySchema) Min(n int) *ArraySchema {
	c := *s
	c.min = n
	return &c
}

func (s *ArraySchema) Max(n int) *ArraySchema {
	c := *s
	c.max = n
	return &c
}

func (s *ArraySchema) parse(v any, present bool, path []any) (any, *Issue) {
	items, ok := v.([]any)
	if !ok {
		return nil, expected("array", v, present, path)
	}
	// zod reports only the size when there are too many items, and the items'
	// problems before too few of them.
	if s.max >= 0 && len(items) > s.max {
		return nil, checkFailed(fmt.Sprintf("Too big: expected array to have <=%d items", s.max), path)
	}
	out := make([]any, len(items))
	for i, item := range items {
		parsed, issue := s.item.parse(item, true, append(path, i))
		if issue != nil {
			return nil, issue
		}
		out[i] = parsed
	}
	if s.min >= 0 && len(items) < s.min {
		return nil, checkFailed(fmt.Sprintf("Too small: expected array to have >=%d items", s.min), path)
	}
	return out, nil
}

// ---- Objects

// Field is one key of an object schema.
type Field struct {
	Name   string
	Schema Schema
}

type objectSchema struct{ fields []Field }

// Object is z.object(): fields are checked in order, unknown keys dropped.
func Object(fields ...Field) Schema { return objectSchema{fields: fields} }

func (s objectSchema) parse(v any, present bool, path []any) (any, *Issue) {
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, expected("object", v, present, path)
	}
	out := make(map[string]any, len(s.fields))
	for _, f := range s.fields {
		raw, has := obj[f.Name]
		parsed, issue := f.Schema.parse(raw, has, append(path, f.Name))
		if issue != nil {
			return nil, issue
		}
		// Optional keys that were left out stay out, as with zod.
		if has || parsed != nil {
			out[f.Name] = parsed
		}
	}
	return out, nil
}

// ---- Unions and modifiers

type unionSchema struct{ options []Schema }

// Union is z.union(): the first option that parses wins. When none does and
// exactly one failed only a check (its type matched), zod reports that
// option's problem; otherwise just "Invalid input". Options are judged by
// their first problem, where zod looks at all of them: an object option
// failing a check in one field and the type in a later one counts as a
// check failure here.
func Union(options ...Schema) Schema { return unionSchema{options: options} }

func (s unionSchema) parse(v any, present bool, path []any) (any, *Issue) {
	var checked *Issue
	checks := 0
	for _, o := range s.options {
		parsed, issue := o.parse(v, present, path)
		if issue == nil {
			return parsed, nil
		}
		if issue.check {
			checked = issue
			checks++
		}
	}
	if checks == 1 {
		return nil, checked
	}
	return nil, fail("Invalid input", path)
}

type modifier struct {
	inner           Schema
	undefined, null bool
}

func (m modifier) parse(v any, present bool, path []any) (any, *Issue) {
	if !present && m.undefined {
		return nil, nil
	}
	if present && v == nil && m.null {
		return nil, nil
	}
	return m.inner.parse(v, present, path)
}

// Optional accepts a missing key (.optional()).
func Optional(s Schema) Schema { return modifier{inner: s, undefined: true} }

// Nullable accepts null (.nullable()).
func Nullable(s Schema) Schema { return modifier{inner: s, null: true} }

// Nullish accepts a missing key or null (.nullish()).
func Nullish(s Schema) Schema { return modifier{inner: s, undefined: true, null: true} }
