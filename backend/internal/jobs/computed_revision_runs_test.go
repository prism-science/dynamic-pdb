package jobs

import (
	"context"
	"log/slog"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
)

const testReportSHA256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// rsccChange adds one run (the model's two linked files in, a new report out) and its rscc metric,
// replacing the rscc metric replaces (none when nil).
func rsccChange(model fixtureModel, replaces *uuid.UUID) ComputedChange {
	started := time.Date(2026, 12, 3, 1, 0, 0, 0, time.UTC)
	return ComputedChange{
		EntryID:        model.entryID,
		ModelID:        model.id,
		BaseRevisionID: model.revisionID,
		ChangeSummary:  "rscc computed in a test",
		Runs: []ComputedRun{{
			Ref:             "rscc",
			Name:            "model RSCC (CC_mask)",
			SoftwareName:    "cctbx",
			SoftwareVersion: "2026.10",
			Command:         "python model_rscc.py --model model.cif --data sf.cif",
			Parameters:      map[string]any{"metric": "CC_mask"},
			StartedAt:       started,
			FinishedAt:      started.Add(7 * time.Second),
			Inputs:          []uuid.UUID{model.file, model.linkedFile},
			Outputs: []ComputedFile{{
				ID:        uuid.New(),
				Name:      "model_rscc.json",
				Level:     models.ArtifactLevelL3,
				Type:      models.ArtifactTypeOther,
				Format:    "json",
				URI:       "https://bucket.example.org/" + model.entryID + "/models/" + model.id + "/report.json",
				SHA256:    testReportSHA256,
				SizeBytes: 1234,
			}},
		}},
		Metrics: []ComputedMetric{{Key: models.MetricKeyRSCC, Value: 0.9666, RunRef: "rscc", Replaces: replaces}},
	}
}

// secondRun is another run of change's program on the same files, with a report of its own.
func secondRun(change ComputedChange) ComputedRun {
	run := change.Runs[0]
	run.Ref = "second"
	run.Name = "second run"
	run.Inputs = append([]uuid.UUID(nil), run.Inputs...)
	report := run.Outputs[0]
	report.ID = uuid.New()
	report.URI += ".second.json"
	run.Outputs = []ComputedFile{report}
	return run
}

// rsccMetric links an rscc metric to the model's active revision and returns its ID.
func (f *revisionFixture) rsccMetric(t *testing.T, model fixtureModel) uuid.UUID {
	t.Helper()
	metricID := uuid.New()
	f.exec(t, `insert into metrics (id, key, value, software_name, software_version) values ($1, 'rscc', 0.5, 'old', '1')`,
		metricID)
	f.exec(t, `insert into model_revision_metrics (model_revision_id, metric_id) values ($1, $2)`,
		model.revisionID, metricID)
	return metricID
}

type storedRunFile struct {
	ArtifactID uuid.UUID `db:"artifact_id"`
	Direction  string    `db:"direction"`
}

func (f *revisionFixture) runFiles(t *testing.T, runID uuid.UUID) []storedRunFile {
	t.Helper()
	var files []storedRunFile
	require.NoError(t, f.raw.Select(&files,
		`select artifact_id, direction from run_artifacts where run_id = $1 order by direction, artifact_id`, runID))
	return files
}

