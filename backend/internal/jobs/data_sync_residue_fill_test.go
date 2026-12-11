package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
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

// rcsbResource is a kind of RCSB data API resource the model sync reads.
type rcsbResource string

const (
	rcsbEntry    rcsbResource = "entry"
	rcsbEntity   rcsbResource = "polymer entity"
	rcsbInstance rcsbResource = "polymer entity instance"
)

// residueFillRCSB serves one entry with polymer entity 1 and its instance A, and counts the
// requests per resource, so a test can tell whether a run read per-residue values. A request
// for anything else fails the test.
type residueFillRCSB struct {
	t     *testing.T
	mu    sync.Mutex
	pdbID string
	// latestOrdinal numbers the entry's latest version, 1.<latestOrdinal-1>.
	latestOrdinal int
	// groups are the revision groups of the entry's versions.
	groups   []rcsb.EntryRevisionGroup
	features []rcsb.PolymerInstanceFeature
	// instanceStatus, when not 0, makes the instance endpoint answer with this HTTP status.
	instanceStatus int
	requests       map[rcsbResource]int
}

func (s *residueFillRCSB) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.URL.Path {
	case "/rest/v1/core/entry/" + s.pdbID:
		s.requests[rcsbEntry]++
		s.writeJSON(w, s.entry())
	case "/rest/v1/core/polymer_entity/" + s.pdbID + "/1":
		s.requests[rcsbEntity]++
		s.writeJSON(w, rcsb.PolymerEntityDetails{
			Polymer:     rcsb.PolymerData{Sequence: "ACD", Type: "polypeptide(L)"},
			Identifiers: rcsb.PolymerEntityContainerIdentifiers{EntityID: "1", AsymIDs: []string{"A"}},
		})
	case "/rest/v1/core/polymer_entity_instance/" + s.pdbID + "/A":
		s.requests[rcsbInstance]++
		if s.instanceStatus != 0 {
			http.Error(w, http.StatusText(s.instanceStatus), s.instanceStatus)
			return
		}
		s.writeJSON(w, rcsb.PolymerEntityInstanceDetails{
			Identifiers: rcsb.PolymerEntityInstanceContainerIdentifiers{AsymID: "A", AuthAsymID: "A"},
			SequenceScheme: []rcsb.PolymerSequenceScheme{
				{AsymID: "A", SequenceID: 1, MonomerID: "ALA", AuthSeqNum: new(1), PDBStrandID: "A"},
				{AsymID: "A", SequenceID: 2, MonomerID: "CYS", AuthSeqNum: new(2), PDBStrandID: "A"},
				{AsymID: "A", SequenceID: 3, MonomerID: "ASP", AuthSeqNum: new(3), PDBStrandID: "A"},
			},
			Features: s.features,
		})
	default:
		s.t.Errorf("the model sync asked the fake RCSB for %s, which it does not serve", r.URL.Path)
		http.NotFound(w, r)
	}
}

func (s *residueFillRCSB) entry() rcsb.EntryDetails {
	history := make([]rcsb.EntryRevisionHistory, 0, s.latestOrdinal)
	for ordinal := 1; ordinal <= s.latestOrdinal; ordinal++ {
		history = append(history, rcsb.EntryRevisionHistory{
			Ordinal: ordinal, MajorRevision: 1, MinorRevision: ordinal - 1, RevisionDate: "2026-08-12T00:00:00.000+00:00",
		})
	}
	return rcsb.EntryDetails{
		Experiments: []rcsb.EntryExperiment{{Method: "X-RAY DIFFRACTION"}},
		Identifiers: rcsb.EntryContainerIdentifiers{PolymerEntityIDs: []string{"1"}},
		AccessionInfo: rcsb.EntryAccessionInfo{
			StatusCode:    "REL",
			RevisionDate:  "2026-08-12T00:00:00.000+00:00",
			MajorRevision: new(1),
			MinorRevision: new(s.latestOrdinal - 1),
		},
		RevisionHistory: history,
		RevisionGroups:  s.groups,
	}
}

func (*residueFillRCSB) writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		panic(fmt.Sprintf("encode fake RCSB response: %v", err))
	}
}

// setFeatures replaces the instance's features while the server runs.
func (s *residueFillRCSB) setFeatures(features []rcsb.PolymerInstanceFeature) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.features = features
}

