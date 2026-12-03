// Command altloc-recompute gives the active models of one type (--model-type Deposited or
// Multiconformer) the altloc_fraction of the coordinate index (jobs.AltlocRecomputeJob). It runs
// from the backend image: daily as the altloc-recompute CronJob once that is switched on, or by
// hand as a Job. Without --apply it writes nothing and reports what it would change.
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
)

func main() {
	os.Exit(run())
}

func run() int {
	if err := execute(os.Args[1:]); err != nil {
		slog.Error("altloc recompute failed", "err", err)
		return 1
	}
	return 0
}

func execute(args []string) error {
	recompute, err := parseFlags(args)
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

	job, err := jobs.NewAltlocRecomputeJob(database, recompute, slog.Default())
	if err != nil {
		return fmt.Errorf("create altloc recompute: %w", err)
	}
	if err := job.Run(ctx); err != nil {
		return fmt.Errorf("run altloc recompute: %w", err)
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
