package jobs

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
	"dynamic-pdb/lib/cif"
)

// residueRowSummaries writes each stored row as "asym seq comp alt key count".
func residueRowSummaries(rows *StoredResidueRows) []string {
	summaries := make([]string, 0, len(rows.Rows.Rows))
	for _, row := range rows.Rows.Rows {
		alt, count := row.AltID, "-"
		if alt == "" {
			alt = "*"
		}
		if row.ConformerCount != nil {
			count = fmt.Sprint(*row.ConformerCount)
		}
		summaries = append(summaries, fmt.Sprintf("%s %d %s %s %s %s", row.LabelAsymID, row.LabelSeqID, row.LabelCompID, alt, row.Key, count))
	}
	return summaries
}

func Test_should_store_no_residue_rows_when_residue_rows_are_off(t *testing.T) {
	// given
	claim := storedClaim("model.cif", ptr("mmcif"), 1)
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
	job := newTestJob(t, queue, &fakeFiles{contents: map[string][]byte{"model.cif": []byte(mmcifWithAlternates)}}, testConfig())

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Contains(t, queue.saved, claim.ArtifactID)
	assert.Nil(t, queue.savedRows[claim.ArtifactID])
}

func Test_should_store_the_residue_rows_with_the_chains_when_residue_rows_are_on(t *testing.T) {
	// given
	claim := storedClaim("model.cif", ptr("mmcif"), 1)
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
	cfg := testConfig()
	cfg.ResidueCounts = true
	cfg.ResidueRows = true
	job := newTestJob(t, queue, &fakeFiles{contents: map[string][]byte{"model.cif": []byte(mmcifWithAlternates)}}, cfg)

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	rows := queue.savedRows[claim.ArtifactID]
	require.NotNil(t, rows)
	assert.Equal(t, []string{
		"A 1 LYS * label 2", "A 1 LYS A label -", "A 1 LYS B label -",
		"A 2 LYS * label 1", "A 2 LYS A label -", "A 2 LYS B label -",
	}, residueRowSummaries(rows))
	assert.Equal(t, cif.ResidueKeyLabel, rows.Key)
	assert.Nil(t, rows.Mapping)
}

func Test_should_store_no_residue_rows_when_the_file_is_read_from_an_archive_copy(t *testing.T) {
	// given: the checksum job's copy of an RCSB file; its models have RCSB's rows.
	claim := models.CoordinateIndexClaim{
		ArtifactID: uuid.New(), URI: ptr("https://files.rcsb.org/download/1ABC.cif"), Format: ptr("cif"),
		CopyStatus: ptr(models.CopyStatusCopied), StoredURI: ptr(bucketPrefix + "copies/1ABC.cif"), Attempts: 1,
	}
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
	cfg := testConfig()
	cfg.ResidueCounts = true
	cfg.ResidueRows = true
	job := newTestJob(t, queue, &fakeFiles{contents: map[string][]byte{"copies/1ABC.cif": []byte(mmcifWithAlternates)}}, cfg)

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Contains(t, queue.saved, claim.ArtifactID)
	assert.Nil(t, queue.savedRows[claim.ArtifactID])
}

func Test_should_map_an_ensemble_for_its_residue_rows_when_counts_would_not_need_it(t *testing.T) {
	// given: a PDB-format ensemble with two frames; counts are on, but an ensemble gets none, so only
	// the rows need the mapping.
	claim := storedClaim("ensemble.pdb", ptr("pdb"), 1)
	deposited := depositedFile("deposited.cif")
	queue := &fakeQueue{
		claims:    []models.CoordinateIndexClaim{claim},
		deposited: map[uuid.UUID]*models.DepositedFile{claim.ArtifactID: deposited},
	}
	ensemble := "MODEL        1\n" + pdbWithAlternates[:len(pdbWithAlternates)-len("END\n")] + "ENDMDL\nMODEL        2\n" +
		"ATOM      1  CB  LYS A  10       1.000   2.000   3.000  1.00 30.00           C\n" +
		"ATOM      2  CB  ARG A  11       1.000   2.000   3.000  1.00 30.00           C\n" + "ENDMDL\nEND\n"
	files := &fakeFiles{contents: map[string][]byte{"ensemble.pdb": []byte(ensemble), "deposited.cif": []byte(depositedWithScheme)}}
	cfg := testConfig()
	cfg.ResidueCounts = true
	cfg.ResidueRows = true
	job := newTestJob(t, queue, files, cfg)

	// when
	err := job.Run(context.Background())

	// then: whole-residue rows only, in label numbering, with no conformer_count (an ensemble's
	// rows have none); the counts stay an ensemble's.
	require.NoError(t, err)
	rows := queue.savedRows[claim.ArtifactID]
	require.NotNil(t, rows)
	assert.Equal(t, []string{"A 1 LYS * mapped -", "A 2 ARG * mapped -"}, residueRowSummaries(rows))
	assert.Equal(t, &models.FileResidueMapping{Outcome: models.ResidueMappingMapped, CheckedAt: testNow}, rows.Mapping)
	assert.Equal(t, &deposited.ArtifactID, rows.MappingFile)
	assert.Equal(t, cif.ResidueKeyMapped, rows.Key)
	assert.Equal(t, models.ConformerScopeEnsembleModelFrames, queue.saved[claim.ArtifactID].index.Conformers.Scope)
	assert.Equal(t, []uuid.UUID{claim.ArtifactID}, queue.depositedAsked)
}