// setInstanceStatus makes the instance endpoint answer with status; 0 serves the instance again.
func (s *residueFillRCSB) setInstanceStatus(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.instanceStatus = status
}

func (s *residueFillRCSB) requestCount(resource rcsbResource) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests[resource]
}

// residueFillFixture runs the model sync on a schema of its own against residueFillRCSB.
type residueFillFixture struct {
	*syncRunFixture
	rcsb *residueFillRCSB
}

// seededDepositedModel is an archive entry with one Deposited model whose active revision links
// a coordinate file, a run and a metric.
type seededDepositedModel struct {
	entryID    string
	modelID    string
	revisionID uuid.UUID
	artifactID uuid.UUID
	runID      uuid.UUID
	metricID   uuid.UUID
}

// newResidueFillFixture serves pdbID's per-residue values to a sync with the fill on, or off when
// fillOn is false.
func newResidueFillFixture(t *testing.T, pdbID string, fillOn bool) *residueFillFixture {
	t.Helper()
	fake := &residueFillRCSB{
		t:             t,
		pdbID:         pdbID,
		latestOrdinal: 2,
		features:      rcsbResidueFeatures(),
		requests:      map[rcsbResource]int{},
	}
	config := DataSyncConfig{FillMissingResidueData: fillOn}
	return &residueFillFixture{syncRunFixture: newSyncRunFixtureServing(t, http.HandlerFunc(fake.serve), config), rcsb: fake}
}

// rcsbResidueFeatures are per-residue values for instance A: RSCC, OWAB and average occupancy
// for residue 1, RSCC and occupancy only for residue 2, and RSCC only for residue 3.
func rcsbResidueFeatures() []rcsb.PolymerInstanceFeature {
	return []rcsb.PolymerInstanceFeature{
		{Type: "RSCC", Positions: []rcsb.PolymerInstanceFeaturePosition{{
			BeginSequenceID: 1, BeginComponentID: "ALA", Values: []*float64{new(0.95), new(0.88), new(0.70)},
		}}},
		{Type: "OWAB", Positions: []rcsb.PolymerInstanceFeaturePosition{{
			BeginSequenceID: 1, BeginComponentID: "ALA", Values: []*float64{new(12.5), nil, nil},
		}}},
		{Type: "AVERAGE_OCCUPANCY", Positions: []rcsb.PolymerInstanceFeaturePosition{{
			BeginSequenceID: 1, BeginComponentID: "ALA", Values: []*float64{new(1.0), new(0.5), nil},
		}}},
		{Type: "HELIX_P", Positions: []rcsb.PolymerInstanceFeaturePosition{{
			BeginSequenceID: 1, Values: []*float64{new(1.0), new(1.0), new(1.0)},
		}}},
	}
}

// expectedFilledResidues is the residue data rcsbResidueFeatures gives a model that shows no
// rscc: wwPDB's per-residue RSCC is left out (#241), a value RCSB does not give stays null, and a
// residue left with no value (residue 3) is left out.
func expectedFilledResidues() []models.ResidueData {
	return []models.ResidueData{
		{
			LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "ALA", AuthAsymID: new("A"), AuthSeqID: new(1),
			BIso: new(12.5), Occupancy: new(1.0),
		},
		{
			LabelAsymID: "A", LabelSeqID: 2, LabelCompID: "CYS", AuthAsymID: new("A"), AuthSeqID: new(2),
			Occupancy: new(0.5),
		},
	}
}

// expectedResiduesWithRCSBRSCC is the residue data rcsbResidueFeatures gives a model that already
// shows rscc: every value RCSB gives, wwPDB's per-residue RSCC included.
func expectedResiduesWithRCSBRSCC() []models.ResidueData {
	return []models.ResidueData{
		{
			LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "ALA", AuthAsymID: new("A"), AuthSeqID: new(1),
			RSCC: new(0.95), BIso: new(12.5), Occupancy: new(1.0),
		},
		{
			LabelAsymID: "A", LabelSeqID: 2, LabelCompID: "CYS", AuthAsymID: new("A"), AuthSeqID: new(2),
			RSCC: new(0.88), Occupancy: new(0.5),
		},
		{
			LabelAsymID: "A", LabelSeqID: 3, LabelCompID: "ASP", AuthAsymID: new("A"), AuthSeqID: new(3),
			RSCC: new(0.70),
		},
	}
}

