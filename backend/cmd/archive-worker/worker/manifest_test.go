package worker

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/models"
)

func Test_should_leave_relation_cells_empty_when_related_dataset_states_none(t *testing.T) {
	// given
	dataset := models.RelatedDataset{DOI: "10.15785/SBGRID/1303", DataType: "diffraction image data"}

	// when
	row := relatedDatasetRow(dataset)

	// then
	assert.Empty(t, row["relation"])
	assert.Empty(t, row["link_evidence"])
	assert.Equal(t, "10.15785/SBGRID/1303", row["dataset_id"])
}

func Test_should_keep_earlier_columns_in_their_positions_when_archive_state_columns_are_added(t *testing.T) {
	// given: the columns before archive_state and superseded_by, in their positions; relation and
	// link_evidence came last with Schema v0.3.0.
	before := []string{
		"record_type", "entry_id", "entry_revision", "model_id", "model_revision", "model_type", "pdb_id",
		"file_id", "file_name", "path_in_archive", "roles", "type", "level", "format", "size_bytes", "size_source",
		"recorded_sha256", "sha256_source", "recorded_after_save", "verified_at_save", "status", "reason",
		"reason_code", "verification", "verified_at", "source", "source_url", "license", "license_url", "authors",
		"affiliation", "citation_link", "dataset_id", "relation", "link_evidence",
	}

	// when
	columns := manifestColumns

	// then
	assert.Equal(t, before, columns[:len(before)])
	assert.Equal(t, []string{"archive_state", "superseded_by"}, columns[len(before):])
}

func Test_should_flag_entry_and_list_its_successors_when_the_pdb_obsoleted_it(t *testing.T) {
	// given
	model := models.SelectionModel{EntryID: "dpdb_g88ss939", EntryRevisionNumber: 3, ModelID: "dpdb_g88ss939_m_002"}
	details := models.DownloadSelectionModel{
		EntryPDBID: ptr("8CM8"),
		ArchiveStatus: &models.EntryArchiveStatus{
			State:        models.EntryArchiveStateObsolete,
			SupersededBy: []string{"9FXZ", "9ABC"},
		},
	}

	// when
	modelRow, modelErr := recordValues(model, details, true)
	entryRow, entryErr := recordValues(model, details, false)

	// then
	require.NoError(t, modelErr)
	require.NoError(t, entryErr)
	for _, row := range []manifestRow{modelRow, entryRow} {
		assert.Equal(t, "obsolete", row["archive_state"])
		assert.Equal(t, "9FXZ,9ABC", row["superseded_by"])
		assert.Equal(t, "8CM8", row["pdb_id"])
	}
}

func Test_should_write_each_archive_state_word_when_the_pdb_removed_the_entry_another_way(t *testing.T) {
	// given
	model := models.SelectionModel{EntryID: "dpdb_removed", EntryRevisionNumber: 1, ModelID: "dpdb_removed_m_001"}
	states := []models.EntryArchiveState{
		models.EntryArchiveStateWithdrawn,
		models.EntryArchiveStateRemoved,
		models.EntryArchiveStateTransferred,
	}

	for _, state := range states {
		details := models.DownloadSelectionModel{ArchiveStatus: &models.EntryArchiveStatus{State: state}}

		// when
		row, err := recordValues(model, details, true)

		// then
		require.NoError(t, err, state)
		assert.Equal(t, string(state), row["archive_state"], state)
		assert.Empty(t, row["superseded_by"], state)
	}
}

func Test_should_leave_archive_state_cells_empty_when_the_pdb_serves_the_entry(t *testing.T) {
	// given
	model := models.SelectionModel{EntryID: "dpdb_current", EntryRevisionNumber: 1, ModelID: "dpdb_current_m_001"}

	// when
	row, err := recordValues(model, models.DownloadSelectionModel{EntryPDBID: ptr("1ABC")}, true)

	// then
	require.NoError(t, err)
	assert.NotContains(t, row, "archive_state")
	assert.NotContains(t, row, "superseded_by")
}

func Test_should_leave_superseded_by_empty_when_the_pdb_names_no_successor(t *testing.T) {
	// given
	model := models.SelectionModel{EntryID: "dpdb_1hsoxrrw", EntryRevisionNumber: 2, ModelID: "dpdb_1hsoxrrw_m_001"}
	details := models.DownloadSelectionModel{
		ArchiveStatus: &models.EntryArchiveStatus{State: models.EntryArchiveStateObsolete},
	}

	// when
	row, err := recordValues(model, details, true)

	// then
	require.NoError(t, err)
	assert.Equal(t, "obsolete", row["archive_state"])
	assert.Empty(t, row["superseded_by"])
}

func Test_should_fail_when_entry_archive_state_is_unknown(t *testing.T) {
	// given
	model := models.SelectionModel{EntryID: "dpdb_unknown", EntryRevisionNumber: 1}
	details := models.DownloadSelectionModel{ArchiveStatus: &models.EntryArchiveStatus{State: "gone"}}

	// when
	_, err := recordValues(model, details, false)

	// then
	require.ErrorContains(t, err, "entry dpdb_unknown: unknown archive state: gone")
}

func Test_should_explain_the_archive_state_columns_when_readme_is_written(t *testing.T) {
	// given
	header := manifestHeader{}

	// when
	readme := readmeText(header)

	// then
	assert.Contains(t, readme, "archive_state: how the PDB removed the entry")
	assert.Contains(t, readme, "obsolete (status code OBS), withdrawn (WDRN), removed (RMVD) or transferred (TRSF)")
	assert.Contains(t, readme, "superseded_by lists the PDB IDs that replaced it")
	assert.Contains(t, readme, "were built from withdrawn coordinates")
}
