package db_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
)

// residueRowsWrite is a coordinate read's rows of a two-residue file: the first residue split into
// conformers A and B, the second whole.
func residueRowsWrite(softwareVersion string, bIso float64) db.ResidueValueSetWrite {
	authSeq1, authSeq2 := 10, 11
	conformers := 2
	single := 1
	occupancyA, occupancyB, whole := 0.6, 0.4, 1.0
	bA, bB := bIso+1, bIso+2
	return db.ResidueValueSetWrite{
		Producer:     residuevalues.ProducerCoordinateRead,
		RulesVersion: softwareVersion,
		Rows: []residuevalues.Row{
			{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "SER", AuthAsymID: "A", AuthSeqID: &authSeq1, Key: residuevalues.KeyLabel,
				BIso: &bIso, Occupancy: &whole, ConformerCount: &conformers},
			{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "SER", AuthAsymID: "A", AuthSeqID: &authSeq1, AltID: "A",
				Key: residuevalues.KeyLabel, BIso: &bA, Occupancy: &occupancyA},
			{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "SER", AuthAsymID: "A", AuthSeqID: &authSeq1, AltID: "B",
				Key: residuevalues.KeyLabel, BIso: &bB, Occupancy: &occupancyB},
			{LabelAsymID: "A", LabelSeqID: 2, LabelCompID: "GLY", AuthAsymID: "A", AuthSeqID: &authSeq2, Key: residuevalues.KeyLabel,
				BIso: &bIso, Occupancy: &whole, ConformerCount: &single},
		},
		Residues:           2,
		ConformerRows:      2,
		UnnumberedResidues: 1,
		RunName:            "residue rows read",
		SoftwareName:       "dynamic-pdb cif reader",
		SoftwareVersion:    softwareVersion,
		Parameters:         map[string]any{"file_residue_key": "label", "residue_rows_version": softwareVersion},
	}
}

// saveResidueRows saves a read of a pending model file with no chains and the given residue rows.
func (f *modelSearchTestDB) saveResidueRows(t *testing.T, artifactID uuid.UUID, readAt time.Time, rows *db.ResidueValueSetWrite) error {
	t.Helper()
	return f.database.SaveCoordinateIndex(context.Background(), db.SaveCoordinateIndexParams{
		ArtifactID: artifactID, ReaderVersion: "1.0.0", ReadAt: readAt,
		Resolve: func(models.ModelFileFASTA) (db.ResolvedIndex, error) {
			return db.ResolvedIndex{}, nil
		},
		ResidueRows: rows,
	})
}

func (f *modelSearchTestDB) residueValueSet(t *testing.T, artifactID uuid.UUID) *models.ResidueValueSet {
	t.Helper()
	set, err := f.database.ResidueValueSets.Get(context.Background(), artifactID, residuevalues.ProducerCoordinateRead)
	require.NoError(t, err)
	return set
}

func (f *modelSearchTestDB) countRuns(t *testing.T) int {
	t.Helper()
	var count int
	require.NoError(t, f.sql.Get(&count, `select count(*) from runs`))
	return count
}

// ownStorageChecksum records the checksum job's check of a file already in our bucket.
func (f *modelSearchTestDB) ownStorageChecksum(t *testing.T, artifactID uuid.UUID) {
	t.Helper()
	f.exec(t, `insert into artifact_checksums (artifact_id, status, sha256, size_bytes, checked_at, copy_status)
	           values ($1, 'verified', $2, 100, now(), 'own_storage')`, artifactID, strings.Repeat("b", 64))
}

// residueRowsSet stores residue rows of rulesVersion for a file directly, under a new run.
func (f *modelSearchTestDB) residueRowsSet(t *testing.T, artifactID uuid.UUID, rulesVersion string) {
	t.Helper()
	runID := uuid.New()
	f.exec(t, `insert into runs (id, name, created_by) values ($1, 'residue rows read', $2)`, runID, f.userID)
	data, err := residuevalues.Encode(nil)
	require.NoError(t, err)
	// The rows have the read time of the file's set, as the job saves both in one read.
	f.exec(t, `insert into residue_value_sets (artifact_id, producer, run_id, rules_version, read_at, residues, conformer_rows,
	                                          unnumbered_residues, data)
	           values ($1, 'coordinate_read', $2, $3,
	                   coalesce((select read_at from coordinate_index_sets where artifact_id = $1), now()), 0, 0, 0, $4)`,
		artifactID, runID, rulesVersion, data)
}

