package modelcomputation_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	revisions "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/modelcomputation"
	"dynamic-pdb/backend/internal/models"
)

// staleScore and staleClashscore are values the model holds that the calculator made from an
// earlier coordinate file.
var (
	staleScore      = modelcomputation.Stale{Key: models.MetricKeyMolProbityScore, MetricID: uuid.New(), Name: "MolProbity score"}
	staleClashscore = modelcomputation.Stale{Key: models.MetricKeyClashscore, MetricID: uuid.New(), Name: "clashscore"}
)

func Test_should_remove_the_stale_values_in_a_new_revision_and_record_the_verdict_with_it_when_the_run_gives_no_value(t *testing.T) {
	cases := map[string]struct {
		verdict  modelcomputation.Verdict
		status   models.ModelComputationStatus
		summary  string
		revision bool
	}{
		"no value": {
			verdict:  modelcomputation.NoValue("multiple_models", "2 MODEL records"),
			status:   models.ModelComputationStatusNoValue,
			summary:  "Removed MolProbity score and clashscore computed from earlier files (no value from the current ones: multiple_models)",
			revision: true,
		},
		"failed": {
			verdict: modelcomputation.Failed(modelcomputation.ReasonTimeout, errors.New("30m")),
			status:  models.ModelComputationStatusFailed,
			summary: "Removed MolProbity score and clashscore computed from earlier files (no value from the current ones: timeout)",
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			test := newTestJob(t, testConfig())
			claim := test.claim(t)
			test.queue.Claims = []models.ModelComputationClaim{claim}
			test.computation.score = returns(testCase.verdict.RemoveStale([]modelcomputation.Stale{staleScore, staleClashscore}))

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			require.Len(t, test.writer.Changes, 1)
			change := test.writer.Changes[0]
			assert.Equal(t, *claim.RevisionID, change.BaseRevisionID)
			assert.Equal(t, testCase.summary, change.ChangeSummary)
			assert.Empty(t, change.Runs, "a removal stores no report and adds no run")
			assert.Empty(t, change.Metrics)
			assert.Equal(t, []revisions.RemovedMetric{
				{Key: models.MetricKeyMolProbityScore, ID: staleScore.MetricID},
				{Key: models.MetricKeyClashscore, ID: staleClashscore.MetricID},
			}, change.RemovedMetrics)
			assert.Len(t, test.files.Objects, 1, "only the model file: no report is stored")
			finished := test.queue.Finished[claim.ModelID]
			assert.Equal(t, testCase.status, finished.Status)
			if testCase.revision {
				assert.Equal(t, &test.writer.Outcome.RevisionID, finished.ModelRevisionID,
					"the no_value row holds for the revision without the stale values")
			} else {
				assert.Nil(t, finished.ModelRevisionID, "a failed row records no revision")
			}
		})
	}
}

func Test_should_write_the_new_values_and_remove_only_the_stale_ones_they_do_not_replace_when_a_run_gives_some_values(t *testing.T) {
	// given
	test := newTestJob(t, testConfig())
	claim := test.claim(t)
	test.queue.Claims = []models.ModelComputationClaim{claim}
	clashscoreOnly := values(claim, "molprobity_score: no_rotamer_residues")
	clashscoreOnly.Summary = "Added clashscore"
	clashscoreOnly.Metrics = []revisions.ComputedMetric{
		{Key: models.MetricKeyClashscore, Value: 4.2, RunRef: "run", Replaces: &staleClashscore.MetricID},
	}
	test.computation.score = returns(modelcomputation.WriteValues(clashscoreOnly).
		RemoveStale([]modelcomputation.Stale{staleScore, staleClashscore}))

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	require.Len(t, test.writer.Changes, 1)
	change := test.writer.Changes[0]
	assert.Equal(t, "Added clashscore; removed MolProbity score computed from earlier files "+
		"(no value from the current ones: molprobity_score: no_rotamer_residues)", change.ChangeSummary)
	require.Len(t, change.Runs, 1)
	assert.Equal(t, clashscoreOnly.Metrics, change.Metrics)
	assert.Equal(t, []revisions.RemovedMetric{{Key: models.MetricKeyMolProbityScore, ID: staleScore.MetricID}},
		change.RemovedMetrics, "the replaced clashscore is not removed")
	finished := test.queue.Finished[claim.ModelID]
	assert.Equal(t, models.ModelComputationStatusDone, finished.Status)
	assert.Equal(t, "molprobity_score: no_rotamer_residues", finished.Detail)
}

