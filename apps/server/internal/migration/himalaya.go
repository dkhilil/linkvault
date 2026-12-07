package migration

import (
	"errors"
	"strings"

	"github.com/hankeybannister/linkvault/apps/server/internal/js"
)

// A port of himalaya 1.1.0's parse (lexer.js, parser.js, format.js) with its
// default options, which the HTML importer walked: a forgiving HTML parser
// with its own rules for closing tags, which lowercases tag names and keeps
// text and attribute values as written, entities and all.

// hNode is a node of himalaya's output.
type hNode struct {
	// kind is "element", "text" or "comment"; a token the parser didn't
	// expect is kept as a node of its token type.
	kind     string
	tagName  string // lowercase
	attrs    []hAttr
	children []*hNode
	// content is the text of text and comment nodes, "" for nodes without
	// any.
	content string
}

type hAttr struct {
	key   string
	value *string // nil for an attribute without "="
}

func (n *hNode) isElement(tagName string) bool { return n.kind == "element" && n.tagName == tagName }

// attr is the value of the first attribute whose key matches; found is
// false when there's none.
func (n *hNode) attr(match func(key string) bool) (value *string, found bool) {
	for _, a := range n.attrs {
		if match(a.key) {
			return a.value, true
		}
	}
	return nil, false
}

var (
	childlessTags = map[string]bool{"style": true, "script": true, "template": true}
	closingTags   = map[string]bool{"html": true, "head": true, "body": true, "p": true, "dt": true, "dd": true, "li": true,
		"option": true, "thead": true, "th": true, "tbody": true, "tr": true, "td": true, "tfoot": true, "colgroup": true}
	closingTagAncestorBreakers = map[string][]string{"li": {"ul", "ol", "menu"}, "dt": {"dl"}, "dd": {"dl"},
		"tbody": {"table"}, "thead": {"table"}, "tfoot": {"table"}, "tr": {"table"}, "td": {"table"}}
	himalayaVoidTags = map[string]bool{"!doctype": true, "area": true, "base": true, "br": true, "col": true, "command": true,
		"embed": true, "hr": true, "img": true, "input": true, "keygen": true, "link": true, "meta": true, "param": true,
		"source": true, "track": true, "wbr": true}
)

// errHimalaya is himalaya reading the position of a token that has none,
// which threw.
var errHimalaya = errors.New("TypeError: Cannot read properties of undefined (reading 'end')")

func himalayaParse(str string) ([]*hNode, error) {
	l := hLexer{str: str}
	l.lex()
	p := hParser{tokens: l.tokens, stack: []hStackEntry{{root: true, node: &hNode{}}}}
	if err := p.parse(); err != nil {
		return nil, err
	}
	nodes := p.stack[0].node.children
	formatNodes(nodes)
	return nodes, nil
}

type hToken struct {
	kind    string // text, comment, tag-start, tag, attribute, tag-end
	content string
	close   bool
}

type hLexer struct {
	str    string
	pos    int
	tokens []hToken
}

func (l *hLexer) clamp() { l.pos = min(l.pos, len(l.str)) }

func (l *hLexer) charAt(i int) byte {
	if i < len(l.str) {
		return l.str[i]
	}
	return 0
}

func (l *hLexer) lex() {
	for l.pos < len(l.str) {
		start := l.pos
		l.lexText()
		if l.pos != start {
			continue
		}
		if strings.HasPrefix(l.str[start+1:], "!--") {
			l.lexComment()
			continue
		}
		tagName := l.lexTag()
		if childlessTags[strings.ToLower(tagName)] {
			l.lexSkipTag(tagName)
		}
	}
}

