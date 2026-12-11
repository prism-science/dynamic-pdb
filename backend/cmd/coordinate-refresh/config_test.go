package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/jobs"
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

func Test_should_report_only_at_two_models_a_second_when_no_flag_is_given(t *testing.T) {
	// when
	cfg, err := parseFlags(nil)

	// then
	require.NoError(t, err)
	assert.Equal(t, jobs.CoordinateRefreshConfig{Rate: 2, PageSize: 200}, cfg)
}

func Test_should_read_every_flag_when_a_run_sets_them(t *testing.T) {
	// when
	cfg, err := parseFlags([]string{
		"--apply", "--include-atom-site-changed", "--limit", "50", "--rate", "1", "--page-size", "20",
		"--pdb-ids", " 3gah, 6ONG ,3GAH",
	})

	// then
	require.NoError(t, err)
	assert.Equal(t, jobs.CoordinateRefreshConfig{
		Apply: true, IncludeAtomSiteChanged: true, Limit: 50, Rate: 1, PageSize: 20, PDBIDs: []string{"3GAH", "6ONG"},
	}, cfg)
}

func Test_should_refuse_a_run_when_its_flags_are_wrong(t *testing.T) {
	for name, testCase := range map[string]struct {
		args    []string
		message string
	}{
		"unknown flag":   {args: []string{"--dry-run"}, message: "parse flags"},
		"left-over arg":  {args: []string{"--apply", "now"}, message: "unexpected arguments"},
		"negative limit": {args: []string{"--limit", "-1"}, message: "limit"},
		"no rate":        {args: []string{"--rate", "0"}, message: "rate"},
		"no page size":   {args: []string{"--page-size", "0"}, message: "page size"},
		"empty PDB ID":   {args: []string{"--pdb-ids", "3GAH,,6ONG"}, message: "empty PDB ID"},
	} {
		t.Run(name, func(t *testing.T) {
			// when
			_, err := parseFlags(testCase.args)

			// then
			require.ErrorContains(t, err, testCase.message)
		})
	}
}