// rcsbRSCCOnly are per-residue values for instance A with RSCC alone, for residues 1 and 2.
func rcsbRSCCOnly() []rcsb.PolymerInstanceFeature {
	return []rcsb.PolymerInstanceFeature{{Type: "RSCC", Positions: []rcsb.PolymerInstanceFeaturePosition{{
		BeginSequenceID: 1, BeginComponentID: "ALA", Values: []*float64{new(0.95), new(0.88)},
	}}}}
}

// seedDepositedModel adds an active archive entry for pdbID with a Deposited model whose only
// revision is active, has metadata and sources, and links a coordinate file, a run and a metric.
// fileOptions change the coordinate file before it is stored.
func (f *residueFillFixture) seedDepositedModel(
	t *testing.T,
	metadata models.ModelMetadata,
	sources models.FieldSources,
	fileOptions ...func(*models.Artifact),
) seededDepositedModel {
	t.Helper()
	ctx := context.Background()
	entry := f.seedArchiveEntry(t, f.rcsb.pdbID, models.EntryMetadata{})
	modelID, err := f.database.Models.NextID(ctx, entry.entryID)
	require.NoError(t, err)
	metadata.ModelType = new(models.StructureModelTypeDeposited)
	metadata.ExternalRefs = map[models.ModelSource]string{models.ModelSourcePDB: f.rcsb.pdbID}
	createdAt := f.now.Add(-time.Hour)
	revision, err := f.database.Models.Create(ctx, entry.entryID, models.ModelRevision{
		ID:           uuid.New(),
		EntryID:      entry.entryID,
		ModelID:      modelID,
		State:        models.RevisionStateInReview,
		ModelState:   models.ModelStateActive,
		Title:        new("deposited model " + f.rcsb.pdbID),
		Metadata:     metadata,
		FieldSources: sources,
		CreatedBy:    f.userID,
		CreatedAt:    createdAt,
		UpdatedAt:    createdAt,
	})
	require.NoError(t, err)

	format := "cif"
	coordinateFile := models.Artifact{
		ID:        uuid.New(),
		Name:      strings.ToLower(f.rcsb.pdbID) + ".cif",
		Level:     models.ArtifactLevelL2,
		Format:    &format,
		Metadata:  map[string]any{"kind": "test"},
		CreatedBy: f.userID,
		CreatedAt: createdAt,
	}
	for _, option := range fileOptions {
		option(&coordinateFile)
	}
	artifact, err := f.database.Artifacts.Create(ctx, coordinateFile)
	require.NoError(t, err)
	require.NoError(t, f.database.Artifacts.AttachToModelRevision(ctx, revision.ID, artifact.ID))
	run, err := f.database.Runs.Create(ctx, models.Run{
		ID:        uuid.New(),
		Name:      "existing refinement",
		CreatedBy: f.userID,
		CreatedAt: createdAt,
		UpdatedAt: createdAt,
	})
	require.NoError(t, err)
	require.NoError(t, f.database.Runs.AttachToModelRevision(ctx, revision.ID, run.ID))
	metric, err := f.database.Metrics.Create(ctx, models.Metric{
		ID: uuid.New(), Key: models.MetricKeyMolProbityScore, Value: 1.42, CreatedAt: createdAt,
	})
	require.NoError(t, err)
	require.NoError(t, f.database.Metrics.AttachToModelRevision(ctx, revision.ID, metric.ID))
	_, err = f.database.Models.ActivateRevision(ctx, revision.ID)
	require.NoError(t, err)
	return seededDepositedModel{
		entryID:    entry.entryID,
		modelID:    modelID,
		revisionID: revision.ID,
		artifactID: artifact.ID,
		runID:      run.ID,
		metricID:   metric.ID,
	}
}

// scheduleModelJob makes the model's job due, with applied as the version it last applied; nil
// makes the next run its first.
func (f *residueFillFixture) scheduleModelJob(t *testing.T, model seededDepositedModel, applied *models.ArchiveVersion) {
	t.Helper()
	ctx := context.Background()
	job := models.DataSyncJob{EntryID: model.entryID, ModelID: &model.modelID, ScheduledAt: f.now.Add(-time.Minute)}
	require.NoError(t, f.database.DataSyncJobs.Schedule(ctx, job))
	if applied != nil {
		require.NoError(t, f.database.DataSyncJobs.RecordArchiveVersion(ctx, job, *applied))
	}
}