func isAlphanumeric(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func (l *hLexer) findTextEnd(index int) int {
	for {
		i := strings.IndexByte(l.str[min(index, len(l.str)):], '<')
		if i < 0 {
			return -1
		}
		textEnd := index + i
		if c := l.charAt(textEnd + 1); c == '/' || c == '!' || isAlphanumeric(c) {
			return textEnd
		}
		index = textEnd + 1
	}
}

func (l *hLexer) lexText() {
	textEnd := l.findTextEnd(l.pos)
	if textEnd == l.pos {
		return
	}
	if textEnd == -1 {
		textEnd = len(l.str)
	}
	l.tokens = append(l.tokens, hToken{kind: "text", content: l.str[l.pos:textEnd]})
	l.pos = textEnd
}

func (l *hLexer) lexComment() {
	l.pos += 4 // "<!--"
	l.clamp()
	contentEnd := strings.Index(l.str[l.pos:], "-->")
	commentEnd := 0
	if contentEnd < 0 {
		contentEnd, commentEnd = len(l.str), len(l.str)
	} else {
		contentEnd += l.pos
		commentEnd = contentEnd + 3
	}
	l.tokens = append(l.tokens, hToken{kind: "comment", content: l.str[l.pos:contentEnd]})
	l.pos = commentEnd
}

func (l *hLexer) lexTag() string {
	close := l.charAt(l.pos+1) == '/'
	l.tokens = append(l.tokens, hToken{kind: "tag-start", close: close})
	if close {
		l.pos += 2
	} else {
		l.pos++
	}
	l.clamp()
	tagName := l.lexTagName()
	l.lexTagAttributes()
	close = l.charAt(l.pos) == '/'
	l.tokens = append(l.tokens, hToken{kind: "tag-end", close: close})
	if close {
		l.pos += 2
	} else {
		l.pos++
	}
	l.clamp()
	return tagName
}

func isTagChar(r rune) bool { return !(js.IsSpace(r) || r == '/' || r == '>') }

func (l *hLexer) lexTagName() string {
	start := l.pos
	for start < len(l.str) {
		r, size := decodeWTF8(l.str[start:])
		if isTagChar(r) {
			break
		}
		start += size
	}
	end := len(l.str)
	if start < len(l.str) {
		_, size := decodeWTF8(l.str[start:])
		end = start + size
		for end < len(l.str) {
			r, size := decodeWTF8(l.str[end:])
			if !isTagChar(r) {
				break
			}
			end += size
		}
	}
	l.pos = end
	tagName := l.str[start:end]
	l.tokens = append(l.tokens, hToken{kind: "tag", content: tagName})
	return tagName
}

func (l *hLexer) lexTagAttributes() {
	cursor := l.pos
	var quote rune
	wordBegin := cursor
	var words []string
	for cursor < len(l.str) {
		r, size := decodeWTF8(l.str[cursor:])
		if quote != 0 {
			if r == quote {
				quote = 0
			}
			cursor += size
			continue
		}
		if r == '/' || r == '>' {
			if cursor != wordBegin {
				words = append(words, l.str[wordBegin:cursor])
			}
			break
		}
		if js.IsSpace(r) {
			if cursor != wordBegin {
				words = append(words, l.str[wordBegin:cursor])
			}
			wordBegin = cursor + size
			cursor += size
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
		}
		cursor += size
	}
	l.pos = cursor

	for i := 0; i < len(words); i++ {
		word := words[i]
		next := func(n int) (string, bool) {
			if i+n < len(words) {
				return words[i+n], true
			}
			return "", false
		}
		if !strings.Contains(word, "=") {
			if second, ok := next(1); ok && strings.HasPrefix(second, "=") {
				if len(second) > 1 {
					l.attribute(word + second)
					i++
					continue
				}
				third, ok := next(2)
				i++
				if ok {
					l.attribute(word + "=" + third)
					i++
					continue
				}
			}
		}
		if strings.HasSuffix(word, "=") {
			if second, ok := next(1); ok && !strings.Contains(second, "=") {
				l.attribute(word + second)
				i++
				continue
			}
			l.attribute(word[:len(word)-1])
			continue
		}
		l.attribute(word)
	}
}

func (l *hLexer) attribute(content string) {
	l.tokens = append(l.tokens, hToken{kind: "attribute", content: content})
}

func (l *hLexer) lexSkipTag(tagName string) {
	safeTagName := strings.ToLower(tagName)
	index := l.pos
	for index < len(l.str) {
		i := strings.Index(l.str[index:], "</")
		if i < 0 {
			l.lexText()
			break
		}
		nextTag := index + i
		tag := hLexer{str: l.str, pos: nextTag}
		name := tag.lexTag()
		if safeTagName != strings.ToLower(name) {
			index = tag.pos
			continue
		}
		if nextTag != l.pos {
			l.tokens = append(l.tokens, hToken{kind: "text", content: l.str[l.pos:nextTag]})
		}
		l.tokens = append(l.tokens, tag.tokens...)
		l.pos = tag.pos
		break
	}
}

type hStackEntry struct {
	root    bool
	tagName string
	node    *hNode
}

type hParser struct {
	tokens []hToken
	cursor int
	stack  []hStackEntry
}

// hasPosition tells the tokens himalaya gave a position.
func hasPosition(t hToken) bool { return t.kind != "tag" && t.kind != "attribute" }

func (p *hParser) parse() error {
	nodes := p.stack[len(p.stack)-1].node
	for p.cursor < len(p.tokens) {
		token := p.tokens[p.cursor]
		if token.kind != "tag-start" {
			nodes.children = append(nodes.children, &hNode{kind: token.kind, content: token.content})
			p.cursor++
			continue
		}

		p.cursor++
		if p.cursor >= len(p.tokens) {
			return errHimalaya
		}
		tagToken := p.tokens[p.cursor]
		p.cursor++
		tagName := strings.ToLower(tagToken.content)
		if token.close {
			index := len(p.stack) - 1
			for ; index > -1; index-- {
				if !p.stack[index].root && p.stack[index].tagName == tagName {
					break
				}
			}
			for p.cursor < len(p.tokens) && p.tokens[p.cursor].kind == "tag-end" {
				p.cursor++
			}
			if index > -1 {
				if !hasPosition(p.tokens[p.cursor-1]) {
					return errHimalaya
				}
				p.stack = p.stack[:index]
				break
			}
			continue
		}

		if closingTags[tagName] && !p.hasTerminalParent(tagName) {
			// Rewind the stack to just above the previous open tag of the
			// same name.
			for i := len(p.stack) - 1; i > 0; i-- {
				if !p.stack[i].root && p.stack[i].tagName == tagName {
					p.stack = p.stack[:i]
					nodes = p.stack[i-1].node
					break
				}
			}
		}

		var attrs []string
		end := -1
		for ; p.cursor < len(p.tokens); p.cursor++ {
			if p.tokens[p.cursor].kind == "tag-end" {
				end = p.cursor
				break
			}
			attrs = append(attrs, p.tokens[p.cursor].content)
		}
		if end < 0 {
			return errHimalaya
		}
		p.cursor++
		element := &hNode{kind: "element", tagName: tagToken.content}
		for _, a := range attrs {
			element.attrs = append(element.attrs, formatAttribute(a))
		}
		nodes.children = append(nodes.children, element)

		if !p.tokens[end].close && !himalayaVoidTags[tagName] {
			p.stack = append(p.stack, hStackEntry{tagName: tagName, node: element})
			if err := p.parse(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *hParser) hasTerminalParent(tagName string) bool {
	parents := closingTagAncestorBreakers[tagName]
	for i := len(p.stack) - 1; i >= 0 && parents != nil; i-- {
		entry := p.stack[i]
		if !entry.root && entry.tagName == tagName {
			break
		}
		for _, parent := range parents {
			if !entry.root && entry.tagName == parent {
				return true
			}
		}
	}
	return false
}

// formatAttribute splits key=value, unquoting the value.
func formatAttribute(attribute string) hAttr {
	key, value, found := strings.Cut(jsTrim(attribute), "=")
	if !found {
		return hAttr{key: key}
	}
	if value != "" && (value[0] == '"' || value[0] == '\'') && value[0] == value[len(value)-1] {
		value = value[1:max(len(value)-1, 1)]
	}
	return hAttr{key: key, value: &value}
}

// formatNodes lowercases the tag names.
func formatNodes(nodes []*hNode) {
	for _, n := range nodes {
		if n.kind == "element" {
			n.tagName = strings.ToLower(n.tagName)
			formatNodes(n.children)
		}
	}
}
