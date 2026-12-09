package jobs

import (
	"context"
	"log/slog"
	"math"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/cif"
)

// testMemberReader is the coordinate index reader version that reads member counts.
const testMemberReader = cif.CoordinateIndexVersion

func newTestMemberCountWriter(t *testing.T, fixture *revisionFixture) *MemberCountWriter {
	t.Helper()
	writer, err := NewMemberCountWriter(fixture.database, slog.New(slog.DiscardHandler), math.MaxFloat64)
	require.NoError(t, err)
	return writer
}

// membersRead gives a model file a done set whose read found memberCount members (none when nil).
func (f *revisionFixture) membersRead(t *testing.T, file uuid.UUID, memberCount *int) {
	t.Helper()
	f.exec(t, `insert into coordinate_index_sets (artifact_id, status, reader_version, read_at, member_count)
	           values ($1, 'done', $2, now(), $3)`, file, testMemberReader, memberCount)
}

// memberTarget is what the listing gives for model with the count its file's set holds.
func memberTarget(model fixtureModel, count int) db.MemberCountTarget {
	return db.MemberCountTarget{
		RevisionID: model.revisionID, EntryID: model.entryID, ModelID: model.id,
		ArtifactID: model.file, MemberCount: count, ReaderVersion: testMemberReader,
	}
}

func Test_should_give_an_ensemble_its_files_member_count_as_a_new_revision_when_the_writer_runs(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeEnsemble, nil)
	fixture.indexed(t, model)
	fixture.membersRead(t, model.file, new(67))
	writer := newTestMemberCountWriter(t, fixture)

	// when
	report, err := writer.Write(context.Background(), 10)
	require.NoError(t, err)
	again, err := writer.Write(context.Background(), 10)
	require.NoError(t, err)

	// then
	assert.Equal(t, MemberCountReport{Listed: 1, Outcomes: map[MemberCountOutcome]int{MemberCountWritten: 1}}, report)
	assert.Equal(t, MemberCountReport{Listed: 0, Outcomes: map[MemberCountOutcome]int{}}, again, "a written model is not listed again")
	active := fixture.active(t, model)
	assert.NotEqual(t, model.revisionID, active.ID)
	require.NotNil(t, active.Metadata.MemberCount)
	assert.Equal(t, 67, *active.Metadata.MemberCount)
	require.NotNil(t, active.Metadata.ModelType)
	assert.Equal(t, models.StructureModelTypeEnsemble, *active.Metadata.ModelType)
	assert.Equal(t, []string{"A. Author"}, active.Metadata.Authors)
	require.NotNil(t, active.ChangeSummary)
	assert.Equal(t, "member_count from the coordinate index (reader 1.2.0): none → 67", *active.ChangeSummary)
	require.NotNil(t, active.PrimaryArtifactID)
	assert.Equal(t, model.file, *active.PrimaryArtifactID)
	assert.Equal(t, fixture.links(t, "model_revision_artifacts", "artifact_id", model.revisionID),
		fixture.links(t, "model_revision_artifacts", "artifact_id", active.ID))
	assert.Equal(t, []string{fixture.runID.String()}, fixture.links(t, "model_revision_runs", "run_id", active.ID))
	assert.Equal(t, []string{model.metricID.String()}, fixture.links(t, "model_revision_metrics", "metric_id", active.ID))
	assert.Equal(t, "archived", fixture.revisionState(t, model.revisionID))
	assert.Equal(t, []string{active.ID.String()}, fixture.searchRows(t, model.entryID))
}

func Test_should_write_at_most_limit_revisions_in_creation_order_when_more_are_listed(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	first := fixture.typedModel(t, models.StructureModelTypeEnsemble, nil)
	fixture.membersRead(t, first.file, new(3))
	second := fixture.typedModel(t, models.StructureModelTypeEnsemble, nil)
	fixture.membersRead(t, second.file, new(4))
	writer := newTestMemberCountWriter(t, fixture)

	// when
	report, err := writer.Write(context.Background(), 1)

	// then
	require.NoError(t, err)
	assert.Equal(t, 1, report.Listed)
	assert.Equal(t, 1, report.Outcomes[MemberCountWritten])
	assert.Equal(t, 2, fixture.revisionCount(t, first))
	assert.Equal(t, 1, fixture.revisionCount(t, second))
}

func Test_should_leave_a_model_alone_when_the_listing_does_not_give_it(t *testing.T) {
	cases := map[string]func(t *testing.T, fixture *revisionFixture) fixtureModel{
		"a revision waits for review": func(t *testing.T, fixture *revisionFixture) fixtureModel {
			model := fixture.typedModel(t, models.StructureModelTypeEnsemble, nil)
			fixture.membersRead(t, model.file, new(5))
			fixture.inReview(t, model)
			return model
		},
		"its file's read found no members": func(t *testing.T, fixture *revisionFixture) fixtureModel {
			model := fixture.typedModel(t, models.StructureModelTypeEnsemble, nil)
			fixture.membersRead(t, model.file, nil)
			return model
		},
		"it is not an Ensemble": func(t *testing.T, fixture *revisionFixture) fixtureModel {
			model := fixture.typedModel(t, models.StructureModelTypeMulticonformer, nil)
			fixture.membersRead(t, model.file, new(5))
			return model
		},
		"it has a member count already": func(t *testing.T, fixture *revisionFixture) fixtureModel {
			model := fixture.model(t, fixture.entry(t), map[string]any{"model_type": "Ensemble", "member_count": 4})
			fixture.membersRead(t, model.file, new(5))
			return model
		},
	}
	for name, prepare := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			fixture := newRevisionFixture(t)
			model := prepare(t, fixture)
			writer := newTestMemberCountWriter(t, fixture)
			before := fixture.revisionCount(t, model)

			// when
			report, err := writer.Write(context.Background(), 10)

			// then
			require.NoError(t, err)
			assert.Equal(t, 0, report.Listed)
			assert.Equal(t, before, fixture.revisionCount(t, model))
			assert.Equal(t, model.revisionID, fixture.active(t, model).ID)
		})
	}
}

