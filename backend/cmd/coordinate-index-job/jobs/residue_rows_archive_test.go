package jobs

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/modelfiles"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
	"dynamic-pdb/lib/cif"
)

// archiveCopyClaim is a claim for the checksum job's copy of an RCSB file, stored at copies/<name>.
func archiveCopyClaim(name string) models.CoordinateIndexClaim {
	return models.CoordinateIndexClaim{
		ArtifactID: uuid.New(), URI: ptr("https://files.rcsb.org/download/" + name), Format: ptr("cif"),
		CopyStatus: ptr(models.CopyStatusCopied), StoredURI: ptr(bucketPrefix + "copies/" + name), Attempts: 1,
	}
}

func Test_should_store_the_conformer_counts_of_an_archive_copy_when_archive_copies_get_rows(t *testing.T) {
	// given: the checksum job's copy of an RCSB file with two split lysines.
	claim := archiveCopyClaim("1ABC.cif")
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
	cfg := testConfig()
	cfg.ResidueCounts = true
	cfg.ResidueRows = true
	cfg.ResidueRowsArchiveCopies = true
	job := newTestJob(t, queue, &fakeFiles{contents: map[string][]byte{"copies/1ABC.cif": []byte(mmcifWithAlternates)}}, cfg)

	// when
	err := job.Run(context.Background())

	// then: the save is asked for the read's rows with conformer counts only.
	require.NoError(t, err)
	rows := queue.savedRows[claim.ArtifactID]
	require.NotNil(t, rows)
	assert.True(t, rows.ConformerCountsOnly)
	assert.Contains(t, residueRowSummaries(rows), "A 1 LYS * label 2")
}

func Test_should_store_every_row_of_a_file_in_our_bucket_when_archive_copies_get_rows(t *testing.T) {
	// given
	claim := storedClaim("model.cif", ptr("mmcif"), 1)
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
	cfg := testConfig()
	cfg.ResidueCounts = true
	cfg.ResidueRows = true
	cfg.ResidueRowsArchiveCopies = true
	job := newTestJob(t, queue, &fakeFiles{contents: map[string][]byte{"model.cif": []byte(mmcifWithAlternates)}}, cfg)

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	rows := queue.savedRows[claim.ArtifactID]
	require.NotNil(t, rows)
	assert.False(t, rows.ConformerCountsOnly)
	assert.Equal(t, 4, rows.Rows.ConformerRows, "conformer rows are kept")
}

func Test_should_keep_only_counted_whole_residue_rows_and_their_counts_when_storing_an_archive_copy(t *testing.T) {
	// given: a split residue (whole-residue row and two conformer rows) and a residue without a
	// count, as a file with several model frames has; the whole-residue rows carry rmsf across the
	// file's altloc members.
	two := 2
	stored := StoredResidueRows{
		Rows: cif.ResidueRows{
			Rows: []cif.ResidueRow{
				{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "LYS", AuthAsymID: "A", AuthSeqID: ptr(10), Key: cif.ResidueKeyLabel,
					BIso: ptr(12.5), Occupancy: ptr(1.0), ConformerCount: &two, RMSF: ptr(0.8)},
				{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "LYS", AltID: "A", Key: cif.ResidueKeyLabel, BIso: ptr(11.0), Occupancy: ptr(0.6)},
				{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "LYS", AltID: "B", Key: cif.ResidueKeyLabel, BIso: ptr(14.0), Occupancy: ptr(0.4)},
				{LabelAsymID: "A", LabelSeqID: 2, LabelCompID: "GLY", Key: cif.ResidueKeyLabel, BIso: ptr(9.0), RMSF: ptr(0.3)},
			},
			Residues: 2, ConformerRows: 2, Unnumbered: 1, ConformerRowsWritten: true, Members: 1,
			RMSFMembers: &cif.Members{Count: 2, Source: cif.MembersFromAltlocLetters, Letters: []string{"A", "B"}},
		},
		Key:                 cif.ResidueKeyLabel,
		ConformerCountsOnly: true,
	}

	// when
	write, err := residueValueSetWrite(stored)

	// then: one row, with its identity and count only (no rmsf), under a run that names the count's
	// rule only. The set pools nothing, so the run records no members or pooling (the kept rows are
	// built afresh: their ConformerRowsWritten is false and their Members 0).
	require.NoError(t, err)
	assert.Equal(t, []residuevalues.Row{{
		LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "LYS", AuthAsymID: "A", AuthSeqID: ptr(10),
		Key: residuevalues.KeyLabel, ConformerCount: &two,
	}}, write.Rows)
	assert.Equal(t, 1, write.Residues)
	assert.Equal(t, 0, write.ConformerRows)
	assert.Equal(t, 1, write.UnnumberedResidues)
	assert.Equal(t, cif.ResidueRowsVersion, write.RulesVersion)
	assert.Equal(t, map[string]any{"conformer_count": cif.ResidueRowMethods()["conformer_count"]}, write.Parameters["fields"])
	assert.NotContains(t, write.Parameters, "conformer_rows")
	assert.Equal(t, archiveCopyRowsNote, write.Parameters["rows_kept"])
	assert.Equal(t, "label", write.Parameters["file_residue_key"])
	assert.NotContains(t, write.Parameters, "members")
	assert.NotContains(t, write.Parameters, "pooling")
	assert.NotContains(t, write.Parameters, "member_report")
	assert.Nil(t, write.Report)
}

