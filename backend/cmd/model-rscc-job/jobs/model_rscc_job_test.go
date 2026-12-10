package jobs

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	revisions "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/mmtbx"
	"dynamic-pdb/backend/internal/modelcomputation"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
	"dynamic-pdb/backend/internal/services/cdn"
)

const (
	bucketURL   = "https://bucket.example.org/"
	modelCIF    = "data_4N0X\n_atom_site.id 1\n"
	dataCIF     = "data_r4n0xsf\n_refln.index_h 1\n"
	reportJSON  = `{"status":"ok","value":0.9666}`
	testCommand = "/opt/conda/bin/python /app/mmtbx/model_rscc.py --model model.cif --data structure_factors.cif"
)

var testNow = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

// fakeQueue hands out its claims once and records what the job did with them. A claim of a
// model in superseded no longer holds its row.
type fakeQueue struct {
	claims     []models.ModelComputationClaim
	added      int
	due        int64
	counts     []models.ModelComputationCount
	finished   map[string]models.ModelComputationResult
	retried    map[string]time.Time
	deferred   map[string]time.Time
	details    map[string]string
	superseded map[string]bool
}

func newFakeQueue(claims ...models.ModelComputationClaim) *fakeQueue {
	return &fakeQueue{
		claims:     claims,
		finished:   map[string]models.ModelComputationResult{},
		retried:    map[string]time.Time{},
		deferred:   map[string]time.Time{},
		details:    map[string]string{},
		superseded: map[string]bool{},
	}
}

func (q *fakeQueue) held(claim models.ModelComputationClaim) error {
	if q.superseded[claim.ModelID] {
		return fmt.Errorf("model %s: %w", claim.ModelID, db.ErrModelComputationClaimSuperseded)
	}
	return nil
}

func (q *fakeQueue) AddDue(context.Context, time.Time) (int64, error) {
	q.added++
	return int64(len(q.claims)), nil
}

func (q *fakeQueue) DueCount(context.Context) (int64, error) {
	return q.due, nil
}

func (q *fakeQueue) ClaimDue(_ context.Context, _ time.Time, limit int, _ time.Duration, _ int) ([]models.ModelComputationClaim, error) {
	count := min(limit, len(q.claims))
	claimed := q.claims[:count]
	q.claims = q.claims[count:]
	return claimed, nil
}

// ClaimModelDue claims nothing: the job claims the RSCC calculator's queue, its first, by ClaimDue.
func (q *fakeQueue) ClaimModelDue(context.Context, string, time.Time, time.Duration, int) ([]models.ModelComputationClaim, error) {
	return nil, nil
}

func (q *fakeQueue) Finish(_ context.Context, claim models.ModelComputationClaim, result models.ModelComputationResult) error {
	if err := result.Validate(); err != nil {
		return err
	}
	if err := q.held(claim); err != nil {
		return err
	}
	q.finished[claim.ModelID] = result
	return nil
}

func (q *fakeQueue) Retry(_ context.Context, claim models.ModelComputationClaim, retryAt time.Time, detail string) error {
	if err := q.held(claim); err != nil {
		return err
	}
	q.retried[claim.ModelID] = retryAt
	q.details[claim.ModelID] = detail
	return nil
}

func (q *fakeQueue) Defer(_ context.Context, claim models.ModelComputationClaim, retryAt time.Time, detail string) error {
	if err := q.held(claim); err != nil {
		return err
	}
	q.deferred[claim.ModelID] = retryAt
	q.details[claim.ModelID] = detail
	return nil
}

func (q *fakeQueue) Counts(context.Context) ([]models.ModelComputationCount, error) {
	return q.counts, nil
}

// fakeFiles is a bucket in memory: URIs under bucketURL are stored at the rest of the URI.
type fakeFiles struct {
	objects   map[string][]byte
	openErr   error
	uploadErr error
}

func newFakeFiles() *fakeFiles {
	return &fakeFiles{objects: map[string][]byte{}}
}

func (f *fakeFiles) StoredKey(uri string) (string, bool) {
	return strings.CutPrefix(uri, bucketURL)
}

