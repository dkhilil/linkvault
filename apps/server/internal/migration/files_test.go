package migration

import (
	"encoding/json"
	"strings"
	"testing"
)

// Ports the backups, dates and cut text of importFiles.integration.test.ts
// and importEdgeCases.integration.test.ts.

// savedLink is a link the way a backup lists it.
func savedLink(name, createdAt string, extra ...map[string]any) map[string]any {
	l := map[string]any{"url": "https://example.com/" + name, "name": name, "description": "", "importDate": nil,
		"createdAt": createdAt, "tags": []any{}}
	for _, x := range extra {
		for k, v := range x {
			l[k] = v
		}
	}
	return l
}

func backupOf(collections ...any) map[string]any {
	return map[string]any{"collections": collections, "pinnedLinks": []any{}}
}

func TestRestoreExportedBackup(t *testing.T) {
	e := newEnv(t)
	// Its links were added newest first and one was updated afterwards, as
	// preserving does, so the backup doesn't list them by date
	source := e.User("source")
	reading := e.id(`INSERT INTO "Collection" (name, description, color, "ownerId", "createdById", "updatedAt")
		VALUES ('Reading', 'Long reads', '#123456', $1, $1, now()) RETURNING id`, source.ID)
	child := e.collection(source.ID, "Child", &reading)
	recipes := e.collection(source.ID, "Recipes", nil)
	order := 0.0
	link := func(url *string, name string, collectionID int, createdAt, importDate, description string, tags ...string) int {
		order += 65536
		var imported *string
		if importDate != "" {
			imported = &importDate
		}
		id := e.id(`INSERT INTO "Link" (url, name, description, "collectionId", "createdById", "collectionOrder", "createdAt", "importDate", "updatedAt")
			VALUES ($1, $2, $3, $4, $5, $6, $7::timestamp, $8::timestamp, now()) RETURNING id`,
			url, name, description, collectionID, source.ID, order, createdAt, imported)
		for _, tag := range tags {
			tagID := e.id(`INSERT INTO "Tag" (name, "ownerId", "updatedAt") VALUES ($1, $2, now())
				ON CONFLICT (name, "ownerId") DO UPDATE SET name = EXCLUDED.name RETURNING id`, tag, source.ID)
			e.Exec(`INSERT INTO "_LinkToTag" ("A", "B") VALUES ($1, $2)`, id, tagID)
		}
		return id
	}
	s := func(v string) *string { return &v }
	newest := link(s("https://example.com/reading-2024"), "Reading 2024", reading, "2024-03-01T10:00:00Z", "", "Newest", "news")
	// A date from an earlier import wins over the date it was added
	link(s("https://example.com/child-2023"), "Child 2023", child, "2023-07-01T10:00:00Z", "2019-02-01T10:00:00Z", "", "news", "tech")
	pinned := link(s("https://example.com/recipes-2022"), "Recipes 2022", recipes, "2022-05-01T10:00:00Z", "", "")
	e.Exec(`UPDATE "Link" SET type = 'pdf' WHERE id = $1`, link(nil, "Uploaded file", reading, "2021-09-01T10:00:00Z", "", ""))
	link(s("https://example.com/reading-2020"), "Reading 2020", reading, "2020-01-01T10:00:00Z", "", "", "tech")
	e.Exec(`INSERT INTO "_PinnedLinks" ("A", "B") VALUES ($1, $3), ($2, $3)`, newest, pinned, source.ID)
	e.Exec(`UPDATE "Link" SET "textContent" = 'Preserved', "lastPreserved" = now() WHERE id = $1`, newest)

	r := e.Request("GET", "/api/v1/migration", nil, source.Token)
	equal(t, "export status", r.Code, 200)
	equal(t, "disposition", r.Header.Get("Content-Disposition"), "attachment; filename=backup.json")
	file := string(r.Body)

	target := e.User("target")
	equal(t, "answer", e.importFile(target, linkwarden, file), ok200)

	// Collections come back flattened, in the order the backup lists them
	var parsed struct{ Collections []struct{ Name string } }
	json.Unmarshal(r.Body, &parsed)
	var listed [][2]string
	for _, c := range parsed.Collections {
		listed = append(listed, [2]string{c.Name, "<nil>"})
	}
	equal(t, "collections", e.collections(target.ID), listed)

	type restored struct {
		Name, URL, Description, ImportDate, Collection, Tags string
		Pinned                                               bool
	}
	var got []restored
	for _, l := range e.links(target.ID) {
		got = append(got, restored{l.Name, l.url(), l.Description, l.importDate(), l.Collection, strings.Join(l.Tags, ","), l.Pinned})
	}
	equal(t, "links", got, []restored{
		{"Child 2023", "https://example.com/child-2023", "", "2019-02-01T10:00:00.000Z", "Child", "news,tech", false},
		{"Reading 2020", "https://example.com/reading-2020", "", "2020-01-01T10:00:00.000Z", "Reading", "tech", false},
		{"Uploaded file", "<nil>", "", "2021-09-01T10:00:00.000Z", "Reading", "", false},
		{"Recipes 2022", "https://example.com/recipes-2022", "", "2022-05-01T10:00:00.000Z", "Recipes", "", true},
		{"Reading 2024", "https://example.com/reading-2024", "Newest", "2024-03-01T10:00:00.000Z", "Reading", "news", true},
	})
}

