package modelcomputation_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	revisions "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/mmtbx"
	"dynamic-pdb/backend/internal/modelcomputation"
	"dynamic-pdb/backend/internal/modelcomputation/modelcomputationtest"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
)

const (
	modelCIF = "data_4N0X\n_atom_site.id 1\n"
	modelPDB = "ATOM      1  N   MET A   1      11.104   6.134  -6.504  1.00  0.00           N\n"
	dataCIF  = "data_r4n0xsf\n_refln.index_h 1\n"
	report   = `{"status":"ok"}`
)

var testNow = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

// computation scores each model with score, and keeps the workspace's directory and the files in
// it as score saw them.
type computation struct {
	name  string
	score func(ctx context.Context, claim models.ModelComputationClaim, workspace *modelcomputation.Workspace) (modelcomputation.Verdict, error)
	dirs  []string
	files map[string]string
}

func (c *computation) Name() string {
	if c.name == "" {
		return "test"
	}
	return c.name
}

func (c *computation) Script() string { return c.Name() + ".py" }

func (c *computation) Score(
	ctx context.Context,
	claim models.ModelComputationClaim,
	workspace *modelcomputation.Workspace,
) (modelcomputation.Verdict, error) {
	c.dirs = append(c.dirs, workspace.Dir)
	verdict, err := c.score(ctx, claim, workspace)
	entries, readErr := os.ReadDir(workspace.Dir)
	if readErr == nil {
		c.files = map[string]string{}
		for _, entry := range entries {
			data, fileErr := os.ReadFile(filepath.Join(workspace.Dir, entry.Name()))
			if fileErr == nil {
				c.files[entry.Name()] = string(data)
			}
		}
	}
	return verdict, err
}

func returns(verdict modelcomputation.Verdict) func(context.Context, models.ModelComputationClaim, *modelcomputation.Workspace) (modelcomputation.Verdict, error) {
	return func(context.Context, models.ModelComputationClaim, *modelcomputation.Workspace) (modelcomputation.Verdict, error) {
		return verdict, nil
	}
}

type testJob struct {
	job         *modelcomputation.Job
	computation *computation
	queue       *modelcomputationtest.Queue
	files       *modelcomputationtest.Files
	checker     *modelcomputationtest.Checker
	writer      *modelcomputationtest.Writer
}

func testConfig() modelcomputation.Config {
	return modelcomputation.Config{
		ClaimFor:           time.Hour,
		FileTimeout:        time.Minute,
		MaxWritesPerSecond: 2,
		MMTBX:              mmtbx.Config{Timeout: 30 * time.Minute},
	}
}

