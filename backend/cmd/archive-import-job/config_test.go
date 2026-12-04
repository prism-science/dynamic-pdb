package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/validation"
)

func writeTestConfig(t *testing.T, contents string) {
	t.Helper()
	tmpDir := t.TempDir()
	configDir := filepath.Join(tmpDir, "config")
	require.NoError(t, os.Mkdir(configDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(configDir, "test.yml"), []byte(contents), 0o644))
	t.Chdir(tmpDir)
}

func Test_should_use_default_settings_when_config_has_no_archive_import_section(t *testing.T) {
	// given
	writeTestConfig(t, `
db:
  host: localhost
`)

	// when
	cfg, err := readConfig("test")

	// then
	require.NoError(t, err)
	importCfg := cfg.ArchiveImport
	assert.False(t, importCfg.Weekly.Enabled)
	assert.False(t, importCfg.Weekly.DryRun)
	assert.Equal(t, 14, importCfg.Weekly.OverlapDays)
	assert.False(t, importCfg.Backfill.Enabled)
	assert.Equal(t, 1000, importCfg.Backfill.MaxEntriesPerRun)
	assert.Equal(t, []string{"X-RAY DIFFRACTION"}, importCfg.Rule.Methods)
	assert.True(t, importCfg.Rule.RequireStructureFactors)
	assert.Equal(t, 2.0, importCfg.Rule.ResolutionBelow)
	assert.Equal(t, 4, importCfg.DownloadConcurrency)
	assert.Equal(t, 110*time.Minute, importCfg.RunFor)
	assert.Equal(t, validation.ModeLogOnly, cfg.Validation.Mode)
	assert.Equal(t, "localhost", cfg.DB.Host)
}

func Test_should_take_settings_from_environment_when_variables_are_set(t *testing.T) {
	// given
	writeTestConfig(t, `
db:
  host: localhost
  statement_timeout: 10s
`)
	t.Setenv("DYNAMIC_PDB_ARCHIVE_IMPORT_WEEKLY_ENABLED", "true")
	t.Setenv("DYNAMIC_PDB_ARCHIVE_IMPORT_WEEKLY_DRY_RUN", "true")
	t.Setenv("DYNAMIC_PDB_ARCHIVE_IMPORT_WEEKLY_FIRST_RELEASE_DATE", "2026-12-09")
	t.Setenv("DYNAMIC_PDB_ARCHIVE_IMPORT_BACKFILL_MAX_ENTRIES_PER_RUN", "200")
	t.Setenv("DYNAMIC_PDB_ARCHIVE_IMPORT_RULE_RESOLUTION_BELOW", "2.5")
	t.Setenv("DYNAMIC_PDB_ARCHIVE_IMPORT_RUN_FOR", "30m")
	t.Setenv("DYNAMIC_PDB_DB_STATEMENT_TIMEOUT", "30s")

	// when
	cfg, err := readConfig("test")

	// then
	require.NoError(t, err)
	assert.True(t, cfg.ArchiveImport.Weekly.Enabled)
	assert.True(t, cfg.ArchiveImport.Weekly.DryRun)
	assert.Equal(t, "2026-12-09", cfg.ArchiveImport.Weekly.FirstReleaseDate)
	assert.Equal(t, 200, cfg.ArchiveImport.Backfill.MaxEntriesPerRun)
	assert.Equal(t, 2.5, cfg.ArchiveImport.Rule.ResolutionBelow)
	assert.Equal(t, 30*time.Minute, cfg.ArchiveImport.RunFor)
	assert.Equal(t, 30*time.Second, cfg.DB.StatementTimeout)
}

func Test_should_have_both_modes_off_and_the_default_rule_when_environment_configs_are_read(t *testing.T) {
	for _, env := range []string{"local", "dev", "production"} {
		t.Run(env, func(t *testing.T) {
			// given
			t.Chdir(filepath.Join("..", ".."))

			// when
			cfg, err := readConfig(env)

			// then
			require.NoError(t, err)
			assert.False(t, cfg.ArchiveImport.Weekly.Enabled)
			assert.False(t, cfg.ArchiveImport.Backfill.Enabled)
			assert.Equal(t, []string{"X-RAY DIFFRACTION"}, cfg.ArchiveImport.Rule.Methods)
			assert.True(t, cfg.ArchiveImport.Rule.RequireStructureFactors)
			assert.Equal(t, 2.0, cfg.ArchiveImport.Rule.ResolutionBelow)
			assert.NotEmpty(t, cfg.CDN.S3.Bucket, "thumbnails are copied to the environment's bucket")
		})
	}
}

func Test_should_read_mode_flag_when_mode_is_known(t *testing.T) {
	for _, mode := range []models.ArchiveImportMode{models.ArchiveImportModeWeekly, models.ArchiveImportModeBackfill} {
		t.Run(string(mode), func(t *testing.T) {
			// when
			parsed, err := parseMode([]string{"-mode", string(mode)})

			// then
			require.NoError(t, err)
			assert.Equal(t, mode, parsed)
		})
	}
}

func Test_should_refuse_mode_flag_when_it_is_missing_unknown_or_followed_by_arguments(t *testing.T) {
	testCases := []struct {
		name string
		args []string
		want string
	}{
		{name: "missing", args: nil, want: "-mode is required: weekly or backfill"},
		{name: "unknown", args: []string{"-mode", "monthly"}, want: "unknown archive import mode: monthly"},
		{name: "extra argument", args: []string{"-mode", "weekly", "now"}, want: "unexpected arguments: now"},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			// when
			_, err := parseMode(testCase.args)

			// then
			require.Error(t, err)
			assert.EqualError(t, err, testCase.want)
		})
	}
}

func Test_should_exit_without_connecting_when_mode_is_off_in_config(t *testing.T) {
	// given
	// The database host is unreachable, so the run fails if it connects.
	writeTestConfig(t, `
db:
  host: 127.0.0.1
  port: 1
archive_import:
  weekly:
    enabled: false
`)
	t.Setenv("DYNAMIC_PDB_ENV", "test")
	logs := captureLogs(t)

	// when
	code := run([]string{"-mode", "weekly"})

	// then
	assert.Equal(t, 0, code)
	assert.Contains(t, logs.String(), "archive import disabled")
	assert.Contains(t, logs.String(), "mode=weekly")
}

func Test_should_fail_when_mode_flag_is_missing_from_the_command_line(t *testing.T) {
	// given
	logs := captureLogs(t)

	// when
	code := run(nil)

	// then
	assert.Equal(t, 1, code)
	assert.Contains(t, logs.String(), "-mode is required")
}

// captureLogs sends the default logger's output to the returned buffer until the test ends.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logs
}

func Test_should_return_local_env_when_dynamic_pdb_env_is_empty(t *testing.T) {
	// given
	t.Setenv("DYNAMIC_PDB_ENV", "")

	// when
	env := envFromEnvironment()

	// then
	assert.Equal(t, "local", env)
}
