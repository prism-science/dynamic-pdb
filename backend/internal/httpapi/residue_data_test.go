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

// archiveResidueRows are two residue rows as the archive sync stores them on a Deposited revision.
func archiveResidueRows() []domainmodels.ResidueData {
	return []domainmodels.ResidueData{
		{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "SER", AuthAsymID: ptr("A"), AuthSeqID: ptr(10),
			UniProtPosition: ptr("P12345:20"), RSCC: ptr(0.91), BIso: ptr(21.5), Occupancy: ptr(1.0)},
		{LabelAsymID: "A", LabelSeqID: 2, LabelCompID: "GLY", AuthAsymID: ptr("A"), AuthSeqID: ptr(11),
			UniProtPosition: ptr("P12345:21"), BIso: ptr(25.0)},
	}
}

// coordinateReadSet is a coordinate read of a file with one split residue (A 1 SER, conformers A
// and B), one whole residue with an insertion code (A 2 GLY, author 11A) and one residue of
// another chain modelled at half occupancy; the two residues without letters carry their mean
// occupancy on their whole-residue rows.
func coordinateReadSet() domainmodels.ResidueValueSet {
	return domainmodels.ResidueValueSet{
		ArtifactID:      uuid.MustParse("498d3929-0000-4000-8000-000000000001"),
		Producer:        residuevalues.ProducerCoordinateRead,
		RunID:           uuid.MustParse("7f1c0000-0000-4000-8000-000000000002"),
		RulesVersion:    "1.0.0",
		SoftwareName:    ptr("dynamic-pdb/lib/cif"),
		SoftwareVersion: ptr("1.0.0"),
		ArtifactSHA256:  ptr("ab12"),
		Parameters: map[string]any{
			"fields": map[string]any{
				"b_iso": map[string]any{"atoms": "heavy atoms", "whole_residue_row": "weighted mean B",
					"definitions": map[string]any{"whole_residue": "weighted_mean", "conformer": "weighted_mean"}},
				"occupancy": map[string]any{"atoms": "heavy atoms", "conformer_row": "mean occupancy",
					"definitions": map[string]any{"whole_residue": "average_occupancy", "conformer": "average_occupancy"}},
				"conformer_count": map[string]any{"rule": "occupancy at least 0.1", "rules_version": "1.1.0"},
				"rows":            map[string]any{"model_frames": "whole-residue rows only"},
			},
			"file_residue_key":     "mixed",
			"residue_mapping":      "mapped",
			"residue_mapping_file": "6f1c1b4e-0d5a-4c39-9a8e-2b7f0c3d4e5a",
			"residue_rows_version": "1.0.0",
		},
		Rows: []residuevalues.Row{
			{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "SER", AuthAsymID: "A", AuthSeqID: ptr(10), Key: residuevalues.KeyMapped,
				BIso: ptr(18.5), ConformerCount: ptr(2)},
			{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "SER", AuthAsymID: "A", AuthSeqID: ptr(10), AltID: "A",
				Key: residuevalues.KeyMapped, BIso: ptr(17.0), Occupancy: ptr(0.6)},
			{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "SER", AuthAsymID: "A", AuthSeqID: ptr(10), AltID: "B",
				Key: residuevalues.KeyMapped, BIso: ptr(20.0), Occupancy: ptr(0.4)},
			{LabelAsymID: "A", LabelSeqID: 2, LabelCompID: "GLY", AuthAsymID: "A", AuthSeqID: ptr(11), InsCode: "A",
				Key: residuevalues.KeyMapped, BIso: ptr(30.0), Occupancy: ptr(1.0), ConformerCount: ptr(1)},
			{LabelAsymID: "B", LabelSeqID: 1, LabelCompID: "ALA", AuthAsymID: "B", AuthSeqID: ptr(1),
				Key: residuevalues.KeyMapped, BIso: ptr(40.0), Occupancy: ptr(0.5), ConformerCount: ptr(1)},
		},
	}
}