func Test_should_refuse_a_member_report_when_the_set_holds_an_archive_copys_conformer_counts(t *testing.T) {
	// given: a counts-only set handed a report, which readClaim never writes for an archive copy.
	stored := StoredResidueRows{
		Rows:                cif.ResidueRows{Rows: []cif.ResidueRow{}},
		Key:                 cif.ResidueKeyLabel,
		ConformerCountsOnly: true,
		Report:              &MemberReport{Rows: 1},
	}

	// when
	_, err := residueValueSetWrite(stored)

	// then
	require.ErrorContains(t, err, "an archive copy's conformer counts get no member report")
}

func Test_should_write_no_member_report_for_an_archive_copy_when_member_reports_are_on(t *testing.T) {
	// given: the checksum job's copy of a two-member Ensemble's file. ModelOfFile fails here, so a
	// read that tried to write a report would fail.
	claim := archiveCopyClaim("2ENS.cif")
	queue := &fakeQueue{
		claims:       []models.CoordinateIndexClaim{claim},
		fileModelErr: errors.New("an archive copy has no uploaded model"),
	}
	files := &fakeFiles{contents: map[string][]byte{"copies/2ENS.cif": []byte(twoMemberEnsemble)}}
	cfg := memberReportConfig()
	cfg.ResidueRowsArchiveCopies = true
	job := newTestJob(t, queue, files, cfg)

	// when
	err := job.Run(context.Background())

	// then: the counts-only set is saved without a report, and nothing is uploaded.
	require.NoError(t, err)
	assert.Empty(t, queue.failures)
	stored := queue.savedRows[claim.ArtifactID]
	require.NotNil(t, stored)
	assert.True(t, stored.ConformerCountsOnly)
	assert.Nil(t, stored.Report)
	assert.Empty(t, files.written)
	write, err := residueValueSetWrite(*stored)
	require.NoError(t, err)
	assert.NotContains(t, write.Parameters, "members")
	assert.NotContains(t, write.Parameters, "pooling")
	assert.NotContains(t, write.Parameters, "member_report")
}

func Test_should_store_an_empty_set_when_an_archive_copy_has_several_model_frames(t *testing.T) {
	// given: an NMR-style archive copy; the schema gives it no conformer counts.
	claim := archiveCopyClaim("2XYZ.cif")
	ensemble := "data_TEST\nloop_\n_atom_site.group_PDB\n_atom_site.type_symbol\n_atom_site.label_atom_id\n" +
		"_atom_site.label_alt_id\n_atom_site.label_comp_id\n_atom_site.label_asym_id\n_atom_site.label_seq_id\n" +
		"_atom_site.occupancy\n_atom_site.auth_seq_id\n_atom_site.auth_asym_id\n_atom_site.pdbx_PDB_model_num\n" +
		"ATOM C CB . LYS A 1 1.00 1 A 1\nATOM C CB . LYS A 1 1.00 1 A 2\n#\n"
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
	cfg := testConfig()
	cfg.ResidueCounts = true
	cfg.ResidueRows = true
	cfg.ResidueRowsArchiveCopies = true
	job := newTestJob(t, queue, &fakeFiles{contents: map[string][]byte{"copies/2XYZ.cif": []byte(ensemble)}}, cfg)

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	stored := queue.savedRows[claim.ArtifactID]
	require.NotNil(t, stored, "a set is stored, so the fill does not read the file again")
	write, err := residueValueSetWrite(*stored)
	require.NoError(t, err)
	assert.Empty(t, write.Rows)
	assert.Equal(t, 0, write.Residues)
}