func Test_should_store_the_rows_under_a_new_run_when_a_read_first_saves_residue_rows(t *testing.T) {
	// given: a pending model file with a declared checksum.
	fixture := newModelSearchTestDB(t)
	artifactID := uuid.New()
	sha256 := strings.Repeat("c", 64)
	fixture.exec(t, `insert into artifacts (id, name, level, type, uri, sha256, created_by, created_at)
	                 values ($1, 'model.cif', 'L2', 'model', $2, $3, $4, now())`,
		artifactID, "https://bucket.example.org/e1/models/m1/artifacts/"+artifactID.String()+"/model.cif", sha256, fixture.userID)
	fixture.exec(t, `insert into coordinate_index_sets (artifact_id) values ($1)`, artifactID)
	readAt := time.Now().UTC().Truncate(time.Microsecond)
	write := residueRowsWrite("1.0.0", 18.5)
	checkedAt := readAt.Add(-time.Second)
	write.Mapping = &models.FileResidueMapping{Outcome: models.ResidueMappingMapped, CheckedAt: checkedAt}
	runsBefore := fixture.countRuns(t)

	// when
	require.NoError(t, fixture.saveResidueRows(t, artifactID, readAt, &write))

	// then: the rows, their counts and mapping, and the run that names their source.
	set := fixture.residueValueSet(t, artifactID)
	assert.Equal(t, write.Rows, set.Rows)
	assert.Equal(t, residuevalues.ProducerCoordinateRead, set.Producer)
	assert.Equal(t, "1.0.0", set.RulesVersion)
	assert.True(t, readAt.Equal(set.ReadAt))
	assert.Equal(t, 2, set.Residues)
	assert.Equal(t, 2, set.ConformerRows)
	assert.Equal(t, 1, set.UnnumberedResidues)
	require.NotNil(t, set.Mapping)
	assert.Equal(t, models.ResidueMappingMapped, set.Mapping.Outcome)
	assert.True(t, checkedAt.Equal(set.Mapping.CheckedAt))
	assert.Equal(t, ptr("dynamic-pdb cif reader"), set.SoftwareName)
	assert.Equal(t, ptr("1.0.0"), set.SoftwareVersion)
	assert.Equal(t, map[string]any{"file_residue_key": "label", "residue_rows_version": "1.0.0"}, set.Parameters)
	assert.Equal(t, &sha256, set.ArtifactSHA256)
	assert.Equal(t, runsBefore+1, fixture.countRuns(t))
	var createdBy string
	require.NoError(t, fixture.sql.Get(&createdBy, `select created_by::text from runs where id = $1`, set.RunID))
	assert.Equal(t, models.SystemUserID, createdBy)
	assert.Equal(t, models.CoordinateIndexStatusDone, fixture.coordinateIndexSet(t, artifactID).Status)
}

func Test_should_rewrite_the_run_and_replace_the_rows_when_the_file_is_read_again(t *testing.T) {
	// given: a file whose rows were saved once, then queued again.
	fixture := newModelSearchTestDB(t)
	artifactID := fixture.storedModelArtifact(t, time.Now().UTC())
	fixture.exec(t, `insert into coordinate_index_sets (artifact_id) values ($1)`, artifactID)
	readAt := time.Now().UTC().Truncate(time.Microsecond)
	first := residueRowsWrite("1.0.0", 18.5)
	first.Mapping = &models.FileResidueMapping{Outcome: models.ResidueMappingNoDepositedModel, CheckedAt: readAt}
	require.NoError(t, fixture.saveResidueRows(t, artifactID, readAt, &first))
	firstRun := fixture.residueValueSet(t, artifactID).RunID
	runsAfterFirst := fixture.countRuns(t)
	fixture.exec(t, `update coordinate_index_sets set status = 'pending' where artifact_id = $1`, artifactID)

	// when: a newer reader reads it again, with no mapping needed.
	second := residueRowsWrite("1.1.0", 30)
	second.Rows = second.Rows[3:]
	second.Residues, second.ConformerRows, second.UnnumberedResidues = 1, 0, 0
	require.NoError(t, fixture.saveResidueRows(t, artifactID, readAt.Add(time.Minute), &second))

	// then: the second read's rows under the same run, rewritten; no new run.
	set := fixture.residueValueSet(t, artifactID)
	assert.Equal(t, second.Rows, set.Rows)
	assert.Equal(t, "1.1.0", set.RulesVersion)
	assert.Equal(t, 1, set.Residues)
	assert.Equal(t, 0, set.ConformerRows)
	assert.Equal(t, 0, set.UnnumberedResidues)
	assert.Nil(t, set.Mapping)
	assert.Equal(t, firstRun, set.RunID)
	assert.Equal(t, ptr("1.1.0"), set.SoftwareVersion)
	assert.Equal(t, "1.1.0", set.Parameters["residue_rows_version"])
	assert.Equal(t, runsAfterFirst, fixture.countRuns(t))
	var finishedAt time.Time
	require.NoError(t, fixture.sql.Get(&finishedAt, `select finished_at from runs where id = $1`, firstRun))
	assert.True(t, readAt.Add(time.Minute).Equal(finishedAt))
}

func Test_should_keep_the_stored_rows_when_a_read_saves_without_residue_rows(t *testing.T) {
	// given: a file whose rows were saved once, then queued again.
	fixture := newModelSearchTestDB(t)
	artifactID := fixture.storedModelArtifact(t, time.Now().UTC())
	fixture.exec(t, `insert into coordinate_index_sets (artifact_id) values ($1)`, artifactID)
	readAt := time.Now().UTC().Truncate(time.Microsecond)
	write := residueRowsWrite("1.0.0", 18.5)
	require.NoError(t, fixture.saveResidueRows(t, artifactID, readAt, &write))
	fixture.exec(t, `update coordinate_index_sets set status = 'pending' where artifact_id = $1`, artifactID)

	// when: the job reads it with residue rows off.
	require.NoError(t, fixture.saveResidueRows(t, artifactID, readAt.Add(time.Minute), nil))

	// then
	set := fixture.residueValueSet(t, artifactID)
	assert.Equal(t, write.Rows, set.Rows)
	assert.True(t, readAt.Equal(set.ReadAt))
}

// memberReportFile is a member report already in our bucket, as the job hands it to the save.
func memberReportFile() db.ResidueValueSetReport {
	id := uuid.New()
	uri := "https://bucket.example.org/e1/models/m1/artifacts/" + id.String() + "/residue-member-report.csv.gz"
	sha := strings.Repeat("d", 64)
	format := "csv.gz"
	size := int64(120)
	return db.ResidueValueSetReport{File: models.Artifact{
		ID: id, Name: "residue-member-report.csv.gz", Level: models.ArtifactLevelL3, Type: models.ArtifactTypeOther,
		URI: &uri, SHA256: &sha, Format: &format, SizeBytes: &size, Metadata: map[string]any{},
		CreatedBy: uuid.MustParse(models.SystemUserID),
	}}
}