func Test_should_return_only_the_revisions_own_rows_when_residue_data_sources_are_off(t *testing.T) {
	// given: sources off; the server has no database, so reading the file's rows would panic.
	server := &Server{}
	artifactID := uuid.New()
	revision := domainmodels.ModelRevision{PrimaryArtifactID: &artifactID}
	revision.Metadata.ResidueData = archiveResidueRows()

	// when
	data, err := server.residueDataForRevision(context.Background(), revision)

	// then: today's output.
	require.NoError(t, err)
	assert.Equal(t, residueDataFromModels(archiveResidueRows()), data.rows)
	assert.Nil(t, data.sources)
}

func Test_should_return_no_rows_when_a_revision_has_neither_its_own_rows_nor_a_file(t *testing.T) {
	// given: sources on; no database call is needed.
	server := (&Server{}).WithResidueDataSources(true)

	// when
	data, err := server.residueDataForRevision(context.Background(), domainmodels.ModelRevision{})

	// then
	require.NoError(t, err)
	assert.Equal(t, []ResidueData{}, data.rows)
	assert.Nil(t, data.sources)
}

func Test_should_name_rcsb_and_its_feature_for_each_field_when_archive_rows_record_no_source(t *testing.T) {
	// given: archive rows of a revision stored before sources were recorded.

	// when
	data, err := ownResidueData(archiveResidueRows(), nil)

	// then: one rcsb source per field with values; none for fields without.
	require.NoError(t, err)
	assert.Equal(t, residueDataFromModels(archiveResidueRows()), data.rows)
	require.NotNil(t, data.sources)
	assert.Equal(t, &ResidueValueSource{Source: ResidueValueSourceSourceRcsb, Feature: ptr("RSCC")}, data.sources.Rscc)
	assert.Equal(t, &ResidueValueSource{Source: ResidueValueSourceSourceRcsb, Feature: ptr("OWAB"),
		Definitions: &ResidueValueDefinitions{WholeResidue: ptr(ResidueValueDefinitionOwab)}}, data.sources.BIso)
	assert.Equal(t, &ResidueValueSource{Source: ResidueValueSourceSourceRcsb, Feature: ptr("AVERAGE_OCCUPANCY"),
		Definitions: &ResidueValueDefinitions{WholeResidue: ptr(ResidueValueDefinitionAverageOccupancy)}}, data.sources.Occupancy)
	assert.Equal(t, &ResidueValueSource{Source: ResidueValueSourceSourceRcsb, Feature: ptr("UniProt alignment")}, data.sources.UniprotPosition)
	assert.Nil(t, data.sources.ConformerCount)
	assert.Nil(t, data.sources.Rmsf)
}

func Test_should_copy_the_recorded_source_when_a_revision_has_rows_of_its_own(t *testing.T) {
	// given
	retrievedAt := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	artifactID := uuid.New()
	cases := map[string]struct {
		recorded domainmodels.FieldSource
		want     ResidueValueSource
	}{
		"archive sync": {
			recorded: domainmodels.FieldSource{Source: domainmodels.FieldSourceRCSB, Accession: ptr("7ABC"), Release: ptr("4.3"), RetrievedAt: &retrievedAt},
			want: ResidueValueSource{Source: ResidueValueSourceSourceRcsb, Accession: ptr("7ABC"), Release: ptr("4.3"), RetrievedAt: &retrievedAt,
				Feature: ptr("OWAB"), Definitions: &ResidueValueDefinitions{WholeResidue: ptr(ResidueValueDefinitionOwab)}},
		},
		"typed by a person": {
			recorded: domainmodels.FieldSource{Source: domainmodels.FieldSourceDepositor},
			want:     ResidueValueSource{Source: ResidueValueSourceSourceDepositor},
		},
		"read from an uploaded file": {
			recorded: domainmodels.FieldSource{Source: domainmodels.FieldSourceFile, ArtifactID: &artifactID, SHA256: ptr("cd34")},
			want:     ResidueValueSource{Source: ResidueValueSourceSourceFile, ArtifactId: &artifactID, Sha256: ptr("cd34")},
		},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			sources := domainmodels.FieldSources{domainmodels.ModelFieldResidueData: test.recorded}

			// when
			data, err := ownResidueData(archiveResidueRows(), sources)

			// then
			require.NoError(t, err)
			require.NotNil(t, data.sources)
			assert.Equal(t, &test.want, data.sources.BIso)
		})
	}
}