func Test_should_refuse_rows_for_archive_copies_when_residue_rows_are_off(t *testing.T) {
	// given
	cfg := testConfig()
	cfg.ResidueRowsArchiveCopies = true

	// when
	_, err := NewCoordinateIndexJob(&fakeQueue{}, &fakeFiles{}, cfg, nil)

	// then
	require.ErrorContains(t, err, "residue_rows_archive_copies needs residue_rows")
}

func Test_should_refuse_residue_rows_when_residue_counts_are_off(t *testing.T) {
	// given: rows on, counts off; a read would store newer rows beside older counts.
	cfg := testConfig()
	cfg.ResidueRows = true

	// when
	_, err := NewCoordinateIndexJob(&fakeQueue{}, &fakeFiles{}, cfg, nil)

	// then
	require.ErrorContains(t, err, "residue_rows needs residue_counts")
}

func Test_should_ask_the_residue_rows_fill_for_archive_copies_only_when_they_get_rows(t *testing.T) {
	for _, archiveCopies := range []bool{false, true} {
		// given
		queue := &fakeQueue{rowPages: []models.RequeuedSetsPage{{Scanned: 1, Requeued: 0, LastArtifactID: uuid.New()}}}
		cfg := testConfig()
		cfg.ResidueCounts = true
		cfg.ResidueRows = true
		cfg.ResidueRowsFill = true
		cfg.ResidueRowsArchiveCopies = archiveCopies
		job := newTestJob(t, queue, &fakeFiles{}, cfg)

		// when
		err := job.Run(context.Background())

		// then
		require.NoError(t, err)
		assert.Equal(t, []bool{archiveCopies}, queue.rowArchiveCopies)
	}
}

func Test_should_choose_the_rows_a_read_stores_by_the_place_the_file_was_read_from_when_rows_are_on_or_off(t *testing.T) {
	cases := []struct {
		name                string
		rows, archiveCopies bool
		from                modelfiles.ReadFrom
		want                residueRowsScope
	}{
		{name: "rows off", rows: false, from: modelfiles.ReadFromOwnFile, want: residueRowsNone},
		{name: "our bucket", rows: true, from: modelfiles.ReadFromOwnFile, want: residueRowsAll},
		{name: "archive copy, switch off", rows: true, from: modelfiles.ReadFromChecksumCopy, want: residueRowsNone},
		{name: "archive copy, switch on", rows: true, archiveCopies: true, from: modelfiles.ReadFromChecksumCopy, want: residueRowsConformerCounts},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			// given
			cfg := testConfig()
			cfg.ResidueCounts = true
			cfg.ResidueRows = testCase.rows
			cfg.ResidueRowsArchiveCopies = testCase.archiveCopies
			job := newTestJob(t, &fakeQueue{}, &fakeFiles{}, cfg)

			// when
			scope, err := job.residueRowsScopeOf(testCase.from)

			// then
			require.NoError(t, err)
			assert.Equal(t, testCase.want, scope)
		})
	}
}

func Test_should_refuse_the_rows_when_the_place_a_file_was_read_from_is_unknown(t *testing.T) {
	// given
	cfg := testConfig()
	cfg.ResidueCounts = true
	cfg.ResidueRows = true
	job := newTestJob(t, &fakeQueue{}, &fakeFiles{}, cfg)

	// when
	_, err := job.residueRowsScopeOf("somewhere_else")

	// then
	require.ErrorContains(t, err, "unknown place")
}