func (f *fakeFiles) Open(_ context.Context, key string) (io.ReadCloser, error) {
	if f.openErr != nil {
		return nil, f.openErr
	}
	data, ok := f.objects[key]
	if !ok {
		return nil, cdn.ErrObjectNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (f *fakeFiles) CopyKey(file cdn.FileUpload) (string, error) {
	return file.EntryID + "/models/" + file.ModelID + "/artifacts/" + file.ArtifactID + "/" + file.OriginalFilename, nil
}

func (f *fakeFiles) NewWriter(_ context.Context, key string) (cdn.ObjectWriter, error) {
	if f.uploadErr != nil {
		return nil, f.uploadErr
	}
	return &fakeObjectWriter{files: f, key: key}, nil
}

func (f *fakeFiles) URL(key string) (string, error) {
	return bucketURL + key, nil
}

type fakeObjectWriter struct {
	files *fakeFiles
	key   string
	data  bytes.Buffer
}

func (w *fakeObjectWriter) Write(data []byte) (int, error) { return w.data.Write(data) }
func (w *fakeObjectWriter) Abort() error                   { return nil }
func (w *fakeObjectWriter) Complete() error {
	w.files.objects[w.key] = w.data.Bytes()
	return nil
}

// fakeScorer returns its result, and keeps the input files of each run as the job wrote them.
type fakeScorer struct {
	version    string
	result     mmtbx.RSCCResult
	err        error
	calls      int
	modelFile  string
	dataFile   string
	modelBytes string
	dataBytes  string
}

func (s *fakeScorer) CheckVersion(context.Context, string) (mmtbx.Identity, error) {
	if s.version != pinnedVersion {
		return mmtbx.Identity{}, mmtbx.ErrVersion
	}
	return mmtbx.Identity{
		Software: mmtbx.Software{Name: "cctbx", Version: s.version},
		Script:   mmtbx.Script{Name: mmtbx.RSCCScript, Version: "1", SHA256: strings.Repeat("c", 64)},
	}, nil
}

func (s *fakeScorer) ModelRSCC(_ context.Context, dir string, modelFile string, dataFile string) (mmtbx.RSCCResult, error) {
	s.calls++
	s.modelFile, s.dataFile = modelFile, dataFile
	modelBytes, modelErr := os.ReadFile(filepath.Join(dir, modelFile))
	dataBytes, dataErr := os.ReadFile(filepath.Join(dir, dataFile))
	if err := errors.Join(modelErr, dataErr); err != nil {
		return mmtbx.RSCCResult{}, err
	}
	s.modelBytes, s.dataBytes = string(modelBytes), string(dataBytes)
	return s.result, s.err
}

type fakeWriter struct {
	changes []revisions.ComputedChange
	outcome revisions.ComputedOutcome
	err     error
}

func (w *fakeWriter) Write(_ context.Context, change revisions.ComputedChange) (revisions.ComputedOutcome, error) {
	w.changes = append(w.changes, change)
	return w.outcome, w.err
}

const pinnedVersion = "2026.10"

func okResult() mmtbx.RSCCResult {
	value := 0.9666
	parameters := &mmtbx.RSCCParameters{Metric: "CC_mask", MapType: "2mFo-DFc"}
	parameters.Mask.Rule = "mmtbx five_cc model mask"
	parameters.Mask.PointCount = 1363322
	parameters.Resolution.DMin = 1.2
	parameters.Resolution.DMax = 40.1
	parameters.Atoms.Included = 3120
	parameters.Ensemble.Members = 1
	return mmtbx.RSCCResult{
		Status:     mmtbx.RSCCStatusOK,
		Value:      &value,
		Software:   mmtbx.Software{Name: "cctbx", Version: pinnedVersion},
		Script:     mmtbx.Script{Name: mmtbx.RSCCScript, Version: "1", SHA256: strings.Repeat("c", 64)},
		Parameters: parameters,
		PerResidue: &mmtbx.RSCCPerResidue{},
		Report:     []byte(reportJSON),
		Command:    testCommand,
	}
}

func gzipped(t *testing.T, text string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	_, err := writer.Write([]byte(text))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return buffer.Bytes()
}

// eligibleClaim is a claimed X-ray model whose gzipped mmCIF file is ours and whose deposited
// structure factors are the checksum job's copy of the RCSB file.
func eligibleClaim(t *testing.T, files *fakeFiles) models.ModelComputationClaim {
	t.Helper()
	modelID := "dpdb_model_" + uuid.NewString()[:8]
	modelFile := uuid.New()
	files.objects["entry/models/"+modelID+"/model.cif.gz"] = gzipped(t, modelCIF)
	files.objects["entry/artifacts/copy/4n0x-sf.cif"] = []byte(dataCIF)
	revisionID := uuid.New()
	return models.ModelComputationClaim{
		ModelID:      modelID,
		Kind:         models.ModelComputationKindRSCC,
		ClaimID:      uuid.New(),
		Attempts:     1,
		QueuedFileID: modelFile,
		EntryID:      "dpdb_entry",
		EntryActive:  true,
		ModelActive:  true,
		Method:       new(string(models.StructureMethodXRayCrystallography)),
		PDBID:        new("4N0X"),
		RevisionID:   &revisionID,
		ModelFile: &models.ComputationFile{
			ArtifactID: modelFile,
			Name:       "model.cif.gz",
			Format:     new("mmcif"),
			URI:        new(bucketURL + "entry/models/" + modelID + "/model.cif.gz"),
		},
		DataFile: &models.ComputationFile{
			ArtifactID: uuid.New(),
			Name:       "4N0X-sf.cif",
			URI:        new("https://files.rcsb.org/download/4N0X-sf.cif"),
			CopyStatus: new(models.CopyStatusCopied),
			StoredURI:  new(bucketURL + "entry/artifacts/copy/4n0x-sf.cif"),
		},
	}
}

func testConfig() Config {
	return Config{
		ClaimFor:           time.Hour,
		FileTimeout:        time.Minute,
		MaxWritesPerSecond: 2,
		MMTBX:              mmtbx.Config{Timeout: 30 * time.Minute},
	}
}

type testJob struct {
	job      *modelcomputation.Job
	queue    *fakeQueue
	files    *fakeFiles
	scorer   *fakeScorer
	residues *fakeResidueRows
	writer   *fakeWriter
}

func newTestJob(t *testing.T, queue *fakeQueue, files *fakeFiles, cfg Config) testJob {
	t.Helper()
	cfg.WorkDir = t.TempDir()
	scorer := &fakeScorer{version: pinnedVersion, result: okResult()}
	writer := &fakeWriter{outcome: revisions.ComputedOutcome{Status: revisions.ComputedWritten, RevisionID: uuid.New()}}
	residues := newFakeResidueRows()
	job, err := NewModelRSCCJob(queue, files, scorer, residues, writer, cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	job.SetClock(func() time.Time { return testNow })
	return testJob{job: job, queue: queue, files: files, scorer: scorer, residues: residues, writer: writer}
}

func Test_should_write_the_value_with_its_run_inputs_and_report_and_finish_the_row_done_when_the_script_gives_a_value(t *testing.T) {
	// given: a file the coordinate read found no residues in
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())
	test.residues.rows[claim.ModelFile.ArtifactID] = []residuevalues.Row{}

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, 1, test.queue.added)
	assert.Equal(t, "model.cif", test.scorer.modelFile)
	assert.Equal(t, dataFilename, test.scorer.dataFile)
	assert.Equal(t, modelCIF, test.scorer.modelBytes, "the model file is unzipped")
	assert.Equal(t, dataCIF, test.scorer.dataBytes)

	require.Len(t, test.writer.changes, 1)
	change := test.writer.changes[0]
	assert.Equal(t, claim.EntryID, change.EntryID)
	assert.Equal(t, claim.ModelID, change.ModelID)
	assert.Equal(t, *claim.RevisionID, change.BaseRevisionID)
	assert.Equal(t, "Added whole-model RSCC (CC_mask) computed with cctbx 2026.10", change.ChangeSummary)
	assert.Empty(t, change.Metadata)

	require.Len(t, change.Runs, 1)
	run := change.Runs[0]
	assert.Equal(t, models.ModelRSCCRunName, run.Name)
	assert.Equal(t, "cctbx", run.SoftwareName)
	assert.Equal(t, pinnedVersion, run.SoftwareVersion)
	assert.Equal(t, testCommand, run.Command)
	assert.Equal(t, []uuid.UUID{claim.ModelFile.ArtifactID, claim.DataFile.ArtifactID}, run.Inputs)
	assert.Equal(t, "CC_mask", run.Parameters["metric"])
	assert.Equal(t, "2mFo-DFc", run.Parameters["map_type"])
	assert.Equal(t, map[string]any{"name": mmtbx.RSCCScript, "version": "1", "sha256": strings.Repeat("c", 64)}, run.Parameters["script"])
	for _, key := range []string{"mask", "resolution", "atoms", "ensemble"} {
		assert.Contains(t, run.Parameters, key)
	}

	require.Len(t, run.Outputs, 1)
	report := run.Outputs[0]
	key := claim.EntryID + "/models/" + claim.ModelID + "/artifacts/" + report.ID.String() + "/" + reportFilename
	assert.Equal(t, []byte(reportJSON), files.objects[key])
	digest := sha256.Sum256([]byte(reportJSON))
	assert.Equal(t, revisions.ComputedFile{
		ID: report.ID, Name: reportFilename, Level: models.ArtifactLevelL3, Type: models.ArtifactTypeOther,
		Format: "json", URI: bucketURL + key, SHA256: hex.EncodeToString(digest[:]), SizeBytes: int64(len(reportJSON)),
	}, report)

	assert.Equal(t, []revisions.ComputedMetric{{Key: models.MetricKeyRSCC, Value: 0.9666, RunRef: runRef}}, change.Metrics)
	assert.Equal(t, []revisions.ComputedResidueSet{{
		RunRef:     runRef,
		ArtifactID: claim.ModelFile.ArtifactID,
		Set: db.RunResidueValueSet{Producer: residuevalues.ProducerRSCC, RulesVersion: "1", Rows: []residuevalues.Row{},
			MatchedReadAt: coordinateReadAt},
	}}, test.writer.changes[0].ResidueSets)
	assert.Equal(t, models.ModelComputationResult{
		Status:          models.ModelComputationStatusDone,
		ModelArtifactID: claim.ModelFile.ArtifactID,
		ModelRevisionID: &test.writer.outcome.RevisionID,
		FinishedAt:      testNow,
	}, test.queue.finished[claim.ModelID])
}

func Test_should_replace_the_value_when_the_models_rscc_is_not_current(t *testing.T) {
	// given: an rscc from another coordinate file, another program or without its run
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	stale := uuid.New()
	claim.RSCCMetricID = &stale
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	require.Len(t, test.writer.changes, 1)
	change := test.writer.changes[0]
	assert.Equal(t, "Recomputed whole-model RSCC (CC_mask) with cctbx 2026.10", change.ChangeSummary)
	assert.Equal(t, &stale, change.Metrics[0].Replaces)
}

func Test_should_score_again_and_replace_the_current_value_when_the_row_is_set_to_rescore(t *testing.T) {
	// given: a current rscc, and the row set by hand to rescore
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	current := uuid.New()
	claim.RSCCMetricID = &current
	claim.CurrentRSCCMetricID = &current
	claim.Rescore = true
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, 1, test.scorer.calls)
	require.Len(t, test.writer.changes, 1)
	assert.Equal(t, &current, test.writer.changes[0].Metrics[0].Replaces)
	assert.Equal(t, models.ModelComputationStatusDone, test.queue.finished[claim.ModelID].Status)
	assert.Equal(t, &test.writer.outcome.RevisionID, test.queue.finished[claim.ModelID].ModelRevisionID)
}

