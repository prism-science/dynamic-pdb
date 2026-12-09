package jobs

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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

func Test_should_annotate_the_entry_and_its_polymer_entities_in_place_when_the_revision_has_no_annotations(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	data := newRCSBDataServer(t)
	data.serveHaemoglobin(t, "4HHB")
	seeded := fixture.seedArchiveEntry(t, "4HHB", models.EntryMetadata{SpaceGroup: new("P 1 21 1")})
	entityBefore := fixture.entity(t, seeded.entityID)

	// when
	err := fixture.annotationsJob(t, data, ArchiveAnnotationsConfig{}).Run(context.Background())

	// then
	require.NoError(t, err)
	revision := fixture.revision(t, seeded.revisionID)
	assert.Equal(t, &models.EntryArchiveAnnotations{
		ReleaseDate:        new("1984-07-17"),
		Classification:     new("OXYGEN TRANSPORT"),
		MolecularWeightKDa: new(64.74),
		PolymerEntityTypes: new("Protein (only)"),
		OligomericState:    new("Hetero 4-mer"),
	}, revision.Metadata.ArchiveAnnotations)
	assert.Equal(t, new("P 1 21 1"), revision.Metadata.SpaceGroup)
	assert.Equal(t, seeded.updatedAt, revision.UpdatedAt)
	entity := fixture.entity(t, seeded.entityID)
	assert.Equal(t, []models.PolymerEntityPfamDomain{{Accession: "PF00042", Name: "Globin (Globin)"}}, entity.Metadata.PfamDomains)
	assert.Contains(t, entity.Metadata.TaxonomyLineageIDs, 9606)
	assert.Contains(t, entity.Metadata.TaxonomyLineageIDs, 40674)
	assert.Empty(t, entity.Metadata.HostOrganisms)
	assert.Empty(t, entity.Metadata.EnzymeClasses)
	assert.Equal(t, entityBefore.Metadata.Mutations, entity.Metadata.Mutations)
	assert.Equal(t, entityBefore.Metadata.Description, entity.Metadata.Description)
	assert.Equal(t, entityBefore.Metadata.SourceOrganisms, entity.Metadata.SourceOrganisms)
}

func Test_should_ask_rcsb_nothing_when_every_archive_revision_is_annotated(t *testing.T) {
	// given
	fixture := newRederiveFixture(t)
	data := newRCSBDataServer(t)
	data.serveHaemoglobin(t, "4HHB")
	fixture.seedArchiveEntry(t, "4HHB", models.EntryMetadata{})
	job := fixture.annotationsJob(t, data, ArchiveAnnotationsConfig{})
	require.NoError(t, job.Run(context.Background()))
	requestsOfFirstRun := data.requestCount()

	// when
	err := job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Equal(t, 3, requestsOfFirstRun)
	assert.Equal(t, requestsOfFirstRun, data.requestCount())
}

func Test_should_write_no_annotation_when_the_run_is_a_dry_run(t *testing.T) {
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
	assert.Nil(t, fixture.revision(t, seeded.revisionID).Metadata.ArchiveAnnotations)
	assert.Empty(t, fixture.entity(t, seeded.entityID).Metadata.PfamDomains)
}

func Test_should_give_empty_annotations_when_rcsb_has_no_such_entry(t *testing.T) {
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
	assert.Equal(t, &models.EntryArchiveAnnotations{}, fixture.revision(t, seeded.revisionID).Metadata.ArchiveAnnotations)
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
	assert.NotNil(t, fixture.revision(t, readable.revisionID).Metadata.ArchiveAnnotations)
	assert.Nil(t, fixture.revision(t, unreadable.revisionID).Metadata.ArchiveAnnotations)
	assert.Empty(t, fixture.entity(t, unreadable.entityID).Metadata.PfamDomains)

	// when: RCSB answers again
	data.mu.Lock()
	delete(data.broken, "polymer_entity/1ABC/1")
	data.mu.Unlock()
	err = job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.NotNil(t, fixture.revision(t, unreadable.revisionID).Metadata.ArchiveAnnotations)
	assert.NotEmpty(t, fixture.entity(t, unreadable.entityID).Metadata.PfamDomains)
}

func Test_should_write_nothing_when_the_revision_stops_being_active_while_rcsb_is_read(t *testing.T) {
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
	assert.Nil(t, fixture.revision(t, seeded.revisionID).Metadata.ArchiveAnnotations)
	assert.Empty(t, fixture.entity(t, seeded.entityID).Metadata.PfamDomains)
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