// runFiles lists a run's file links as "direction artifact".
func (f *modelSearchTestDB) runFiles(t *testing.T, runID uuid.UUID) []string {
	t.Helper()
	var links []string
	require.NoError(t, f.sql.Select(&links,
		`select direction || ' ' || artifact_id::text from run_artifacts where run_id = $1 order by direction`, runID))
	return links
}

func Test_should_record_the_report_under_a_new_run_with_the_model_file_as_input_when_a_read_writes_one(t *testing.T) {
	// given: a file whose rows were saved once, then queued again.
	fixture := newModelSearchTestDB(t)
	artifactID := fixture.storedModelArtifact(t, time.Now().UTC())
	fixture.exec(t, `insert into coordinate_index_sets (artifact_id) values ($1)`, artifactID)
	readAt := time.Now().UTC().Truncate(time.Microsecond)
	first := residueRowsWrite("1.0.0", 18.5)
	require.NoError(t, fixture.saveResidueRows(t, artifactID, readAt, &first))
	firstRun := fixture.residueValueSet(t, artifactID).RunID
	runsAfterFirst := fixture.countRuns(t)
	fixture.exec(t, `update coordinate_index_sets set status = 'pending' where artifact_id = $1`, artifactID)

	// when: the next read writes a member report.
	second := residueRowsWrite("1.0.0", 30)
	report := memberReportFile()
	second.Report = &report
	require.NoError(t, fixture.saveResidueRows(t, artifactID, readAt.Add(time.Minute), &second))

	// then: the set moves to a new run whose output is the report and input the model file; the
	// first run is left as it was, since a run's file links are written once.
	set := fixture.residueValueSet(t, artifactID)
	assert.NotEqual(t, firstRun, set.RunID)
	assert.Equal(t, runsAfterFirst+1, fixture.countRuns(t))
	assert.Equal(t, []string{"input " + artifactID.String(), "output " + report.File.ID.String()}, fixture.runFiles(t, set.RunID))
	assert.Empty(t, fixture.runFiles(t, firstRun))
	var name, uri, level, artifactType string
	require.NoError(t, fixture.sql.QueryRow(`select name, uri, level, type from artifacts where id = $1`, report.File.ID).
		Scan(&name, &uri, &level, &artifactType))
	assert.Equal(t, "residue-member-report.csv.gz", name)
	assert.Equal(t, *report.File.URI, uri)
	assert.Equal(t, "L3", level)
	assert.Equal(t, "other", artifactType)
	var indexSets int
	require.NoError(t, fixture.sql.Get(&indexSets, `select count(*) from coordinate_index_sets where artifact_id = $1`, report.File.ID))
	assert.Zero(t, indexSets, "a report is not a model file")
}

func Test_should_give_the_next_read_a_new_run_when_the_run_has_a_report(t *testing.T) {
	// given: rows saved with a member report.
	fixture := newModelSearchTestDB(t)
	artifactID := fixture.storedModelArtifact(t, time.Now().UTC())
	fixture.exec(t, `insert into coordinate_index_sets (artifact_id) values ($1)`, artifactID)
	readAt := time.Now().UTC().Truncate(time.Microsecond)
	first := residueRowsWrite("1.0.0", 18.5)
	report := memberReportFile()
	first.Report = &report
	require.NoError(t, fixture.saveResidueRows(t, artifactID, readAt, &first))
	reportRun := fixture.residueValueSet(t, artifactID).RunID
	fixture.exec(t, `update coordinate_index_sets set status = 'pending' where artifact_id = $1`, artifactID)

	// when: a read with reports off.
	second := residueRowsWrite("1.1.0", 30)
	require.NoError(t, fixture.saveResidueRows(t, artifactID, readAt.Add(time.Minute), &second))

	// then: the report's run still describes the read that wrote it.
	set := fixture.residueValueSet(t, artifactID)
	assert.NotEqual(t, reportRun, set.RunID)
	assert.Empty(t, fixture.runFiles(t, set.RunID))
	var version string
	require.NoError(t, fixture.sql.Get(&version, `select software_version from runs where id = $1`, reportRun))
	assert.Equal(t, "1.0.0", version)
}

func Test_should_find_the_model_a_file_was_uploaded_for_when_its_member_report_is_stored(t *testing.T) {
	// given: a file used by a model of an entry, and a file no model uses.
	fixture := newModelSearchTestDB(t)
	used := fixture.storedModelArtifact(t, time.Now().UTC())
	unused := fixture.storedModelArtifact(t, time.Now().UTC())
	entry := fixture.entry(t, map[string]any{})
	fixture.modelUsingFile(t, entry, used)

	// when
	model, err := fixture.database.CoordinateIndex.ModelOfFile(context.Background(), used)
	none, noneErr := fixture.database.CoordinateIndex.ModelOfFile(context.Background(), unused)

	// then
	require.NoError(t, err)
	require.NoError(t, noneErr)
	require.NotNil(t, model)
	assert.Equal(t, entry.id, model.EntryID)
	assert.Equal(t, entry.id+"_m_001", model.ModelID)
	assert.Nil(t, none)
}

