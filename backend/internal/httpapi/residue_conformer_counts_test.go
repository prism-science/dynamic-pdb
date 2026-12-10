package httpapi

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	domainmodels "dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
)

// archiveCopyReadSet is the coordinate read of an archive copy (#236): whole-residue rows with a
// conformer count and no other value, for the residues of archiveResidueRows.
func archiveCopyReadSet() domainmodels.ResidueValueSet {
	set := coordinateReadSet()
	set.Parameters = map[string]any{
		"fields": map[string]any{
			"conformer_count": map[string]any{"rule": "occupancy at least 0.1", "rules_version": "1.1.0"},
		},
		"file_residue_key": "label",
		"rows_kept":        "archive copy",
	}
	set.Rows = []residuevalues.Row{
		{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "SER", AuthAsymID: "A", AuthSeqID: ptr(10), Key: residuevalues.KeyLabel, ConformerCount: ptr(2)},
		{LabelAsymID: "A", LabelSeqID: 2, LabelCompID: "GLY", AuthAsymID: "A", AuthSeqID: ptr(11), Key: residuevalues.KeyLabel, ConformerCount: ptr(1)},
	}
	return set
}

// ownArchiveRows are archiveResidueRows as ownResidueData returns them.
func ownArchiveRows(t *testing.T) revisionResidueData {
	t.Helper()
	own, err := ownResidueData(archiveResidueRows(), nil)
	require.NoError(t, err)
	return own
}

func conformerCounts(rows []ResidueData) []*int {
	counts := make([]*int, 0, len(rows))
	for _, row := range rows {
		counts = append(counts, row.ConformerCount)
	}
	return counts
}

func Test_should_give_the_revisions_own_rows_the_conformer_counts_read_from_its_file_when_the_file_was_read(t *testing.T) {
	// given: RCSB's rows of a Deposited model, and the read of its archive copy.
	set := archiveCopyReadSet()
	own := ownArchiveRows(t)

	// when
	data, err := withFileConformerCounts(own, set)
	require.NoError(t, err)

	// then: each row has its residue's count, and every other value as RCSB gave it.
	want := residueDataFromModels(archiveResidueRows())
	want[0].ConformerCount = ptr(2)
	want[1].ConformerCount = ptr(1)
	assert.Equal(t, want, data.rows)

	// and conformer_count names the read, with the count's rule and version, and no definitions (the
	// rule states none); the other fields keep their rcsb sources as ownResidueData built them.
	require.NotNil(t, data.sources)
	parameters := map[string]any{"rule": "occupancy at least 0.1", "rules_version": "1.1.0", "file_residue_key": "label"}
	assert.Equal(t, &ResidueValueSource{
		Source: ResidueValueSourceSourceComputed, SoftwareName: ptr("dynamic-pdb/lib/cif"), SoftwareVersion: ptr("1.1.0"),
		RunId: ptr(set.RunID), ArtifactId: ptr(set.ArtifactID), Sha256: ptr("ab12"), Parameters: &parameters,
	}, data.sources.ConformerCount)
	require.NotNil(t, own.sources)
	assert.Equal(t, own.sources.BIso, data.sources.BIso)
	assert.Equal(t, ResidueValueSourceSourceRcsb, data.sources.BIso.Source)
	assert.Equal(t, own.sources.Rscc, data.sources.Rscc)
	assert.Equal(t, ResidueValueSourceSourceRcsb, data.sources.Rscc.Source)
}

func Test_should_fail_when_the_files_read_states_definitions_it_cannot_have(t *testing.T) {
	// given: a read whose conformer_count rule names its definitions with a value that is not an
	// object; only the reader writes them, so this is a broken run, not a count to drop silently.
	set := archiveCopyReadSet()
	set.Parameters["fields"] = map[string]any{
		"conformer_count": map[string]any{"rule": "occupancy at least 0.1", "definitions": "weighted_mean"},
	}

	// when
	_, err := withFileConformerCounts(ownArchiveRows(t), set)

	// then
	require.ErrorContains(t, err, "the conformer_count source of the coordinate read")
}

func Test_should_give_a_row_no_count_when_the_file_has_another_residue_type_there(t *testing.T) {
	// given: the file has an ALA where the revision's rows have a SER.
	set := archiveCopyReadSet()
	set.Rows[0].LabelCompID = "ALA"

	// when
	data, err := withFileConformerCounts(ownArchiveRows(t), set)
	require.NoError(t, err)

	// then
	assert.Equal(t, []*int{nil, ptr(1)}, conformerCounts(data.rows))
}