func Test_should_finish_the_row_done_without_scoring_when_the_model_got_a_current_value_while_its_row_waited(t *testing.T) {
	// given: the active revision has an rscc the job keeps (an approved edit brought it)
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	current := uuid.New()
	claim.RSCCMetricID = &current
	claim.CurrentRSCCMetricID = &current
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Zero(t, test.scorer.calls)
	assert.Empty(t, test.writer.changes)
	assert.Equal(t, models.ModelComputationResult{
		Status:          models.ModelComputationStatusDone,
		Detail:          "the active revision already has a current rscc: metric " + current.String(),
		ModelArtifactID: claim.ModelFile.ArtifactID,
		ModelRevisionID: claim.RevisionID,
		FinishedAt:      testNow,
	}, test.queue.finished[claim.ModelID])
}

func Test_should_drop_the_verdict_and_go_on_when_another_claim_holds_the_row_by_the_time_it_is_recorded(t *testing.T) {
	cases := map[string]func(test testJob){
		"done": func(testJob) {},
		"deferred": func(test testJob) {
			test.writer.outcome = revisions.ComputedOutcome{Status: revisions.ComputedRevisionInReview}
		},
		"retry": func(test testJob) { test.writer.err = errors.New("connection reset") },
	}
	for name, setUp := range cases {
		t.Run(name, func(t *testing.T) {
			// given: the first model's row was reset or claimed again while the job scored it
			files := newFakeFiles()
			superseded := eligibleClaim(t, files)
			next := eligibleClaim(t, files)
			queue := newFakeQueue(superseded, next)
			queue.superseded[superseded.ModelID] = true
			test := newTestJob(t, queue, files, testConfig())
			setUp(test)

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			assert.NotContains(t, queue.finished, superseded.ModelID)
			assert.NotContains(t, queue.retried, superseded.ModelID)
			assert.NotContains(t, queue.deferred, superseded.ModelID)
			assert.Equal(t, 2, test.scorer.calls, "the run goes on with the next model")
			assert.Empty(t, queue.claims)
		})
	}
}

