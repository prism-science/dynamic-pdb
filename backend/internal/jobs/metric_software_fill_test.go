package jobs

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/services/cdn"
	"dynamic-pdb/lib/cif"
)

// phenixPDBFile is a PHENIX-refined PDB-format model file: the header the fill reads, then
// coordinates.
func phenixPDBFile(program string, rWork string, rFree string, clashscore string, ramachandran string) string {
	return "REMARK   3\n" +
		"REMARK   3 REFINEMENT.\n" +
		"REMARK   3   PROGRAM     : " + program + "\n" +
		"REMARK   3   R VALUE            (WORKING SET) : " + rWork + "\n" +
		"REMARK   3   FREE R VALUE                     : " + rFree + "\n" +
		"REMARK   3  MOLPROBITY STATISTICS.\n" +
		"REMARK   3    ALL-ATOM CLASHSCORE : " + clashscore + "\n" +
		"REMARK   3    RAMACHANDRAN PLOT:\n" +
		"REMARK   3      OUTLIERS : " + ramachandran + " %\n" +
		"REMARK   3    ROTAMER:\n" +
		"REMARK   3      OUTLIERS :  9.99 %\n" +
		"CRYST1   57.195   58.130   69.120  90.00 112.81  90.00 P 1 21 1\n" +
		"ATOM      1  N   ALA A   1      11.104  13.207   9.447  1.00 20.00           N\n" +
		"END\n"
}

// qFitMMCIFFile is a qFit model file that PHENIX refined.
func qFitMMCIFFile(rWork string, rFree string) string {
	return "data_model_qFit\n" +
		"_refine.ls_R_factor_R_work        " + rWork + "\n" +
		"_refine.ls_R_factor_R_free        " + rFree + "\n" +
		"loop_\n_software.name\n_software.version\n_software.classification\n" +
		"Phenix 2.0_5824 refinement\n\n" +
		"loop_\n_atom_site.group_PDB\n_atom_site.type_symbol\nATOM N\n"
}

// headFiles serves the heads of the files stored at their artifact URIs, as the bucket does.
type headFiles struct {
	mu     sync.Mutex
	files  map[string]string
	failed map[string]error
	reads  map[string][]int64
}

func newHeadFiles() *headFiles {
	return &headFiles{files: map[string]string{}, failed: map[string]error{}, reads: map[string][]int64{}}
}

func (h *headFiles) ReadArtifactHead(_ context.Context, _ string, objectURL string, limit int64) (cdn.ObjectHead, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads[objectURL] = append(h.reads[objectURL], limit)
	if err := h.failed[objectURL]; err != nil {
		return cdn.ObjectHead{}, err
	}
	contents, ok := h.files[objectURL]
	if !ok {
		return cdn.ObjectHead{}, cdn.ErrObjectNotFound
	}
	data := contents[:min(int64(len(contents)), limit)]
	return cdn.ObjectHead{Data: []byte(data), TotalSize: int64(len(contents))}, nil
}

func (h *headFiles) readsOf(objectURL string) []int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads[objectURL]
}

// metricSoftwareFixture is a schema with every migration applied, the application repositories
// on it, and files served by their URI.
type metricSoftwareFixture struct {
	database *db.DB
	raw      *sqlx.DB
	userID   uuid.UUID
	files    *headFiles
	logs     *bytes.Buffer
}

func newMetricSoftwareFixture(t *testing.T) *metricSoftwareFixture {
	t.Helper()
	rederive := newRederiveFixture(t)
	return &metricSoftwareFixture{
		database: rederive.database,
		raw:      rederive.raw,
		userID:   rederive.userID,
		files:    newHeadFiles(),
		logs:     &bytes.Buffer{},
	}
}

func (f *metricSoftwareFixture) run(t *testing.T, cfg MetricSoftwareFillConfig) string {
	t.Helper()
	if cfg.Rate == 0 {
		cfg.Rate = 1000
	}
	if cfg.Concurrency == 0 {
		cfg.Concurrency = 2
	}
	if cfg.PageSize == 0 {
		cfg.PageSize = 2
	}
	f.logs.Reset()
	job, err := NewMetricSoftwareFillJob(f.database, f.files, cfg, slog.New(slog.NewTextHandler(f.logs, nil)))
	require.NoError(t, err)
	require.NoError(t, job.Run(context.Background()))
	return f.logs.String()
}

