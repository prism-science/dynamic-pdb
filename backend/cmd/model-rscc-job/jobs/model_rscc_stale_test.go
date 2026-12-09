package jobs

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

func Test_should_remove_the_calculators_own_rscc_from_other_files_when_the_models_new_files_give_none(t *testing.T) {
	cases := map[string]struct {
		change func(test testJob, claim *models.ModelComputationClaim)
		status models.ModelComputationStatus
		reason string
	}{
		"the script gives no value": {
			change: func(test testJob, _ *models.ModelComputationClaim) {
				test.scorer.result = mmtbx.RSCCResult{Status: mmtbx.RSCCStatusNoValue, Reason: "no_usable_data", Detail: "no amplitudes"}
			},
			status: models.ModelComputationStatusNoValue, reason: "no_usable_data",
		},
		"the revision no longer links the deposited structure factors": {
			change: func(_ testJob, claim *models.ModelComputationClaim) { claim.DataFile = nil },
			status: models.ModelComputationStatusNoValue, reason: reasonNoDepositedData,
		},
		"the entry is no longer X-ray": {
			change: func(_ testJob, claim *models.ModelComputationClaim) {
				claim.Method = new(string(models.StructureMethodCryoEM))
			},
			status: models.ModelComputationStatusNoValue, reason: reasonNotXRay,
		},
		"the run times out": {
			change: func(test testJob, _ *models.ModelComputationClaim) { test.scorer.err = mmtbx.ErrTimeout },
			status: models.ModelComputationStatusFailed, reason: modelcomputation.ReasonTimeout,
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			files := newFakeFiles()
			claim := eligibleClaim(t, files)
			stale := uuid.New()
			claim.RSCCMetricID, claim.StaleRSCCMetricID = &stale, &stale
			queue := newFakeQueue()
			test := newTestJob(t, queue, files, testConfig())
			testCase.change(test, &claim)
			queue.claims = []models.ModelComputationClaim{claim}

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			require.Len(t, test.writer.changes, 1)
			change := test.writer.changes[0]
			assert.Empty(t, change.Runs)
			assert.Empty(t, change.Metrics)
			assert.Equal(t, []revisions.RemovedMetric{{Key: models.MetricKeyRSCC, ID: stale}}, change.RemovedMetrics)
			assert.Equal(t, "Removed whole-model RSCC (CC_mask) computed from earlier files "+
				"(no value from the current ones: "+testCase.reason+")", change.ChangeSummary)
			result := test.queue.finished[claim.ModelID]
			assert.Equal(t, testCase.status, result.Status)
			assert.Equal(t, testCase.reason, result.Reason)
		})
	}
}

func Test_should_replace_the_calculators_own_rscc_from_other_files_and_remove_nothing_when_the_new_files_give_a_value(t *testing.T) {
	// given
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	stale := uuid.New()
	claim.RSCCMetricID, claim.StaleRSCCMetricID = &stale, &stale
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	require.Len(t, test.writer.changes, 1)
	change := test.writer.changes[0]
	require.Len(t, change.Metrics, 1)
	assert.Equal(t, &stale, change.Metrics[0].Replaces)
	assert.Empty(t, change.RemovedMetrics)
	assert.Equal(t, models.ModelComputationStatusDone, test.queue.finished[claim.ModelID].Status)
}

func Test_should_write_nothing_when_the_files_give_no_rscc_and_the_model_holds_none_of_the_calculators_own_from_other_files(t *testing.T) {
	cases := map[string]func(claim *models.ModelComputationClaim){
		"an rscc from elsewhere or from the same files": func(claim *models.ModelComputationClaim) {
			claim.RSCCMetricID = new(uuid.New())
		},
		"the entry is no longer active": func(claim *models.ModelComputationClaim) {
			claim.StaleRSCCMetricID = new(uuid.New())
			claim.EntryActive = false
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			files := newFakeFiles()
			claim := eligibleClaim(t, files)
			change(&claim)
			test := newTestJob(t, newFakeQueue(claim), files, testConfig())
			test.scorer.result = mmtbx.RSCCResult{Status: mmtbx.RSCCStatusNoValue, Reason: "no_usable_data", Detail: "no amplitudes"}

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			assert.Empty(t, test.writer.changes)
			assert.Equal(t, models.ModelComputationStatusNoValue, test.queue.finished[claim.ModelID].Status)
		})
	}
}
