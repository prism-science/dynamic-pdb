package jobs

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/rcsb"
)

// serveHaemoglobin serves the recorded 4HHB entry and its first polymer entity under pdbID, and a
// first assembly that is a hetero 4-mer.
func (s *rcsbDataServer) serveHaemoglobin(t *testing.T, pdbID string) {
	t.Helper()
	fixture := func(name string) string {
		contents, err := os.ReadFile(filepath.Join("..", "..", "..", "lib", "archive", "testdata", name))
		require.NoError(t, err)
		return string(contents)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.documents["entry/"+pdbID] = fixture("entry_4HHB.json")
	s.documents["polymer_entity/"+pdbID+"/1"] = fixture("polymer_entity_4HHB_1.json")
	s.documents["assembly/"+pdbID+"/1"] = `{"rcsb_struct_symmetry": [
		{"kind": "Global Symmetry", "oligomeric_state": "Hetero 4-mer", "symbol": "C2"}
	]}`
}

func (f *rederiveFixture) annotationsJob(t *testing.T, data *rcsbDataServer, cfg ArchiveAnnotationsConfig) *ArchiveAnnotationsJob {
	t.Helper()
	if cfg.PageSize == 0 {
		cfg.PageSize = 10
	}
	if cfg.DownloadConcurrency == 0 {
		cfg.DownloadConcurrency = 2
	}
	if cfg.RunFor == 0 {
		cfg.RunFor = time.Minute
	}
	client := rcsb.NewClient(rcsb.WithBaseURLs(data.url, data.url, data.url, data.url), rcsb.WithCacheEntries(0))
	job, err := NewArchiveAnnotationsJob(f.database, client, cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	job.sleep = func(context.Context, time.Duration) error { return nil }
	return job
}

func (f *rederiveFixture) activeRevision(t *testing.T, entryID string) models.EntryRevision {
	t.Helper()
	activeState := models.RevisionStateActive
	revision, err := f.database.Entries.Get(context.Background(), db.EntryRevisionFilters{EntryID: &entryID, State: &activeState})
	require.NoError(t, err)
	return *revision
}

func (f *rederiveFixture) entitiesOf(t *testing.T, revisionID uuid.UUID) []models.PolymerEntity {
	t.Helper()
	entities, err := f.database.PolymerEntities.List(context.Background(), db.PolymerEntityFilters{EntryRevisionID: &revisionID})
	require.NoError(t, err)
	return entities
}

func Test_should_give_the_entry_a_new_active_revision_with_the_annotations_when_the_revision_has_none(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	data := newRCSBDataServer(t)
	data.serveHaemoglobin(t, "4HHB")
	seeded := fixture.seedArchiveEntry(t, "4HHB", models.EntryMetadata{SpaceGroup: new("P 1 21 1")})
	entityBefore := fixture.entity(t, seeded.entityID)

	// when
	err := fixture.annotationsJob(t, data, ArchiveAnnotationsConfig{}).Run(context.Background())

	// then: a new revision carries the annotations
	require.NoError(t, err)
	assert.Equal(t, 2, fixture.revisionCount(t, seeded.entryID))
	revision := fixture.activeRevision(t, seeded.entryID)
	assert.Equal(t, &seeded.revisionID, revision.ParentRevisionID)
	assert.Equal(t, &models.EntryArchiveAnnotations{
		ReleaseDate:        new("1984-07-17"),
		Classification:     new("OXYGEN TRANSPORT"),
		MolecularWeightKDa: new(64.74),
		PolymerEntityTypes: new("Protein (only)"),
		OligomericState:    new("Hetero 4-mer"),
	}, revision.Metadata.ArchiveAnnotations)
	assert.Equal(t, new("P 1 21 1"), revision.Metadata.SpaceGroup)
	assert.Equal(t, new("archive annotations from RCSB: release_date, classification, molecular_weight_kda, "+
		"polymer_entity_types, oligomeric_state added; 1 of 1 polymer entities annotated"), revision.ChangeSummary)
	assert.Equal(t, dataSyncUserID, revision.CreatedBy)
	assert.True(t, revision.UpdatedAt.After(seeded.updatedAt))
	entities := fixture.entitiesOf(t, revision.ID)
	require.Len(t, entities, 1)
	entity := entities[0]
	assert.NotEqual(t, seeded.entityID, entity.ID)
	assert.Equal(t, []models.PolymerEntityPfamDomain{{Accession: "PF00042", Name: "Globin (Globin)"}}, entity.Metadata.PfamDomains)
	assert.Contains(t, entity.Metadata.TaxonomyLineageIDs, 9606)
	assert.Contains(t, entity.Metadata.TaxonomyLineageIDs, 40674)
	assert.Empty(t, entity.Metadata.HostOrganisms)
	assert.Empty(t, entity.Metadata.EnzymeClasses)
	assert.Equal(t, entityBefore.Metadata.Mutations, entity.Metadata.Mutations)
	assert.Equal(t, entityBefore.Metadata.Description, entity.Metadata.Description)
	assert.Equal(t, entityBefore.Metadata.SourceOrganisms, entity.Metadata.SourceOrganisms)

	// then: the revision before and its polymer entity are as they were
	before := fixture.revision(t, seeded.revisionID)
	assert.Nil(t, before.Metadata.ArchiveAnnotations)
	assert.Equal(t, entityBefore.Metadata, fixture.entity(t, seeded.entityID).Metadata)
}

func Test_should_ask_rcsb_nothing_when_every_archive_revision_is_annotated(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	data := newRCSBDataServer(t)
	data.serveHaemoglobin(t, "4HHB")
	seeded := fixture.seedArchiveEntry(t, "4HHB", models.EntryMetadata{})
	job := fixture.annotationsJob(t, data, ArchiveAnnotationsConfig{})
	require.NoError(t, job.Run(context.Background()))
	requestsOfFirstRun := data.requestCount()

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, 3, requestsOfFirstRun)
	assert.Equal(t, requestsOfFirstRun, data.requestCount())
	assert.Equal(t, 2, fixture.revisionCount(t, seeded.entryID))
}

func Test_should_write_no_revision_when_the_run_is_a_dry_run(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	data := newRCSBDataServer(t)
	data.serveHaemoglobin(t, "4HHB")
	seeded := fixture.seedArchiveEntry(t, "4HHB", models.EntryMetadata{})

	// when
	err := fixture.annotationsJob(t, data, ArchiveAnnotationsConfig{DryRun: true}).Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, 3, data.requestCount())
	assert.Equal(t, 1, fixture.revisionCount(t, seeded.entryID))
	assert.Nil(t, fixture.revision(t, seeded.revisionID).Metadata.ArchiveAnnotations)
	assert.Empty(t, fixture.entity(t, seeded.entityID).Metadata.PfamDomains)
}

