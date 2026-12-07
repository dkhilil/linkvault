package migration

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/api/apitest"
)

// Ports importers.integration.test.ts.

type entry struct {
	url  string
	date *time.Time
}

func dated(url string, t time.Time) entry { return entry{url, &t} }

// wallabagDate is how Wallabag writes dates: in its server's zone, the
// offset after the seconds without a colon (2016-08-18T19:16:42+0200).
func wallabagDate(t time.Time) string {
	return t.In(time.FixedZone("", 2*3600)).Format("2006-01-02T15:04:05") + "+0200"
}

// fileImporter imports a file listing entries in the given order.
type fileImporter struct {
	format        string
	datesOptional bool // Linkwarden backups always carry a date
	run           func(e env, u apitest.User, entries []entry) answer
}

var fileImporters = []fileImporter{
	{"Linkwarden", false, func(e env, u apitest.User, entries []entry) answer {
		links := []any{}
		for _, en := range entries {
			links = append(links, map[string]any{"url": en.url, "name": en.url, "importDate": nil, "createdAt": iso(*en.date), "tags": []any{}})
		}
		return e.importFile(u, linkwarden, map[string]any{"collections": []any{map[string]any{"name": "Backup", "links": links}}, "pinnedLinks": []any{}})
	}},
	{"Wallabag", true, func(e env, u apitest.User, entries []entry) answer {
		items := []any{}
		for i, en := range entries {
			item := map[string]any{"id": i + 1, "url": en.url, "title": en.url, "tags": []any{}}
			if en.date != nil {
				item["created_at"] = wallabagDate(*en.date)
			}
			items = append(items, item)
		}
		return e.importFile(u, wallabag, items)
	}},
	{"Omnivore", true, func(e env, u apitest.User, entries []entry) answer {
		items := []any{}
		for _, en := range entries {
			item := map[string]any{"url": en.url, "title": en.url, "labels": []any{}}
			if en.date != nil {
				item["savedAt"] = iso(*en.date)
			}
			items = append(items, item)
		}
		return e.importFile(u, omnivore, items)
	}},
	{"Pocket", true, func(e env, u apitest.User, entries []entry) answer {
		lines := []string{"title,url,time_added,cursor,tags,status"}
		for _, en := range entries {
			added := ""
			if en.date != nil {
				added = fmt.Sprint(en.date.Unix())
			}
			lines = append(lines, en.url+","+en.url+","+added+",,,unread")
		}
		return e.importFile(u, pocket, strings.Join(lines, "\n"))
	}},
}

// listed is the urls a link list shows, top to bottom: by id (newest or
// oldest first), or in custom order within one collection.
func (e env) listed(userID, collectionID int, order string) []string {
	e.T.Helper()
	rows, err := e.Deps.Pool.Query(context.Background(), `SELECT url FROM "Link" WHERE "createdById" = $1 AND "collectionId" = $2 ORDER BY `+order,
		userID, collectionID)
	if err != nil {
		e.T.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var url string
		rows.Scan(&url)
		out = append(out, url)
	}
	return out
}

func TestImportersOrder(t *testing.T) {
	for _, imp := range fileImporters {
		t.Run(imp.format, func(t *testing.T) {
			e := newEnv(t)

			t.Run("adds links oldest first when the file lists the newest first", func(t *testing.T) {
				u := e.User("order")
				got := imp.run(e, u, []entry{
					dated("https://example.com/2024", utc("2024-04-01T10:00:00Z")),
					dated("https://example.com/2023", utc("2023-03-01T10:00:00Z")),
					dated("https://example.com/2021", utc("2021-01-01T10:00:00Z")),
					dated("https://example.com/2022", utc("2022-02-01T10:00:00Z")),
				})
				equal(t, "answer", got, ok200)
				equal(t, "urls", urls(e.links(u.ID)), []string{"https://example.com/2021", "https://example.com/2022",
					"https://example.com/2023", "https://example.com/2024"})
			})

			t.Run("keeps the file's order for links with the same date", func(t *testing.T) {
				u := e.User("same")
				date := utc("2022-06-01T10:00:00Z")
				imp.run(e, u, []entry{dated("https://example.com/c", date), dated("https://example.com/older", utc("2020-06-01T10:00:00Z")),
					dated("https://example.com/a", date), dated("https://example.com/b", date)})
				equal(t, "urls", urls(e.links(u.ID)), []string{"https://example.com/older", "https://example.com/c",
					"https://example.com/a", "https://example.com/b"})
			})

			t.Run("lists the import by the dates it shows", func(t *testing.T) {
				u := e.User("listed")
				imp.run(e, u, []entry{dated("https://example.com/new", daysAgo(1)), dated("https://example.com/old", daysAgo(30)),
					dated("https://example.com/mid", daysAgo(7))})
				c := e.links(u.ID)[0].CollectionID
				newestFirst := []string{"https://example.com/new", "https://example.com/mid", "https://example.com/old"}
				equal(t, "newest first", e.listed(u.ID, c, "id DESC"), newestFirst)
				equal(t, "oldest first", e.listed(u.ID, c, "id ASC"), []string{newestFirst[2], newestFirst[1], newestFirst[0]})
				// A fresh import's custom order starts out the same as newest first
				equal(t, "custom", e.listed(u.ID, c, `"collectionOrder" DESC, id DESC`), newestFirst)
			})

			if !imp.datesOptional {
				return
			}
			t.Run("adds undated links as of the import, after past dates and before future ones", func(t *testing.T) {
				u := e.User("undated")
				imp.run(e, u, []entry{dated("https://example.com/future", daysAgo(-1)), {url: "https://example.com/undated-1"},
					dated("https://example.com/past", daysAgo(1)), {url: "https://example.com/undated-2"}})
				links := e.links(u.ID)
				equal(t, "urls", urls(links), []string{"https://example.com/past", "https://example.com/undated-1",
					"https://example.com/undated-2", "https://example.com/future"})
				if !sort.SliceIsSorted(links, func(a, b int) bool { return links[a].shown().Before(links[b].shown()) }) {
					t.Errorf("ids don't follow the dates shown: %+v", links)
				}
			})
		})
	}
}

