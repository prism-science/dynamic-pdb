// Command metric-software-fill names the software of Multiconformer and Ensemble metrics from
// their models' own coordinate files (jobs.MetricSoftwareFillJob). It runs once per
// environment, as a Kubernetes Job from the backend image. Without --apply it writes nothing and
// reports what it would fill, and why it leaves the rest, per upload batch.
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
	"dynamic-pdb/backend/internal/integrations/s3"
	"dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/services/cdn"
)

func main() {
	os.Exit(run())
}

func run() int {
	if err := execute(os.Args[1:]); err != nil {
		slog.Error("metric software fill failed", "err", err)
		return 1
	}
	return 0
}

func execute(args []string) error {
	fill, err := parseFlags(args)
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

	bucket, err := s3.NewBucket(ctx, cfg.CDN.S3)
	if err != nil {
		return fmt.Errorf("create s3 bucket: %w", err)
	}
	files, err := cdn.NewService(bucket, cfg.CDN)
	if err != nil {
		return fmt.Errorf("create file reader: %w", err)
	}

	job, err := jobs.NewMetricSoftwareFillJob(database, files, fill, slog.Default())
	if err != nil {
		return fmt.Errorf("create metric software fill: %w", err)
	}
	if err := job.Run(ctx); err != nil {
		return fmt.Errorf("run metric software fill: %w", err)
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