func Test_should_store_nothing_when_the_residue_rows_cannot_be_encoded(t *testing.T) {
	// given: a pending file and rows with a conformer count the stored form cannot hold.
	fixture := newModelSearchTestDB(t)
	artifactID := fixture.storedModelArtifact(t, time.Now().UTC())
	fixture.exec(t, `insert into coordinate_index_sets (artifact_id) values ($1)`, artifactID)
	write := residueRowsWrite("1.0.0", 18.5)
	tooMany := 256
	write.Rows[0].ConformerCount = &tooMany
	runsBefore := fixture.countRuns(t)

	// when
	err := fixture.saveResidueRows(t, artifactID, time.Now().UTC(), &write)

	// then: the whole save is refused; the set stays pending.
	require.Error(t, err)
	assert.ErrorContains(t, err, "encode residue rows")
	_, getErr := fixture.database.ResidueValueSets.Get(context.Background(), artifactID, residuevalues.ProducerCoordinateRead)
	require.ErrorIs(t, getErr, db.ErrResidueValueSetNotFound)
	assert.Equal(t, models.CoordinateIndexStatusPending, fixture.coordinateIndexSet(t, artifactID).Status)
	assert.Equal(t, runsBefore, fixture.countRuns(t))
}

func Test_should_refuse_a_producer_it_does_not_define_when_residue_rows_are_read(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)

	// when
	_, err := fixture.database.ResidueValueSets.Get(context.Background(), uuid.New(), residuevalues.Producer("rmsf"))

	// then
	require.ErrorContains(t, err, `unknown residue value producer "rmsf"`)
}

func Test_should_queue_own_files_page_by_page_when_their_residue_rows_are_missing_or_from_another_version(t *testing.T) {
	// given: done sets of files in our bucket without rows, with rows of an older version and with
	// rows of the current version; an archive copy without rows; a file in our bucket the checksum
	// job has not checked yet; one the checksum job found in our bucket under another key; an
	// external file never copied; a pending set.
	fixture := newModelSearchTestDB(t)
	ctx := context.Background()
	old := time.Now().UTC().Add(-30 * 24 * time.Hour)
	doneSet := func(artifactID uuid.UUID) {
		fixture.exec(t, `insert into coordinate_index_sets (artifact_id, status, reader_version, read_at) values ($1, 'done', '1.0.0', now())`, artifactID)
	}
	withoutRows := fixture.storedModelArtifact(t, old)
	fixture.ownStorageChecksum(t, withoutRows)
	doneSet(withoutRows)
	olderRows := fixture.storedModelArtifact(t, old)
	fixture.ownStorageChecksum(t, olderRows)
	doneSet(olderRows)
	fixture.residueRowsSet(t, olderRows, "0.9.0")
	currentRows := fixture.storedModelArtifact(t, old)
	fixture.ownStorageChecksum(t, currentRows)
	doneSet(currentRows)
	fixture.residueRowsSet(t, currentRows, "1.0.0")
	archive := fixture.copiedArchiveArtifact(t, old, old)
	doneSet(archive)
	unchecked := fixture.storedModelArtifact(t, old)
	doneSet(unchecked)
	otherKey := uuid.New()
	fixture.exec(t, `insert into artifacts (id, name, level, type, uri, created_by, created_at)
	                 values ($1, 'model.cif', 'L2', 'model', 'https://bucket.example.org/legacy/model.cif', $2, $3)`,
		otherKey, fixture.userID, old)
	fixture.ownStorageChecksum(t, otherKey)
	doneSet(otherKey)
	external := uuid.New()
	fixture.exec(t, `insert into artifacts (id, name, level, type, uri, created_by, created_at)
	                 values ($1, 'model.cif', 'L2', 'model', 'https://example.org/models/model.cif', $2, $3)`,
		external, fixture.userID, old)
	doneSet(external)
	pending := fixture.storedModelArtifact(t, old)
	fixture.ownStorageChecksum(t, pending)
	fixture.exec(t, `insert into coordinate_index_sets (artifact_id) values ($1)`, pending)
	now := time.Now().UTC().Truncate(time.Microsecond)

	// when: pages of 2 sets.
	requeued := int64(0)
	scanned := 0
	after := uuid.Nil
	for {
		page, err := fixture.database.CoordinateIndex.RequeueForResidueRowsAfter(ctx, after, 2, "1.0.0", false, now)
		require.NoError(t, err)
		requeued += page.Requeued
		scanned += page.Scanned
		if page.Scanned < 2 {
			break
		}
		after = page.LastArtifactID
	}

	// then: the own files without current rows go back to pending as fill rows, checked by the
	// checksum job or not, in their artifact's folder or not.
	assert.Equal(t, int64(4), requeued)
	assert.Equal(t, 8, scanned)
	for _, artifactID := range []uuid.UUID{withoutRows, olderRows, unchecked, otherKey} {
		set := fixture.coordinateIndexSet(t, artifactID)
		assert.Equal(t, models.CoordinateIndexStatusPending, set.Status)
		assert.True(t, set.Fill)
	}
	assert.Equal(t, models.CoordinateIndexStatusDone, fixture.coordinateIndexSet(t, currentRows).Status, "current rows")
	assert.Equal(t, models.CoordinateIndexStatusDone, fixture.coordinateIndexSet(t, archive).Status, "archive copy")
	assert.Equal(t, models.CoordinateIndexStatusDone, fixture.coordinateIndexSet(t, external).Status, "external file")
	assert.False(t, fixture.coordinateIndexSet(t, pending).Fill, "pending sets stay as they are")
}