func Test_should_name_the_model_file_by_its_format_when_the_file_is_in_pdb_format(t *testing.T) {
	// given
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	claim.ModelFile.Format = nil
	files.objects["entry/models/"+claim.ModelID+"/model.cif.gz"] = []byte("HEADER    PROTEIN\nATOM      1  N   MET A   1\n")
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, "model.pdb", test.scorer.modelFile)
	assert.Equal(t, models.ModelComputationStatusDone, test.queue.finished[claim.ModelID].Status)
}

func Test_should_record_no_value_without_running_the_script_when_the_model_cannot_be_scored_as_it_is_now(t *testing.T) {
	cases := []struct {
		name   string
		change func(claim *models.ModelComputationClaim)
		reason string
	}{
		{"entry not active", func(claim *models.ModelComputationClaim) { claim.EntryActive = false }, modelcomputation.ReasonEntryNotActive},
		{"model not active", func(claim *models.ModelComputationClaim) { claim.ModelActive = false }, modelcomputation.ReasonModelNotActive},
		{"cryo-EM entry", func(claim *models.ModelComputationClaim) {
			claim.Method = new(string(models.StructureMethodCryoEM))
		}, reasonNotXRay},
		{"no method", func(claim *models.ModelComputationClaim) { claim.Method = nil }, reasonNotXRay},
		{"no coordinate file", func(claim *models.ModelComputationClaim) { claim.ModelFile = nil }, modelcomputation.ReasonNoModelFile},
		{"no deposited structure factors", func(claim *models.ModelComputationClaim) { claim.DataFile = nil }, reasonNoDepositedData},
		{"structure factors over the copy limit", func(claim *models.ModelComputationClaim) {
			claim.DataFile.CopyStatus = new(models.CopyStatusOverLimit)
			claim.DataFile.StoredURI = nil
		}, reasonDataFileNotStored},
		{"model file without a uri", func(claim *models.ModelComputationClaim) { claim.ModelFile.URI = nil }, modelcomputation.ReasonModelFileNotStored},
		{"model file not a structure", func(claim *models.ModelComputationClaim) { claim.ModelFile.Format = new("json") }, modelcomputation.ReasonModelFileNotStructure},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			// given
			files := newFakeFiles()
			claim := eligibleClaim(t, files)
			testCase.change(&claim)
			test := newTestJob(t, newFakeQueue(claim), files, testConfig())

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			assert.Zero(t, test.scorer.calls)
			assert.Empty(t, test.writer.changes)
			result := test.queue.finished[claim.ModelID]
			assert.Equal(t, models.ModelComputationStatusNoValue, result.Status)
			assert.Equal(t, testCase.reason, result.Reason)
			assert.NotEmpty(t, result.Detail)
			assert.Equal(t, claim.QueuedFileID, result.ModelArtifactID)
		})
	}
}