func Test_should_add_the_run_its_files_and_the_metric_and_keep_the_other_links_when_a_change_has_a_run_and_a_metric(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeMulticonformer, nil)
	fixture.indexed(t, model)
	writer := newTestWriter(t, fixture)
	change := rsccChange(model, nil)
	report := change.Runs[0].Outputs[0]

	// when
	outcome, err := writer.Write(context.Background(), change)

	// then
	require.NoError(t, err)
	require.Equal(t, ComputedWritten, outcome.Status)
	require.Len(t, outcome.RunIDs, 1)
	require.Len(t, outcome.MetricIDs, 1)
	active := fixture.active(t, model)
	assert.Equal(t, outcome.RevisionID, active.ID)
	assert.ElementsMatch(t,
		[]string{model.file.String(), model.linkedFile.String(), report.ID.String()},
		fixture.links(t, "model_revision_artifacts", "artifact_id", active.ID))
	assert.ElementsMatch(t,
		[]string{fixture.runID.String(), outcome.RunIDs[0].String()},
		fixture.links(t, "model_revision_runs", "run_id", active.ID))
	assert.ElementsMatch(t,
		[]string{model.metricID.String(), outcome.MetricIDs[0].String()},
		fixture.links(t, "model_revision_metrics", "metric_id", active.ID))

	run, err := fixture.database.Runs.List(context.Background(), db.RunFilters{ModelRevisionID: &active.ID})
	require.NoError(t, err)
	var written models.Run
	for _, stored := range run {
		if stored.ID == outcome.RunIDs[0] {
			written = stored
		}
	}
	assert.Equal(t, "model RSCC (CC_mask)", written.Name)
	assert.Equal(t, new("cctbx"), written.SoftwareName)
	assert.Equal(t, new("2026.10"), written.SoftwareVersion)
	assert.Equal(t, map[string]any{"metric": "CC_mask"}, written.Parameters)
	assert.Equal(t, uuid.MustParse(models.SystemUserID), written.CreatedBy)
	assert.ElementsMatch(t, []storedRunFile{
		{ArtifactID: model.file, Direction: "input"},
		{ArtifactID: model.linkedFile, Direction: "input"},
		{ArtifactID: report.ID, Direction: "output"},
	}, fixture.runFiles(t, outcome.RunIDs[0]))

	metrics, err := fixture.database.Metrics.List(context.Background(), db.MetricFilters{
		ModelRevisionID: &active.ID, Keys: []models.MetricKey{models.MetricKeyRSCC},
	})
	require.NoError(t, err)
	require.Len(t, metrics, 1)
	assert.Equal(t, 0.9666, metrics[0].Value)
	assert.Equal(t, new("cctbx"), metrics[0].SoftwareName)
	assert.Equal(t, new("2026.10"), metrics[0].SoftwareVersion)
	assert.Equal(t, new(outcome.RunIDs[0]), metrics[0].RunID)

	stored, err := fixture.database.Artifacts.List(context.Background(), db.ArtifactFilters{ID: &report.ID})
	require.NoError(t, err)
	require.Len(t, stored, 1)
	assert.Equal(t, models.ArtifactLevelL3, stored[0].Level)
	assert.Equal(t, models.ArtifactTypeOther, stored[0].Type)
	assert.Equal(t, new(report.URI), stored[0].URI)
	assert.Equal(t, new(testReportSHA256), stored[0].SHA256)
	assert.Equal(t, new(int64(1234)), stored[0].SizeBytes)
	assert.Equal(t, "archived", fixture.revisionState(t, model.revisionID))
	assert.Equal(t, []string{active.ID.String()}, fixture.searchRows(t, model.entryID))
}

func Test_should_replace_only_the_metric_with_the_written_key_when_replaces_names_the_stored_one(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeDeposited, nil)
	stale := fixture.rsccMetric(t, model)
	writer := newTestWriter(t, fixture)

	// when
	outcome, err := writer.Write(context.Background(), rsccChange(model, &stale))

	// then
	require.NoError(t, err)
	require.Equal(t, ComputedWritten, outcome.Status)
	assert.ElementsMatch(t,
		[]string{model.metricID.String(), outcome.MetricIDs[0].String()},
		fixture.links(t, "model_revision_metrics", "metric_id", outcome.RevisionID))
	assert.Contains(t, fixture.links(t, "model_revision_metrics", "metric_id", model.revisionID), stale.String())
}

