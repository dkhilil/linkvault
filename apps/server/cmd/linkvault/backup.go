package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"
	// BACKUP_SCHEDULE is in the server's time zone (TZ), also in an image
	// without the system's zone files.
	_ "time/tzdata"

	"github.com/hankeybannister/linkvault/apps/server/internal/api"
	"github.com/hankeybannister/linkvault/apps/server/internal/backup"
	"github.com/hankeybannister/linkvault/apps/server/internal/config"
	"github.com/hankeybannister/linkvault/apps/server/internal/db"
	"github.com/hankeybannister/linkvault/apps/server/internal/storage"
)

const backupUsage = `usage: linkvault-server backup restore --user <username|id> [--export <name>|latest] [--dry-run]

Restores a user's Google Drive backup (links, collections, tags, pins and
preserved files) into their account on this server, through the Google Drive
connection the user made in Settings > Backup. The account must have no links
and no collections. Run it from the server's directory with its environment.`

func backupCommand(args []string) error {
	if len(args) == 0 || args[0] != "restore" {
		return errors.New(backupUsage)
	}
	flags := flag.NewFlagSet("backup restore", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(flags.Output(), backupUsage) }
	var opts backup.RestoreOptions
	flags.StringVar(&opts.User, "user", "", "the account to restore into: username or id")
	flags.StringVar(&opts.Export, "export", "latest", "the backup file's name on Drive, or latest")
	flags.BoolVar(&opts.DryRun, "dry-run", false, "report what would be restored without changing anything")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if opts.User == "" || flags.NArg() > 0 {
		return errors.New(backupUsage)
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
	service, err := backup.New(&api.Deps{Pool: pool, Config: cfg, Storage: files, Now: time.Now}, cfg.Backup, backup.Google)
	if err != nil {
		return err
	}
	return service.Restore(ctx, opts, os.Stdout)
}
