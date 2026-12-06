package validate

import "strings"

type numberEnumSchema struct{ values []float64 }

// NumberEnum is z.enum() of a numeric TypeScript enum, like TokenExpiry.
func NumberEnum(values ...float64) Schema { return numberEnumSchema{values: values} }

func (s numberEnumSchema) parse(v any, present bool, path []any) (any, *Issue) {
	if n, ok := ToFloat(v); ok {
		for _, want := range s.values {
			if n == want {
				return n, nil
			}
		}
	}
	formatted := make([]string, len(s.values))
	for i, want := range s.values {
		formatted[i] = formatNumber(want)
	}
	if len(formatted) == 1 {
		return nil, fail("Invalid input: expected "+formatted[0], path)
	}
	return nil, fail("Invalid option: expected one of "+strings.Join(formatted, "|"), path)
}
