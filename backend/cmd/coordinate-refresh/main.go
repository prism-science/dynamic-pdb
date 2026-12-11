// Command coordinate-refresh gives each Deposited model whose RCSB coordinate file failed its
// checksum the file RCSB serves now, as a new revision (jobs.CoordinateRefreshJob). It runs from
// the backend image as a one-off Job. Without --apply it writes nothing and reports, per model,
// what RCSB changed since our copy and what it would do.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/lib/rcsb"
)

func main() {
	os.Exit(run())
}

func run() int {
	if err := execute(os.Args[1:]); err != nil {
		slog.Error("coordinate refresh failed", "err", err)
		return 1
	}
	return 0
}

func execute(args []string) error {
	refresh, err := parseFlags(args)
	if err != nil {
		return fmt.Errorf("read flags: %w", err)
	}
	cfg, err := readConfig(envFromEnvironment())
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	database, err := db.NewDB(cfg.DB)
	if err != nil {
		return fmt.Errorf("connect db: %w", err)
	}
	defer func() {
		if closeErr := database.Close(); closeErr != nil {
			slog.Error("close db failed", "err", closeErr)
		}
	}()

	// Each entry and file is read once, so the client keeps no response cache.
	job, err := jobs.NewCoordinateRefreshJob(database, rcsb.NewClient(rcsb.WithCacheEntries(0)), refresh, slog.Default())
	if err != nil {
		return fmt.Errorf("create coordinate refresh: %w", err)
	}
	if err := job.Run(ctx); err != nil {
		return fmt.Errorf("run coordinate refresh: %w", err)
	}
	return nil
}

func envFromEnvironment() string {
	env := os.Getenv("DYNAMIC_PDB_ENV")
	if strings.TrimSpace(env) == "" {
		return "local"
	}
	return env
}
