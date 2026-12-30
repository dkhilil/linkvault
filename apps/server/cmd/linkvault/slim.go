package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/dkhilil/linkvault/apps/server/internal/preserve"
	"github.com/dkhilil/linkvault/apps/server/internal/storage"
)

// minSlimSaving is how much smaller a page must get to be written again:
// each rewrite is uploaded to the backups again.
const minSlimSaving = 32 << 10

func slimCommand(args []string) error {
	flags := flag.NewFlagSet("links slim", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(flags.Output(), linksUsage) }
	dryRun := flags.Bool("dry-run", false, "only report how much smaller the pages would get")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() > 0 {
		return errors.New(linksUsage)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, files, err := openServer(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()

	type page struct {
		linkID int
		path   string
	}
	rows, err := pool.Query(ctx, `SELECT id, monolith FROM "Link" WHERE monolith LIKE 'archives/%' ORDER BY id`)
	if err != nil {
		return err
	}
	var pages []page
	for rows.Next() {
		var p page
		if err := rows.Scan(&p.linkID, &p.path); err != nil {
			rows.Close()
			return err
		}
		pages = append(pages, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	var before, after int64
	slimmed := 0
	for _, p := range pages {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		data, err := readFile(ctx, files, p.path)
		if errors.Is(err, storage.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("link %d: %w", p.linkID, err)
		}
		slim := preserve.SlimPage(data)
		if len(data)-len(slim) < minSlimSaving {
			continue
		}
		if !*dryRun {
			// A preservation of the link that rewrote the page meanwhile wins.
			current, err := readFile(ctx, files, p.path)
			if err != nil || !bytes.Equal(current, data) {
				fmt.Printf("link %d %s: changed meanwhile, left alone\n", p.linkID, p.path)
				continue
			}
			if err := files.Write(ctx, p.path, slim); err != nil {
				return fmt.Errorf("link %d: %w", p.linkID, err)
			}
		}
		fmt.Printf("link %d %s: %s -> %s\n", p.linkID, p.path, megabytes(len(data)), megabytes(len(slim)))
		before += int64(len(data))
		after += int64(len(slim))
		slimmed++
	}
	verb := "slimmed"
	if *dryRun {
		verb = "would slim"
	}
	fmt.Printf("%s %d of %d pages: %s -> %s\n", verb, slimmed, len(pages), megabytes(int(before)), megabytes(int(after)))
	return nil
}

func readFile(ctx context.Context, files storage.Storage, path string) ([]byte, error) {
	r, err := files.Read(ctx, path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

func megabytes(n int) string {
	return fmt.Sprintf("%.1f MB", float64(n)/1e6)
}
