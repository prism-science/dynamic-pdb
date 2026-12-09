package jobs

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/services/cdn"
	"dynamic-pdb/backend/internal/validation"
	"dynamic-pdb/lib/rcsb"
	"dynamic-pdb/lib/sifts"
)

func testArchiveImportConfig() ArchiveImportConfig {
	return ArchiveImportConfig{
		Weekly:              ArchiveImportWeeklyConfig{FirstReleaseDate: "2026-11-04", OverlapDays: 14},
		Backfill:            ArchiveImportBackfillConfig{ReleasedFrom: "2026-01-07", ReleasedTo: "2026-02-25", MaxEntriesPerRun: 1000},
		Rule:                defaultArchiveImportRule(),
		DownloadConcurrency: 2,
		RunFor:              time.Hour,
	}
}

func date(value string) time.Time {
	parsed, err := time.Parse(time.DateOnly, value)
	if err != nil {
		panic(err)
	}
	return parsed
}

func Test_should_accept_config_when_each_mode_is_complete(t *testing.T) {
	for _, mode := range []models.ArchiveImportMode{models.ArchiveImportModeWeekly, models.ArchiveImportModeBackfill} {
		t.Run(string(mode), func(t *testing.T) {
			// when
			err := testArchiveImportConfig().validate(mode)

			// then
			assert.NoError(t, err)
		})
	}
}

func Test_should_reject_config_when_a_value_is_unusable(t *testing.T) {
	testCases := []struct {
		name   string
		mode   models.ArchiveImportMode
		change func(cfg *ArchiveImportConfig)
		want   string
	}{
		{
			name:   "rule without methods",
			mode:   models.ArchiveImportModeWeekly,
			change: func(cfg *ArchiveImportConfig) { cfg.Rule.Methods = nil },
			want:   "rule methods must not be empty",
		},
		{
			name:   "no download concurrency",
			mode:   models.ArchiveImportModeWeekly,
			change: func(cfg *ArchiveImportConfig) { cfg.DownloadConcurrency = 0 },
			want:   "download_concurrency must be positive",
		},
		{
			name:   "no run time",
			mode:   models.ArchiveImportModeBackfill,
			change: func(cfg *ArchiveImportConfig) { cfg.RunFor = 0 },
			want:   "run_for must be positive",
		},
		{
			name:   "weekly without first release date",
			mode:   models.ArchiveImportModeWeekly,
			change: func(cfg *ArchiveImportConfig) { cfg.Weekly.FirstReleaseDate = " " },
			want:   "weekly.first_release_date is required",
		},
		{
			name:   "weekly first release date not a date",
			mode:   models.ArchiveImportModeWeekly,
			change: func(cfg *ArchiveImportConfig) { cfg.Weekly.FirstReleaseDate = "04/11/2026" },
			want:   "weekly.first_release_date must be a date (YYYY-MM-DD)",
		},
		{
			name:   "negative overlap",
			mode:   models.ArchiveImportModeWeekly,
			change: func(cfg *ArchiveImportConfig) { cfg.Weekly.OverlapDays = -1 },
			want:   "weekly.overlap_days must not be negative",
		},
		{
			name:   "backfill without start",
			mode:   models.ArchiveImportModeBackfill,
			change: func(cfg *ArchiveImportConfig) { cfg.Backfill.ReleasedFrom = "" },
			want:   "backfill.released_from is required",
		},
		{
			name:   "backfill ending before it starts",
			mode:   models.ArchiveImportModeBackfill,
			change: func(cfg *ArchiveImportConfig) { cfg.Backfill.ReleasedTo = "2026-01-06" },
			want:   "backfill.released_to must not be before backfill.released_from",
		},
		{
			name:   "negative backfill cap",
			mode:   models.ArchiveImportModeBackfill,
			change: func(cfg *ArchiveImportConfig) { cfg.Backfill.MaxEntriesPerRun = -1 },
			want:   "backfill.max_entries_per_run must not be negative",
		},
		{
			name:   "unknown mode",
			mode:   "monthly",
			change: func(*ArchiveImportConfig) {},
			want:   "unknown archive import mode: monthly",
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			// given
			cfg := testArchiveImportConfig()
			testCase.change(&cfg)

			// when
			err := cfg.validate(testCase.mode)

			// then
			require.Error(t, err)
			assert.ErrorContains(t, err, testCase.want)
		})
	}
}

func Test_should_read_switches_of_the_mode_when_config_has_both(t *testing.T) {
	// given
	cfg := testArchiveImportConfig()
	cfg.Weekly.Enabled, cfg.Weekly.DryRun = true, false
	cfg.Backfill.Enabled, cfg.Backfill.DryRun = false, true

	// when
	weekly, weeklyErr := cfg.modeSettings(models.ArchiveImportModeWeekly)
	backfill, backfillErr := cfg.modeSettings(models.ArchiveImportModeBackfill)

	// then
	require.NoError(t, errors.Join(weeklyErr, backfillErr))
	assert.Equal(t, archiveImportModeSettings{enabled: true, dryRun: false, maxEntriesPerRun: 0}, weekly,
		"the weekly run has no entry cap")
	assert.Equal(t, archiveImportModeSettings{enabled: false, dryRun: true, maxEntriesPerRun: 1000}, backfill)
}