// seededRun is the software of one run a seeded model links.
type seededRun struct {
	name    string
	version string
}

// seededComputedModel is a model with an active revision, as an upload stores it: its primary
// file, its runs, and metrics that name neither their software nor their run. A model seeded
// with no format has no primary file.
type seededComputedModel struct {
	modelID string
	uri     string
	metrics map[models.MetricKey]uuid.UUID
}

func (f *metricSoftwareFixture) seedModel(
	t *testing.T,
	metadata string,
	format string,
	contents string,
	runs []seededRun,
	metrics map[models.MetricKey]float64,
) seededComputedModel {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	entryID, modelID := "entry-"+uuid.NewString(), "model-"+uuid.NewString()
	revisionID, artifactID := uuid.New(), uuid.New()
	uri := fmt.Sprintf("https://files.example.org/%s/models/%s/artifacts/%s/model.%s", entryID, modelID, artifactID, format)
	seeded := seededComputedModel{modelID: modelID, uri: uri, metrics: map[models.MetricKey]uuid.UUID{}}
	transaction, err := f.raw.BeginTxx(ctx, nil)
	require.NoError(t, err)
	exec := func(query string, args ...any) {
		_, execErr := transaction.ExecContext(ctx, query, args...)
		require.NoError(t, execErr, query)
	}
	exec(`insert into entries(id, state, created_by, created_at) values ($1, 'active', $2, $3)`, entryID, f.userID, now)
	exec(`insert into entry_revisions(id, entry_id, revision_number, state, entry_state, published_at, title,
	        metadata, created_by, created_at, updated_at)
	      values ($1, $2, 1, 'active', 'active', $3, 'fill test entry', '{}'::jsonb, $4, $3, $3)`,
		uuid.New(), entryID, now, f.userID)
	exec(`insert into models(id, entry_id, state, created_by, created_at) values ($1, $2, 'active', $3, $4)`,
		modelID, entryID, f.userID, now)
	var primaryArtifactID *uuid.UUID
	if format != "" {
		primaryArtifactID = &artifactID
		exec(`insert into artifacts(id, name, level, uri, format, metadata, created_by, created_at, type)
		      values ($1, 'model file', 'L2', $2, $3, '{}'::jsonb, $4, $5, 'model')`, artifactID, uri, format, f.userID, now)
	}
	exec(`insert into model_revisions(id, model_id, revision_number, state, model_state, published_at, title,
	        metadata, primary_artifact_id, created_by, created_at, updated_at)
	      values ($1, $2, 1, 'pending', 'active', $3, 'fill test model', $4::jsonb, $5, $6, $3, $3)`,
		revisionID, modelID, now, metadata, primaryArtifactID, f.userID)
	if format != "" {
		exec(`insert into model_revision_artifacts(model_revision_id, artifact_id) values ($1, $2)`, revisionID, artifactID)
	}
	for _, run := range runs {
		runID := uuid.New()
		exec(`insert into runs(id, name, software_name, software_version, parameters, metadata, created_by, created_at, updated_at)
		      values ($1, 'refinement', $2, $3, '{}'::jsonb, '{}'::jsonb, $4, $5, $5)`, runID, run.name, run.version, f.userID, now)
		exec(`insert into model_revision_runs(model_revision_id, run_id) values ($1, $2)`, revisionID, runID)
	}
	for key, value := range metrics {
		metricID := uuid.New()
		exec(`insert into metrics(id, key, value, created_at) values ($1, $2, $3, $4)`, metricID, string(key), value, now)
		exec(`insert into model_revision_metrics(model_revision_id, metric_id) values ($1, $2)`, revisionID, metricID)
		seeded.metrics[key] = metricID
	}
	exec(`update model_revisions set state = 'active' where id = $1`, revisionID)
	require.NoError(t, transaction.Commit())
	f.files.files[uri] = contents
	return seeded
}

// software returns a metric's software name and version, "-" for none.
func (f *metricSoftwareFixture) software(t *testing.T, metricID uuid.UUID) string {
	t.Helper()
	var name, version *string
	require.NoError(t, f.raw.QueryRow(`select software_name, software_version from metrics where id = $1`, metricID).
		Scan(&name, &version))
	return optionalOrDash(name) + " " + optionalOrDash(version)
}

