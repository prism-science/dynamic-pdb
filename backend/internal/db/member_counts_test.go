package db_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/cif"
)

// testMemberReader is the coordinate index reader version that reads member counts.
const testMemberReader = cif.CoordinateIndexVersion

// saveWithMembers saves a read with one chain and a member count.
func (f *modelSearchTestDB) saveWithMembers(t *testing.T, artifactID uuid.UUID, memberCount *int) error {
	t.Helper()
	chain := models.IndexedChain{AuthAsymID: "A", ModeledResidues: 4, Protein: true, ProteinSource: models.ProteinSourceResidueMajority}
	return f.database.SaveCoordinateIndex(context.Background(), db.SaveCoordinateIndexParams{
		ArtifactID: artifactID, ReaderVersion: testMemberReader, ReadAt: time.Now().UTC(),
		Resolve: func(models.ModelFileFASTA) (db.ResolvedIndex, error) {
			return db.ResolvedIndex{Chains: []models.IndexedChain{chain}}, nil
		},
		MemberCount: memberCount,
	})
}

// doneSet gives a model file a done set read by reader, with a member count or none.
func (f *modelSearchTestDB) doneSet(t *testing.T, file uuid.UUID, reader string, memberCount *int) {
	t.Helper()
	f.exec(t, `insert into coordinate_index_sets (artifact_id, status, reader_version, read_at, member_count)
	           values ($1, 'done', $2, now(), $3)`, file, reader, memberCount)
}

func Test_should_store_the_member_count_of_the_last_read_when_a_read_is_saved(t *testing.T) {
	// given: a file read with three members, then queued again.
	fixture := newModelSearchTestDB(t)
	artifactID := fixture.storedModelArtifact(t, time.Now().UTC())
	fixture.exec(t, `insert into coordinate_index_sets (artifact_id) values ($1)`, artifactID)
	require.NoError(t, fixture.saveWithMembers(t, artifactID, ptr(3)))
	first := fixture.coordinateIndexSet(t, artifactID)
	fixture.exec(t, `update coordinate_index_sets set status = 'pending' where artifact_id = $1`, artifactID)

	// when: the next read finds none.
	require.NoError(t, fixture.saveWithMembers(t, artifactID, nil))

	// then
	assert.Equal(t, ptr(3), first.MemberCount)
	second := fixture.coordinateIndexSet(t, artifactID)
	assert.Equal(t, models.CoordinateIndexStatusDone, second.Status)
	assert.Nil(t, second.MemberCount)
}

func Test_should_refuse_a_member_count_below_two_when_a_set_is_written(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	artifactID := fixture.storedModelArtifact(t, time.Now().UTC())
	fixture.exec(t, `insert into coordinate_index_sets (artifact_id) values ($1)`, artifactID)

	// when
	_, err := fixture.sql.Exec(`update coordinate_index_sets set member_count = 1 where artifact_id = $1`, artifactID)

	// then
	require.ErrorContains(t, err, "coordinate_index_sets_member_count_check")
}

func Test_should_queue_only_ensemble_files_read_before_the_member_reader_when_the_member_count_fill_pages_through(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	entry := fixture.entry(t, map[string]any{})
	ensemble := func() searchModel { return fixture.model(t, entry, map[string]any{"model_type": "Ensemble"}) }
	queued := ensemble()
	fixture.doneSet(t, queued.coordinateFile, "1.1.0", nil)
	readByMemberReader := ensemble()
	fixture.doneSet(t, readByMemberReader.coordinateFile, testMemberReader, nil)
	withSetCount := ensemble()
	fixture.doneSet(t, withSetCount.coordinateFile, "1.1.0", ptr(4))
	withRevisionCount := fixture.model(t, entry, map[string]any{"model_type": "Ensemble", "member_count": 4})
	fixture.doneSet(t, withRevisionCount.coordinateFile, "1.1.0", nil)
	deposited := fixture.model(t, entry, map[string]any{"model_type": "Deposited"})
	fixture.doneSet(t, deposited.coordinateFile, "1.1.0", nil)
	pending := ensemble()
	fixture.exec(t, `insert into coordinate_index_sets (artifact_id, attempts) values ($1, 1)`, pending.coordinateFile)
	deletedEntry := fixture.entry(t, map[string]any{})
	ofDeletedEntry := fixture.model(t, deletedEntry, map[string]any{"model_type": "Ensemble"})
	fixture.doneSet(t, ofDeletedEntry.coordinateFile, "1.1.0", nil)
	fixture.exec(t, `update entries set state = 'deleted' where id = $1`, deletedEntry.id)

	// when: pages of 2 until a short one, then the fill again.
	requeued := int64(0)
	after := uuid.Nil
	for {
		page, err := fixture.database.CoordinateIndex.RequeueForMemberCountsAfter(ctx, after, 2, testMemberReader, now)
		require.NoError(t, err)
		requeued += page.Requeued
		after = page.LastArtifactID
		if page.Scanned < 2 {
			break
		}
	}
	again, err := fixture.database.CoordinateIndex.RequeueForMemberCountsAfter(ctx, uuid.Nil, 10, testMemberReader, now)
	require.NoError(t, err)

	// then
	assert.Equal(t, int64(1), requeued)
	assert.Equal(t, int64(0), again.Requeued, "a pending set is not queued twice")
	set := fixture.coordinateIndexSet(t, queued.coordinateFile)
	assert.Equal(t, models.CoordinateIndexStatusPending, set.Status)
	assert.True(t, set.Fill)
	assert.Zero(t, set.Attempts)
	for name, model := range map[string]searchModel{
		"read by the member reader": readByMemberReader, "set has a count": withSetCount,
		"revision has a count": withRevisionCount, "Deposited": deposited, "entry deleted": ofDeletedEntry,
	} {
		assert.Equal(t, models.CoordinateIndexStatusDone, fixture.coordinateIndexSet(t, model.coordinateFile).Status, name)
	}
	assert.Equal(t, 1, fixture.coordinateIndexSet(t, pending.coordinateFile).Attempts)
}

