package httpapi

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	domainmodels "dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
)

// rsccRunParameters are a model RSCC run's parameters, as the job records them.
func rsccRunParameters() map[string]any {
	return map[string]any{
		"metric": "CC_mask",
		"per_residue": map[string]any{
			"method": "rscc", "map": "2mFo-DFc", "model_density": "Fc", "residue": "all atoms",
			"mask":       map[string]any{"rule": "EDS radius", "radius_angstrom": 1.2},
			"pooling":    map[string]any{"members": float64(1), "rule": "one model"},
			"per_member": nil, "residues": float64(3), "matched_to": "the whole-residue rows of the file's coordinate read",
		},
		"data":       map[string]any{"labels": "FOBS,SIGFOBS", "kind": "amplitudes"},
		"resolution": map[string]any{"d_min": 1.8, "d_max": 40.0},
		"script":     map[string]any{"name": "model_rscc.py", "version": "3"},
		"mask":       map[string]any{"rule": "whole-model mask"},
	}
}

// rsccSet is the per-residue rscc of coordinateReadSet's file: A 1 SER and A 11A GLY (its
// insertion code), and two residues numbered alike (C 7 TRP), which no author key can tell apart.
func rsccSet() domainmodels.ResidueValueSet {
	return domainmodels.ResidueValueSet{
		ArtifactID:      uuid.MustParse("498d3929-0000-4000-8000-000000000001"),
		Producer:        residuevalues.ProducerRSCC,
		RunID:           uuid.MustParse("5c2a0000-0000-4000-8000-000000000003"),
		RulesVersion:    "3",
		SoftwareName:    ptr("cctbx"),
		SoftwareVersion: ptr("2026.10"),
		ArtifactSHA256:  ptr("ab12"),
		Parameters:      rsccRunParameters(),
		Rows: []residuevalues.Row{
			{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "SER", AuthAsymID: "A", AuthSeqID: ptr(10), Key: residuevalues.KeyMapped, RSCC: ptr(0.81)},
			{LabelAsymID: "A", LabelSeqID: 2, LabelCompID: "GLY", AuthAsymID: "A", AuthSeqID: ptr(11), InsCode: "A",
				Key: residuevalues.KeyMapped, RSCC: ptr(0.72)},
			{LabelAsymID: "C", LabelSeqID: 1, LabelCompID: "TRP", AuthAsymID: "C", AuthSeqID: ptr(7), Key: residuevalues.KeyMapped, RSCC: ptr(0.6)},
			{LabelAsymID: "C", LabelSeqID: 2, LabelCompID: "TRP", AuthAsymID: "C", AuthSeqID: ptr(7), Key: residuevalues.KeyMapped, RSCC: ptr(0.5)},
		},
	}
}

func computedRSCCSource() *ResidueValueSource {
	set := rsccSet()
	parameters := map[string]any{
		"method": "rscc", "map": "2mFo-DFc", "model_density": "Fc", "residue": "all atoms",
		"mask":       map[string]any{"rule": "EDS radius", "radius_angstrom": 1.2},
		"pooling":    map[string]any{"members": float64(1), "rule": "one model"},
		"per_member": nil, "residues": float64(3), "matched_to": "the whole-residue rows of the file's coordinate read",
		"data":       map[string]any{"labels": "FOBS,SIGFOBS", "kind": "amplitudes"},
		"resolution": map[string]any{"d_min": 1.8, "d_max": 40.0},
		"script":     map[string]any{"name": "model_rscc.py", "version": "3"},
	}
	return &ResidueValueSource{
		Source: ResidueValueSourceSourceComputed, SoftwareName: ptr("cctbx"), SoftwareVersion: ptr("2026.10"),
		RunId: ptr(set.RunID), ArtifactId: ptr(set.ArtifactID), Sha256: ptr("ab12"), Parameters: &parameters,
	}
}

func Test_should_give_the_files_whole_residue_rows_their_computed_rscc_and_its_run_when_the_file_has_a_per_residue_set(t *testing.T) {
	// given: the file's rows, and its per-residue set
	data, err := fileResidueData(coordinateReadSet(), nil, fileResidueFields{})
	require.NoError(t, err)
	set := rsccSet()

	// when
	withRSCC, err := withComputedRSCC(data, &set)

	// then: whole-residue rows get the value of their author residue; conformer rows and residues
	// without a value get none; the source is the run, with what the value depends on.
	require.NoError(t, err)
	rscc := make([]*float64, 0, len(withRSCC.rows))
	for _, row := range withRSCC.rows {
		rscc = append(rscc, row.Rscc)
	}
	assert.Equal(t, []*float64{ptr(0.81), nil, nil, ptr(0.72), nil}, rscc)
	require.NotNil(t, withRSCC.sources)
	assert.Equal(t, computedRSCCSource(), withRSCC.sources.Rscc)
	assert.Equal(t, data.sources.BIso, withRSCC.sources.BIso, "other fields keep their sources")
}