func (f *residueFillFixture) activeRevision(t *testing.T, model seededDepositedModel) models.ModelRevision {
	t.Helper()
	revision, err := f.database.Models.Get(context.Background(), db.ModelRevisionFilters{
		EntryID: &model.entryID,
		ModelID: &model.modelID,
		State:   new(models.RevisionStateActive),
	})
	require.NoError(t, err)
	return *revision
}

func (f *residueFillFixture) modelRevisionCount(t *testing.T, model seededDepositedModel) int {
	t.Helper()
	var count int
	require.NoError(t, f.raw.Get(&count, `select count(*) from model_revisions where model_id = $1`, model.modelID))
	return count
}

// modelJobRow is the data_sync_jobs row of the model's job.
func (f *residueFillFixture) modelJobRow(t *testing.T, model seededDepositedModel) syncJobRow {
	t.Helper()
	return f.jobRow(t, model.entryID, &model.modelID)
}

// linkedIDs returns the IDs table links to the model revision, as text.
func (f *residueFillFixture) linkedIDs(t *testing.T, table string, column string, revisionID uuid.UUID) []string {
	t.Helper()
	var ids []string
	require.NoError(t, f.raw.Select(&ids,
		fmt.Sprintf(`select %s::text from %s where model_revision_id = $1 order by 1`, column, table), revisionID))
	return ids
}

func archiveVersion(ordinal int, version string) *models.ArchiveVersion {
	return &models.ArchiveVersion{Ordinal: ordinal, Version: version}
}

func Test_should_fill_residue_data_in_revision_that_changes_nothing_else_when_first_run_finds_none(t *testing.T) {
	// given: an archive model stored before sources were recorded, with no residue data; its
	// job has not run yet, so the run only records RCSB's version 1.1 (decision D2)
	fixture := newResidueFillFixture(t, "1RES", true)
	model := fixture.seedDepositedModel(t, models.ModelMetadata{
		AtomCount: new(10), Authors: []string{"Imported, A."},
	}, nil)
	fixture.scheduleModelJob(t, model, nil)

	// when
	fixture.runDueJobs(t)

	// then
	filled := fixture.activeRevision(t, model)
	assert.NotEqual(t, model.revisionID, filled.ID)
	assert.Equal(t, expectedFilledResidues(), filled.Metadata.ResidueData)
	assert.Equal(t, new(10), filled.Metadata.AtomCount, "the run applies no other archive value")
	assert.Equal(t, []string{"Imported, A."}, filled.Metadata.Authors)
	assert.Equal(t, new(models.StructureModelTypeDeposited), filled.Metadata.ModelType)
	assert.Equal(t, "deposited model 1RES", *filled.Title)
	assert.Nil(t, filled.FieldSources, "NULL sources stay NULL (decision D1)")
	assert.Equal(t, &model.revisionID, filled.ParentRevisionID)
	assert.Equal(t, dataSyncUserID, filled.CreatedBy)
	assert.Equal(t, "RCSB version 1.1 (2026-08-12): per-residue values added", *filled.ChangeSummary)
	assert.Equal(t, []string{model.artifactID.String()},
		fixture.linkedIDs(t, "model_revision_artifacts", "artifact_id", filled.ID))
	assert.Equal(t, []string{model.runID.String()}, fixture.linkedIDs(t, "model_revision_runs", "run_id", filled.ID))
	assert.Equal(t, []string{model.metricID.String()},
		fixture.linkedIDs(t, "model_revision_metrics", "metric_id", filled.ID))
	assert.Equal(t, 2, fixture.modelRevisionCount(t, model))
	var indexed int
	require.NoError(t, fixture.raw.Get(&indexed,
		`select count(*) from entry_search_index where model_id = $1`, filled.ID.String()))
	assert.Equal(t, 1, indexed)
	row := fixture.modelJobRow(t, model)
	assert.Equal(t, "1.1", row.ArchiveVersion.String, "the first run still records the baseline")
	assert.False(t, row.StopReason.Valid)
	assert.False(t, row.ScheduledAt.Before(fixture.now.Add(dataSyncMinimumInterval)), "next run %s", row.ScheduledAt)
}

