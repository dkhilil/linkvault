// Command linkvault is LinkVault's server. After applying the pending
// database migrations, it serves the API and the web UI build (UI_DIR) and
// runs the background jobs: preserving links, search indexing, RSS polling.
// `linkvault backup restore` restores a user's Google Drive backup (see
// backup.go); `linkvault migrate` only applies the migrations (migrate.go);
// `linkvault links recheck` deletes dead links and queues the rest for a
// reader view; `linkvault links sort` files a catch-all collection's links
// where the chat model and their nearest links agree (links.go);
// `linkvault chat eval` measures the chat's retrieval with and without its
// reranking model (chat.go).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/dkhilil/linkvault/apps/server/internal/config"
	"github.com/dkhilil/linkvault/apps/server/internal/db"
	"github.com/dkhilil/linkvault/apps/server/internal/dbmigrate"
	"github.com/dkhilil/linkvault/apps/server/internal/server"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "backup" {
		if err := backupCommand(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "links" {
		if err := linksCommand(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "chat" {
		if err := chatCommand(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		if err := migrateCommand(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if _, err := dbmigrate.Deploy(ctx, cfg.DatabaseURL, dbmigrate.LoadSettings(os.Getenv).Dir); err != nil {
		return err
	}

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	handler, flush, err := server.New(cfg, pool)
	if err != nil {
		return err
	}
	stopJobs, err := server.StartJobs(cfg, pool)
	if err != nil {
		return err
	}
	// Before pool.Close: the jobs use the pool until they stop.
	defer stopJobs()

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	slog.Info("listening", "port", cfg.Port, "ui", cfg.UIDir, "version", cfg.Version)
	if _, err := os.Stat(filepath.Join(cfg.UIDir, "index.html")); err != nil {
		slog.Warn("no web UI build, pages answer 404: run yarn web:build, or use the Vite dev server (yarn ui:dev)", "error", err)
	}

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	flush()
	return nil
}
