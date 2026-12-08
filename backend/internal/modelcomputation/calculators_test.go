package modelcomputation_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	revisions "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/modelcomputation"
	"dynamic-pdb/backend/internal/modelcomputation/modelcomputationtest"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/services/cdn"
)

// twoCalculators is a job of two calculators, first and second, which share the bucket and the
// writer.
type twoCalculators struct {
	job                       *modelcomputation.Job
	first, second             *computation
	firstQueue, secondQueue   *modelcomputationtest.Queue
	files                     *modelcomputationtest.Files
	writer                    *modelcomputationtest.Writer
	firstClaim, secondClaim   models.ModelComputationClaim
	firstValues, secondValues modelcomputation.Values
}

// newTwoCalculators queues one model for both calculators: the first claims it, the second claims
// its row of the same model. Each calculator writes its own run and metric unless a test changes
// its score.
func newTwoCalculators(t *testing.T, cfg modelcomputation.Config) *twoCalculators {
	t.Helper()
	cfg.WorkDir = t.TempDir()
	single := newTestJob(t, cfg)
	test := &twoCalculators{
		first:       &computation{name: "first"},
		second:      &computation{name: "second"},
		firstQueue:  modelcomputationtest.NewQueue(),
		secondQueue: modelcomputationtest.NewQueue(),
		files:       single.files,
		writer:      single.writer,
	}
	test.firstClaim = single.claim(t)
	test.secondClaim = test.firstClaim
	test.secondClaim.ClaimID = uuid.New()
	test.firstQueue.Claims = []models.ModelComputationClaim{test.firstClaim}
	test.secondQueue.ModelClaims[test.firstClaim.ModelID] = test.secondClaim
	test.firstValues = modelcomputation.Values{
		Summary:        "Added whole-model RSCC",
		Run:            revisions.ComputedRun{Ref: "rscc", Inputs: []uuid.UUID{test.firstClaim.ModelFile.ArtifactID}},
		ReportFilename: "model_rscc.json",
		Report:         []byte(`{"value":0.9}`),
		Metrics:        []revisions.ComputedMetric{{Key: models.MetricKeyRSCC, Value: 0.9, RunRef: "rscc"}},
	}
	test.secondValues = modelcomputation.Values{
		Summary:        "Added MolProbity score",
		Run:            revisions.ComputedRun{Ref: "molprobity", Inputs: []uuid.UUID{test.firstClaim.ModelFile.ArtifactID}},
		ReportFilename: "molprobity.json",
		Report:         []byte(`{"values":{}}`),
		Metrics:        []revisions.ComputedMetric{{Key: models.MetricKeyMolProbityScore, Value: 1.5, RunRef: "molprobity"}},
		Detail:         "clashscore: no_contacts",
	}
	test.first.score = returns(modelcomputation.WriteValues(test.firstValues))
	test.second.score = returns(modelcomputation.WriteValues(test.secondValues))
	job, err := modelcomputation.NewJob([]modelcomputation.Calculator{
		{Computation: test.first, Queue: test.firstQueue},
		{Computation: test.second, Queue: test.secondQueue},
	}, &modelcomputationtest.Checker{Version: modelcomputationtest.PinnedVersion}, test.files, test.writer, cfg,
		slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	job.SetClock(func() time.Time { return testNow })
	test.job = job
	return test
}

func Test_should_write_every_calculators_values_in_one_revision_when_a_model_is_due_for_several(t *testing.T) {
	// given
	test := newTwoCalculators(t, testConfig())
	modelID := test.firstClaim.ModelID

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	require.Len(t, test.writer.Changes, 1, "one revision for the model")
	change := test.writer.Changes[0]
	assert.Equal(t, *test.firstClaim.RevisionID, change.BaseRevisionID)
	assert.Equal(t, "Added whole-model RSCC; added MolProbity score", change.ChangeSummary)
	require.Len(t, change.Runs, 2)
	assert.Equal(t, "rscc", change.Runs[0].Ref)
	assert.Equal(t, "molprobity", change.Runs[1].Ref)
	require.Len(t, change.Runs[0].Outputs, 1)
	require.Len(t, change.Runs[1].Outputs, 1)
	assert.Equal(t, "model_rscc.json", change.Runs[0].Outputs[0].Name)
	assert.Equal(t, "molprobity.json", change.Runs[1].Outputs[0].Name)
	assert.Equal(t, append(test.firstValues.Metrics, test.secondValues.Metrics...), change.Metrics)
	written := test.writer.Outcome.RevisionID
	assert.Equal(t, &written, test.firstQueue.Finished[modelID].ModelRevisionID)
	assert.Empty(t, test.firstQueue.Finished[modelID].Detail)
	assert.Equal(t, &written, test.secondQueue.Finished[modelID].ModelRevisionID)
	assert.Equal(t, "clashscore: no_contacts", test.secondQueue.Finished[modelID].Detail)
}

func Test_should_lease_each_claim_for_every_calculators_run_when_the_job_has_several(t *testing.T) {
	// given
	cfg := testConfig()
	test := newTwoCalculators(t, cfg)

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	perCalculator := 3*cfg.FileTimeout + cfg.MMTBX.Timeout
	want := 2*perCalculator + 5*time.Minute
	assert.Equal(t, want, test.firstQueue.Leases[0])
	assert.Equal(t, want, test.secondQueue.Leases[0])
}

func Test_should_write_one_calculators_values_and_record_the_others_verdict_with_the_written_revision_when_only_one_has_values(t *testing.T) {
	// given
	test := newTwoCalculators(t, testConfig())
	modelID := test.firstClaim.ModelID
	test.first.score = returns(modelcomputation.Current(*test.firstClaim.RevisionID, "already current"))

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	require.Len(t, test.writer.Changes, 1)
	assert.Equal(t, "Added MolProbity score", test.writer.Changes[0].ChangeSummary)
	require.Len(t, test.writer.Changes[0].Runs, 1)
	assert.Equal(t, &test.writer.Outcome.RevisionID, test.firstQueue.Finished[modelID].ModelRevisionID,
		"the written revision differs only by the second calculator's values, so it is current too")
	assert.Equal(t, &test.writer.Outcome.RevisionID, test.secondQueue.Finished[modelID].ModelRevisionID)
}

func Test_should_write_the_other_values_and_retry_one_calculator_when_its_report_cannot_be_stored(t *testing.T) {
	// given
	test := newTwoCalculators(t, testConfig())
	modelID := test.firstClaim.ModelID
	files := &failingReportFiles{Files: test.files, failing: "model_rscc.json"}
	job, err := modelcomputation.NewJob([]modelcomputation.Calculator{
		{Computation: test.first, Queue: test.firstQueue},
		{Computation: test.second, Queue: test.secondQueue},
	}, &modelcomputationtest.Checker{Version: modelcomputationtest.PinnedVersion}, files, test.writer, testConfig(),
		slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	job.SetClock(func() time.Time { return testNow })

	// when
	err = job.Run(context.Background())

	// then
	require.NoError(t, err)
	require.Len(t, test.writer.Changes, 1)
	require.Len(t, test.writer.Changes[0].Runs, 1)
	assert.Equal(t, "molprobity", test.writer.Changes[0].Runs[0].Ref)
	assert.Equal(t, testNow.Add(modelcomputation.FirstRetryDelay), test.firstQueue.Retried[modelID])
	assert.Contains(t, test.firstQueue.Details[modelID], modelcomputation.ReasonUpload)
	assert.Equal(t, &test.writer.Outcome.RevisionID, test.secondQueue.Finished[modelID].ModelRevisionID)
}

func Test_should_record_the_writes_outcome_on_every_calculator_when_the_revision_held_their_values(t *testing.T) {
	// given
	test := newTwoCalculators(t, testConfig())
	modelID := test.firstClaim.ModelID
	test.writer.Outcome = revisions.ComputedOutcome{Status: revisions.ComputedPreconditionFailed}

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	want := "changed_while_scored: the model's rscc and molprobity_score changed while it was scored"
	assert.Equal(t, want, test.firstQueue.Details[modelID])
	assert.Equal(t, want, test.secondQueue.Details[modelID])
	assert.Empty(t, test.firstQueue.Finished)
	assert.Empty(t, test.secondQueue.Finished)
}

func Test_should_wait_with_a_claim_when_it_was_made_on_another_revision_than_the_first_ones(t *testing.T) {
	// given
	test := newTwoCalculators(t, testConfig())
	modelID := test.firstClaim.ModelID
	moved := test.secondClaim
	moved.RevisionID = new(uuid.New())
	test.secondQueue.ModelClaims[modelID] = moved

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	require.Len(t, test.writer.Changes, 1)
	require.Len(t, test.writer.Changes[0].Runs, 1)
	assert.Equal(t, "rscc", test.writer.Changes[0].Runs[0].Ref)
	assert.Equal(t, testNow.Add(modelcomputation.BaseChangedDelay), test.secondQueue.Deferred[modelID])
}

func Test_should_claim_a_later_calculators_own_due_models_when_no_earlier_one_has_any(t *testing.T) {
	// given
	test := newTwoCalculators(t, testConfig())
	test.firstQueue.Claims = nil
	delete(test.secondQueue.ModelClaims, test.firstClaim.ModelID)
	test.secondQueue.Claims = []models.ModelComputationClaim{test.secondClaim}

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	require.Len(t, test.writer.Changes, 1)
	assert.Equal(t, "Added MolProbity score", test.writer.Changes[0].ChangeSummary)
	assert.Empty(t, test.firstQueue.Finished)
	assert.Contains(t, test.secondQueue.Finished, test.secondClaim.ModelID)
}

func Test_should_record_nothing_for_the_model_when_one_calculator_stops_the_run(t *testing.T) {
	// given
	test := newTwoCalculators(t, testConfig())
	test.second.score = returns(modelcomputation.Stopped())

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Empty(t, test.writer.Changes)
	assert.Empty(t, test.firstQueue.Finished, "both claims lapse with their lease")
	assert.Empty(t, test.secondQueue.Finished)
}

func Test_should_stop_the_run_when_a_later_calculators_claim_fails(t *testing.T) {
	// given
	test := newTwoCalculators(t, testConfig())
	broken := &brokenModelClaims{Queue: test.secondQueue}
	job, err := modelcomputation.NewJob([]modelcomputation.Calculator{
		{Computation: test.first, Queue: test.firstQueue},
		{Computation: test.second, Queue: broken},
	}, &modelcomputationtest.Checker{Version: modelcomputationtest.PinnedVersion}, test.files, test.writer, testConfig(),
		slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	// when
	err = job.Run(context.Background())

	// then
	require.Error(t, err)
	assert.Empty(t, test.writer.Changes)
}

func Test_should_refuse_the_job_when_it_has_no_calculators_or_an_empty_one(t *testing.T) {
	cases := map[string][]modelcomputation.Calculator{
		"no calculators":       nil,
		"without computation":  {{Queue: modelcomputationtest.NewQueue()}},
		"without queue":        {{Computation: &computation{}}},
		"second without queue": {{Computation: &computation{}, Queue: modelcomputationtest.NewQueue()}, {Computation: &computation{}}},
	}
	for name, calculators := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			checker, files, writer := &modelcomputationtest.Checker{}, modelcomputationtest.NewFiles(), &modelcomputationtest.Writer{}

			// when
			_, err := modelcomputation.NewJob(calculators, checker, files, writer, testConfig(), nil)

			// then
			require.Error(t, err)
		})
	}
}

// failingReportFiles fails the upload of a report named failing.
type failingReportFiles struct {
	*modelcomputationtest.Files
	failing string
}

func (f *failingReportFiles) CopyKey(file cdn.FileUpload) (string, error) {
	if file.OriginalFilename == f.failing {
		return "", errors.New("bucket unavailable")
	}
	return f.Files.CopyKey(file)
}

// brokenModelClaims fails every claim of one model's row.
type brokenModelClaims struct {
	*modelcomputationtest.Queue
}

func (q *brokenModelClaims) ClaimModelDue(context.Context, string, time.Time, time.Duration, int) ([]models.ModelComputationClaim, error) {
	return nil, errors.New("connection reset")
}