func Test_should_fail_loudly_when_mode_is_unknown(t *testing.T) {
	// given
	cfg := testArchiveImportConfig()

	// when
	_, settingsErr := cfg.modeSettings("monthly")
	_, enabledErr := cfg.ModeEnabled("monthly")

	// then
	assert.EqualError(t, settingsErr, "unknown archive import mode: monthly")
	assert.EqualError(t, enabledErr, "read archive import switches: unknown archive import mode: monthly")
}

func Test_should_read_fasta_records_when_rcsb_fasta_has_several(t *testing.T) {
	// given
	contents := []byte(">9ABC_1|Chain A|Protein kinase|Homo sapiens\nacde fg\nHIK\n\n>9ABC_2|Chains B, C|Inhibitor\r\nMKV\n")

	// when
	records := parseFASTARecords(contents)

	// then
	assert.Equal(t, []models.FASTARecord{
		{Header: "9ABC_1|Chain A|Protein kinase|Homo sapiens", Sequence: "ACDEFGHIK"},
		{Header: "9ABC_2|Chains B, C|Inhibitor", Sequence: "MKV"},
	}, records)
}

func Test_should_name_rcsb_version_in_change_summary_when_revision_date_is_known(t *testing.T) {
	// given
	version := models.ArchiveVersion{Version: "1.1", RevisionDate: new(date("2026-08-12"))}

	// when
	summary := archiveImportSummary("9ABC", version)

	// then
	assert.Equal(t, "Imported from RCSB 9ABC, version 1.1 (2026-08-12)", summary)
}

// rerefining is a released entry that re-refines originals.
func rerefining(pdbID string, originals ...string) rcsb.EntrySummary {
	summary := qualifyingSummary(pdbID)
	for _, original := range originals {
		summary.Related = append(summary.Related, rcsb.EntryRelatedEntry{DBName: "PDB", DBID: original, ContentType: "re-refinement"})
	}
	return summary
}

func Test_should_decide_rerefinements_after_their_originals_when_one_page_holds_both(t *testing.T) {
	// given
	page := []string{"9AJ2", "9AJ1", "9AJ3", "9AJ4", "9AJ5"}
	summaries := map[string]rcsb.EntrySummary{
		"9AJ1": qualifyingSummary("9AJ1"),
		"9AJ2": rerefining("9AJ2", "9AJ1"),
		"9AJ3": rerefining("9AJ3", "1ABC"),
		"9AJ4": rerefining("9AJ4", "9AJ2"),
	}

	// when
	now, later := splitRerefinementsOfOthers(page, summaries)
	next, last := splitRerefinementsOfOthers(later, summaries)

	// then
	assert.Equal(t, []string{"9AJ1", "9AJ3", "9AJ5"}, now, "an original outside the page or no summary decides now")
	assert.Equal(t, []string{"9AJ2", "9AJ4"}, later)
	assert.Equal(t, []string{"9AJ2"}, next)
	assert.Equal(t, []string{"9AJ4"}, last)
}

func Test_should_decide_all_now_when_entries_of_a_page_re_refine_each_other(t *testing.T) {
	// given
	page := []string{"9AK1", "9AK2"}
	summaries := map[string]rcsb.EntrySummary{"9AK1": rerefining("9AK1", "9AK2"), "9AK2": rerefining("9AK2", "9AK1")}

	// when
	now, later := splitRerefinementsOfOthers(page, summaries)

	// then
	assert.Equal(t, page, now)
	assert.Empty(t, later)
}

func Test_should_put_retryable_failures_first_and_each_id_once_when_window_lists_some(t *testing.T) {
	// given
	retryable := []string{"9AL1", "9AL2"}
	listed := []string{"9AL3", "9AL2", "9AL4", "9AL5"}
	settled := map[string]bool{"9AL4": true}

	// when
	pending := withRetries(retryable, listed, settled)

	// then
	assert.Equal(t, []string{"9AL1", "9AL2", "9AL3", "9AL5"}, pending)
}

// fakeArchiveReleases lists released and serves summaries; an ID without a summary is one RCSB
// serves no released entry for.
type fakeArchiveReleases struct {
	released  []string
	summaries map[string]rcsb.EntrySummary
	windows   []archiveImportWindow
	// pages are the PDB IDs of each summaries request, in order.
	pages [][]string
}

func (f *fakeArchiveReleases) ListReleased(_ context.Context, from time.Time, to time.Time) ([]string, error) {
	f.windows = append(f.windows, archiveImportWindow{from: from, to: to})
	return slices.Clone(f.released), nil
}

func (f *fakeArchiveReleases) GetEntrySummaries(_ context.Context, pdbIDs []string) (map[string]rcsb.EntrySummary, error) {
	f.pages = append(f.pages, slices.Clone(pdbIDs))
	summaries := map[string]rcsb.EntrySummary{}
	for _, pdbID := range pdbIDs {
		if summary, ok := f.summaries[pdbID]; ok {
			summaries[pdbID] = summary
		}
	}
	return summaries, nil
}

// unusedThumbnails fails every call: these tests create no entry.
type unusedThumbnails struct{}

func (unusedThumbnails) CopyKey(cdn.FileUpload) (string, error) {
	return "", errors.New("thumbnail store is not used here")
}

func (unusedThumbnails) NewWriter(context.Context, string) (cdn.ObjectWriter, error) {
	return nil, errors.New("thumbnail store is not used here")
}

func (unusedThumbnails) URL(string) (string, error) {
	return "", errors.New("thumbnail store is not used here")
}

