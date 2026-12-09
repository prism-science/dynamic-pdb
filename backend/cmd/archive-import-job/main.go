package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/integrations/s3"
	"dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/services/cdn"
	"dynamic-pdb/lib/rcsb"
	"dynamic-pdb/lib/sifts"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if err := execute(args); err != nil {
		slog.Error("archive import job failed", "err", err)
		return 1
	}
	return 0
}

func execute(args []string) error {
	mode, err := parseMode(args)
	if err != nil {
		return fmt.Errorf("read mode: %w", err)
	}
	cfg, err := readConfig(envFromEnvironment())
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}
	enabled, err := cfg.ArchiveImport.ModeEnabled(mode)
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}
	if !enabled {
		// The Helm values render a mode's CronJob; this config switches the mode on. Both must be on.
		slog.Info("archive import disabled", "mode", mode)
		return nil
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
	thumbnails, err := cdn.NewArtifactStore(bucket, cfg.CDN)
	if err != nil {
		return fmt.Errorf("create artifact store: %w", err)
	}

	// Each RCSB answer is read once per entry, so the client keeps no response cache, as the
	// sync's client does not.
	job, err := jobs.NewArchiveImportJob(database, jobs.ArchiveImportSources{
		RCSB:       rcsb.NewClient(rcsb.WithCacheEntries(0)),
		SIFTS:      sifts.NewClient(),
		Releases:   rcsb.NewSearchClient(),
		Thumbnails: thumbnails,
	}, mode, cfg.ArchiveImport, cfg.Validation.Mode, slog.Default())
	if err != nil {
		return fmt.Errorf("create archive import job: %w", err)
	}
	if err := job.Run(ctx); err != nil {
		return fmt.Errorf("run archive import job: %w", err)
	}
	return nil
}

// parseMode reads the -mode flag: weekly or backfill.
func parseMode(args []string) (models.ArchiveImportMode, error) {
	flags := flag.NewFlagSet("archive-import-job", flag.ContinueOnError)
	value := flags.String("mode", "", "which run this is: weekly or backfill")
	if err := flags.Parse(args); err != nil {
		return "", fmt.Errorf("parse flags: %w", err)
	}
	if flags.NArg() > 0 {
		return "", fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	switch mode := models.ArchiveImportMode(strings.TrimSpace(*value)); mode {
	case models.ArchiveImportModeWeekly, models.ArchiveImportModeBackfill:
		return mode, nil
	case "":
		return "", fmt.Errorf("-mode is required: %s or %s", models.ArchiveImportModeWeekly, models.ArchiveImportModeBackfill)
	default:
		return "", fmt.Errorf("unknown archive import mode: %s", mode)
	}
}

func envFromEnvironment() string {
	env := os.Getenv("DYNAMIC_PDB_ENV")
	if strings.TrimSpace(env) == "" {
		return "local"
	}
	return env
}
