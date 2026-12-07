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
)

const testMaxArchiveBytes = int64(10_000_000_000)

var testDownloadCaps = db.DownloadCaps{MaxUnfinished: 20, MaxUnfinishedPerSelection: 3}

// downloadsTestDB is a schema of its own with saved selections to ask archives of.
type downloadsTestDB struct {
	*modelSearchTestDB
}

func newDownloadsTestDB(t *testing.T) *downloadsTestDB {
	t.Helper()
	return &downloadsTestDB{modelSearchTestDB: newModelSearchTestDB(t)}
}

// selection saves a selection of one new model and returns its ID.
func (f *downloadsTestDB) selection(t *testing.T) uuid.UUID {
	t.Helper()
	entry := f.entry(t, map[string]any{"method": "X-ray crystallography"})
	model := f.model(t, entry, map[string]any{"model_type": "Deposited"})
	saved, err := f.database.Selections.Freeze(context.Background(), freezeRequest([]string{model.id}, nil, nil))
	require.NoError(t, err)
	return saved.ID
}

// create asks for an archive, built once planned.
func (f *downloadsTestDB) create(
	t *testing.T,
	selectionID uuid.UUID,
	choice models.DownloadFileChoice,
	now time.Time,
) (*models.DownloadJob, bool, error) {
	t.Helper()
	return f.request(t, selectionID, choice, true, now)
}

func (f *downloadsTestDB) request(
	t *testing.T,
	selectionID uuid.UUID,
	choice models.DownloadFileChoice,
	prepare bool,
	now time.Time,
) (*models.DownloadJob, bool, error) {
	t.Helper()
	return f.database.CreateDownload(context.Background(), db.DownloadCreate{
		ID: uuid.New(), SelectionID: selectionID, FileChoice: choice, MaxArchiveBytes: testMaxArchiveBytes,
		Prepare: prepare, DownloadCaps: testDownloadCaps, Now: now,
	})
}

// testPreview is a small preview, as the worker records it.
func testPreview() models.DownloadPreview {
	return models.DownloadPreview{
		Entries: 1, Models: 1, Files: 2,
		FileTypes: []models.DownloadPreviewFileType{
			{Type: models.ArtifactTypeModel, Files: 1, BytesKnown: 100},
			{Type: models.ArtifactTypeStructureFactors, Files: 1, FilesSizeUnknown: 1},
		},
		Availability:  models.DownloadCounts{Included: 1, Linked: 1},
		NotIncluded:   []models.DownloadPreviewReason{{Code: models.DownloadReasonOverCopyLimit, Files: 1}},
		Verification:  models.DownloadPreviewVerification{Verified: 2},
		IncludedBytes: 100, LinkedFilesSizeUnknown: 1, NotVerifiedAtSave: 1,
		ReuseTerms:      models.DownloadPreviewReuseTerms{CC0: 1, Repository: 1},
		RelatedDatasets: models.DownloadPreviewRelatedDatasets{Total: 1, WithDOI: 1},
	}
}