func TestImportLinkwardenTags(t *testing.T) {
	e := newEnv(t)
	// Tags looked up by the name they're created with, so spellings that
	// differ only by spaces are one tag.
	for _, c := range []struct{ name, newer, older string }{
		{"the newer one adds a space", "news ", "news"},
		{"the older one adds a space", "news", "news "},
		{"both add a space", " news", " news"},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := e.User("tags")
			tag := func(name string) map[string]any { return map[string]any{"name": name} }
			got := e.importFile(u, linkwarden, backupOf(map[string]any{"name": "Tags", "links": []any{
				savedLink("newer", "2023-01-01T00:00:00.000Z", map[string]any{"tags": []any{tag(c.newer)}}),
				savedLink("older", "2020-01-01T00:00:00.000Z", map[string]any{"tags": []any{tag(c.older)}}),
				savedLink("both", "2024-01-01T00:00:00.000Z", map[string]any{"tags": []any{tag(c.newer), tag(c.older)}}),
			}}))
			equal(t, "answer", got, ok200)
			var tags []string
			for _, l := range e.links(u.ID) {
				tags = append(tags, l.Name+":"+strings.Join(l.Tags, ","))
			}
			equal(t, "tags", tags, []string{"older:news", "newer:news", "both:news"})
		})
	}
}

