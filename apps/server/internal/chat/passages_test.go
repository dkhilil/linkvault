package chat

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSplitText(t *testing.T) {
	long := strings.Repeat("word ", 400) // 2,000 characters, no sentence end
	text := "First paragraph.\n\n  Second   paragraph, with spaces.\n" +
		strings.Repeat("A sentence that goes on. ", 80) + "\n" +
		long + "\n" + strings.Repeat("x", 2500) + "\nРусский текст. Latviešu teksts!"

	pieces := splitText(text, 300)
	var words []string
	for _, p := range pieces {
		if n := utf8.RuneCountInString(p); n > 300 || n == 0 {
			t.Errorf("piece of %d characters: %q", n, p[:min(len(p), 40)])
		}
		words = append(words, strings.Fields(p)...)
	}
	// Nothing is lost or repeated, except that an over-long word is cut.
	want := strings.Fields(text)
	got := strings.Join(words, "")
	if got != strings.Join(want, "") {
		t.Errorf("the pieces don't add up to the text")
	}
	// Short paragraphs share a piece; the first one ends at a paragraph.
	if !strings.HasPrefix(pieces[0], "First paragraph.\n\nSecond paragraph, with spaces.") {
		t.Errorf("first piece %q", pieces[0])
	}
	// A long paragraph is cut after a sentence, not inside one.
	if !strings.HasSuffix(pieces[1], "goes on.") {
		t.Errorf("second piece ends %q", pieces[1][len(pieces[1])-20:])
	}
	if !strings.HasSuffix(pieces[len(pieces)-1], "Русский текст. Latviešu teksts!") {
		t.Errorf("last piece %q", pieces[len(pieces)-1])
	}
}

func TestPassages(t *testing.T) {
	l := linkText{Name: "Go blog", URL: "https://go.dev/blog", Collection: "Reading", Tags: []string{"go", "news"},
		Description: "  ", Text: strings.Repeat("Paragraph about generics.\n", 5000)}
	p := l.passages()
	if p[0].Content != "Title: Go blog\nURL: https://go.dev/blog\nCollection: Reading\nTags: go, news" || p[0].Position != 0 {
		t.Errorf("details %q", p[0].Content)
	}
	if len(p) != 1+maxTextPassages {
		t.Errorf("%d passages, want %d", len(p), 1+maxTextPassages)
	}
	if p[1].Position != 1 || !strings.HasPrefix(p[1].Input, "Go blog\n\nParagraph about generics.") || strings.HasPrefix(p[1].Content, "Go blog") {
		t.Errorf("passage 1: %+v", p[1].Input[:40])
	}
	// Without page text, only the details.
	if p := (linkText{Name: "x"}).passages(); len(p) != 1 {
		t.Errorf("%d passages without text", len(p))
	}
	// The hash follows the details and the text.
	a, b := l, l
	b.Tags = []string{"go"}
	if a.hash() == b.hash() || a.hash() != l.hash() {
		t.Error("hash doesn't follow the details")
	}
}