// plan takes the job through the planning lane to planned, with testPreview.
func (f *downloadsTestDB) plan(t *testing.T, jobID uuid.UUID, now time.Time) {
	t.Helper()
	ctx := context.Background()
	claimed, err := f.database.Downloads.Claim(ctx, db.DownloadLanePlanning, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.NotNil(t, claimed)
	require.Equal(t, jobID, claimed.ID)
	require.NoError(t, f.database.Downloads.FinishPlanning(ctx, jobID, claimed.Attempts, 100, testPreview()))
}

// finish takes an asked-for job through both lanes, ready until expiresAt.
func (f *downloadsTestDB) finish(t *testing.T, jobID uuid.UUID, now, expiresAt time.Time) {
	t.Helper()
	ctx := context.Background()
	f.plan(t, jobID, now)
	claimed, err := f.database.Downloads.Claim(ctx, db.DownloadLaneBuilding, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.NotNil(t, claimed)
	require.Equal(t, jobID, claimed.ID)
	require.NoError(t, f.database.Downloads.Finish(ctx, jobID, claimed.Attempts, archiveResult(), now, expiresAt))
}

func archiveResult() db.DownloadResult {
	return db.DownloadResult{
		ArchiveKey: "downloads/a/archive.zip", ArchiveURL: "https://files.example.org/downloads/a/archive.zip",
		ArchiveBytes: 120, ArchiveSHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		ManifestKey: "downloads/a/manifest.tsv", ManifestURL: "https://files.example.org/downloads/a/manifest.tsv",
		Counts: models.DownloadCounts{Included: 3, Linked: 1, Unavailable: 2},
	}
}

func Test_should_return_the_same_archive_when_it_is_asked_for_again_while_unfinished_or_ready(t *testing.T) {
	// given a saved selection
	fixture := newDownloadsTestDB(t)
	selectionID := fixture.selection(t)
	now := time.Now().UTC()

	// when the same archive is asked for twice
	first, created, err := fixture.create(t, selectionID, models.DownloadFileChoiceAllFiles, now)
	require.NoError(t, err)
	require.True(t, created)
	again, createdAgain, err := fixture.create(t, selectionID, models.DownloadFileChoiceAllFiles, now)
	require.NoError(t, err)

	// then the second request gets the first job
	assert.False(t, createdAgain)
	assert.Equal(t, first.ID, again.ID)
	assert.Equal(t, models.DownloadStatusQueued, first.Status)
	assert.True(t, first.PrepareRequested)
	assert.Nil(t, first.Preview)
	assert.Equal(t, testMaxArchiveBytes, first.MaxArchiveBytes)
	assert.Zero(t, first.Attempts)

	// and another file choice is another job
	other, createdOther, err := fixture.create(t, selectionID, models.DownloadFileChoiceOriginalMMCIF, now)
	require.NoError(t, err)
	assert.True(t, createdOther)
	assert.NotEqual(t, first.ID, other.ID)

	// and a ready archive is returned until it expires
	fixture.finish(t, first.ID, now, now.Add(time.Hour))
	ready, createdReady, err := fixture.create(t, selectionID, models.DownloadFileChoiceAllFiles, now.Add(30*time.Minute))
	require.NoError(t, err)
	assert.False(t, createdReady)
	assert.Equal(t, first.ID, ready.ID)
	assert.Equal(t, models.DownloadStatusReady, ready.Status)
	fresh, createdFresh, err := fixture.create(t, selectionID, models.DownloadFileChoiceAllFiles, now.Add(2*time.Hour))
	require.NoError(t, err)
	assert.True(t, createdFresh, "an expired archive is built again")
	assert.NotEqual(t, first.ID, fresh.ID)
}

func Test_should_refuse_the_archive_when_its_selection_is_unknown(t *testing.T) {
	// given
	fixture := newDownloadsTestDB(t)

	// when
	_, _, err := fixture.create(t, uuid.New(), models.DownloadFileChoiceAllFiles, time.Now())

	// then
	require.ErrorIs(t, err, db.ErrDownloadSelectionNotFound)
}

func Test_should_refuse_the_archive_when_unfinished_archives_reach_a_cap(t *testing.T) {
	// given a selection with one unfinished archive
	fixture := newDownloadsTestDB(t)
	selectionID := fixture.selection(t)
	otherSelectionID := fixture.selection(t)
	ctx := context.Background()
	request := func(selection uuid.UUID, choice models.DownloadFileChoice, perSelection, total int) error {
		_, _, err := fixture.database.CreateDownload(ctx, db.DownloadCreate{
			ID: uuid.New(), SelectionID: selection, FileChoice: choice, MaxArchiveBytes: testMaxArchiveBytes,
			Prepare: true, DownloadCaps: db.DownloadCaps{MaxUnfinished: total, MaxUnfinishedPerSelection: perSelection},
			Now: time.Now(),
		})
		return err
	}
	require.NoError(t, request(selectionID, models.DownloadFileChoiceAllFiles, 1, 20))

	// then a second unfinished archive of the same selection is refused
	require.ErrorIs(t, request(selectionID, models.DownloadFileChoiceOriginalMMCIF, 1, 20), db.ErrDownloadSelectionBusy)

	// and one of another selection is refused when the total is reached
	require.ErrorIs(t, request(otherSelectionID, models.DownloadFileChoiceAllFiles, 3, 1), db.ErrDownloadsBusy)

	// and allowed below both caps
	require.NoError(t, request(otherSelectionID, models.DownloadFileChoiceAllFiles, 3, 2))
}

func Test_should_count_a_planned_preview_toward_the_caps_only_once_its_archive_is_asked_for(t *testing.T) {
	// given a planned preview that was not asked for
	fixture := newDownloadsTestDB(t)
	ctx := context.Background()
	selectionID := fixture.selection(t)
	now := time.Now().UTC()
	preview, _, err := fixture.request(t, selectionID, models.DownloadFileChoiceAllFiles, false, now)
	require.NoError(t, err)
	fixture.plan(t, preview.ID, now)
	oneAtATime := db.DownloadCaps{MaxUnfinished: 20, MaxUnfinishedPerSelection: 1}

	// when another archive of the selection is asked for
	other, _, err := fixture.database.CreateDownload(ctx, db.DownloadCreate{
		ID: uuid.New(), SelectionID: selectionID, FileChoice: models.DownloadFileChoiceOriginalMMCIF,
		MaxArchiveBytes: testMaxArchiveBytes, Prepare: true, DownloadCaps: oneAtATime, Now: now,
	})

	// then the preview does not count
	require.NoError(t, err)

	// and asking for the preview's archive now passes the per-selection cap
	_, _, err = fixture.database.PrepareDownload(ctx, db.DownloadPrepare{ID: preview.ID, DownloadCaps: oneAtATime, Now: now})
	require.ErrorIs(t, err, db.ErrDownloadSelectionBusy)
	got, err := fixture.database.Downloads.Get(ctx, preview.ID)
	require.NoError(t, err)
	assert.False(t, got.PrepareRequested, "a refused request changes nothing")
	require.NotNil(t, other)
}

func Test_should_plan_then_build_the_job_when_each_lane_claims_it(t *testing.T) {
	// given an archive that was asked for
	fixture := newDownloadsTestDB(t)
	ctx := context.Background()
	job, _, err := fixture.create(t, fixture.selection(t), models.DownloadFileChoiceAllFiles, time.Now())
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)

	// when the building lane looks first, it finds nothing to build
	nothing, err := fixture.database.Downloads.Claim(ctx, db.DownloadLaneBuilding, now, now.Add(10*time.Minute))
	require.NoError(t, err)
	assert.Nil(t, nothing)

	// and the planning lane claims it: planning, with a lease and one attempt, and no other claim gets it
	claimed, err := fixture.database.Downloads.Claim(ctx, db.DownloadLanePlanning, now, now.Add(10*time.Minute))
	require.NoError(t, err)
	require.NotNil(t, claimed)
	assert.Equal(t, job.ID, claimed.ID)
	assert.Equal(t, models.DownloadStatusPlanning, claimed.Status)
	assert.Equal(t, 1, claimed.Attempts)
	assert.True(t, claimed.LeaseUntil.Equal(now.Add(10*time.Minute)))
	assert.True(t, claimed.StartedAt.Equal(now))
	for _, lane := range []db.DownloadLane{db.DownloadLanePlanning, db.DownloadLaneBuilding} {
		nothing, err = fixture.database.Downloads.Claim(ctx, lane, now, now.Add(10*time.Minute))
		require.NoError(t, err)
		assert.Nil(t, nothing, string(lane))
	}

	// and the worker extends its lease and records the preview
	require.NoError(t, fixture.database.Downloads.Heartbeat(ctx, job.ID, 1, now.Add(20*time.Minute)))
	require.NoError(t, fixture.database.Downloads.FinishPlanning(ctx, job.ID, 1, 4096, testPreview()))
	planned, err := fixture.database.Downloads.Get(ctx, job.ID)
	require.NoError(t, err)
	assert.Equal(t, models.DownloadStatusPlanned, planned.Status)
	assert.Equal(t, testPreview(), *planned.Preview, "the preview reads back as recorded")
	assert.Nil(t, planned.LeaseUntil)

	// and the building lane takes it: a second attempt
	building, err := fixture.database.Downloads.Claim(ctx, db.DownloadLaneBuilding, now, now.Add(10*time.Minute))
	require.NoError(t, err)
	require.NotNil(t, building)
	assert.Equal(t, models.DownloadStatusPreparing, building.Status)
	assert.Equal(t, 2, building.Attempts)
	changed := testPreview()
	changed.Availability.Included = 2
	require.NoError(t, fixture.database.Downloads.UpdatePlan(ctx, job.ID, 2, 4097, changed))
	require.NoError(t, fixture.database.Downloads.Finish(ctx, job.ID, 2, archiveResult(), now, now.Add(7*24*time.Hour)))

	ready, err := fixture.database.Downloads.Get(ctx, job.ID)
	require.NoError(t, err)
	assert.Equal(t, models.DownloadStatusReady, ready.Status)
	assert.Nil(t, ready.LeaseUntil)
	assert.Equal(t, int64(4097), *ready.PlannedBytes)
	assert.Equal(t, 2, ready.Preview.Availability.Included, "the changed plan replaced the preview")
	assert.Equal(t, "https://files.example.org/downloads/a/archive.zip", *ready.ArchiveURL)
	assert.Equal(t, &models.DownloadCounts{Included: 3, Linked: 1, Unavailable: 2}, ready.Counts)
	assert.True(t, ready.ExpiresAt.Equal(now.Add(7*24*time.Hour)))

	// and the finished job no longer takes a heartbeat
	require.ErrorIs(t, fixture.database.Downloads.Heartbeat(ctx, job.ID, 2, now.Add(time.Hour)), db.ErrDownloadLeaseLost)
}

func Test_should_stop_at_planned_and_build_only_once_prepared_when_only_the_preview_is_asked_for(t *testing.T) {
	// given a request for the preview only, planned
	fixture := newDownloadsTestDB(t)
	ctx := context.Background()
	selectionID := fixture.selection(t)
	now := time.Now().UTC()
	job, created, err := fixture.request(t, selectionID, models.DownloadFileChoiceAllFiles, false, now)
	require.NoError(t, err)
	require.True(t, created)
	assert.False(t, job.PrepareRequested)
	fixture.plan(t, job.ID, now)

	// then the building lane leaves it alone
	nothing, err := fixture.database.Downloads.Claim(ctx, db.DownloadLaneBuilding, now, now.Add(time.Minute))
	require.NoError(t, err)
	assert.Nil(t, nothing)

	// and asking again without prepare returns it unchanged
	again, createdAgain, err := fixture.request(t, selectionID, models.DownloadFileChoiceAllFiles, false, now)
	require.NoError(t, err)
	assert.False(t, createdAgain)
	assert.Equal(t, job.ID, again.ID)
	assert.False(t, again.PrepareRequested)

	// when it is prepared
	prepared, changed, err := fixture.database.PrepareDownload(ctx, db.DownloadPrepare{
		ID: job.ID, DownloadCaps: testDownloadCaps, Now: now})

	// then it is asked for once, and the building lane takes it
	require.NoError(t, err)
	assert.True(t, changed)
	assert.True(t, prepared.PrepareRequested)
	_, changedAgain, err := fixture.database.PrepareDownload(ctx, db.DownloadPrepare{
		ID: job.ID, DownloadCaps: testDownloadCaps, Now: now})
	require.NoError(t, err)
	assert.False(t, changedAgain, "asking twice changes nothing")
	building, err := fixture.database.Downloads.Claim(ctx, db.DownloadLaneBuilding, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.NotNil(t, building)
	assert.Equal(t, job.ID, building.ID)

	// and a POST with prepare asks for a planned preview's archive too
	other, _, err := fixture.request(t, selectionID, models.DownloadFileChoiceOriginalMMCIF, false, now)
	require.NoError(t, err)
	fixture.plan(t, other.ID, now)
	asked, createdAsked, err := fixture.create(t, selectionID, models.DownloadFileChoiceOriginalMMCIF, now)
	require.NoError(t, err)
	assert.False(t, createdAsked)
	assert.Equal(t, other.ID, asked.ID)
	assert.True(t, asked.PrepareRequested)
}

func Test_should_refuse_to_prepare_when_the_archive_is_blocked_failed_expired_or_unknown(t *testing.T) {
	// given
	fixture := newDownloadsTestDB(t)
	ctx := context.Background()
	selectionID := fixture.selection(t)
	now := time.Now().UTC()
	prepare := func(id uuid.UUID, at time.Time) error {
		_, _, err := fixture.database.PrepareDownload(ctx, db.DownloadPrepare{ID: id, DownloadCaps: testDownloadCaps, Now: at})
		return err
	}
	blocked, _, err := fixture.request(t, selectionID, models.DownloadFileChoiceAllFiles, false, now)
	require.NoError(t, err)
	claimed, err := fixture.database.Downloads.Claim(ctx, db.DownloadLanePlanning, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.NoError(t, fixture.database.Downloads.Block(ctx, blocked.ID, claimed.Attempts, testMaxArchiveBytes+1,
		testPreview(), "over", now))
	ready, _, err := fixture.create(t, selectionID, models.DownloadFileChoiceOriginalMMCIF, now)
	require.NoError(t, err)
	fixture.finish(t, ready.ID, now, now.Add(time.Hour))

	// then
	require.ErrorIs(t, prepare(blocked.ID, now), db.ErrDownloadNotPreparable)
	require.NoError(t, prepare(ready.ID, now), "a ready archive is already prepared")
	require.ErrorIs(t, prepare(ready.ID, now.Add(2*time.Hour)), db.ErrDownloadNotPreparable, "expired")
	require.ErrorIs(t, prepare(uuid.New(), now), db.ErrDownloadNotFound)
}

func Test_should_count_a_failed_attempt_when_its_lease_ran_out(t *testing.T) {
	// given an archive claimed by a worker that stopped extending its lease
	fixture := newDownloadsTestDB(t)
	ctx := context.Background()
	job, _, err := fixture.create(t, fixture.selection(t), models.DownloadFileChoiceAllFiles, time.Now())
	require.NoError(t, err)
	now := time.Now().UTC()
	_, err = fixture.database.Downloads.Claim(ctx, db.DownloadLanePlanning, now, now.Add(time.Minute))
	require.NoError(t, err)

	// when the lease has run out
	later := now.Add(2 * time.Minute)
	reclaimed, err := fixture.database.Downloads.Claim(ctx, db.DownloadLanePlanning, later, later.Add(time.Minute))
	require.NoError(t, err)

	// then a second attempt holds it, and the lost one counts as failed
	require.NotNil(t, reclaimed)
	assert.Equal(t, job.ID, reclaimed.ID)
	assert.Equal(t, 2, reclaimed.Attempts)
	assert.Equal(t, 1, reclaimed.FailedAttempts)
	assert.Equal(t, models.DownloadStatusPlanning, reclaimed.Status)

	// and the first attempt can no longer write
	require.ErrorIs(t, fixture.database.Downloads.Heartbeat(ctx, job.ID, 1, later), db.ErrDownloadLeaseLost)
	require.ErrorIs(t, fixture.database.Downloads.Fail(ctx, job.ID, 1, "late", later), db.ErrDownloadLeaseLost)

	// and planning starts the count again for building, where a lost lease counts too
	require.NoError(t, fixture.database.Downloads.FinishPlanning(ctx, job.ID, 2, 100, testPreview()))
	_, err = fixture.database.Downloads.Claim(ctx, db.DownloadLaneBuilding, later, later.Add(time.Minute))
	require.NoError(t, err)
	evenLater := later.Add(2 * time.Minute)
	rebuilt, err := fixture.database.Downloads.Claim(ctx, db.DownloadLaneBuilding, evenLater, evenLater.Add(time.Minute))
	require.NoError(t, err)
	require.NotNil(t, rebuilt)
	assert.Equal(t, 4, rebuilt.Attempts)
	assert.Equal(t, 1, rebuilt.FailedAttempts)
	assert.Equal(t, models.DownloadStatusPreparing, rebuilt.Status)
}

func Test_should_record_each_ending_when_an_attempt_blocks_requeues_releases_or_fails(t *testing.T) {
	// given
	fixture := newDownloadsTestDB(t)
	ctx := context.Background()
	selectionID := fixture.selection(t)
	now := time.Now().UTC()
	claim := func(choice models.DownloadFileChoice) *models.DownloadJob {
		t.Helper()
		job, _, err := fixture.create(t, selectionID, choice, now)
		require.NoError(t, err)
		claimed, err := fixture.database.Downloads.Claim(ctx, db.DownloadLanePlanning, now, now.Add(time.Minute))
		require.NoError(t, err)
		require.Equal(t, job.ID, claimed.ID)
		return claimed
	}

	// when an attempt blocks, it needs planned bytes over the limit
	blocked := claim(models.DownloadFileChoiceAllFiles)
	require.Error(t, fixture.database.Downloads.Block(ctx, blocked.ID, 1, testMaxArchiveBytes, testPreview(), "not over", now),
		"a blocked archive's planned bytes are over its limit")
	require.NoError(t, fixture.database.Downloads.Block(ctx, blocked.ID, 1, testMaxArchiveBytes+1, testPreview(), "over", now))

	// then it keeps its preview
	got, err := fixture.database.Downloads.Get(ctx, blocked.ID)
	require.NoError(t, err)
	assert.Equal(t, models.DownloadStatusBlocked, got.Status)
	assert.Equal(t, "over", *got.BlockedReason)
	require.NotNil(t, got.Preview)

	// and a failed planning attempt is requeued and counts
	requeued := claim(models.DownloadFileChoiceOriginalMMCIF)
	require.NoError(t, fixture.database.Downloads.Requeue(ctx, requeued.ID, 1, "storage hiccup"))
	got, err = fixture.database.Downloads.Get(ctx, requeued.ID)
	require.NoError(t, err)
	assert.Equal(t, models.DownloadStatusQueued, got.Status)
	assert.Equal(t, 1, got.FailedAttempts, "a failed attempt counts")
	assert.Equal(t, "storage hiccup", *got.Error)

	// and a stopped worker's attempt is released without counting
	reclaimed, err := fixture.database.Downloads.Claim(ctx, db.DownloadLanePlanning, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, requeued.ID, reclaimed.ID)
	require.NoError(t, fixture.database.Downloads.Release(ctx, requeued.ID, 2))
	got, err = fixture.database.Downloads.Get(ctx, requeued.ID)
	require.NoError(t, err)
	assert.Equal(t, models.DownloadStatusQueued, got.Status)
	assert.Equal(t, 1, got.FailedAttempts, "a stopped worker's attempt does not count")
	assert.Equal(t, 2, got.Attempts, "every claim keeps its own attempt number")

	// and a failed building attempt goes back to planned, keeping its plan
	reclaimed, err = fixture.database.Downloads.Claim(ctx, db.DownloadLanePlanning, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.NoError(t, fixture.database.Downloads.FinishPlanning(ctx, requeued.ID, reclaimed.Attempts, 100, testPreview()))
	building, err := fixture.database.Downloads.Claim(ctx, db.DownloadLaneBuilding, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.NoError(t, fixture.database.Downloads.Requeue(ctx, requeued.ID, building.Attempts, "upload failed"))
	got, err = fixture.database.Downloads.Get(ctx, requeued.ID)
	require.NoError(t, err)
	assert.Equal(t, models.DownloadStatusPlanned, got.Status)
	assert.Equal(t, 1, got.FailedAttempts, "the building phase counts from 0")
	assert.Equal(t, int64(100), *got.PlannedBytes)
	assert.NotNil(t, got.Preview)

	// and the last attempt fails the job
	building, err = fixture.database.Downloads.Claim(ctx, db.DownloadLaneBuilding, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.NoError(t, fixture.database.Downloads.Fail(ctx, requeued.ID, building.Attempts, "gave up", now))
	got, err = fixture.database.Downloads.Get(ctx, requeued.ID)
	require.NoError(t, err)
	assert.Equal(t, models.DownloadStatusFailed, got.Status)
	assert.Equal(t, "gave up", *got.Error)
	assert.NotNil(t, got.FinishedAt)
}

func Test_should_refuse_the_row_when_a_ready_archive_lacks_its_files(t *testing.T) {
	// given
	fixture := newDownloadsTestDB(t)
	selectionID := fixture.selection(t)

	// when
	_, err := fixture.sql.Exec(`insert into download_jobs (id, selection_id, file_choice, status, max_archive_bytes, finished_at, expires_at)
	                            values ($1, $2, 'all_files', 'ready', 10, now(), now() + interval '7 days')`,
		uuid.New(), selectionID)

	// then
	require.ErrorContains(t, err, "download_jobs_status_fields_check")

	// and a planned row needs its preview
	_, err = fixture.sql.Exec(`insert into download_jobs (id, selection_id, file_choice, status, max_archive_bytes, started_at, planned_bytes)
	                           values ($1, $2, 'all_files', 'planned', 10, now(), 5)`, uuid.New(), selectionID)
	require.ErrorContains(t, err, "download_jobs_status_fields_check")

	// and an unknown file choice or status is refused
	_, err = fixture.sql.Exec(`insert into download_jobs (id, selection_id, file_choice, max_archive_bytes)
	                           values ($1, $2, 'everything', 10)`, uuid.New(), selectionID)
	require.ErrorContains(t, err, "download_jobs_file_choice_check")
	_, err = fixture.sql.Exec(`insert into download_jobs (id, selection_id, file_choice, status, max_archive_bytes)
	                           values ($1, $2, 'all_files', 'waiting', 10)`, uuid.New(), selectionID)
	require.ErrorContains(t, err, "download_jobs_status_check")
}

func Test_should_read_the_pinned_revisions_values_when_manifest_details_are_read(t *testing.T) {
	// given an entry with a PDB ID and a related dataset, and a Deposited model with authors
	fixture := newDownloadsTestDB(t)
	entry := fixture.entry(t, map[string]any{
		"method":        "X-ray crystallography",
		"external_refs": map[string]any{"pdb": "1ABC"},
		"related_datasets": []map[string]any{{"doi": "10.15785/SBGRID/1", "data_type": "diffraction image data",
			"repository": "SBGrid Data Bank"}},
	})
	deposited := fixture.model(t, entry, map[string]any{
		"model_type": "Deposited", "external_refs": map[string]any{"pdb": "1ABC"},
		"authors": []string{"Smith, R.D.", "Olson, J.S."}, "affiliation": "Rice University",
	})
	rerefined := fixture.model(t, entry, map[string]any{"model_type": "Ensemble", "origin": "archive",
		"external_refs": map[string]any{"pdb": "2DEF"}})
	saved, err := fixture.database.Selections.Freeze(context.Background(),
		freezeRequest([]string{deposited.id, rerefined.id}, nil, nil))
	require.NoError(t, err)

	// when
	details, err := fixture.database.Downloads.SelectionModelDetails(context.Background(), saved.ID, 1, 2)

	// then
	require.NoError(t, err)
	require.Len(t, details, 2)
	assert.Equal(t, models.DownloadSelectionModel{
		Ordinal: 1, ModelType: ptr("Deposited"), ModelPDBID: ptr("1ABC"), Authors: []string{"Smith, R.D.", "Olson, J.S."},
		Affiliation: ptr("Rice University"), EntryPDBID: ptr("1ABC"),
		RelatedDatasets: []models.RelatedDataset{{DOI: "10.15785/SBGRID/1", DataType: "diffraction image data",
			Repository: ptr("SBGrid Data Bank")}},
	}, details[1])
	assert.Equal(t, ptr("archive"), details[2].Origin)
	assert.Equal(t, ptr("2DEF"), details[2].ModelPDBID)
	assert.Nil(t, details[2].Authors)
}

func Test_should_read_archive_status_as_of_now_when_pdb_obsoleted_entry_after_selection_was_saved(t *testing.T) {
	// given a saved selection, and then the archive sync's mark on the entry's active revision
	fixture := newDownloadsTestDB(t)
	obsolete := fixture.entry(t, map[string]any{"method": "X-ray crystallography", "external_refs": map[string]any{"pdb": "8CM8"}})
	current := fixture.entry(t, map[string]any{"method": "X-ray crystallography", "external_refs": map[string]any{"pdb": "1ABC"}})
	obsoleteModel := fixture.model(t, obsolete, map[string]any{"model_type": "Multiconformer"})
	currentModel := fixture.model(t, current, map[string]any{"model_type": "Multiconformer"})
	saved, err := fixture.database.Selections.Freeze(context.Background(),
		freezeRequest([]string{obsoleteModel.id, currentModel.id}, nil, nil))
	require.NoError(t, err)
	fixture.exec(t, `update entry_revisions
		set metadata = metadata || '{"archive_status": {"state": "obsolete", "obsoleted_at": "2025-07-16T00:00:00Z",
		                                                "superseded_by": ["9FXZ"]}}'::jsonb
		where id = $1`, obsolete.revisionID)

	// when
	details, err := fixture.database.Downloads.SelectionModelDetails(context.Background(), saved.ID, 1, 2)

	// then
	require.NoError(t, err)
	require.Len(t, details, 2)
	obsoletedAt := time.Date(2025, 7, 16, 0, 0, 0, 0, time.UTC)
	require.NotNil(t, details[1].ArchiveStatus)
	assert.Equal(t, models.EntryArchiveStateObsolete, details[1].ArchiveStatus.State)
	assert.Equal(t, []string{"9FXZ"}, details[1].ArchiveStatus.SupersededBy)
	require.NotNil(t, details[1].ArchiveStatus.ObsoletedAt)
	assert.True(t, obsoletedAt.Equal(*details[1].ArchiveStatus.ObsoletedAt))
	assert.Nil(t, details[2].ArchiveStatus)
}

func Test_should_read_archive_status_of_active_revision_and_pinned_one_only_when_entry_has_no_active_revision(t *testing.T) {
	// given two entries whose pinned revisions the PDB obsoleted and that were then archived: one
	// entry has a newer active revision without an archive status, the other none at all
	fixture := newDownloadsTestDB(t)
	renewed := fixture.entry(t, map[string]any{"method": "X-ray crystallography", "external_refs": map[string]any{"pdb": "8CM8"}})
	unpublished := fixture.entry(t, map[string]any{"method": "X-ray crystallography", "external_refs": map[string]any{"pdb": "6OR3"}})
	renewedModel := fixture.model(t, renewed, map[string]any{"model_type": "Multiconformer"})
	unpublishedModel := fixture.model(t, unpublished, map[string]any{"model_type": "Multiconformer"})
	saved, err := fixture.database.Selections.Freeze(context.Background(),
		freezeRequest([]string{renewedModel.id, unpublishedModel.id}, nil, nil))
	require.NoError(t, err)
	for _, entry := range []searchEntry{renewed, unpublished} {
		fixture.exec(t, `update entry_revisions
			set state = 'archived',
			    metadata = metadata || '{"archive_status": {"state": "obsolete", "superseded_by": ["9FXZ"]}}'::jsonb
			where id = $1`, entry.revisionID)
	}
	fixture.entryRevision(t, renewed, uuid.New(), 3, "active", map[string]any{"method": "X-ray crystallography"})

	// when
	details, err := fixture.database.Downloads.SelectionModelDetails(context.Background(), saved.ID, 1, 2)

	// then
	require.NoError(t, err)
	require.Len(t, details, 2)
	assert.Nil(t, details[1].ArchiveStatus, "the active revision has no archive status")
	require.NotNil(t, details[2].ArchiveStatus, "without an active revision the pinned one says")
	assert.Equal(t, models.EntryArchiveStateObsolete, details[2].ArchiveStatus.State)
	assert.Equal(t, []string{"9FXZ"}, details[2].ArchiveStatus.SupersededBy)
}

// finishWithFailures takes an asked-for job through both lanes and finishes it with failures.
func (f *downloadsTestDB) finishWithFailures(
	t *testing.T,
	jobID uuid.UUID,
	now, expiresAt time.Time,
	failures []models.DownloadFailure,
) {
	t.Helper()
	ctx := context.Background()
	f.plan(t, jobID, now)
	claimed, err := f.database.Downloads.Claim(ctx, db.DownloadLaneBuilding, now, now.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, jobID, claimed.ID)
	result := archiveResult()
	result.Failures = failures
	require.NoError(t, f.database.FinishDownload(ctx, jobID, claimed.Attempts, result, now, expiresAt))
}

func failureOf(jobID uuid.UUID, ordinal int, code models.DownloadReasonCode) models.DownloadFailure {
	retryable, _ := code.Retryable()
	return models.DownloadFailure{
		JobID: jobID, FileID: uuid.New(), Ordinal: ordinal, EntryID: "dpdb_e1", ModelID: "dpdb_e1_m_001",
		FileName: "file.cif", ReasonCode: code, Retryable: retryable,
	}
}

func Test_should_list_the_failures_in_selection_order_when_an_archive_finished_with_some(t *testing.T) {
	// given a ready archive with three failures, one retryable
	fixture := newDownloadsTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	job, _, err := fixture.create(t, fixture.selection(t), models.DownloadFileChoiceAllFiles, now)
	require.NoError(t, err)
	failures := []models.DownloadFailure{
		failureOf(job.ID, 3, models.DownloadReasonOriginalBytesUnavailable),
		failureOf(job.ID, 1, models.DownloadReasonReadFailed),
		failureOf(job.ID, 2, models.DownloadReasonCopyDiffers),
	}
	fixture.finishWithFailures(t, job.ID, now, now.Add(time.Hour), failures)

	// when
	first, err := fixture.database.Downloads.Failures(ctx, job.ID, nil, 2)
	require.NoError(t, err)
	rest, err := fixture.database.Downloads.Failures(ctx, job.ID,
		&db.DownloadFailurePosition{Ordinal: first[1].Ordinal, FileID: first[1].FileID}, 2)
	require.NoError(t, err)

	// then
	require.Len(t, first, 2)
	assert.Equal(t, failures[1], first[0])
	assert.Equal(t, failures[2], first[1])
	assert.Equal(t, []models.DownloadFailure{failures[0]}, rest)
	ready, err := fixture.database.Downloads.Get(ctx, job.ID)
	require.NoError(t, err)
	require.NotNil(t, ready.RetryableFiles)
	assert.Equal(t, 1, *ready.RetryableFiles)
	retry, err := fixture.database.Downloads.RetryFileIDs(ctx, job.ID)
	require.NoError(t, err)
	assert.Equal(t, map[uuid.UUID]bool{failures[1].FileID: true}, retry)

	// and a failure whose retryable flag contradicts its code is refused
	_, err = fixture.sql.Exec(`insert into download_failures
	    (job_id, file_id, ordinal, entry_id, model_id, file_name, reason_code, retryable)
	    values ($1, $2, 1, 'e', 'm', 'f', 'copy_missing', true)`, job.ID, uuid.New())
	require.ErrorContains(t, err, "download_failures_retryable_check")
}

func Test_should_build_a_retry_of_the_failed_files_only_when_a_ready_archive_has_some(t *testing.T) {
	// given a ready archive with a retryable failure
	fixture := newDownloadsTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	selectionID := fixture.selection(t)
	parent, _, err := fixture.create(t, selectionID, models.DownloadFileChoiceAllFiles, now)
	require.NoError(t, err)
	fixture.finishWithFailures(t, parent.ID, now, now.Add(time.Hour),
		[]models.DownloadFailure{failureOf(parent.ID, 1, models.DownloadReasonReadFailed)})
	clean, _, err := fixture.create(t, selectionID, models.DownloadFileChoiceOriginalMMCIF, now)
	require.NoError(t, err)
	fixture.finishWithFailures(t, clean.ID, now, now.Add(time.Hour),
		[]models.DownloadFailure{failureOf(clean.ID, 1, models.DownloadReasonCopyMissing)})
	retry := func(parentID uuid.UUID, at time.Time) (*models.DownloadJob, bool, error) {
		return fixture.database.CreateDownloadRetry(ctx, db.DownloadRetry{
			ID: uuid.New(), ParentID: parentID, DownloadCaps: testDownloadCaps, Now: at})
	}

	// when
	created, isNew, err := retry(parent.ID, now)

	// then a queued job of the same selection and choice names its parent, and asking again returns it
	require.NoError(t, err)
	assert.True(t, isNew)
	require.NotNil(t, created.RetryOf)
	assert.Equal(t, parent.ID, *created.RetryOf)
	assert.Equal(t, selectionID, created.SelectionID)
	assert.Equal(t, models.DownloadFileChoiceAllFiles, created.FileChoice)
	assert.True(t, created.PrepareRequested)
	again, isNewAgain, err := retry(parent.ID, now)
	require.NoError(t, err)
	assert.False(t, isNewAgain)
	assert.Equal(t, created.ID, again.ID)

	// and a request for the selection's archive still returns the parent, never the retry
	same, _, err := fixture.create(t, selectionID, models.DownloadFileChoiceAllFiles, now)
	require.NoError(t, err)
	assert.Equal(t, parent.ID, same.ID)

	// and a retry is refused for an unknown, unready, expired or failure-free archive
	_, _, err = retry(uuid.New(), now)
	require.ErrorIs(t, err, db.ErrDownloadNotFound)
	_, _, err = retry(created.ID, now)
	require.ErrorIs(t, err, db.ErrDownloadNotRetryable, "the retry itself is not ready yet")
	_, _, err = retry(parent.ID, now.Add(2*time.Hour))
	require.ErrorIs(t, err, db.ErrDownloadNotRetryable, "expired")
	_, _, err = retry(clean.ID, now)
	require.ErrorIs(t, err, db.ErrDownloadNothingToRetry)
}
