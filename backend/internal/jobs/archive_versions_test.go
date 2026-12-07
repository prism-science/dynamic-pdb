package jobs

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/archive"
	"dynamic-pdb/lib/rcsb"
)

func Test_should_read_latest_version_when_rcsb_entry_has_revision_history(t *testing.T) {
	// given
	revisionDate := time.Date(2026, 8, 12, 0, 0, 0, 0, time.UTC)
	mapping := archive.EntryMapping{
		LatestRevisionOrdinal: new(9),
		LatestVersion:         new("4.3"),
		LatestRevisionDate:    &revisionDate,
	}

	// when
	version, err := archiveVersionOf(mapping)

	// then
	require.NoError(t, err)
	assert.Equal(t, models.ArchiveVersion{Ordinal: 9, Version: "4.3", RevisionDate: &revisionDate}, version)
}

func Test_should_fail_when_rcsb_entry_has_no_revision_history(t *testing.T) {
	// given
	mapping := archive.EntryMapping{LatestVersion: new("4.3")}

	// when
	_, err := archiveVersionOf(mapping)

	// then
	require.ErrorContains(t, err, "RCSB entry has no revision history")
}

func Test_should_apply_only_newer_archive_versions_when_job_has_a_baseline(t *testing.T) {
	// given
	applied := &models.ArchiveVersion{Ordinal: 8, Version: "4.2"}

	// when
	newer := isNewerArchiveVersion(applied, models.ArchiveVersion{Ordinal: 9, Version: "4.3"})
	same := isNewerArchiveVersion(applied, models.ArchiveVersion{Ordinal: 8, Version: "4.2"})
	older := isNewerArchiveVersion(applied, models.ArchiveVersion{Ordinal: 7, Version: "4.1"})

	// then
	assert.True(t, newer)
	assert.False(t, same)
	assert.False(t, older)
}

func Test_should_list_each_revision_group_once_when_several_versions_are_applied(t *testing.T) {
	// given
	revisionDate := time.Date(2026, 8, 12, 0, 0, 0, 0, time.UTC)
	applied := models.ArchiveVersion{Ordinal: 7, Version: "4.1"}
	latest := models.ArchiveVersion{Ordinal: 9, Version: "4.3", RevisionDate: &revisionDate}
	groups := []archive.RevisionGroup{
		{Group: "Advisory", RevisionOrdinal: 7},
		{Group: "Data collection", RevisionOrdinal: 8},
		{Group: "Derived calculations", RevisionOrdinal: 9},
		{Group: "Data collection", RevisionOrdinal: 9},
	}

	// when
	summary := archiveChangeSummary(applied, latest, groups)

	// then
	assert.Equal(t, "RCSB version 4.3 (2026-08-12): Data collection; Derived calculations", summary)
}

func Test_should_name_only_the_version_when_rcsb_lists_no_groups_for_it(t *testing.T) {
	// given
	applied := models.ArchiveVersion{Ordinal: 1, Version: "1.0"}
	latest := models.ArchiveVersion{Ordinal: 2, Version: "1.1"}

	// when
	summary := archiveChangeSummary(applied, latest, nil)

	// then
	assert.Equal(t, "RCSB version 1.1", summary)
}

func Test_should_describe_obsolete_entry_with_date_and_successors_when_rcsb_removed_it(t *testing.T) {
	// given
	removed := rcsb.RemovedEntry{ReplacedBy: []string{"8R76"}, RemoveDate: "2024-01-17T00:00:00.000+00:00"}

	// when
	status, err := removedArchiveStatus(models.EntryArchiveStateObsolete, removed)
	require.NoError(t, err)
	summary, err := removalChangeSummary("4YYU", status)

	// then
	require.NoError(t, err)
	require.NotNil(t, status.ObsoletedAt)
	assert.Equal(t, models.EntryArchiveStateObsolete, status.State)
	assert.Equal(t, time.Date(2024, 1, 17, 0, 0, 0, 0, time.UTC), status.ObsoletedAt.UTC())
	assert.Equal(t, []string{"8R76"}, status.SupersededBy)
	assert.Equal(t, "RCSB obsoleted 4YYU on 2024-01-17; superseded by 8R76", summary)
}

