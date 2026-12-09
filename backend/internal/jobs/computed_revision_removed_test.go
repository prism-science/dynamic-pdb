package jobs

import (
	"context"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
)

// heldMetric links a metric with key to the model's active revision and returns its ID.
func (f *revisionFixture) heldMetric(t *testing.T, model fixtureModel, key models.MetricKey) uuid.UUID {
	t.Helper()
	metricID := uuid.New()
	f.exec(t, `insert into metrics (id, key, value, software_name, software_version) values ($1, $2, 2.5, 'cctbx', '2026.10')`,
		metricID, string(key))
	f.exec(t, `insert into model_revision_metrics (model_revision_id, metric_id) values ($1, $2)`,
		model.revisionID, metricID)
	return metricID
}

// removal removes the metric with key and id from the model's active revision, and writes nothing.
func removal(model fixtureModel, key models.MetricKey, id uuid.UUID) ComputedChange {
	return ComputedChange{
		EntryID:        model.entryID,
		ModelID:        model.id,
		BaseRevisionID: model.revisionID,
		ChangeSummary:  "Removed MolProbity score computed from earlier files",
		RemovedMetrics: []RemovedMetric{{Key: key, ID: id}},
	}
}

func Test_should_make_a_revision_without_the_removed_metric_and_keep_every_other_link_when_a_change_only_removes(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeMulticonformer, nil)
	fixture.indexed(t, model)
	stale := fixture.heldMetric(t, model, models.MetricKeyMolProbityScore)
	writer := newTestWriter(t, fixture)

	// when
	outcome, err := writer.Write(context.Background(), removal(model, models.MetricKeyMolProbityScore, stale))

	// then
	require.NoError(t, err)
	require.Equal(t, ComputedWritten, outcome.Status)
	assert.Nil(t, outcome.RunIDs)
	assert.Nil(t, outcome.MetricIDs)
	active := fixture.active(t, model)
	assert.Equal(t, outcome.RevisionID, active.ID)
	assert.Equal(t, new("Removed MolProbity score computed from earlier files"), active.ChangeSummary)
	assert.Equal(t, []string{model.metricID.String()}, fixture.links(t, "model_revision_metrics", "metric_id", active.ID),
		"the other metric stays, the removed one goes")
	assert.Equal(t, []string{fixture.runID.String()}, fixture.links(t, "model_revision_runs", "run_id", active.ID),
		"runs stay linked, as they do when a value is replaced")
	assert.ElementsMatch(t, []string{model.file.String(), model.linkedFile.String()},
		fixture.links(t, "model_revision_artifacts", "artifact_id", active.ID))
	assert.Contains(t, fixture.links(t, "model_revision_metrics", "metric_id", model.revisionID), stale.String(),
		"the archived revision keeps the value it had")
	assert.Equal(t, "archived", fixture.revisionState(t, model.revisionID))
	assert.Equal(t, []string{active.ID.String()}, fixture.searchRows(t, model.entryID))
}

func Test_should_write_one_value_and_remove_another_in_one_revision_when_a_change_does_both(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeMulticonformer, nil)
	stale := fixture.heldMetric(t, model, models.MetricKeyMolProbityScore)
	writer := newTestWriter(t, fixture)
	change := rsccChange(model, nil)
	change.RemovedMetrics = []RemovedMetric{{Key: models.MetricKeyMolProbityScore, ID: stale}}

	// when
	outcome, err := writer.Write(context.Background(), change)

	// then
	require.NoError(t, err)
	require.Equal(t, ComputedWritten, outcome.Status)
	require.Len(t, outcome.MetricIDs, 1)
	assert.ElementsMatch(t,
		[]string{model.metricID.String(), outcome.MetricIDs[0].String()},
		fixture.links(t, "model_revision_metrics", "metric_id", outcome.RevisionID))
	assert.Equal(t, 2, fixture.revisionCount(t, model), "one new revision")
}

func Test_should_write_nothing_when_the_base_does_not_hold_exactly_the_removed_metric(t *testing.T) {
	cases := map[string]func(t *testing.T, fixture *revisionFixture, model fixtureModel) ComputedChange{
		"the base holds no metric with the key": func(_ *testing.T, _ *revisionFixture, model fixtureModel) ComputedChange {
			return removal(model, models.MetricKeyMolProbityScore, uuid.New())
		},
		"the base holds another metric with the key": func(t *testing.T, fixture *revisionFixture, model fixtureModel) ComputedChange {
			fixture.heldMetric(t, model, models.MetricKeyMolProbityScore)
			return removal(model, models.MetricKeyMolProbityScore, uuid.New())
		},
	}
	for name, prepare := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			fixture := newRevisionFixture(t)
			model := fixture.typedModel(t, models.StructureModelTypeMulticonformer, nil)
			change := prepare(t, fixture, model)
			writer := newTestWriter(t, fixture)
			before := fixture.revisionCount(t, model)

			// when
			outcome, err := writer.Write(context.Background(), change)

			// then
			require.NoError(t, err)
			assert.Equal(t, ComputedOutcome{Status: ComputedPreconditionFailed}, outcome)
			assert.Equal(t, before, fixture.revisionCount(t, model))
		})
	}
}

func Test_should_refuse_to_remove_an_archive_metric_of_an_archive_model(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeDeposited, nil)
	clashscore := fixture.heldMetric(t, model, models.MetricKeyClashscore)
	writer := newTestWriter(t, fixture)
	before := fixture.revisionCount(t, model)

	// when
	_, err := writer.Write(context.Background(), removal(model, models.MetricKeyClashscore, clashscore))

	// then
	require.ErrorContains(t, err, "metric clashscore is an archive metric")
	assert.Equal(t, before, fixture.revisionCount(t, model))
}

func Test_should_refuse_a_removal_before_any_database_access_when_it_is_wrong_in_itself(t *testing.T) {
	model := fixtureModel{
		id: "dpdb_test_m_001", entryID: "dpdb_test", revisionID: uuid.New(), file: uuid.New(), linkedFile: uuid.New(),
	}
	cases := map[string]func(change *ComputedChange){
		"unknown key": func(change *ComputedChange) { change.RemovedMetrics[0].Key = "cc_mask" },
		"empty id":    func(change *ComputedChange) { change.RemovedMetrics[0].ID = uuid.Nil },
		"removed twice": func(change *ComputedChange) {
			change.RemovedMetrics = append(change.RemovedMetrics, change.RemovedMetrics[0])
		},
		"written and removed": func(change *ComputedChange) {
			change.RemovedMetrics[0].Key = models.MetricKeyRSCC
		},
	}
	for name, modify := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			// A DB without a connection: any database access would fail the test with a panic.
			writer, err := NewComputedRevisionWriter(&db.DB{}, slog.New(slog.DiscardHandler))
			require.NoError(t, err)
			change := rsccChange(model, nil)
			change.RemovedMetrics = []RemovedMetric{{Key: models.MetricKeyMolProbityScore, ID: uuid.New()}}
			modify(&change)

			// when
			_, err = writer.Write(context.Background(), change)

			// then
			require.Error(t, err)
		})
	}
}
