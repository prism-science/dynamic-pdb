package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
)

// rsccResidues is the per-residue RSCC set of the model's coordinate file, made by the change's
// rscc run.
func rsccResidues(model fixtureModel) ComputedResidueSet {
	value := 0.81
	authSeq := 10
	return ComputedResidueSet{
		RunRef:     "rscc",
		ArtifactID: model.file,
		Set: db.RunResidueValueSet{
			Producer:     residuevalues.ProducerRSCC,
			RulesVersion: "3",
			Rows: []residuevalues.Row{{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "SER", AuthAsymID: "A",
				AuthSeqID: &authSeq, Key: residuevalues.KeyLabel, RSCC: &value}},
			UnmatchedResidues: 2,
			MatchedReadAt:     time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
		},
	}
}

// residuesOnly is rsccChange without its metric: a run whose only new values are per residue.
func residuesOnly(model fixtureModel) ComputedChange {
	change := rsccChange(model, nil)
	change.Metrics = nil
	change.ResidueSets = []ComputedResidueSet{rsccResidues(model)}
	return change
}

func (f *revisionFixture) storedRSCCSet(t *testing.T, file uuid.UUID) (*models.ResidueValueSet, error) {
	t.Helper()
	return f.database.ResidueValueSets.Get(context.Background(), file, residuevalues.ProducerRSCC)
}

func (f *revisionFixture) runRevisions(t *testing.T, runID uuid.UUID) int {
	t.Helper()
	var count int
	require.NoError(t, f.raw.Get(&count, `select count(*) from model_revision_runs where run_id = $1`, runID))
	return count
}

func Test_should_store_the_residue_set_under_the_run_of_the_metric_when_a_change_has_both(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeMulticonformer, nil)
	fixture.indexed(t, model)
	writer := newTestWriter(t, fixture)
	change := rsccChange(model, nil)
	change.ResidueSets = []ComputedResidueSet{rsccResidues(model)}

	// when
	outcome, err := writer.Write(context.Background(), change)

	// then: one new revision with the run and metric, and the file's set made by the same run.
	require.NoError(t, err)
	require.Equal(t, ComputedWritten, outcome.Status)
	require.Len(t, outcome.RunIDs, 1)
	assert.NotEqual(t, model.revisionID, outcome.RevisionID)
	set, err := fixture.storedRSCCSet(t, model.file)
	require.NoError(t, err)
	assert.Equal(t, outcome.RunIDs[0], set.RunID)
	assert.Equal(t, rsccResidues(model).Set.Rows, set.Rows)
	assert.Equal(t, 2, set.UnnumberedResidues)
	assert.Equal(t, 1, fixture.runRevisions(t, outcome.RunIDs[0]))
}

func Test_should_store_the_run_and_its_set_without_a_new_revision_when_a_change_has_only_residue_sets(t *testing.T) {
	// given: a model whose whole-model value did not change.
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeMulticonformer, nil)
	fixture.indexed(t, model)
	writer := newTestWriter(t, fixture)
	change := residuesOnly(model)
	report := change.Runs[0].Outputs[0]
	revisionsBefore := fixture.revisionCount(t, model)

	// when
	outcome, err := writer.Write(context.Background(), change)

	// then: the active revision stays; the run, its files and the set are stored, the run and its
	// report linked to no revision, since a published revision takes no new links.
	require.NoError(t, err)
	require.Equal(t, ComputedWritten, outcome.Status)
	assert.Equal(t, model.revisionID, outcome.RevisionID)
	assert.Empty(t, outcome.MetricIDs)
	require.Len(t, outcome.RunIDs, 1)
	assert.Equal(t, model.revisionID, fixture.active(t, model).ID)
	assert.Equal(t, revisionsBefore, fixture.revisionCount(t, model))
	assert.Zero(t, fixture.runRevisions(t, outcome.RunIDs[0]))
	assert.NotContains(t, fixture.links(t, "model_revision_artifacts", "artifact_id", model.revisionID), report.ID.String())
	assert.ElementsMatch(t, []storedRunFile{
		{ArtifactID: model.file, Direction: "input"},
		{ArtifactID: model.linkedFile, Direction: "input"},
		{ArtifactID: report.ID, Direction: "output"},
	}, fixture.runFiles(t, outcome.RunIDs[0]))
	set, err := fixture.storedRSCCSet(t, model.file)
	require.NoError(t, err)
	assert.Equal(t, outcome.RunIDs[0], set.RunID)
}

func Test_should_store_no_run_or_set_when_a_check_fails_under_the_entry_lock_for_a_residues_only_change(t *testing.T) {
	cases := map[string]struct {
		change func(t *testing.T, fixture *revisionFixture, model fixtureModel) ComputedChange
		status ComputedStatus
	}{
		"the model got a new revision": {
			change: func(_ *testing.T, _ *revisionFixture, model fixtureModel) ComputedChange {
				change := residuesOnly(model)
				change.BaseRevisionID = uuid.New()
				return change
			},
			status: ComputedBaseChanged,
		},
		"a revision waits for review": {
			change: func(t *testing.T, fixture *revisionFixture, model fixtureModel) ComputedChange {
				fixture.inReview(t, model)
				return residuesOnly(model)
			},
			status: ComputedRevisionInReview,
		},
		"an input is no longer linked": {
			change: func(_ *testing.T, _ *revisionFixture, model fixtureModel) ComputedChange {
				change := residuesOnly(model)
				change.Runs[0].Inputs = []uuid.UUID{model.file, uuid.New()}
				return change
			},
			status: ComputedInputNotLinked,
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			fixture := newRevisionFixture(t)
			model := fixture.typedModel(t, models.StructureModelTypeMulticonformer, nil)
			writer := newTestWriter(t, fixture)
			change := testCase.change(t, fixture, model)
			var runsBefore int
			require.NoError(t, fixture.raw.Get(&runsBefore, `select count(*) from runs`))

			// when
			outcome, err := writer.Write(context.Background(), change)

			// then
			require.NoError(t, err)
			assert.Equal(t, testCase.status, outcome.Status)
			var runsAfter int
			require.NoError(t, fixture.raw.Get(&runsAfter, `select count(*) from runs`))
			assert.Equal(t, runsBefore, runsAfter)
			_, err = fixture.storedRSCCSet(t, model.file)
			assert.ErrorIs(t, err, db.ErrResidueValueSetNotFound)
		})
	}
}

func Test_should_refuse_a_residue_set_before_any_database_access_when_it_does_not_fit_its_run(t *testing.T) {
	model := fixtureModel{id: "e_m_001", entryID: "e", revisionID: uuid.New(), file: uuid.New(), linkedFile: uuid.New()}
	cases := map[string]func(change *ComputedChange){
		"its run is not in the change": func(change *ComputedChange) {
			change.ResidueSets[0].RunRef = "other"
		},
		"its file is not an input of its run": func(change *ComputedChange) {
			change.ResidueSets[0].ArtifactID = uuid.New()
		},
		"the file has two sets of one producer": func(change *ComputedChange) {
			change.ResidueSets = append(change.ResidueSets, change.ResidueSets[0])
		},
		"a run makes no value": func(change *ComputedChange) {
			change.Runs = append(change.Runs, secondRun(*change))
		},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			// given: a writer without a database, so any access would panic.
			writer := &ComputedRevisionWriter{}
			change := residuesOnly(model)
			edit(&change)

			// when
			_, err := writer.Write(context.Background(), change)

			// then
			require.Error(t, err)
		})
	}
}