func Test_should_fail_when_the_revisions_rows_record_a_source_it_does_not_know(t *testing.T) {
	// given
	sources := domainmodels.FieldSources{domainmodels.ModelFieldResidueData: {Source: "guessed"}}

	// when
	_, err := ownResidueData(archiveResidueRows(), sources)

	// then
	require.ErrorContains(t, err, `unknown residue data source "guessed"`)
}

func Test_should_return_the_file_rows_with_their_key_and_a_computed_source_per_field_when_the_revision_has_no_rows(t *testing.T) {
	// given
	set := coordinateReadSet()

	// when
	data, err := fileResidueData(set, nil, fileResidueFields{})

	// then: every row, whole-residue rows first, with its numbering key.
	require.NoError(t, err)
	mapped := ResidueDataResidueKeyMapped
	assert.Equal(t, []ResidueData{
		{LabelAsymId: "A", LabelSeqId: 1, LabelCompId: ptr("SER"), AuthAsymId: ptr("A"), AuthSeqId: ptr(10), ResidueKey: &mapped,
			BIso: ptr(18.5), ConformerCount: ptr(2)},
		{LabelAsymId: "A", LabelSeqId: 1, LabelCompId: ptr("SER"), AuthAsymId: ptr("A"), AuthSeqId: ptr(10), LabelAltId: ptr("A"),
			ResidueKey: &mapped, BIso: ptr(17.0), Occupancy: ptr(0.6)},
		{LabelAsymId: "A", LabelSeqId: 1, LabelCompId: ptr("SER"), AuthAsymId: ptr("A"), AuthSeqId: ptr(10), LabelAltId: ptr("B"),
			ResidueKey: &mapped, BIso: ptr(20.0), Occupancy: ptr(0.4)},
		{LabelAsymId: "A", LabelSeqId: 2, LabelCompId: ptr("GLY"), AuthAsymId: ptr("A"), AuthSeqId: ptr(11), PdbxPdbInsCode: ptr("A"),
			ResidueKey: &mapped, BIso: ptr(30.0), Occupancy: ptr(1.0), ConformerCount: ptr(1)},
		{LabelAsymId: "B", LabelSeqId: 1, LabelCompId: ptr("ALA"), AuthAsymId: ptr("B"), AuthSeqId: ptr(1),
			ResidueKey: &mapped, BIso: ptr(40.0), Occupancy: ptr(0.5), ConformerCount: ptr(1)},
	}, data.rows)

	// and each field names the read that computed it, with that field's rule only and its
	// definition for each row kind.
	require.NotNil(t, data.sources)
	bIsoParameters := map[string]any{
		"atoms": "heavy atoms", "whole_residue_row": "weighted mean B", "rows": map[string]any{"model_frames": "whole-residue rows only"},
		"file_residue_key": "mixed", "residue_mapping": "mapped",
		"residue_mapping_file": "6f1c1b4e-0d5a-4c39-9a8e-2b7f0c3d4e5a",
	}
	assert.Equal(t, &ResidueValueSource{
		Source: ResidueValueSourceSourceComputed, SoftwareName: ptr("dynamic-pdb/lib/cif"), SoftwareVersion: ptr("1.0.0"),
		RunId: ptr(set.RunID), ArtifactId: ptr(set.ArtifactID), Sha256: ptr("ab12"), Parameters: &bIsoParameters,
		Definitions: &ResidueValueDefinitions{
			WholeResidue: ptr(ResidueValueDefinitionWeightedMean), Conformer: ptr(ResidueValueDefinitionWeightedMean),
		},
	}, data.sources.BIso)
	assert.Equal(t, "mean occupancy", (*data.sources.Occupancy.Parameters)["conformer_row"])
	assert.Equal(t, &ResidueValueDefinitions{
		WholeResidue: ptr(ResidueValueDefinitionAverageOccupancy), Conformer: ptr(ResidueValueDefinitionAverageOccupancy),
	}, data.sources.Occupancy.Definitions)
	assert.Nil(t, data.sources.ConformerCount.Definitions)
	assert.Equal(t, ptr("1.0.0"), data.sources.Occupancy.SoftwareVersion)
	assert.Equal(t, ptr("1.1.0"), data.sources.ConformerCount.SoftwareVersion, "the conformer rule's own version")
	assert.Equal(t, "occupancy at least 0.1", (*data.sources.ConformerCount.Parameters)["rule"])
	assert.Nil(t, data.sources.Rscc)
	assert.Nil(t, data.sources.Rmsf)
	assert.Nil(t, data.sources.UniprotPosition, "no Deposited model")
}

