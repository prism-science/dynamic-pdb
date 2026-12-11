// The MolProbity calculator's tests run it through the runner, as the job does, and check what the
// job writes and records. They are an external test package: the RSCC tests in package jobs hold
// the names they would use.
package jobs_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/cmd/model-rscc-job/jobs"
	"dynamic-pdb/backend/internal/db"
	revisions "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/mmtbx"
	"dynamic-pdb/backend/internal/modelcomputation"
	"dynamic-pdb/backend/internal/modelcomputation/modelcomputationtest"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
)

const (
	modelCIF          = "data_4QO4\n_atom_site.id 1\n"
	reportJSON        = `{"status":"ok"}`
	molProbityCommand = "/opt/conda/bin/python /app/mmtbx/molprobity.py --model model.cif --hydrogen-positions electron"
	// The names the job's change and report use for the MolProbity run.
	molProbityRunRef = "molprobity"
	molProbityReport = "molprobity.json"
	// The values molprobity.py gives 4QO4.
	clashscore4QO4 = 16.01537475976938
	score4QO4      = 2.3755074737192965
)

var (
	testNow  = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	software = models.ComputationSoftware{Name: "cctbx", Version: modelcomputationtest.PinnedVersion}
)

// fakeScorer runs both scripts: it returns its results, and keeps what each MolProbity run was
// asked and the model file it read.
type fakeScorer struct {
	modelcomputationtest.Checker
	result     mmtbx.MolProbityResult
	err        error
	calls      int
	modelFile  string
	modelBytes string
	positions  mmtbx.HydrogenPositions
	mode       mmtbx.MolProbityMode
	rscc       mmtbx.RSCCResult
}

func (s *fakeScorer) MolProbity(
	_ context.Context,
	dir string,
	modelFile string,
	positions mmtbx.HydrogenPositions,
	mode mmtbx.MolProbityMode,
) (mmtbx.MolProbityResult, error) {
	s.calls++
	s.modelFile, s.positions, s.mode = modelFile, positions, mode
	modelBytes, err := os.ReadFile(filepath.Join(dir, modelFile))
	if err != nil {
		return mmtbx.MolProbityResult{}, err
	}
	s.modelBytes = string(modelBytes)
	return s.result, s.err
}

func (s *fakeScorer) ModelRSCC(context.Context, string, string, string) (mmtbx.RSCCResult, error) {
	return s.rscc, nil
}

// fakeTargets holds each revision's target, and the software each read asked for.
type fakeTargets struct {
	targets  map[uuid.UUID]models.MolProbityTarget
	err      error
	software []models.ComputationSoftware
}

func (f *fakeTargets) MolProbityTarget(_ context.Context, software models.ComputationSoftware, revisionID uuid.UUID) (models.MolProbityTarget, error) {
	f.software = append(f.software, software)
	if f.err != nil {
		return models.MolProbityTarget{}, f.err
	}
	return f.targets[revisionID], nil
}

func okResult(positions mmtbx.HydrogenPositions) mmtbx.MolProbityResult {
	clashscore, score, rotamers, ramachandran := clashscore4QO4, score4QO4, 6.024096385542169, 97.6470588235294
	parameters := &mmtbx.MolProbityParameters{HydrogenPositions: positions, ExistingHydrogens: "rebuilt with Reduce"}
	parameters.Counts.Atoms = 845
	return mmtbx.MolProbityResult{
		Status: mmtbx.MolProbityStatusOK,
		Values: &mmtbx.MolProbityValues{
			Clashscore: &clashscore, MolProbityScore: &score,
			RotamerOutliersPercent: &rotamers, RamachandranFavoredPercent: &ramachandran,
		},
		Unavailable: map[string]string{},
		Parameters:  parameters,
		Software:    mmtbx.Software{Name: "cctbx", Version: modelcomputationtest.PinnedVersion},
		Script:      mmtbx.Script{Name: mmtbx.MolProbityScript, Version: "1", SHA256: strings.Repeat("c", 64)},
		Report:      []byte(reportJSON),
		Command:     molProbityCommand,
	}
}