func Test_should_give_a_row_no_count_when_the_file_numbers_the_residue_otherwise_in_author_numbering(t *testing.T) {
	cases := map[string]func(row *residuevalues.Row){
		"another chain":          func(row *residuevalues.Row) { row.AuthAsymID = "B" },
		"another number":         func(row *residuevalues.Row) { row.AuthSeqID = ptr(99) },
		"another insertion code": func(row *residuevalues.Row) { row.InsCode = "A" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			set := archiveCopyReadSet()
			change(&set.Rows[0])

			// when
			data, err := withFileConformerCounts(ownArchiveRows(t), set)
			require.NoError(t, err)

			// then: null, never another residue's count.
			assert.Equal(t, []*int{nil, ptr(1)}, conformerCounts(data.rows))
		})
	}
}

func Test_should_match_on_label_numbering_when_a_row_states_no_author_numbering(t *testing.T) {
	// given: a person's rows with label numbering only, and an insertion code written as "?".
	rows := archiveResidueRows()
	rows[0].AuthAsymID, rows[0].AuthSeqID = nil, nil
	rows[1].PDBxPDBInsCode = ptr("?")
	own, err := ownResidueData(rows, nil)
	require.NoError(t, err)
	set := archiveCopyReadSet()

	// when
	data, err := withFileConformerCounts(own, set)
	require.NoError(t, err)

	// then
	assert.Equal(t, []*int{ptr(2), ptr(1)}, conformerCounts(data.rows))
}

func Test_should_give_the_count_to_the_whole_residue_row_only_when_the_revision_has_conformer_rows(t *testing.T) {
	// given: a person's rows for a split serine: the whole residue, then conformers A and B.
	whole := archiveResidueRows()[0]
	conformerA, conformerB := whole, whole
	conformerA.LabelAltID, conformerB.LabelAltID = ptr("A"), ptr("B")
	own, err := ownResidueData([]domainmodels.ResidueData{whole, conformerA, conformerB}, nil)
	require.NoError(t, err)
	set := archiveCopyReadSet()

	// when
	data, err := withFileConformerCounts(own, set)
	require.NoError(t, err)

	// then: conformer_count is a value of the whole residue, so it is never repeated.
	assert.Equal(t, []*int{ptr(2), nil, nil}, conformerCounts(data.rows))
}

func Test_should_replace_stored_counts_with_the_files_when_the_revisions_own_rows_state_counts(t *testing.T) {
	// given: a person's rows that state counts of their own, with a recorded source.
	rows := archiveResidueRows()
	rows[0].ConformerCount = ptr(5)
	rows[1].ConformerCount = ptr(3)
	recorded := domainmodels.FieldSources{
		domainmodels.ModelFieldResidueData: {Source: domainmodels.FieldSourceDepositor},
	}
	own, err := ownResidueData(rows, recorded)
	require.NoError(t, err)
	require.NotNil(t, own.sources.ConformerCount, "the depositor's counts had a source")
	set := archiveCopyReadSet()
	set.Rows = set.Rows[:1]

	// when
	data, err := withFileConformerCounts(own, set)
	require.NoError(t, err)

	// then: the file's count where it gives one, none elsewhere; one source for the field.
	assert.Equal(t, []*int{ptr(2), nil}, conformerCounts(data.rows))
	assert.Equal(t, ResidueValueSourceSourceComputed, data.sources.ConformerCount.Source)
	assert.Equal(t, ResidueValueSourceSourceDepositor, data.sources.BIso.Source, "other fields keep their source")
}

func Test_should_leave_out_stored_counts_when_the_revision_shows_none(t *testing.T) {
	// given: stored counts that must not reach the response.
	rows := archiveResidueRows()
	rows[0].ConformerCount = ptr(5)
	own, err := ownResidueData(rows, nil)
	require.NoError(t, err)

	// when: no read of the file, or one the residue search does not count (searchedConformerCountsRead).
	data := withoutConformerCounts(own)

	// then: the counts and their source are gone; the input is left as it was.
	assert.Equal(t, []*int{nil, nil}, conformerCounts(data.rows))
	assert.Nil(t, data.sources.ConformerCount)
	assert.NotNil(t, data.sources.BIso)
	assert.Equal(t, ptr(5), own.rows[0].ConformerCount)
}

func Test_should_give_counts_only_when_the_rows_come_from_the_read_the_search_counts(t *testing.T) {
	readAt := time.Date(2026, 12, 3, 1, 20, 0, 123456000, time.UTC)
	later := readAt.Add(time.Minute)
	cases := map[string]struct {
		searchedReadAt *time.Time
		want           bool
	}{
		"same read":                      {searchedReadAt: ptr(readAt.In(time.FixedZone("+04", 4*3600))), want: true},
		"rows kept from an earlier read": {searchedReadAt: &later, want: false},
		"no counts in the search":        {searchedReadAt: nil, want: false},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			set := archiveCopyReadSet()
			set.ReadAt = readAt

			// when
			same := sameReadAsSearchedCounts(set, testCase.searchedReadAt)

			// then
			assert.Equal(t, testCase.want, same)
		})
	}
}

