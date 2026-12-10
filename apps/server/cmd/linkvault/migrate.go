package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/hankeybannister/linkvault/apps/server/internal/dbmigrate"
)

const migrateUsage = `usage: linkvault-server migrate

Applies the pending database migrations (MIGRATIONS_DIR, default
packages/prisma/migrations) to DATABASE_URL, as prisma migrate deploy does,
and exits. The server applies them too when it starts. Run it from the
server's directory with its environment.`

func migrateCommand(args []string) error {
	flags := flag.NewFlagSet("migrate", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(flags.Output(), migrateUsage) }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() > 0 {
		return errors.New(migrateUsage)
	}

	// Only the database is needed, not the server's whole configuration.
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		return errors.New("DATABASE_URL is not set")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	_, err := dbmigrate.Deploy(ctx, databaseURL, dbmigrate.LoadSettings(os.Getenv).Dir)
	return err
}