func Test_should_describe_obsolete_entry_without_successor_when_rcsb_names_none(t *testing.T) {
	// given
	removed := rcsb.RemovedEntry{RemoveDate: "2018-03-07T00:00:00.000+00:00"}

	// when
	status, err := removedArchiveStatus(models.EntryArchiveStateObsolete, removed)
	require.NoError(t, err)
	summary, err := removalChangeSummary("5P9Q", status)

	// then
	require.NoError(t, err)
	assert.Empty(t, status.SupersededBy)
	assert.Equal(t, "RCSB obsoleted 5P9Q on 2018-03-07", summary)
}

func Test_should_fail_when_removal_date_is_malformed(t *testing.T) {
	// given
	removed := rcsb.RemovedEntry{RemoveDate: "yesterday"}

	// when
	_, err := removedArchiveStatus(models.EntryArchiveStateObsolete, removed)

	// then
	require.ErrorContains(t, err, "parse RCSB removal date")
}

func Test_should_mark_obsolete_and_fill_title_when_untitled_entry_is_obsoleted(t *testing.T) {
	// given
	current := models.EntryRevision{}
	removed := rcsb.RemovedEntry{
		ReplacedBy: []string{"8R76"},
		RemoveDate: "2024-01-17T00:00:00.000+00:00",
		Title:      " Ficin C crystal form I ",
	}

	// when
	update, changed, err := planRemovedEntryUpdate("4YYU", models.EntryArchiveStateObsolete, current, removed)

	// then
	require.NoError(t, err)
	assert.True(t, changed)
	require.NotNil(t, update.title)
	assert.Equal(t, "Ficin C crystal form I", *update.title)
	assert.Equal(t, models.EntryArchiveStateObsolete, update.status.State)
	assert.Equal(t,
		"RCSB obsoleted 4YYU on 2024-01-17; superseded by 8R76; title from RCSB's removal record",
		update.summary)
}

func Test_should_keep_title_when_obsoleted_entry_already_has_one(t *testing.T) {
	// given
	current := models.EntryRevision{Title: new("outdated title")}
	removed := rcsb.RemovedEntry{RemoveDate: "2024-01-17T00:00:00.000+00:00", Title: "Ficin C crystal form I"}

	// when
	update, changed, err := planRemovedEntryUpdate("4YYU", models.EntryArchiveStateObsolete, current, removed)

	// then
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Nil(t, update.title)
	assert.Equal(t, "RCSB obsoleted 4YYU on 2024-01-17", update.summary)
}

func Test_should_fill_only_title_when_untitled_entry_is_already_obsolete(t *testing.T) {
	// given: the status as the database returns it, in UTC
	current := models.EntryRevision{
		Title: new("  "),
		Metadata: models.EntryMetadata{ArchiveStatus: &models.EntryArchiveStatus{
			State:        models.EntryArchiveStateObsolete,
			ObsoletedAt:  new(time.Date(2025, 9, 10, 0, 0, 0, 0, time.UTC)),
			SupersededBy: []string{"9RVI"},
		}},
	}
	removed := rcsb.RemovedEntry{
		ReplacedBy: []string{"9RVI"},
		RemoveDate: "2025-09-10T00:00:00.000+00:00",
		Title:      "10 micrometer HEWL crystals",
	}

	// when
	update, changed, err := planRemovedEntryUpdate("8PYQ", models.EntryArchiveStateObsolete, current, removed)

	// then
	require.NoError(t, err)
	assert.True(t, changed)
	require.NotNil(t, update.title)
	assert.Equal(t, "10 micrometer HEWL crystals", *update.title)
	assert.Equal(t, "Title from RCSB's removal record of 8PYQ", update.summary)
}

func Test_should_change_nothing_when_entry_already_records_obsolete_status_and_title(t *testing.T) {
	// given
	current := models.EntryRevision{
		Title: new("Ficin C crystal form I"),
		Metadata: models.EntryMetadata{ArchiveStatus: &models.EntryArchiveStatus{
			State:        models.EntryArchiveStateObsolete,
			ObsoletedAt:  new(time.Date(2024, 1, 17, 0, 0, 0, 0, time.UTC)),
			SupersededBy: []string{"8R76"},
		}},
	}
	removed := rcsb.RemovedEntry{
		ReplacedBy: []string{"8R76"},
		RemoveDate: "2024-01-17T00:00:00.000+00:00",
		Title:      "Ficin C crystal form I",
	}

	// when
	_, changed, err := planRemovedEntryUpdate("4YYU", models.EntryArchiveStateObsolete, current, removed)

	// then
	require.NoError(t, err)
	assert.False(t, changed)
}

