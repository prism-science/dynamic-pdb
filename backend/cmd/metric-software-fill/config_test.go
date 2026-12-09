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

func Test_should_read_the_database_and_bucket_settings_when_the_config_and_the_environment_set_them(t *testing.T) {
	// given
	writeTestConfig(t, `
db:
  host: localhost
  password: from-file
cdn:
  s3:
    bucket: dynamic-pdb
    region: us-east-1
`)
	t.Setenv("DYNAMIC_PDB_DB_PASSWORD", "from-env")

	// when
	cfg, err := readConfig("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, "localhost", cfg.DB.Host)
	assert.Equal(t, "from-env", cfg.DB.Password)
	assert.Equal(t, "dynamic-pdb", cfg.CDN.S3.Bucket)
	assert.Equal(t, "us-east-1", cfg.CDN.S3.Region)
}

func Test_should_read_the_bucket_of_each_environment_when_the_repository_configs_are_read(t *testing.T) {
	for env, bucket := range map[string]string{
		"local":      "dynamic-pdb",
		"dev":        "dev-dynamic-pdb-n-data",
		"production": "dynamic-pdb-n-data",
	} {
		t.Run(env, func(t *testing.T) {
			// given
			t.Chdir("../..")

			// when
			cfg, err := readConfig(env)

			// then
			require.NoError(t, err)
			assert.Equal(t, bucket, cfg.CDN.S3.Bucket)
			assert.Positive(t, cfg.CDN.S3.UploadMaxFileSize, "cdn.NewService needs it")
		})
	}
}

func Test_should_report_only_when_no_flag_is_given(t *testing.T) {
	// when
	cfg, err := parseFlags(nil)

	// then
	require.NoError(t, err)
	assert.Equal(t, jobs.MetricSoftwareFillConfig{Rate: 20, Concurrency: 8, PageSize: 200}, cfg)
}

func Test_should_read_every_flag_when_a_run_sets_them(t *testing.T) {
	// when
	cfg, err := parseFlags([]string{"--apply", "--limit", "1000", "--rate", "50", "--concurrency", "16", "--page-size", "500"})

	// then
	require.NoError(t, err)
	assert.Equal(t, jobs.MetricSoftwareFillConfig{Apply: true, Limit: 1000, Rate: 50, Concurrency: 16, PageSize: 500}, cfg)
}

func Test_should_refuse_a_run_when_a_flag_is_unknown_or_an_argument_is_left_over(t *testing.T) {
	for name, args := range map[string][]string{
		"unknown flag":  {"--dry-run"},
		"left-over arg": {"--apply", "now"},
	} {
		t.Run(name, func(t *testing.T) {
			// when
			_, err := parseFlags(args)

			// then
			require.Error(t, err)
		})
	}
}