func Test_should_mark_only_residue_data_as_read_from_rcsb_when_revision_has_field_sources(t *testing.T) {
	// given
	fixture := newResidueFillFixture(t, "2RES", true)
	importedAt := fixture.now.Add(-48 * time.Hour)
	detailsSource := models.FieldSource{
		Source: models.FieldSourceRCSB, Accession: new("2RES"), Release: new("1.0"), RetrievedAt: &importedAt,
	}
	model := fixture.seedDepositedModel(t, models.ModelMetadata{
		Authors: []string{"Depositor, D."}, Details: new("imported details"),
	}, models.FieldSources{
		models.ModelFieldAuthors: {Source: models.FieldSourceDepositor},
		models.ModelFieldDetails: detailsSource,
	})
	fixture.scheduleModelJob(t, model, nil)

	// when
	fixture.runDueJobs(t)

	// then
	filled := fixture.activeRevision(t, model)
	assert.Equal(t, expectedFilledResidues(), filled.Metadata.ResidueData)
	assert.Equal(t, models.FieldSources{
		models.ModelFieldAuthors: {Source: models.FieldSourceDepositor},
		models.ModelFieldDetails: detailsSource,
		models.ModelFieldResidueData: {
			Source: models.FieldSourceRCSB, Accession: new("2RES"), Release: new("1.1"), RetrievedAt: &fixture.now,
		},
	}, filled.FieldSources)
}

func Test_should_fill_residue_data_when_later_run_finds_no_newer_version(t *testing.T) {
	// given: the job already applied RCSB's latest version, 1.1
	fixture := newResidueFillFixture(t, "3RES", true)
	model := fixture.seedDepositedModel(t, models.ModelMetadata{}, nil)
	fixture.scheduleModelJob(t, model, archiveVersion(2, "1.1"))

	// when
	fixture.runDueJobs(t)

	// then
	assert.Equal(t, expectedFilledResidues(), fixture.activeRevision(t, model).Metadata.ResidueData)
	assert.Equal(t, 2, fixture.modelRevisionCount(t, model))
	assert.Equal(t, "1.1", fixture.modelJobRow(t, model).ArchiveVersion.String)
}

func Test_should_record_version_without_new_revision_when_rcsb_has_no_residue_values(t *testing.T) {
	// given: RCSB's instance has no RSCC, OWAB or average occupancy, as for an entry whose
	// validation report gives no per-residue values
	fixture := newResidueFillFixture(t, "4RES", true)
	fixture.rcsb.setFeatures([]rcsb.PolymerInstanceFeature{{Type: "HELIX_P", Positions: []rcsb.PolymerInstanceFeaturePosition{{
		BeginSequenceID: 1, Values: []*float64{new(1.0)},
	}}}})
	model := fixture.seedDepositedModel(t, models.ModelMetadata{}, nil)
	fixture.scheduleModelJob(t, model, nil)

	// when
	fixture.runDueJobs(t)

	// then
	assert.Equal(t, model.revisionID, fixture.activeRevision(t, model).ID)
	assert.Equal(t, 1, fixture.modelRevisionCount(t, model))
	assert.Equal(t, 1, fixture.rcsb.requestCount(rcsbInstance))
	assert.Equal(t, "1.1", fixture.modelJobRow(t, model).ArchiveVersion.String)
}

func Test_should_not_read_residue_values_when_model_has_residue_data(t *testing.T) {
	// given
	fixture := newResidueFillFixture(t, "5RES", true)
	stored := []models.ResidueData{{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "ALA", RSCC: new(0.5)}}
	model := fixture.seedDepositedModel(t, models.ModelMetadata{ResidueData: stored}, nil)
	fixture.scheduleModelJob(t, model, nil)

	// when
	fixture.runDueJobs(t)

	// then
	active := fixture.activeRevision(t, model)
	assert.Equal(t, model.revisionID, active.ID)
	assert.Equal(t, stored, active.Metadata.ResidueData)
	assert.Zero(t, fixture.rcsb.requestCount(rcsbEntity))
	assert.Zero(t, fixture.rcsb.requestCount(rcsbInstance))
	assert.Equal(t, "1.1", fixture.modelJobRow(t, model).ArchiveVersion.String)
}

