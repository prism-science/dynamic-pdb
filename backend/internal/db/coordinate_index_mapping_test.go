package db_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/models"
)

// mappedSet gives a model file a done set whose last read looked for the deposited mmCIF at
// checkedAt, was saved at readAt and recorded a residue mapping outcome.
func (f *modelSearchTestDB) mappedSet(t *testing.T, artifactID uuid.UUID, mapping models.ResidueMapping, checkedAt time.Time, readAt time.Time) {
	t.Helper()
	f.exec(t, `insert into coordinate_index_sets (artifact_id, status, reader_version, read_at, residue_mapping, residue_mapping_checked_at)
	           values ($1, 'done', '1.1.0', $2, $3, $4)`, artifactID, readAt, string(mapping), checkedAt)
}

// countedBeforeMappingSet gives a model file a done set counted with author numbering before
// residue_mapping existed: no outcome recorded.
func (f *modelSearchTestDB) countedBeforeMappingSet(t *testing.T, artifactID uuid.UUID, readAt time.Time) {
	t.Helper()
	f.exec(t, `insert into coordinate_index_sets (artifact_id, status, reader_version, read_at, residues_version, conformers,
	                                             residue_key, residues, multi_conformer_residues, read_as_ensemble_type)
	           values ($1, 'done', '1.1.0', $2, '1.1.0', 'counted', 'author', 2, 1, false)`, artifactID, readAt)
}

// copyRecorded records the checksum job's copy of a file at checkedAt.
func (f *modelSearchTestDB) copyRecorded(t *testing.T, artifactID uuid.UUID, checkedAt time.Time) {
	t.Helper()
	f.exec(t, `insert into artifact_checksums (artifact_id, status, sha256, size_bytes, checked_at, copy_status, stored_uri)
	           values ($1, 'verified', $2, 100, $3, 'copied', 'https://bucket.example.org/copies/7ABC.cif')`,
		artifactID, strings.Repeat("a", 64), checkedAt)
}

func (f *modelSearchTestDB) setStatus(t *testing.T, artifactID uuid.UUID) string {
	t.Helper()
	var status string
	require.NoError(t, f.sql.Get(&status, `select status from coordinate_index_sets where artifact_id = $1`, artifactID))
	return status
}

func Test_should_queue_a_file_again_when_its_entrys_deposited_file_is_copied_after_the_read(t *testing.T) {
	// given: an entry whose Deposited model was added long ago; its file is copied in the window.
	fixture := newModelSearchTestDB(t)
	ctx := context.Background()
	since := fixture.clock.Add(time.Hour)
	entry := fixture.entry(t, map[string]any{})
	deposited := fixture.model(t, entry, map[string]any{"model_type": "Deposited"})
	fixture.copyRecorded(t, deposited.coordinateFile, since.Add(2*time.Minute))
	readBefore := fixture.model(t, entry, map[string]any{"model_type": "Multiconformer"})
	fixture.mappedSet(t, readBefore.coordinateFile, models.ResidueMappingDepositedUnavailable, since.Add(time.Minute), since.Add(time.Minute))
	// Looked before the copy, saved after it: a copy recorded while the file was being read.
	savedAfter := fixture.model(t, entry, map[string]any{"model_type": "Multiconformer"})
	fixture.mappedSet(t, savedAfter.coordinateFile, models.ResidueMappingDepositedUnavailable, since.Add(time.Minute), since.Add(5*time.Minute))
	countedBefore := fixture.model(t, entry, map[string]any{"model_type": "Multiconformer"})
	fixture.countedBeforeMappingSet(t, countedBefore.coordinateFile, since.Add(time.Minute))
	readAfter := fixture.model(t, entry, map[string]any{"model_type": "Multiconformer"})
	fixture.mappedSet(t, readAfter.coordinateFile, models.ResidueMappingDepositedUnavailable, since.Add(5*time.Minute), since.Add(5*time.Minute))
	alreadyMapped := fixture.model(t, entry, map[string]any{"model_type": "Multiconformer"})
	fixture.mappedSet(t, alreadyMapped.coordinateFile, models.ResidueMappingMapped, since.Add(time.Minute), since.Add(time.Minute))
	unusable := fixture.model(t, entry, map[string]any{"model_type": "Multiconformer"})
	fixture.mappedSet(t, unusable.coordinateFile, models.ResidueMappingDepositedUnusable, since.Add(time.Minute), since.Add(time.Minute))
	otherEntry := fixture.model(t, fixture.entry(t, map[string]any{}), map[string]any{"model_type": "Multiconformer"})
	fixture.mappedSet(t, otherEntry.coordinateFile, models.ResidueMappingDepositedUnavailable, since.Add(time.Minute), since.Add(time.Minute))

	// when
	queued, err := fixture.database.CoordinateIndex.RequeueForDepositedFiles(ctx, since, since.Add(10*time.Minute), models.ResidueMappingRetries{Counts: true, ResidueRows: true})

	// then: the files that looked for the deposited mmCIF before the copy, whose mapping could
	// change, are queued.
	require.NoError(t, err)
	assert.Equal(t, int64(3), queued)
	assert.Equal(t, "pending", fixture.setStatus(t, readBefore.coordinateFile))
	assert.Equal(t, "pending", fixture.setStatus(t, savedAfter.coordinateFile), "looked before the copy, saved after it")
	assert.Equal(t, "pending", fixture.setStatus(t, countedBefore.coordinateFile), "counted before outcomes were recorded")
	assert.Equal(t, "done", fixture.setStatus(t, readAfter.coordinateFile), "looked after the copy")
	assert.Equal(t, "done", fixture.setStatus(t, alreadyMapped.coordinateFile), "already mapped")
	assert.Equal(t, "done", fixture.setStatus(t, unusable.coordinateFile), "a copy does not change an unusable file")
	assert.Equal(t, "done", fixture.setStatus(t, otherEntry.coordinateFile), "another entry")
}