func Test_should_record_no_value_when_the_structure_factor_file_starts_like_gzip_but_is_not(t *testing.T) {
	// given
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	files.objects["entry/artifacts/copy/4n0x-sf.cif"] = []byte{0x1f, 0x8b, 0x00, 0x01}
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Zero(t, test.scorer.calls)
	result := test.queue.finished[claim.ModelID]
	assert.Equal(t, models.ModelComputationStatusNoValue, result.Status)
	assert.Equal(t, reasonDataFileUnreadable, result.Reason)
}

func Test_should_defer_the_model_without_spending_an_attempt_when_the_checksum_job_has_not_read_its_structure_factors(t *testing.T) {
	// given
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	claim.DataFile.CopyStatus = nil
	claim.DataFile.StoredURI = nil
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Zero(t, test.scorer.calls)
	assert.Equal(t, testNow.Add(modelcomputation.UncheckedFileDelay), test.queue.deferred[claim.ModelID])
	assert.Empty(t, test.queue.finished)
}

func Test_should_record_the_scripts_reason_when_the_script_finds_no_value_in_the_files(t *testing.T) {
	// given
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())
	test.scorer.result = mmtbx.RSCCResult{Status: mmtbx.RSCCStatusNoValue, Reason: "no_usable_data", Detail: "no amplitudes or intensities"}

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Empty(t, test.writer.changes)
	for key := range files.objects {
		assert.False(t, strings.HasSuffix(key, reportFilename), "no report is stored")
	}
	result := test.queue.finished[claim.ModelID]
	assert.Equal(t, models.ModelComputationStatusNoValue, result.Status)
	assert.Equal(t, "no_usable_data", result.Reason)
	assert.Equal(t, "no amplitudes or intensities", result.Detail)
}

