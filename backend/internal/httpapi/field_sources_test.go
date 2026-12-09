package httpapi

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	domainmodels "dynamic-pdb/backend/internal/models"
)

func Test_should_return_null_field_sources_when_revision_predates_sources(t *testing.T) {
	// given
	var sources domainmodels.FieldSources

	// when
	response, err := fieldSourcesFromModel(sources)

	// then
	require.NoError(t, err)
	assert.Nil(t, response)
}

func Test_should_key_field_sources_by_pointer_when_revision_has_sources(t *testing.T) {
	// given
	retrievedAt := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	sources := domainmodels.FieldSources{
		domainmodels.EntryFieldTitle: {Source: domainmodels.FieldSourceDepositor},
		domainmodels.EntryFieldResolution: {
			Source:      domainmodels.FieldSourceRCSB,
			Accession:   new("1ABC"),
			RetrievedAt: &retrievedAt,
		},
	}

	// when
	response, err := fieldSourcesFromModel(sources)

	// then
	require.NoError(t, err)
	require.NotNil(t, response)
	assert.Equal(t, FieldSources{
		"/title":               {Source: FieldSourceSourceDepositor},
		"/metadata/resolution": {Source: FieldSourceSourceRcsb, Accession: new("1ABC"), RetrievedAt: &retrievedAt},
	}, *response)
}

func Test_should_return_artifact_and_sha256_when_value_was_read_from_a_file(t *testing.T) {
	// given
	artifactID := uuid.New()
	sources := domainmodels.FieldSources{
		domainmodels.ArchiveMetricField(domainmodels.MetricKeyRWork): {
			Source: domainmodels.FieldSourceFile, ArtifactID: &artifactID, SHA256: new("abc123"),
		},
	}

	// when
	response, err := fieldSourcesFromModel(sources)

	// then
	require.NoError(t, err)
	require.NotNil(t, response)
	assert.Equal(t, FieldSources{
		"/metrics/r_work": {Source: FieldSourceSourceFile, ArtifactId: &artifactID, Sha256: new("abc123")},
	}, *response)
}

func Test_should_fail_when_field_source_kind_is_unknown(t *testing.T) {
	// given
	sources := domainmodels.FieldSources{domainmodels.EntryFieldTitle: {Source: "guess"}}

	// when
	_, err := fieldSourcesFromModel(sources)

	// then
	require.ErrorContains(t, err, "unknown field source: guess")
}

func Test_should_return_release_when_archive_source_names_one(t *testing.T) {
	// given
	sources := domainmodels.FieldSources{
		domainmodels.EntryFieldTitle: {Source: domainmodels.FieldSourceRCSB, Accession: new("1ABC"), Release: new("4.3")},
	}

	// when
	response, err := fieldSourcesFromModel(sources)

	// then
	require.NoError(t, err)
	require.NotNil(t, response)
	assert.Equal(t, new("4.3"), (*response)["/title"].Release)
}

func Test_should_link_successors_to_registry_entries_when_entry_is_obsolete(t *testing.T) {
	// given
	obsoletedAt := time.Date(2024, 1, 17, 0, 0, 0, 0, time.UTC)
	status := &domainmodels.EntryArchiveStatus{
		State:        domainmodels.EntryArchiveStateObsolete,
		ObsoletedAt:  &obsoletedAt,
		SupersededBy: []string{"8R76", "8R78"},
	}
	registryEntries := map[string]string{"8R76": "dpdb_abcdefgh"}

	// when
	response, err := entryArchiveStatusFromModel(status, registryEntries)

	// then
	require.NoError(t, err)
	require.NotNil(t, response)
	assert.Equal(t, EntryArchiveStatus{
		State:       EntryArchiveStatusStateObsolete,
		ObsoletedAt: &obsoletedAt,
		SupersededBy: []EntrySuccessor{
			{PdbId: "8R76", EntryId: new("dpdb_abcdefgh")},
			{PdbId: "8R78"},
		},
	}, *response)
}

func Test_should_omit_archive_status_when_archive_still_serves_the_entry(t *testing.T) {
	// given
	var status *domainmodels.EntryArchiveStatus

	// when
	response, err := entryArchiveStatusFromModel(status, nil)

	// then
	require.NoError(t, err)
	assert.Nil(t, response)
}