func Test_should_refuse_a_residue_rows_page_when_its_limit_or_version_is_missing(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	ctx := context.Background()

	// when
	_, noLimit := fixture.database.CoordinateIndex.RequeueForResidueRowsAfter(ctx, uuid.Nil, 0, "1.0.0", false, time.Now())
	_, noVersion := fixture.database.CoordinateIndex.RequeueForResidueRowsAfter(ctx, uuid.Nil, 10, "", false, time.Now())

	// then
	require.ErrorContains(t, noLimit, "page limit must be positive")
	require.ErrorContains(t, noVersion, "residue rows version must not be empty")
}

func Test_should_queue_a_file_again_when_its_residue_rows_found_no_deposited_model_and_the_entry_gains_one(t *testing.T) {
	// given: Ensemble files with several model frames, whose conformer counts need no mapping, so
	// their sets record none; their residue rows looked for the deposited mmCIF and found no
	// Deposited model, before or after the window's event.
	fixture := newModelSearchTestDB(t)
	ctx := context.Background()
	since := fixture.clock.Add(time.Hour)
	entry := fixture.entry(t, map[string]any{})
	doneEnsembleSet := func(artifactID uuid.UUID, readAt time.Time) {
		fixture.exec(t, `insert into coordinate_index_sets (artifact_id, status, reader_version, read_at, residues_version,
		                                                   conformers, read_as_ensemble_type)
		                 values ($1, 'done', '1.1.0', $2, '1.1.0', 'ensemble_model_frames', true)`, artifactID, readAt)
	}
	rowsLooked := func(artifactID uuid.UUID, mapping models.ResidueMapping, checkedAt time.Time) {
		fixture.residueRowsSet(t, artifactID, "1.0.0")
		fixture.exec(t, `update residue_value_sets set residue_mapping = $2, residue_mapping_checked_at = $3 where artifact_id = $1`,
			artifactID, string(mapping), checkedAt)
	}
	lookedBefore := fixture.model(t, entry, map[string]any{"model_type": "Ensemble"})
	doneEnsembleSet(lookedBefore.coordinateFile, since.Add(time.Minute))
	rowsLooked(lookedBefore.coordinateFile, models.ResidueMappingNoDepositedModel, since.Add(time.Minute))
	lookedAfter := fixture.model(t, entry, map[string]any{"model_type": "Ensemble"})
	doneEnsembleSet(lookedAfter.coordinateFile, since.Add(time.Hour))
	rowsLooked(lookedAfter.coordinateFile, models.ResidueMappingNoDepositedModel, since.Add(time.Hour))
	mapped := fixture.model(t, entry, map[string]any{"model_type": "Ensemble"})
	doneEnsembleSet(mapped.coordinateFile, since.Add(time.Minute))
	rowsLooked(mapped.coordinateFile, models.ResidueMappingMapped, since.Add(time.Minute))
	fixture.clock = since.Add(2 * time.Minute)
	fixture.model(t, entry, map[string]any{"model_type": "Deposited"})

	// when
	queued, err := fixture.database.CoordinateIndex.RequeueForDepositedFiles(ctx, since, since.Add(2*time.Hour), models.ResidueMappingRetries{Counts: true, ResidueRows: true})

	// then
	require.NoError(t, err)
	assert.Equal(t, int64(1), queued)
	assert.Equal(t, "pending", fixture.setStatus(t, lookedBefore.coordinateFile))
	assert.Equal(t, "done", fixture.setStatus(t, lookedAfter.coordinateFile), "looked after the Deposited model was added")
	assert.Equal(t, "done", fixture.setStatus(t, mapped.coordinateFile), "already mapped")
}

func Test_should_retry_only_the_outcomes_the_job_still_writes_when_the_entry_gains_a_deposited_model(t *testing.T) {
	// given: a file whose conformer counts found no Deposited model, and an Ensemble file whose
	// residue rows found none, both before the entry gained one.
	fixture := newModelSearchTestDB(t)
	ctx := context.Background()
	since := fixture.clock.Add(time.Hour)
	entry := fixture.entry(t, map[string]any{})
	countsLooked := fixture.model(t, entry, map[string]any{"model_type": "Multiconformer"})
	fixture.mappedSet(t, countsLooked.coordinateFile, models.ResidueMappingNoDepositedModel, since.Add(time.Minute), since.Add(time.Minute))
	rowsLooked := fixture.model(t, entry, map[string]any{"model_type": "Ensemble"})
	fixture.exec(t, `insert into coordinate_index_sets (artifact_id, status, reader_version, read_at, residues_version,
	                                                   conformers, read_as_ensemble_type)
	                 values ($1, 'done', '1.1.0', $2, '1.1.0', 'ensemble_model_frames', true)`, rowsLooked.coordinateFile, since.Add(time.Minute))
	fixture.residueRowsSet(t, rowsLooked.coordinateFile, "1.0.0")
	fixture.exec(t, `update residue_value_sets set residue_mapping = $2, residue_mapping_checked_at = $3 where artifact_id = $1`,
		rowsLooked.coordinateFile, string(models.ResidueMappingNoDepositedModel), since.Add(time.Minute))
	fixture.clock = since.Add(2 * time.Minute)
	fixture.model(t, entry, map[string]any{"model_type": "Deposited"})

	// when: a run storing neither, then one storing counts only, then one storing rows only
	none, noneErr := fixture.database.CoordinateIndex.RequeueForDepositedFiles(ctx, since, since.Add(time.Hour), models.ResidueMappingRetries{})
	countsOnly, countsErr := fixture.database.CoordinateIndex.RequeueForDepositedFiles(ctx, since, since.Add(time.Hour),
		models.ResidueMappingRetries{Counts: true})
	rowsStatusAfterCounts := fixture.setStatus(t, rowsLooked.coordinateFile)
	rowsOnly, rowsErr := fixture.database.CoordinateIndex.RequeueForDepositedFiles(ctx, since, since.Add(time.Hour),
		models.ResidueMappingRetries{ResidueRows: true})

	// then: each run queues only the file whose outcome it would rewrite.
	require.NoError(t, noneErr)
	require.NoError(t, countsErr)
	require.NoError(t, rowsErr)
	assert.Zero(t, none)
	assert.Equal(t, int64(1), countsOnly)
	assert.Equal(t, "done", rowsStatusAfterCounts, "a run without rows never rewrites the rows' outcome")
	assert.Equal(t, int64(1), rowsOnly)
	assert.Equal(t, "pending", fixture.setStatus(t, countsLooked.coordinateFile))
	assert.Equal(t, "pending", fixture.setStatus(t, rowsLooked.coordinateFile))
}

