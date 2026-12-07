package validate

type urlThenSchema struct {
	url   urlSchema
	after *StringSchema
}

// URLThen is z.string()<inner>.url()<after>: zod reports the URL check
// before checks written after it (a long invalid URL is "Invalid URL", not
// "Too big"), which then see the value .url() keeps.
func URLThen(inner, after *StringSchema) Schema {
	return urlThenSchema{url: urlSchema{inner: inner}, after: after}
}

func (s urlThenSchema) parse(v any, present bool, path []any) (any, *Issue) {
	parsed, issue := s.url.parse(v, present, path)
	if issue != nil {
		return nil, issue
	}
	return s.after.parse(parsed, true, path)
}