func Test_should_refuse_a_member_count_page_when_its_limit_or_version_is_missing(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	ctx := context.Background()

	// when
	_, noLimit := fixture.database.CoordinateIndex.RequeueForMemberCountsAfter(ctx, uuid.Nil, 0, testMemberReader, time.Now())
	_, noVersion := fixture.database.CoordinateIndex.RequeueForMemberCountsAfter(ctx, uuid.Nil, 10, "", time.Now())

	// then
	require.ErrorContains(t, noLimit, "page limit must be positive")
	require.ErrorContains(t, noVersion, "coordinate index reader version must not be empty")
}

func Test_should_list_the_active_ensemble_revisions_in_creation_order_when_their_file_has_a_member_count_they_lack(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	ctx := context.Background()
	entry := fixture.entry(t, map[string]any{})
	ensemble := func() searchModel { return fixture.model(t, entry, map[string]any{"model_type": "Ensemble"}) }
	first := ensemble()
	fixture.doneSet(t, first.coordinateFile, testMemberReader, ptr(67))
	second := ensemble()
	fixture.doneSet(t, second.coordinateFile, testMemberReader, ptr(2))
	noSetCount := ensemble()
	fixture.doneSet(t, noSetCount.coordinateFile, testMemberReader, nil)
	pendingSet := ensemble()
	fixture.exec(t, `insert into coordinate_index_sets (artifact_id, member_count) values ($1, 5)`, pendingSet.coordinateFile)
	withRevisionCount := fixture.model(t, entry, map[string]any{"model_type": "Ensemble", "member_count": 9})
	fixture.doneSet(t, withRevisionCount.coordinateFile, testMemberReader, ptr(9))
	inReview := ensemble()
	fixture.doneSet(t, inReview.coordinateFile, testMemberReader, ptr(3))
	fixture.inReviewRevision(t, inReview)
	deposited := fixture.model(t, entry, map[string]any{"model_type": "Deposited"})
	fixture.doneSet(t, deposited.coordinateFile, testMemberReader, ptr(20))
	deletedEntry := fixture.entry(t, map[string]any{})
	ofDeletedEntry := fixture.model(t, deletedEntry, map[string]any{"model_type": "Ensemble"})
	fixture.doneSet(t, ofDeletedEntry.coordinateFile, testMemberReader, ptr(4))
	fixture.exec(t, `update entries set state = 'deleted' where id = $1`, deletedEntry.id)

	// when
	all, err := fixture.database.MemberCounts.Targets(ctx, 10)
	require.NoError(t, err)
	capped, err := fixture.database.MemberCounts.Targets(ctx, 1)
	require.NoError(t, err)

	// then
	assert.Equal(t, []db.MemberCountTarget{
		{RevisionID: first.revisionID, EntryID: entry.id, ModelID: first.id, ArtifactID: first.coordinateFile, MemberCount: 67, ReaderVersion: testMemberReader},
		{RevisionID: second.revisionID, EntryID: entry.id, ModelID: second.id, ArtifactID: second.coordinateFile, MemberCount: 2, ReaderVersion: testMemberReader},
	}, all)
	assert.Equal(t, all[:1], capped)
}

func Test_should_refuse_a_member_count_listing_when_the_limit_is_not_positive(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)

	// when
	_, err := fixture.database.MemberCounts.Targets(context.Background(), 0)

	// then
	require.ErrorContains(t, err, "listing limit must be positive")
}

func Test_should_read_the_member_count_of_a_done_set_only_when_a_file_is_checked_again(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	ctx := context.Background()
	done := fixture.storedModelArtifact(t, time.Now().UTC())
	fixture.doneSet(t, done, testMemberReader, ptr(6))
	doneWithout := fixture.storedModelArtifact(t, time.Now().UTC())
	fixture.doneSet(t, doneWithout, testMemberReader, nil)
	pending := fixture.storedModelArtifact(t, time.Now().UTC())
	fixture.exec(t, `insert into coordinate_index_sets (artifact_id, member_count) values ($1, 6)`, pending)
	noSet := fixture.storedModelArtifact(t, time.Now().UTC())

	cases := map[string]struct {
		file uuid.UUID
		want *int
	}{
		"done with a count":    {done, ptr(6)},
		"done without a count": {doneWithout, nil},
		"pending":              {pending, nil},
		"no set":               {noSet, nil},
	}
	for name, testCase := range cases {
		// when
		got, err := fixture.database.MemberCounts.FileMemberCount(ctx, testCase.file)

		// then
		require.NoError(t, err, name)
		assert.Equal(t, testCase.want, got, name)
	}
}