// importJob is an archive import job on the fixture's schema whose RCSB serves only the fixture's
// files: an entry the job tries to create fails with RCSB's 404.
func (f *rederiveFixture) importJob(
	t *testing.T,
	mode models.ArchiveImportMode,
	cfg ArchiveImportConfig,
	releases *fakeArchiveReleases,
) *ArchiveImportJob {
	t.Helper()
	client := rcsb.NewClient(rcsb.WithBaseURLs(f.rcsb.url, f.rcsb.url, f.rcsb.url, f.rcsb.url), rcsb.WithCacheEntries(0))
	job, err := NewArchiveImportJob(f.database, ArchiveImportSources{
		RCSB:       client,
		SIFTS:      sifts.NewClient(sifts.WithBaseURL(f.rcsb.url)),
		Releases:   releases,
		Thumbnails: unusedThumbnails{},
	}, mode, cfg, validation.ModeEnforce, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	job.sleep = func(context.Context, time.Duration) error { return nil }
	return job
}

// seedInReviewEntry adds a new entry whose only revision, in review, names pdbID, and returns
// that revision's ID.
func (f *rederiveFixture) seedInReviewEntry(t *testing.T, pdbID string) uuid.UUID {
	t.Helper()
	now := time.Now().UTC()
	revisionID := uuid.New()
	_, err := f.database.Entries.Create(context.Background(), models.EntryRevision{
		ID:         revisionID,
		EntryID:    "entry-" + uuid.NewString(),
		State:      models.RevisionStateInReview,
		EntryState: models.EntryStateNew,
		Title:      new("draft " + pdbID),
		Metadata:   models.EntryMetadata{ExternalRefs: map[models.EntrySource]string{models.EntrySourcePDB: pdbID}},
		CreatedBy:  f.userID,
		CreatedAt:  now,
		UpdatedAt:  now,
	})
	require.NoError(t, err)
	return revisionID
}

func (f *rederiveFixture) importItem(t *testing.T, pdbID string) models.ArchiveImportItem {
	t.Helper()
	item, err := f.database.ArchiveImports.GetItem(context.Background(), pdbID)
	require.NoError(t, err)
	require.NotNil(t, item, "no ledger row for %s", pdbID)
	return *item
}

func (f *rederiveFixture) lastImportRun(t *testing.T) models.ArchiveImportRun {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, f.raw.Get(&id, `select id from archive_import_runs order by started_at desc, id limit 1`))
	run, err := f.database.ArchiveImports.GetRun(context.Background(), id)
	require.NoError(t, err)
	return *run
}

// importRunRow inserts a finished run whose window ends on releasedTo.
func (f *rederiveFixture) importRunRow(t *testing.T, mode models.ArchiveImportMode, status string, dryRun bool, releasedTo string) {
	t.Helper()
	_, err := f.raw.Exec(`insert into archive_import_runs(id, mode, dry_run, released_from, released_to, status, error,
	                                                     started_at, finished_at)
	                      values ($1, $2, $3, $4::date - 7, $4, $5, case when $5 = 'failed' then 'boom' end, now(), now())`,
		uuid.New(), string(mode), dryRun, releasedTo, status)
	require.NoError(t, err)
}

func Test_should_record_each_decision_and_count_it_when_entries_are_not_created(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	nmr := qualifyingSummary("9AB2")
	nmr.Methods = []string{"SOLUTION NMR"}
	held := fixture.seedArchiveEntry(t, "9AB3", models.EntryMetadata{Details: new("typed by the depositor")})
	fixture.seedInReviewEntry(t, "9AB4")
	releases := &fakeArchiveReleases{
		released: []string{"9AB1", "9AB2", "9AB3", "9AB4", "9AB5"},
		summaries: map[string]rcsb.EntrySummary{
			"9AB2": nmr,
			"9AB3": qualifyingSummary("9AB3"),
			"9AB4": qualifyingSummary("9AB4"),
			"9AB5": qualifyingSummary("9AB5"),
		},
	}
	cfg := testArchiveImportConfig()
	job := fixture.importJob(t, models.ArchiveImportModeBackfill, cfg, releases)

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	rule := cfg.Rule.fingerprint()
	notReleased := fixture.importItem(t, "9AB1")
	assert.Equal(t, models.ArchiveImportSkippedRule, notReleased.Outcome)
	assert.Equal(t, new(models.ArchiveImportReasonNotReleased), notReleased.Reason)
	assert.Equal(t, &rule, notReleased.Rule)
	method := fixture.importItem(t, "9AB2")
	assert.Equal(t, models.ArchiveImportSkippedRule, method.Outcome)
	assert.Equal(t, new(models.ArchiveImportReasonMethod), method.Reason)
	active := fixture.importItem(t, "9AB3")
	assert.Equal(t, models.ArchiveImportAlreadyHeld, active.Outcome)
	assert.Equal(t, new(models.ArchiveImportReasonActive), active.Reason)
	inReview := fixture.importItem(t, "9AB4")
	assert.Equal(t, models.ArchiveImportAlreadyHeld, inReview.Outcome)
	assert.Equal(t, new(models.ArchiveImportReasonInReview), inReview.Reason)
	failed := fixture.importItem(t, "9AB5")
	assert.Equal(t, models.ArchiveImportFailed, failed.Outcome)
	require.NotNil(t, failed.Error)
	assert.Contains(t, *failed.Error, "RCSB resource not found")
	assert.Nil(t, failed.EntryID)
	assert.Equal(t, 1, failed.Attempts)
	assert.False(t, failed.DryRun)

	run := fixture.lastImportRun(t)
	assert.Equal(t, models.ArchiveImportRunComplete, run.Status)
	assert.Equal(t, models.ArchiveImportModeBackfill, run.Mode)
	assert.Equal(t, date("2026-01-07"), run.ReleasedFrom)
	assert.Equal(t, date("2026-02-25"), run.ReleasedTo)
	assert.Equal(t, 5, run.Listed)
	assert.Equal(t, 0, run.PreviouslyDecided)
	assert.Equal(t, map[models.ArchiveImportOutcome]int{
		models.ArchiveImportAdded:            0,
		models.ArchiveImportSkippedRule:      2,
		models.ArchiveImportHeldRerefinement: 0,
		models.ArchiveImportAlreadyHeld:      2,
		models.ArchiveImportFailed:           1,
	}, run.Counts)
	assert.Nil(t, run.Error)
	assert.NotNil(t, run.FinishedAt)

	assert.Equal(t, 1, fixture.revisionCount(t, held.entryID), "a held entry is never written")
	assert.Equal(t, new("typed by the depositor"), fixture.revision(t, held.revisionID).Metadata.Details)
}

