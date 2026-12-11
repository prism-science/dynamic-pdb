package main

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeTestConfig(t *testing.T, contents string) {
	t.Helper()
	tmpDir := t.TempDir()
	configDir := filepath.Join(tmpDir, "config")
	require.NoError(t, os.Mkdir(configDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "test.yml"), []byte(contents), 0o644))
	t.Chdir(tmpDir)
}

func Test_should_use_the_image_paths_and_the_pinned_cctbx_when_config_has_no_model_rscc_section(t *testing.T) {
	// given
	writeTestConfig(t, `
db:
  host: localhost
cdn:
  s3:
    bucket: dynamic-pdb
`)

	// when
	cfg, err := readConfig("test")

	// then
	require.NoError(t, err)
	assert.False(t, cfg.ModelRSCC.DryRun)
	assert.Equal(t, 0, cfg.ModelRSCC.MaxModelsPerRun)
	assert.Equal(t, 50*time.Minute, cfg.ModelRSCC.ClaimFor)
	assert.Equal(t, 10*time.Minute, cfg.ModelRSCC.FileTimeout)
	assert.InDelta(t, 2.0, cfg.ModelRSCC.MaxWritesPerSecond, 0)
	assert.Empty(t, cfg.ModelRSCC.WorkDir)
	assert.Equal(t, "/opt/conda/bin/python", cfg.ModelRSCC.MMTBX.Python)
	assert.Equal(t, "/app/mmtbx", cfg.ModelRSCC.MMTBX.ScriptsDir)
	assert.Equal(t, 30*time.Minute, cfg.ModelRSCC.MMTBX.Timeout)
	assert.Equal(t, 6144, cfg.ModelRSCC.MMTBX.MemoryLimitMB)
	assert.Equal(t, pinnedCCTBXVersion, cfg.ModelRSCC.MMTBX.CCTBXVersion)
	assert.Equal(t, "localhost", cfg.DB.Host)
}

func Test_should_read_the_run_limits_from_the_model_rscc_section_when_the_config_sets_them(t *testing.T) {
	// given
	writeTestConfig(t, `
db:
  host: localhost
model_rscc:
  dry_run: true
  max_models_per_run: 20
  max_writes_per_second: 0.5
  mmtbx:
    timeout: 5m
    memory_limit_mb: 2048
`)

	// when
	cfg, err := readConfig("test")

	// then
	require.NoError(t, err)
	assert.True(t, cfg.ModelRSCC.DryRun)
	assert.Equal(t, 20, cfg.ModelRSCC.MaxModelsPerRun)
	assert.InDelta(t, 0.5, cfg.ModelRSCC.MaxWritesPerSecond, 0)
	assert.Equal(t, 5*time.Minute, cfg.ModelRSCC.MMTBX.Timeout)
	assert.Equal(t, 2048, cfg.ModelRSCC.MMTBX.MemoryLimitMB)
	assert.Equal(t, "/app/mmtbx", cfg.ModelRSCC.MMTBX.ScriptsDir)
}

func Test_should_pin_the_cctbx_version_the_image_installs_when_the_config_is_read(t *testing.T) {
	// given
	environment, err := os.ReadFile(filepath.Join("..", "..", "mmtbx", "environment.yml"))
	require.NoError(t, err)

	// when
	pin := regexp.MustCompile(`(?m)^\s*-\s*cctbx-base=([^=\s]+)=`).FindSubmatch(environment)

	// then
	require.NotNil(t, pin, "environment.yml pins no cctbx-base version")
	assert.Equal(t, pinnedCCTBXVersion, string(pin[1]))
}

func Test_should_let_dev_write_and_keep_production_in_dry_runs_until_its_own_rollout(t *testing.T) {
	for _, tc := range []struct {
		env    string
		dryRun bool
	}{
		{env: "dev", dryRun: false},
		{env: "production", dryRun: true},
	} {
		t.Run(tc.env, func(t *testing.T) {
			// given
			t.Chdir(filepath.Join("..", ".."))

			// when
			cfg, err := readConfig(tc.env)

			// then
			require.NoError(t, err)
			assert.Equal(t, tc.dryRun, cfg.ModelRSCC.DryRun)
		})
	}
}

func Test_should_switch_molprobity_on_for_dev_and_keep_it_off_for_production_until_its_own_rollout(t *testing.T) {
	for _, tc := range []struct {
		env     string
		enabled bool
	}{
		{env: "dev", enabled: true},
		{env: "production", enabled: false},
	} {
		t.Run(tc.env, func(t *testing.T) {
			// given
			t.Chdir(filepath.Join("..", ".."))

			// when
			cfg, err := readConfig(tc.env)

			// then
			require.NoError(t, err)
			assert.Equal(t, tc.enabled, cfg.MolProbity.Enabled)
		})
	}
}

func Test_should_leave_molprobity_off_when_no_config_or_environment_switches_it_on(t *testing.T) {
	// given
	writeTestConfig(t, `
db:
  host: localhost
`)

	// when
	cfg, err := readConfig("test")

	// then
	require.NoError(t, err)
	assert.False(t, cfg.MolProbity.Enabled)
}

func Test_should_switch_molprobity_on_when_the_environment_says_so(t *testing.T) {
	// given
	writeTestConfig(t, `
db:
  host: localhost
`)
	t.Setenv("DYNAMIC_PDB_MOLPROBITY_ENABLED", "true")

	// when
	cfg, err := readConfig("test")

	// then
	require.NoError(t, err)
	assert.True(t, cfg.MolProbity.Enabled)
}
