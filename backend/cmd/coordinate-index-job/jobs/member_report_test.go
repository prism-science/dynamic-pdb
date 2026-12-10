package jobs

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/cif"
)

// twoMemberEnsemble is an mmCIF of two model frames: LYS 1 split into letters A and B in model 1,
// and GLY 2.
const twoMemberEnsemble = "data_TEST\nloop_\n_atom_site.group_PDB\n_atom_site.id\n_atom_site.type_symbol\n" +
	"_atom_site.label_atom_id\n_atom_site.label_alt_id\n_atom_site.label_comp_id\n_atom_site.label_asym_id\n" +
	"_atom_site.label_entity_id\n_atom_site.label_seq_id\n_atom_site.occupancy\n_atom_site.auth_seq_id\n" +
	"_atom_site.auth_asym_id\n_atom_site.pdbx_PDB_model_num\n_atom_site.B_iso_or_equiv\n" +
	"ATOM 1 C CA . LYS A 1 1 1.00 1 A 1 10.0\n" +
	"ATOM 2 C CB A LYS A 1 1 0.50 1 A 1 20.0\n" +
	"ATOM 3 C CB B LYS A 1 1 0.50 1 A 1 40.0\n" +
	"ATOM 4 C CA . GLY A 1 2 1.00 2 A 1 5.0\n" +
	"ATOM 5 C CA . LYS A 1 1 1.00 1 A 2 30.0\n" +
	"ATOM 6 C CA . GLY A 1 2 1.00 2 A 2 15.0\n#\n"

// memberReportConfig has residue rows and member reports on, and the conformer counts the rows
// need.
func memberReportConfig() Config {
	cfg := testConfig()
	cfg.ResidueCounts = true
	cfg.ResidueRows = true
	cfg.ResidueMemberReports = true
	return cfg
}

func gunzipText(t *testing.T, content []byte) string {
	t.Helper()
	reader, err := gzip.NewReader(bytes.NewReader(content))
	require.NoError(t, err)
	text, err := io.ReadAll(reader)
	require.NoError(t, err)
	return string(text)
}

func Test_should_upload_the_member_report_next_to_the_models_files_and_record_it_when_member_reports_are_on(t *testing.T) {
	// given: a two-member Ensemble's file, uploaded for a model of entry E1.
	claim := storedClaim("ensemble.cif", ptr("mmcif"), 1)
	modelID := "E1_m_001"
	queue := &fakeQueue{
		claims:     []models.CoordinateIndexClaim{claim},
		fileModels: map[uuid.UUID]*models.FileModel{claim.ArtifactID: {EntryID: "E1", ModelID: modelID}},
	}
	files := &fakeFiles{contents: map[string][]byte{"ensemble.cif": []byte(twoMemberEnsemble)}}
	job := newTestJob(t, queue, files, memberReportConfig())

	// when
	err := job.Run(context.Background())

	// then: one gzip CSV in the model's folder, keyed as wwPDB keys its rows, with OWAB = sum(occupancy
	// x B) / atoms per member; LYS 1 of model 1 has a row per letter, each with the residue's values.
	require.NoError(t, err)
	rows := queue.savedRows[claim.ArtifactID]
	require.NotNil(t, rows)
	require.NotNil(t, rows.Report)
	file := rows.Report.File
	key := "E1/models/" + modelID + "/artifacts/" + file.ID.String() + "/residue-member-report.csv.gz"
	content, uploaded := files.written[key]
	require.True(t, uploaded, "uploaded to %s", key)
	assert.Equal(t, "PDB_model_num,label_asym_id,label_seq_id,label_comp_id,label_alt_id,OWAB,average_occupancy\n"+
		"1,A,1,LYS,A,13.333,0.667\n"+
		"1,A,1,LYS,B,13.333,0.667\n"+
		"1,A,2,GLY,,5.000,1.000\n"+
		"2,A,1,LYS,,30.000,1.000\n"+
		"2,A,2,GLY,,15.000,1.000\n", gunzipText(t, content))
	assert.Equal(t, 5, rows.Report.Rows)
	digest := sha256.Sum256(content)
	assert.Equal(t, hex.EncodeToString(digest[:]), *file.SHA256)
	assert.Equal(t, bucketPrefix+key, *file.URI)
	assert.Equal(t, int64(len(content)), *file.SizeBytes)
	assert.Equal(t, "csv.gz", *file.Format)
	assert.Equal(t, models.ArtifactLevelL3, file.Level)
	assert.Equal(t, models.ArtifactTypeOther, file.Type)
	assert.Empty(t, queue.failures)
}