func newTestJob(t *testing.T, cfg modelcomputation.Config, claims ...models.ModelComputationClaim) testJob {
	t.Helper()
	cfg.WorkDir = t.TempDir()
	test := testJob{
		computation: &computation{score: returns(modelcomputation.NoValue("unset", ""))},
		queue:       modelcomputationtest.NewQueue(claims...),
		files:       modelcomputationtest.NewFiles(),
		checker:     &modelcomputationtest.Checker{Version: modelcomputationtest.PinnedVersion},
		writer: &modelcomputationtest.Writer{
			Outcome: revisions.ComputedOutcome{Status: revisions.ComputedWritten, RevisionID: uuid.New()},
		},
	}
	job, err := modelcomputation.NewJob([]modelcomputation.Calculator{{Computation: test.computation, Queue: test.queue}},
		test.checker, test.files, test.writer, cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	job.SetClock(func() time.Time { return testNow })
	test.job = job
	return test
}

// claim is a claimed model of an active entry whose gzipped mmCIF file is in our bucket.
func (test testJob) claim(t *testing.T) models.ModelComputationClaim {
	t.Helper()
	modelID := "dpdb_model_" + uuid.NewString()[:8]
	key := "entry/models/" + modelID + "/model.cif.gz"
	test.files.Objects[key] = modelcomputationtest.Gzipped(t, modelCIF)
	revisionID := uuid.New()
	entryRevisionID := uuid.New()
	return models.ModelComputationClaim{
		ModelID:         modelID,
		ClaimID:         uuid.New(),
		Attempts:        1,
		QueuedFileID:    uuid.New(),
		EntryID:         "dpdb_entry",
		EntryActive:     true,
		ModelActive:     true,
		RevisionID:      &revisionID,
		EntryRevisionID: &entryRevisionID,
		ModelFile: &models.ComputationFile{
			ArtifactID: uuid.New(),
			Name:       "model.cif.gz",
			Format:     new("mmcif"),
			URI:        new(modelcomputationtest.BucketURL + key),
		},
	}
}

// values are a run's values to write, with its report.
func values(claim models.ModelComputationClaim, detail string) modelcomputation.Values {
	return modelcomputation.Values{
		Summary:        "Added MolProbity score",
		Run:            revisions.ComputedRun{Ref: "run", Inputs: []uuid.UUID{claim.ModelFile.ArtifactID}},
		ReportFilename: "report.json",
		Report:         []byte(report),
		Metrics: []revisions.ComputedMetric{
			{Key: models.MetricKeyMolProbityScore, Value: 1.5, RunRef: "run"},
			{Key: models.MetricKeyClashscore, Value: 4.2, RunRef: "run"},
		},
		Detail: detail,
	}
}

// writes returns a score that gives the claimed model's values to write.
func writes(detail string) func(context.Context, models.ModelComputationClaim, *modelcomputation.Workspace) (modelcomputation.Verdict, error) {
	return func(_ context.Context, claim models.ModelComputationClaim, _ *modelcomputation.Workspace) (modelcomputation.Verdict, error) {
		return modelcomputation.WriteValues(values(claim, detail)), nil
	}
}

func Test_should_finish_each_row_with_the_computations_verdict_when_models_are_claimed(t *testing.T) {
	cases := map[string]struct {
		verdict modelcomputation.Verdict
		status  models.ModelComputationStatus
		reason  string
		detail  string
		written bool
		active  bool
	}{
		"written":         {status: models.ModelComputationStatusDone, detail: "molprobity_score: no_rotamer_residues", written: true},
		"already current": {verdict: modelcomputation.Current(uuid.Nil, "kept"), status: models.ModelComputationStatusDone, detail: "kept", active: true},
		"no value":        {verdict: modelcomputation.NoValue("multiple_models", "2 MODEL records"), status: models.ModelComputationStatusNoValue, reason: "multiple_models", detail: "2 MODEL records"},
		"failed":          {verdict: modelcomputation.Failed(modelcomputation.ReasonTimeout, errors.New("30m")), status: models.ModelComputationStatusFailed, reason: "timeout", detail: "30m"},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			test := newTestJob(t, testConfig())
			claim := test.claim(t)
			verdict := testCase.verdict
			if testCase.active {
				verdict = modelcomputation.Current(*claim.RevisionID, testCase.detail)
			}
			test.queue.Claims = []models.ModelComputationClaim{claim}
			test.computation.score = returns(verdict)
			if testCase.written {
				test.computation.score = writes(testCase.detail)
			}

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			finished := test.queue.Finished[claim.ModelID]
			assert.Equal(t, testCase.status, finished.Status)
			assert.Equal(t, testCase.reason, finished.Reason)
			assert.Equal(t, testCase.detail, finished.Detail)
			assert.Equal(t, claim.ModelFile.ArtifactID, finished.ModelArtifactID, "the result is about the file the model has now")
			assert.Equal(t, testNow, finished.FinishedAt)
			switch {
			case testCase.written:
				require.Len(t, test.writer.Changes, 1)
				assert.Equal(t, &test.writer.Outcome.RevisionID, finished.ModelRevisionID)
			case testCase.status == models.ModelComputationStatusFailed:
				assert.Nil(t, finished.ModelRevisionID)
			default:
				assert.Equal(t, claim.RevisionID, finished.ModelRevisionID, "the revision the verdict holds for")
			}
			if testCase.status == models.ModelComputationStatusFailed {
				assert.Nil(t, finished.EntryRevisionID)
			} else {
				assert.Equal(t, claim.EntryRevisionID, finished.EntryRevisionID, "the entry revision the verdict holds for")
			}
			assert.Equal(t, "test.py", test.checker.Script)
			require.Len(t, test.computation.dirs, 1)
			_, statErr := os.Stat(test.computation.dirs[0])
			assert.True(t, os.IsNotExist(statErr), "the model's working directory is removed")
		})
	}
}