func Test_should_give_an_ensembles_computed_rscc_its_own_runs_pooling_never_what_the_rows_b_iso_pools(t *testing.T) {
	// given: an Ensemble's read, whose rows' b_iso pools the members by their atoms, and its
	// per-residue set, whose run pools the members' atoms against one Fc map of all of them
	read := coordinateReadSet()
	read.Parameters["members"] = 2
	read.Parameters["pooling"] = "pooled over 2 members, no member weights; occupancy-weighted over their atoms"
	data, err := fileResidueData(read, nil, fileResidueFields{ensemble: true})
	require.NoError(t, err)
	set := rsccSet()
	rsccPooling := map[string]any{
		"members": float64(2), "rule": "the residue's atoms of every member, against the Fc map of every member's atoms",
	}
	set.Parameters["per_residue"].(map[string]any)["pooling"] = rsccPooling

	// when
	withRSCC, err := withComputedRSCC(data, &set)

	// then: rscc's source states its own run's pooling and nothing of the read's; b_iso keeps the read's
	require.NoError(t, err)
	rscc := *withRSCC.sources.Rscc.Parameters
	assert.Equal(t, rsccPooling, rscc["pooling"])
	assert.NotContains(t, rscc, "members", "the members are in rscc's pooling, not taken from the read")
	assert.Equal(t, "pooled over 2 members, no member weights; occupancy-weighted over their atoms",
		(*withRSCC.sources.BIso.Parameters)["pooling"])
}

func Test_should_return_the_computed_rscc_and_never_rcsbs_when_a_revision_with_archive_rows_has_a_per_residue_set(t *testing.T) {
	// given: archive rows with RCSB's rscc on A 1 SER only; the set has A 1 SER
	data, err := ownResidueData(archiveResidueRows(), nil)
	require.NoError(t, err)
	set := rsccSet()
	set.Rows = set.Rows[:1]

	// when
	withRSCC, err := withComputedRSCC(data, &set)

	// then: A 1 SER gets the computed value, and A 2 GLY none, not RCSB's
	require.NoError(t, err)
	assert.Equal(t, ptr(0.81), withRSCC.rows[0].Rscc)
	assert.Nil(t, withRSCC.rows[1].Rscc)
	assert.Equal(t, computedRSCCSource(), withRSCC.sources.Rscc)
	assert.Equal(t, ptr("UniProt alignment"), withRSCC.sources.UniprotPosition.Feature)
}

func Test_should_keep_the_rows_rscc_when_a_person_sent_it_or_the_file_has_no_computed_value(t *testing.T) {
	// given
	set := rsccSet()
	empty := rsccSet()
	empty.Rows = []residuevalues.Row{}
	depositor := domainmodels.FieldSources{domainmodels.ModelFieldResidueData: {Source: domainmodels.FieldSourceDepositor}}
	cases := map[string]struct {
		sources domainmodels.FieldSources
		set     *domainmodels.ResidueValueSet
	}{
		"a person's rows":              {sources: depositor, set: &set},
		"no per-residue set":           {},
		"a set without a single value": {set: &empty},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			data, err := ownResidueData(archiveResidueRows(), test.sources)
			require.NoError(t, err)

			// when
			withRSCC, err := withComputedRSCC(data, test.set)

			// then
			require.NoError(t, err)
			assert.Equal(t, data, withRSCC)
		})
	}
}

func Test_should_keep_rcsbs_rscc_when_no_row_matches_the_per_residue_set(t *testing.T) {
	// given: rows of another chain than the set's
	rows := []domainmodels.ResidueData{{LabelAsymID: "Z", LabelSeqID: 1, LabelCompID: "ALA", AuthAsymID: ptr("Z"), AuthSeqID: ptr(1), RSCC: ptr(0.9)}}
	data, err := ownResidueData(rows, nil)
	require.NoError(t, err)
	set := rsccSet()

	// when
	withRSCC, err := withComputedRSCC(data, &set)

	// then: the rows keep RCSB's value and source; nothing is mixed
	require.NoError(t, err)
	assert.Equal(t, data, withRSCC)
	assert.Equal(t, ResidueValueSourceSourceRcsb, withRSCC.sources.Rscc.Source)
}

func Test_should_fail_when_the_runs_parameters_say_nothing_of_the_per_residue_values(t *testing.T) {
	// given
	data, err := fileResidueData(coordinateReadSet(), nil, fileResidueFields{})
	require.NoError(t, err)
	set := rsccSet()
	delete(set.Parameters, "per_residue")

	// when
	_, err = withComputedRSCC(data, &set)

	// then
	require.ErrorContains(t, err, "per_residue")
}