// ensembleResult is a 3-member Ensemble's per-member result: its values are the members' means.
func ensembleResult() mmtbx.MolProbityResult {
	result := okResult(mmtbx.HydrogenPositionsElectron)
	clashscore, score := 12.5, 2.25
	result.Values.Clashscore, result.Values.MolProbityScore = &clashscore, &score
	result.Parameters.Ensemble = &mmtbx.MolProbityEnsemble{
		Members:         3,
		Aggregation:     mmtbx.EnsembleAggregation(3),
		MemberOccupancy: "a member whose atoms share one occupancy is scored at occupancy 1",
		Spread:          "population standard deviation over the members (divides by N)",
	}
	result.Members = map[string]mmtbx.MolProbityMember{"1": {}, "2": {}, "3": {}}
	result.Spread = map[string]mmtbx.MolProbitySpread{
		mmtbx.MolProbityValueClashscore: {N: 3, Mean: clashscore, SD: 2, Min: 10, Max: 15},
		mmtbx.MolProbityValueScore:      {N: 3, Mean: score, SD: 0.2, Min: 2, Max: 2.5},
	}
	return result
}

// partialResult is a model without side chains rotalyze scores: no MolProbity score.
func partialResult() mmtbx.MolProbityResult {
	result := okResult(mmtbx.HydrogenPositionsElectron)
	result.Values.MolProbityScore = nil
	result.Values.RotamerOutliersPercent = nil
	result.Unavailable = map[string]string{
		mmtbx.MolProbityValueScore:           "no_rotamer_residues",
		mmtbx.MolProbityValueRotamerOutliers: "no_rotamer_residues",
	}
	return result
}

func rsccResult() mmtbx.RSCCResult {
	value := 0.9666
	parameters := &mmtbx.RSCCParameters{Metric: "CC_mask", MapType: "2mFo-DFc"}
	return mmtbx.RSCCResult{
		Status:     mmtbx.RSCCStatusOK,
		Value:      &value,
		Software:   mmtbx.Software{Name: "cctbx", Version: modelcomputationtest.PinnedVersion},
		Script:     mmtbx.Script{Name: mmtbx.RSCCScript, Version: "1", SHA256: strings.Repeat("c", 64)},
		Parameters: parameters,
		PerResidue: &mmtbx.RSCCPerResidue{},
		Report:     []byte(`{"status":"ok","value":0.9666}`),
		Command:    "/opt/conda/bin/python /app/mmtbx/model_rscc.py --model model.cif --data structure_factors.cif",
	}
}

// noResidueRows is a database where no model file has residue rows yet.
type noResidueRows struct{}

func (noResidueRows) Get(context.Context, uuid.UUID, residuevalues.Producer) (*models.ResidueValueSet, error) {
	return nil, db.ErrResidueValueSetNotFound
}

func testConfig(t *testing.T) modelcomputation.Config {
	t.Helper()
	return modelcomputation.Config{
		ClaimFor: time.Hour, FileTimeout: time.Minute, MaxWritesPerSecond: 2,
		MMTBX: mmtbx.Config{Timeout: 20 * time.Minute}, WorkDir: t.TempDir(),
	}
}

type testJob struct {
	job        *modelcomputation.Job
	queue      *modelcomputationtest.Queue
	rsccQueue  *modelcomputationtest.Queue
	files      *modelcomputationtest.Files
	scorer     *fakeScorer
	targets    *fakeTargets
	writer     *modelcomputationtest.Writer
	molProbity *jobs.MolProbity
}

func newFakes(t *testing.T) testJob {
	t.Helper()
	test := testJob{
		queue:     modelcomputationtest.NewQueue(),
		rsccQueue: modelcomputationtest.NewQueue(),
		files:     modelcomputationtest.NewFiles(),
		scorer: &fakeScorer{
			Checker: modelcomputationtest.Checker{Version: modelcomputationtest.PinnedVersion},
			result:  okResult(mmtbx.HydrogenPositionsElectron),
			rscc:    rsccResult(),
		},
		targets: &fakeTargets{targets: map[uuid.UUID]models.MolProbityTarget{}},
		writer: &modelcomputationtest.Writer{
			Outcome: revisions.ComputedOutcome{Status: revisions.ComputedWritten, RevisionID: uuid.New()},
		},
	}
	molProbity, err := jobs.NewMolProbity(test.scorer, test.targets, software)
	require.NoError(t, err)
	test.molProbity = molProbity
	return test
}

