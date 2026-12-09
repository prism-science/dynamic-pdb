package jobs_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	revisions "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/mmtbx"
	"dynamic-pdb/backend/internal/modelcomputation"
	"dynamic-pdb/backend/internal/models"
)

// ownFromOtherFile is the calculator's own value from another coordinate file than the revision's.
func ownFromOtherFile() *models.HeldMetric {
	return &models.HeldMetric{ID: uuid.New(), Ours: true, Kept: false, Stale: true}
}

func Test_should_remove_the_calculators_own_values_from_another_file_when_the_models_new_file_gives_none(t *testing.T) {
	cases := map[string]struct {
		modelType string
		method    *string
		result    *mmtbx.MolProbityResult
		err       error
		status    models.ModelComputationStatus
		reason    string
	}{
		"the script gives no value": {
			modelType: "Multiconformer",
			result:    &mmtbx.MolProbityResult{Status: mmtbx.MolProbityStatusNoValue, Reason: "multiple_models", Detail: "2 MODEL records"},
			status:    models.ModelComputationStatusNoValue, reason: "multiple_models",
		},
		"the entry's method is not scored": {
			modelType: "Multiconformer", method: new("SOLUTION NMR"),
			status: models.ModelComputationStatusNoValue, reason: "unsupported_method",
		},
		"the model's type is unknown": {
			modelType: "Docked",
			status:    models.ModelComputationStatusNoValue, reason: "unknown_model_type",
		},
		"the run times out": {
			modelType: "Multiconformer", err: mmtbx.ErrTimeout,
			status: models.ModelComputationStatusFailed, reason: modelcomputation.ReasonTimeout,
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			test := newTestJob(t)
			score, clashscore := ownFromOtherFile(), ownFromOtherFile()
			claim := test.claim(t, testCase.modelType, score, clashscore)
			if testCase.method != nil {
				claim.Method = testCase.method
				test.queue.Claims = []models.ModelComputationClaim{claim}
			}
			if testCase.result != nil {
				test.scorer.result = *testCase.result
			}
			test.scorer.err = testCase.err

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			change := test.onlyChange(t)
			assert.Equal(t, *claim.RevisionID, change.BaseRevisionID)
			assert.Empty(t, change.Runs)
			assert.Empty(t, change.Metrics)
			assert.Equal(t, []revisions.RemovedMetric{
				{Key: models.MetricKeyMolProbityScore, ID: score.ID},
				{Key: models.MetricKeyClashscore, ID: clashscore.ID},
			}, change.RemovedMetrics)
			assert.Equal(t, "Removed MolProbity score and clashscore computed from earlier files "+
				"(no value from the current ones: "+testCase.reason+")", change.ChangeSummary)
			finished := test.queue.Finished[claim.ModelID]
			assert.Equal(t, testCase.status, finished.Status)
			assert.Equal(t, testCase.reason, finished.Reason)
		})
	}
}

func Test_should_write_the_new_clashscore_and_remove_the_old_score_when_the_new_file_gives_no_score(t *testing.T) {
	// given
	test := newTestJob(t)
	test.scorer.result = partialResult()
	score, clashscore := ownFromOtherFile(), ownFromOtherFile()
	claim := test.claim(t, "Multiconformer", score, clashscore)

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	change := test.onlyChange(t)
	assert.Equal(t, []revisions.ComputedMetric{
		{Key: models.MetricKeyClashscore, Value: clashscore4QO4, RunRef: molProbityRunRef, Replaces: &clashscore.ID},
	}, change.Metrics)
	assert.Equal(t, []revisions.RemovedMetric{{Key: models.MetricKeyMolProbityScore, ID: score.ID}}, change.RemovedMetrics)
	assert.Equal(t, "Recomputed clashscore with cctbx 2026.10 (Reduce and Probe, electron hydrogen positions); "+
		"removed MolProbity score computed from earlier files "+
		"(no value from the current ones: molprobity_score: no_rotamer_residues)", change.ChangeSummary)
	finished := test.queue.Finished[claim.ModelID]
	assert.Equal(t, models.ModelComputationStatusDone, finished.Status)
	assert.Equal(t, "molprobity_score: no_rotamer_residues", finished.Detail)
}

func Test_should_keep_values_from_elsewhere_from_the_same_file_and_an_archive_clashscore_when_the_file_gives_none(t *testing.T) {
	cases := map[string]struct {
		modelType  string
		score      *models.HeldMetric
		clashscore *models.HeldMetric
		removed    []models.MetricKey
	}{
		"own score from the same file and another cctbx, clashscore from elsewhere": {
			modelType: "Multiconformer", score: ownStale(), clashscore: elsewhere(),
		},
		"archive model: its clashscore is the archive sync's": {
			modelType: "Deposited", score: ownFromOtherFile(), clashscore: ownFromOtherFile(),
			removed: []models.MetricKey{models.MetricKeyMolProbityScore},
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			test := newTestJob(t)
			test.scorer.result = mmtbx.MolProbityResult{Status: mmtbx.MolProbityStatusNoValue, Reason: "no_atoms", Detail: "empty"}
			claim := test.claim(t, testCase.modelType, testCase.score, testCase.clashscore)

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			var removed []models.MetricKey
			for _, change := range test.writer.Changes {
				for _, metric := range change.RemovedMetrics {
					removed = append(removed, metric.Key)
				}
			}
			assert.Equal(t, testCase.removed, removed)
			finished := test.queue.Finished[claim.ModelID]
			assert.Equal(t, models.ModelComputationStatusNoValue, finished.Status)
			assert.Equal(t, "no_atoms", finished.Reason)
		})
	}
}