func Test_should_keep_residue_data_depositor_supplied_when_it_is_empty(t *testing.T) {
	// given
	fixture := newResidueFillFixture(t, "6RES", true)
	model := fixture.seedDepositedModel(t, models.ModelMetadata{}, models.FieldSources{
		models.ModelFieldResidueData: {Source: models.FieldSourceDepositor},
	})
	fixture.scheduleModelJob(t, model, nil)

	// when
	fixture.runDueJobs(t)

	// then
	assert.Equal(t, model.revisionID, fixture.activeRevision(t, model).ID)
	assert.Zero(t, fixture.rcsb.requestCount(rcsbInstance))
	assert.Equal(t, "1.1", fixture.modelJobRow(t, model).ArchiveVersion.String)
}

func Test_should_read_residue_values_once_when_run_applies_newer_version(t *testing.T) {
	// given: the job applied version 1.0, and RCSB now serves 1.1
	fixture := newResidueFillFixture(t, "7RES", true)
	model := fixture.seedDepositedModel(t, models.ModelMetadata{}, nil)
	fixture.scheduleModelJob(t, model, archiveVersion(1, "1.0"))

	// when
	fixture.runDueJobs(t)

	// then: the version's own revision carries the residue data
	applied := fixture.activeRevision(t, model)
	assert.Equal(t, expectedFilledResidues(), applied.Metadata.ResidueData)
	assert.Equal(t, "RCSB version 1.1 (2026-08-12)", *applied.ChangeSummary)
	assert.Equal(t, 2, fixture.modelRevisionCount(t, model))
	assert.Equal(t, 1, fixture.rcsb.requestCount(rcsbInstance))
	assert.Equal(t, "1.1", fixture.modelJobRow(t, model).ArchiveVersion.String)
}

func Test_should_record_version_and_leave_fill_to_next_run_when_residue_values_cannot_be_read(t *testing.T) {
	// given: RCSB lists instance A but does not serve it
	fixture := newResidueFillFixture(t, "8RES", true)
	fixture.rcsb.setInstanceStatus(http.StatusNotFound)
	model := fixture.seedDepositedModel(t, models.ModelMetadata{}, nil)
	fixture.scheduleModelJob(t, model, nil)

	// when
	fixture.runDueJobs(t)

	// then: the first run still records the baseline, and the next run at the normal cadence
	// tries the fill again
	assert.Equal(t, model.revisionID, fixture.activeRevision(t, model).ID)
	assert.Equal(t, 1, fixture.rcsb.requestCount(rcsbInstance))
	row := fixture.modelJobRow(t, model)
	assert.Equal(t, "1.1", row.ArchiveVersion.String)
	assert.False(t, row.StopReason.Valid)
	assert.False(t, row.ScheduledAt.Before(fixture.now.Add(dataSyncMinimumInterval)), "next run %s", row.ScheduledAt)
}

func Test_should_only_record_version_when_residue_data_fill_is_off(t *testing.T) {
	// given
	fixture := newResidueFillFixture(t, "9RES", false)
	model := fixture.seedDepositedModel(t, models.ModelMetadata{}, nil)
	fixture.scheduleModelJob(t, model, nil)

	// when
	fixture.runDueJobs(t)

	// then
	assert.Equal(t, model.revisionID, fixture.activeRevision(t, model).ID)
	assert.Equal(t, 1, fixture.modelRevisionCount(t, model))
	assert.Zero(t, fixture.rcsb.requestCount(rcsbEntity))
	assert.Zero(t, fixture.rcsb.requestCount(rcsbInstance))
	assert.Equal(t, "1.1", fixture.modelJobRow(t, model).ArchiveVersion.String)
}

