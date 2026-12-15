package linkcheck

import (
	"context"
	"fmt"
	"html"
	"io"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
)

// Options choose the links Recheck looks at and what it does with them.
type Options struct {
	// Since: links saved on or after it, by their import date when they
	// have one (the date the bookmark was first saved elsewhere).
	Since time.Time
	// Before, when set, leaves out links saved on or after it, by the same
	// date as Since.
	Before time.Time
	// UserID, when not 0, limits the run to collections this user owns.
	UserID int
	// DryRun only reports.
	DryRun bool
	// Concurrency is how many links are checked at once.
	Concurrency int
	// ConfirmAfter is the wait before links found dead are checked a second
	// time; only those dead both times are deleted.
	ConfirmAfter time.Duration
	// Deleted receives the deleted links as a bookmarks file LinkVault can
	// import again, written before anything is deleted.
	Deleted io.Writer
	// Report receives one tab-separated line per link: id, verdict, reason,
	// URL.
	Report io.Writer
	// Log receives progress lines.
	Log io.Writer
}

// Summary counts what a run found and did.
type Summary struct {
	Checked, Alive, Unsure, Dead int
	Queued, Deleted              int
	// UnsureReasons counts the Unsure links by reason.
	UnsureReasons map[string]int
}

// target is a link to check.
type target struct {
	ID, CollectionID int
	URL              string
}

// Recheck checks every link saved since opts.Since that has no reader view
// yet and is not waiting for preservation. Links dead on both checks are
// written to opts.Deleted, then deleted with their files; the others are
// queued for a reader view only: readable and lastPreserved are cleared and
// the other formats stay as they are, so the background preservation makes
// just the reader view (when the owner's settings ask for one), and search
// indexes its text.
func Recheck(ctx context.Context, pool *pgxpool.Pool, files storage.Storage, checker *Checker, opts Options) (Summary, error) {
	summary := Summary{UnsureReasons: map[string]int{}}
	targets, err := selectTargets(ctx, pool, opts)
	if err != nil {
		return summary, err
	}
	fmt.Fprintf(opts.Log, "%d links to check\n", len(targets))

	results := checkAll(ctx, checker, targets, opts.Concurrency, opts.Log)
	if ctx.Err() != nil {
		return summary, ctx.Err()
	}
	var suspects []target
	for i, t := range targets {
		if results[i].Verdict == Dead {
			suspects = append(suspects, t)
		}
	}
	if len(suspects) > 0 {
		fmt.Fprintf(opts.Log, "%d look dead; checking them again in %v\n", len(suspects), opts.ConfirmAfter)
		select {
		case <-ctx.Done():
			return summary, ctx.Err()
		case <-time.After(opts.ConfirmAfter):
		}
		again := checkAll(ctx, checker, suspects, opts.Concurrency, opts.Log)
		if ctx.Err() != nil {
			return summary, ctx.Err()
		}
		second := map[int]Result{}
		for i, t := range suspects {
			second[t.ID] = again[i]
		}
		for i, t := range targets {
			if r := second[t.ID]; results[i].Verdict == Dead && r.Verdict != Dead {
				results[i] = r
			}
		}
	}

	var dead []target
	var keep []int
	for i, t := range targets {
		r := results[i]
		summary.Checked++
		switch r.Verdict {
		case Alive:
			summary.Alive++
		case Unsure:
			summary.Unsure++
			summary.UnsureReasons[reasonGroup(r.Reason)]++
		case Dead:
			summary.Dead++
		}
		if opts.Report != nil {
			fmt.Fprintf(opts.Report, "%d\t%s\t%s\t%s\n", t.ID, r.Verdict, r.Reason, t.URL)
		}
		if r.Verdict == Dead {
			dead = append(dead, t)
		} else {
			keep = append(keep, t.ID)
		}
	}
	if opts.DryRun {
		return summary, nil
	}

	if len(dead) > 0 {
		if err := writeBookmarks(ctx, pool, ids(dead), opts.Deleted); err != nil {
			return summary, fmt.Errorf("writing the deleted links: %w", err)
		}
		tag, err := pool.Exec(ctx, `DELETE FROM "Link" WHERE id = ANY($1)`, ids(dead))
		if err != nil {
			return summary, err
		}
		summary.Deleted = int(tag.RowsAffected())
		for _, t := range dead {
			if err := storage.RemoveLinkFiles(ctx, files, t.ID, t.CollectionID); err != nil {
				slog.Error("could not remove a link's files", "linkId", t.ID, "error", err)
			}
		}
	}
	if len(keep) > 0 {
		// The same conditions as the selection: a link changed meanwhile
		// (preserved again, or given a reader view) is left alone.
		tag, err := pool.Exec(ctx, `UPDATE "Link" SET readable = NULL, "lastPreserved" = NULL, "updatedAt" = $2
			WHERE id = ANY($1) AND "lastPreserved" IS NOT NULL AND (readable IS NULL OR readable = 'unavailable')`,
			keep, time.Now().UTC().Truncate(time.Millisecond))
		if err != nil {
			return summary, err
		}
		summary.Queued = int(tag.RowsAffected())
	}
	return summary, nil
}

func ids(targets []target) []int {
	out := make([]int, len(targets))
	for i, t := range targets {
		out[i] = t.ID
	}
	return out
}