func Test_should_keep_a_fields_own_rows_rule_when_the_run_also_says_which_rows_a_file_gets(t *testing.T) {
	// given a run whose conformer_count rule says which rows carry the count, beside the run's rule
	// for which rows a file gets
	fieldRows := "whole-residue row only; none for an ensemble"
	runRows := map[string]any{"model_frames": "whole-residue rows only"}
	parameters := map[string]any{
		"fields": map[string]any{
			"b_iso":           map[string]any{"whole_residue_row": "mean B"},
			"conformer_count": map[string]any{"rule": "occupancy at least 0.1", "rows": fieldRows},
			"rows":            runRows,
		},
	}

	// when
	conformerCount := residueFieldParameters(parameters, "conformer_count")
	bIso := residueFieldParameters(parameters, "b_iso")

	// then conformer_count keeps its own rows rule, and a field without one gets the run's
	assert.Equal(t, map[string]any{"rule": "occupancy at least 0.1", "rows": fieldRows}, conformerCount)
	assert.Equal(t, map[string]any{"whole_residue_row": "mean B", "rows": runRows}, bIso)
}

func Test_should_keep_a_fields_own_pooling_when_the_run_says_what_its_rows_pool(t *testing.T) {
	// given a run of an ensemble's read: its rows' b_iso pools the members by their atoms, while the
	// rmsf rule pools them with equal weights and says so itself
	parameters := map[string]any{
		"fields": map[string]any{
			"b_iso": map[string]any{"whole_residue_row": "mean B"},
			"rmsf":  map[string]any{"per_atom": "rmsd", "pooling": "pooled over 5 members, equal weights"},
		},
		"members": 5,
		"pooling": "pooled over 5 members, no member weights; occupancy-weighted over their atoms",
	}

	// when
	bIso := residueFieldParameters(parameters, "b_iso")
	rmsf := residueFieldParameters(parameters, "rmsf")

	// then b_iso gets the rows' pooling, and rmsf keeps its own, with the run's members for both
	assert.Equal(t, map[string]any{
		"whole_residue_row": "mean B", "members": 5,
		"pooling": "pooled over 5 members, no member weights; occupancy-weighted over their atoms",
	}, bIso)
	assert.Equal(t, map[string]any{
		"per_atom": "rmsd", "members": 5, "pooling": "pooled over 5 members, equal weights",
	}, rmsf)
}

