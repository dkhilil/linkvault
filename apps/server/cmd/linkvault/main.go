// Command linkvault is LinkVault's HTTP server. It serves the API and the
// web UI build (UI_DIR).
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/hankeybannister/linkvault/apps/server/internal/config"
	"github.com/hankeybannister/linkvault/apps/server/internal/db"
	"github.com/hankeybannister/linkvault/apps/server/internal/server"
)

func main() {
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

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	handler, flush, err := server.New(cfg, pool)
	if err != nil {
		return err
	}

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