func optionalOrDash(value *string) string {
	if value == nil {
		return "-"
	}
	return *value
}

var allFourMetrics = map[models.MetricKey]float64{
	models.MetricKeyRWork:                0.1578,
	models.MetricKeyRFree:                0.1803,
	models.MetricKeyClashscore:           4.82,
	models.MetricKeyRamachandranOutliers: 0.22,
}

func Test_should_fill_only_the_metrics_their_file_proves_when_a_run_applies_after_a_dry_run(t *testing.T) {
	// given: models of every case.
	f := newMetricSoftwareFixture(t)
	rerefined := f.seedModel(t, `{"model_type": "Multiconformer"}`, "pdb",
		phenixPDBFile("PHENIX (2.0_5824: ???)", "0.1578", "0.1803", "4.82", "0.22"),
		[]seededRun{{"PHENIX", "2.0_5824"}}, allFourMetrics)
	qFit := f.seedModel(t, `{"model_type": "Multiconformer"}`, "cif", qFitMMCIFFile("0.15980", "0.1803"),
		[]seededRun{{"Phenix", "2.0_5824"}},
		map[models.MetricKey]float64{models.MetricKeyRWork: 0.1598, models.MetricKeyRFree: 0.1803})
	ensemble := f.seedModel(t, `{"model_type": "Ensemble"}`, "pdb",
		phenixPDBFile("PHENIX (phenix.ensemble_refinement: dev_5366)", "0.1612", "0.1921", "NULL", "NULL"),
		[]seededRun{{"PHENIX", "phenix.ensemble_refinement"}},
		map[models.MetricKey]float64{models.MetricKeyRWork: 0.1612, models.MetricKeyRFree: 0.1921})
	otherProgram := f.seedModel(t, `{"model_type": "Multiconformer"}`, "pdb",
		phenixPDBFile("REFMAC (5.8.0258)", "0.1578", "0.1803", "4.82", "0.22"),
		[]seededRun{{"PHENIX", "2.0_5824"}}, map[models.MetricKey]float64{models.MetricKeyRWork: 0.1578})
	otherValues := f.seedModel(t, `{"model_type": "Ensemble"}`, "pdb",
		phenixPDBFile("PHENIX (2.0_5824: ???)", "0.1500", "0.1803", "4.82", "0.22"),
		[]seededRun{{"PHENIX", "2.0_5824"}},
		map[models.MetricKey]float64{models.MetricKeyRWork: 0.1578, models.MetricKeyRFree: 0.1803, models.MetricKeyMolProbityScore: 1.2})
	twoRuns := f.seedModel(t, `{"model_type": "Multiconformer"}`, "pdb",
		phenixPDBFile("PHENIX (2.0_5824: ???)", "0.1578", "0.1803", "4.82", "0.22"),
		[]seededRun{{"PHENIX", "2.0_5824"}, {"qFit", "3.0"}}, map[models.MetricKey]float64{models.MetricKeyRWork: 0.1578})
	unreadable := f.seedModel(t, `{"model_type": "Multiconformer"}`, "pdb", "",
		[]seededRun{{"PHENIX", "2.0_5824"}}, map[models.MetricKey]float64{models.MetricKeyRWork: 0.1578})
	f.files.failed[unreadable.uri] = errors.New("access denied")
	noFile := f.seedModel(t, `{"model_type": "Multiconformer"}`, "", "",
		[]seededRun{{"PHENIX", "2.0_5824"}}, map[models.MetricKey]float64{models.MetricKeyRWork: 0.1578})
	textFile := f.seedModel(t, `{"model_type": "Multiconformer"}`, "txt",
		phenixPDBFile("PHENIX (2.0_5824: ???)", "0.1578", "0.1803", "4.82", "0.22"),
		[]seededRun{{"PHENIX", "2.0_5824"}}, map[models.MetricKey]float64{models.MetricKeyRWork: 0.1578})
	deposited := f.seedModel(t, `{"model_type": "Deposited"}`, "pdb",
		phenixPDBFile("PHENIX (2.0_5824: ???)", "0.1578", "0.1803", "4.82", "0.22"),
		[]seededRun{{"PHENIX", "2.0_5824"}}, map[models.MetricKey]float64{models.MetricKeyRWork: 0.1578})

	// when: a dry run.
	dryRun := f.run(t, MetricSoftwareFillConfig{})

	// then: nothing is written; the report counts the metrics by outcome.
	assert.Equal(t, "- -", f.software(t, rerefined.metrics[models.MetricKeyRWork]))
	assert.Contains(t, dryRun, `msg="metric software fill finished" apply=false models=9 models_filled=4 filled=9 `)
	assert.Contains(t, dryRun, "no_single_run=1 no_file=1 format_unsupported=1 read_failed=1 header_not_found=0 "+
		"header_cut=0 program_mismatch=1 key_not_in_header=1 value_missing_in_file=0 value_differs=1 changed_meanwhile=0")
	assert.Contains(t, dryRun, `msg="metric software fill batch"`)

	// when: the run that applies.
	applied := f.run(t, MetricSoftwareFillConfig{Apply: true})

	// then: each proven metric names its file's program, and the version the file gives.
	assert.Contains(t, applied, "apply=true models=9 models_filled=4 filled=9 ")
	for _, key := range []models.MetricKey{models.MetricKeyRWork, models.MetricKeyRFree, models.MetricKeyClashscore,
		models.MetricKeyRamachandranOutliers} {
		assert.Equal(t, "PHENIX 2.0_5824", f.software(t, rerefined.metrics[key]), key)
	}
	assert.Equal(t, "Phenix 2.0_5824", f.software(t, qFit.metrics[models.MetricKeyRWork]))
	assert.Equal(t, "PHENIX dev_5366", f.software(t, ensemble.metrics[models.MetricKeyRFree]))
	assert.Equal(t, "- -", f.software(t, otherProgram.metrics[models.MetricKeyRWork]))
	assert.Equal(t, "- -", f.software(t, otherValues.metrics[models.MetricKeyRWork]))
	assert.Equal(t, "PHENIX 2.0_5824", f.software(t, otherValues.metrics[models.MetricKeyRFree]))
	assert.Equal(t, "- -", f.software(t, otherValues.metrics[models.MetricKeyMolProbityScore]))
	assert.Equal(t, "- -", f.software(t, twoRuns.metrics[models.MetricKeyRWork]))
	assert.Equal(t, "- -", f.software(t, unreadable.metrics[models.MetricKeyRWork]))
	assert.Equal(t, "- -", f.software(t, noFile.metrics[models.MetricKeyRWork]))
	assert.Equal(t, "- -", f.software(t, textFile.metrics[models.MetricKeyRWork]))
	assert.Equal(t, "- -", f.software(t, deposited.metrics[models.MetricKeyRWork]))
	assert.Empty(t, f.files.readsOf(twoRuns.uri), "a model without a single run is not read")
	assert.Empty(t, f.files.readsOf(textFile.uri), "a file in an unsupported format is not read")
	assert.Empty(t, f.files.readsOf(deposited.uri), "a Deposited model is not listed")

	// when: another run.
	again := f.run(t, MetricSoftwareFillConfig{Apply: true})

	// then: only the metrics left as they were are listed again, and none is filled.
	assert.Contains(t, again, "models=6 models_filled=0 filled=0 ")
}