func Test_should_return_the_oldest_active_deposited_models_rows_and_source_when_an_entrys_rows_are_read(t *testing.T) {
	// given: an entry with a qFit model and two Deposited models (a re-refinement); the older one
	// records its rows' source. Another entry has none.
	fixture := newModelSearchTestDB(t)
	ctx := context.Background()
	entry := fixture.entry(t, map[string]any{})
	fixture.model(t, entry, map[string]any{"model_type": "Multiconformer"})
	older := fixture.model(t, entry, map[string]any{"model_type": "Deposited", "residue_data": []map[string]any{
		{"label_asym_id": "A", "label_seq_id": 1, "label_comp_id": "SER", "auth_asym_id": "A", "auth_seq_id": 10, "uniprot_position": "P12345:20"},
	}})
	fixture.exec(t, `update model_revisions set field_sources = $2 where id = $1`, older.revisionID,
		`{"/metadata/residue_data": {"source": "rcsb", "accession": "7ABC", "release": "4.3"}}`)
	fixture.model(t, entry, map[string]any{"model_type": "Deposited"})
	without := fixture.entry(t, map[string]any{})
	fixture.model(t, without, map[string]any{"model_type": "Multiconformer"})

	// when
	deposited, err := fixture.database.ResidueValueSets.DepositedRowsOfEntry(ctx, entry.id)
	require.NoError(t, err)
	none, noneErr := fixture.database.ResidueValueSets.DepositedRowsOfEntry(ctx, without.id)

	// then
	require.NotNil(t, deposited)
	assert.Equal(t, older.revisionID, deposited.ModelRevisionID)
	assert.Equal(t, []models.ResidueData{{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "SER", AuthAsymID: ptr("A"),
		AuthSeqID: ptr(10), UniProtPosition: ptr("P12345:20")}}, deposited.Rows)
	assert.Equal(t, &models.FieldSource{Source: models.FieldSourceRCSB, Accession: ptr("7ABC"), Release: ptr("4.3")}, deposited.Source)
	require.NoError(t, noneErr)
	assert.Nil(t, none)
}

func Test_should_skip_a_deposited_revision_without_a_file_as_the_mapping_does_when_an_entrys_rows_are_read(t *testing.T) {
	// given: two Deposited models; the older revision has no primary file, so the deposited mmCIF
	// that maps the entry's files is the newer one's (DepositedFileOf).
	fixture := newModelSearchTestDB(t)
	ctx := context.Background()
	entry := fixture.entry(t, map[string]any{})
	withoutFileModel := entry.id + "_m_900"
	withoutFile := uuid.New()
	createdAt := fixture.tick()
	fixture.exec(t, `insert into models (id, entry_id, created_by, created_at, state) values ($1, $2, $3, $4, 'active')`,
		withoutFileModel, entry.id, fixture.userID, createdAt)
	fixture.exec(t, `insert into model_revisions (id, model_id, primary_artifact_id, revision_number, state, model_state,
	                                         title, metadata, created_by, created_at, updated_at, published_at)
	                 values ($1, $2, null, 1, 'pending', 'active', 'search test model', $3, $4, $5, $5, $5)`,
		withoutFile, withoutFileModel, jsonText(t, map[string]any{"model_type": "Deposited", "residue_data": []map[string]any{
			{"label_asym_id": "A", "label_seq_id": 1, "label_comp_id": "SER", "auth_asym_id": "A", "auth_seq_id": 10, "uniprot_position": "P99999:1"},
		}}), fixture.userID, createdAt)
	fixture.exec(t, `update model_revisions set state = 'active' where id = $1`, withoutFile)
	withFile := fixture.model(t, entry, map[string]any{"model_type": "Deposited", "residue_data": []map[string]any{
		{"label_asym_id": "A", "label_seq_id": 1, "label_comp_id": "SER", "auth_asym_id": "A", "auth_seq_id": 10, "uniprot_position": "P12345:20"},
	}})
	qfit := fixture.model(t, entry, map[string]any{"model_type": "Multiconformer"})

	// when
	deposited, err := fixture.database.ResidueValueSets.DepositedRowsOfEntry(ctx, entry.id)
	require.NoError(t, err)
	file, fileErr := fixture.database.CoordinateIndex.DepositedFileOf(ctx, qfit.coordinateFile)

	// then: the rows come from the revision whose file the mapping uses.
	require.NotNil(t, deposited)
	assert.Equal(t, withFile.revisionID, deposited.ModelRevisionID)
	assert.Equal(t, ptr("P12345:20"), deposited.Rows[0].UniProtPosition)
	require.NoError(t, fileErr)
	require.NotNil(t, file)
	assert.Equal(t, withFile.coordinateFile, file.ArtifactID)
}