func Test_should_judge_pdb_id_again_when_its_holder_in_review_was_rejected(t *testing.T) {
	// given a run that found 9AB3 held by an active entry and 9AB4 by an entry in review
	fixture := newRederiveFixture(t)
	fixture.seedArchiveEntry(t, "9AB3", models.EntryMetadata{})
	inReview := fixture.seedInReviewEntry(t, "9AB4")
	releases := &fakeArchiveReleases{
		released: []string{"9AB3", "9AB4"},
		summaries: map[string]rcsb.EntrySummary{
			"9AB3": qualifyingSummary("9AB3"),
			"9AB4": qualifyingSummary("9AB4"),
		},
	}
	cfg := testArchiveImportConfig()
	require.NoError(t, fixture.importJob(t, models.ArchiveImportModeBackfill, cfg, releases).Run(context.Background()))
	require.Equal(t, models.ArchiveImportAlreadyHeld, fixture.importItem(t, "9AB4").Outcome)
	_, err := fixture.raw.Exec(`update entry_revisions set state = 'rejected' where id = $1`, inReview)
	require.NoError(t, err)

	// when the next run lists both again
	err = fixture.importJob(t, models.ArchiveImportModeBackfill, cfg, releases).Run(context.Background())

	// then it keeps the active holder's decision and tries to add 9AB4, which the fixture's
	// RCSB cannot serve
	require.NoError(t, err)
	run := fixture.lastImportRun(t)
	assert.Equal(t, 1, run.PreviouslyDecided)
	assert.Equal(t, models.ArchiveImportAlreadyHeld, fixture.importItem(t, "9AB3").Outcome)
	assert.Equal(t, models.ArchiveImportFailed, fixture.importItem(t, "9AB4").Outcome)
}

func Test_should_decide_only_unsettled_entries_when_job_runs_again(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	nmr := qualifyingSummary("9AC2")
	nmr.Methods = []string{"SOLUTION NMR"}
	fixture.seedArchiveEntry(t, "9AC3", models.EntryMetadata{})
	releases := &fakeArchiveReleases{
		released: []string{"9AC1", "9AC2", "9AC3", "9AC5"},
		summaries: map[string]rcsb.EntrySummary{
			"9AC2": nmr,
			"9AC3": qualifyingSummary("9AC3"),
			"9AC5": qualifyingSummary("9AC5"),
		},
	}
	job := fixture.importJob(t, models.ArchiveImportModeBackfill, testArchiveImportConfig(), releases)
	require.NoError(t, job.Run(context.Background()))

	// when
	require.NoError(t, job.Run(context.Background()))
	second := fixture.lastImportRun(t)
	require.NoError(t, job.Run(context.Background()))
	require.NoError(t, job.Run(context.Background()))
	fourth := fixture.lastImportRun(t)

	// then
	assert.Equal(t, 4, second.Listed)
	assert.Equal(t, 2, second.PreviouslyDecided, "the method skip and the held entry are settled")
	assert.Equal(t, 1, second.Counts[models.ArchiveImportSkippedRule], "not_released is judged again")
	assert.Equal(t, 1, second.Counts[models.ArchiveImportFailed], "a failure is tried again")
	assert.Equal(t, 3, fixture.importItem(t, "9AC5").Attempts)
	assert.Equal(t, 4, fixture.importItem(t, "9AC1").Attempts, "four runs in a row found it not released")
	assert.Equal(t, 3, fourth.PreviouslyDecided, "three failed runs settle the entry")
	assert.Equal(t, 0, fourth.Counts[models.ArchiveImportFailed])
}

