package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/viper"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/jobs"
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
		return config{}, fmt.Errorf("coordinate refresh config: read: %w", err)
	}

	var cfg config
	if err := settings.Unmarshal(&cfg); err != nil {
		return config{}, fmt.Errorf("coordinate refresh config: unmarshal: %w", err)
	}
	return cfg, nil
}

// parseFlags reads what one run does and checks it before the run connects to the database.
// Without --apply a run writes nothing.
func parseFlags(args []string) (jobs.CoordinateRefreshConfig, error) {
	flags := flag.NewFlagSet("coordinate-refresh", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var cfg jobs.CoordinateRefreshConfig
	var pdbIDs string
	flags.BoolVar(&cfg.Apply, "apply", false, "write the new revisions (without it, report what would change)")
	flags.BoolVar(&cfg.IncludeAtomSiteChanged, "include-atom-site-changed", false,
		"also refresh the models whose coordinates RCSB changed since our copy")
	flags.IntVar(&cfg.Limit, "limit", 0, "refresh at most this many models (0: no cap)")
	flags.Float64Var(&cfg.Rate, "rate", 2, "examine at most this many models a second (two RCSB requests each)")
	flags.IntVar(&cfg.PageSize, "page-size", 200, "models one listing reads")
	flags.StringVar(&pdbIDs, "pdb-ids", "", "comma-separated PDB IDs to limit the run to (a pilot)")
	if err := flags.Parse(args); err != nil {
		return jobs.CoordinateRefreshConfig{}, fmt.Errorf("parse flags: %w", err)
	}
	if flags.NArg() > 0 {
		return jobs.CoordinateRefreshConfig{}, fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	ids, err := parsePDBIDs(pdbIDs)
	if err != nil {
		return jobs.CoordinateRefreshConfig{}, fmt.Errorf("check flags: %w", err)
	}
	cfg.PDBIDs = ids
	if err := cfg.Validate(); err != nil {
		return jobs.CoordinateRefreshConfig{}, fmt.Errorf("check flags: %w", err)
	}
	return cfg, nil
}

// parsePDBIDs reads --pdb-ids: upper case, each once, none empty.
func parsePDBIDs(text string) ([]string, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	var ids []string
	for part := range strings.SplitSeq(text, ",") {
		id := strings.ToUpper(strings.TrimSpace(part))
		if id == "" {
			return nil, errors.New("--pdb-ids has an empty PDB ID")
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}