// newTestJob is a job with the MolProbity calculator alone.
func newTestJob(t *testing.T) testJob {
	t.Helper()
	test := newFakes(t)
	job, err := modelcomputation.NewJob(
		[]modelcomputation.Calculator{{Computation: test.molProbity, Queue: test.queue}},
		test.scorer, test.files, test.writer, testConfig(t), slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	job.SetClock(func() time.Time { return testNow })
	test.job = job
	return test
}

// newModelRSCCJob is the model-rscc job with MolProbity switched on: the RSCC calculator first.
func newModelRSCCJob(t *testing.T) testJob {
	t.Helper()
	test := newFakes(t)
	job, err := jobs.NewModelRSCCJob(test.rsccQueue, test.files, test.scorer, noResidueRows{}, test.writer, testConfig(t),
		slog.New(slog.DiscardHandler), modelcomputation.Calculator{Computation: test.molProbity, Queue: test.queue})
	require.NoError(t, err)
	job.SetClock(func() time.Time { return testNow })
	test.job = job
	return test
}

// modelClaim is a claimed X-ray model of the given type, whose gzipped mmCIF file is in our bucket
// and whose active revision holds score and clashscore.
func (test testJob) modelClaim(t *testing.T, modelType string, score *models.HeldMetric, clashscore *models.HeldMetric) models.ModelComputationClaim {
	t.Helper()
	modelID := "dpdb_model_" + uuid.NewString()[:8]
	key := "entry/models/" + modelID + "/model.cif.gz"
	test.files.Objects[key] = modelcomputationtest.Gzipped(t, modelCIF)
	revisionID := uuid.New()
	target := models.MolProbityTarget{MolProbityScore: score, Clashscore: clashscore}
	if modelType != "" {
		target.ModelType = &modelType
	}
	test.targets.targets[revisionID] = target
	return models.ModelComputationClaim{
		ModelID:      modelID,
		Kind:         models.ModelComputationKindMolProbity,
		ClaimID:      uuid.New(),
		Attempts:     1,
		QueuedFileID: uuid.New(),
		EntryID:      "dpdb_entry",
		EntryActive:  true,
		ModelActive:  true,
		Method:       new(string(models.StructureMethodXRayCrystallography)),
		RevisionID:   &revisionID,
		ModelFile: &models.ComputationFile{
			ArtifactID: uuid.New(),
			Name:       "model.cif.gz",
			Format:     new("mmcif"),
			URI:        new(modelcomputationtest.BucketURL + key),
		},
	}
}

// claim queues modelClaim's model in the MolProbity queue.
func (test testJob) claim(t *testing.T, modelType string, score *models.HeldMetric, clashscore *models.HeldMetric) models.ModelComputationClaim {
	t.Helper()
	claim := test.modelClaim(t, modelType, score, clashscore)
	test.queue.Claims = append(test.queue.Claims, claim)
	return claim
}

// elsewhere is a value the calculator did not make: an archive's, a depositor's, an upload's.
func elsewhere() *models.HeldMetric {
	return &models.HeldMetric{ID: uuid.New(), Kept: true}
}

// ownCurrent is the calculator's own value from the pinned software and the current file.
func ownCurrent() *models.HeldMetric {
	return &models.HeldMetric{ID: uuid.New(), Ours: true, Kept: true}
}

// ownStale is the calculator's own value from another coordinate file or cctbx version.
func ownStale() *models.HeldMetric {
	return &models.HeldMetric{ID: uuid.New(), Ours: true, Kept: false}
}

func (test testJob) onlyChange(t *testing.T) revisions.ComputedChange {
	t.Helper()
	require.Len(t, test.writer.Changes, 1)
	return test.writer.Changes[0]
}

func writtenKeys(change revisions.ComputedChange) []models.MetricKey {
	keys := make([]models.MetricKey, 0, len(change.Metrics))
	for _, metric := range change.Metrics {
		keys = append(keys, metric.Key)
	}
	return keys
}

func Test_should_write_both_values_with_their_run_and_report_when_a_model_that_is_not_an_archive_model_has_neither(t *testing.T) {
	// given
	test := newTestJob(t)
	claim := test.claim(t, "Multiconformer", nil, nil)

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, "model.cif", test.scorer.modelFile)
	assert.Equal(t, modelCIF, test.scorer.modelBytes, "the script reads the unzipped file")
	assert.Equal(t, mmtbx.HydrogenPositionsElectron, test.scorer.positions)
	assert.Equal(t, mmtbx.MolProbityModeWholeModel, test.scorer.mode)
	assert.Equal(t, []models.ComputationSoftware{software}, test.targets.software, "the job reads the values for its pinned cctbx")
	change := test.onlyChange(t)
	assert.Equal(t, claim.EntryID, change.EntryID)
	assert.Equal(t, claim.ModelID, change.ModelID)
	assert.Equal(t, *claim.RevisionID, change.BaseRevisionID)
	assert.Equal(t,
		"Added MolProbity score and clashscore with cctbx 2026.10 (Reduce and Probe, electron hydrogen positions)",
		change.ChangeSummary)
	assert.Equal(t, []revisions.ComputedMetric{
		{Key: models.MetricKeyMolProbityScore, Value: score4QO4, RunRef: molProbityRunRef},
		{Key: models.MetricKeyClashscore, Value: clashscore4QO4, RunRef: molProbityRunRef},
	}, change.Metrics)
	require.Len(t, change.Runs, 1)
	run := change.Runs[0]
	assert.Equal(t, molProbityRunRef, run.Ref)
	assert.Equal(t, models.MolProbityRunName, run.Name)
	assert.Equal(t, "cctbx", run.SoftwareName)
	assert.Equal(t, "2026.10", run.SoftwareVersion)
	assert.Equal(t, molProbityCommand, run.Command)
	assert.Equal(t, testNow, run.StartedAt)
	assert.Equal(t, []uuid.UUID{claim.ModelFile.ArtifactID}, run.Inputs)
	assert.Equal(t, "electron", run.Parameters["hydrogen_positions"])
	assert.Equal(t, map[string]any{"name": "molprobity.py", "version": "1", "sha256": strings.Repeat("c", 64)},
		run.Parameters["script"])
	require.Len(t, run.Outputs, 1)
	assert.Equal(t, molProbityReport, run.Outputs[0].Name)
	finished := test.queue.Finished[claim.ModelID]
	assert.Equal(t, models.ModelComputationStatusDone, finished.Status)
	assert.Equal(t, test.writer.Outcome.RevisionID, *finished.ModelRevisionID)
	assert.Empty(t, finished.Detail)
}