func Test_should_judge_skipped_entry_again_when_rule_changes(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	nmr := qualifyingSummary("9AD1")
	nmr.Methods = []string{"SOLUTION NMR"}
	releases := &fakeArchiveReleases{released: []string{"9AD1"}, summaries: map[string]rcsb.EntrySummary{"9AD1": nmr}}
	cfg := testArchiveImportConfig()
	require.NoError(t, fixture.importJob(t, models.ArchiveImportModeBackfill, cfg, releases).Run(context.Background()))
	cfg.Rule.Methods = append(cfg.Rule.Methods, "SOLUTION NMR")
	cfg.Rule.RequireStructureFactors = false

	// when
	err := fixture.importJob(t, models.ArchiveImportModeBackfill, cfg, releases).Run(context.Background())

	// then
	require.NoError(t, err)
	run := fixture.lastImportRun(t)
	assert.Equal(t, 0, run.PreviouslyDecided)
	item := fixture.importItem(t, "9AD1")
	assert.Equal(t, models.ArchiveImportFailed, item.Outcome, "the entry qualifies now, and the test RCSB has no entry")
	assert.Equal(t, new(cfg.Rule.fingerprint()), item.Rule)
	assert.Equal(t, 1, item.Attempts, "a new outcome starts the count again")
}

func Test_should_keep_real_decisions_when_dry_run_records_its_own(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	nmr := qualifyingSummary("9AE1")
	nmr.Methods = []string{"SOLUTION NMR"}
	releases := &fakeArchiveReleases{released: []string{"9AE1"}, summaries: map[string]rcsb.EntrySummary{"9AE1": nmr}}
	cfg := testArchiveImportConfig()
	require.NoError(t, fixture.importJob(t, models.ArchiveImportModeBackfill, cfg, releases).Run(context.Background()))
	dryCfg := cfg
	dryCfg.Backfill.DryRun = true
	dryCfg.Rule.Methods = []string{"SOLUTION NMR"}
	dryCfg.Rule.RequireStructureFactors = false
	releases.released = []string{"9AE1", "9AE2"}

	// when
	require.NoError(t, fixture.importJob(t, models.ArchiveImportModeBackfill, dryCfg, releases).Run(context.Background()))
	afterDryRun := fixture.importItem(t, "9AE2")
	require.NoError(t, fixture.importJob(t, models.ArchiveImportModeBackfill, cfg, releases).Run(context.Background()))

	// then
	realDecision := fixture.importItem(t, "9AE1")
	assert.False(t, realDecision.DryRun, "a dry run never replaces a real decision")
	assert.Equal(t, models.ArchiveImportSkippedRule, realDecision.Outcome)
	assert.True(t, afterDryRun.DryRun)
	assert.Equal(t, models.ArchiveImportSkippedRule, afterDryRun.Outcome)
	replaced := fixture.importItem(t, "9AE2")
	assert.False(t, replaced.DryRun, "a real run replaces a dry run's row")
	assert.Equal(t, 1, replaced.Attempts)
	var dryRuns int
	require.NoError(t, fixture.raw.Get(&dryRuns, `select count(*) from archive_import_runs where dry_run`))
	assert.Equal(t, 1, dryRuns)
}

func Test_should_end_run_partial_when_run_for_is_over_before_first_page(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	releases := &fakeArchiveReleases{released: []string{"9AF1"}}
	job := fixture.importJob(t, models.ArchiveImportModeWeekly, testArchiveImportConfig(), releases)
	start := time.Date(2026, time.December, 9, 2, 15, 0, 0, time.UTC)
	calls := 0
	job.now = func() time.Time {
		calls++
		return start.Add(time.Duration(calls-1) * time.Hour)
	}

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	run := fixture.lastImportRun(t)
	assert.Equal(t, models.ArchiveImportRunPartial, run.Status)
	assert.Equal(t, 1, run.Listed)
	assert.Equal(t, 0, run.Counts[models.ArchiveImportSkippedRule])
	end, err := fixture.database.ArchiveImports.LastCompleteWindowEnd(context.Background(), models.ArchiveImportModeWeekly)
	require.NoError(t, err)
	assert.Nil(t, end, "a partial run does not move the weekly window")
}

func Test_should_start_weekly_window_overlap_days_before_last_complete_window_when_one_ran(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	fixture.importRunRow(t, models.ArchiveImportModeWeekly, "complete", false, "2026-11-25")
	fixture.importRunRow(t, models.ArchiveImportModeWeekly, "complete", true, "2026-12-02")
	fixture.importRunRow(t, models.ArchiveImportModeWeekly, "partial", false, "2026-12-02")
	fixture.importRunRow(t, models.ArchiveImportModeBackfill, "complete", false, "2026-12-02")
	cfg := testArchiveImportConfig()
	cfg.Weekly.FirstReleaseDate = "2026-10-07"
	job := fixture.importJob(t, models.ArchiveImportModeWeekly, cfg, &fakeArchiveReleases{})

	// when
	window, err := job.window(context.Background(), time.Date(2026, time.December, 2, 2, 15, 0, 0, time.UTC))

	// then
	require.NoError(t, err)
	assert.Equal(t, archiveImportWindow{from: date("2026-11-11"), to: date("2026-12-02")}, window)
}

func Test_should_start_weekly_window_at_first_release_date_when_overlap_reaches_past_it(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	fixture.importRunRow(t, models.ArchiveImportModeWeekly, "complete", false, "2026-11-11")
	job := fixture.importJob(t, models.ArchiveImportModeWeekly, testArchiveImportConfig(), &fakeArchiveReleases{})

	// when
	window, err := job.window(context.Background(), time.Date(2026, time.November, 18, 2, 15, 0, 0, time.UTC))

	// then
	require.NoError(t, err)
	assert.Equal(t, archiveImportWindow{from: date("2026-11-04"), to: date("2026-11-18")}, window)
}