func TestImportLinkwardenEdgeCases(t *testing.T) {
	e := newEnv(t)
	three := []any{savedLink("a-2021", "2021-03-01T10:00:00.000Z"), savedLink("b-2022", "2022-03-01T10:00:00.000Z"),
		savedLink("c-2020", "2020-03-01T10:00:00.000Z")}

	// What the Node.js importer did, kept as it was: these files are never
	// written by an export of this version.
	for _, c := range []struct {
		name  string
		file  map[string]any
		want  answer
		links []string
	}{
		// Before 2.5.0 exports listed no pins: the pins are read after the
		// first link, which stops the import.
		{"a backup without pins stops after its first link",
			map[string]any{"collections": []any{map[string]any{"name": "Reading", "links": three}}},
			stoppedAfter(1, 3), []string{"c-2020"}},
		{"a backup with an empty entry among its pins stops after its first link",
			map[string]any{"collections": []any{map[string]any{"name": "Reading", "links": three}},
				"pinnedLinks": []any{nil, map[string]any{"url": "https://example.com/b-2022"}}},
			stoppedAfter(1, 3), []string{"c-2020"}},
		// Every collection is created before any link is added
		{"a collection without a name stops the import before any link",
			backupOf(map[string]any{"name": "First", "links": []any{savedLink("first-2021", "2021-03-01T10:00:00.000Z")}},
				map[string]any{"name": nil, "links": []any{savedLink("bad-2022", "2022-03-01T10:00:00.000Z")}}),
			stoppedAfter(0, 2), nil},
		{"a description that's a number stops the import before any link",
			backupOf(map[string]any{"name": "Bad", "description": 5, "links": []any{savedLink("bad", "2022-03-01T10:00:00.000Z")}}),
			stoppedAfter(0, 1), nil},
		{"a color that's a number stops the import before any link",
			backupOf(map[string]any{"name": "Bad", "color": 7, "links": []any{savedLink("bad", "2022-03-01T10:00:00.000Z")}}),
			stoppedAfter(0, 1), nil},
		// A link it can't read stops the import there, after every link
		// dated before it
		{"stops at a link without a tags list, after every link dated before it",
			backupOf(map[string]any{"name": "Reading", "links": []any{
				savedLink("newest-2022", "2022-03-01T10:00:00.000Z"),
				savedLink("no-tags-2021", "2021-03-01T10:00:00.000Z", map[string]any{"tags": nil}),
				savedLink("oldest-2020", "2020-03-01T10:00:00.000Z"),
			}}),
			stoppedAfter(1, 3), []string{"oldest-2020"}},
		// A date that can't be stored goes last and stops the import there
		{"saves every other link before a link without dates stops it",
			backupOf(map[string]any{"name": "A", "links": []any{
				savedLink("a-new", "2022-01-01T00:00:00.000Z"),
				map[string]any{"url": "https://example.com/undated", "name": "Undated", "tags": []any{}},
				savedLink("a-old", "2020-01-01T00:00:00.000Z"),
			}}, map[string]any{"name": "B", "links": []any{savedLink("b", "2021-01-01T00:00:00.000Z")}}),
			stoppedAfter(3, 4), []string{"a-old", "b", "a-new"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := e.User("edge")
			equal(t, "answer", e.importFile(u, linkwarden, c.file), c.want)
			equal(t, "links", names(e.links(u.ID)), c.links)
		})
	}

	t.Run("a backup without collections fails", func(t *testing.T) {
		u := e.User("edge")
		r := e.Request("POST", "/api/v1/migration", map[string]any{"format": linkwarden, "data": `{"pinnedLinks":[]}`}, u.Token)
		equal(t, "status", r.Code, 500)
	})
}