func Test_should_leave_rcsb_rscc_out_when_fill_adds_residue_data(t *testing.T) {
	// given: RCSB serves wwPDB's per-residue RSCC for residues 1 to 3, and B and occupancy for
	// residues 1 and 2 only
	fixture := newResidueFillFixture(t, "1RSC", true)
	model := fixture.seedDepositedModel(t, models.ModelMetadata{}, nil)
	fixture.scheduleModelJob(t, model, nil)

	// when
	fixture.runDueJobs(t)

	// then: rscc is computed with mmtbx (#241), so the fill adds only B and occupancy, and
	// residue 3, left with no value, is left out
	filled := fixture.activeRevision(t, model)
	assert.NotEqual(t, model.revisionID, filled.ID)
	for _, residue := range filled.Metadata.ResidueData {
		assert.Nil(t, residue.RSCC, "residue %d", residue.LabelSeqID)
	}
	assert.Equal(t, expectedFilledResidues(), filled.Metadata.ResidueData)
}

func Test_should_record_version_without_new_revision_when_rcsb_serves_only_rscc(t *testing.T) {
	// given
	fixture := newResidueFillFixture(t, "2RSC", true)
	fixture.rcsb.setFeatures(rcsbRSCCOnly())
	model := fixture.seedDepositedModel(t, models.ModelMetadata{}, nil)
	fixture.scheduleModelJob(t, model, nil)

	// when
	fixture.runDueJobs(t)

	// then
	assert.Equal(t, model.revisionID, fixture.activeRevision(t, model).ID)
	assert.Equal(t, 1, fixture.modelRevisionCount(t, model))
	assert.Equal(t, 1, fixture.rcsb.requestCount(rcsbInstance))
	assert.Equal(t, "1.1", fixture.modelJobRow(t, model).ArchiveVersion.String)
}

func Test_should_take_rcsb_rscc_of_newer_version_when_model_shows_rscc(t *testing.T) {
	// given: the model shows RCSB's rscc from version 1.0, and RCSB now serves 1.1
	fixture := newResidueFillFixture(t, "3RSC", true)
	stored := []models.ResidueData{{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "ALA", RSCC: new(0.5)}}
	model := fixture.seedDepositedModel(t, models.ModelMetadata{ResidueData: stored}, nil)
	fixture.scheduleModelJob(t, model, archiveVersion(1, "1.0"))

	// when
	fixture.runDueJobs(t)

	// then: rscc a model already shows stays until a computed value replaces it, at RCSB's
	// value for the version applied
	applied := fixture.activeRevision(t, model)
	assert.Equal(t, expectedResiduesWithRCSBRSCC(), applied.Metadata.ResidueData)
	assert.Equal(t, "RCSB version 1.1 (2026-08-12)", *applied.ChangeSummary)
	assert.Equal(t, "1.1", fixture.modelJobRow(t, model).ArchiveVersion.String)
}

func Test_should_leave_rcsb_rscc_out_when_newer_version_applies_to_model_without_rscc(t *testing.T) {
	// given: the model's residue data has B but no rscc, and RCSB now serves 1.1
	fixture := newResidueFillFixture(t, "4RSC", true)
	stored := []models.ResidueData{{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "ALA", BIso: new(10.0)}}
	model := fixture.seedDepositedModel(t, models.ModelMetadata{ResidueData: stored}, nil)
	fixture.scheduleModelJob(t, model, archiveVersion(1, "1.0"))

	// when
	fixture.runDueJobs(t)

	// then
	applied := fixture.activeRevision(t, model)
	assert.Equal(t, expectedFilledResidues(), applied.Metadata.ResidueData)
	assert.Equal(t, "RCSB version 1.1 (2026-08-12)", *applied.ChangeSummary)
	assert.Equal(t, "1.1", fixture.modelJobRow(t, model).ArchiveVersion.String)
}

func Test_should_add_no_revision_when_newer_version_brings_only_rscc_to_model_without_residue_data(t *testing.T) {
	// given: RCSB now serves 1.1, whose only per-residue values are RSCC
	fixture := newResidueFillFixture(t, "5RSC", true)
	fixture.rcsb.setFeatures(rcsbRSCCOnly())
	model := fixture.seedDepositedModel(t, models.ModelMetadata{}, nil)
	fixture.scheduleModelJob(t, model, archiveVersion(1, "1.0"))

	// when
	fixture.runDueJobs(t)

	// then: nothing else changed, so the version is recorded without a revision
	assert.Equal(t, model.revisionID, fixture.activeRevision(t, model).ID)
	assert.Equal(t, 1, fixture.modelRevisionCount(t, model))
	assert.Equal(t, "1.1", fixture.modelJobRow(t, model).ArchiveVersion.String)
}