func Test_should_write_the_members_means_and_say_how_they_were_combined_when_an_ensemble_is_scored(t *testing.T) {
	// given
	test := newTestJob(t)
	test.scorer.result = ensembleResult()
	claim := test.claim(t, "Ensemble", nil, nil)

	// when
	err := test.job.Run(context.Background())

	// then: the script scored each member, and the change holds the means with the weighting
	require.NoError(t, err)
	assert.Equal(t, mmtbx.MolProbityModePerMember, test.scorer.mode)
	change := test.onlyChange(t)
	assert.Equal(t, []revisions.ComputedMetric{
		{Key: models.MetricKeyMolProbityScore, Value: 2.25, RunRef: molProbityRunRef},
		{Key: models.MetricKeyClashscore, Value: 12.5, RunRef: molProbityRunRef},
	}, change.Metrics)
	assert.Equal(t, "Added MolProbity score and clashscore with cctbx 2026.10 "+
		"(Reduce and Probe, electron hydrogen positions; mean over 3 members, equal weights)", change.ChangeSummary)
	require.Len(t, change.Runs, 1)
	assert.Equal(t, map[string]any{
		"members":          float64(3),
		"aggregation":      "mean over 3 members, equal weights",
		"member_occupancy": "a member whose atoms share one occupancy is scored at occupancy 1",
		"spread":           "population standard deviation over the members (divides by N)",
	}, change.Runs[0].Parameters["ensemble"])
	assert.Equal(t, models.ModelComputationStatusDone, test.queue.Finished[claim.ModelID].Status)
}

func Test_should_write_only_the_score_when_the_model_is_an_archive_model(t *testing.T) {
	cases := map[string]struct {
		modelType  string
		origin     string
		clashscore *models.HeldMetric
	}{
		"deposited, no clashscore":      {modelType: "Deposited"},
		"deposited, archive clash":      {modelType: "Deposited", clashscore: elsewhere()},
		"archive origin, other type":    {modelType: "Multiconformer", origin: "archive"},
		"deposited, own old clashscore": {modelType: "Deposited", clashscore: ownStale()},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			test := newTestJob(t)
			claim := test.claim(t, testCase.modelType, nil, testCase.clashscore)
			if testCase.origin != "" {
				target := test.targets.targets[*claim.RevisionID]
				target.Origin = &testCase.origin
				test.targets.targets[*claim.RevisionID] = target
			}

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			change := test.onlyChange(t)
			assert.Equal(t, []models.MetricKey{models.MetricKeyMolProbityScore}, writtenKeys(change))
			assert.Equal(t, "Added MolProbity score with cctbx 2026.10 (Reduce and Probe, electron hydrogen positions)",
				change.ChangeSummary)
		})
	}
}

