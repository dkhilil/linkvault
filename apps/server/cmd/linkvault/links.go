package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dkhilil/linkvault/apps/server/internal/chat"
	"github.com/dkhilil/linkvault/apps/server/internal/config"
	"github.com/dkhilil/linkvault/apps/server/internal/db"
	"github.com/dkhilil/linkvault/apps/server/internal/linkcheck"
	"github.com/dkhilil/linkvault/apps/server/internal/safefetch"
	"github.com/dkhilil/linkvault/apps/server/internal/storage"
)

const linksUsage = `usage: linkvault-server links recheck --since <YYYY-MM-DD> [--before <YYYY-MM-DD>] [--user <username|id>] [--deleted <file>] [--report <file>] [--dry-run]
       linkvault-server links sort --collection <id> [--report <file>] [--dry-run] [--concurrency <n>]
       linkvault-server links slim [--dry-run]

recheck checks every link saved on or after --since and, with --before, before that
day (by its import date when it has one) that has no reader view yet:
- dead links (the domain no longer exists, HTTP 404 or 410, or the server
  refuses connections, on two checks minutes apart) are written to the
  bookmarks file --deleted, which LinkVault can import again, then deleted
  with their files;
- the others are queued for a reader view only, which the running server's
  background preservation then makes.
--report gets one line per link: id, verdict, reason, URL.

sort goes through a catch-all collection such as Unsorted with the chat
model (CHAT_API_KEY): each link gets a suggestion where to go, never the
collection itself, and the links whose suggestion is clear move there with
the suggested tags their nearest links carry, as new links saved to
Unorganized do; each keeps an Undo in its details. --report gets the links
in Markdown: the filed ones by where they went, the others by their best
suggestion.

slim rewrites the preserved web pages (the HTML format) the way new ones
are now saved: one image per <picture> and srcset, the one a desktop window
shows, and images the page's styles repeat stored once. Only pages that get
at least 32 KiB smaller are written; --dry-run only reports.

Run any of them from the server's directory with its environment.`

func linksCommand(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "recheck":
			return recheckCommand(args[1:])
		case "sort":
			return sortCommand(args[1:])
		case "slim":
			return slimCommand(args[1:])
		}
	}
	return errors.New(linksUsage)
}

func recheckCommand(args []string) error {
	flags := flag.NewFlagSet("links recheck", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(flags.Output(), linksUsage) }
	since := flags.String("since", "", "first date of the links to check, YYYY-MM-DD")
	before := flags.String("before", "", "leave out links saved on or after this date, YYYY-MM-DD")
	user := flags.String("user", "", "only the collections of this account: username or id")
	deleted := flags.String("deleted", "", "bookmarks file for the deleted links")
	report := flags.String("report", "", "file for the per-link results")
	dryRun := flags.Bool("dry-run", false, "only check and report")
	concurrency := flags.Int("concurrency", 8, "links checked at once")
	confirm := flags.Duration("confirm-after", 3*time.Minute, "wait before checking dead-looking links again")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *since == "" || flags.NArg() > 0 || (!*dryRun && *deleted == "") {
		return errors.New(linksUsage)
	}
	start, err := time.Parse(time.DateOnly, *since)
	if err != nil {
		return fmt.Errorf("--since: %w", err)
	}
	var end time.Time
	if *before != "" {
		if end, err = time.Parse(time.DateOnly, *before); err != nil {
			return fmt.Errorf("--before: %w", err)
		}
		if !end.After(start) {
			return errors.New("--before must be later than --since")
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, files, err := openServer(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()

	opts := linkcheck.Options{Since: start, Before: end, DryRun: *dryRun, Concurrency: *concurrency, ConfirmAfter: *confirm, Log: os.Stdout}
	if *user != "" {
		if err := pool.QueryRow(ctx, `SELECT id FROM "User" WHERE username = $1 OR id::text = $1`, *user).Scan(&opts.UserID); err != nil {
			return fmt.Errorf("no account %s: %w", strconv.Quote(*user), err)
		}
	}
	if *report != "" {
		f, err := os.Create(*report)
		if err != nil {
			return err
		}
		defer f.Close()
		opts.Report = f
	}
	if !*dryRun {
		// Created up front, so a path that can't be written stops the run
		// before anything is deleted.
		f, err := os.OpenFile(*deleted, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		opts.Deleted = syncWriter{f}
	}

	summary, err := linkcheck.Recheck(ctx, pool, files, linkcheck.NewChecker(safefetch.Default), opts)
	fmt.Print(linkcheck.FormatSummary(summary, *dryRun))
	return err
}

func sortCommand(args []string) error {
	flags := flag.NewFlagSet("links sort", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(flags.Output(), linksUsage) }
	collection := flags.Int("collection", 0, "id of the collection to sort out")
	report := flags.String("report", "", "Markdown file for the links, grouped")
	dryRun := flags.Bool("dry-run", false, "only suggest and report")
	concurrency := flags.Int("concurrency", 4, "links suggested at once")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *collection <= 0 || *concurrency < 1 || flags.NArg() > 0 {
		return errors.New(linksUsage)
	}
	settings := chat.LoadSettings(os.Getenv)
	if !settings.Enabled() {
		return errors.New("sorting needs the chat model: set CHAT_API_KEY")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, files, err := openServer(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()

	opts := chat.SortOptions{Collection: *collection, DryRun: *dryRun, Concurrency: *concurrency, Log: os.Stdout}
	if *report != "" {
		f, err := os.Create(*report)
		if err != nil {
			return err
		}
		defer f.Close()
		opts.Report = f
	}
	// Sorted with the model the administrator chose, as the server files.
	provider := &chat.Provider{Settings: settings, Choice: &chat.ModelChoice{Pool: pool, Now: time.Now}}
	filer := &chat.Filer{Pool: pool, Provider: provider, Storage: files, Now: time.Now}
	summary, err := filer.Sort(ctx, opts)
	fmt.Print(summary)
	return err
}

// openServer opens the database and file storage of the server whose
// environment the command runs in.
func openServer(ctx context.Context) (*pgxpool.Pool, storage.Storage, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, nil, err
	}
	files, err := storage.New(cfg.Storage)
	if err != nil {
		return nil, nil, err
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, nil, err
	}
	return pool, files, nil
}

// syncWriter flushes the deleted links to disk before Recheck deletes them.
type syncWriter struct{ f *os.File }

func (w syncWriter) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	if err != nil {
		return n, err
	}
	return n, w.f.Sync()
}
