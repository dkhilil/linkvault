// Package validate checks request bodies and words its errors like the zod
// (v4) schemas of the Next.js API, which API clients show to users as is.
package validate

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// String describes a string field of an object body.
type String struct {
	Name     string
	Optional bool
	Trim     bool
	Min, Max int // 0 means no limit
}

// Object checks body against fields, in order. It returns the field values
// (trimmed where asked, absent optional fields left out) or the message of
// the first problem, formatted as "Error: <message> [<field>]".
func Object(body any, fields ...String) (map[string]string, string) {
	obj, ok := body.(map[string]any)
	if !ok {
		return nil, issue("Invalid input: expected object, received "+typeName(body), "")
	}

	values := make(map[string]string, len(fields))
	for _, f := range fields {
		raw, present := obj[f.Name]
		if !present && f.Optional {
			continue
		}

		s, ok := raw.(string)
		if !ok {
			received := "undefined"
			if present {
				received = typeName(raw)
			}
			return nil, issue("Invalid input: expected string, received "+received, f.Name)
		}

		if f.Trim {
			s = strings.TrimSpace(s)
		}
		// zod counts code points, not UTF-16 units like JavaScript's length.
		length := utf8.RuneCountInString(s)
		if f.Min > 0 && length < f.Min {
			return nil, issue(fmt.Sprintf("Too small: expected string to have >=%d characters", f.Min), f.Name)
		}
		if f.Max > 0 && length > f.Max {
			return nil, issue(fmt.Sprintf("Too big: expected string to have <=%d characters", f.Max), f.Name)
		}
		values[f.Name] = s
	}
	return values, ""
}

func issue(message, path string) string {
	return fmt.Sprintf("Error: %s [%s]", message, path)
}

func typeName(v any) string {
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