func Test_should_keep_a_metric_that_names_its_software_when_its_model_has_others_that_do_not(t *testing.T) {
	// given
	f := newMetricSoftwareFixture(t)
	model := f.seedModel(t, `{"model_type": "Multiconformer"}`, "pdb",
		phenixPDBFile("PHENIX (2.0_5824: ???)", "0.1578", "0.1803", "4.82", "0.22"),
		[]seededRun{{"PHENIX", "2.0_5824"}}, allFourMetrics)
	_, err := f.raw.Exec(`update metrics set software_name = 'MolProbity', software_version = '4.5' where id = $1`,
		model.metrics[models.MetricKeyClashscore])
	require.NoError(t, err)

	// when
	logs := f.run(t, MetricSoftwareFillConfig{Apply: true})

	// then
	assert.Contains(t, logs, "models_filled=1 filled=3 ")
	assert.Equal(t, "MolProbity 4.5", f.software(t, model.metrics[models.MetricKeyClashscore]))
	assert.Equal(t, "PHENIX 2.0_5824", f.software(t, model.metrics[models.MetricKeyRWork]))
}

func Test_should_read_up_to_256_kB_when_the_header_goes_on_past_the_first_read(t *testing.T) {
	// given: 20 kB of remarks ahead of the refinement statistics.
	f := newMetricSoftwareFixture(t)
	padding := strings.Repeat("REMARK 300 A LONG HEADER LINE WRITTEN BY THE DEPOSITOR TO PAD THIS FILE OUT.\n", 260)
	model := f.seedModel(t, `{"model_type": "Multiconformer"}`, "pdb",
		padding+phenixPDBFile("PHENIX (2.0_5824: ???)", "0.1578", "0.1803", "4.82", "0.22"),
		[]seededRun{{"PHENIX", "2.0_5824"}}, map[models.MetricKey]float64{models.MetricKeyRWork: 0.1578})

	// when
	logs := f.run(t, MetricSoftwareFillConfig{Apply: true})

	// then
	assert.Contains(t, logs, "filled=1 ")
	assert.Equal(t, []int64{16 << 10, 256 << 10}, f.files.readsOf(model.uri))
	assert.Equal(t, "PHENIX 2.0_5824", f.software(t, model.metrics[models.MetricKeyRWork]))
}