func Test_should_end_backfill_window_today_when_configured_end_is_ahead(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	cfg := testArchiveImportConfig()
	cfg.Backfill.ReleasedTo = "2027-01-01"
	job := fixture.importJob(t, models.ArchiveImportModeBackfill, cfg, &fakeArchiveReleases{})

	// when
	window, err := job.window(context.Background(), time.Date(2026, time.December, 3, 23, 15, 0, 0, time.UTC))

	// then
	require.NoError(t, err)
	assert.Equal(t, archiveImportWindow{from: date("2026-01-07"), to: date("2026-12-03")}, window)
}

func Test_should_complete_run_without_listing_when_first_release_date_is_ahead(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	cfg := testArchiveImportConfig()
	cfg.Weekly.FirstReleaseDate = time.Now().UTC().AddDate(0, 0, 7).Format(time.DateOnly)
	releases := &fakeArchiveReleases{released: []string{"9AG1"}}
	job := fixture.importJob(t, models.ArchiveImportModeWeekly, cfg, releases)

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Empty(t, releases.windows, "nothing is listed before the first release date")
	run := fixture.lastImportRun(t)
	assert.Equal(t, models.ArchiveImportRunComplete, run.Status)
	assert.Equal(t, run.ReleasedFrom, run.ReleasedTo)
	assert.Equal(t, 0, run.Listed)
}

func Test_should_refuse_job_when_a_source_is_missing(t *testing.T) {
	// given
	sources := ArchiveImportSources{
		RCSB:       rcsb.NewClient(),
		SIFTS:      sifts.NewClient(),
		Releases:   &fakeArchiveReleases{},
		Thumbnails: unusedThumbnails{},
	}
	cfg := testArchiveImportConfig()
	mode := models.ArchiveImportModeWeekly
	testCases := []struct {
		name     string
		database *db.DB
		change   func(sources *ArchiveImportSources)
		want     string
	}{
		{name: "database", database: nil, change: func(*ArchiveImportSources) {}, want: "database is nil"},
		{name: "RCSB", database: &db.DB{}, change: func(s *ArchiveImportSources) { s.RCSB = nil }, want: "RCSB client is nil"},
		{name: "SIFTS", database: &db.DB{}, change: func(s *ArchiveImportSources) { s.SIFTS = nil }, want: "SIFTS client is nil"},
		{name: "releases", database: &db.DB{}, change: func(s *ArchiveImportSources) { s.Releases = nil }, want: "RCSB release source is nil"},
		{name: "thumbnails", database: &db.DB{}, change: func(s *ArchiveImportSources) { s.Thumbnails = nil }, want: "thumbnail store is nil"},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			changed := sources
			testCase.change(&changed)

			// when
			job, err := NewArchiveImportJob(testCase.database, changed, mode, cfg, validation.ModeEnforce, nil)

			// then
			require.Error(t, err)
			assert.EqualError(t, err, testCase.want)
			assert.Nil(t, job)
		})
	}
}

func Test_should_judge_rerefinement_by_the_rule_when_its_original_is_not_held(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	summary := qualifyingSummary("9AH1")
	summary.Resolution = new(2.6)
	summary.Related = []rcsb.EntryRelatedEntry{{DBName: "PDB", DBID: "9AH0", ContentType: "re-refinement"}}
	releases := &fakeArchiveReleases{released: []string{"9AH1"}, summaries: map[string]rcsb.EntrySummary{"9AH1": summary}}
	job := fixture.importJob(t, models.ArchiveImportModeBackfill, testArchiveImportConfig(), releases)

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	item := fixture.importItem(t, "9AH1")
	assert.Equal(t, models.ArchiveImportSkippedRule, item.Outcome)
	assert.Equal(t, new(models.ArchiveImportReasonResolution), item.Reason)
	assert.Nil(t, item.OriginalPDBID)
}

func Test_should_try_failure_again_when_the_window_no_longer_lists_it(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	releases := &fakeArchiveReleases{
		released:  []string{"9AM1"},
		summaries: map[string]rcsb.EntrySummary{"9AM1": qualifyingSummary("9AM1")},
	}
	job := fixture.importJob(t, models.ArchiveImportModeWeekly, testArchiveImportConfig(), releases)
	require.NoError(t, job.Run(context.Background()))
	releases.released = nil

	// when
	require.NoError(t, job.Run(context.Background()))
	second := fixture.lastImportRun(t)
	require.NoError(t, job.Run(context.Background()))
	require.NoError(t, job.Run(context.Background()))
	fourth := fixture.lastImportRun(t)

	// then
	assert.Equal(t, 0, second.Listed)
	assert.Equal(t, 1, second.Counts[models.ArchiveImportFailed], "the failure is tried again outside the window")
	assert.Equal(t, 3, fixture.importItem(t, "9AM1").Attempts)
	assert.Equal(t, 0, fourth.Counts[models.ArchiveImportFailed], "three failed runs settle the entry")
}

