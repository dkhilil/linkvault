package chat

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode/utf8"
)

const (
	// passageSize is the length a passage is cut to, in characters: a few
	// paragraphs, small enough that the nearest passages are about the
	// question rather than about the page in general.
	passageSize = 1200
	// maxTextPassages bounds the passages of one page (about 70,000
	// characters); the rest of a very long page isn't searched.
	maxTextPassages = 60
)

// linkText is what a link's passages are made from.
type linkText struct {
	Name, URL, Description, MetaDescription, Text, Collection string
	Tags                                                      []string
}

// details is passage 0: the link itself, so a bookmark can be found by its
// name, address, note or tags even without page text.
func (l linkText) details() string {
	var b strings.Builder
	line := func(label, value string) {
		if value = strings.TrimSpace(value); value != "" {
			b.WriteString(label + ": " + value + "\n")
		}
	}
	line("Title", l.Name)
	line("URL", l.URL)
	line("Collection", l.Collection)
	line("Tags", strings.Join(l.Tags, ", "))
	line("Note", l.Description)
	line("Page description", l.MetaDescription)
	return strings.TrimSuffix(b.String(), "\n")
}

// hash identifies the text the passages are cut from.
func (l linkText) hash() string {
	sum := sha256.Sum256([]byte(l.details() + "\x00" + l.Text))
	return hex.EncodeToString(sum[:])
}

// passage is one passage to store: what the chat model reads, and what is
// embedded (the content with the link's name, so a passage that doesn't
// repeat what the page is about still matches questions about it).
type passage struct {
	Position int
	Content  string
	Input    string
}

// passages are the link's details, then its page text cut into pieces.
func (l linkText) passages() []passage {
	details := l.details()
	out := []passage{{Position: 0, Content: details, Input: details}}
	for i, piece := range splitText(l.Text, passageSize) {
		if i == maxTextPassages {
			break
		}
		input := piece
		if name := strings.TrimSpace(l.Name); name != "" {
			input = name + "\n\n" + piece
		}
		out = append(out, passage{Position: i + 1, Content: piece, Input: input})
	}
	return out
}

// splitText cuts text into pieces of at most size characters, at paragraph
// breaks where it can, else at sentence ends, else between words; a word
// longer than size is cut where it reaches it.
func splitText(text string, size int) []string {
	var pieces []string
	var current strings.Builder
	currentLen := 0
	flush := func() {
		if s := strings.TrimSpace(current.String()); s != "" {
			pieces = append(pieces, s)
		}
		current.Reset()
		currentLen = 0
	}
	add := func(unit, sep string) {
		n := utf8.RuneCountInString(unit)
		if currentLen > 0 && currentLen+len(sep)+n > size {
			flush()
		}
		if currentLen > 0 {
			current.WriteString(sep)
			currentLen += len(sep)
		}
		current.WriteString(unit)
		currentLen += n
	}
	for _, paragraph := range paragraphs(text) {
		if utf8.RuneCountInString(paragraph) <= size {
			add(paragraph, "\n\n")
			continue
		}
		for _, sentence := range sentences(paragraph) {
			if utf8.RuneCountInString(sentence) <= size {
				add(sentence, " ")
				continue
			}
			for _, word := range strings.Fields(sentence) {
				for utf8.RuneCountInString(word) > size {
					r := []rune(word)
					add(string(r[:size]), " ")
					word = string(r[size:])
				}
				add(word, " ")
			}
		}
	}
	flush()
	return pieces
}

// paragraphs are the text's non-blank lines, whitespace collapsed.
func paragraphs(text string) []string {
	var out []string
	for line := range strings.SplitSeq(text, "\n") {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// sentences splits after ". ", "! " and "? " (and their CJK forms).
func sentences(paragraph string) []string {
	var out []string
	start := 0
	runes := []rune(paragraph)
	for i, r := range runes {
		end := r == '。' || r == '！' || r == '？' ||
			(r == '.' || r == '!' || r == '?') && i+1 < len(runes) && runes[i+1] == ' '
		if end {
			if s := strings.TrimSpace(string(runes[start : i+1])); s != "" {
				out = append(out, s)
			}
			start = i + 1
		}
	}
	if s := strings.TrimSpace(string(runes[start:])); s != "" {
		out = append(out, s)
	}
	return out
}