func Test_should_return_no_rows_and_no_source_when_the_deposited_model_has_none(t *testing.T) {
	// given: a Deposited model without residue data or sources.
	fixture := newModelSearchTestDB(t)
	entry := fixture.entry(t, map[string]any{})
	fixture.model(t, entry, map[string]any{"model_type": "Deposited"})

	// when
	deposited, err := fixture.database.ResidueValueSets.DepositedRowsOfEntry(context.Background(), entry.id)

	// then
	require.NoError(t, err)
	require.NotNil(t, deposited)
	assert.Empty(t, deposited.Rows)
	assert.Nil(t, deposited.Source)
}

// rsccRun creates a model RSCC run as the computed revision writer does.
func (f *modelSearchTestDB) rsccRun(t *testing.T, version string) uuid.UUID {
	t.Helper()
	now := time.Now().UTC()
	run, err := f.database.Runs.Create(context.Background(), models.Run{
		ID: uuid.New(), Name: models.ModelRSCCRunName, SoftwareName: ptr("cctbx"), SoftwareVersion: ptr(version),
		Parameters: map[string]any{"per_residue": map[string]any{"method": "rscc"}}, Metadata: map[string]any{},
		StartedAt: &now, FinishedAt: &now, CreatedBy: uuid.MustParse(models.SystemUserID), CreatedAt: now, UpdatedAt: now,
	})
	require.NoError(t, err)
	return run.ID
}

// matchedRead is the read_at of the coordinate read rsccSet's rows were matched to.
var matchedRead = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

// rsccSet is a per-residue RSCC set of the two whole residues of residueRowsWrite, one of three
// residues of the script left unmatched, matched to the coordinate read of matchedRead.
func rsccSet(first float64) db.RunResidueValueSet {
	authSeq1, authSeq2 := 10, 11
	second := 0.5
	return db.RunResidueValueSet{
		Producer:     residuevalues.ProducerRSCC,
		RulesVersion: "3",
		Rows: []residuevalues.Row{
			{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "SER", AuthAsymID: "A", AuthSeqID: &authSeq1, Key: residuevalues.KeyLabel, RSCC: &first},
			{LabelAsymID: "A", LabelSeqID: 2, LabelCompID: "GLY", AuthAsymID: "A", AuthSeqID: &authSeq2, Key: residuevalues.KeyLabel, RSCC: &second},
		},
		UnmatchedResidues: 1,
		MatchedReadAt:     matchedRead,
	}
}

func (f *modelSearchTestDB) storeForRun(t *testing.T, artifactID uuid.UUID, set db.RunResidueValueSet, runID uuid.UUID) error {
	t.Helper()
	return f.database.Do(context.Background(), func(ctx context.Context) error {
		return f.database.ResidueValueSets.StoreForRun(ctx, artifactID, set, runID)
	})
}

func Test_should_store_the_rows_under_the_given_run_and_move_them_to_the_next_when_a_run_stores_per_residue_rscc(t *testing.T) {
	// given: a model file and two model RSCC runs, one after the other.
	fixture := newModelSearchTestDB(t)
	artifactID := fixture.storedModelArtifact(t, time.Now().UTC())
	firstRun, secondRun := fixture.rsccRun(t, "2026.10"), fixture.rsccRun(t, "2026.10")
	runsBefore := fixture.countRuns(t)
	next := rsccSet(0.7)
	next.MatchedReadAt = matchedRead.Add(time.Hour)

	// when
	require.NoError(t, fixture.storeForRun(t, artifactID, rsccSet(0.8), firstRun))
	stored, err := fixture.database.ResidueValueSets.Get(context.Background(), artifactID, residuevalues.ProducerRSCC)
	require.NoError(t, err)
	require.NoError(t, fixture.storeForRun(t, artifactID, next, secondRun))
	moved, err := fixture.database.ResidueValueSets.Get(context.Background(), artifactID, residuevalues.ProducerRSCC)
	require.NoError(t, err)

	// then: the rows with the run that computed them, its software and parameters, and the read
	// they were matched to; no run of its own; the next run's rows replace them.
	assert.Equal(t, rsccSet(0.8).Rows, stored.Rows)
	assert.Equal(t, firstRun, stored.RunID)
	assert.Equal(t, "3", stored.RulesVersion)
	assert.True(t, matchedRead.Equal(stored.ReadAt), "the coordinate read's read_at, not when it was stored")
	assert.Equal(t, 2, stored.Residues)
	assert.Zero(t, stored.ConformerRows)
	assert.Equal(t, 1, stored.UnnumberedResidues)
	assert.Nil(t, stored.Mapping)
	assert.Equal(t, ptr("cctbx"), stored.SoftwareName)
	assert.Equal(t, map[string]any{"per_residue": map[string]any{"method": "rscc"}}, stored.Parameters)
	assert.Equal(t, rsccSet(0.7).Rows, moved.Rows)
	assert.Equal(t, secondRun, moved.RunID)
	assert.True(t, next.MatchedReadAt.Equal(moved.ReadAt))
	assert.Equal(t, runsBefore, fixture.countRuns(t))
	_, err = fixture.database.ResidueValueSets.Get(context.Background(), artifactID, residuevalues.ProducerCoordinateRead)
	assert.ErrorIs(t, err, db.ErrResidueValueSetNotFound)
}

