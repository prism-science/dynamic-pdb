package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/models"
)

func writeTestConfig(t *testing.T, contents string) {
	t.Helper()
	tmpDir := t.TempDir()
	configDir := filepath.Join(tmpDir, "config")
	require.NoError(t, os.Mkdir(configDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "test.yml"), []byte(contents), 0o644))
	t.Chdir(tmpDir)
}

func Test_should_read_the_database_settings_from_the_config_and_the_environment_when_both_set_them(t *testing.T) {
	// given
	writeTestConfig(t, `
db:
  host: localhost
  name: dynamic_pdb
  password: from-file
`)
	t.Setenv("DYNAMIC_PDB_DB_PASSWORD", "from-env")

	// when
	cfg, err := readConfig("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, "localhost", cfg.DB.Host)
	assert.Equal(t, "dynamic_pdb", cfg.DB.Name)
	assert.Equal(t, "from-env", cfg.DB.Password)
}

func Test_should_report_only_when_only_the_model_type_is_given(t *testing.T) {
	// when
	cfg, err := parseFlags([]string{"--model-type", "Deposited"})

	// then
	require.NoError(t, err)
	assert.Equal(t, jobs.AltlocRecomputeConfig{ModelType: models.StructureModelTypeDeposited, Rate: 5, PageSize: 500}, cfg)
}

func Test_should_read_every_flag_when_a_run_sets_them(t *testing.T) {
	// when
	cfg, err := parseFlags([]string{
		"--model-type", "Multiconformer", "--apply", "--restore", "--limit", "1000", "--rate", "2", "--page-size", "50",
	})

	// then
	require.NoError(t, err)
	assert.Equal(t, jobs.AltlocRecomputeConfig{
		ModelType: models.StructureModelTypeMulticonformer, Apply: true, Restore: true, Limit: 1000, Rate: 2, PageSize: 50,
	}, cfg)
}

func Test_should_refuse_a_run_when_its_flags_are_wrong(t *testing.T) {
	for name, testCase := range map[string]struct {
		args    []string
		message string
	}{
		"unknown flag":            {args: []string{"--model-type", "Deposited", "--dry-run"}, message: "parse flags"},
		"left-over arg":           {args: []string{"--model-type", "Deposited", "--apply", "now"}, message: "unexpected arguments"},
		"no model type":           {args: []string{"--apply"}, message: "model type is required"},
		"ensembles":               {args: []string{"--model-type", "Ensemble"}, message: "unknown model type"},
		"single conformers":       {args: []string{"--model-type", "Single Conformer"}, message: "unknown model type"},
		"model type in lowercase": {args: []string{"--model-type", "deposited"}, message: "unknown model type"},
		"negative limit":          {args: []string{"--model-type", "Deposited", "--limit", "-1"}, message: "limit"},
		"no rate":                 {args: []string{"--model-type", "Deposited", "--rate", "0"}, message: "rate"},
		"no page size":            {args: []string{"--model-type", "Deposited", "--page-size", "0"}, message: "page size"},
	} {
		t.Run(name, func(t *testing.T) {
			// when
			_, err := parseFlags(testCase.args)

			// then
			require.ErrorContains(t, err, testCase.message)
		})
	}
}