func Test_should_remove_one_calculators_stale_value_in_the_revision_that_holds_the_others_values(t *testing.T) {
	// given
	test := newTwoCalculators(t, testConfig())
	modelID := test.firstClaim.ModelID
	test.second.score = returns(modelcomputation.NoValue("no_atoms", "the model has no atoms").
		RemoveStale([]modelcomputation.Stale{staleScore}))

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	require.Len(t, test.writer.Changes, 1)
	change := test.writer.Changes[0]
	assert.Equal(t, "Added whole-model RSCC; removed MolProbity score computed from earlier files "+
		"(no value from the current ones: no_atoms)", change.ChangeSummary)
	require.Len(t, change.Runs, 1)
	assert.Equal(t, test.firstValues.Metrics, change.Metrics)
	assert.Equal(t, []revisions.RemovedMetric{{Key: models.MetricKeyMolProbityScore, ID: staleScore.MetricID}}, change.RemovedMetrics)
	assert.Equal(t, models.ModelComputationStatusDone, test.firstQueue.Finished[modelID].Status)
	second := test.secondQueue.Finished[modelID]
	assert.Equal(t, models.ModelComputationStatusNoValue, second.Status)
	assert.Equal(t, &test.writer.Outcome.RevisionID, second.ModelRevisionID)
}

func Test_should_record_a_no_value_verdict_with_the_revision_another_calculator_wrote_when_it_removes_nothing(t *testing.T) {
	// given
	test := newTwoCalculators(t, testConfig())
	modelID := test.firstClaim.ModelID
	test.second.score = returns(modelcomputation.NoValue("multiple_models", "2 MODEL records"))

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	require.Len(t, test.writer.Changes, 1)
	assert.Empty(t, test.writer.Changes[0].RemovedMetrics)
	second := test.secondQueue.Finished[modelID]
	assert.Equal(t, models.ModelComputationStatusNoValue, second.Status)
	assert.Equal(t, &test.writer.Outcome.RevisionID, second.ModelRevisionID,
		"recorded with the claimed revision, the row would be queued again by the next run")
	assert.Equal(t, test.secondClaim.EntryRevisionID, second.EntryRevisionID)
}

func Test_should_record_the_removals_write_outcome_as_the_rows_next_step_when_the_writer_does_not_write(t *testing.T) {
	cases := map[revisions.ComputedStatus]struct {
		deferred string
		retried  string
		reason   string
	}{
		revisions.ComputedBaseChanged:        {deferred: "the model got a new revision while it was scored"},
		revisions.ComputedRevisionInReview:   {deferred: "a revision of the model waits for review"},
		revisions.ComputedEntryNotActive:     {reason: modelcomputation.ReasonEntryNotActive},
		revisions.ComputedPreconditionFailed: {retried: "changed_while_scored: the model's molprobity_score changed while it was scored"},
	}
	for outcome, testCase := range cases {
		t.Run(string(outcome), func(t *testing.T) {
			// given
			test := newTestJob(t, testConfig())
			claim := test.claim(t)
			test.queue.Claims = []models.ModelComputationClaim{claim}
			test.computation.score = returns(modelcomputation.NoValue("no_atoms", "").RemoveStale([]modelcomputation.Stale{staleScore}))
			test.writer.Outcome = revisions.ComputedOutcome{Status: outcome}

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			require.Len(t, test.writer.Changes, 1)
			switch {
			case testCase.deferred != "":
				assert.Equal(t, testCase.deferred, test.queue.Details[claim.ModelID])
				assert.Contains(t, test.queue.Deferred, claim.ModelID)
				assert.Empty(t, test.queue.Finished)
			case testCase.retried != "":
				assert.Equal(t, testCase.retried, test.queue.Details[claim.ModelID])
				assert.Empty(t, test.queue.Finished)
			default:
				assert.Equal(t, testCase.reason, test.queue.Finished[claim.ModelID].Reason)
			}
		})
	}
}

func Test_should_write_nothing_when_a_verdict_with_stale_values_scores_the_model_again_or_finds_it_current(t *testing.T) {
	cases := map[string]modelcomputation.Verdict{
		"deferred":        modelcomputation.Defer(modelcomputation.UncheckedFileDelay, "the checksum job has not read model.cif.gz yet"),
		"retried":         modelcomputation.Retry(modelcomputation.ReasonDownload, errors.New("connection reset")),
		"already current": modelcomputation.Current(uuid.New(), "kept"),
	}
	for name, verdict := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			test := newTestJob(t, testConfig())
			claim := test.claim(t)
			test.queue.Claims = []models.ModelComputationClaim{claim}
			test.computation.score = returns(verdict.RemoveStale([]modelcomputation.Stale{staleScore}))

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			assert.Empty(t, test.writer.Changes)
		})
	}
}