func Test_should_queue_a_file_again_when_its_entry_gains_a_deposited_model_after_the_read(t *testing.T) {
	// given: an entry without a Deposited model when its files were read; one is added in the window.
	fixture := newModelSearchTestDB(t)
	ctx := context.Background()
	since := fixture.clock.Add(time.Hour)
	entry := fixture.entry(t, map[string]any{})
	readBefore := fixture.model(t, entry, map[string]any{"model_type": "Multiconformer"})
	fixture.mappedSet(t, readBefore.coordinateFile, models.ResidueMappingNoDepositedModel, since.Add(time.Minute), since.Add(time.Minute))
	readAfter := fixture.model(t, entry, map[string]any{"model_type": "Multiconformer"})
	fixture.mappedSet(t, readAfter.coordinateFile, models.ResidueMappingNoDepositedModel, since.Add(time.Hour), since.Add(time.Hour))
	fixture.clock = since.Add(2 * time.Minute)
	fixture.model(t, entry, map[string]any{"model_type": "Deposited"})

	// when
	queued, err := fixture.database.CoordinateIndex.RequeueForDepositedFiles(ctx, since, since.Add(2*time.Hour), models.ResidueMappingRetries{Counts: true, ResidueRows: true})

	// then
	require.NoError(t, err)
	assert.Equal(t, int64(1), queued)
	assert.Equal(t, "pending", fixture.setStatus(t, readBefore.coordinateFile))
	assert.Equal(t, "done", fixture.setStatus(t, readAfter.coordinateFile), "read after the Deposited model was added")
}

func Test_should_queue_nothing_when_no_deposited_model_or_copy_is_new_since_the_window_start(t *testing.T) {
	// given: the Deposited model and its copy are older than the window.
	fixture := newModelSearchTestDB(t)
	ctx := context.Background()
	entry := fixture.entry(t, map[string]any{})
	deposited := fixture.model(t, entry, map[string]any{"model_type": "Deposited"})
	fixture.copyRecorded(t, deposited.coordinateFile, fixture.tick())
	qfit := fixture.model(t, entry, map[string]any{"model_type": "Multiconformer"})
	fixture.mappedSet(t, qfit.coordinateFile, models.ResidueMappingDepositedUnavailable, fixture.clock.Add(-time.Hour), fixture.clock.Add(-time.Hour))
	since := fixture.clock.Add(time.Hour)

	// when
	queued, err := fixture.database.CoordinateIndex.RequeueForDepositedFiles(ctx, since, since.Add(time.Minute), models.ResidueMappingRetries{Counts: true, ResidueRows: true})

	// then
	require.NoError(t, err)
	assert.Equal(t, int64(0), queued)
	assert.Equal(t, "done", fixture.setStatus(t, qfit.coordinateFile))
}

func Test_should_store_and_read_the_residue_mapping_with_the_conformer_counts(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	artifactID := fixture.storedModelArtifact(t, time.Now().UTC())
	fixture.exec(t, `insert into coordinate_index_sets (artifact_id) values ($1)`, artifactID)
	counted := countedConformers(models.ResidueConformerCount{ResidueType: "LYS", ConformerCount: 2, Residues: 1})
	counted.Key = ptr(models.ResidueKeyAuthor)
	checkedAt := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	counted.Mapping = &models.FileResidueMapping{Outcome: models.ResidueMappingDepositedUnavailable, CheckedAt: checkedAt}

	// when
	err := fixture.saveWithConformers(t, artifactID, storeConformers(counted))

	// then
	require.NoError(t, err)
	stored := fixture.coordinateIndexSet(t, artifactID).Conformers.Mapping
	require.NotNil(t, stored)
	assert.Equal(t, models.ResidueMappingDepositedUnavailable, stored.Outcome)
	assert.True(t, checkedAt.Equal(stored.CheckedAt), "checked at %s, stored %s", checkedAt, stored.CheckedAt)
}

func Test_should_refuse_a_residue_mapping_the_table_does_not_know_or_without_its_time(t *testing.T) {
	cases := map[string]string{
		"an unknown outcome":      `residue_mapping = 'guessed', residue_mapping_checked_at = now()`,
		"an outcome with no time": `residue_mapping = 'mapped', residue_mapping_checked_at = null`,
		"a time with no outcome":  `residue_mapping = null, residue_mapping_checked_at = now()`,
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			fixture := newModelSearchTestDB(t)
			artifactID := fixture.storedModelArtifact(t, time.Now().UTC())
			fixture.exec(t, `insert into coordinate_index_sets (artifact_id) values ($1)`, artifactID)

			// when
			_, err := fixture.sql.Exec(`update coordinate_index_sets set `+set+` where artifact_id = $1`, artifactID)

			// then
			require.ErrorContains(t, err, "coordinate_index_sets_residue_mapping_check")
		})
	}
}