func TestImportLinkwarden(t *testing.T) {
	e := newEnv(t)
	backup := map[string]any{
		"collections": []any{
			map[string]any{"name": " Reading ", "description": "Long reads", "color": "#123456", "links": []any{
				map[string]any{"url": "https://example.com/reading-newest", "name": "Reading newest", "description": "The newest one",
					"importDate": nil, "createdAt": "2023-03-01T10:00:00.000Z", "tags": []any{map[string]any{"name": "news"}}},
				// An import date wins over the date it was added
				map[string]any{"url": "https://example.com/reading-mid", "name": "Reading mid", "description": "",
					"importDate": "2022-06-01T10:00:00.000Z", "createdAt": "2024-01-01T10:00:00.000Z", "tags": []any{}},
				map[string]any{"url": "not a url", "name": "Broken", "importDate": nil, "createdAt": "2019-01-01T10:00:00.000Z", "tags": []any{}},
				map[string]any{"url": "https://example.com/reading-oldest", "name": "Reading oldest", "importDate": nil,
					"createdAt": "2020-01-01T10:00:00.000Z", "tags": []any{map[string]any{"name": "news"}, map[string]any{"name": "tech"}}},
			}},
			map[string]any{"name": "Recipes", "description": "", "color": "#654321", "links": []any{
				map[string]any{"url": "https://example.com/recipes-newest", "name": "Recipes newest", "importDate": nil,
					"createdAt": "2023-06-01T10:00:00.000Z", "tags": []any{map[string]any{"name": "food"}}},
				map[string]any{"url": "https://example.com/recipes-oldest", "name": "Recipes oldest", "importDate": nil,
					"createdAt": "2021-01-01T10:00:00.000Z", "tags": []any{}},
			}},
		},
		"pinnedLinks": []any{map[string]any{"url": "https://example.com/reading-mid"}},
	}

	t.Run("imports every collection and link with its details", func(t *testing.T) {
		u := e.User("lw")
		equal(t, "answer", e.importFile(u, linkwarden, backup), ok200)

		type collection struct {
			Name, Description, Color string
			ParentID                 *int
		}
		rows, _ := e.Deps.Pool.Query(context.Background(), `SELECT name, description, color, "parentId" FROM "Collection" WHERE "ownerId" = $1 ORDER BY id`, u.ID)
		var collections []collection
		for rows.Next() {
			var c collection
			rows.Scan(&c.Name, &c.Description, &c.Color, &c.ParentID)
			collections = append(collections, c)
		}
		rows.Close()
		// Collections are still created in the order the backup lists them
		equal(t, "collections", collections, []collection{{"Reading", "Long reads", "#123456", nil}, {"Recipes", "", "#654321", nil}})

		type link struct{ URL, Name, Description, ImportDate, Collection, Tags string }
		var got []link
		links := e.links(u.ID)
		for _, l := range byURL(links) {
			got = append(got, link{l.url(), l.Name, l.Description, l.importDate(), l.Collection, strings.Join(l.Tags, ",")})
		}
		equal(t, "links", got, []link{
			{"https://example.com/reading-mid", "Reading mid", "", "2022-06-01T10:00:00.000Z", "Reading", ""},
			{"https://example.com/reading-newest", "Reading newest", "The newest one", "2023-03-01T10:00:00.000Z", "Reading", "news"},
			{"https://example.com/reading-oldest", "Reading oldest", "", "2020-01-01T10:00:00.000Z", "Reading", "news,tech"},
			{"https://example.com/recipes-newest", "Recipes newest", "", "2023-06-01T10:00:00.000Z", "Recipes", "food"},
			{"https://example.com/recipes-oldest", "Recipes oldest", "", "2021-01-01T10:00:00.000Z", "Recipes", ""},
		})

		// Each collection numbers its own links one step apart, and its
		// custom order puts its newest link on top
		orders := map[string][]float64{}
		for _, l := range links {
			orders[l.Collection] = append(orders[l.Collection], l.Order)
		}
		equal(t, "orders", orders, map[string][]float64{"Reading": {65536, 131072, 196608}, "Recipes": {65536, 131072}})

		var pinned []string
		for _, l := range links {
			if l.Pinned {
				pinned = append(pinned, l.url())
			}
		}
		equal(t, "pinned", pinned, []string{"https://example.com/reading-mid"})
	})

	t.Run("adds the links of every collection oldest first, so ids follow the dates across the backup", func(t *testing.T) {
		u := e.User("lw-order")
		e.importFile(u, linkwarden, backup)
		equal(t, "urls", urls(e.links(u.ID)), []string{"https://example.com/reading-oldest", "https://example.com/recipes-oldest",
			"https://example.com/reading-mid", "https://example.com/reading-newest", "https://example.com/recipes-newest"})
	})
}

