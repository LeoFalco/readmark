// Command readmark is the hosted multi-tenant WhatsApp MCP service. It reads its configuration from
// the environment (see docs/design.md) and runs until SIGINT or SIGTERM.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/LeoFalco/readmark/internal/app"
)

func main() {
	stdout := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})
	cfg, err := app.ConfigFromEnv(os.Getenv)
	if err != nil {
		slog.New(stdout).Error("invalid configuration", "err", err)
		os.Exit(2)
	}
	handler, flush, err := app.StartSentry(cfg, stdout)
	if err != nil {
		slog.New(stdout).Error("invalid configuration", "err", err)
		os.Exit(2)
	}
	log := slog.New(handler)
	slog.SetDefault(log)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, cfg, log); err != nil {
		log.Error("readmark stopped", "err", err)
		flush()
		os.Exit(1)
	}
	flush()
	log.Info("readmark stopped")
}