func Test_should_report_the_format_unsupported_when_a_model_file_is_gzip_compressed(t *testing.T) {
	// given
	f := newMetricSoftwareFixture(t)
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, err := writer.Write([]byte(phenixPDBFile("PHENIX (2.0_5824: ???)", "0.1578", "0.1803", "4.82", "0.22")))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	model := f.seedModel(t, `{"model_type": "Multiconformer"}`, "pdb", compressed.String(),
		[]seededRun{{"PHENIX", "2.0_5824"}}, map[models.MetricKey]float64{models.MetricKeyRWork: 0.1578})

	// when
	logs := f.run(t, MetricSoftwareFillConfig{Apply: true})

	// then
	assert.Contains(t, logs, "models=1 models_filled=0 filled=0 ")
	assert.Contains(t, logs, "format_unsupported=1 ")
	assert.Equal(t, "- -", f.software(t, model.metrics[models.MetricKeyRWork]))
}

func Test_should_fill_at_most_limit_models_when_a_run_sets_a_limit(t *testing.T) {
	// given
	f := newMetricSoftwareFixture(t)
	file := phenixPDBFile("PHENIX (2.0_5824: ???)", "0.1578", "0.1803", "4.82", "0.22")
	for range 3 {
		f.seedModel(t, `{"model_type": "Multiconformer"}`, "pdb", file,
			[]seededRun{{"PHENIX", "2.0_5824"}}, map[models.MetricKey]float64{models.MetricKeyRWork: 0.1578})
	}

	// when
	limited := f.run(t, MetricSoftwareFillConfig{Apply: true, Limit: 2})
	rest := f.run(t, MetricSoftwareFillConfig{Apply: true})

	// then
	assert.Contains(t, limited, "models_filled=2 filled=2 ")
	assert.Contains(t, limited, "stopped_by=limit")
	assert.Contains(t, rest, "models=1 models_filled=1 filled=1 ")
}

func Test_should_refuse_a_second_run_when_another_run_holds_the_lock(t *testing.T) {
	// given
	f := newMetricSoftwareFixture(t)
	job, err := NewMetricSoftwareFillJob(f.database, f.files, MetricSoftwareFillConfig{Rate: 1, Concurrency: 1, PageSize: 1}, nil)
	require.NoError(t, err)

	// when
	var runErr error
	ran, lockErr := f.database.RunLocked(context.Background(), metricSoftwareFillLockName, func(ctx context.Context) error {
		runErr = job.Run(ctx)
		return nil
	})

	// then
	require.NoError(t, lockErr)
	assert.True(t, ran)
	require.Error(t, runErr)
	assert.Contains(t, runErr.Error(), "holds the lock")
}