func Test_should_record_a_result_against_the_queued_file_when_the_model_lost_its_coordinate_file(t *testing.T) {
	// given
	test := newTestJob(t, testConfig())
	claim := test.claim(t)
	claim.ModelFile = nil
	test.queue.Claims = []models.ModelComputationClaim{claim}
	test.computation.score = returns(modelcomputation.NoValue(modelcomputation.ReasonNoModelFile, "no coordinate file"))

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	finished := test.queue.Finished[claim.ModelID]
	assert.Equal(t, modelcomputation.ReasonNoModelFile, finished.Reason)
	assert.Equal(t, claim.QueuedFileID, finished.ModelArtifactID)
}

func Test_should_retry_later_and_fail_on_the_last_attempt_when_a_verdict_is_a_retry(t *testing.T) {
	// given
	test := newTestJob(t, testConfig())
	first := test.claim(t)
	second := test.claim(t)
	second.Attempts = 2
	last := test.claim(t)
	last.Attempts = 3
	test.queue.Claims = []models.ModelComputationClaim{first, second, last}
	test.computation.score = returns(modelcomputation.Retry(modelcomputation.ReasonDownload, errors.New("connection reset")))

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, testNow.Add(10*time.Minute), test.queue.Retried[first.ModelID])
	assert.Equal(t, testNow.Add(20*time.Minute), test.queue.Retried[second.ModelID])
	assert.Equal(t, "download_failed: connection reset", test.queue.Details[first.ModelID])
	assert.Equal(t, models.ModelComputationStatusFailed, test.queue.Finished[last.ModelID].Status)
	assert.Equal(t, modelcomputation.ReasonDownload, test.queue.Finished[last.ModelID].Reason)
}

func Test_should_keep_the_row_pending_without_an_attempt_when_a_verdict_defers_it(t *testing.T) {
	// given
	test := newTestJob(t, testConfig())
	claim := test.claim(t)
	test.queue.Claims = []models.ModelComputationClaim{claim}
	test.computation.score = returns(modelcomputation.Defer(time.Hour, "waits for review"))

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, testNow.Add(time.Hour), test.queue.Deferred[claim.ModelID])
	assert.Equal(t, "waits for review", test.queue.Details[claim.ModelID])
	assert.Empty(t, test.queue.Finished)
}

func Test_should_drop_the_verdict_and_go_on_when_another_claim_holds_the_row_by_the_time_it_is_recorded(t *testing.T) {
	// given
	test := newTestJob(t, testConfig())
	superseded := test.claim(t)
	next := test.claim(t)
	test.queue.Claims = []models.ModelComputationClaim{superseded, next}
	test.queue.Superseded[superseded.ModelID] = true
	test.computation.score = returns(modelcomputation.NoValue("no_atoms", ""))

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.NotContains(t, test.queue.Finished, superseded.ModelID)
	assert.Contains(t, test.queue.Finished, next.ModelID)
}

