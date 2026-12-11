package db_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/models"
)

// doneSetWithConformers stores a done coordinate-index set for a model file, with the conformer
// scope its last read stored (none when scope is nil), as the constraint on coordinate_index_sets
// allows each scope.
func (f *modelSearchTestDB) doneSetWithConformers(t *testing.T, artifactID uuid.UUID, scope *models.ConformerScope) {
	t.Helper()
	f.exec(t, `insert into coordinate_index_sets (artifact_id, status, reader_version, read_at) values ($1, 'done', '1.0.0', now())`, artifactID)
	if scope == nil {
		return
	}
	switch *scope {
	case models.ConformerScopeCounted:
		f.exec(t, `update coordinate_index_sets
		           set conformers = 'counted', residues_version = '1.1.0', residues = 0, multi_conformer_residues = 0,
		               read_as_ensemble_type = false
		           where artifact_id = $1`, artifactID)
	case models.ConformerScopeEnsembleModelFrames:
		f.exec(t, `update coordinate_index_sets
		           set conformers = 'ensemble_model_frames', residues_version = '1.1.0', read_as_ensemble_type = false
		           where artifact_id = $1`, artifactID)
	case models.ConformerScopeEnsembleModelType:
		f.exec(t, `update coordinate_index_sets
		           set conformers = 'ensemble_model_type', residues_version = '1.1.0', read_as_ensemble_type = true
		           where artifact_id = $1`, artifactID)
	default:
		require.FailNow(t, "unknown conformer scope in the test", string(*scope))
	}
}

func Test_should_leave_archive_copies_done_when_the_residue_rows_fill_runs_without_archive_copies(t *testing.T) {
	// given: done sets without rows of a counted archive copy and of a file in our bucket.
	fixture := newModelSearchTestDB(t)
	old := time.Now().UTC().Add(-30 * 24 * time.Hour)
	archive := fixture.copiedArchiveArtifact(t, old, old)
	fixture.doneSetWithConformers(t, archive, ptr(models.ConformerScopeCounted))
	own := fixture.storedModelArtifact(t, old)
	fixture.ownStorageChecksum(t, own)
	fixture.doneSetWithConformers(t, own, ptr(models.ConformerScopeCounted))

	// when
	page, err := fixture.database.CoordinateIndex.RequeueForResidueRowsAfter(
		context.Background(), uuid.Nil, 10, "1.0.0", false, time.Now().UTC().Truncate(time.Microsecond))

	// then: only the file in our bucket
	require.NoError(t, err)
	assert.Equal(t, int64(1), page.Requeued)
	assert.Equal(t, models.CoordinateIndexStatusDone, fixture.coordinateIndexSet(t, archive).Status)
	assert.Equal(t, models.CoordinateIndexStatusPending, fixture.coordinateIndexSet(t, own).Status)
}

func Test_should_queue_counted_archive_copies_without_current_rows_when_archive_copies_get_rows(t *testing.T) {
	// given: done sets of archive copies: counted without rows, counted with current rows, an
	// ensemble's, and one never read with counts.
	fixture := newModelSearchTestDB(t)
	old := time.Now().UTC().Add(-30 * 24 * time.Hour)
	counted := fixture.copiedArchiveArtifact(t, old, old)
	fixture.doneSetWithConformers(t, counted, ptr(models.ConformerScopeCounted))
	countedWithRows := fixture.copiedArchiveArtifact(t, old, old)
	fixture.doneSetWithConformers(t, countedWithRows, ptr(models.ConformerScopeCounted))
	fixture.residueRowsSet(t, countedWithRows, "1.0.0")
	ensemble := fixture.copiedArchiveArtifact(t, old, old)
	fixture.doneSetWithConformers(t, ensemble, ptr(models.ConformerScopeEnsembleModelFrames))
	uncounted := fixture.copiedArchiveArtifact(t, old, old)
	fixture.doneSetWithConformers(t, uncounted, nil)

	// when
	page, err := fixture.database.CoordinateIndex.RequeueForResidueRowsAfter(
		context.Background(), uuid.Nil, 10, "1.0.0", true, time.Now().UTC().Truncate(time.Microsecond))

	// then: the counted copy without rows is read again; an ensemble's copy would store an empty set.
	require.NoError(t, err)
	assert.Equal(t, int64(1), page.Requeued)
	set := fixture.coordinateIndexSet(t, counted)
	assert.Equal(t, models.CoordinateIndexStatusPending, set.Status)
	assert.True(t, set.Fill)
	for _, untouched := range []uuid.UUID{countedWithRows, ensemble, uncounted} {
		assert.Equal(t, models.CoordinateIndexStatusDone, fixture.coordinateIndexSet(t, untouched).Status)
	}
}