func Test_should_store_an_empty_set_when_no_residue_of_the_script_matched_a_row(t *testing.T) {
	// given: a run whose residues all lacked a row of the file's coordinate read.
	fixture := newModelSearchTestDB(t)
	artifactID := fixture.storedModelArtifact(t, time.Now().UTC())
	runID := fixture.rsccRun(t, "2026.10")
	set := db.RunResidueValueSet{Producer: residuevalues.ProducerRSCC, RulesVersion: "3", UnmatchedResidues: 4, MatchedReadAt: matchedRead}

	// when
	require.NoError(t, fixture.storeForRun(t, artifactID, set, runID))

	// then: the set says the run was stored, so the file is not scored again for its residues.
	stored, err := fixture.database.ResidueValueSets.Get(context.Background(), artifactID, residuevalues.ProducerRSCC)
	require.NoError(t, err)
	assert.Empty(t, stored.Rows)
	assert.Zero(t, stored.Residues)
	assert.Equal(t, 4, stored.UnnumberedResidues)
}

func Test_should_refuse_rows_a_run_does_not_store_when_a_run_stores_a_set(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	artifactID := fixture.storedModelArtifact(t, time.Now().UTC())
	runID := fixture.rsccRun(t, "2026.10")
	coordinateRead := rsccSet(0.8)
	coordinateRead.Producer = residuevalues.ProducerCoordinateRead
	conformer := rsccSet(0.8)
	conformer.Rows[0].AltID = "A"
	withoutValue := rsccSet(0.8)
	withoutValue.Rows[1].RSCC = nil
	noVersion := rsccSet(0.8)
	noVersion.RulesVersion = ""
	noRead := rsccSet(0.8)
	noRead.MatchedReadAt = time.Time{}
	cases := map[string]db.RunResidueValueSet{
		"the coordinate read's producer": coordinateRead,
		"a conformer row":                conformer,
		"a row without an rscc":          withoutValue,
		"no rules version":               noVersion,
		"no read it was matched to":      noRead,
	}

	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			// when
			err := fixture.storeForRun(t, artifactID, set, runID)

			// then
			require.Error(t, err)
			_, err = fixture.database.ResidueValueSets.Get(context.Background(), artifactID, residuevalues.ProducerRSCC)
			assert.ErrorIs(t, err, db.ErrResidueValueSetNotFound)
		})
	}
}

// revisionLinking makes an active model of entry whose active revision has primary as its primary
// file and links files, and returns that revision's ID. Files are linked before the revision is
// published, as in the app.
func (f *modelSearchTestDB) revisionLinking(t *testing.T, entry searchEntry, primary uuid.UUID, files ...uuid.UUID) uuid.UUID {
	t.Helper()
	f.models++
	modelID := fmt.Sprintf("%s_m_%03d", entry.id, f.models)
	revisionID := uuid.New()
	createdAt := f.tick()
	f.exec(t, `insert into models (id, entry_id, created_by, created_at, state) values ($1, $2, $3, $4, 'active')`,
		modelID, entry.id, f.userID, createdAt)
	f.exec(t, `insert into model_revisions (id, model_id, primary_artifact_id, revision_number, state, model_state,
	                                         title, metadata, created_by, created_at, updated_at, published_at)
	           values ($1, $2, $3, 1, 'pending', 'active', 'rscc test model', '{}', $4, $5, $5, $5)`,
		revisionID, modelID, primary, f.userID, createdAt)
	f.linkModelFiles(t, revisionID, append([]uuid.UUID{primary}, files...))
	f.exec(t, `update model_revisions set state = 'active' where id = $1`, revisionID)
	return revisionID
}

func Test_should_return_a_per_residue_set_only_to_a_revision_that_links_the_data_its_run_read(t *testing.T) {
	// given: one coordinate file in two models with other structure factors, and a per-residue set
	// whose run read the file and the first model's data.
	fixture := newModelSearchTestDB(t)
	entry := fixture.entry(t, map[string]any{})
	file := fixture.artifact(t, models.ArtifactLevelL0, models.ArtifactTypeModel)
	data := fixture.artifact(t, models.ArtifactLevelL0, models.ArtifactTypeStructureFactors)
	otherData := fixture.artifact(t, models.ArtifactLevelL0, models.ArtifactTypeStructureFactors)
	withData := fixture.revisionLinking(t, entry, file, data)
	withOtherData := fixture.revisionLinking(t, entry, file, otherData)
	withoutData := fixture.revisionLinking(t, entry, file)
	runID := fixture.rsccRun(t, "2026.10")
	for _, input := range []uuid.UUID{file, data} {
		require.NoError(t, fixture.database.Runs.AttachArtifact(context.Background(), runID, input, models.RunArtifactDirectionInput))
	}
	require.NoError(t, fixture.storeForRun(t, file, rsccSet(0.8), runID))
	ctx := context.Background()

	// when
	linked, linkedErr := fixture.database.ResidueValueSets.GetForRevision(ctx, withData, file, residuevalues.ProducerRSCC)
	_, otherErr := fixture.database.ResidueValueSets.GetForRevision(ctx, withOtherData, file, residuevalues.ProducerRSCC)
	_, withoutErr := fixture.database.ResidueValueSets.GetForRevision(ctx, withoutData, file, residuevalues.ProducerRSCC)

	// then: only the model whose revision links the run's data gets the values
	require.NoError(t, linkedErr)
	assert.Equal(t, runID, linked.RunID)
	assert.Equal(t, rsccSet(0.8).Rows, linked.Rows)
	assert.ErrorIs(t, otherErr, db.ErrResidueValueSetNotFound)
	assert.ErrorIs(t, withoutErr, db.ErrResidueValueSetNotFound)
}