func Test_should_fail_the_row_and_write_nothing_when_the_run_times_out_runs_out_of_memory_or_the_script_fails(t *testing.T) {
	cases := []struct {
		err    error
		reason string
	}{
		{mmtbx.ErrTimeout, modelcomputation.ReasonTimeout},
		{mmtbx.ErrMemoryLimit, modelcomputation.ReasonMemoryLimit},
		{mmtbx.ErrScript, modelcomputation.ReasonScriptError},
	}
	for _, testCase := range cases {
		t.Run(testCase.reason, func(t *testing.T) {
			// given
			files := newFakeFiles()
			claim := eligibleClaim(t, files)
			test := newTestJob(t, newFakeQueue(claim), files, testConfig())
			test.scorer.err = testCase.err

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			assert.Empty(t, test.writer.changes)
			result := test.queue.finished[claim.ModelID]
			assert.Equal(t, models.ModelComputationStatusFailed, result.Status)
			assert.Equal(t, testCase.reason, result.Reason)
		})
	}
}

func Test_should_stop_the_run_when_the_image_changed_under_it_or_the_script_cannot_start(t *testing.T) {
	for _, scoreErr := range []error{mmtbx.ErrVersion, errors.New("exec: python: not found")} {
		t.Run(scoreErr.Error(), func(t *testing.T) {
			// given
			files := newFakeFiles()
			claim := eligibleClaim(t, files)
			test := newTestJob(t, newFakeQueue(claim, eligibleClaim(t, files)), files, testConfig())
			test.scorer.err = scoreErr

			// when
			err := test.job.Run(context.Background())

			// then
			require.ErrorIs(t, err, scoreErr)
			assert.Equal(t, 1, test.scorer.calls)
			assert.Empty(t, test.queue.finished)
			assert.Empty(t, test.queue.retried)
		})
	}
}

func Test_should_record_each_write_outcome_as_the_rows_next_step_when_the_writer_does_not_write(t *testing.T) {
	cases := []struct {
		status   revisions.ComputedStatus
		deferred time.Duration
		finished models.ModelComputationStatus
		retried  bool
		reason   string
	}{
		{status: revisions.ComputedBaseChanged, deferred: modelcomputation.BaseChangedDelay},
		{status: revisions.ComputedRevisionInReview, deferred: modelcomputation.InReviewDelay},
		{status: revisions.ComputedEntryNotActive, finished: models.ModelComputationStatusNoValue, reason: modelcomputation.ReasonEntryNotActive},
		{status: revisions.ComputedModelDeleted, finished: models.ModelComputationStatusNoValue, reason: modelcomputation.ReasonModelNotActive},
		{status: revisions.ComputedPreconditionFailed, retried: true, reason: modelcomputation.ReasonChangedWhile},
		{status: revisions.ComputedInputNotLinked, retried: true, reason: modelcomputation.ReasonInputUnlinked},
	}
	for _, testCase := range cases {
		t.Run(string(testCase.status), func(t *testing.T) {
			// given
			files := newFakeFiles()
			claim := eligibleClaim(t, files)
			test := newTestJob(t, newFakeQueue(claim), files, testConfig())
			test.writer.outcome = revisions.ComputedOutcome{Status: testCase.status}

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			switch {
			case testCase.deferred > 0:
				assert.Equal(t, testNow.Add(testCase.deferred), test.queue.deferred[claim.ModelID])
				assert.Empty(t, test.queue.finished)
			case testCase.retried:
				assert.Equal(t, testNow.Add(modelcomputation.FirstRetryDelay), test.queue.retried[claim.ModelID])
				assert.True(t, strings.HasPrefix(test.queue.details[claim.ModelID], testCase.reason+": "))
			default:
				assert.Equal(t, testCase.finished, test.queue.finished[claim.ModelID].Status)
				assert.Equal(t, testCase.reason, test.queue.finished[claim.ModelID].Reason)
			}
		})
	}
}

