package migration

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"
)

// Ports importFromHTMLFile.integration.test.ts and the bookmarks files of
// importFiles.integration.test.ts.

const netscape = "<!DOCTYPE NETSCAPE-Bookmark-file-1>\n"

func TestImportHTMLLimit(t *testing.T) {
	e := newEnv(t)
	e.h.Settings.MaxLinksPerUser = 5
	u := e.User("limit")
	c := e.collection(u.ID, "Existing", nil)
	for i := range 5 {
		e.link(u.ID, c, fmt.Sprintf("existing-%d", i), float64(i+1)*65536)
	}
	got := e.importFile(u, htmlFile, netscape+`<html><body><DL><p>
<DT><A HREF="https://example.com/new">New</A></DT>
</DL><p></body></html>`)
	equal(t, "answer", got, answer{400, "You have reached the maximum number of links allowed."})
	equal(t, "links", len(e.links(u.ID)), 5)
}

func TestImportHTML(t *testing.T) {
	e := newEnv(t)

	t.Run("imports root links into the Imports collection with tags, date, and description", func(t *testing.T) {
		u := e.User("root")
		got := e.importFile(u, htmlFile, netscape+`<html>
<head>
<meta http-equiv="Content-Type" content="text/html; charset=UTF-8">
</head>
<body>
<P>Bookmarks</P>
<DL><p>
<DT><A HREF="https://example.com/path?q=fish&amp;chips" ADD_DATE="1700000000" tags="news,tech">Example</A>
<DD>Example description</DD>
</DL><p>
</body>
</html>`)
		equal(t, "answer", got, ok200)
		links := e.links(u.ID)
		equal(t, "count", len(links), 1)
		l := links[0]
		equal(t, "link", []string{l.Collection, l.url(), l.Description, l.importDate(), strings.Join(l.Tags, ",")},
			[]string{"Imports", "https://example.com/path?q=fish&chips", "Example description", iso(time.Unix(1700000000, 0)), "news,tech"})
		// Imported links can be found right away.
		if l.IndexVersion == nil || *l.IndexVersion != 2 {
			t.Errorf("indexVersion %v, want the search index version", l.IndexVersion)
		}
	})

	t.Run("creates nested collections and assigns links to the correct parent", func(t *testing.T) {
		u := e.User("nested")
		e.importFile(u, htmlFile, netscape+`<html><body><DL><p>
<DT><H3>Recipes</H3>
<DL><p>
<DT><A HREF="https://example.com/soup">Soup</A></DT>
<DT><H3>Desserts</H3>
<DL><p>
<DT><A HREF="https://example.com/cake">Cake</A></DT>
</DL><p>
</DL><p>
</DL><p></body></html>`)
		equal(t, "collections", e.collections(u.ID), [][2]string{{"Recipes", "<nil>"}, {"Desserts", "Recipes"}})
		var where []string
		for _, l := range e.links(u.ID) {
			where = append(where, l.Name+" in "+l.Collection)
		}
		equal(t, "links", where, []string{"Soup in Recipes", "Cake in Desserts"})
	})

	t.Run("reuses an existing Imports collection instead of creating a duplicate", func(t *testing.T) {
		u := e.User("reuse")
		imports := e.collection(u.ID, "Imports", nil)
		e.importFile(u, htmlFile, netscape+`<DL><p>
<DT><A HREF="https://example.com/alpha">Alpha</A></DT>
<DT><A HREF="https://example.com/beta">Beta</A></DT>
</DL><p>`)
		equal(t, "collections", e.collections(u.ID), [][2]string{{"Imports", "<nil>"}})
		for _, l := range e.links(u.ID) {
			equal(t, "collection of "+l.Name, l.CollectionID, imports)
		}
	})

	t.Run("falls back to an Untitled Collection when a folder name is empty", func(t *testing.T) {
		u := e.User("untitled")
		e.importFile(u, htmlFile, netscape+`<DL><p>
<DT><H3></H3>
<DL><p>
<DT><A HREF="https://example.com/blank">Blank Folder</A></DT>
</DL><p>
</DL><p>`)
		links := e.links(u.ID)
		equal(t, "collection", links[0].Collection, "Untitled Collection")
	})

	t.Run("skips invalid URLs and only creates links for valid URLs", func(t *testing.T) {
		u := e.User("invalid")
		e.importFile(u, htmlFile, netscape+`<DL><p>
<DT><A HREF="not a url">Broken</A></DT>
<DT><A HREF="https://valid.example.com">Valid</A></DT>
</DL><p>`)
		equal(t, "urls", urls(e.links(u.ID)), []string{"https://valid.example.com"})
	})

	t.Run("creates every folder and link of a file with their details", func(t *testing.T) {
		u := e.User("details")
		got := e.importFile(u, htmlFile, netscape+`<DL><p>
<DT><A HREF="https://example.com/root-first" ADD_DATE="1700000000" tags="news">Root first</A>
<DD>Root description
<DT><H3 ADD_DATE="1600000000">Recipes</H3>
<DL><p>
<DT><A HREF="https://example.com/soup" ADD_DATE="1650000000">Soup</A></DT>
<DT><H3>Desserts</H3>
<DL><p>
<DT><A HREF="https://example.com/cake">Cake</A></DT>
</DL><p>
</DL><p>
<DT><H3>Recipes</H3>
<DL><p>
<DT><A HREF="https://example.com/bread" ADD_DATE="1550000000">Bread</A></DT>
</DL><p>
<DT><A HREF="https://example.com/root-last" ADD_DATE="1500000000">Root last</A></DT>
</DL><p>`)
		equal(t, "answer", got, ok200)
		// Folders are created in the order the file lists them, and a folder
		// listed twice is one collection
		equal(t, "collections", e.collections(u.ID), [][2]string{{"Imports", "<nil>"}, {"Recipes", "<nil>"}, {"Desserts", "Recipes"}})

		var links []string
		for _, l := range byURL(e.links(u.ID)) {
			links = append(links, strings.Join([]string{l.url(), l.Name, l.Description, l.importDate(), l.Collection, strings.Join(l.Tags, ",")}, "|"))
		}
		equal(t, "links", links, []string{
			"https://example.com/bread|Bread||" + iso(time.Unix(1550000000, 0)) + "|Recipes|",
			"https://example.com/cake|Cake|||Desserts|",
			"https://example.com/root-first|Root first|Root description|" + iso(time.Unix(1700000000, 0)) + "|Imports|news",
			"https://example.com/root-last|Root last||" + iso(time.Unix(1500000000, 0)) + "|Imports|",
			"https://example.com/soup|Soup||" + iso(time.Unix(1650000000, 0)) + "|Recipes|",
		})
	})

	t.Run("keeps link ids in the same chronological order as importDate (createdAt fallback)", func(t *testing.T) {
		u := e.User("chrono")
		now := time.Now().Unix()
		e.importFile(u, htmlFile, netscape+fmt.Sprintf(`<DL><p>
<DT><A HREF="https://example.com/new" ADD_DATE="%d">New</A></DT>
<DT><A HREF="https://example.com/now">Now</A></DT>

<DT><H3>Folder One</H3>
<DL><p>
<DT><A HREF="https://example.com/f1-old" ADD_DATE="%d">F1 Old</A></DT>
<DT><A HREF="https://example.com/f1-oldest" ADD_DATE="%d">F1 Oldest</A></DT>
</DL><p>

<DT><H3>Folder Two</H3>
<DL><p>
<DT><A HREF="https://example.com/f2-now">F2 Now</A></DT>
</DL><p>
</DL><p>`, now+86400, now-86400, now-2*86400))
		links := e.links(u.ID)
		// Undated links show the moment they're imported, so they go after
		// every link dated before then and before one dated later
		equal(t, "urls", urls(links), []string{"https://example.com/f1-oldest", "https://example.com/f1-old",
			"https://example.com/now", "https://example.com/f2-now", "https://example.com/new"})
		if !sort.SliceIsSorted(links, func(a, b int) bool { return links[a].shown().Before(links[b].shown()) }) {
			t.Errorf("ids don't follow the dates shown")
		}
	})

	t.Run("keeps the file's order for links with the same date or no date", func(t *testing.T) {
		u := e.User("ties")
		e.importFile(u, htmlFile, netscape+`<DL><p>
<DT><A HREF="https://example.com/same-c" ADD_DATE="1600000000">Same C</A></DT>
<DT><A HREF="https://example.com/undated-b">Undated B</A></DT>
<DT><A HREF="https://example.com/same-a" ADD_DATE="1600000000">Same A</A></DT>
<DT><A HREF="https://example.com/undated-a">Undated A</A></DT>
<DT><A HREF="https://example.com/older" ADD_DATE="1500000000">Older</A></DT>
</DL><p>`)
		equal(t, "urls", urls(e.links(u.ID)), []string{"https://example.com/older", "https://example.com/same-c",
			"https://example.com/same-a", "https://example.com/undated-b", "https://example.com/undated-a"})
	})

	t.Run("puts the newest imported link on top of the custom order, above the links already there", func(t *testing.T) {
		u := e.User("custom")
		imports := e.collection(u.ID, "Imports", nil)
		e.link(u.ID, imports, "existing-1", 65536)
		e.link(u.ID, imports, "existing-2", 2*65536)
		e.importFile(u, htmlFile, netscape+`<DL><p>
<DT><A HREF="https://example.com/2023" ADD_DATE="1680000000">2023</A></DT>
<DT><A HREF="https://example.com/2022" ADD_DATE="1650000000">2022</A></DT>
<DT><A HREF="https://example.com/2021" ADD_DATE="1620000000">2021</A></DT>
</DL><p>`)
		equal(t, "custom order", e.listed(u.ID, imports, `"collectionOrder" DESC, id DESC`), []string{"https://example.com/2023",
			"https://example.com/2022", "https://example.com/2021", "https://example.com/existing-2", "https://example.com/existing-1"})
	})
}