func Test_should_refuse_a_config_when_a_setting_is_out_of_range(t *testing.T) {
	for name, cfg := range map[string]MetricSoftwareFillConfig{
		"negative limit": {Limit: -1, Rate: 1, Concurrency: 1, PageSize: 1},
		"no rate":        {Rate: 0, Concurrency: 1, PageSize: 1},
		"no concurrency": {Rate: 1, Concurrency: 0, PageSize: 1},
		"no page size":   {Rate: 1, Concurrency: 1, PageSize: 0},
	} {
		t.Run(name, func(t *testing.T) {
			// when
			err := cfg.validate()

			// then
			require.Error(t, err)
		})
	}
}

func Test_should_decide_each_metric_by_the_header_when_the_run_and_the_file_name_the_same_program(t *testing.T) {
	// given: the file says Phenix, the run PHENIX; the header has no version, the run has one.
	revision := db.MissingSoftwareRevision{RunCount: 1, RunSoftwareName: new("PHENIX"), RunSoftwareVersion: new("2.0_5824")}
	file := primaryFileSummary{summary: cif.RefinementSummary{
		Program:     cif.Program{Name: "Phenix"},
		RWork:       new(0.1578),
		RFree:       new(0.19),
		HeaderEnded: true,
	}}
	metrics := []models.Metric{
		{Key: models.MetricKeyRWork, Value: 0.1578},
		{Key: models.MetricKeyRFree, Value: 0.1803},
		{Key: models.MetricKeyClashscore, Value: 4.82},
		{Key: models.MetricKeyRSCC, Value: 0.9},
	}

	// when
	decisions, err := decideMetricSoftware(revision, file, metrics)

	// then
	require.NoError(t, err)
	assert.Equal(t, []metricSoftwareOutcome{softwareFilled, softwareValueDiffers, softwareValueMissing, softwareKeyNotInHeader},
		outcomesOf(decisions))
	assert.Equal(t, "Phenix", decisions[0].softwareName)
	assert.Equal(t, new("2.0_5824"), decisions[0].softwareVersion)
}

func Test_should_leave_every_metric_when_the_file_does_not_prove_the_run_program(t *testing.T) {
	metrics := []models.Metric{{Key: models.MetricKeyRWork, Value: 0.1578}, {Key: models.MetricKeyRFree, Value: 0.1803}}
	run := db.MissingSoftwareRevision{RunCount: 1, RunSoftwareName: new("PHENIX")}
	for name, testCase := range map[string]struct {
		revision db.MissingSoftwareRevision
		file     primaryFileSummary
		want     metricSoftwareOutcome
	}{
		"another program": {run, primaryFileSummary{summary: cif.RefinementSummary{
			Program: cif.Program{Name: "REFMAC"}, RWork: new(0.1578), HeaderEnded: true}}, softwareProgramMismatch},
		"a run without software": {db.MissingSoftwareRevision{RunCount: 1}, primaryFileSummary{summary: cif.RefinementSummary{
			Program: cif.Program{Name: "PHENIX"}, RWork: new(0.1578), HeaderEnded: true}}, softwareProgramMismatch},
		"no program in the whole header": {run, primaryFileSummary{summary: cif.RefinementSummary{
			RWork: new(0.1578), HeaderEnded: true}}, softwareHeaderNotFound},
		"no program in the part read": {run, primaryFileSummary{summary: cif.RefinementSummary{
			RWork: new(0.1578)}}, softwareHeaderCut},
		"a failed read": {run, primaryFileSummary{outcome: softwareReadFailed}, softwareReadFailed},
	} {
		t.Run(name, func(t *testing.T) {
			// when
			decisions, err := decideMetricSoftware(testCase.revision, testCase.file, metrics)

			// then
			require.NoError(t, err)
			assert.Equal(t, []metricSoftwareOutcome{testCase.want, testCase.want}, outcomesOf(decisions))
		})
	}
}

func Test_should_report_a_value_the_part_read_lacks_as_cut_when_the_header_goes_on(t *testing.T) {
	// given
	revision := db.MissingSoftwareRevision{RunCount: 1, RunSoftwareName: new("PHENIX")}
	file := primaryFileSummary{summary: cif.RefinementSummary{Program: cif.Program{Name: "PHENIX"}, RWork: new(0.1578)}}

	// when
	decisions, err := decideMetricSoftware(revision, file, []models.Metric{
		{Key: models.MetricKeyRWork, Value: 0.1578}, {Key: models.MetricKeyRFree, Value: 0.1803},
	})

	// then
	require.NoError(t, err)
	assert.Equal(t, []metricSoftwareOutcome{softwareFilled, softwareHeaderCut}, outcomesOf(decisions))
}

