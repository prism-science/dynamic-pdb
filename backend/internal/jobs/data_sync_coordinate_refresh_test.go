package jobs

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/archive"
	"dynamic-pdb/lib/rcsb"
)

// newCoordinateSyncFixture serves pdbID at versions 1.0 and 1.1, where 1.1 changed the
// coordinates, to a sync that replaces coordinate files.
func newCoordinateSyncFixture(t *testing.T, pdbID string) *residueFillFixture {
	t.Helper()
	fake := &residueFillRCSB{
		t:             t,
		pdbID:         pdbID,
		latestOrdinal: 2,
		groups:        []rcsb.EntryRevisionGroup{{Group: atomicModelGroup, RevisionOrdinal: 2}},
		features:      rcsbResidueFeatures(),
		requests:      map[rcsbResource]int{},
	}
	config := DataSyncConfig{CoordinateRevisions: true, FillMissingResidueData: true}
	return &residueFillFixture{syncRunFixture: newSyncRunFixtureServing(t, http.HandlerFunc(fake.serve), config), rcsb: fake}
}

// rcsbCoordinateFile makes the seeded coordinate file RCSB's coordinate file of the fixture's
// entry, standing for version (none when empty).
func (f *residueFillFixture) rcsbCoordinateFile(t *testing.T, version string) func(*models.Artifact) {
	t.Helper()
	strategy, ok := f.job.strategies[1].(*modelSyncStrategy)
	require.True(t, ok)
	file, err := strategy.rcsbClient.GetFile(context.Background(), f.rcsb.pdbID, rcsb.CoordinateFile(f.rcsb.pdbID))
	require.NoError(t, err)
	return func(artifact *models.Artifact) {
		artifact.Type = models.ArtifactTypeModel
		artifact.URI = &file.URI
		artifact.Metadata = map[string]any{}
		if version != "" {
			artifact.Metadata = map[string]any{archiveVersionMetadataKey: version}
		}
	}
}

func (f *residueFillFixture) modelFiles(t *testing.T, model seededDepositedModel) []models.Artifact {
	t.Helper()
	revision := f.activeRevision(t, model)
	files, err := f.database.Artifacts.List(context.Background(), db.ArtifactFilters{
		ModelRevisionID: &revision.ID,
		Types:           []models.ArtifactType{models.ArtifactTypeModel},
	})
	require.NoError(t, err)
	return files
}

func Test_should_apply_a_coordinate_change_without_a_new_file_when_the_linked_file_stands_for_it(t *testing.T) {
	// given: the job applied 1.0; RCSB's 1.1 changed the coordinates, and the coordinate file
	// refresh already linked the file of 1.1, whose copy the checksum job has not made yet
	fixture := newCoordinateSyncFixture(t, "1CSA")
	model := fixture.seedDepositedModel(t, models.ModelMetadata{}, nil, fixture.rcsbCoordinateFile(t, "1.1"))
	fixture.scheduleModelJob(t, model, archiveVersion(1, "1.0"))

	// when
	fixture.runDueJobs(t)

	// then: the version is applied and recorded, and the model still links the refreshed file
	assert.Equal(t, "1.1", fixture.modelJobRow(t, model).ArchiveVersion.String)
	files := fixture.modelFiles(t, model)
	require.Len(t, files, 1)
	assert.Equal(t, model.artifactID, files[0].ID)
}

func Test_should_wait_for_the_copy_before_a_coordinate_change_when_the_linked_file_stands_for_an_older_version(t *testing.T) {
	for name, version := range map[string]string{"older version": "1.0", "no version": ""} {
		t.Run(name, func(t *testing.T) {
			// given: as above, but the linked file is not the file of 1.1
			fixture := newCoordinateSyncFixture(t, "1CSB")
			model := fixture.seedDepositedModel(t, models.ModelMetadata{}, nil, fixture.rcsbCoordinateFile(t, version))
			fixture.scheduleModelJob(t, model, archiveVersion(1, "1.0"))

			// when
			fixture.runDueJobs(t)

			// then: the sync leaves the file swap for a later run, so the version stays unrecorded
			assert.Equal(t, "1.0", fixture.modelJobRow(t, model).ArchiveVersion.String)
			files := fixture.modelFiles(t, model)
			require.Len(t, files, 1)
			assert.Equal(t, model.artifactID, files[0].ID)
		})
	}
}

func Test_should_find_a_linked_file_covers_the_coordinate_changes_only_after_its_version(t *testing.T) {
	// given
	uri := "https://files.rcsb.org/download/1ABC.cif"
	history := []rcsb.EntryRevisionHistory{
		{Ordinal: 1, MajorRevision: 1, MinorRevision: 0},
		{Ordinal: 2, DataContentType: structureModelContentType, MajorRevision: 1, MinorRevision: 1},
		{Ordinal: 3, DataContentType: structureModelContentType, MajorRevision: 1, MinorRevision: 2},
		{Ordinal: 4, DataContentType: "Structure factors", MajorRevision: 1, MinorRevision: 3},
	}
	groups := []archive.RevisionGroup{{Group: atomicModelGroup, RevisionOrdinal: 2}}
	latest := models.ArchiveVersion{Ordinal: 3, Version: "1.2"}
	file := func(metadata any) []models.Artifact {
		return []models.Artifact{{Type: models.ArtifactTypeModel, URI: &uri, Metadata: metadata}}
	}
	for name, testCase := range map[string]struct {
		linked  []models.Artifact
		covered bool
	}{
		"file of the changed version":       {linked: file(map[string]any{archiveVersionMetadataKey: "1.1"}), covered: true},
		"file of a later version":           {linked: file(map[string]any{archiveVersionMetadataKey: "1.2"}), covered: true},
		"file of the version before":        {linked: file(map[string]any{archiveVersionMetadataKey: "1.0"})},
		"file of another content type":      {linked: file(map[string]any{archiveVersionMetadataKey: "1.3"})},
		"file of a version RCSB never had":  {linked: file(map[string]any{archiveVersionMetadataKey: "9.9"})},
		"file without a version":            {linked: file(map[string]any{})},
		"file without metadata":             {linked: file(nil)},
		"no RCSB coordinate file is linked": {linked: nil},
	} {
		t.Run(name, func(t *testing.T) {
			// when
			_, covered := linkedFileCoversCoordinateChanges(testCase.linked, uri, history, latest, groups)

			// then
			assert.Equal(t, testCase.covered, covered)
		})
	}
}
