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

	"github.com/hankeybannister/linkvault/apps/server/internal/config"
	"github.com/hankeybannister/linkvault/apps/server/internal/db"
	"github.com/hankeybannister/linkvault/apps/server/internal/linkcheck"
	"github.com/hankeybannister/linkvault/apps/server/internal/safefetch"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
)

const linksUsage = `usage: linkvault-server links recheck --since <YYYY-MM-DD> [--before <YYYY-MM-DD>] [--user <username|id>] [--deleted <file>] [--report <file>] [--dry-run]

Checks every link saved on or after --since and, with --before, before that
day (by its import date when it has one) that has no reader view yet:
- dead links (the domain no longer exists, HTTP 404 or 410, or the server
  refuses connections, on two checks minutes apart) are written to the
  bookmarks file --deleted, which LinkVault can import again, then deleted
  with their files;
- the others are queued for a reader view only, which the running server's
  background preservation then makes.
--report gets one line per link: id, verdict, reason, URL. Run it from the
server's directory with its environment.`

func linksCommand(args []string) error {
	if len(args) == 0 || args[0] != "recheck" {
		return errors.New(linksUsage)
	}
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
	if err := flags.Parse(args[1:]); err != nil {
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

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	files, err := storage.New(cfg.Storage)
	if err != nil {
		return err
	}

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

// syncWriter flushes the deleted links to disk before Recheck deletes them.
type syncWriter struct{ f *os.File }

func (w syncWriter) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	if err != nil {
		return n, err
	}
	return n, w.f.Sync()
}