func Test_should_give_a_revision_with_empty_annotations_when_rcsb_has_no_such_entry(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	data := newRCSBDataServer(t)
	seeded := fixture.seedArchiveEntry(t, "9ZZZ", models.EntryMetadata{})
	job := fixture.annotationsJob(t, data, ArchiveAnnotationsConfig{})

	// when
	err := job.Run(context.Background())
	requestsOfFirstRun := data.requestCount()
	secondErr := job.Run(context.Background())

	// then: read and found nothing, so not asked for again.
	require.NoError(t, err)
	require.NoError(t, secondErr)
	assert.Equal(t, 2, fixture.revisionCount(t, seeded.entryID))
	revision := fixture.activeRevision(t, seeded.entryID)
	assert.Equal(t, &models.EntryArchiveAnnotations{}, revision.Metadata.ArchiveAnnotations)
	assert.Equal(t, new("archive annotations from RCSB: RCSB has no such entry, none added"), revision.ChangeSummary)
	entities := fixture.entitiesOf(t, revision.ID)
	require.Len(t, entities, 1)
	assert.Equal(t, seeded.entityID, entities[0].ID)
	assert.Equal(t, 1, requestsOfFirstRun)
	assert.Equal(t, requestsOfFirstRun, data.requestCount())
}

func Test_should_leave_the_entry_a_candidate_and_go_on_when_rcsb_cannot_be_read_for_it(t *testing.T) {
	// given: the polymer entity of one entry fails, the other entry reads fine
	fixture := newRederiveFixture(t)
	data := newRCSBDataServer(t)
	data.serveHaemoglobin(t, "4HHB")
	data.serveHaemoglobin(t, "1ABC")
	data.broken["polymer_entity/1ABC/1"] = true
	readable := fixture.seedArchiveEntry(t, "4HHB", models.EntryMetadata{})
	unreadable := fixture.seedArchiveEntry(t, "1ABC", models.EntryMetadata{})
	job := fixture.annotationsJob(t, data, ArchiveAnnotationsConfig{})

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.NotNil(t, fixture.activeRevision(t, readable.entryID).Metadata.ArchiveAnnotations)
	assert.Equal(t, 1, fixture.revisionCount(t, unreadable.entryID))
	assert.Nil(t, fixture.revision(t, unreadable.revisionID).Metadata.ArchiveAnnotations)

	// when: RCSB answers again
	data.mu.Lock()
	delete(data.broken, "polymer_entity/1ABC/1")
	data.mu.Unlock()
	err = job.Run(context.Background())

	// then
	require.NoError(t, err)
	annotated := fixture.activeRevision(t, unreadable.entryID)
	assert.NotNil(t, annotated.Metadata.ArchiveAnnotations)
	entities := fixture.entitiesOf(t, annotated.ID)
	require.Len(t, entities, 1)
	assert.NotEmpty(t, entities[0].Metadata.PfamDomains)
}

