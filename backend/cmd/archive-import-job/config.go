package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/viper"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/services/cdn"
	"dynamic-pdb/backend/internal/validation"
)

type config struct {
	DB            db.Config                `mapstructure:"db"`
	CDN           cdn.Config               `mapstructure:"cdn"`
	Validation    validation.Config        `mapstructure:"validation"`
	ArchiveImport jobs.ArchiveImportConfig `mapstructure:"archive_import"`
}

func readConfig(filename string) (config, error) {
	settings := viper.NewWithOptions(viper.KeyDelimiter("::"))
	settings.SetEnvPrefix("DYNAMIC_PDB")
	settings.SetEnvKeyReplacer(strings.NewReplacer("::", "_"))
	settings.AutomaticEnv()
	settings.SetDefault("validation::mode", string(validation.ModeLogOnly))
	// The inclusion rule recovered from the entries Dynamic PDB holds (pending the researchers'
	// confirmation): X-ray diffraction, structure factors deposited, resolution better than 2.0 Å.
	settings.SetDefault("archive_import::rule::methods", []string{"X-RAY DIFFRACTION"})
	settings.SetDefault("archive_import::rule::require_structure_factors", true)
	settings.SetDefault("archive_import::rule::resolution_below", 2.0)
	settings.SetDefault("archive_import::download_concurrency", 4)
	settings.SetDefault("archive_import::run_for", 110*time.Minute)
	settings.SetDefault("archive_import::weekly::enabled", false)
	settings.SetDefault("archive_import::weekly::dry_run", false)
	settings.SetDefault("archive_import::weekly::first_release_date", "")
	settings.SetDefault("archive_import::weekly::overlap_days", 14)
	settings.SetDefault("archive_import::backfill::enabled", false)
	settings.SetDefault("archive_import::backfill::dry_run", false)
	settings.SetDefault("archive_import::backfill::released_from", "")
	settings.SetDefault("archive_import::backfill::released_to", "")
	settings.SetDefault("archive_import::backfill::max_entries_per_run", 1000)
	settings.SetConfigType("yaml")
	settings.AddConfigPath("config")
	settings.SetConfigName(filename)

	if err := settings.ReadInConfig(); err != nil {
		return config{}, fmt.Errorf("archive import config: read: %w", err)
	}

	var cfg config
	if err := settings.Unmarshal(&cfg); err != nil {
		return config{}, fmt.Errorf("archive import config: unmarshal: %w", err)
	}
	return cfg, nil
}