func Test_should_stop_claiming_when_a_model_stops_the_run_or_fails_it(t *testing.T) {
	// given
	stopped := newTestJob(t, testConfig())
	stoppedClaims := []models.ModelComputationClaim{stopped.claim(t), stopped.claim(t)}
	stopped.queue.Claims = stoppedClaims
	stopped.computation.score = returns(modelcomputation.Stopped())
	broken := newTestJob(t, testConfig())
	broken.queue.Claims = []models.ModelComputationClaim{broken.claim(t), broken.claim(t)}
	broken.computation.score = func(context.Context, models.ModelComputationClaim, *modelcomputation.Workspace) (modelcomputation.Verdict, error) {
		return modelcomputation.Verdict{}, mmtbx.ErrVersion
	}

	// when
	stoppedErr := stopped.job.Run(context.Background())
	brokenErr := broken.job.Run(context.Background())

	// then
	require.NoError(t, stoppedErr)
	assert.Len(t, stopped.queue.Claims, 1, "the second model is not claimed")
	assert.Empty(t, stopped.queue.Finished, "the stopped claim lapses with its lease")
	require.ErrorIs(t, brokenErr, mmtbx.ErrVersion)
	assert.Len(t, broken.queue.Claims, 1)
}

func Test_should_claim_nothing_when_the_images_cctbx_is_not_the_pinned_version(t *testing.T) {
	// given
	test := newTestJob(t, testConfig())
	test.queue.Claims = []models.ModelComputationClaim{test.claim(t)}
	test.checker.Version = "2026.11"

	// when
	err := test.job.Run(context.Background())

	// then
	require.ErrorIs(t, err, mmtbx.ErrVersion)
	assert.Zero(t, test.queue.Added)
	assert.Len(t, test.queue.Claims, 1)
}

func Test_should_count_and_write_nothing_when_the_run_is_a_dry_run(t *testing.T) {
	// given
	cfg := testConfig()
	cfg.DryRun = true
	test := newTestJob(t, cfg)
	test.queue.Claims = []models.ModelComputationClaim{test.claim(t)}
	test.queue.Due = 4

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Zero(t, test.queue.Added)
	assert.Len(t, test.queue.Claims, 1)
	assert.Empty(t, test.computation.dirs)
}

func Test_should_stop_claiming_when_the_run_reaches_its_model_cap(t *testing.T) {
	// given
	cfg := testConfig()
	cfg.MaxModelsPerRun = 1
	test := newTestJob(t, cfg)
	test.queue.Claims = []models.ModelComputationClaim{test.claim(t), test.claim(t)}

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Len(t, test.queue.Finished, 1)
	assert.Len(t, test.queue.Claims, 1)
}

func Test_should_refuse_a_config_without_limits_when_the_job_is_made(t *testing.T) {
	cases := map[string]func(*modelcomputation.Config){
		"negative cap":      func(cfg *modelcomputation.Config) { cfg.MaxModelsPerRun = -1 },
		"no claiming time":  func(cfg *modelcomputation.Config) { cfg.ClaimFor = 0 },
		"no file timeout":   func(cfg *modelcomputation.Config) { cfg.FileTimeout = 0 },
		"no write rate":     func(cfg *modelcomputation.Config) { cfg.MaxWritesPerSecond = 0 },
		"no script timeout": func(cfg *modelcomputation.Config) { cfg.MMTBX.Timeout = 0 },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			cfg := testConfig()
			change(&cfg)

			// when
			_, err := modelcomputation.NewJob(
				[]modelcomputation.Calculator{{Computation: &computation{}, Queue: modelcomputationtest.NewQueue()}},
				&modelcomputationtest.Checker{}, modelcomputationtest.NewFiles(), &modelcomputationtest.Writer{}, cfg, nil)

			// then
			require.Error(t, err)
		})
	}
}