func Test_should_return_whole_residue_rows_only_without_occupancy_or_conformer_count_when_the_revision_is_an_ensemble(t *testing.T) {
	// given: an Ensemble's read, with what its rows pool.
	ensemble := domainmodels.StructureModelTypeEnsemble
	byType := domainmodels.ModelMetadata{ModelType: &ensemble}
	byMembers := domainmodels.ModelMetadata{MemberCount: ptr(20)}
	multiconformer := domainmodels.StructureModelTypeMulticonformer
	set := coordinateReadSet()
	set.Parameters["members"] = 2
	set.Parameters["pooling"] = "pooled over 2 members, no member weights; occupancy-weighted over their atoms"

	// when
	data, err := fileResidueData(set, nil, fileResidueFields{ensemble: isEnsembleModel(byType)})

	// then: letters of an Ensemble are not conformers, so no conformer rows and no count; no
	// occupancy either, though the read gave the residues without letters one; b_iso defined for
	// whole-residue rows only, with what it pools.
	require.NoError(t, err)
	summaries := make([]string, 0, len(data.rows))
	for _, row := range data.rows {
		assert.Nil(t, row.LabelAltId)
		assert.Nil(t, row.ConformerCount)
		assert.Nil(t, row.Occupancy)
		summaries = append(summaries, row.LabelAsymId+" "+*row.LabelCompId)
	}
	assert.Equal(t, []string{"A SER", "A GLY", "B ALA"}, summaries)
	assert.Nil(t, data.sources.ConformerCount)
	assert.Nil(t, data.sources.Occupancy)
	assert.Equal(t, &ResidueValueDefinitions{WholeResidue: ptr(ResidueValueDefinitionWeightedMean)}, data.sources.BIso.Definitions)
	assert.Equal(t, 2, (*data.sources.BIso.Parameters)["members"])
	assert.Equal(t, "pooled over 2 members, no member weights; occupancy-weighted over their atoms",
		(*data.sources.BIso.Parameters)["pooling"])
	assert.True(t, isEnsembleModel(byMembers))
	assert.False(t, isEnsembleModel(domainmodels.ModelMetadata{ModelType: &multiconformer}))
}

func Test_should_fail_when_a_run_states_a_definition_it_does_not_know(t *testing.T) {
	cases := map[string]map[string]any{
		"unknown definition": {"whole_residue": "median"},
		"unknown row kind":   {"member": "weighted_mean"},
		"not a name":         {"whole_residue": 3},
	}
	for name, definitions := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			set := coordinateReadSet()
			fields, ok := set.Parameters["fields"].(map[string]any)
			require.True(t, ok)
			fields["b_iso"] = map[string]any{"definitions": definitions}

			// when
			_, err := fileResidueData(set, nil, fileResidueFields{})

			// then
			require.ErrorContains(t, err, "definitions of b_iso")
		})
	}
}

