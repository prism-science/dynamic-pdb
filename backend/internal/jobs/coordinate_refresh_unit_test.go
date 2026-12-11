package jobs

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/rcsb"
)

func Test_should_leave_out_other_content_types_when_reading_the_revisions_since_the_copy(t *testing.T) {
	// given
	details := refreshEntryDetails(refreshV10, refreshV11)
	details.RevisionHistory = append(details.RevisionHistory, rcsb.EntryRevisionHistory{
		Ordinal: 3, DataContentType: "Structure factors", MajorRevision: 1, MinorRevision: 0,
		RevisionDate: "2026-09-02T00:00:00.000+00:00",
	})
	details.RevisionCategories = append(details.RevisionCategories, rcsb.EntryRevisionCategory{
		Category: "atom_site", DataContentType: "Structure factors", RevisionOrdinal: 3,
	})

	// when
	since, err := revisionsSinceCopy(details, refreshCopiedAt)

	// then
	require.NoError(t, err)
	assert.Equal(t, []string{"1.1 (2026-08-12)"}, since.versions)
	assert.Equal(t, []string{"Structure factors"}, since.otherContentTypes)
	assert.False(t, since.atomSiteChanged)
	assert.Equal(t, "Derived calculations; Structure summary", since.groupSplit())
}

func Test_should_name_no_groups_when_rcsb_recorded_no_version_since_the_copy(t *testing.T) {
	// when
	since, err := revisionsSinceCopy(refreshEntryDetails(refreshV10), refreshCopiedAt)

	// then
	require.NoError(t, err)
	assert.Empty(t, since.versions)
	assert.Equal(t, "none", since.groupSplit())
}

func Test_should_fail_when_rcsb_dates_a_revision_in_another_form(t *testing.T) {
	// given
	details := refreshEntryDetails(refreshV10)
	details.RevisionHistory[0].RevisionDate = "2020-01-15"

	// when
	_, err := revisionsSinceCopy(details, refreshCopiedAt)

	// then
	require.ErrorContains(t, err, `revision 1 has date "2020-01-15"`)
}

func Test_should_summarize_a_refresh_without_groups_or_a_declared_checksum(t *testing.T) {
	// given
	revisionDate := time.Date(2026, 8, 12, 0, 0, 0, 0, time.UTC)
	found := examination{latest: models.ArchiveVersion{Ordinal: 2, Version: "1.1", RevisionDate: &revisionDate}}

	// when
	summary := coordinateRefreshSummary(models.Artifact{CreatedAt: refreshCopiedAt}, found)

	// then
	assert.Equal(t, "Coordinate file refreshed from RCSB version 1.1 (2026-08-12). The file read on 2026-08-10 stays on the previous revision.",
		summary)
}

func Test_should_keep_only_the_head_of_a_file_when_the_buffer_is_full(t *testing.T) {
	// given
	head := &limitedBuffer{limit: 4}

	// when
	first, firstErr := head.Write([]byte("abc"))
	second, secondErr := head.Write([]byte("defg"))

	// then
	require.NoError(t, firstErr)
	require.NoError(t, secondErr)
	assert.Equal(t, 3, first)
	assert.Equal(t, 4, second)
	assert.Equal(t, "abcd", head.buffer.String())
}

func Test_should_name_a_dry_run_outcome_by_what_it_would_do(t *testing.T) {
	assert.Equal(t, "would_refresh", refreshRefresh.summaryKey(false))
	assert.Equal(t, "refreshed", refreshRefresh.summaryKey(true))
	assert.Equal(t, "in_review", refreshInReview.summaryKey(false))
}

func Test_should_fail_loudly_when_logging_an_unknown_outcome(t *testing.T) {
	// given
	job := &CoordinateRefreshJob{logger: slog.New(slog.DiscardHandler)}

	// when / then
	assert.PanicsWithValue(t, "unknown coordinate refresh outcome: surprise", func() {
		job.logModel(db.MismatchedCoordinateFile{}, examination{outcome: "surprise"})
	})
}

func Test_should_refuse_a_run_when_its_settings_are_wrong(t *testing.T) {
	for name, testCase := range map[string]struct {
		cfg     CoordinateRefreshConfig
		message string
	}{
		"negative limit":       {cfg: CoordinateRefreshConfig{Limit: -1, Rate: 1, PageSize: 1}, message: "limit"},
		"no rate":              {cfg: CoordinateRefreshConfig{PageSize: 1}, message: "rate"},
		"no page size":         {cfg: CoordinateRefreshConfig{Rate: 1}, message: "page size"},
		"lower-case PDB ID":    {cfg: CoordinateRefreshConfig{Rate: 1, PageSize: 1, PDBIDs: []string{"3gah"}}, message: "upper case"},
		"PDB ID with a space":  {cfg: CoordinateRefreshConfig{Rate: 1, PageSize: 1, PDBIDs: []string{" 3GAH"}}, message: "upper case"},
		"an empty PDB ID item": {cfg: CoordinateRefreshConfig{Rate: 1, PageSize: 1, PDBIDs: []string{""}}, message: "upper case"},
	} {
		t.Run(name, func(t *testing.T) {
			// when
			err := testCase.cfg.Validate()

			// then
			require.Error(t, err)
			assert.True(t, strings.Contains(err.Error(), testCase.message), err.Error())
		})
	}
}