func Test_should_retry_the_read_later_and_store_nothing_when_the_member_report_upload_fails(t *testing.T) {
	// given
	claim := storedClaim("ensemble.cif", ptr("mmcif"), 1)
	queue := &fakeQueue{
		claims:     []models.CoordinateIndexClaim{claim},
		fileModels: map[uuid.UUID]*models.FileModel{claim.ArtifactID: {EntryID: "E1", ModelID: "E1_m_001"}},
	}
	files := &fakeFiles{contents: map[string][]byte{"ensemble.cif": []byte(twoMemberEnsemble)}, writeErr: errors.New("bucket unavailable")}
	job := newTestJob(t, queue, files, memberReportConfig())

	// when
	err := job.Run(context.Background())

	// then: the set is not saved, and the read is tried again later.
	require.NoError(t, err)
	assert.NotContains(t, queue.saved, claim.ArtifactID)
	require.Len(t, queue.failures, 1)
	assert.Contains(t, queue.failures[0].message, "member report")
	assert.NotNil(t, queue.failures[0].retryAt)
}

func Test_should_store_the_rows_with_a_warning_and_no_report_when_no_model_uses_the_file(t *testing.T) {
	// given
	claim := storedClaim("ensemble.cif", ptr("mmcif"), 1)
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
	files := &fakeFiles{contents: map[string][]byte{"ensemble.cif": []byte(twoMemberEnsemble)}}
	job := newTestJob(t, queue, files, memberReportConfig())

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	rows := queue.savedRows[claim.ArtifactID]
	require.NotNil(t, rows)
	assert.Nil(t, rows.Report)
	assert.Empty(t, files.written)
	assert.Contains(t, queue.saved[claim.ArtifactID].index.Warnings, memberReportNoModelWarning)
}

func Test_should_write_no_member_report_when_the_file_has_one_model_frame(t *testing.T) {
	// given
	claim := storedClaim("model.cif", ptr("mmcif"), 1)
	queue := &fakeQueue{
		claims:     []models.CoordinateIndexClaim{claim},
		fileModels: map[uuid.UUID]*models.FileModel{claim.ArtifactID: {EntryID: "E1", ModelID: "E1_m_001"}},
	}
	files := &fakeFiles{contents: map[string][]byte{"model.cif": []byte(mmcifWithAlternates)}}
	job := newTestJob(t, queue, files, memberReportConfig())

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	rows := queue.savedRows[claim.ArtifactID]
	require.NotNil(t, rows)
	assert.Nil(t, rows.Report)
	assert.Empty(t, files.written)
}

func Test_should_refuse_member_reports_when_residue_rows_are_off(t *testing.T) {
	// given
	cfg := testConfig()
	cfg.ResidueMemberReports = true

	// when
	_, err := NewCoordinateIndexJob(&fakeQueue{}, &fakeFiles{}, cfg, nil)

	// then
	require.Error(t, err)
	assert.Contains(t, err.Error(), "residue_member_reports needs residue_rows")
}

func Test_should_record_the_members_and_the_report_in_the_run_when_saving_an_ensembles_rows(t *testing.T) {
	// given: the rows of a two-member Ensemble, with its member report.
	read, err := cif.ReadCoordinateIndex(context.Background(), strings.NewReader(twoMemberEnsemble), cif.FormatMMCIF, cif.WithMemberReport())
	require.NoError(t, err)
	reportID := uuid.New()
	stored := StoredResidueRows{
		Rows: read.ResidueRows(), Key: cif.ResidueKeyLabel,
		Report: &MemberReport{File: models.Artifact{ID: reportID, Name: memberReportFilename}, Rows: 5},
	}

	// when
	write, err := residueValueSetWrite(stored)

	// then: the run says what the rows pool, and describes the report written with them.
	require.NoError(t, err)
	assert.Equal(t, 2, write.Parameters["members"])
	assert.Equal(t, "pooled over 2 members, no member weights; occupancy-weighted over their atoms", write.Parameters["pooling"])
	report, ok := write.Parameters["member_report"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, reportID.String(), report["artifact_id"])
	assert.Equal(t, 5, report["rows"])
	assert.Equal(t, memberReportColumns, report["columns"])
	require.NotNil(t, write.Report)
	assert.Equal(t, reportID, write.Report.File.ID)
}
