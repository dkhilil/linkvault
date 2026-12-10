package preserve

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"codeberg.org/readeck/go-readability/v2"
	"golang.org/x/net/html"
)

// article is what Mozilla's Readability.parse() returns, the readable
// file's JSON: the reader view shows content, a restored backup takes
// textContent. Fields Readability left null are null.
type article struct {
	Title  string  `json:"title"`
	Byline *string `json:"byline"`
	// Dir is null: go-readability doesn't report the direction of the
	// article's ancestors, and nothing reads it.
	Dir           *string `json:"dir"`
	Lang          *string `json:"lang"`
	Content       string  `json:"content"`
	TextContent   string  `json:"textContent"`
	Length        int     `json:"length"`
	Excerpt       *string `json:"excerpt,omitempty"`
	SiteName      *string `json:"siteName"`
	PublishedTime *string `json:"publishedTime"`
}

// readable is DOMPurify.sanitize then Readability, on a page's HTML; ok is
// false when no article is found.
func readable(content, pageURL string) (a article, ok bool) {
	doc, err := html.Parse(strings.NewReader(content))
	if err != nil {
		return a, false
	}
	doc, err = html.Parse(strings.NewReader(purify(doc)))
	if err != nil {
		return a, false
	}
	u, err := url.Parse(pageURL)
	if err != nil {
		return a, false
	}
	parser := readability.NewParser()
	parsed, err := parser.ParseAndMutate(doc, u)
	if err != nil || parsed.Node == nil {
		return a, false
	}
	var b strings.Builder
	if err := html.Render(&b, parsed.Node); err != nil {
		return a, false
	}
	text := textContent(parsed.Node)
	a = article{
		Title:       parsed.Title(),
		Byline:      nullable(parsed.Byline()),
		Lang:        nullable(parsed.Language()),
		Content:     b.String(),
		TextContent: text,
		Length:      jsLength(text),
		Excerpt:     nullable(parsed.Excerpt()),
		SiteName:    nullable(parsed.SiteName()),
	}
	if published, err := parsed.PublishedTime(); err == nil {
		a.PublishedTime = nullable(published.Format(time.RFC3339))
	}
	return a, true
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// textContent is the DOM's textContent: every text below n, in order.
func textContent(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

// saveReadability is handleReadability: the article of the page kept as the
// readable file, and its text, cleaned and cut to TEXT_CONTENT_LIMIT, as the
// link's textContent for search. Nothing is kept without text.
func (w *Worker) saveReadability(ctx context.Context, l *link, content string) error {
	a, ok := readable(content, l.URL)
	if !ok {
		return nil
	}
	text := cleanText(a.TextContent)
	if limit := w.Settings.TextContentLimit; limit > 0 {
		text = shortenText(text, limit)
	}
	if text == "" {
		return nil
	}
	collectionID, exists, err := w.collectionOf(ctx, l.ID)
	if err != nil || !exists {
		return err
	}

	// JSON.stringify leaves <, > and & as they are.
	var data bytes.Buffer
	enc := json.NewEncoder(&data)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(a); err != nil {
		return err
	}
	file := bytes.TrimSuffix(data.Bytes(), []byte("\n"))
	if overMB(file, w.Settings.ReadabilityMaxMB) {
		slog.Error("could not preserve the link's reader view: buffer size exceeded", "linkId", l.ID)
		return nil
	}

	path := fmt.Sprintf("archives/%d/%d_readability.json", collectionID, l.ID)
	if err := w.Storage.Write(ctx, path, file); err != nil {
		slog.Error("could not write a preserved file", "path", path, "error", err)
		return nil
	}
	_, err = w.Pool.Exec(ctx, `UPDATE "Link" SET readable = $2, "textContent" = $3, "updatedAt" = $4 WHERE id = $1`,
		l.ID, path, text, w.now())
	return err
}