func TestImportWallabag(t *testing.T) {
	e := newEnv(t)

	t.Run("imports every entry with its details", func(t *testing.T) {
		u := e.User("wb")
		got := e.importFile(u, wallabag, []any{
			map[string]any{"id": 2, "url": "https://example.com/starred", "title": "Starred", "content": "<p>Starred content</p>",
				"created_at": "2023-05-10T08:26:39+02:00", "is_starred": 1, "tags": []any{"news", "tech"}},
			map[string]any{"id": 3, "url": "https://example.com/undated", "title": "Undated", "content": "", "is_starred": 0, "tags": []any{}},
			map[string]any{"id": 4, "url": "", "title": "No url", "tags": []any{}},
			map[string]any{"id": 5, "url": "not a url", "title": "Broken", "tags": []any{}},
			map[string]any{"id": 1, "url": "https://example.com/plain", "title": "Plain", "content": "Plain content",
				"created_at": "2021-05-10T08:26:39+02:00", "is_starred": 0, "tags": []any{"news"}},
		})
		equal(t, "answer", got, ok200)
		equal(t, "collections", e.collections(u.ID), [][2]string{{"Imports", "<nil>"}})

		type link struct {
			URL, Name, TextContent, ImportDate, Tags string
			Pinned                                   bool
		}
		var links []link
		for _, l := range byURL(e.links(u.ID)) {
			links = append(links, link{l.url(), l.Name, *l.TextContent, l.importDate(), strings.Join(l.Tags, ","), l.Pinned})
		}
		equal(t, "links", links, []link{
			{"https://example.com/plain", "Plain", "Plain content", "2021-05-10T06:26:39.000Z", "news", false},
			{"https://example.com/starred", "Starred", "<p>Starred content</p>", "2023-05-10T06:26:39.000Z", "news,tech", true},
			{"https://example.com/undated", "Undated", "", "", "", false},
		})
	})

	t.Run("reads dates the way a Wallabag export writes them", func(t *testing.T) {
		u := e.User("wb-dates")
		entry := func(id int, createdAt string, starred int) map[string]any {
			return map[string]any{"is_archived": 0, "is_starred": starred, "tags": []any{}, "is_public": false, "id": id,
				"title": fmt.Sprintf("Entry %d", id), "url": fmt.Sprintf("https://example.com/entry-%d", id),
				"content": fmt.Sprintf("<p>Entry %d</p>", id), "created_at": createdAt, "updated_at": createdAt,
				"published_by": []any{}, "annotations": []any{}, "mimetype": "text/html; charset=utf-8", "language": "en",
				"reading_time": 1, "domain_name": "example.com", "preview_picture": nil, "http_status": "200", "headers": map[string]any{}}
		}
		got := e.importFile(u, wallabag, []any{entry(3, "2023-05-10T08:26:39+0200", 1), entry(2, "2022-01-01T20:00:00-0530", 0),
			entry(1, "2021-05-10T08:26:39+0000", 0)})
		equal(t, "answer", got, ok200)
		var dates []string
		var pinned []bool
		for _, l := range e.links(u.ID) {
			dates = append(dates, l.url()+" "+l.importDate())
			pinned = append(pinned, l.Pinned)
		}
		equal(t, "dates", dates, []string{"https://example.com/entry-1 2021-05-10T08:26:39.000Z",
			"https://example.com/entry-2 2022-01-02T01:30:00.000Z", "https://example.com/entry-3 2023-05-10T06:26:39.000Z"})
		equal(t, "pinned", pinned, []bool{false, false, true})
	})

	t.Run("stores dates with a colon in the offset the same as when they were passed on as text", func(t *testing.T) {
		u := e.User("wb-rfc3339")
		dates := map[string]string{
			"2016-08-18T19:16:42Z":          "2016-08-18T19:16:42.000Z",
			"2016-08-18T19:16:42+02:00":     "2016-08-18T17:16:42.000Z",
			"2016-08-18T19:16:42-00:00":     "2016-08-18T19:16:42.000Z",
			"2016-08-18T19:16:42.123+05:30": "2016-08-18T13:46:42.123Z",
			"2016-08-18T19:16:42.123456Z":   "2016-08-18T19:16:42.123Z",
			"2016-08-18 19:16:42-01:00":     "2016-08-18T20:16:42.000Z",
			"2016-08-18t19:16:42z":          "2016-08-18T19:16:42.000Z",
		}
		var items []any
		i := 0
		for createdAt := range dates {
			i++
			items = append(items, map[string]any{"id": i, "url": fmt.Sprintf("https://example.com/entry-%d", i), "title": createdAt,
				"created_at": createdAt, "tags": []any{}})
		}
		equal(t, "answer", e.importFile(u, wallabag, items), ok200)
		got := map[string]string{}
		for _, l := range e.links(u.ID) {
			got[l.Name] = l.importDate()
		}
		equal(t, "dates", got, dates)
	})
}

