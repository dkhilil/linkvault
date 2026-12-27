package chat

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dkhilil/linkvault/apps/server/internal/links"
)

// SortOptions say which collection Sort goes through and how.
type SortOptions struct {
	// Collection is a catch-all whose links are sorted out, such as Unsorted.
	Collection int
	// DryRun only suggests and reports: nothing is moved or stored.
	DryRun bool
	// Concurrency is how many links are suggested at once.
	Concurrency int
	// Log gets progress and failures, Report the links grouped in Markdown.
	Log, Report io.Writer
}

// SortSummary counts how Sort's links came out.
type SortSummary struct {
	Links, Filed, Unclear, Failed int
	DryRun                        bool
}

func (s SortSummary) String() string {
	filed := "filed"
	if s.DryRun {
		filed = "clear (dry run: not moved)"
	}
	return fmt.Sprintf("%d links: %d %s, %d not clear, %d failed\n", s.Links, s.Filed, filed, s.Unclear, s.Failed)
}

// sortedLink is a link Sort goes through and how it came out.
type sortedLink struct {
	id   int
	text linkText
	// undone is the user having undone an earlier automatic filing: the
	// link is never filed automatically again.
	undone     bool
	done       bool
	suggestion Suggestion
	// filed is the link moved into suggestion.Collections[0] with addedTags.
	filed     bool
	addedTags []string
	err       error
}

// filedOrClear is the link filed or, in a dry run, one that would be.
func (l sortedLink) filedOrClear(dryRun bool) bool {
	return l.err == nil && (l.filed || dryRun && l.suggestion.Clear && !l.undone)
}

// Sort makes a suggestion for every link in a catch-all collection (see
// suggest's sortingOut) and files each link whose suggestion is clear the
// way the Filer files a new link saved to Unorganized: into the first
// collection, with the sure tags, keeping an Undo in its details. A link the
// provider fails on stays where it is and is reported. Report gets the
// links grouped: the filed ones by where they went, the others by their
// best suggestion.
func (f *Filer) Sort(ctx context.Context, opts SortOptions) (SortSummary, error) {
	summary := SortSummary{DryRun: opts.DryRun}
	var owner int
	var name string
	err := f.Pool.QueryRow(ctx, `SELECT "ownerId", name FROM "Collection" WHERE id = $1`, opts.Collection).Scan(&owner, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return summary, fmt.Errorf("there is no collection %d", opts.Collection)
	}
	if err != nil {
		return summary, err
	}
	// Only the start of the page text is read (see pageExcerpt).
	rows, err := f.Pool.Query(ctx, `
		SELECT l.id, l.name, COALESCE(l.url, ''), l.description, COALESCE(l."metaDescription", ''),
			left(btrim(COALESCE(l."textContent", '')), $2), COALESCE(g.status = $3, false)
		FROM "Link" l LEFT JOIN "LinkSuggestion" g ON g."linkId" = l.id
		WHERE l."collectionId" = $1
		ORDER BY l.id`, opts.Collection, pageExcerpt, statusUndone)
	if err != nil {
		return summary, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sortedLink, error) {
		var l sortedLink
		t := &l.text
		err := row.Scan(&l.id, &t.Name, &t.URL, &t.Description, &t.MetaDescription, &t.Text, &l.undone)
		return l, err
	})
	if err != nil {
		return summary, err
	}

	jobs := make(chan *sortedLink)
	var wg sync.WaitGroup
	var finished atomic.Int64
	for range max(opts.Concurrency, 1) {
		wg.Go(func() {
			for l := range jobs {
				if l.err = f.sortOne(ctx, owner, opts, l); l.err != nil && ctx.Err() == nil {
					fmt.Fprintf(opts.Log, "link %d: %v\n", l.id, l.err)
				}
				l.done = ctx.Err() == nil
				if n := finished.Add(1); n%25 == 0 || int(n) == len(list) {
					fmt.Fprintf(opts.Log, "suggested %d of %d\n", n, len(list))
				}
			}
		})
	}
send:
	for i := range list {
		select {
		case jobs <- &list[i]:
		case <-ctx.Done():
			break send
		}
	}
	close(jobs)
	wg.Wait()

	done := slices.DeleteFunc(list, func(l sortedLink) bool { return !l.done })
	for _, l := range done {
		summary.Links++
		switch {
		case l.err != nil:
			summary.Failed++
		case l.filedOrClear(opts.DryRun):
			summary.Filed++
		default:
			summary.Unclear++
		}
	}
	if opts.Report != nil {
		if _, err := io.WriteString(opts.Report, sortReport(name, f.Now(), done, summary)); err != nil {
			return summary, err
		}
	}
	return summary, ctx.Err()
}

