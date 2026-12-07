package rss

import (
	"testing"
	"time"
)

// The expected feeds are what the rss npm package (1.2.2) wrote for the same
// collections, with its lastBuildDate fixed.
func TestFeedXML(t *testing.T) {
	now := time.Date(2026, 12, 7, 16, 38, 32, 0, time.UTC)
	at := func(s string) time.Time {
		parsed, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	cases := []struct {
		name, description, site string
		items                   []feedItem
		want                    string
	}{
		{"Reading list", "", "https://lv.example/public/collections/7", nil, `<?xml version="1.0" encoding="UTF-8"?><rss xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:content="http://purl.org/rss/1.0/modules/content/" xmlns:atom="http://www.w3.org/2005/Atom" version="2.0">
    <channel>
        <title><![CDATA[Reading list]]></title>
        <description><![CDATA[Reading list]]></description>
        <link>https://lv.example/public/collections/7</link>
        <generator>RSS for Node</generator>
        <lastBuildDate>Mon, 07 Dec 2026 16:38:32 GMT</lastBuildDate>
        <atom:link href="https://lv.example/public/collections/7/rss" rel="self" type="application/rss+xml"/>
    </channel>
</rss>`},
		{"", "", "http://h:3000/public/collections/8", []feedItem{{createdAt: at("2026-12-06T20:29:41.123Z")}}, `<?xml version="1.0" encoding="UTF-8"?><rss xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:content="http://purl.org/rss/1.0/modules/content/" xmlns:atom="http://www.w3.org/2005/Atom" version="2.0">
    <channel>
        <title><![CDATA[Untitled RSS Feed]]></title>
        <description><![CDATA[Untitled RSS Feed]]></description>
        <link>http://h:3000/public/collections/8</link>
        <generator>RSS for Node</generator>
        <lastBuildDate>Mon, 07 Dec 2026 16:38:32 GMT</lastBuildDate>
        <atom:link href="http://h:3000/public/collections/8/rss" rel="self" type="application/rss+xml"/>
        <item>
            <title><![CDATA[No title]]></title>
            <guid isPermaLink="false">No title</guid>
            <pubDate>Sun, 06 Dec 2026 20:29:41 GMT</pubDate>
        </item>
    </channel>
</rss>`},
		{"A ]]> B & <c>", "Notes \"quoted\" & <b>bold</b> ]]>", "https://a&b.example/public/collections/9", []feedItem{
			{name: "First ]]> link", description: "d & <e> ]]]]>", url: "https://example.com/?a=1&b=\"2\"<3>'", createdAt: at("2026-01-02T03:04:05.006Z")},
			{name: "No URL", createdAt: at("1999-12-31T23:59:59.999Z")},
			{name: "Ünïcödé 😀", description: "x", url: "https://xn--d-eka.example/ü", createdAt: at("2026-12-07T00:00:00.000Z")},
		}, `<?xml version="1.0" encoding="UTF-8"?><rss xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:content="http://purl.org/rss/1.0/modules/content/" xmlns:atom="http://www.w3.org/2005/Atom" version="2.0">
    <channel>
        <title><![CDATA[A ]]]]><![CDATA[> B & <c>]]></title>
        <description><![CDATA[Notes "quoted" & <b>bold</b> ]]]]><![CDATA[>]]></description>
        <link>https://a&amp;b.example/public/collections/9</link>
        <generator>RSS for Node</generator>
        <lastBuildDate>Mon, 07 Dec 2026 16:38:32 GMT</lastBuildDate>
        <atom:link href="https://a&amp;b.example/public/collections/9/rss" rel="self" type="application/rss+xml"/>
        <item>
            <title><![CDATA[First ]]]]><![CDATA[> link]]></title>
            <description><![CDATA[d & <e> ]]]]]]><![CDATA[>]]></description>
            <link>https://example.com/?a=1&amp;b=&quot;2&quot;&lt;3&gt;&apos;</link>
            <guid isPermaLink="true">https://example.com/?a=1&amp;b=&quot;2&quot;&lt;3&gt;&apos;</guid>
            <pubDate>Fri, 02 Jan 2026 03:04:05 GMT</pubDate>
        </item>
        <item>
            <title><![CDATA[No URL]]></title>
            <guid isPermaLink="false">No URL</guid>
            <pubDate>Fri, 31 Dec 1999 23:59:59 GMT</pubDate>
        </item>
        <item>
            <title><![CDATA[Ünïcödé 😀]]></title>
            <description><![CDATA[x]]></description>
            <link>https://xn--d-eka.example/ü</link>
            <guid isPermaLink="true">https://xn--d-eka.example/ü</guid>
            <pubDate>Mon, 07 Dec 2026 00:00:00 GMT</pubDate>
        </item>
    </channel>
</rss>`},
	}
	for _, c := range cases {
		if got := feedXML(c.name, c.description, c.site, c.items, now); got != c.want {
			t.Errorf("feed of %q:\n%s\nwant:\n%s", c.name, got, c.want)
		}
	}
}