func TestImportStopsAtDatesItCantStore(t *testing.T) {
	e := newEnv(t)

	t.Run("Pocket: a time_added that isn't a number", func(t *testing.T) {
		u := e.User("pk")
		got := e.importFile(u, pocket, strings.Join([]string{"title,url,time_added,cursor,tags,status",
			"New,https://example.com/new,1700000000,,,unread", "Bad,https://example.com/bad,yesterday,,,unread",
			"Undated,https://example.com/undated,,,,unread", "Old,https://example.com/old,1400000000,,,unread"}, "\n"))
		equal(t, "answer", got, stoppedAfter(3, 4))
		equal(t, "links", names(e.links(u.ID)), []string{"Old", "New", "Undated"})
	})

	t.Run("Omnivore: a savedAt that isn't a date", func(t *testing.T) {
		u := e.User("om")
		got := e.importFile(u, omnivore, []any{
			map[string]any{"url": "https://example.com/new", "title": "New", "savedAt": "2024-01-01T00:00:00.000Z", "labels": []any{}},
			map[string]any{"url": "https://example.com/bad", "title": "Bad", "savedAt": "soon", "labels": []any{}},
			map[string]any{"url": "https://example.com/undated", "title": "Undated", "labels": []any{}},
			map[string]any{"url": "https://example.com/old", "title": "Old", "savedAt": "2020-01-01T00:00:00.000Z", "labels": []any{}},
		})
		equal(t, "answer", got, stoppedAfter(3, 4))
		equal(t, "links", names(e.links(u.ID)), []string{"Old", "New", "Undated"})
	})

	t.Run("Wallabag: a created_at it can't read", func(t *testing.T) {
		u := e.User("wb")
		got := e.importFile(u, wallabag, []any{
			map[string]any{"id": 1, "url": "https://example.com/garbage", "title": "Garbage", "created_at": "not a date", "tags": []any{}},
			map[string]any{"id": 2, "url": "https://example.com/new", "title": "New", "created_at": "2023-05-10T08:26:39+0200", "tags": []any{}},
			map[string]any{"id": 3, "url": "https://example.com/undated", "title": "Undated", "tags": []any{}},
			map[string]any{"id": 4, "url": "https://example.com/old", "title": "Old", "created_at": "2020-05-10T08:26:39+0200", "tags": []any{}},
		})
		equal(t, "answer", got, stoppedAfter(3, 4))
		var dates []string
		for _, l := range e.links(u.ID) {
			dates = append(dates, l.Name+" "+l.importDate())
		}
		equal(t, "links", dates, []string{"Old 2020-05-10T06:26:39.000Z", "New 2023-05-10T06:26:39.000Z", "Undated "})
	})

	t.Run("Wallabag: content with a NUL character, which the database refuses", func(t *testing.T) {
		u := e.User("nul")
		got := e.importFile(u, wallabag, []any{
			map[string]any{"url": "https://example.com/nul-2023", "title": "Nul 2023", "content": "<p>before\u0000after</p>",
				"created_at": "2023-03-01T10:00:00+0200", "tags": []any{}},
			map[string]any{"url": "https://example.com/fine-2021", "title": "Fine 2021", "content": "<p>fine</p>",
				"created_at": "2021-03-01T10:00:00+0200", "tags": []any{}},
			map[string]any{"url": "https://example.com/fine-2024", "title": "Fine 2024", "created_at": "2024-03-01T10:00:00+0200", "tags": []any{}},
		})
		equal(t, "answer", got, stoppedAfter(1, 3))
		equal(t, "links", names(e.links(u.ID)), []string{"Fine 2021"})
	})

	t.Run("Omnivore: a title that ends in half an emoji saves without the half", func(t *testing.T) {
		u := e.User("half")
		got := e.importFile(u, omnivore, `[{"url":"https://example.com/half","title":"Half \ud83d","savedAt":"2021-03-01T10:00:00.000Z","labels":["half \ud83d"]},`+
			`{"url":"https://example.com/whole","title":"Whole","savedAt":"2022-03-01T10:00:00.000Z","labels":[]}]`)
		equal(t, "answer", got, ok200)
		var links []string
		for _, l := range e.links(u.ID) {
			links = append(links, l.Name+":"+strings.Join(l.Tags, ","))
		}
		// The text is trimmed before the half is left out, hence the spaces
		equal(t, "links", links, []string{"Half :half ", "Whole:"})
	})
}