func Test_should_keep_a_value_from_elsewhere_and_replace_only_the_calculators_own_stale_values_when_molprobity_scores_a_model(t *testing.T) {
	cases := map[string]struct {
		score      *models.HeldMetric
		clashscore *models.HeldMetric
		written    []models.MetricKey
		summary    string
	}{
		"clashscore from elsewhere": {
			clashscore: elsewhere(),
			written:    []models.MetricKey{models.MetricKeyMolProbityScore},
			summary:    "Added MolProbity score with cctbx 2026.10 (Reduce and Probe, electron hydrogen positions)",
		},
		"score from elsewhere, own stale clashscore": {
			score:      elsewhere(),
			clashscore: ownStale(),
			written:    []models.MetricKey{models.MetricKeyClashscore},
			summary:    "Recomputed clashscore with cctbx 2026.10 (Reduce and Probe, electron hydrogen positions)",
		},
		"own stale values": {
			score:      ownStale(),
			clashscore: ownStale(),
			written:    []models.MetricKey{models.MetricKeyMolProbityScore, models.MetricKeyClashscore},
			summary: "Recomputed MolProbity score and clashscore with cctbx 2026.10 " +
				"(Reduce and Probe, electron hydrogen positions)",
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			test := newTestJob(t)
			test.claim(t, "Multiconformer", testCase.score, testCase.clashscore)

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			change := test.onlyChange(t)
			assert.Equal(t, testCase.summary, change.ChangeSummary)
			held := map[models.MetricKey]*models.HeldMetric{
				models.MetricKeyMolProbityScore: testCase.score,
				models.MetricKeyClashscore:      testCase.clashscore,
			}
			for _, metric := range change.Metrics {
				if previous := held[metric.Key]; previous != nil {
					assert.Equal(t, &previous.ID, metric.Replaces, "the write replaces the value the job saw")
				} else {
					assert.Nil(t, metric.Replaces)
				}
			}
			assert.Equal(t, testCase.written, writtenKeys(change))
		})
	}
}

func Test_should_score_again_and_replace_only_the_calculators_own_values_when_the_row_is_set_to_rescore(t *testing.T) {
	// given
	test := newTestJob(t)
	ownScore := ownCurrent()
	claim := test.claim(t, "Multiconformer", ownScore, elsewhere())
	claim.Rescore = true
	test.queue.Claims = []models.ModelComputationClaim{claim}

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	change := test.onlyChange(t)
	assert.Equal(t, []revisions.ComputedMetric{
		{Key: models.MetricKeyMolProbityScore, Value: score4QO4, RunRef: molProbityRunRef, Replaces: &ownScore.ID},
	}, change.Metrics, "the clashscore from elsewhere stays")
}

func Test_should_finish_the_row_done_without_scoring_when_the_model_has_the_values_the_calculator_keeps(t *testing.T) {
	cases := map[string]struct {
		modelType  string
		score      *models.HeldMetric
		clashscore *models.HeldMetric
	}{
		"both kept":                         {modelType: "Multiconformer", score: ownCurrent(), clashscore: elsewhere()},
		"archive model with a kept score":   {modelType: "Deposited", score: ownCurrent()},
		"own current values, not rescoring": {modelType: "Multiconformer", score: ownCurrent(), clashscore: ownCurrent()},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			test := newTestJob(t)
			claim := test.claim(t, testCase.modelType, testCase.score, testCase.clashscore)

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			assert.Zero(t, test.scorer.calls)
			assert.Empty(t, test.writer.Changes)
			finished := test.queue.Finished[claim.ModelID]
			assert.Equal(t, models.ModelComputationStatusDone, finished.Status)
			assert.Equal(t, claim.RevisionID, finished.ModelRevisionID)
		})
	}
}