func jan1(year int) int64 { return time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC).Unix() }

func TestImportHTMLExports(t *testing.T) {
	e := newEnv(t)

	t.Run("imports a Chrome export with its folders, oldest first", func(t *testing.T) {
		u := e.User("chrome")
		// Chrome leaves the DT tags open and puts "Other bookmarks" at the root
		got := e.importFile(u, htmlFile, netscape+fmt.Sprintf(`<!-- This is an automatically generated file.
     It will be read and overwritten.
     DO NOT EDIT! -->
<META HTTP-EQUIV="Content-Type" CONTENT="text/html; charset=UTF-8">
<TITLE>Bookmarks</TITLE>
<H1>Bookmarks</H1>
<DL><p>
    <DT><H3 ADD_DATE="1600000000" LAST_MODIFIED="1700000000" PERSONAL_TOOLBAR_FOLDER="true">Bookmarks bar</H3>
    <DL><p>
        <DT><A HREF="https://news.ycombinator.com/" ADD_DATE="%d" ICON="data:image/png;base64,iVBORw0KGgo=">Hacker News</A>
        <DT><H3 ADD_DATE="1610000000" LAST_MODIFIED="1690000000">Work</H3>
        <DL><p>
            <DT><A HREF="https://jira.example.com/browse/ABC-1" ADD_DATE="%d">ABC-1</A>
            <DT><A HREF="https://docs.example.com/" ADD_DATE="%d">Docs</A>
        </DL><p>
        <DT><A HREF="javascript:void(0)" ADD_DATE="%d">Bookmarklet</A>
    </DL><p>
    <DT><A HREF="https://example.org/other" ADD_DATE="%d">Other</A>
    <DT><H3 ADD_DATE="1600000000" LAST_MODIFIED="1700000000">Mobile bookmarks</H3>
    <DL><p>
        <DT><A HREF="https://m.example.com/" ADD_DATE="%d">Mobile</A>
    </DL><p>
</DL><p>
`, jan1(2021), jan1(2023), jan1(2020), jan1(2022), jan1(2019), jan1(2024)))
		equal(t, "answer", got, ok200)
		equal(t, "collections", e.collections(u.ID), [][2]string{{"Bookmarks bar", "<nil>"}, {"Work", "Bookmarks bar"},
			{"Imports", "<nil>"}, {"Mobile bookmarks", "<nil>"}})
		var links []string
		for _, l := range e.links(u.ID) {
			links = append(links, l.Name+"|"+l.url()+"|"+l.Collection+"|"+l.importDate())
		}
		equal(t, "links", links, []string{
			"Other|https://example.org/other|Imports|2019-01-01T00:00:00.000Z",
			"Docs|https://docs.example.com/|Work|2020-01-01T00:00:00.000Z",
			"Hacker News|https://news.ycombinator.com/|Bookmarks bar|2021-01-01T00:00:00.000Z",
			"Bookmarklet|javascript:void(0)|Bookmarks bar|2022-01-01T00:00:00.000Z",
			"ABC-1|https://jira.example.com/browse/ABC-1|Work|2023-01-01T00:00:00.000Z",
			"Mobile|https://m.example.com/|Mobile bookmarks|2024-01-01T00:00:00.000Z",
		})
	})

	t.Run("imports a Firefox export with its tags and place: links, oldest first", func(t *testing.T) {
		u := e.User("firefox")
		e.importFile(u, htmlFile, netscape+fmt.Sprintf(`<!-- This is an automatically generated file.
     It will be read and overwritten.
     DO NOT EDIT! -->
<META HTTP-EQUIV="Content-Type" CONTENT="text/html; charset=UTF-8">
<meta http-equiv="Content-Security-Policy"
      content="default-src 'self'; script-src 'none'; img-src data: *; object-src 'none'"></meta>
<TITLE>Bookmarks</TITLE>
<H1>Bookmarks Menu</H1>

<DL><p>
    <DT><H3 ADD_DATE="1600000000" LAST_MODIFIED="1600000000">Mozilla Firefox</H3>
    <DL><p>
        <DT><A HREF="https://support.mozilla.org/products/firefox" ADD_DATE="%d" LAST_MODIFIED="1600000001" ICON_URI="https://support.mozilla.org/favicon.ico">Get Help</A>
    </DL><p>
    <HR>
    <DT><H3 ADD_DATE="1600000000" LAST_MODIFIED="1700000000" PERSONAL_TOOLBAR_FOLDER="true">Bookmarks Toolbar</H3>
    <DL><p>
        <DT><A HREF="place:sort=8&amp;maxResults=10" ADD_DATE="%d">Most Visited</A>
        <DT><A HREF="https://www.example.com/tagged" ADD_DATE="%d" LAST_MODIFIED="1690000005" TAGS="reading,tech">Tagged</A>
        <DT><A HREF="https://www.example.com/keyword" ADD_DATE="%d" SHORTCUTURL="ex" LAST_CHARSET="UTF-8">Keyword</A>
    </DL><p>
    <DT><A HREF="https://www.example.com/root" ADD_DATE="%d" TAGS="reading">Root</A>
    <DD>Root description
</DL>
`, jan1(2020), jan1(2020)+152*86400, jan1(2023), jan1(2022), jan1(2021)))
		equal(t, "collections", e.collections(u.ID), [][2]string{{"Mozilla Firefox", "<nil>"}, {"Bookmarks Toolbar", "<nil>"}, {"Imports", "<nil>"}})
		var links []string
		for _, l := range e.links(u.ID) {
			links = append(links, l.Name+"|"+l.url()+"|"+l.Collection+"|"+strings.Join(l.Tags, ",")+"|"+l.Description)
		}
		equal(t, "links", links, []string{
			"Get Help|https://support.mozilla.org/products/firefox|Mozilla Firefox||",
			"Most Visited|place:sort=8&maxResults=10|Bookmarks Toolbar||",
			"Root|https://www.example.com/root|Imports|reading|Root description",
			"Keyword|https://www.example.com/keyword|Bookmarks Toolbar||",
			"Tagged|https://www.example.com/tagged|Bookmarks Toolbar|reading,tech|",
		})
	})

	t.Run("keeps the order of a Safari export, which has no dates", func(t *testing.T) {
		u := e.User("safari")
		// Safari writes no ADD_DATE and no DL around its top folders
		e.importFile(u, htmlFile, netscape+`	<HTML>
	<META HTTP-EQUIV="Content-Type" CONTENT="text/html; charset=UTF-8">
	<Title>Bookmarks</Title>
	<H1>Bookmarks</H1>
	<DT><H3 FOLDED>Favorites</H3>
	<DL><p>
		<DT><A HREF="https://www.wikipedia.org/">Wikipedia</A>
		<DT><A HREF="https://www.apple.com/">Apple</A>
	</DL><p>
	<DT><H3 FOLDED>Bookmarks Menu</H3>
	<DL><p>
	</DL><p>
	<DT><H3 FOLDED id="com.apple.ReadingList">Reading List</H3>
	<DL><p>
		<DT><A HREF="https://example.com/read-later">Read later</A>
		<DD>Preview text from the page
	</DL><p>
	<DT><A HREF="https://example.com/root">Root</A>
</HTML>
`)
		equal(t, "collections", e.collections(u.ID), [][2]string{{"Favorites", "<nil>"}, {"Bookmarks Menu", "<nil>"},
			{"Reading List", "<nil>"}, {"Imports", "<nil>"}})
		var links []string
		for _, l := range e.links(u.ID) {
			links = append(links, l.Name+"|"+l.Collection+"|"+l.importDate()+"|"+l.Description)
		}
		equal(t, "links", links, []string{"Wikipedia|Favorites||", "Apple|Favorites||",
			"Read later|Reading List||Preview text from the page", "Root|Imports||"})
	})

	t.Run("adds a Pinboard export, which lists the newest first, oldest first", func(t *testing.T) {
		u := e.User("pinboard")
		e.importFile(u, htmlFile, netscape+`<META HTTP-EQUIV="Content-Type" CONTENT="text/html; charset=UTF-8">
<TITLE>Pinboard Bookmarks</TITLE>
<H1>Bookmarks</H1>
<DL><p><DT><A HREF="https://a.example/" ADD_DATE="1700000000" PRIVATE="0" TOREAD="1" TAGS="toread,web">Newest</A>
<DD>Pinboard description
<DT><A HREF="https://b.example/" ADD_DATE="1650000000" PRIVATE="1" TOREAD="0" TAGS="">Middle</A>
<DT><A HREF="https://c.example/" ADD_DATE="1650000000" PRIVATE="0" TOREAD="0" TAGS="web">Middle twin</A>
<DT><A HREF="https://d.example/" ADD_DATE="1600000000" PRIVATE="0" TOREAD="0" TAGS="web">Oldest</A>
</DL></p>
`)
		links := e.links(u.ID)
		var got []string
		for _, l := range links {
			got = append(got, l.Name+"|"+l.Collection+"|"+strings.Join(l.Tags, ",")+"|"+l.Description)
		}
		equal(t, "links", got, []string{"Oldest|Imports|web|", "Middle|Imports||", "Middle twin|Imports|web|",
			"Newest|Imports|toread,web|Pinboard description"})
		// The newest is on top of the custom order too
		sort.SliceStable(links, func(a, b int) bool { return links[a].Order > links[b].Order })
		equal(t, "custom order", names(links), []string{"Newest", "Middle twin", "Middle", "Oldest"})
	})

	// These used to fail the whole import with a server error
	t.Run("reads ADD_DATEs written in milliseconds and leaves ones that aren't dates undated", func(t *testing.T) {
		u := e.User("ms")
		got := e.importFile(u, htmlFile, netscape+`<DL><p>
<DT><H3>Dates</H3>
<DL><p>
<DT><A HREF="https://example.com/seconds" ADD_DATE="1700000000">Seconds</A>
<DT><A HREF="https://example.com/milliseconds" ADD_DATE="1650000000000">Milliseconds</A>
<DT><A HREF="https://example.com/word" ADD_DATE="yesterday">Word</A>
<DT><A HREF="https://example.com/iso" ADD_DATE="2021-01-01T00:00:00Z">ISO date</A>
<DT><A HREF="https://example.com/too-big" ADD_DATE="1650000000000000">Too big</A>
<DT><A HREF="https://example.com/old" ADD_DATE="1500000000">Old</A>
</DL><p>
</DL><p>
`)
		equal(t, "answer", got, ok200)
		var dates []string
		for _, l := range e.links(u.ID) {
			dates = append(dates, l.Name+" "+l.importDate())
		}
		equal(t, "dates", dates, []string{"Old 2017-07-14T02:40:00.000Z", "Milliseconds 2022-04-15T05:20:00.000Z",
			"Seconds 2023-11-14T22:13:20.000Z", "Word ", "ISO date ", "Too big "})
	})

	t.Run("stores ADD_DATEs in seconds as before, down to the first moment of year 0 and up to the last second of 9999", func(t *testing.T) {
		u := e.User("bounds")
		got := e.importFile(u, htmlFile, netscape+`<DL><p>
<DT><H3>Dates</H3>
<DL><p>
<DT><A HREF="https://example.com/last" ADD_DATE="253402300799">Last second of 9999</A>
<DT><A HREF="https://example.com/fraction" ADD_DATE="1600000000.75">Fraction</A>
<DT><A HREF="https://example.com/padded" ADD_DATE=" 1500000000 ">Padded</A>
<DT><A HREF="https://example.com/before-1970" ADD_DATE="-86400">Before 1970</A>
<DT><A HREF="https://example.com/first" ADD_DATE="-62167219200">First moment of year 0</A>
</DL><p>
</DL><p>
`)
		equal(t, "answer", got, ok200)
		dates := map[string]string{}
		for _, l := range e.links(u.ID) {
			dates[l.Name] = l.importDate()
		}
		equal(t, "dates", dates, map[string]string{
			"Last second of 9999":    "9999-12-31T23:59:59.000Z",
			"Fraction":               "2020-09-13T12:26:40.750Z",
			"Padded":                 "2017-07-14T02:40:00.000Z",
			"Before 1970":            "1969-12-31T00:00:00.000Z",
			"First moment of year 0": "0000-01-01T00:00:00.000Z",
		})
	})

	t.Run("reads files the way the DOM and himalaya did", func(t *testing.T) {
		// Names keep entities as the serialised DOM wrote them; descriptions
		// come only from the outermost lists; a folder name starting with
		// markup is untitled.
		u := e.User("quirks")
		e.importFile(u, htmlFile, netscape+`<DL><p>
<DT><H3>Fish &amp; Chips</H3>
<DL><p>
<DT><A HREF="https://example.com/fish?a=1&amp;b=2" TAGS="a&amp;b,c">Cod &lt;3 &amp; more</A>
<DD>Nested description
</DL><p>
<DT><H3><b>Bold</b> folder</H3>
<DL><p><DT><A HREF="https://example.com/bold">Bold</A></DL><p>
<DT><A HREF="https://example.com/root">Root</A>
<DD>Outer &amp; description
</DL><p>`)
		equal(t, "collections", e.collections(u.ID), [][2]string{{"Fish &amp; Chips", "<nil>"}, {"Untitled Collection", "<nil>"}, {"Imports", "<nil>"}})
		var links []string
		for _, l := range e.links(u.ID) {
			links = append(links, l.Name+"|"+l.url()+"|"+strings.Join(l.Tags, ",")+"|"+l.Description)
		}
		equal(t, "links", links, []string{
			"Cod &lt;3 &amp; more|https://example.com/fish?a=1&b=2|a&b,c|",
			"Bold|https://example.com/bold||",
			"Root|https://example.com/root||Outer &amp; description",
		})
	})
}