// Text that runs past a limit with an emoji across the cut: what's saved is
// the text before the emoji.
func TestImportCutsThroughEmoji(t *testing.T) {
	e := newEnv(t)
	pastLimit := func(length int, letter string) string { return strings.Repeat(letter, length-1) + "😀 and more" }
	kept := func(length int, letter string) string { return strings.Repeat(letter, length-1) }
	start := "https://example.com/"
	longURL := start + strings.Repeat("u", 2047-len(start)-1) + "😀/more"
	keptURL := start + strings.Repeat("u", 2047-len(start)-1)

	type link struct{ Collection, URL, Name, Description, Text, Tags string }
	read := func(userID int) []link {
		var out []link
		for _, l := range e.links(userID) {
			text := ""
			if l.TextContent != nil {
				text = *l.TextContent
			}
			out = append(out, link{l.Collection, l.url(), l.Name, l.Description, text, strings.Join(l.Tags, ",")})
		}
		return out
	}

	t.Run("bookmarks file", func(t *testing.T) {
		u := e.User("html")
		got := e.importFile(u, htmlFile, netscape+`<DL><p>
<DT><H3>`+pastLimit(254, "f")+`</H3>
<DL><p>
<DT><A HREF="https://example.com/in-folder" ADD_DATE="1600000000">In folder</A>
</DL><p>
<DT><A HREF="`+longURL+`" ADD_DATE="1700000000" TAGS="`+pastLimit(49, "t")+`">`+pastLimit(254, "n")+`</A>
<DD>`+pastLimit(254, "d")+`
</DL><p>
`)
		equal(t, "answer", got, ok200)
		equal(t, "links", read(u.ID), []link{
			{kept(254, "f"), "https://example.com/in-folder", "In folder", "", "", ""},
			{"Imports", keptURL, kept(254, "n"), kept(254, "d"), "", kept(49, "t")},
		})
	})

	t.Run("Linkwarden backup", func(t *testing.T) {
		u := e.User("lw")
		got := e.importFile(u, linkwarden, backupOf(map[string]any{"name": pastLimit(254, "f"), "description": pastLimit(254, "c"),
			"color": pastLimit(50, "#"), "links": []any{map[string]any{"url": longURL, "name": pastLimit(254, "n"),
				"description": pastLimit(254, "d"), "importDate": nil, "createdAt": "2024-01-01T00:00:00.000Z",
				"tags": []any{map[string]any{"name": pastLimit(49, "t")}}}}}))
		equal(t, "answer", got, ok200)
		equal(t, "links", read(u.ID), []link{{kept(254, "f"), keptURL, kept(254, "n"), kept(254, "d"), "", kept(49, "t")}})
		var description, color string
		e.Deps.Pool.QueryRow(t.Context(), `SELECT description, color FROM "Collection" WHERE "ownerId" = $1`, u.ID).Scan(&description, &color)
		equal(t, "collection", []string{description, color}, []string{kept(254, "c"), kept(50, "#")})
	})

	t.Run("Wallabag export", func(t *testing.T) {
		u := e.User("wb")
		got := e.importFile(u, wallabag, []any{map[string]any{"id": 1, "url": longURL, "title": pastLimit(254, "n"),
			"content": pastLimit(2047, "c"), "created_at": "2024-01-01T10:00:00+0200", "tags": []any{pastLimit(49, "t")}}})
		equal(t, "answer", got, ok200)
		equal(t, "links", read(u.ID), []link{{"Imports", keptURL, kept(254, "n"), "", kept(2047, "c"), kept(49, "t")}})
	})

	t.Run("Omnivore export", func(t *testing.T) {
		u := e.User("om")
		got := e.importFile(u, omnivore, []any{map[string]any{"url": longURL, "title": pastLimit(254, "n"),
			"description": pastLimit(2047, "d"), "savedAt": "2024-01-01T10:00:00.000Z", "labels": []any{pastLimit(49, "t")}}})
		equal(t, "answer", got, ok200)
		equal(t, "links", read(u.ID), []link{{"Omnivore Imports", keptURL, kept(254, "n"), kept(2047, "d"), "", kept(49, "t")}})
	})

	t.Run("Pocket export", func(t *testing.T) {
		u := e.User("pk")
		got := e.importFile(u, pocket, "title,url,time_added,cursor,tags,status\n"+
			pastLimit(254, "n")+","+longURL+",1700000000,,"+pastLimit(50, "t")+",unread")
		equal(t, "answer", got, ok200)
		equal(t, "links", read(u.ID), []link{{"Imports", keptURL, kept(254, "n"), "", "", kept(50, "t")}})
	})
}