func (f *Filer) sortOne(ctx context.Context, owner int, opts SortOptions, l *sortedLink) error {
	s, err := suggest(ctx, f.Pool, f.Provider, owner, l.id, opts.Collection, l.text)
	if err != nil {
		return err
	}
	l.suggestion = s
	if !s.Clear || l.undone || opts.DryRun {
		return nil
	}
	var sure []int
	for _, t := range s.Tags {
		if t.Sure {
			sure = append(sure, t.ID)
		}
	}
	now := f.Now().UTC().Truncate(time.Millisecond)
	added, err := links.Move(ctx, f.Pool, f.Storage, now, l.id, opts.Collection, s.Collections[0].ID, sure, nil)
	if err != nil {
		return err
	}
	l.filed = true
	for _, t := range s.Tags {
		if slices.Contains(added, t.ID) {
			l.addedTags = append(l.addedTags, t.Name)
		}
	}
	// A suggestion left from the link's time in Unorganized gives way to
	// this filing, which the link's details can then undo.
	_, err = f.Pool.Exec(ctx, `
		INSERT INTO "LinkSuggestion" ("linkId", "collectionIds", "tagIds", status, "filedFromId", "addedTagIds", model, "createdAt", "updatedAt")
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)
		ON CONFLICT ("linkId") DO UPDATE SET "collectionIds" = EXCLUDED."collectionIds", "tagIds" = EXCLUDED."tagIds",
			status = EXCLUDED.status, "filedFromId" = EXCLUDED."filedFromId", "addedTagIds" = EXCLUDED."addedTagIds",
			model = EXCLUDED.model, "updatedAt" = EXCLUDED."updatedAt"`,
		l.id, collectionIDs(s), tagIDs(s), statusFiled, opts.Collection, nonNil(added), f.Provider.Settings.Model, now)
	return err
}

// sortReport lists Sort's links in Markdown: the filed (or, in a dry run,
// clear) ones by where they went, the others by their best suggestion with
// why they weren't filed, then the failures.
func sortReport(collection string, at time.Time, list []sortedLink, s SortSummary) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Sorting %s, %s\n\n%s", collection, at.Format("2006-01-02 15:04"), s)

	type group struct {
		path  string
		links []sortedLink
	}
	section := func(title string, keep func(sortedLink) bool, line func(sortedLink) string) {
		groups := map[string]*group{}
		var order []*group
		n := 0
		for _, l := range list {
			if !keep(l) {
				continue
			}
			n++
			path := "No suggestion"
			if len(l.suggestion.Collections) > 0 {
				path = l.suggestion.Collections[0].Path
			}
			g := groups[path]
			if g == nil {
				g = &group{path: path}
				groups[path] = g
				order = append(order, g)
			}
			g.links = append(g.links, l)
		}
		if n == 0 {
			return
		}
		slices.SortFunc(order, func(a, b *group) int {
			return cmp.Or(cmp.Compare(len(b.links), len(a.links)), cmp.Compare(a.path, b.path))
		})
		fmt.Fprintf(&b, "\n## %s (%d)\n", title, n)
		for _, g := range order {
			fmt.Fprintf(&b, "\n### %s (%d)\n\n", g.path, len(g.links))
			for _, l := range g.links {
				b.WriteString("- " + markdownLink(l.text) + line(l) + fmt.Sprintf(" · #%d\n", l.id))
			}
		}
	}

	filed := func(l sortedLink) bool { return l.filedOrClear(s.DryRun) }
	title := "Filed"
	if s.DryRun {
		title = "Clear, would be filed"
	}
	section(title, filed, func(l sortedLink) string {
		if len(l.addedTags) > 0 {
			return " · tags added: " + strings.Join(l.addedTags, ", ")
		}
		return ""
	})
	section("Not clear, by best suggestion", func(l sortedLink) bool { return l.err == nil && !filed(l) }, func(l sortedLink) string {
		var parts []string
		if more := l.suggestion.Collections; len(more) > 1 {
			paths := make([]string, len(more)-1)
			for i, c := range more[1:] {
				paths[i] = c.Path
			}
			parts = append(parts, "also: "+strings.Join(paths, "; "))
		}
		parts = append(parts, unclearReason(l))
		return " · " + strings.Join(parts, " · ")
	})
	if s.Failed > 0 {
		fmt.Fprintf(&b, "\n## Failed (%d)\n\n", s.Failed)
		for _, l := range list {
			if l.err != nil {
				fmt.Fprintf(&b, "- %s · %v · #%d\n", markdownLink(l.text), l.err, l.id)
			}
		}
	}
	return b.String()
}

// unclearReason says why a link wasn't filed.
func unclearReason(l sortedLink) string {
	s := l.suggestion
	var why []string
	switch {
	case !s.modelPick:
		why = append(why, "the model found no fitting collection")
	case !s.modelSure:
		why = append(why, "the model wasn't sure")
	}
	if s.modelPick && !s.nearestAgree {
		why = append(why, "the nearest links are elsewhere")
	}
	if l.undone {
		why = append(why, "an earlier automatic filing was undone")
	}
	return strings.Join(why, ", ")
}

var markdownEscaper = strings.NewReplacer(`\`, `\\`, "[", `\[`, "]", `\]`)

// markdownLink is the link's title (its address when it has none) linking
// to its address.
func markdownLink(l linkText) string {
	title := strings.Join(strings.Fields(l.Name), " ")
	if title == "" {
		title = l.URL
	}
	if l.URL == "" {
		return markdownEscaper.Replace(title)
	}
	return "[" + markdownEscaper.Replace(title) + "](<" + l.URL + ">)"
}