func Test_should_fail_when_a_metric_key_is_unknown(t *testing.T) {
	// when
	_, _, err := summaryValue(cif.RefinementSummary{}, models.MetricKey("b_factor"))

	// then
	require.Error(t, err)
}

func Test_should_report_a_metric_changed_meanwhile_when_its_value_changes_between_the_read_and_the_write(t *testing.T) {
	// given: a decision to fill r_work and r_free, then r_free gets another value.
	f := newMetricSoftwareFixture(t)
	model := f.seedModel(t, `{"model_type": "Multiconformer"}`, "pdb",
		phenixPDBFile("PHENIX (2.0_5824: ???)", "0.1578", "0.1803", "4.82", "0.22"),
		[]seededRun{{"PHENIX", "2.0_5824"}},
		map[models.MetricKey]float64{models.MetricKeyRWork: 0.1578, models.MetricKeyRFree: 0.1803})
	job, err := NewMetricSoftwareFillJob(f.database, f.files, MetricSoftwareFillConfig{Rate: 1, Concurrency: 1, PageSize: 1}, nil)
	require.NoError(t, err)
	decisions := []metricSoftwareDecision{
		{metric: models.Metric{ID: model.metrics[models.MetricKeyRWork], Key: models.MetricKeyRWork, Value: 0.1578},
			outcome: softwareFilled, softwareName: "PHENIX", softwareVersion: new("2.0_5824")},
		{metric: models.Metric{ID: model.metrics[models.MetricKeyRFree], Key: models.MetricKeyRFree, Value: 0.1803},
			outcome: softwareFilled, softwareName: "PHENIX", softwareVersion: new("2.0_5824")},
	}
	_, err = f.raw.Exec(`update metrics set value = 0.2 where id = $1`, model.metrics[models.MetricKeyRFree])
	require.NoError(t, err)

	// when
	err = job.fill(context.Background(), decisions)

	// then
	require.NoError(t, err)
	assert.Equal(t, []metricSoftwareOutcome{softwareFilled, softwareChangedMeanwhile}, outcomesOf(decisions))
	assert.Equal(t, "PHENIX 2.0_5824", f.software(t, model.metrics[models.MetricKeyRWork]))
	assert.Equal(t, "- -", f.software(t, model.metrics[models.MetricKeyRFree]))
}

func Test_should_take_the_run_version_only_when_it_reads_as_a_version_and_the_header_gives_none(t *testing.T) {
	headerWithoutVersion := cif.RefinementSummary{Program: cif.Program{Name: "PHENIX"}}
	for runVersion, want := range map[string]*string{
		"2.0_5824":                   new("2.0_5824"),
		"dev_5366":                   new("dev_5366"),
		"phenix.ensemble_refinement": nil,
		"???":                        nil,
	} {
		t.Run(runVersion, func(t *testing.T) {
			// given
			revision := db.MissingSoftwareRevision{RunCount: 1, RunSoftwareName: new("PHENIX"), RunSoftwareVersion: new(runVersion)}

			// when
			version := fillVersion(revision, headerWithoutVersion)

			// then
			assert.Equal(t, want, version)
		})
	}
}

func Test_should_space_file_reads_by_the_interval_when_reads_start_together(t *testing.T) {
	// given: a clock that stands still, so every wait sleeps until its slot.
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	var pauses []time.Duration
	pace := &pacer{
		interval: 100 * time.Millisecond,
		now:      func() time.Time { return now },
		sleep: func(_ context.Context, pause time.Duration) error {
			pauses = append(pauses, pause)
			return nil
		},
	}

	// when
	for range 3 {
		require.NoError(t, pace.wait(context.Background()))
	}

	// then
	assert.Equal(t, []time.Duration{0, 100 * time.Millisecond, 200 * time.Millisecond}, pauses)
}

func outcomesOf(decisions []metricSoftwareDecision) []metricSoftwareOutcome {
	outcomes := make([]metricSoftwareOutcome, 0, len(decisions))
	for _, decision := range decisions {
		outcomes = append(outcomes, decision.outcome)
	}
	return outcomes
}
