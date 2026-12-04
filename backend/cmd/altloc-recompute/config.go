package main

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/viper"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/models"
)

type config struct {
	DB db.Config `mapstructure:"db"`
}

// readConfig reads the database settings from config/<filename>.yml, as the other jobs do; the
// environment overrides them (DYNAMIC_PDB_DB_PASSWORD and the like).
func readConfig(filename string) (config, error) {
	settings := viper.NewWithOptions(viper.KeyDelimiter("::"))
	settings.SetEnvPrefix("DYNAMIC_PDB")
	settings.SetEnvKeyReplacer(strings.NewReplacer("::", "_"))
	settings.AutomaticEnv()
	settings.SetConfigType("yaml")
	settings.AddConfigPath("config")
	settings.SetConfigName(filename)

	if err := settings.ReadInConfig(); err != nil {
		return config{}, fmt.Errorf("altloc recompute config: read: %w", err)
	}

	var cfg config
	if err := settings.Unmarshal(&cfg); err != nil {
		return config{}, fmt.Errorf("altloc recompute config: unmarshal: %w", err)
	}
	return cfg, nil
}

// parseFlags reads what one run does and checks it before the run connects to the database.
// --model-type is required; without --apply a run writes nothing.
func parseFlags(args []string) (jobs.AltlocRecomputeConfig, error) {
	flags := flag.NewFlagSet("altloc-recompute", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var cfg jobs.AltlocRecomputeConfig
	var modelType string
	flags.StringVar(&modelType, "model-type", "", "the model type to recompute: Deposited or Multiconformer")
	flags.BoolVar(&cfg.Apply, "apply", false, "write the new revisions (without it, report what would change)")
	flags.BoolVar(&cfg.Restore, "restore", false, "give the recomputed models their value from before the recompute again")
	flags.IntVar(&cfg.Limit, "limit", 0, "change at most this many models (0: no cap)")
	flags.Float64Var(&cfg.Rate, "rate", 5, "change at most this many models a second")
	flags.IntVar(&cfg.PageSize, "page-size", 500, "revisions one listing reads")
	if err := flags.Parse(args); err != nil {
		return jobs.AltlocRecomputeConfig{}, fmt.Errorf("parse flags: %w", err)
	}
	if flags.NArg() > 0 {
		return jobs.AltlocRecomputeConfig{}, fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	cfg.ModelType = models.StructureModelType(modelType)
	if err := cfg.Validate(); err != nil {
		return jobs.AltlocRecomputeConfig{}, fmt.Errorf("check flags: %w", err)
	}
	return cfg, nil
}