func Test_should_decide_rerefinement_after_its_original_when_the_original_is_in_a_later_page(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	nmr := qualifyingSummary("9AN3")
	nmr.Methods = []string{"SOLUTION NMR"}
	releases := &fakeArchiveReleases{
		// Same release day: RCSB lists the re-refinement first.
		released: []string{"9AN2", "9AN1", "9AN3"},
		summaries: map[string]rcsb.EntrySummary{
			"9AN1": qualifyingSummary("9AN1"),
			"9AN2": rerefining("9AN2", "9AN1"),
			"9AN3": nmr,
		},
	}
	job := fixture.importJob(t, models.ArchiveImportModeBackfill, testArchiveImportConfig(), releases)
	job.pageSize = 1

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"9AN2"}, {"9AN1"}, {"9AN3"}}, releases.pages,
		"the original moves into its re-refinement's page")
	run := fixture.lastImportRun(t)
	assert.Equal(t, models.ArchiveImportRunComplete, run.Status)
	assert.Equal(t, 3, run.Counts[models.ArchiveImportFailed]+run.Counts[models.ArchiveImportSkippedRule],
		"each ID is decided once; the test RCSB fails the two it would create")
}

func Test_should_decide_entries_that_re_refine_each_other_when_they_are_in_different_pages(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	releases := &fakeArchiveReleases{
		released:  []string{"9AP1", "9AP2"},
		summaries: map[string]rcsb.EntrySummary{"9AP1": rerefining("9AP1", "9AP2"), "9AP2": rerefining("9AP2", "9AP1")},
	}
	job := fixture.importJob(t, models.ArchiveImportModeBackfill, testArchiveImportConfig(), releases)
	job.pageSize = 1

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"9AP1"}, {"9AP2"}}, releases.pages, "9AP2 moves into 9AP1's page, and both are decided")
	assert.Equal(t, models.ArchiveImportRunComplete, fixture.lastImportRun(t).Status)
	assert.Equal(t, models.ArchiveImportFailed, fixture.importItem(t, "9AP1").Outcome)
	assert.Equal(t, models.ArchiveImportFailed, fixture.importItem(t, "9AP2").Outcome)
}

// depositedModelBuild is a Deposited model of pdbID with its coordinate file, as the import
// builds one, without its RCSB values.
func depositedModelBuild(pdbID string) archiveImportModelBuild {
	revision := models.ModelRevision{Title: new(archiveImportModelTitle)}
	revision.Metadata.ExternalRefs = map[models.ModelSource]string{models.ModelSourcePDB: pdbID}
	revision.Metadata.ModelType = new(models.StructureModelTypeDeposited)
	revision.Metadata.Purpose = new(models.ModelPurposeReference)
	coordinates := rcsb.Artifact{Format: "cif", URI: "https://files.rcsb.org/download/" + pdbID + ".cif"}
	return archiveImportModelBuild{
		revision: revision,
		files:    []models.Artifact{archiveImportFile(pdbID, coordinates, ".cif", models.ArtifactLevelL2, models.ArtifactTypeModel)},
	}
}

