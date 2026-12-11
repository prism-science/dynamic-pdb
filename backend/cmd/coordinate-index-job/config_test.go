package main

import (
	"os"
	"path/filepath"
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

func Test_should_use_default_settings_when_config_has_no_coordinate_index_section(t *testing.T) {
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
	assert.Equal(t, 0, cfg.CoordinateIndex.MaxFilesPerRun)
	assert.Equal(t, 4*time.Minute, cfg.CoordinateIndex.ClaimFor)
	assert.Equal(t, 10*time.Minute, cfg.CoordinateIndex.FileTimeout)
	assert.Equal(t, 48*time.Hour, cfg.CoordinateIndex.RecentWindow)
	assert.False(t, cfg.CoordinateIndex.Fill)
	assert.Equal(t, 2000, cfg.CoordinateIndex.FillBatchSize)
	assert.False(t, cfg.CoordinateIndex.ArchiveFiles)
	assert.False(t, cfg.CoordinateIndex.ResidueCounts)
	assert.False(t, cfg.CoordinateIndex.ResidueFill)
	assert.False(t, cfg.CoordinateIndex.MemberCounts)
	assert.Equal(t, 500, cfg.CoordinateIndex.MemberCountsPerRun)
	assert.InDelta(t, 5.0, cfg.CoordinateIndex.MemberCountsRate, 0)
	assert.False(t, cfg.CoordinateIndex.MemberCountFill)
	assert.False(t, cfg.CoordinateIndex.ResidueRows)
	assert.False(t, cfg.CoordinateIndex.ResidueRowsFill)
	assert.False(t, cfg.CoordinateIndex.ResidueRowsArchiveCopies)
	assert.Equal(t, "localhost", cfg.DB.Host)
}

func Test_should_read_the_archive_copies_switch_from_the_section_and_the_environment_when_both_set_it(t *testing.T) {
	// given: the section turns residue rows and their archive copies on.
	writeTestConfig(t, `
db:
  host: localhost
coordinate_index:
  residue_rows: true
  residue_rows_archive_copies: true
`)

	// when: read as the section sets it, then with the environment turning the archive copies off
	// again, as a rollback would.
	fromSection, sectionErr := readConfig("test")
	t.Setenv("DYNAMIC_PDB_COORDINATE_INDEX_RESIDUE_ROWS_ARCHIVE_COPIES", "false")
	fromEnvironment, environmentErr := readConfig("test")

	// then
	require.NoError(t, sectionErr)
	require.NoError(t, environmentErr)
	assert.True(t, fromSection.CoordinateIndex.ResidueRowsArchiveCopies)
	assert.False(t, fromEnvironment.CoordinateIndex.ResidueRowsArchiveCopies)
}

func Test_should_read_the_switches_from_the_section_and_the_environment_when_both_set_them(t *testing.T) {
	// given: the section turns archive files on; the CronJob's environment turns the fill on and
	// caps the run.
	writeTestConfig(t, `
db:
  host: localhost
coordinate_index:
  archive_files: true
`)
	t.Setenv("DYNAMIC_PDB_COORDINATE_INDEX_FILL", "true")
	t.Setenv("DYNAMIC_PDB_COORDINATE_INDEX_MAX_FILES_PER_RUN", "500")

	// when
	cfg, err := readConfig("test")

	// then
	require.NoError(t, err)
	assert.True(t, cfg.CoordinateIndex.ArchiveFiles)
	assert.True(t, cfg.CoordinateIndex.Fill)
	assert.Equal(t, 500, cfg.CoordinateIndex.MaxFilesPerRun)
}

func Test_should_read_the_conformer_switches_from_the_section_and_the_environment_when_both_set_them(t *testing.T) {
	// given: the section turns conformer counts on; the CronJob's environment turns their fill on.
	writeTestConfig(t, `
db:
  host: localhost
coordinate_index:
  residue_counts: true
`)
	t.Setenv("DYNAMIC_PDB_COORDINATE_INDEX_RESIDUE_FILL", "true")

	// when
	cfg, err := readConfig("test")

	// then
	require.NoError(t, err)
	assert.True(t, cfg.CoordinateIndex.ResidueCounts)
	assert.True(t, cfg.CoordinateIndex.ResidueFill)
}

func Test_should_read_the_residue_row_switches_from_the_section_when_the_config_sets_them(t *testing.T) {
	// given: the section turns residue rows and their fill on.
	writeTestConfig(t, `
db:
  host: localhost
coordinate_index:
  residue_rows: true
  residue_rows_fill: true
`)

	// when
	cfg, err := readConfig("test")

	// then
	require.NoError(t, err)
	assert.True(t, cfg.CoordinateIndex.ResidueRows)
	assert.True(t, cfg.CoordinateIndex.ResidueRowsFill)
}

func Test_should_read_the_member_report_switch_from_the_environment_when_it_sets_it(t *testing.T) {
	// given
	writeTestConfig(t, `
db:
  host: localhost
coordinate_index:
  residue_rows: true
`)
	t.Setenv("DYNAMIC_PDB_COORDINATE_INDEX_RESIDUE_MEMBER_REPORTS", "true")

	// when
	cfg, err := readConfig("test")

	// then
	require.NoError(t, err)
	assert.True(t, cfg.CoordinateIndex.ResidueMemberReports)
}

func Test_should_store_residue_rows_in_dev_and_production_when_the_repository_configs_are_read(t *testing.T) {
	type switches struct{ rows, fill, memberReports, archiveCopies bool }
	for env, want := range map[string]switches{
		"local":      {},
		"dev":        {rows: true, fill: true, archiveCopies: true},
		"production": {rows: true, fill: true, archiveCopies: true},
	} {
		t.Run(env, func(t *testing.T) {
			// given
			t.Chdir("../..")

			// when
			cfg, err := readConfig(env)

			// then: dev since its switch-on PR (S12), production since its own (S13); member reports are
			// their own PR, after the fill. The rows need conformer counts, on in every environment (see
			// Test_should_count_conformers_in_every_environment_when_the_repository_configs_are_read).
			require.NoError(t, err)
			assert.Equal(t, want.rows, cfg.CoordinateIndex.ResidueRows)
			assert.Equal(t, want.fill, cfg.CoordinateIndex.ResidueRowsFill)
			assert.Equal(t, want.memberReports, cfg.CoordinateIndex.ResidueMemberReports)
			assert.Equal(t, want.archiveCopies, cfg.CoordinateIndex.ResidueRowsArchiveCopies)
		})
	}
}

func Test_should_read_the_claim_window_from_the_environment_when_the_cronjob_sets_it(t *testing.T) {
	// given: deploy/values.yaml's claimFor reaches the job as DYNAMIC_PDB_COORDINATE_INDEX_CLAIM_FOR.
	writeTestConfig(t, `
db:
  host: localhost
`)
	t.Setenv("DYNAMIC_PDB_COORDINATE_INDEX_CLAIM_FOR", "8m")

	// when
	cfg, err := readConfig("test")

	// then
	require.NoError(t, err)
	assert.Equal(t, 8*time.Minute, cfg.CoordinateIndex.ClaimFor)
}

func Test_should_count_conformers_in_every_environment_when_the_repository_configs_are_read(t *testing.T) {
	for _, env := range []string{"local", "dev", "production"} {
		t.Run(env, func(t *testing.T) {
			// given
			t.Chdir("../..")

			// when
			cfg, err := readConfig(env)

			// then
			require.NoError(t, err)
			assert.True(t, cfg.CoordinateIndex.ResidueCounts)
			assert.False(t, cfg.CoordinateIndex.ResidueFill, "the conformer fill is turned on in deploy/values.yaml only")
		})
	}
}

func Test_should_turn_archive_files_on_in_dev_and_production_only_when_the_repository_configs_are_read(t *testing.T) {
	for env, want := range map[string]bool{"local": false, "dev": true, "production": true} {
		t.Run(env, func(t *testing.T) {
			// given
			t.Chdir("../..")

			// when
			cfg, err := readConfig(env)

			// then
			require.NoError(t, err)
			assert.Equal(t, want, cfg.CoordinateIndex.ArchiveFiles)
			assert.False(t, cfg.CoordinateIndex.Fill, "the fill is turned on in deploy/values.yaml only")
		})
	}
}

func Test_should_read_the_member_count_switches_from_the_section_when_the_config_sets_them(t *testing.T) {
	// given: the section turns member counts and their fill on, and paces the writes.
	writeTestConfig(t, `
db:
  host: localhost
coordinate_index:
  member_counts: true
  member_counts_per_run: 50
  member_counts_rate: 2.5
  member_count_fill: true
`)

	// when
	cfg, err := readConfig("test")

	// then
	require.NoError(t, err)
	assert.True(t, cfg.CoordinateIndex.MemberCounts)
	assert.Equal(t, 50, cfg.CoordinateIndex.MemberCountsPerRun)
	assert.InDelta(t, 2.5, cfg.CoordinateIndex.MemberCountsRate, 0)
	assert.True(t, cfg.CoordinateIndex.MemberCountFill)
}

func Test_should_keep_member_counts_on_and_their_fill_off_in_dev_and_production_when_the_repository_configs_are_read(t *testing.T) {
	type switches struct{ memberCounts, memberCountFill bool }
	for env, want := range map[string]switches{
		"local":      {memberCounts: false, memberCountFill: false},
		"dev":        {memberCounts: true, memberCountFill: false},
		"production": {memberCounts: true, memberCountFill: false},
	} {
		t.Run(env, func(t *testing.T) {
			// given
			t.Chdir("../..")

			// when
			cfg, err := readConfig(env)

			// then: dev (S9) and production (S10) write member counts; their fills ended and are off
			// again (S11); local has neither.
			require.NoError(t, err)
			assert.Equal(t, want.memberCounts, cfg.CoordinateIndex.MemberCounts)
			assert.Equal(t, want.memberCountFill, cfg.CoordinateIndex.MemberCountFill)
		})
	}
}
