package main

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/viper"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/services/cdn"
)

type config struct {
	DB  db.Config  `mapstructure:"db"`
	CDN cdn.Config `mapstructure:"cdn"`
}

// readConfig reads the database and bucket settings from config/<filename>.yml, as the other
// jobs do; the environment overrides them (DYNAMIC_PDB_DB_PASSWORD and the like).
func readConfig(filename string) (config, error) {
	settings := viper.NewWithOptions(viper.KeyDelimiter("::"))
	settings.SetEnvPrefix("DYNAMIC_PDB")
	settings.SetEnvKeyReplacer(strings.NewReplacer("::", "_"))
	settings.AutomaticEnv()
	settings.SetConfigType("yaml")
	settings.AddConfigPath("config")
	settings.SetConfigName(filename)

	if err := settings.ReadInConfig(); err != nil {
		return config{}, fmt.Errorf("metric software fill config: read: %w", err)
	}

	var cfg config
	if err := settings.Unmarshal(&cfg); err != nil {
		return config{}, fmt.Errorf("metric software fill config: unmarshal: %w", err)
	}
	return cfg, nil
}

// parseFlags reads what one run does. Without --apply a run writes nothing.
func parseFlags(args []string) (jobs.MetricSoftwareFillConfig, error) {
	flags := flag.NewFlagSet("metric-software-fill", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var cfg jobs.MetricSoftwareFillConfig
	flags.BoolVar(&cfg.Apply, "apply", false, "write the software (without it, report what would be filled)")
	flags.IntVar(&cfg.Limit, "limit", 0, "fill the metrics of at most this many models (0: no cap)")
	flags.Float64Var(&cfg.Rate, "rate", 20, "read at most this many files a second")
	flags.IntVar(&cfg.Concurrency, "concurrency", 8, "read at most this many files at once")
	flags.IntVar(&cfg.PageSize, "page-size", 200, "revisions one listing reads")
	if err := flags.Parse(args); err != nil {
		return jobs.MetricSoftwareFillConfig{}, fmt.Errorf("parse flags: %w", err)
	}
	if flags.NArg() > 0 {
		return jobs.MetricSoftwareFillConfig{}, fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	return cfg, nil
}