func Test_should_warn_and_store_no_rows_when_no_mapping_numbers_the_residues(t *testing.T) {
	// given: a PDB-format file whose entry has no deposited mmCIF.
	claim := storedClaim("model.pdb", ptr("pdb"), 1)
	queue := &fakeQueue{claims: []models.CoordinateIndexClaim{claim}}
	cfg := testConfig()
	cfg.ResidueCounts = true
	cfg.ResidueRows = true
	job := newTestJob(t, queue, &fakeFiles{contents: map[string][]byte{"model.pdb": []byte(pdbWithAlternates)}}, cfg)

	// when
	err := job.Run(context.Background())

	// then: a set with no rows, so the fill does not queue the file again; the read says why.
	require.NoError(t, err)
	rows := queue.savedRows[claim.ArtifactID]
	require.NotNil(t, rows)
	assert.Empty(t, rows.Rows.Rows)
	assert.Equal(t, 2, rows.Rows.Unnumbered)
	assert.Equal(t, models.ResidueMappingNoDepositedModel, rows.Mapping.Outcome)
	assert.Nil(t, rows.MappingFile)
	assert.Contains(t, queue.saved[claim.ArtifactID].index.Warnings, noDepositedFileWarning)
	assert.Contains(t, queue.saved[claim.ArtifactID].index.Warnings, rows.Rows.UnnumberedWarning())
}

func Test_should_queue_every_page_for_residue_rows_when_the_residue_rows_fill_is_on(t *testing.T) {
	// given: two full pages and a short one.
	first, second := uuid.New(), uuid.New()
	queue := &fakeQueue{rowPages: []models.RequeuedSetsPage{
		{Scanned: 2, Requeued: 2, LastArtifactID: first},
		{Scanned: 2, Requeued: 1, LastArtifactID: second},
		{Scanned: 1, Requeued: 0, LastArtifactID: uuid.New()},
	}}
	cfg := testConfig()
	cfg.ResidueCounts = true
	cfg.ResidueRows = true
	cfg.ResidueRowsFill = true
	job := newTestJob(t, queue, &fakeFiles{}, cfg)

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{uuid.Nil, first, second}, queue.rowAfter)
	assert.Equal(t, []string{cif.ResidueRowsVersion, cif.ResidueRowsVersion, cif.ResidueRowsVersion}, queue.rowVersion)
	assert.Len(t, queue.depositedFilesSince, 1, "reads with rows record mappings to retry")
	assert.Equal(t, []models.ResidueMappingRetries{{Counts: true, ResidueRows: true}}, queue.depositedFilesRetries,
		"the counts' and the rows' outcomes: rows need counts")
}

func Test_should_queue_nothing_for_residue_rows_when_fill_rows_are_pending(t *testing.T) {
	// given
	queue := &fakeQueue{pendingFill: true, rowPages: []models.RequeuedSetsPage{{Scanned: 1, Requeued: 1}}}
	cfg := testConfig()
	cfg.ResidueCounts = true
	cfg.ResidueRows = true
	cfg.ResidueRowsFill = true
	job := newTestJob(t, queue, &fakeFiles{}, cfg)

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Empty(t, queue.rowAfter)
}

func Test_should_refuse_the_residue_rows_fill_when_residue_rows_are_off(t *testing.T) {
	// given
	cfg := testConfig()
	cfg.ResidueRowsFill = true

	// when
	_, err := NewCoordinateIndexJob(&fakeQueue{}, &fakeFiles{}, cfg, nil)

	// then
	require.ErrorContains(t, err, "residue_rows_fill needs residue_rows")
}