func Test_should_write_no_revision_when_the_revision_stops_being_active_while_rcsb_is_read(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	data := newRCSBDataServer(t)
	data.serveHaemoglobin(t, "4HHB")
	seeded := fixture.seedArchiveEntry(t, "4HHB", models.EntryMetadata{})
	var archiveOnce sync.Once
	data.onRequest = func(string) {
		archiveOnce.Do(func() {
			_, err := fixture.raw.Exec(`update entry_revisions set state = 'archived' where id = $1`, seeded.revisionID)
			assert.NoError(t, err)
		})
	}

	// when
	err := fixture.annotationsJob(t, data, ArchiveAnnotationsConfig{}).Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, 1, fixture.revisionCount(t, seeded.entryID))
	assert.Nil(t, fixture.revision(t, seeded.revisionID).Metadata.ArchiveAnnotations)
	assert.Empty(t, fixture.entity(t, seeded.entityID).Metadata.PfamDomains)
}

func Test_should_write_no_revision_when_the_revision_is_changed_in_place_while_rcsb_is_read(t *testing.T) {
	// given: the archive re-derivation job fills the lists of the revision the job has read
	fixture := newRederiveFixture(t)
	data := newRCSBDataServer(t)
	data.serveHaemoglobin(t, "4HHB")
	seeded := fixture.seedArchiveEntry(t, "4HHB", models.EntryMetadata{})
	var changeOnce sync.Once
	data.onRequest = func(string) {
		changeOnce.Do(func() {
			assert.NoError(t, fixture.database.Entries.UpdateComposition(context.Background(), seeded.revisionID,
				models.EntryComposition{Ligands: &[]string{"SO4"}, Cofactors: &[]string{}}))
		})
	}
	job := fixture.annotationsJob(t, data, ArchiveAnnotationsConfig{})

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, 1, fixture.revisionCount(t, seeded.entryID))
	assert.Nil(t, fixture.revision(t, seeded.revisionID).Metadata.ArchiveAnnotations)

	// when: the next run reads the revision as it now is
	err = job.Run(context.Background())

	// then
	require.NoError(t, err)
	annotated := fixture.activeRevision(t, seeded.entryID)
	assert.NotNil(t, annotated.Metadata.ArchiveAnnotations)
	assert.Equal(t, &[]string{"SO4"}, annotated.Metadata.Ligands)
}

func Test_should_stop_annotating_at_the_cap_when_max_entries_per_run_is_set(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	data := newRCSBDataServer(t)
	for _, pdbID := range []string{"1AAA", "1BBB", "1CCC"} {
		data.serveHaemoglobin(t, pdbID)
		fixture.seedArchiveEntry(t, pdbID, models.EntryMetadata{})
	}

	// when
	err := fixture.annotationsJob(t, data, ArchiveAnnotationsConfig{MaxEntriesPerRun: 2, PageSize: 1}).Run(context.Background())

	// then
	require.NoError(t, err)
	var annotated int
	require.NoError(t, fixture.raw.Get(&annotated,
		`select count(*) from entry_revisions where metadata -> 'archive_annotations' is not null`))
	assert.Equal(t, 2, annotated)
}

func Test_should_reject_the_annotations_config_when_a_setting_is_out_of_range(t *testing.T) {
	valid := ArchiveAnnotationsConfig{PageSize: 10, DownloadConcurrency: 2, RunFor: time.Minute}
	cases := map[string]func(*ArchiveAnnotationsConfig){
		"negative cap":       func(cfg *ArchiveAnnotationsConfig) { cfg.MaxEntriesPerRun = -1 },
		"no page size":       func(cfg *ArchiveAnnotationsConfig) { cfg.PageSize = 0 },
		"no concurrency":     func(cfg *ArchiveAnnotationsConfig) { cfg.DownloadConcurrency = 0 },
		"no time to run for": func(cfg *ArchiveAnnotationsConfig) { cfg.RunFor = 0 },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			cfg := valid
			change(&cfg)

			// when
			err := cfg.validate()

			// then
			require.Error(t, err)
		})
	}
}