func Test_should_store_the_report_next_to_the_models_files_and_write_it_as_the_runs_output_when_values_are_computed(t *testing.T) {
	// given
	test := newTestJob(t, testConfig())
	claim := test.claim(t)
	test.queue.Claims = []models.ModelComputationClaim{claim}
	test.computation.score = writes("")

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	require.Len(t, test.writer.Changes, 1)
	change := test.writer.Changes[0]
	assert.Equal(t, claim.EntryID, change.EntryID)
	assert.Equal(t, claim.ModelID, change.ModelID)
	assert.Equal(t, *claim.RevisionID, change.BaseRevisionID)
	assert.Equal(t, "Added MolProbity score", change.ChangeSummary)
	assert.Equal(t, values(claim, "").Metrics, change.Metrics)
	require.Len(t, change.Runs, 1)
	assert.Equal(t, []uuid.UUID{claim.ModelFile.ArtifactID}, change.Runs[0].Inputs)
	require.Len(t, change.Runs[0].Outputs, 1)
	output := change.Runs[0].Outputs[0]
	digest := sha256.Sum256([]byte(report))
	assert.Equal(t, "report.json", output.Name)
	assert.Equal(t, models.ArtifactLevelL3, output.Level)
	assert.Equal(t, models.ArtifactTypeOther, output.Type)
	assert.Equal(t, "json", output.Format)
	assert.Equal(t, hex.EncodeToString(digest[:]), output.SHA256)
	assert.Equal(t, int64(len(report)), output.SizeBytes)
	key, stored := test.files.StoredKey(output.URI)
	require.True(t, stored)
	assert.Equal(t, "dpdb_entry/models/"+claim.ModelID+"/artifacts/"+output.ID.String()+"/report.json", key)
	assert.Equal(t, report, string(test.files.Objects[key]))
}

func Test_should_retry_without_writing_when_the_report_cannot_be_stored(t *testing.T) {
	// given
	test := newTestJob(t, testConfig())
	claim := test.claim(t)
	test.queue.Claims = []models.ModelComputationClaim{claim}
	test.computation.score = writes("")
	test.files.UploadErr = errors.New("bucket unavailable")

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Empty(t, test.writer.Changes)
	assert.Equal(t, testNow.Add(modelcomputation.FirstRetryDelay), test.queue.Retried[claim.ModelID])
	assert.Equal(t, "upload_failed: report.json: start the report upload: bucket unavailable", test.queue.Details[claim.ModelID])
}

func Test_should_record_each_write_outcome_as_the_rows_next_step_when_the_writer_does_not_write(t *testing.T) {
	cases := map[revisions.ComputedStatus]struct {
		status   models.ModelComputationStatus
		reason   string
		deferred time.Duration
		retried  string
	}{
		revisions.ComputedBaseChanged:        {deferred: modelcomputation.BaseChangedDelay},
		revisions.ComputedRevisionInReview:   {deferred: modelcomputation.InReviewDelay},
		revisions.ComputedEntryNotActive:     {status: models.ModelComputationStatusNoValue, reason: modelcomputation.ReasonEntryNotActive},
		revisions.ComputedModelDeleted:       {status: models.ModelComputationStatusNoValue, reason: modelcomputation.ReasonModelNotActive},
		revisions.ComputedPreconditionFailed: {retried: "changed_while_scored: the model's molprobity_score and clashscore changed while it was scored"},
		revisions.ComputedInputNotLinked:     {retried: "input_not_linked: an input file is no longer linked to the model's revision"},
	}
	for outcome, testCase := range cases {
		t.Run(string(outcome), func(t *testing.T) {
			// given
			test := newTestJob(t, testConfig())
			claim := test.claim(t)
			test.queue.Claims = []models.ModelComputationClaim{claim}
			test.computation.score = writes("")
			test.writer.Outcome = revisions.ComputedOutcome{Status: outcome}

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			switch {
			case testCase.deferred > 0:
				assert.Equal(t, testNow.Add(testCase.deferred), test.queue.Deferred[claim.ModelID])
				assert.Empty(t, test.queue.Finished)
			case testCase.retried != "":
				assert.Equal(t, testCase.retried, test.queue.Details[claim.ModelID])
			default:
				assert.Equal(t, testCase.status, test.queue.Finished[claim.ModelID].Status)
				assert.Equal(t, testCase.reason, test.queue.Finished[claim.ModelID].Reason)
			}
		})
	}
}

