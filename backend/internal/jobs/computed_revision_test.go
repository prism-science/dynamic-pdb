package jobs

import (
	"context"
	"errors"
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

func newTestWriter(t *testing.T, fixture *revisionFixture) *ComputedRevisionWriter {
	t.Helper()
	writer, err := NewComputedRevisionWriter(fixture.database, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	return writer
}

// altlocChange sets a model's altloc_fraction from previous to value.
func altlocChange(model fixtureModel, previous any, value any) ComputedChange {
	return ComputedChange{
		EntryID:        model.entryID,
		ModelID:        model.id,
		BaseRevisionID: model.revisionID,
		ChangeSummary:  "altloc_fraction computed in a test",
		Metadata: []ComputedMetadataValue{
			{Field: ComputedMetadataAltLocFraction, Value: value, Previous: previous},
		},
	}
}

func Test_should_make_and_activate_a_revision_with_the_computed_value_when_every_check_holds(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeDeposited, nil)
	fixture.indexed(t, model)
	writer := newTestWriter(t, fixture)

	// when
	outcome, err := writer.Write(context.Background(), altlocChange(model, nil, 0.25))

	// then
	require.NoError(t, err)
	active := fixture.active(t, model)
	assert.Equal(t, ComputedOutcome{Status: ComputedWritten, RevisionID: active.ID}, outcome)
	assert.NotEqual(t, model.revisionID, active.ID)
	assert.Equal(t, uuid.Version(7), active.ID.Version())
	require.NotNil(t, active.Metadata.AltLocFraction)
	assert.Equal(t, 0.25, *active.Metadata.AltLocFraction)
	assert.Equal(t, []string{"A. Author"}, active.Metadata.Authors)
	require.NotNil(t, active.Metadata.ModelType)
	assert.Equal(t, models.StructureModelTypeDeposited, *active.Metadata.ModelType)
	require.NotNil(t, active.ParentRevisionID)
	assert.Equal(t, model.revisionID, *active.ParentRevisionID)
	require.NotNil(t, active.RevisionNumber)
	assert.Equal(t, 2, *active.RevisionNumber)
	assert.Equal(t, uuid.MustParse(models.SystemUserID), active.CreatedBy)
	assert.Equal(t, models.FieldSources{models.ModelFieldAuthors: {Source: models.FieldSourceDepositor}}, active.FieldSources)
	require.NotNil(t, active.ChangeSummary)
	assert.Equal(t, "altloc_fraction computed in a test", *active.ChangeSummary)
	require.NotNil(t, active.PrimaryArtifactID)
	assert.Equal(t, model.file, *active.PrimaryArtifactID)
	assert.Equal(t, fixture.links(t, "model_revision_artifacts", "artifact_id", model.revisionID),
		fixture.links(t, "model_revision_artifacts", "artifact_id", active.ID))
	assert.Equal(t, []string{fixture.runID.String()}, fixture.links(t, "model_revision_runs", "run_id", active.ID))
	assert.Equal(t, []string{model.metricID.String()}, fixture.links(t, "model_revision_metrics", "metric_id", active.ID))
	assert.Equal(t, "archived", fixture.revisionState(t, model.revisionID))
	assert.Equal(t, []string{active.ID.String()}, fixture.searchRows(t, model.entryID))
}

func Test_should_remove_the_field_when_the_computed_value_is_nil(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeDeposited, ptr(0.25))
	writer := newTestWriter(t, fixture)

	// when
	outcome, err := writer.Write(context.Background(), altlocChange(model, 0.25, nil))

	// then
	require.NoError(t, err)
	assert.Equal(t, ComputedWritten, outcome.Status)
	active := fixture.active(t, model)
	assert.Equal(t, outcome.RevisionID, active.ID)
	assert.Nil(t, active.Metadata.AltLocFraction)
}