func Test_should_take_a_uniprot_position_from_the_deposited_rows_when_they_have_the_same_author_residue(t *testing.T) {
	// given: Deposited rows for A 10 SER, A 11A GLY (insertion code written in another case of
	// spacing), a residue of another type at B 1, and two positions for one author residue.
	retrievedAt := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	set := coordinateReadSet()
	set.Rows = append(set.Rows, residuevalues.Row{LabelAsymID: "C", LabelSeqID: 1, LabelCompID: "LYS", AuthAsymID: "C",
		AuthSeqID: ptr(5), Key: residuevalues.KeyMapped, BIso: ptr(10.0)})
	deposited := &domainmodels.DepositedResidueRows{
		Rows: []domainmodels.ResidueData{
			{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "SER", AuthAsymID: ptr("A"), AuthSeqID: ptr(10), UniProtPosition: ptr("P12345:20")},
			{LabelAsymID: "A", LabelSeqID: 2, LabelCompID: "GLY ", AuthAsymID: ptr("A"), AuthSeqID: ptr(11), PDBxPDBInsCode: ptr("A"),
				UniProtPosition: ptr("P12345:21")},
			{LabelAsymID: "B", LabelSeqID: 1, LabelCompID: "GLY", AuthAsymID: ptr("B"), AuthSeqID: ptr(1), UniProtPosition: ptr("P12345:90")},
			{LabelAsymID: "C", LabelSeqID: 1, LabelCompID: "LYS", AuthAsymID: ptr("C"), AuthSeqID: ptr(5), UniProtPosition: ptr("P12345:1")},
			{LabelAsymID: "C", LabelSeqID: 1, LabelCompID: "LYS", AuthAsymID: ptr("C"), AuthSeqID: ptr(5), LabelAltID: ptr("B"),
				UniProtPosition: ptr("P12345:2")},
		},
		Source: &domainmodels.FieldSource{Source: domainmodels.FieldSourceRCSB, Accession: ptr("7ABC"), RetrievedAt: &retrievedAt},
	}

	// when
	data, err := fileResidueData(set, deposited, fileResidueFields{})

	// then: every row of a matched residue gets its position.
	require.NoError(t, err)
	positions := []*string{}
	for _, row := range data.rows {
		positions = append(positions, row.UniprotPosition)
	}
	assert.Equal(t, []*string{
		ptr("P12345:20"), ptr("P12345:20"), ptr("P12345:20"), // A 10 SER and its two conformer rows
		ptr("P12345:21"), // A 11A GLY
		nil,              // B 1 is ALA here, GLY in the Deposited model
		nil,              // C 5: two positions in the Deposited rows
	}, positions)
	assert.Equal(t, &ResidueValueSource{Source: ResidueValueSourceSourceRcsb, Accession: ptr("7ABC"), RetrievedAt: &retrievedAt,
		Feature: ptr("UniProt alignment")}, data.sources.UniprotPosition)
}

func Test_should_read_no_value_marks_as_no_insertion_code_when_residues_are_matched(t *testing.T) {
	// given
	set := coordinateReadSet()
	deposited := &domainmodels.DepositedResidueRows{Rows: []domainmodels.ResidueData{
		{LabelAsymID: "B", LabelSeqID: 1, LabelCompID: "ALA", AuthAsymID: ptr("B"), AuthSeqID: ptr(1), PDBxPDBInsCode: ptr("?"),
			UniProtPosition: ptr("Q99999:7")},
	}}

	// when
	data, err := fileResidueData(set, deposited, fileResidueFields{})

	// then: an rcsb source, as for revisions imported before sources were recorded.
	require.NoError(t, err)
	assert.Equal(t, ptr("Q99999:7"), data.rows[4].UniprotPosition)
	assert.Equal(t, &ResidueValueSource{Source: ResidueValueSourceSourceRcsb, Feature: ptr("UniProt alignment")}, data.sources.UniprotPosition)
}

func Test_should_fail_when_a_stored_row_has_a_key_it_does_not_know(t *testing.T) {
	// given
	set := coordinateReadSet()
	set.Rows[0].Key = "guessed"

	// when
	_, err := fileResidueData(set, nil, fileResidueFields{})

	// then
	require.ErrorContains(t, err, `unknown residue key "guessed"`)
}

// rmsfReadSet is coordinateReadSet with the rmsf of an ensemble file: on the whole-residue rows, with
// the rmsf rule in the run's parameters (pooling with equal weights), and what the file's rows' b_iso
// pools (by the members' atoms). One conformer row carries a value too, which no read writes, to show
// the API never returns rmsf on a conformer row.
func rmsfReadSet() domainmodels.ResidueValueSet {
	set := coordinateReadSet()
	set.Parameters["fields"].(map[string]any)["rmsf"] = map[string]any{
		"rules_version": "1.0.0", "members_from": "model_frames", "member_count": 20,
		"atom_selection": "heavy atoms", "aggregation": "mean over the residue's atoms", "superposition": "none",
		"pooling": "pooled over 20 members, equal weights",
	}
	set.Parameters["members"] = 20
	set.Parameters["pooling"] = "pooled over 20 members, no member weights; occupancy-weighted over their atoms"
	set.Rows[0].RMSF = ptr(0.48)
	set.Rows[1].RMSF = ptr(0.9)
	set.Rows[3].RMSF = ptr(0.36)
	return set
}