func Test_should_retry_later_and_fail_on_the_last_attempt_when_a_download_upload_or_write_keeps_failing(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		breaks func(test testJob)
	}{
		{"download", modelcomputation.ReasonDownload, func(test testJob) { test.files.openErr = errors.New("connection reset") }},
		{"upload", modelcomputation.ReasonUpload, func(test testJob) { test.files.uploadErr = errors.New("connection reset") }},
		{"write", modelcomputation.ReasonWrite, func(test testJob) { test.writer.err = errors.New("deadlock detected") }},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			// given
			files := newFakeFiles()
			second := eligibleClaim(t, files)
			second.Attempts = 2
			last := eligibleClaim(t, files)
			last.Attempts = modelcomputation.MaxAttempts
			test := newTestJob(t, newFakeQueue(second, last), files, testConfig())
			testCase.breaks(test)

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			assert.Equal(t, testNow.Add(2*modelcomputation.FirstRetryDelay), test.queue.retried[second.ModelID])
			assert.NotContains(t, test.queue.finished, second.ModelID)
			result := test.queue.finished[last.ModelID]
			assert.Equal(t, models.ModelComputationStatusFailed, result.Status)
			assert.Equal(t, testCase.reason, result.Reason)
		})
	}
}

func Test_should_claim_nothing_when_the_images_cctbx_is_not_the_pinned_version(t *testing.T) {
	// given
	files := newFakeFiles()
	test := newTestJob(t, newFakeQueue(eligibleClaim(t, files)), files, testConfig())
	test.scorer.version = "2026.11"

	// when
	err := test.job.Run(context.Background())

	// then
	require.ErrorIs(t, err, mmtbx.ErrVersion)
	assert.Zero(t, test.queue.added)
	assert.Len(t, test.queue.claims, 1)
}

func Test_should_count_and_write_nothing_when_the_run_is_a_dry_run(t *testing.T) {
	// given
	files := newFakeFiles()
	queue := newFakeQueue(eligibleClaim(t, files))
	queue.due = 225215
	cfg := testConfig()
	cfg.DryRun = true
	test := newTestJob(t, queue, files, cfg)

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Zero(t, queue.added)
	assert.Len(t, queue.claims, 1)
	assert.Zero(t, test.scorer.calls)
	assert.Empty(t, test.writer.changes)
}

func Test_should_stop_claiming_when_the_run_reaches_its_model_cap(t *testing.T) {
	// given
	files := newFakeFiles()
	queue := newFakeQueue(eligibleClaim(t, files), eligibleClaim(t, files), eligibleClaim(t, files))
	cfg := testConfig()
	cfg.MaxModelsPerRun = 2
	test := newTestJob(t, queue, files, cfg)

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Len(t, queue.finished, 2)
	assert.Len(t, queue.claims, 1)
}

func Test_should_refuse_a_config_without_limits_when_the_job_is_made(t *testing.T) {
	cases := map[string]func(cfg *Config){
		"negative model cap":     func(cfg *Config) { cfg.MaxModelsPerRun = -1 },
		"no claim time":          func(cfg *Config) { cfg.ClaimFor = 0 },
		"no file timeout":        func(cfg *Config) { cfg.FileTimeout = 0 },
		"no write rate":          func(cfg *Config) { cfg.MaxWritesPerSecond = 0 },
		"no script time limit":   func(cfg *Config) { cfg.MMTBX.Timeout = 0 },
		"write rate not a limit": func(cfg *Config) { cfg.MaxWritesPerSecond = math.Inf(1) },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			cfg := testConfig()
			change(&cfg)

			// when
			_, err := NewModelRSCCJob(newFakeQueue(), newFakeFiles(), &fakeScorer{}, newFakeResidueRows(), &fakeWriter{}, cfg, nil)

			// then
			require.Error(t, err)
		})
	}
}