func Test_should_write_nothing_when_a_check_fails_under_the_entry_lock(t *testing.T) {
	cases := map[string]struct {
		prepare func(t *testing.T, fixture *revisionFixture, model fixtureModel) ComputedChange
		status  ComputedStatus
	}{
		"base is no longer active": {
			prepare: func(_ *testing.T, _ *revisionFixture, model fixtureModel) ComputedChange {
				change := altlocChange(model, nil, 0.25)
				change.BaseRevisionID = uuid.New()
				return change
			},
			status: ComputedBaseChanged,
		},
		"entry is deleted": {
			prepare: func(t *testing.T, fixture *revisionFixture, model fixtureModel) ComputedChange {
				fixture.exec(t, `update entries set state = 'deleted' where id = $1`, model.entryID)
				return altlocChange(model, nil, 0.25)
			},
			status: ComputedEntryNotActive,
		},
		"model is deleted": {
			prepare: func(t *testing.T, fixture *revisionFixture, model fixtureModel) ComputedChange {
				fixture.exec(t, `update models set state = 'deleted' where id = $1`, model.id)
				return altlocChange(model, nil, 0.25)
			},
			status: ComputedModelDeleted,
		},
		"a revision waits for review": {
			prepare: func(t *testing.T, fixture *revisionFixture, model fixtureModel) ComputedChange {
				fixture.inReview(t, model)
				return altlocChange(model, nil, 0.25)
			},
			status: ComputedRevisionInReview,
		},
		"the stored value is not the one the caller saw": {
			prepare: func(_ *testing.T, _ *revisionFixture, model fixtureModel) ComputedChange {
				return altlocChange(model, 0.5, 0.25)
			},
			status: ComputedPreconditionFailed,
		},
		"recheck no longer holds": {
			prepare: func(_ *testing.T, _ *revisionFixture, model fixtureModel) ComputedChange {
				change := altlocChange(model, nil, 0.25)
				change.Recheck = func(context.Context, models.ModelRevision) (bool, error) { return false, nil }
				return change
			},
			status: ComputedPreconditionFailed,
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			fixture := newRevisionFixture(t)
			model := fixture.typedModel(t, models.StructureModelTypeDeposited, nil)
			change := testCase.prepare(t, fixture, model)
			writer := newTestWriter(t, fixture)
			before := fixture.revisionCount(t, model)

			// when
			outcome, err := writer.Write(context.Background(), change)

			// then
			require.NoError(t, err)
			assert.Equal(t, ComputedOutcome{Status: testCase.status}, outcome)
			assert.Equal(t, before, fixture.revisionCount(t, model))
			assert.Equal(t, "active", fixture.revisionState(t, model.revisionID))
		})
	}
}

func Test_should_give_recheck_the_base_revision_as_the_transaction_reads_it_when_a_change_has_a_recheck(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeDeposited, nil)
	writer := newTestWriter(t, fixture)
	change := altlocChange(model, nil, 0.25)
	var seen models.ModelRevision
	change.Recheck = func(_ context.Context, base models.ModelRevision) (bool, error) {
		seen = base
		return true, nil
	}

	// when
	outcome, err := writer.Write(context.Background(), change)

	// then
	require.NoError(t, err)
	assert.Equal(t, ComputedWritten, outcome.Status)
	assert.Equal(t, model.revisionID, seen.ID)
	require.NotNil(t, seen.PrimaryArtifactID)
	assert.Equal(t, model.file, *seen.PrimaryArtifactID)
}

func Test_should_fail_and_write_nothing_when_recheck_fails(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeDeposited, nil)
	writer := newTestWriter(t, fixture)
	change := altlocChange(model, nil, 0.25)
	change.Recheck = func(context.Context, models.ModelRevision) (bool, error) {
		return false, errors.New("totals unreadable")
	}

	// when
	_, err := writer.Write(context.Background(), change)

	// then
	require.ErrorContains(t, err, "totals unreadable")
	assert.Equal(t, 1, fixture.revisionCount(t, model))
	assert.Equal(t, model.revisionID, fixture.active(t, model).ID)
}