func selectTargets(ctx context.Context, pool *pgxpool.Pool, opts Options) ([]target, error) {
	var before *time.Time
	if !opts.Before.IsZero() {
		before = &opts.Before
	}
	rows, err := pool.Query(ctx, `
		SELECT l.id, l."collectionId", l.url
		FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId"
		WHERE l.url ~* '^https?://'
			AND COALESCE(l."importDate", l."createdAt") >= $1
			AND ($3::timestamp IS NULL OR COALESCE(l."importDate", l."createdAt") < $3::timestamp)
			AND (l.readable IS NULL OR l.readable = 'unavailable')
			AND l."lastPreserved" IS NOT NULL
			AND ($2 = 0 OR c."ownerId" = $2)
		ORDER BY l.id`, opts.Since, opts.UserID, before)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (target, error) {
		var t target
		err := row.Scan(&t.ID, &t.CollectionID, &t.URL)
		return t, err
	})
}

// checkAll checks targets with n at a time, results in targets' order.
func checkAll(ctx context.Context, checker *Checker, targets []target, n int, log io.Writer) []Result {
	results := make([]Result, len(targets))
	jobs := make(chan int)
	var wg sync.WaitGroup
	var mu sync.Mutex
	done := 0
	for range max(n, 1) {
		wg.Go(func() {
			for i := range jobs {
				results[i] = checker.Check(ctx, targets[i].URL)
				mu.Lock()
				done++
				if done%100 == 0 {
					fmt.Fprintf(log, "checked %d of %d\n", done, len(targets))
				}
				mu.Unlock()
			}
		})
	}
	for i := range targets {
		if ctx.Err() != nil {
			break
		}
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return results
}

// reasonGroup folds reasons that differ only in detail, for the summary.
func reasonGroup(reason string) string {
	if strings.HasPrefix(reason, "HTTP ") {
		return reason
	}
	if strings.Contains(reason, "certificate") || strings.Contains(reason, "tls") {
		return "TLS error"
	}
	return reason
}

// FormatSummary is the run's result for people.
func FormatSummary(s Summary, dryRun bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "checked %d: %d alive, %d unsure, %d dead\n", s.Checked, s.Alive, s.Unsure, s.Dead)
	reasons := make([]string, 0, len(s.UnsureReasons))
	for r := range s.UnsureReasons {
		reasons = append(reasons, r)
	}
	sort.Slice(reasons, func(i, j int) bool {
		a, b := s.UnsureReasons[reasons[i]], s.UnsureReasons[reasons[j]]
		return a > b || a == b && reasons[i] < reasons[j]
	})
	for _, r := range reasons {
		fmt.Fprintf(&b, "  unsure, %s: %d\n", r, s.UnsureReasons[r])
	}
	if dryRun {
		b.WriteString("dry run: nothing deleted or queued\n")
	} else {
		fmt.Fprintf(&b, "deleted %d dead links; queued %d for a reader view\n", s.Deleted, s.Queued)
	}
	return b.String()
}

// writeBookmarks writes the links as a Netscape bookmarks file, one folder
// per collection, with their tags, description and date, the way the
// bookmark import reads them back.
func writeBookmarks(ctx context.Context, pool *pgxpool.Pool, linkIDs []int, w io.Writer) error {
	rows, err := pool.Query(ctx, `
		SELECT c.name, COALESCE(l.name, ''), l.url, l.description, COALESCE(l."importDate", l."createdAt"),
			COALESCE((SELECT string_agg(t.name, ',' ORDER BY t.name) FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B" WHERE lt."A" = l.id), '')
		FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId"
		WHERE l.id = ANY($1)
		ORDER BY c.name, l.id`, linkIDs)
	if err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("<!DOCTYPE NETSCAPE-Bookmark-file-1>\n<META HTTP-EQUIV=\"Content-Type\" CONTENT=\"text/html; charset=UTF-8\">\n<TITLE>Bookmarks</TITLE>\n<H1>Bookmarks</H1>\n<DL><p>\n")
	folder := ""
	open := false
	var name, title, link, description, tags string
	var saved time.Time
	_, err = pgx.ForEachRow(rows, []any{&name, &title, &link, &description, &saved, &tags}, func() error {
		if !open || name != folder {
			if open {
				b.WriteString("</DL><p>\n")
			}
			fmt.Fprintf(&b, "<DT><H3>%s</H3>\n<DL><p>\n", html.EscapeString(name))
			folder, open = name, true
		}
		fmt.Fprintf(&b, "<DT><A HREF=\"%s\" ADD_DATE=\"%s\"", html.EscapeString(link), strconv.FormatInt(saved.Unix(), 10))
		if tags != "" {
			fmt.Fprintf(&b, " TAGS=\"%s\"", html.EscapeString(tags))
		}
		fmt.Fprintf(&b, ">%s</A>\n", html.EscapeString(title))
		if description != "" {
			fmt.Fprintf(&b, "<DD>%s\n", html.EscapeString(description))
		}
		return nil
	})
	if err != nil {
		return err
	}
	if open {
		b.WriteString("</DL><p>\n")
	}
	b.WriteString("</DL><p>\n")
	_, err = io.WriteString(w, b.String())
	return err
}