func Test_should_write_the_values_there_are_and_say_why_the_others_are_missing_when_a_model_cannot_have_a_score(t *testing.T) {
	// given
	test := newTestJob(t)
	test.scorer.result = partialResult()
	partial := test.claim(t, "Multiconformer", nil, nil)
	nothingDue := test.claim(t, "Multiconformer", nil, elsewhere())

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	change := test.onlyChange(t)
	assert.Equal(t, []revisions.ComputedMetric{{Key: models.MetricKeyClashscore, Value: clashscore4QO4, RunRef: molProbityRunRef}},
		change.Metrics)
	done := test.queue.Finished[partial.ModelID]
	assert.Equal(t, models.ModelComputationStatusDone, done.Status)
	assert.Equal(t, "molprobity_score: no_rotamer_residues", done.Detail)
	noValue := test.queue.Finished[nothingDue.ModelID]
	assert.Equal(t, models.ModelComputationStatusNoValue, noValue.Status)
	assert.Equal(t, "no_rotamer_residues", noValue.Reason)
}

func Test_should_record_no_value_without_running_the_script_when_the_model_is_not_scored(t *testing.T) {
	cases := map[string]struct {
		modelType string
		method    *string
		change    func(*models.ModelComputationClaim)
		reason    string
	}{
		"unknown model type": {modelType: "Docked", reason: "unknown_model_type"},
		"NMR":                {modelType: "Deposited", method: new("SOLUTION NMR"), reason: "unsupported_method"},
		"entry not active": {modelType: "Deposited", reason: modelcomputation.ReasonEntryNotActive,
			change: func(claim *models.ModelComputationClaim) { claim.EntryActive = false }},
		"no coordinate file": {modelType: "Deposited", reason: modelcomputation.ReasonNoModelFile,
			change: func(claim *models.ModelComputationClaim) { claim.ModelFile = nil }},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			test := newTestJob(t)
			claim := test.claim(t, testCase.modelType, nil, nil)
			if testCase.method != nil {
				claim.Method = testCase.method
			}
			if testCase.change != nil {
				testCase.change(&claim)
			}
			test.queue.Claims = []models.ModelComputationClaim{claim}

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			assert.Zero(t, test.scorer.calls)
			finished := test.queue.Finished[claim.ModelID]
			assert.Equal(t, models.ModelComputationStatusNoValue, finished.Status)
			assert.Equal(t, testCase.reason, finished.Reason)
		})
	}
}

func Test_should_put_hydrogens_where_the_method_measures_them_when_the_entry_states_its_method(t *testing.T) {
	cases := map[string]struct {
		method    *string
		positions mmtbx.HydrogenPositions
	}{
		"X-ray":                    {method: new(string(models.StructureMethodXRayCrystallography)), positions: mmtbx.HydrogenPositionsElectron},
		"cryo-EM":                  {method: new(string(models.StructureMethodCryoEM)), positions: mmtbx.HydrogenPositionsElectron},
		"electron crystallography": {method: new("ELECTRON CRYSTALLOGRAPHY"), positions: mmtbx.HydrogenPositionsElectron},
		"neutron diffraction":      {method: new("NEUTRON DIFFRACTION"), positions: mmtbx.HydrogenPositionsNuclear},
		"no method stated":         {positions: mmtbx.HydrogenPositionsElectron},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			test := newTestJob(t)
			test.scorer.result = okResult(testCase.positions)
			claim := test.claim(t, "", nil, nil)
			claim.Method = testCase.method
			test.queue.Claims = []models.ModelComputationClaim{claim}

			// when
			err := test.job.Run(context.Background())

			// then
			require.NoError(t, err)
			assert.Equal(t, testCase.positions, test.scorer.positions)
			assert.Contains(t, test.onlyChange(t).ChangeSummary, string(testCase.positions)+" hydrogen positions")
		})
	}
}

func Test_should_record_the_scripts_reason_when_the_script_gives_no_value(t *testing.T) {
	// given
	test := newTestJob(t)
	noValue := test.claim(t, "Deposited", nil, nil)
	test.scorer.result = mmtbx.MolProbityResult{
		Status: mmtbx.MolProbityStatusNoValue, Reason: "multiple_models", Detail: "2 MODEL records",
	}

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Empty(t, test.writer.Changes)
	finished := test.queue.Finished[noValue.ModelID]
	assert.Equal(t, models.ModelComputationStatusNoValue, finished.Status)
	assert.Equal(t, "multiple_models", finished.Reason)
	assert.Equal(t, "2 MODEL records", finished.Detail)
}