func Test_should_keep_every_other_value_and_source_when_counts_are_left_out_of_a_files_rows(t *testing.T) {
	// given: the rows read from a file, with their counts and the counts' source.
	data, err := fileResidueData(coordinateReadSet(), nil, fileResidueFields{})
	require.NoError(t, err)
	require.NotNil(t, data.sources.ConformerCount)

	// when
	without := withoutConformerCounts(data)

	// then: every other value and source stays, and the file's rows keep their counts.
	for _, row := range without.rows {
		assert.Nil(t, row.ConformerCount)
	}
	assert.Nil(t, without.sources.ConformerCount)
	assert.NotNil(t, without.sources.BIso)
	assert.InDelta(t, 18.5, *without.rows[0].BIso, 1e-9)
	assert.NotNil(t, data.sources.ConformerCount)
	assert.Contains(t, conformerCounts(data.rows), ptr(2))
}

func Test_should_give_identity_and_counts_only_when_a_revision_without_rows_of_its_own_shows_an_archive_copys_rows(t *testing.T) {
	// given: an archive copy's set, which holds conformer counts only; a Deposited model without
	// RCSB rows has no rows of its own, so it shows its file's rows.
	set := archiveCopyReadSet()

	// when
	data, err := fileResidueData(set, nil, fileResidueFields{})

	// then: each residue has its count and no other value, and only the count has a source.
	require.NoError(t, err)
	assert.Equal(t, []*int{ptr(2), ptr(1)}, conformerCounts(data.rows))
	for _, row := range data.rows {
		assert.Nil(t, row.BIso)
		assert.Nil(t, row.Occupancy)
		assert.Nil(t, row.Rmsf)
	}
	require.NotNil(t, data.sources)
	assert.Equal(t, ResidueDataSources{ConformerCount: data.sources.ConformerCount}, *data.sources)
	assert.Equal(t, ptr("1.1.0"), data.sources.ConformerCount.SoftwareVersion)
}

func Test_should_return_no_sources_when_no_field_of_the_own_rows_has_a_value(t *testing.T) {
	// given: rows with identity only, and a stored count the file does not confirm.
	own, err := ownResidueData([]domainmodels.ResidueData{{LabelAsymID: "Z", LabelSeqID: 1, LabelCompID: "SER", ConformerCount: ptr(4)}}, nil)
	require.NoError(t, err)
	set := archiveCopyReadSet()

	// when
	data, err := withFileConformerCounts(own, set)
	require.NoError(t, err)

	// then
	assert.Nil(t, data.rows[0].ConformerCount)
	assert.Nil(t, data.sources)
}

func Test_should_not_read_the_file_when_the_revision_is_an_ensemble_or_has_no_file(t *testing.T) {
	// given: sources on; the server has no database, so reading the file's rows would panic. The
	// rows come from revisionRows: residueDataForRevision then reads the file's per-residue RSCC set
	// (withComputedRSCC), which needs the database for any revision with a file, an Ensemble's too.
	server := (&Server{}).WithResidueDataSources(true)
	ensemble := domainmodels.StructureModelTypeEnsemble
	artifactID := uuid.New()
	withoutFile := domainmodels.ModelRevision{}
	withoutFile.Metadata.ResidueData = archiveResidueRows()
	ensembleRevision := domainmodels.ModelRevision{PrimaryArtifactID: &artifactID}
	ensembleRevision.Metadata.ResidueData = archiveResidueRows()
	ensembleRevision.Metadata.ResidueData[0].ConformerCount = ptr(3)
	ensembleRevision.Metadata.ModelType = &ensemble

	for _, revision := range []domainmodels.ModelRevision{withoutFile, ensembleRevision} {
		// when
		data, err := server.revisionRows(context.Background(), revision)

		// then: the own rows, with no count.
		require.NoError(t, err)
		assert.Equal(t, []*int{nil, nil}, conformerCounts(data.rows))
		require.NotNil(t, data.sources)
		assert.Nil(t, data.sources.ConformerCount)
	}
	// and a revision without a file reads no per-residue RSCC set either.
	data, err := server.residueDataForRevision(context.Background(), withoutFile)
	require.NoError(t, err)
	assert.Equal(t, []*int{nil, nil}, conformerCounts(data.rows))
}
