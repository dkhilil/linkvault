package archives

import (
	"strings"
	"testing"

	"github.com/hankeybannister/linkvault/apps/server/internal/validate/zodtest"
)

// The url field of UploadFileSchema; the routes always give it a string.
func TestUploadURLSchema(t *testing.T) {
	zodtest.Compare(t, zodtest.Case{
		JS: `S.UploadFileSchema.pick({ url: true })`,
		Go: urlSchema,
		Inputs: []string{
			`{}`, `{"url": "https://example.com/page"}`, `{"url": "  https://example.com  "}`, `{"url": ""}`, `{"url": "   "}`,
			`{"url": "not a url"}`, `{"url": "example.com"}`, `{"url": "mailto:a@b.c"}`, `{"url": "http://exa mple.com"}`,
			`{"url": "https://example.com/` + strings.Repeat("a", 2028) + `"}`, `{"url": "https://example.com/` + strings.Repeat("a", 2029) + `"}`,
			`{"url": "https://ex\tample.com/a\nb"}`,
		},
	})
}