func TestImportHTMLOtherAccounts(t *testing.T) {
	e := newEnv(t)
	other := e.User("other")
	othersRecipes := e.collection(other.ID, "Recipes", nil)
	othersImports := e.collection(other.ID, "Imports", nil)
	u := e.User("importer")
	shared := e.collection(other.ID, "Shared", nil)
	e.Exec(`INSERT INTO "UsersAndCollections" ("userId", "collectionId", "canCreate", "canUpdate", "canDelete", "updatedAt")
		VALUES ($1, $2, true, true, true, now())`, u.ID, shared)
	othersTag := e.id(`INSERT INTO "Tag" (name, "ownerId", "updatedAt") VALUES ('food', $1, now()) RETURNING id`, other.ID)

	e.importFile(u, htmlFile, netscape+`<DL><p>
<DT><A HREF="https://example.com/accounts-root" ADD_DATE="1700000000" TAGS="food">Root</A>
<DT><H3>Recipes</H3>
<DL><p>
<DT><A HREF="https://example.com/accounts-soup" ADD_DATE="1650000000" TAGS="food">Soup</A>
</DL><p>
<DT><H3>Shared</H3>
<DL><p>
<DT><A HREF="https://example.com/accounts-shared" ADD_DATE="1600000000">Shared</A>
</DL><p>
</DL><p>`)
	links := e.links(u.ID)
	equal(t, "count", len(links), 3)
	for _, l := range links {
		equal(t, "owner of "+l.Name, l.CollectionOf, u.ID)
		for _, owner := range l.TagOwners {
			equal(t, "tag owner of "+l.Name, owner, u.ID)
		}
		if l.CollectionID == othersRecipes || l.CollectionID == othersImports || l.CollectionID == shared {
			t.Errorf("%s went into another account's collection", l.Name)
		}
	}
	var tagged int
	e.Deps.Pool.QueryRow(t.Context(), `SELECT count(*) FROM "_LinkToTag" WHERE "B" = $1`, othersTag).Scan(&tagged)
	equal(t, "links with the other account's tag", tagged, 0)
}
