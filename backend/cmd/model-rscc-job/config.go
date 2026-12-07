package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/viper"

	"dynamic-pdb/backend/cmd/model-rscc-job/jobs"
	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/services/cdn"
)

// pinnedCCTBXVersion is the cctbx-base version backend/mmtbx/environment.yml pins. The job refuses
// to start on an image with another one; a test keeps the two equal.
const pinnedCCTBXVersion = "2026.10"

type config struct {
	DB         db.Config        `mapstructure:"db"`
	CDN        cdn.Config       `mapstructure:"cdn"`
	ModelRSCC  jobs.Config      `mapstructure:"model_rscc"`
	MolProbity molProbityConfig `mapstructure:"molprobity"`
}

// molProbityConfig switches the MolProbity calculator. It runs after the RSCC in the same job,
// with model_rscc's settings and limits.
type molProbityConfig struct {
	Enabled bool `mapstructure:"enabled"`
}

func readConfig(filename string) (config, error) {
	v := viper.NewWithOptions(viper.KeyDelimiter("::"))
	v.SetEnvPrefix("DYNAMIC_PDB")
	v.SetEnvKeyReplacer(strings.NewReplacer("::", "_"))
	v.AutomaticEnv()
	v.SetDefault("model_rscc::dry_run", false)
	v.SetDefault("model_rscc::max_models_per_run", 0)
	// A run starts every hour; it stops claiming before the next one starts. A model claimed just
	// before the end may run up to mmtbx::timeout longer.
	v.SetDefault("model_rscc::claim_for", 50*time.Minute)
	// A 500 MB Ensemble file downloads in well under a minute; this stops one that hangs.
	v.SetDefault("model_rscc::file_timeout", 10*time.Minute)
	// Each pod writes at most this many new revisions a second; the database sees pods × this.
	v.SetDefault("model_rscc::max_writes_per_second", 2.0)
	v.SetDefault("model_rscc::work_dir", "")
	// Where the mmtbx job image (backend/mmtbx/Dockerfile) keeps its Python and scripts.
	v.SetDefault("model_rscc::mmtbx::python", "/opt/conda/bin/python")
	v.SetDefault("model_rscc::mmtbx::scripts_dir", "/app/mmtbx")
	// The pilot's largest model (a 67-member Ensemble, 144k atoms) took 20 s and 0.7 GB on one CPU.
	v.SetDefault("model_rscc::mmtbx::timeout", 30*time.Minute)
	v.SetDefault("model_rscc::mmtbx::memory_limit_mb", 6144)
	v.SetDefault("model_rscc::mmtbx::cctbx_version", pinnedCCTBXVersion)
	// Off until its rollout: backend/config/<env>.yml switches it on (molprobity::enabled).
	v.SetDefault("molprobity::enabled", false)
	v.SetConfigType("yaml")
	v.AddConfigPath("config")
	v.SetConfigName(filename)

	if err := v.ReadInConfig(); err != nil {
		return config{}, fmt.Errorf("model rscc config: read: %w", err)
	}

	var cfg config
	if err := v.Unmarshal(&cfg); err != nil {
		return config{}, fmt.Errorf("model rscc config: unmarshal: %w", err)
	}
	return cfg, nil
}