func Test_should_return_rmsf_on_whole_residue_rows_with_a_source_naming_its_rule_when_rmsf_is_shown(t *testing.T) {
	// given
	set := rmsfReadSet()

	// when
	data, err := fileResidueData(set, nil, fileResidueFields{ensemble: true, rmsf: true})

	// then: the stored value on each whole-residue row that has one; an Ensemble's conformer rows,
	// the one with a value among them, are left out.
	require.NoError(t, err)
	values := []*float64{}
	for _, row := range data.rows {
		assert.Nil(t, row.LabelAltId)
		values = append(values, row.Rmsf)
	}
	assert.Equal(t, []*float64{ptr(0.48), ptr(0.36), nil}, values)

	// and the source is the read, with the rmsf rule and its own version.
	require.NotNil(t, data.sources.Rmsf)
	assert.Equal(t, ResidueValueSourceSourceComputed, data.sources.Rmsf.Source)
	assert.Equal(t, ptr("1.0.0"), data.sources.Rmsf.SoftwareVersion)
	assert.Equal(t, ptr(set.RunID), data.sources.Rmsf.RunId)
	assert.Equal(t, ptr(set.ArtifactID), data.sources.Rmsf.ArtifactId)
	assert.Equal(t, map[string]any{
		"rules_version": "1.0.0", "members_from": "model_frames", "member_count": 20,
		"atom_selection": "heavy atoms", "aggregation": "mean over the residue's atoms", "superposition": "none",
		"rows": map[string]any{"model_frames": "whole-residue rows only"}, "file_residue_key": "mixed", "residue_mapping": "mapped",
		"residue_mapping_file": "6f1c1b4e-0d5a-4c39-9a8e-2b7f0c3d4e5a",
		"members":              20, "pooling": "pooled over 20 members, equal weights",
	}, *data.sources.Rmsf.Parameters)
	assert.Equal(t, "pooled over 20 members, no member weights; occupancy-weighted over their atoms",
		(*data.sources.BIso.Parameters)["pooling"], "b_iso keeps what the rows pool; rmsf its own rule's")
	assert.Nil(t, data.sources.ConformerCount, "an Ensemble has no conformer_count")
}

func Test_should_return_no_rmsf_and_no_rmsf_source_when_rmsf_is_not_shown(t *testing.T) {
	// given: a set whose rows carry rmsf.
	set := rmsfReadSet()

	// when
	data, err := fileResidueData(set, nil, fileResidueFields{})

	// then
	require.NoError(t, err)
	for _, row := range data.rows {
		assert.Nil(t, row.Rmsf)
	}
	assert.Nil(t, data.sources.Rmsf)
	assert.NotNil(t, data.sources.ConformerCount)
}

func Test_should_not_show_rmsf_when_the_revision_is_not_an_ensemble(t *testing.T) {
	// given: the server has no database, so a revision that needed the entry's method would panic.
	// An Ensemble is what isEnsembleModel says: model_type Ensemble, or member_count, which
	// validation allows on no other model type (validation.memberCount).
	server := &Server{}
	multiconformer := domainmodels.StructureModelTypeMulticonformer
	deposited := domainmodels.StructureModelTypeDeposited
	cases := map[string]domainmodels.ModelMetadata{
		"Multiconformer":               {ModelType: &multiconformer},
		"Deposited":                    {ModelType: &deposited},
		"no model type and no members": {},
	}
	for name, metadata := range cases {
		t.Run(name, func(t *testing.T) {
			revision := domainmodels.ModelRevision{Metadata: metadata}

			// when
			shown, err := server.residueRMSFShown(context.Background(), revision)

			// then
			require.NoError(t, err)
			assert.False(t, shown)
		})
	}
}