func Test_should_refuse_a_change_before_any_database_access_when_it_is_wrong_in_itself(t *testing.T) {
	model := fixtureModel{id: "dpdb_test_m_001", entryID: "dpdb_test", revisionID: uuid.New()}
	cases := map[string]func(change *ComputedChange){
		"no entry":            func(change *ComputedChange) { change.EntryID = " " },
		"no model":            func(change *ComputedChange) { change.ModelID = "" },
		"no base revision":    func(change *ComputedChange) { change.BaseRevisionID = uuid.Nil },
		"empty summary":       func(change *ComputedChange) { change.ChangeSummary = "  " },
		"no value":            func(change *ComputedChange) { change.Metadata = nil },
		"unknown field":       func(change *ComputedChange) { change.Metadata[0].Field = "resolution" },
		"value of wrong type": func(change *ComputedChange) { change.Metadata[0].Value = 1 },
		"value out of range":  func(change *ComputedChange) { change.Metadata[0].Value = 1.5 },
		"value below range":   func(change *ComputedChange) { change.Metadata[0].Value = -0.1 },
		"value not a number":  func(change *ComputedChange) { change.Metadata[0].Value = math.NaN() },
		"previous of wrong type": func(change *ComputedChange) {
			change.Metadata[0].Previous = "0.25"
		},
		"field set twice": func(change *ComputedChange) {
			change.Metadata = append(change.Metadata, change.Metadata[0])
		},
	}
	for name, modify := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			// A DB without a connection: any database access would fail the test with a panic.
			writer, err := NewComputedRevisionWriter(&db.DB{}, slog.New(slog.DiscardHandler))
			require.NoError(t, err)
			change := altlocChange(model, nil, 0.25)
			modify(&change)

			// when
			_, err = writer.Write(context.Background(), change)

			// then
			require.Error(t, err)
		})
	}
}

func Test_should_refuse_a_writer_when_its_rate_is_not_a_positive_number(t *testing.T) {
	for _, rate := range []float64{0, -1, math.Inf(1), math.NaN()} {
		// when
		_, err := NewComputedRevisionWriter(&db.DB{}, nil, WithMaxWritesPerSecond(rate))

		// then
		require.Error(t, err, "rate %v", rate)
	}
}

func Test_should_space_writes_by_the_rate_when_a_rate_is_set(t *testing.T) {
	// given
	clock := time.Date(2026, 12, 3, 22, 0, 0, 0, time.UTC)
	var pauses []time.Duration
	writer, err := NewComputedRevisionWriter(&db.DB{}, nil, WithMaxWritesPerSecond(4))
	require.NoError(t, err)
	writer.pacer.now = func() time.Time { return clock }
	writer.pacer.sleep = func(_ context.Context, pause time.Duration) error {
		pauses = append(pauses, pause)
		if pause > 0 {
			clock = clock.Add(pause)
		}
		return nil
	}

	// when
	for range 3 {
		require.NoError(t, writer.pacer.wait(context.Background()))
		clock = clock.Add(100 * time.Millisecond)
	}

	// then
	assert.Equal(t, []time.Duration{0, 150 * time.Millisecond, 150 * time.Millisecond}, pauses)
}

func Test_should_stop_waiting_at_once_when_the_context_ends_while_another_write_waits_for_its_turn(t *testing.T) {
	// given
	writer, err := NewComputedRevisionWriter(&db.DB{}, nil, WithMaxWritesPerSecond(0.001))
	require.NoError(t, err)
	waiting := make(chan struct{}, 3)
	sleep := writer.pacer.sleep
	writer.pacer.sleep = func(ctx context.Context, pause time.Duration) error {
		waiting <- struct{}{}
		return sleep(ctx, pause)
	}
	require.NoError(t, writer.pacer.wait(context.Background()))
	<-waiting
	otherCtx, stopOther := context.WithCancel(context.Background())
	defer stopOther()
	otherDone := make(chan error, 1)
	go func() { otherDone <- writer.pacer.wait(otherCtx) }()
	<-waiting
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started := time.Now()

	// when
	err = writer.pacer.wait(ctx)

	// then
	require.ErrorIs(t, err, context.Canceled)
	assert.Less(t, time.Since(started), 5*time.Second)
	stopOther()
	require.ErrorIs(t, <-otherDone, context.Canceled)
}

func Test_should_write_nothing_when_the_context_ends_while_the_writer_waits_for_its_rate(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeDeposited, nil)
	writer, err := NewComputedRevisionWriter(fixture.database, slog.New(slog.DiscardHandler), WithMaxWritesPerSecond(0.001))
	require.NoError(t, err)
	_, err = writer.Write(context.Background(), altlocChange(model, nil, 0.25))
	require.NoError(t, err)
	written := fixture.active(t, model)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	change := altlocChange(model, 0.25, 0.5)
	change.BaseRevisionID = written.ID

	// when
	_, err = writer.Write(ctx, change)

	// then
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, written.ID, fixture.active(t, model).ID)
	assert.Equal(t, 2, fixture.revisionCount(t, model))
}
