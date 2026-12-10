package rss

import (
	"testing"
	"time"
)

type wantItem struct {
	title, link value
	pubDate     *int64 // milliseconds; noDate and invalidDate otherwise
}

var (
	noDate      = new(int64)
	invalidDate = new(int64)
)

// The expectations are what rss-parser 3.13 (on Node 22, TZ=America/New_York)
// made of the same documents, as importItems reads them: the type and text of
// lastBuildDate, title and link, and new Date(pubDate).
func TestParseFeed(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	defer func(local *time.Location) { time.Local = local }(time.Local)
	time.Local = loc

	text := func(s string) value { return value{set: true, isText: true, text: s} }
	cases := []struct {
		name, xml     string
		err           bool
		lastBuildDate value
		items         []wantItem
	}{
		{name: "rss2", xml: "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<rss version=\"2.0\" xmlns:dc=\"http://purl.org/dc/elements/1.1/\"><channel><title>T</title>\n<lastBuildDate>Mon, 07 Dec 2026 16:38:32 GMT</lastBuildDate>\n<item><title>One</title><link>https://example.com/1</link><pubDate>Mon, 07 Dec 2026 10:00:00 +0000</pubDate></item>\n<item><title><![CDATA[Two & <b>more</b>]]></title><link>\n   https://example.com/2\n</link><pubDate>Sun, 06 Dec 2026 10:00:00 GMT</pubDate></item>\n<item><dc:title>Dc only</dc:title><link>https://example.com/3?a=1&amp;b=2</link><pubDate></pubDate></item>\n<item><title type=\"text\">Attr title</title><link>https://example.com/4</link><pubDate>not a date</pubDate></item>\n<item><title type=\"text\"/><pubDate>Sat, 05 Dec 2026 10:00:00 GMT</pubDate></item>\n<item><title>a<b>x</b>c</title><link><x/></link><pubDate attr=\"1\">Fri, 04 Dec 2026 10:00:00 GMT</pubDate></item>\n<item><title>   </title><dc:title>dc</dc:title><link></link><pubDate>2026-12-03</pubDate></item>\n</channel></rss>", lastBuildDate: text("Mon, 07 Dec 2026 16:38:32 GMT"), items: []wantItem{
			{text("One"), text("https://example.com/1"), new(int64(1796637600000))},
			{text("Two & <b>more</b>"), text("\n   https://example.com/2\n"), new(int64(1796551200000))},
			{text("Dc only"), text("https://example.com/3?a=1&b=2"), noDate},
			{text("Attr title"), text("https://example.com/4"), invalidDate},
			{value{set: true}, value{}, new(int64(1796464800000))},
			{text("ac"), value{set: true}, new(int64(1796378400000))},
			{text("   "), text(""), new(int64(1796256000000))},
		}},
		{name: "rss2-no-build-date", xml: "<rss version=\"2.0\"><channel>\n<item><title>A</title><link>https://example.com/a</link><pubDate>Tue, 01 Dec 2026 00:00:00 GMT</pubDate></item>\n<item><title>B</title><link>https://example.com/b</link><pubDate>Wed, 02 Dec 2026 00:00:00 GMT</pubDate></item>\n<item><title>C</title><link>https://example.com/c</link></item>\n</channel></rss>", lastBuildDate: value{}, items: []wantItem{
			{text("A"), text("https://example.com/a"), new(int64(1796083200000))},
			{text("B"), text("https://example.com/b"), new(int64(1796169600000))},
			{text("C"), text("https://example.com/c"), noDate},
		}},
		{name: "rss2-empty-build-date", xml: "<rss version=\"2.0\"><channel><lastBuildDate></lastBuildDate><item><title>A</title></item></channel></rss>", lastBuildDate: text(""), items: []wantItem{
			{text("A"), value{}, noDate},
		}},
		{name: "rss2-build-date-attr", xml: "<rss version=\"2.0\"><channel><lastBuildDate x=\"1\"/></channel></rss>", lastBuildDate: value{set: true}, items: []wantItem{}},
		{name: "rss2-build-date-attr-text", xml: "<rss version=\"2.0\"><channel><lastBuildDate x=\"1\">Mon, 07 Dec 2026 16:38:32 GMT</lastBuildDate></channel></rss>", lastBuildDate: text("Mon, 07 Dec 2026 16:38:32 GMT"), items: []wantItem{}},
		{name: "rss2-blank-build-date", xml: "<rss version=\"2.0\"><channel><lastBuildDate>  </lastBuildDate></channel></rss>", lastBuildDate: text("  "), items: []wantItem{}},
		{name: "rss2-plain-channel", xml: "<rss version=\"2.0\"><channel>text</channel></rss>", lastBuildDate: value{}, items: []wantItem{}},
		// Cannot read properties of undefined (reading '0')
		{name: "rss2-no-channel", xml: "<rss version=\"2.0\"/>", err: true},
		{name: "rss091", xml: "<rss version=\"0.91\"><channel><item><title>Old</title><link>https://example.com/old</link><pubDate>Mon, 07 Dec 2026 10:00:00 GMT</pubDate></item></channel></rss>", lastBuildDate: value{}, items: []wantItem{
			{text("Old"), text("https://example.com/old"), new(int64(1796637600000))},
		}},
		// Feed not recognized as RSS 1 or 2.
		{name: "rss10-version", xml: "<rss version=\"1.0\"><channel/></rss>", err: true},
		// Feed not recognized as RSS 1 or 2.
		{name: "rss-no-version", xml: "<rss><channel/></rss>", err: true},
		{name: "rdf", xml: "<?xml version=\"1.0\"?>\n<rdf:RDF xmlns:rdf=\"http://www.w3.org/1999/02/22-rdf-syntax-ns#\" xmlns=\"http://purl.org/rss/1.0/\" xmlns:dc=\"http://purl.org/dc/elements/1.1/\">\n<channel rdf:about=\"https://example.com/\"><title>R</title></channel>\n<item rdf:about=\"https://example.com/r1\"><title>R1</title><link>https://example.com/r1</link><dc:date>2026-12-07T10:00:00Z</dc:date></item>\n<item rdf:about=\"https://example.com/r2\"><title>R2</title><link>https://example.com/r2</link><pubDate>2026-12-07T11:00:00+01:00</pubDate></item>\n</rdf:RDF>", lastBuildDate: value{}, items: []wantItem{
			{text("R1"), text("https://example.com/r1"), noDate},
			{text("R2"), text("https://example.com/r2"), new(int64(1796637600000))},
		}},
		// Cannot read properties of undefined (reading '0')
		{name: "rdf-no-channel", xml: "<rdf:RDF xmlns:rdf=\"http://www.w3.org/1999/02/22-rdf-syntax-ns#\"><item/></rdf:RDF>", err: true},
		{name: "atom", xml: "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<feed xmlns=\"http://www.w3.org/2005/Atom\"><title>A</title><link href=\"https://example.com/\"/><link rel=\"self\" href=\"https://example.com/feed\"/>\n<updated>2026-12-07T12:00:00Z</updated>\n<entry><title>E1</title><link rel=\"enclosure\" href=\"https://example.com/e1.mp3\"/><link rel=\"alternate\" href=\"https://example.com/e1\"/><published>2026-12-07T10:00:00Z</published><updated>2026-12-07T11:00:00Z</updated></entry>\n<entry><title type=\"html\">E2 &amp;amp; more</title><link href=\"https://example.com/e2\"/><updated>Mon, 07 Dec 2026 09:00:00 GMT</updated></entry>\n<entry><title></title><link rel=\"related\" href=\"https://example.com/e3\"/><link rel=\"via\" href=\"https://example.com/e3b\"/></entry>\n<entry><title type=\"text\"/><id>x</id></entry>\n</feed>", lastBuildDate: text("2026-12-07T12:00:00Z"), items: []wantItem{
			{text("E1"), text("https://example.com/e1"), new(int64(1796637600000))},
			{text("E2 &amp; more"), text("https://example.com/e2"), new(int64(1796634000000))},
			{value{}, text("https://example.com/e3"), noDate},
			{value{set: true}, value{}, noDate},
		}},
		// Cannot read properties of undefined (reading 'rel')
		{name: "atom-link-without-attrs", xml: "<feed><entry><link/></entry></feed>", err: true},
		// Invalid time value
		{name: "atom-bad-date", xml: "<feed><entry><title>x</title><published>someday</published></entry></feed>", err: true},
		{name: "atom-updated-attr", xml: "<feed><updated type=\"x\">2026-12-07T12:00:00Z</updated><entry><published x=\"1\">bad</published><updated>2026-12-07T10:00:00Z</updated></entry></feed>", lastBuildDate: value{set: true}, items: []wantItem{
			{value{}, value{}, new(int64(1796637600000))},
		}},
		// Feed not recognized as RSS 1 or 2.
		{name: "atom-empty", xml: "<feed/>", err: true},
		// Cannot read properties of undefined (reading '$')
		{name: "atom-blank", xml: "<feed>  </feed>", err: true},
		// Feed not recognized as RSS 1 or 2.
		{name: "html", xml: "<!DOCTYPE html><html><head><title>x</title></head><body><p>hi</p></body></html>", err: true},
		{name: "html-entity", xml: "<rss version=\"2.0\"><channel><title>a&nbsp;b</title></channel></rss>", lastBuildDate: value{}, items: []wantItem{}},
		// Non-whitespace before first tag. Line: 0 Column: 1 Char: H
		{name: "not-xml", xml: "Hello world", err: true},
		// Unable to parse XML.
		{name: "empty", xml: "", err: true},
		{name: "latin1-decl", xml: "<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><rss version=\"2.0\"><channel><item><title>Café</title><link>https://example.com/cafe</link><pubDate>Mon, 07 Dec 2026 10:00:00 GMT</pubDate></item></channel></rss>", lastBuildDate: value{}, items: []wantItem{
			{text("Café"), text("https://example.com/cafe"), new(int64(1796637600000))},
		}},
		{name: "bom", xml: "\uFEFF<rss version=\"2.0\"><channel><lastBuildDate>2026-12-07</lastBuildDate></channel></rss>", lastBuildDate: text("2026-12-07"), items: []wantItem{}},
		// Unexpected close tag Line: 0 Column: 44 Char: >
		{name: "unclosed", xml: "<rss version=\"2.0\"><channel><item></channel></rss>", err: true},
		{name: "numeric-refs", xml: "<rss version=\"2.0\"><channel><item><title>&#233;&#x263A;</title><link>https://example.com/&#x61;</link><pubDate>Mon, 07 Dec 2026 10:00:00 GMT</pubDate></item></channel></rss>", lastBuildDate: value{}, items: []wantItem{
			{text("é☺"), text("https://example.com/a"), new(int64(1796637600000))},
		}},
		// Cannot read properties of undefined (reading '$')
		{name: "atom-plain-entry", xml: "<feed><title>x</title><entry/></feed>", err: true},
		// Cannot read properties of undefined (reading '$')
		{name: "atom-text-entry", xml: "<feed><title>x</title><entry>text</entry></feed>", err: true},
	}
	for _, c := range cases {
		f, err := parseFeed(c.xml)
		if c.err {
			if err == nil {
				t.Errorf("%s: parsed, want an error", c.name)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if f.lastBuildDate != c.lastBuildDate {
			t.Errorf("%s: lastBuildDate %+v, want %+v", c.name, f.lastBuildDate, c.lastBuildDate)
		}
		if len(f.items) != len(c.items) {
			t.Errorf("%s: %d items, want %d", c.name, len(f.items), len(c.items))
			continue
		}
		for i, want := range c.items {
			got := f.items[i]
			if got.title != want.title || got.link != want.link {
				t.Errorf("%s item %d: title %+v link %+v, want %+v %+v", c.name, i, got.title, got.link, want.title, want.link)
			}
			switch {
			case want.pubDate == noDate:
				if got.pubDate != nil {
					t.Errorf("%s item %d: pubDate %+v, want none", c.name, i, got.pubDate)
				}
			case want.pubDate == invalidDate:
				if got.pubDate == nil || got.pubDate.valid {
					t.Errorf("%s item %d: pubDate %+v, want an Invalid Date", c.name, i, got.pubDate)
				}
			case got.pubDate == nil || !got.pubDate.valid || got.pubDate.t.UnixMilli() != *want.pubDate:
				t.Errorf("%s item %d: pubDate %+v, want %d", c.name, i, got.pubDate, *want.pubDate)
			}
		}
	}
}