func Test_should_return_the_scope_and_version_of_the_stored_conformer_counts_when_a_file_was_read(t *testing.T) {
	// given: a counted file, a file typed as an Ensemble, one read without counts, and one never read.
	fixture := newModelSearchTestDB(t)
	ctx := context.Background()
	old := time.Now().UTC().Add(-30 * 24 * time.Hour)
	fileWith := func(scope *models.ConformerScope) uuid.UUID {
		artifactID := fixture.storedModelArtifact(t, old)
		fixture.doneSetWithConformers(t, artifactID, scope)
		return artifactID
	}
	countedFile := fileWith(ptr(models.ConformerScopeCounted))
	ensembleFile := fileWith(ptr(models.ConformerScopeEnsembleModelType))
	uncountedFile := fileWith(nil)

	// when
	countedRead, countedErr := fixture.database.CoordinateIndex.ConformerCountsReadOf(ctx, countedFile)
	ensembleRead, ensembleErr := fixture.database.CoordinateIndex.ConformerCountsReadOf(ctx, ensembleFile)
	uncountedRead, uncountedErr := fixture.database.CoordinateIndex.ConformerCountsReadOf(ctx, uncountedFile)
	unreadRead, unreadErr := fixture.database.CoordinateIndex.ConformerCountsReadOf(ctx, uuid.New())

	// then: the scope, and the read time the set states.
	require.NoError(t, errors.Join(countedErr, ensembleErr, uncountedErr, unreadErr))
	require.NotNil(t, countedRead)
	require.NotNil(t, ensembleRead)
	assert.Equal(t, models.ConformerScopeCounted, countedRead.Scope)
	assert.True(t, fixture.coordinateIndexSet(t, countedFile).ReadAt.Equal(countedRead.ReadAt))
	assert.Equal(t, models.ConformerScopeEnsembleModelType, ensembleRead.Scope)
	assert.True(t, fixture.coordinateIndexSet(t, ensembleFile).ReadAt.Equal(ensembleRead.ReadAt))
	assert.Nil(t, uncountedRead)
	assert.Nil(t, unreadRead)
}

func Test_should_queue_files_whose_rows_are_older_than_their_last_read_when_the_residue_rows_fill_runs(t *testing.T) {
	// given: two files in our bucket with current rows; one was read again later without rows (residue
	// rows off), so its rows are from an earlier read than its counts.
	fixture := newModelSearchTestDB(t)
	old := time.Now().UTC().Add(-30 * 24 * time.Hour)
	fileWithRows := func() uuid.UUID {
		artifactID := fixture.storedModelArtifact(t, old)
		fixture.ownStorageChecksum(t, artifactID)
		fixture.doneSetWithConformers(t, artifactID, ptr(models.ConformerScopeCounted))
		fixture.residueRowsSet(t, artifactID, "1.0.0")
		return artifactID
	}
	sameRead := fileWithRows()
	readAgain := fileWithRows()
	fixture.exec(t, `update coordinate_index_sets set read_at = read_at + interval '1 minute' where artifact_id = $1`, readAgain)

	// when
	page, err := fixture.database.CoordinateIndex.RequeueForResidueRowsAfter(
		context.Background(), uuid.Nil, 10, "1.0.0", false, time.Now().UTC().Truncate(time.Microsecond))

	// then: the file read again gets rows from its last read; the other keeps its rows.
	require.NoError(t, err)
	assert.Equal(t, int64(1), page.Requeued)
	assert.Equal(t, models.CoordinateIndexStatusPending, fixture.coordinateIndexSet(t, readAgain).Status)
	assert.Equal(t, models.CoordinateIndexStatusDone, fixture.coordinateIndexSet(t, sameRead).Status)
}