func Test_should_write_nothing_when_what_the_listing_read_changed_before_the_write(t *testing.T) {
	cases := map[string]struct {
		prepare func(t *testing.T, fixture *revisionFixture, model fixtureModel) db.MemberCountTarget
		want    MemberCountOutcome
	}{
		"the file was read again with another count": {
			prepare: func(t *testing.T, fixture *revisionFixture, model fixtureModel) db.MemberCountTarget {
				fixture.exec(t, `update coordinate_index_sets set member_count = 6 where artifact_id = $1`, model.file)
				return memberTarget(model, 5)
			},
			want: MemberCountChangedMeanwhile,
		},
		"the file is queued to be read again": {
			prepare: func(t *testing.T, fixture *revisionFixture, model fixtureModel) db.MemberCountTarget {
				fixture.exec(t, `update coordinate_index_sets set status = 'pending' where artifact_id = $1`, model.file)
				return memberTarget(model, 5)
			},
			want: MemberCountChangedMeanwhile,
		},
		"the revision has another primary file": {
			prepare: func(_ *testing.T, _ *revisionFixture, model fixtureModel) db.MemberCountTarget {
				target := memberTarget(model, 5)
				target.ArtifactID = uuid.New()
				return target
			},
			want: MemberCountChangedMeanwhile,
		},
		"the revision is no longer active": {
			prepare: func(_ *testing.T, _ *revisionFixture, model fixtureModel) db.MemberCountTarget {
				target := memberTarget(model, 5)
				target.RevisionID = uuid.New()
				return target
			},
			want: MemberCountChangedMeanwhile,
		},
		"the entry was deleted": {
			prepare: func(t *testing.T, fixture *revisionFixture, model fixtureModel) db.MemberCountTarget {
				fixture.exec(t, `update entries set state = 'deleted' where id = $1`, model.entryID)
				return memberTarget(model, 5)
			},
			want: MemberCountEntryNotActive,
		},
		"the model was deleted": {
			prepare: func(t *testing.T, fixture *revisionFixture, model fixtureModel) db.MemberCountTarget {
				fixture.exec(t, `update models set state = 'deleted' where id = $1`, model.id)
				return memberTarget(model, 5)
			},
			want: MemberCountModelDeleted,
		},
		"a revision began waiting for review": {
			prepare: func(t *testing.T, fixture *revisionFixture, model fixtureModel) db.MemberCountTarget {
				fixture.inReview(t, model)
				return memberTarget(model, 5)
			},
			want: MemberCountInReview,
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			fixture := newRevisionFixture(t)
			model := fixture.typedModel(t, models.StructureModelTypeEnsemble, nil)
			fixture.membersRead(t, model.file, new(5))
			writer := newTestMemberCountWriter(t, fixture)
			target := testCase.prepare(t, fixture, model)
			before := fixture.revisionCount(t, model)

			// when
			outcome, err := writer.write(context.Background(), target)

			// then
			require.NoError(t, err)
			assert.Equal(t, testCase.want, outcome)
			assert.Equal(t, before, fixture.revisionCount(t, model))
			assert.Equal(t, model.revisionID, fixture.active(t, model).ID)
		})
	}
}

func Test_should_refuse_to_write_a_member_count_when_the_model_rules_do_not_allow_it(t *testing.T) {
	cases := map[string]struct {
		modelType models.StructureModelType
		value     any
		want      string
	}{
		"fewer than two":       {models.StructureModelTypeEnsemble, 1, "must be at least 2"},
		"not an int":           {models.StructureModelTypeEnsemble, 3.0, "not an int"},
		"model is no Ensemble": {models.StructureModelTypeDeposited, 3, "is only for a model of type Ensemble"},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			fixture := newRevisionFixture(t)
			model := fixture.typedModel(t, testCase.modelType, nil)
			writer := newTestWriter(t, fixture)

			// when
			_, err := writer.Write(context.Background(), ComputedChange{
				EntryID: model.entryID, ModelID: model.id, BaseRevisionID: model.revisionID,
				ChangeSummary: "member_count in a test",
				Metadata:      []ComputedMetadataValue{{Field: ComputedMetadataMemberCount, Value: testCase.value}},
			})

			// then
			require.ErrorContains(t, err, testCase.want)
			assert.Equal(t, 1, fixture.revisionCount(t, model))
		})
	}
}

func Test_should_refuse_to_create_a_member_count_writer_when_the_database_or_the_rate_is_missing(t *testing.T) {
	// given
	database := &db.DB{}

	// when
	_, noDatabase := NewMemberCountWriter(nil, nil, 5)
	_, noRate := NewMemberCountWriter(database, nil, 0)

	// then
	require.ErrorContains(t, noDatabase, "database is nil")
	require.Error(t, noRate)
}