func Test_should_fail_the_row_on_a_timeout_and_stop_the_run_when_the_image_or_database_fails(t *testing.T) {
	// given
	timedOut := newTestJob(t)
	timedOutClaim := timedOut.claim(t, "Deposited", nil, nil)
	timedOut.scorer.err = mmtbx.ErrTimeout
	otherImage := newTestJob(t)
	otherImage.claim(t, "Deposited", nil, nil)
	otherImage.scorer.err = mmtbx.ErrVersion
	brokenDB := newTestJob(t)
	brokenDB.claim(t, "Deposited", nil, nil)
	brokenDB.targets.err = errors.New("connection refused")

	// when
	timedOutErr := timedOut.job.Run(context.Background())
	otherImageErr := otherImage.job.Run(context.Background())
	brokenDBErr := brokenDB.job.Run(context.Background())

	// then
	require.NoError(t, timedOutErr)
	assert.Equal(t, models.ModelComputationStatusFailed, timedOut.queue.Finished[timedOutClaim.ModelID].Status)
	assert.Equal(t, modelcomputation.ReasonTimeout, timedOut.queue.Finished[timedOutClaim.ModelID].Reason)
	require.ErrorIs(t, otherImageErr, mmtbx.ErrVersion)
	require.Error(t, brokenDBErr)
	assert.Contains(t, brokenDBErr.Error(), "connection refused")
}

func Test_should_write_the_rscc_and_the_molprobity_values_in_one_revision_when_the_model_is_due_for_both(t *testing.T) {
	// given
	test := newModelRSCCJob(t)
	molProbityClaim := test.modelClaim(t, "Multiconformer", nil, nil)
	test.queue.ModelClaims[molProbityClaim.ModelID] = molProbityClaim
	rsccClaim := molProbityClaim
	rsccClaim.Kind = models.ModelComputationKindRSCC
	rsccClaim.ClaimID = uuid.New()
	rsccClaim.DataFile = &models.ComputationFile{
		ArtifactID: uuid.New(),
		Name:       "4QO4-sf.cif",
		URI:        new("https://files.rcsb.org/download/4QO4-sf.cif"),
		CopyStatus: new(models.CopyStatusCopied),
		StoredURI:  new(modelcomputationtest.BucketURL + "entry/artifacts/copy/4qo4-sf.cif"),
	}
	test.files.Objects["entry/artifacts/copy/4qo4-sf.cif"] = []byte("data_r4qo4sf\n_refln.index_h 1\n")
	test.rsccQueue.Claims = []models.ModelComputationClaim{rsccClaim}

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	change := test.onlyChange(t)
	assert.Equal(t, *molProbityClaim.RevisionID, change.BaseRevisionID)
	assert.Equal(t, "Added whole-model RSCC (CC_mask) computed with cctbx 2026.10; "+
		"added MolProbity score and clashscore with cctbx 2026.10 (Reduce and Probe, electron hydrogen positions)",
		change.ChangeSummary)
	assert.Equal(t, []models.MetricKey{models.MetricKeyRSCC, models.MetricKeyMolProbityScore, models.MetricKeyClashscore},
		writtenKeys(change))
	require.Len(t, change.Runs, 2)
	assert.Equal(t, "rscc", change.Runs[0].Ref)
	assert.Equal(t, molProbityRunRef, change.Runs[1].Ref)
	for queue, claim := range map[*modelcomputationtest.Queue]models.ModelComputationClaim{
		test.rsccQueue: rsccClaim, test.queue: molProbityClaim,
	} {
		finished := queue.Finished[claim.ModelID]
		assert.Equal(t, models.ModelComputationStatusDone, finished.Status, claim.Kind)
		assert.Equal(t, test.writer.Outcome.RevisionID, *finished.ModelRevisionID, claim.Kind)
	}
}

func Test_should_refuse_the_calculator_when_its_scorer_targets_or_software_are_missing(t *testing.T) {
	// given
	scorer, targets := &fakeScorer{}, &fakeTargets{}

	// when
	_, noScorer := jobs.NewMolProbity(nil, targets, software)
	_, noTargets := jobs.NewMolProbity(scorer, nil, software)
	_, noSoftware := jobs.NewMolProbity(scorer, targets, models.ComputationSoftware{})

	// then
	require.Error(t, noScorer)
	require.Error(t, noTargets)
	require.Error(t, noSoftware)
}