func Test_should_find_filing_that_committed_while_it_waited_when_job_files_the_same_rerefinement(t *testing.T) {
	// given: a filing of 9AQ1 under the original entry holds the entry's lock, not yet committed
	fixture := newRederiveFixture(t)
	original := fixture.seedArchiveEntry(t, "9AQ0", models.EntryMetadata{})
	job := fixture.importJob(t, models.ArchiveImportModeWeekly, testArchiveImportConfig(), &fakeArchiveReleases{})
	ctx := context.Background()
	filed, release, otherDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		otherDone <- fixture.database.Do(ctx, func(ctx context.Context) error {
			if err := fixture.database.Entries.Lock(ctx, original.entryID); err != nil {
				return err
			}
			_, err := job.createModel(ctx, original.entryID, depositedModelBuild("9AQ1"),
				archiveRevisionSource{pdbID: "9AQ1", summary: "filed from the PDB ID"}, time.Now().UTC())
			close(filed)
			<-release
			return err
		})
	}()
	<-filed

	// when: the job files the same re-refinement, waits for the lock, and the other filing commits
	result := make(chan error, 1)
	go func() {
		result <- fixture.database.Do(ctx, func(ctx context.Context) error {
			_, err := job.fileRerefinement(ctx, "9AQ1", archiveHeldEntry{entryID: original.entryID, pdbID: "9AQ0"},
				depositedModelBuild("9AQ1"))
			return err
		})
	}()
	select {
	case err := <-result:
		require.Failf(t, "the job filed while the entry was locked", "err: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	close(release)
	require.NoError(t, <-otherDone)
	var err error
	select {
	case err = <-result:
	case <-time.After(20 * time.Second):
		require.FailNow(t, "the job did not go on after the lock was released")
	}

	// then
	var held *errArchiveImportHeld
	require.ErrorAs(t, err, &held)
	assert.Equal(t, models.ArchiveImportReasonInReview, held.reason)
	var filings int
	require.NoError(t, fixture.raw.Get(&filings,
		`select count(*) from model_revisions where metadata->'external_refs'->>'pdb' = '9AQ1'`))
	assert.Equal(t, 1, filings, "one filing of the re-refinement, not two")
}

func Test_should_refuse_to_file_rerefinement_when_its_original_was_deleted_after_the_plan(t *testing.T) {
	// given: the original entry is deleted while the job reads RCSB
	fixture := newRederiveFixture(t)
	original := fixture.seedArchiveEntry(t, "9AR0", models.EntryMetadata{})
	job := fixture.importJob(t, models.ArchiveImportModeWeekly, testArchiveImportConfig(), &fakeArchiveReleases{})
	_, err := fixture.raw.Exec(`update entries set state = $2 where id = $1`, original.entryID, string(models.EntryStateDeleted))
	require.NoError(t, err)

	// when
	err = fixture.database.Do(context.Background(), func(ctx context.Context) error {
		_, err := job.fileRerefinement(ctx, "9AR1", archiveHeldEntry{entryID: original.entryID, pdbID: "9AR0"},
			depositedModelBuild("9AR1"))
		return err
	})

	// then
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no longer holds 9AR0")
	var held *errArchiveImportHeld
	assert.False(t, errors.As(err, &held), "a failure, so the next run judges it again")
	var filings int
	require.NoError(t, fixture.raw.Get(&filings,
		`select count(*) from model_revisions where metadata->'external_refs'->>'pdb' = '9AR1'`))
	assert.Equal(t, 0, filings)
}

func Test_should_record_rerefinement_as_waiting_when_its_original_fails_in_the_same_run(t *testing.T) {
	// given: an original the test RCSB fails, and its re-refinement below the rule's resolution
	fixture := newRederiveFixture(t)
	rerefinement := rerefining("9AS2", "9AS1")
	rerefinement.Resolution = new(2.6)
	releases := &fakeArchiveReleases{
		released:  []string{"9AS1", "9AS2"},
		summaries: map[string]rcsb.EntrySummary{"9AS1": qualifyingSummary("9AS1"), "9AS2": rerefinement},
	}
	job := fixture.importJob(t, models.ArchiveImportModeBackfill, testArchiveImportConfig(), releases)

	// when
	require.NoError(t, job.Run(context.Background()))
	first := fixture.importItem(t, "9AS2")
	require.NoError(t, job.Run(context.Background()))

	// then
	assert.Equal(t, models.ArchiveImportFailed, fixture.importItem(t, "9AS1").Outcome)
	assert.Equal(t, models.ArchiveImportFailed, first.Outcome, "not skipped by the rule while its original may still come")
	assert.Equal(t, new("re-refines 9AS1, whose import failed; tried again with it"), first.Error)
	assert.Equal(t, 2, fixture.importItem(t, "9AS2").Attempts, "tried again with its original")
}

func Test_should_decide_each_link_after_its_original_when_a_rerefinement_chain_spans_pages(t *testing.T) {
	// given 9AT3 re-refines 9AT2, which re-refines 9AT1 (NMR, skipped by the rule), one per page,
	// listed newest first (same release day)
	fixture := newRederiveFixture(t)
	nmr := qualifyingSummary("9AT1")
	nmr.Methods = []string{"SOLUTION NMR"}
	releases := &fakeArchiveReleases{
		released: []string{"9AT3", "9AT2", "9AT1"},
		summaries: map[string]rcsb.EntrySummary{
			"9AT1": nmr,
			"9AT2": rerefining("9AT2", "9AT1"),
			"9AT3": rerefining("9AT3", "9AT2"),
		},
	}
	job := fixture.importJob(t, models.ArchiveImportModeBackfill, testArchiveImportConfig(), releases)
	job.pageSize = 1

	// when
	err := job.Run(context.Background())

	// then 9AT2 is decided before 9AT3: the test RCSB fails its add, so 9AT3 waits for it
	require.NoError(t, err)
	assert.Equal(t, models.ArchiveImportSkippedRule, fixture.importItem(t, "9AT1").Outcome)
	assert.Equal(t, models.ArchiveImportFailed, fixture.importItem(t, "9AT2").Outcome)
	waiting := fixture.importItem(t, "9AT3")
	require.NotNil(t, waiting.Error)
	assert.Equal(t, "re-refines 9AT2, whose import failed; tried again with it", *waiting.Error)
	run := fixture.lastImportRun(t)
	assert.Equal(t, models.ArchiveImportRunComplete, run.Status)
	assert.Equal(t, 3, run.Counts[models.ArchiveImportFailed]+run.Counts[models.ArchiveImportSkippedRule],
		"each ID is decided once")
}

func Test_should_decide_retried_rerefinement_after_its_original_when_the_original_waits_for_its_own(t *testing.T) {
	// given a failed 9AU3 that re-refines 9AU2, which a later run lists with its own original
	// 9AU1 (NMR, skipped by the rule); the retry goes first, one ID per page
	fixture := newRederiveFixture(t)
	nmr := qualifyingSummary("9AU1")
	nmr.Methods = []string{"SOLUTION NMR"}
	releases := &fakeArchiveReleases{
		released: []string{"9AU3"},
		summaries: map[string]rcsb.EntrySummary{
			"9AU1": nmr,
			"9AU2": rerefining("9AU2", "9AU1"),
			"9AU3": rerefining("9AU3", "9AU2"),
		},
	}
	job := fixture.importJob(t, models.ArchiveImportModeBackfill, testArchiveImportConfig(), releases)
	job.pageSize = 1
	require.NoError(t, job.Run(context.Background()))
	require.Equal(t, models.ArchiveImportFailed, fixture.importItem(t, "9AU3").Outcome)
	releases.released = []string{"9AU2", "9AU1"}

	// when
	err := job.Run(context.Background())

	// then 9AU2 is decided before the retried 9AU3, which waits for it
	require.NoError(t, err)
	assert.Equal(t, models.ArchiveImportFailed, fixture.importItem(t, "9AU2").Outcome)
	retried := fixture.importItem(t, "9AU3")
	require.NotNil(t, retried.Error)
	assert.Equal(t, "re-refines 9AU2, whose import failed; tried again with it", *retried.Error)
	assert.Equal(t, 2, retried.Attempts)
}