func Test_should_retry_a_refused_write_and_stop_the_run_when_the_write_outcome_is_unknown(t *testing.T) {
	// given
	refused := newTestJob(t, testConfig())
	refusedClaim := refused.claim(t)
	refused.queue.Claims = []models.ModelComputationClaim{refusedClaim}
	refused.computation.score = writes("")
	refused.writer.Err = errors.New("deadlock detected")
	unknown := newTestJob(t, testConfig())
	unknown.queue.Claims = []models.ModelComputationClaim{unknown.claim(t)}
	unknown.computation.score = writes("")
	unknown.writer.Outcome = revisions.ComputedOutcome{Status: "maybe"}

	// when
	refusedErr := refused.job.Run(context.Background())
	unknownErr := unknown.job.Run(context.Background())

	// then
	require.NoError(t, refusedErr)
	assert.Equal(t, "write_failed: deadlock detected", refused.queue.Details[refusedClaim.ModelID])
	require.Error(t, unknownErr)
	assert.Contains(t, unknownErr.Error(), "unknown write outcome")
}

func Test_should_stop_the_run_when_values_come_for_a_model_without_an_active_revision(t *testing.T) {
	// given
	test := newTestJob(t, testConfig())
	claim := test.claim(t)
	claim.RevisionID = nil
	test.queue.Claims = []models.ModelComputationClaim{claim}
	test.computation.score = writes("")

	// when
	err := test.job.Run(context.Background())

	// then
	require.Error(t, err)
	assert.Empty(t, test.writer.Changes)
	assert.Len(t, test.files.Objects, 1, "the bucket holds the model's file and no report")
}

func Test_should_store_each_other_file_as_an_output_of_the_run_and_give_the_change_its_residue_sets_when_a_computation_has_them(t *testing.T) {
	// given: values with a second file besides the report and the model file's residue rows.
	test := newTestJob(t, testConfig())
	claim := test.claim(t)
	test.queue.Claims = []models.ModelComputationClaim{claim}
	rscc := 0.8
	rows := []residuevalues.Row{{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "SER", Key: residuevalues.KeyLabel, RSCC: &rscc}}
	test.computation.score = func(_ context.Context, claim models.ModelComputationClaim, _ *modelcomputation.Workspace) (modelcomputation.Verdict, error) {
		written := values(claim, "")
		written.OtherFiles = []modelcomputation.File{{Filename: "members.csv.gz", Format: "csv.gz", Content: []byte("gz")}}
		written.ResidueSets = []modelcomputation.ResidueSet{{
			ArtifactID: claim.ModelFile.ArtifactID,
			Set:        db.RunResidueValueSet{Producer: residuevalues.ProducerRSCC, RulesVersion: "3", Rows: rows},
		}}
		return modelcomputation.WriteValues(written), nil
	}

	// when
	err := test.job.Run(context.Background())

	// then: the run's outputs are the report then the other file, both stored next to the model's
	// files; the residue set is made by the same run.
	require.NoError(t, err)
	require.Len(t, test.writer.Changes, 1)
	change := test.writer.Changes[0]
	require.Len(t, change.Runs, 1)
	outputs := change.Runs[0].Outputs
	require.Len(t, outputs, 2)
	assert.Equal(t, "report.json", outputs[0].Name)
	assert.Equal(t, "json", outputs[0].Format)
	assert.Equal(t, "members.csv.gz", outputs[1].Name)
	assert.Equal(t, "csv.gz", outputs[1].Format)
	key := claim.EntryID + "/models/" + claim.ModelID + "/artifacts/" + outputs[1].ID.String() + "/members.csv.gz"
	assert.Equal(t, []byte("gz"), test.files.Objects[key])
	assert.Equal(t, []revisions.ComputedResidueSet{{
		RunRef:     "run",
		ArtifactID: claim.ModelFile.ArtifactID,
		Set:        db.RunResidueValueSet{Producer: residuevalues.ProducerRSCC, RulesVersion: "3", Rows: rows},
	}}, change.ResidueSets)
	assert.Equal(t, models.ModelComputationStatusDone, test.queue.Finished[claim.ModelID].Status)
}