func Test_should_store_the_rows_under_a_run_naming_the_parser_and_the_rules_when_saving_a_read(t *testing.T) {
	// given
	count := 2
	depositedID := uuid.New()
	stored := StoredResidueRows{
		Rows: cif.ResidueRows{
			Rows: []cif.ResidueRow{{
				LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "LYS", AuthAsymID: "A", AuthSeqID: ptr(10),
				Key: cif.ResidueKeyMapped, BIso: ptr(12.5), Occupancy: ptr(0.75), ConformerCount: &count,
			}},
			Residues: 1, Unnumbered: 3, ConformerRowsWritten: true,
		},
		Mapping:     &models.FileResidueMapping{Outcome: models.ResidueMappingMapped, CheckedAt: testNow},
		MappingFile: &depositedID,
		Key:         cif.ResidueKeyMixed,
	}

	// when
	write, err := residueValueSetWrite(stored)

	// then
	require.NoError(t, err)
	assert.Equal(t, residuevalues.ProducerCoordinateRead, write.Producer)
	assert.Equal(t, cif.ResidueRowsVersion, write.RulesVersion)
	assert.Equal(t, cif.ParserName, write.SoftwareName)
	assert.Equal(t, cif.ResidueRowsVersion, write.SoftwareVersion)
	assert.Equal(t, 1, write.Residues)
	assert.Equal(t, 3, write.UnnumberedResidues)
	assert.Equal(t, []residuevalues.Row{{
		LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "LYS", AuthAsymID: "A", AuthSeqID: ptr(10),
		Key: residuevalues.KeyMapped, BIso: ptr(12.5), Occupancy: ptr(0.75), ConformerCount: &count,
	}}, write.Rows)
	assert.Equal(t, "mixed", write.Parameters["file_residue_key"])
	assert.Equal(t, "mapped", write.Parameters["residue_mapping"])
	assert.Equal(t, depositedID.String(), write.Parameters["residue_mapping_file"])
	assert.Equal(t, 3, write.Parameters["unnumbered_residues"])
	assert.Equal(t, cif.ResidueRowMethods(), write.Parameters["fields"])
}

func Test_should_store_the_rmsf_with_its_members_when_the_file_is_an_ensemble(t *testing.T) {
	// given: the whole-residue row of a file of 67 model frames, with its RMSF.
	members := cif.Members{Count: 67, Source: cif.MembersFromModelFrames}
	stored := StoredResidueRows{
		Rows: cif.ResidueRows{
			Rows: []cif.ResidueRow{{
				LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "LYS", Key: cif.ResidueKeyMapped,
				BIso: ptr(12.5), Occupancy: ptr(1.0), RMSF: ptr(0.4826),
			}},
			Residues: 1, RMSFMembers: &members,
		},
		Key: cif.ResidueKeyMapped,
	}

	// when
	write, err := residueValueSetWrite(stored)

	// then: the row keeps its rmsf; the run records the rule with the members, which the API returns
	// as the parameters of the rmsf source.
	require.NoError(t, err)
	require.Len(t, write.Rows, 1)
	assert.Equal(t, ptr(0.4826), write.Rows[0].RMSF)
	fields, ok := write.Parameters["fields"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, cif.ResidueRMSFMethod(members), fields["rmsf"])
	for name, rule := range cif.ResidueRowMethods() {
		assert.Equal(t, rule, fields[name], name)
	}
}

func Test_should_record_no_rmsf_rule_when_the_rows_have_no_rmsf(t *testing.T) {
	// given: the rows of a file that is not an ensemble, so no row has an rmsf.
	rows := StoredResidueRows{Rows: cif.ResidueRows{Rows: []cif.ResidueRow{{
		LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "LYS", Key: cif.ResidueKeyLabel, BIso: ptr(12.5),
	}}, Residues: 1}}

	// when
	write, err := residueValueSetWrite(rows)

	// then
	require.NoError(t, err)
	assert.NotContains(t, write.Parameters["fields"], "rmsf")
	assert.Nil(t, write.Rows[0].RMSF)
}

func Test_should_refuse_a_row_when_it_has_no_label_numbering(t *testing.T) {
	// given: the file keys that never reach a row, and one no file has.
	keys := []cif.ResidueKey{cif.ResidueKeyAuthor, cif.ResidueKeyMixed, "sequence"}

	// when
	errs := map[cif.ResidueKey]error{}
	for _, key := range keys {
		_, errs[key] = residueRowKey(key)
	}

	// then
	for _, key := range keys {
		assert.Error(t, errs[key], key)
	}
}