func Test_should_fail_when_archive_state_is_unknown(t *testing.T) {
	// given
	status := &domainmodels.EntryArchiveStatus{State: "gone"}

	// when
	_, err := entryArchiveStatusFromModel(status, nil)

	// then
	require.ErrorContains(t, err, "unknown entry archive state: gone")
}

func Test_should_carry_archive_status_with_registry_successor_when_entry_info_is_built_for_obsolete_entry(t *testing.T) {
	// given
	obsoletedAt := time.Date(2025, 7, 16, 0, 0, 0, 0, time.UTC)
	revision := domainmodels.EntryRevision{
		EntryID: "dpdb_g88ss939",
		Metadata: domainmodels.EntryMetadata{
			ArchiveStatus: &domainmodels.EntryArchiveStatus{
				State:        domainmodels.EntryArchiveStateObsolete,
				ObsoletedAt:  &obsoletedAt,
				SupersededBy: []string{"9FXZ"},
			},
		},
	}
	registryEntries := map[string]string{"9FXZ": "dpdb_successor"}

	// when
	info, err := entryInfoAttributesFromRevision(revision, registryEntries)

	// then
	require.NoError(t, err)
	require.NotNil(t, info.ArchiveStatus)
	assert.Equal(t, EntryArchiveStatus{
		State:        EntryArchiveStatusStateObsolete,
		ObsoletedAt:  &obsoletedAt,
		SupersededBy: []EntrySuccessor{{PdbId: "9FXZ", EntryId: new("dpdb_successor")}},
	}, *info.ArchiveStatus)
}

func Test_should_carry_each_archive_state_when_entry_info_is_built_for_entry_removed_another_way(t *testing.T) {
	// given
	states := map[domainmodels.EntryArchiveState]EntryArchiveStatusState{
		domainmodels.EntryArchiveStateWithdrawn:   EntryArchiveStatusStateWithdrawn,
		domainmodels.EntryArchiveStateRemoved:     EntryArchiveStatusStateRemoved,
		domainmodels.EntryArchiveStateTransferred: EntryArchiveStatusStateTransferred,
	}

	for state, want := range states {
		revision := domainmodels.EntryRevision{
			EntryID:  "dpdb_removed",
			Metadata: domainmodels.EntryMetadata{ArchiveStatus: &domainmodels.EntryArchiveStatus{State: state}},
		}

		// when
		info, err := entryInfoAttributesFromRevision(revision, nil)

		// then
		require.NoError(t, err, state)
		require.NotNil(t, info.ArchiveStatus, state)
		assert.Equal(t, want, info.ArchiveStatus.State, state)
		assert.Nil(t, info.ArchiveStatus.ObsoletedAt, state)
		assert.Empty(t, info.ArchiveStatus.SupersededBy, state)
	}
}

func Test_should_omit_archive_status_when_entry_info_is_built_for_current_entry(t *testing.T) {
	// given
	revision := domainmodels.EntryRevision{EntryID: "dpdb_current"}

	// when
	info, err := entryInfoAttributesFromRevision(revision, nil)

	// then
	require.NoError(t, err)
	assert.Nil(t, info.ArchiveStatus)
}

func Test_should_fail_when_entry_info_has_unknown_archive_state(t *testing.T) {
	// given
	revision := domainmodels.EntryRevision{
		EntryID:  "dpdb_unknown",
		Metadata: domainmodels.EntryMetadata{ArchiveStatus: &domainmodels.EntryArchiveStatus{State: "gone"}},
	}

	// when
	_, err := entryInfoAttributesFromRevision(revision, nil)

	// then
	require.ErrorContains(t, err, "unknown entry archive state: gone")
}

func Test_should_list_archive_statuses_in_revision_order_when_some_entries_are_current(t *testing.T) {
	// given
	obsolete := &domainmodels.EntryArchiveStatus{State: domainmodels.EntryArchiveStateObsolete}
	revisions := []domainmodels.EntryRevision{
		{EntryID: "current"},
		{EntryID: "obsolete", Metadata: domainmodels.EntryMetadata{ArchiveStatus: obsolete}},
	}

	// when
	statuses := archiveStatusesOf(revisions)

	// then
	assert.Equal(t, []*domainmodels.EntryArchiveStatus{nil, obsolete}, statuses)
}