func Test_should_write_a_computed_archive_metric_only_when_the_model_is_not_an_archive_model(t *testing.T) {
	archiveOrigin := map[string]any{"model_type": string(models.StructureModelTypeMulticonformer), "origin": "archive",
		"authors": []string{"A. Author"}, "ligands": []string{}, "cofactors": []string{}}
	cases := map[string]struct {
		model   func(t *testing.T, fixture *revisionFixture) fixtureModel
		written bool
	}{
		"multiconformer model": {
			model: func(t *testing.T, fixture *revisionFixture) fixtureModel {
				return fixture.typedModel(t, models.StructureModelTypeMulticonformer, nil)
			},
			written: true,
		},
		"ensemble model": {
			model: func(t *testing.T, fixture *revisionFixture) fixtureModel {
				return fixture.typedModel(t, models.StructureModelTypeEnsemble, nil)
			},
			written: true,
		},
		"deposited model": {
			model: func(t *testing.T, fixture *revisionFixture) fixtureModel {
				return fixture.typedModel(t, models.StructureModelTypeDeposited, nil)
			},
		},
		"model of archive origin": {
			model: func(t *testing.T, fixture *revisionFixture) fixtureModel {
				return fixture.model(t, fixture.entry(t), archiveOrigin)
			},
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			fixture := newRevisionFixture(t)
			model := testCase.model(t, fixture)
			writer := newTestWriter(t, fixture)
			change := rsccChange(model, nil)
			change.Metrics[0].Key = models.MetricKeyClashscore
			before := fixture.revisionCount(t, model)

			// when
			outcome, err := writer.Write(context.Background(), change)

			// then
			if !testCase.written {
				require.ErrorContains(t, err, "metric clashscore is an archive metric")
				assert.Equal(t, before, fixture.revisionCount(t, model))
				return
			}
			require.NoError(t, err)
			require.Equal(t, ComputedWritten, outcome.Status)
			metrics, err := fixture.database.Metrics.List(context.Background(), db.MetricFilters{
				ModelRevisionID: &outcome.RevisionID, Keys: []models.MetricKey{models.MetricKeyClashscore},
			})
			require.NoError(t, err)
			require.Len(t, metrics, 1)
			assert.Equal(t, new(outcome.RunIDs[0]), metrics[0].RunID)
		})
	}
}

func Test_should_write_every_run_and_its_metric_in_one_revision_when_two_runs_read_the_same_file(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeMulticonformer, nil)
	writer := newTestWriter(t, fixture)
	change := rsccChange(model, nil)
	second := secondRun(change)
	change.Runs = append(change.Runs, second)
	change.Metrics = append(change.Metrics, ComputedMetric{Key: models.MetricKeyClashscore, Value: 3.5, RunRef: second.Ref})

	// when
	outcome, err := writer.Write(context.Background(), change)

	// then
	require.NoError(t, err)
	require.Equal(t, ComputedWritten, outcome.Status)
	require.Len(t, outcome.RunIDs, 2)
	require.Len(t, outcome.MetricIDs, 2)
	for index, runID := range outcome.RunIDs {
		assert.ElementsMatch(t, []storedRunFile{
			{ArtifactID: model.file, Direction: "input"},
			{ArtifactID: model.linkedFile, Direction: "input"},
			{ArtifactID: change.Runs[index].Outputs[0].ID, Direction: "output"},
		}, fixture.runFiles(t, runID))
	}
	assert.Equal(t, 2, fixture.revisionCount(t, model), "one new revision")
}

func Test_should_write_nothing_when_a_run_or_metric_check_fails_under_the_entry_lock(t *testing.T) {
	cases := map[string]func(t *testing.T, fixture *revisionFixture, model fixtureModel) ComputedChange{
		"an input is not linked to the base revision": func(_ *testing.T, _ *revisionFixture, model fixtureModel) ComputedChange {
			change := rsccChange(model, nil)
			change.Runs[0].Inputs = append(change.Runs[0].Inputs, uuid.New())
			return change
		},
		"the base holds a metric the caller did not see": func(t *testing.T, fixture *revisionFixture, model fixtureModel) ComputedChange {
			fixture.rsccMetric(t, model)
			return rsccChange(model, nil)
		},
		"the base holds no metric where the caller saw one": func(_ *testing.T, _ *revisionFixture, model fixtureModel) ComputedChange {
			return rsccChange(model, new(uuid.New()))
		},
		"the base holds another metric than the caller saw": func(t *testing.T, fixture *revisionFixture, model fixtureModel) ComputedChange {
			fixture.rsccMetric(t, model)
			return rsccChange(model, new(uuid.New()))
		},
	}
	statuses := map[string]ComputedStatus{
		"an input is not linked to the base revision":       ComputedInputNotLinked,
		"the base holds a metric the caller did not see":    ComputedPreconditionFailed,
		"the base holds no metric where the caller saw one": ComputedPreconditionFailed,
		"the base holds another metric than the caller saw": ComputedPreconditionFailed,
	}
	for name, prepare := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			fixture := newRevisionFixture(t)
			model := fixture.typedModel(t, models.StructureModelTypeDeposited, nil)
			change := prepare(t, fixture, model)
			writer := newTestWriter(t, fixture)
			before := fixture.revisionCount(t, model)

			// when
			outcome, err := writer.Write(context.Background(), change)

			// then
			require.NoError(t, err)
			assert.Equal(t, ComputedOutcome{Status: statuses[name]}, outcome)
			assert.Equal(t, before, fixture.revisionCount(t, model))
			var reports int
			require.NoError(t, fixture.raw.Get(&reports, `select count(*) from artifacts where id = $1`,
				change.Runs[0].Outputs[0].ID))
			assert.Zero(t, reports)
		})
	}
}