func TestImportOmnivore(t *testing.T) {
	e := newEnv(t)
	u := e.User("om")
	got := e.importFile(u, omnivore, []any{
		map[string]any{"url": "https://example.com/labelled", "title": "Labelled", "description": "With labels",
			"thumbnail": "https://example.com/thumb.png", "labels": []any{"news", "tech"}, "savedAt": "2024-02-01T10:00:00.000Z"},
		map[string]any{"url": "", "title": "No url"},
		map[string]any{"url": "https://example.com/undated", "title": "Undated"},
		map[string]any{"url": "https://example.com/plain", "title": "Plain", "description": "", "labels": []any{},
			"savedAt": "2022-02-01T10:00:00.000Z"},
	})
	equal(t, "answer", got, ok200)
	equal(t, "collections", e.collections(u.ID), [][2]string{{"Omnivore Imports", "<nil>"}})

	type link struct{ URL, Name, Description, Image, ImportDate, Tags string }
	var links []link
	for _, l := range byURL(e.links(u.ID)) {
		links = append(links, link{l.url(), l.Name, l.Description, *l.Image, l.importDate(), strings.Join(l.Tags, ",")})
	}
	equal(t, "links", links, []link{
		{"https://example.com/labelled", "Labelled", "With labels", "https://example.com/thumb.png", "2024-02-01T10:00:00.000Z", "news,tech"},
		{"https://example.com/plain", "Plain", "", "", "2022-02-01T10:00:00.000Z", ""},
		{"https://example.com/undated", "Undated", "", "", "", ""},
	})
}

func TestImportPocket(t *testing.T) {
	e := newEnv(t)
	u := e.User("pk")
	got := e.importFile(u, pocket, strings.Join([]string{
		"title,url,time_added,cursor,tags,status",
		"Tagged,https://example.com/tagged,1700000000,,news|tech,unread",
		"No url,,1600000000,,,unread",
		"Undated,https://example.com/undated,,,,archive",
		"Plain,https://example.com/plain,1500000000,,,unread",
	}, "\n"))
	equal(t, "answer", got, ok200)
	equal(t, "collections", e.collections(u.ID), [][2]string{{"Imports", "<nil>"}})

	type link struct{ URL, Name, ImportDate, Tags string }
	var links []link
	for _, l := range byURL(e.links(u.ID)) {
		links = append(links, link{l.url(), l.Name, l.importDate(), strings.Join(l.Tags, ",")})
	}
	equal(t, "links", links, []link{
		{"https://example.com/plain", "Plain", iso(time.Unix(1500000000, 0)), ""},
		{"https://example.com/tagged", "Tagged", iso(time.Unix(1700000000, 0)), "news,tech"},
		{"https://example.com/undated", "Undated", "", ""},
	})
}
