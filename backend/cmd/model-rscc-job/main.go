package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"dynamic-pdb/backend/cmd/model-rscc-job/jobs"
	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/integrations/s3"
	revisions "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/mmtbx"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/services/cdn"
)

func main() {
	os.Exit(run())
}

func run() int {
	if err := execute(); err != nil {
		slog.Error("model rscc job failed", "err", err)
		return 1
	}
	return 0
}

func execute() error {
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
	files, err := cdn.NewArtifactStore(bucket, cfg.CDN)
	if err != nil {
		return fmt.Errorf("create artifact store: %w", err)
	}
	runner, err := mmtbx.NewRunner(cfg.ModelRSCC.MMTBX)
	if err != nil {
		return fmt.Errorf("create mmtbx runner: %w", err)
	}
	writer, err := revisions.NewComputedRevisionWriter(database, slog.Default(),
		revisions.WithMaxWritesPerSecond(cfg.ModelRSCC.MaxWritesPerSecond))
	if err != nil {
		return fmt.Errorf("create revision writer: %w", err)
	}

	queue, err := jobs.NewDatabaseQueue(database, models.ComputationSoftware{
		Name:    mmtbx.SoftwareName,
		Version: cfg.ModelRSCC.MMTBX.CCTBXVersion,
	})
	if err != nil {
		return fmt.Errorf("create model rscc queue: %w", err)
	}
	job, err := jobs.NewModelRSCCJob(queue, files, runner, writer, cfg.ModelRSCC, slog.Default())
	if err != nil {
		return fmt.Errorf("create model rscc job: %w", err)
	}
	return job.Run(ctx)
}

func envFromEnvironment() string {
	env := os.Getenv("DYNAMIC_PDB_ENV")
	if strings.TrimSpace(env) == "" {
		return "local"
	}
	return env
}