func Test_should_refuse_the_change_before_any_database_access_when_its_runs_or_metrics_are_wrong(t *testing.T) {
	model := fixtureModel{
		id: "dpdb_test_m_001", entryID: "dpdb_test", revisionID: uuid.New(), file: uuid.New(), linkedFile: uuid.New(),
	}
	cases := map[string]func(change *ComputedChange){
		"run without ref":         func(change *ComputedChange) { change.Runs[0].Ref = " " },
		"run ref twice":           func(change *ComputedChange) { change.Runs = append(change.Runs, change.Runs[0]) },
		"run without name":        func(change *ComputedChange) { change.Runs[0].Name = "" },
		"run without software":    func(change *ComputedChange) { change.Runs[0].SoftwareName = "" },
		"run without version":     func(change *ComputedChange) { change.Runs[0].SoftwareVersion = " " },
		"run without input":       func(change *ComputedChange) { change.Runs[0].Inputs = nil },
		"run without output":      func(change *ComputedChange) { change.Runs[0].Outputs = nil },
		"empty input":             func(change *ComputedChange) { change.Runs[0].Inputs[0] = uuid.Nil },
		"input twice":             func(change *ComputedChange) { change.Runs[0].Inputs[1] = change.Runs[0].Inputs[0] },
		"output is also an input": func(change *ComputedChange) { change.Runs[0].Outputs[0].ID = change.Runs[0].Inputs[0] },
		"output is another run's input": func(change *ComputedChange) {
			other := secondRun(*change)
			other.Inputs = append(other.Inputs, change.Runs[0].Outputs[0].ID)
			change.Runs = append(change.Runs, other)
		},
		"output of two runs": func(change *ComputedChange) {
			other := secondRun(*change)
			other.Outputs[0].ID = change.Runs[0].Outputs[0].ID
			change.Runs = append(change.Runs, other)
		},
		"output without uri":     func(change *ComputedChange) { change.Runs[0].Outputs[0].URI = "" },
		"output without format":  func(change *ComputedChange) { change.Runs[0].Outputs[0].Format = "" },
		"output with bad sha256": func(change *ComputedChange) { change.Runs[0].Outputs[0].SHA256 = "ABC" },
		"output with bad level":  func(change *ComputedChange) { change.Runs[0].Outputs[0].Level = "L9" },
		"output with bad type":   func(change *ComputedChange) { change.Runs[0].Outputs[0].Type = "report" },
		"negative output size":   func(change *ComputedChange) { change.Runs[0].Outputs[0].SizeBytes = -1 },
		"unknown metric key":     func(change *ComputedChange) { change.Metrics[0].Key = "cc_mask" },
		"metric twice":           func(change *ComputedChange) { change.Metrics = append(change.Metrics, change.Metrics[0]) },
		"metric not a number":    func(change *ComputedChange) { change.Metrics[0].Value = math.NaN() },
		"metric infinite":        func(change *ComputedChange) { change.Metrics[0].Value = math.Inf(1) },
		"metric of unknown run":  func(change *ComputedChange) { change.Metrics[0].RunRef = "other" },
		"metric replaces nil id": func(change *ComputedChange) { change.Metrics[0].Replaces = new(uuid.Nil) },
		"neither metric nor metadata": func(change *ComputedChange) {
			change.Metrics = nil
		},
	}
	for name, modify := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			// A DB without a connection: any database access would fail the test with a panic.
			writer, err := NewComputedRevisionWriter(&db.DB{}, slog.New(slog.DiscardHandler))
			require.NoError(t, err)
			change := rsccChange(model, nil)
			modify(&change)

			// when
			_, err = writer.Write(context.Background(), change)

			// then
			require.Error(t, err)
		})
	}
}