func Test_should_record_new_successor_when_rcsb_names_another_one(t *testing.T) {
	// given
	current := models.EntryRevision{
		Title: new("Ficin C crystal form I"),
		Metadata: models.EntryMetadata{ArchiveStatus: &models.EntryArchiveStatus{
			State:        models.EntryArchiveStateObsolete,
			ObsoletedAt:  new(time.Date(2024, 1, 17, 0, 0, 0, 0, time.UTC)),
			SupersededBy: []string{"8R76"},
		}},
	}
	removed := rcsb.RemovedEntry{ReplacedBy: []string{"8R76", "9ABC"}, RemoveDate: "2024-01-17T00:00:00.000+00:00"}

	// when
	update, changed, err := planRemovedEntryUpdate("4YYU", models.EntryArchiveStateObsolete, current, removed)

	// then
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, []string{"8R76", "9ABC"}, update.status.SupersededBy)
	assert.Equal(t, "RCSB obsoleted 4YYU on 2024-01-17; superseded by 8R76, 9ABC", update.summary)
}

func Test_should_map_each_status_code_to_its_own_archive_state_when_rcsb_removed_the_entry(t *testing.T) {
	for statusCode, want := range map[string]models.EntryArchiveState{
		rcsb.StatusCodeObsolete:    models.EntryArchiveStateObsolete,
		rcsb.StatusCodeWithdrawn:   models.EntryArchiveStateWithdrawn,
		rcsb.StatusCodeRemoved:     models.EntryArchiveStateRemoved,
		rcsb.StatusCodeTransferred: models.EntryArchiveStateTransferred,
	} {
		t.Run(statusCode, func(t *testing.T) {
			// given: statusCode, as RCSB's holdings give it for the removed entry

			// when
			state, err := archiveStateOf(statusCode)

			// then
			require.NoError(t, err)
			assert.Equal(t, want, state)
		})
	}
}

func Test_should_fail_when_removed_entry_has_unknown_status_code(t *testing.T) {
	// given
	statusCode := "REL"

	// when
	_, err := archiveStateOf(statusCode)

	// then
	require.ErrorContains(t, err, "unknown status code of removed RCSB entry: REL")
}

func Test_should_fail_when_archive_state_is_unknown(t *testing.T) {
	// given
	state := models.EntryArchiveState("gone")

	// when
	_, err := removalVerb(state)

	// then
	require.ErrorContains(t, err, "unknown entry archive state: gone")
}

func Test_should_fail_when_obsoleted_entry_has_no_removal_date(t *testing.T) {
	// given
	removed := rcsb.RemovedEntry{ReplacedBy: []string{"8R76"}}

	// when
	_, err := removedArchiveStatus(models.EntryArchiveStateObsolete, removed)

	// then
	require.ErrorContains(t, err, "parse RCSB removal date")
}

func Test_should_mark_transferred_entry_without_date_when_rcsb_record_has_none(t *testing.T) {
	// given: RCSB's removal endpoint serves a transferred theoretical model without a removal record
	current := models.EntryRevision{Title: new("theoretical model")}
	removed := rcsb.RemovedEntry{}

	// when
	update, changed, err := planRemovedEntryUpdate("1A20", models.EntryArchiveStateTransferred, current, removed)

	// then
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, models.EntryArchiveStateTransferred, update.status.State)
	assert.Nil(t, update.status.ObsoletedAt)
	assert.Empty(t, update.status.SupersededBy)
	assert.Equal(t, "RCSB transferred 1A20", update.summary)
}

func Test_should_name_the_removal_with_its_own_verb_when_entry_was_withdrawn_or_removed(t *testing.T) {
	// given
	removedAt := time.Date(2025, 3, 4, 0, 0, 0, 0, time.UTC)

	// when
	withdrawn, withdrawnErr := removalChangeSummary("1ABC",
		models.EntryArchiveStatus{State: models.EntryArchiveStateWithdrawn, ObsoletedAt: &removedAt})
	removed, removedErr := removalChangeSummary("2ABC", models.EntryArchiveStatus{State: models.EntryArchiveStateRemoved})

	// then
	require.NoError(t, withdrawnErr)
	require.NoError(t, removedErr)
	assert.Equal(t, "RCSB withdrew 1ABC on 2025-03-04", withdrawn)
	assert.Equal(t, "RCSB removed 2ABC", removed)
}
