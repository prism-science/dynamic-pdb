package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/types"
	"dynamic-pdb/lib/cif"
)

// revisionFixture is a schema of its own with every migration applied, the application
// repositories on it, and helpers that make entries, models and coordinate index sets the way the
// app stores them.
type revisionFixture struct {
	database *db.DB
	raw      *sqlx.DB
	userID   uuid.UUID
	runID    uuid.UUID
	// clock orders the records a test makes: each one is a second after the previous, and all
	// come before the test runs a job, which looks only at revisions made before it starts.
	clock time.Time
	// models numbers the models a test makes, so their IDs never collide.
	models int
}

func newRevisionFixture(t *testing.T) *revisionFixture {
	t.Helper()
	schemaName := "revision_test_" + strings.ReplaceAll(uuid.NewString(), "-", "_")
	const dsn = "host=localhost port=35432 dbname=dynamic_pdb_local user=postgres password=password sslmode=disable"
	admin, err := sqlx.Connect("postgres", dsn)
	require.NoError(t, err)
	_, err = admin.Exec(fmt.Sprintf(`create schema "%s"`, schemaName))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, dropErr := admin.Exec(fmt.Sprintf(`drop schema "%s" cascade`, schemaName))
		assert.NoError(t, dropErr)
		assert.NoError(t, admin.Close())
	})
	raw, err := sqlx.Connect("postgres", dsn+" search_path="+schemaName)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, raw.Close()) })
	for _, path := range migrationPaths(t) {
		migrationSQL, err := os.ReadFile(path)
		require.NoError(t, err)
		_, err = raw.Exec(string(migrationSQL))
		require.NoError(t, err, "apply %s", filepath.Base(path))
	}
	database, err := db.NewDB(db.Config{
		Host:               "localhost",
		Port:               35432,
		Name:               "dynamic_pdb_local",
		Username:           "postgres",
		Password:           "password",
		ConnectionParams:   "sslmode=disable search_path=" + schemaName,
		MaxOpenConnections: 4,
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, database.Close()) })

	clock := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	user, err := database.Users.Create(context.Background(), models.User{
		ID:          uuid.New(),
		ExternalRef: types.ExternalRef{Source: "test", Value: uuid.NewString()},
		Email:       "revision-" + uuid.NewString() + "@example.com",
		DisplayName: "Revision Test User",
		CreatedAt:   clock,
		UpdatedAt:   clock,
	})
	require.NoError(t, err)
	runID := uuid.New()
	_, err = raw.Exec(`insert into runs (id, name, created_by) values ($1, 'qfit', $2)`, runID, user.ID)
	require.NoError(t, err)
	return &revisionFixture{database: database, raw: raw, userID: user.ID, runID: runID, clock: clock}
}

func (f *revisionFixture) tick() time.Time {
	f.clock = f.clock.Add(time.Second)
	return f.clock
}

func (f *revisionFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	_, err := f.raw.Exec(query, args...)
	require.NoError(t, err)
}

// entry makes an active entry with an active revision.
func (f *revisionFixture) entry(t *testing.T) string {
	t.Helper()
	entryID := "dpdb_" + uuid.NewString()[:8]
	createdAt := f.tick()
	f.exec(t, `insert into entries (id, created_by, created_at, state) values ($1, $2, $3, 'active')`,
		entryID, f.userID, createdAt)
	f.exec(t, `insert into entry_revisions (id, entry_id, revision_number, state, entry_state, title, metadata,
	                                         created_by, created_at, updated_at, published_at)
	           values ($1, $2, 1, 'active', 'active', 'revision test entry', '{}', $3, $4, $4, $4)`,
		uuid.New(), entryID, f.userID, createdAt)
	return entryID
}

func (f *revisionFixture) artifact(t *testing.T, artifactType models.ArtifactType) uuid.UUID {
	t.Helper()
	artifactID := uuid.New()
	f.exec(t, `insert into artifacts (id, name, level, type, created_by, created_at) values ($1, $2, 'L2', $3, $4, $5)`,
		artifactID, "file-"+artifactID.String(), string(artifactType), f.userID, f.tick())
	return artifactID
}

// fixtureModel is an active model with its active revision, its coordinate file (the primary
// artifact), and the file, run and metric linked to the revision.
type fixtureModel struct {
	id         string
	entryID    string
	revisionID uuid.UUID
	file       uuid.UUID
	linkedFile uuid.UUID
	metricID   uuid.UUID
}

// model makes an active model of entry whose active revision has metadata, a depositor's field
// source, and links to a file, the fixture's run and a metric. As in the app, the links are made
// before the revision is published.
func (f *revisionFixture) model(t *testing.T, entryID string, metadata map[string]any) fixtureModel {
	t.Helper()
	return f.modelWithFile(t, entryID, metadata, f.artifact(t, models.ArtifactTypeModel))
}

// modelWithFile makes the model as model does, with file as its coordinate file and otherFiles
// linked as well: files the test made itself, since a published revision's links, and a linked
// file's URI, checksum and size, cannot change.
func (f *revisionFixture) modelWithFile(
	t *testing.T,
	entryID string,
	metadata map[string]any,
	file uuid.UUID,
	otherFiles ...uuid.UUID,
) fixtureModel {
	t.Helper()
	f.models++
	model := fixtureModel{
		id:         fmt.Sprintf("%s_m_%03d", entryID, f.models),
		entryID:    entryID,
		revisionID: uuid.New(),
		file:       file,
		linkedFile: f.artifact(t, models.ArtifactTypeOther),
		metricID:   uuid.New(),
	}
	createdAt := f.tick()
	f.exec(t, `insert into models (id, entry_id, created_by, created_at, state) values ($1, $2, $3, $4, 'active')`,
		model.id, entryID, f.userID, createdAt)
	f.exec(t, `insert into model_revisions (id, model_id, primary_artifact_id, revision_number, state, model_state,
	                                         title, metadata, field_sources, created_by, created_at, updated_at, published_at)
	           values ($1, $2, $3, 1, 'pending', 'active', 'revision test model', $4,
	                   '{"/metadata/authors": {"source": "depositor"}}', $5, $6, $6, $6)`,
		model.revisionID, model.id, model.file, jsonText(t, metadata), f.userID, createdAt)
	f.exec(t, `insert into model_revision_artifacts (model_revision_id, artifact_id) values ($1, $2), ($1, $3)`,
		model.revisionID, model.file, model.linkedFile)
	for _, other := range otherFiles {
		f.exec(t, `insert into model_revision_artifacts (model_revision_id, artifact_id) values ($1, $2)`, model.revisionID, other)
	}
	f.exec(t, `insert into model_revision_runs (model_revision_id, run_id) values ($1, $2)`, model.revisionID, f.runID)
	f.exec(t, `insert into metrics (id, key, value) values ($1, 'r_free', 0.21)`, model.metricID)
	f.exec(t, `insert into model_revision_metrics (model_revision_id, metric_id) values ($1, $2)`,
		model.revisionID, model.metricID)
	f.exec(t, `update model_revisions set state = 'active' where id = $1`, model.revisionID)
	return model
}

// typedModel makes an active model of modelType in a new entry, whose stored altloc_fraction is
// stored (none when nil).
func (f *revisionFixture) typedModel(t *testing.T, modelType models.StructureModelType, stored *float64) fixtureModel {
	t.Helper()
	metadata := map[string]any{"model_type": string(modelType), "authors": []string{"A. Author"}, "ligands": []string{}, "cofactors": []string{}}
	if stored != nil {
		metadata["altloc_fraction"] = *stored
	}
	return f.model(t, f.entry(t), metadata)
}

// indexed gives the model's active revision a search row, as the app keeps one per active
// revision.
func (f *revisionFixture) indexed(t *testing.T, model fixtureModel) {
	t.Helper()
	f.exec(t, `insert into entry_search_index (entry_id, model_type, model_id, updated_at, search_text, search_tsv)
	           values ($1, 'model_revision', $2, now(), 'old', to_tsvector('simple', 'old'))`,
		model.entryID, model.revisionID.String())
}

// inReview adds a revision of the model that waits for review.
func (f *revisionFixture) inReview(t *testing.T, model fixtureModel) {
	t.Helper()
	f.exec(t, `insert into model_revisions (id, model_id, parent_revision_id, primary_artifact_id, state, model_state,
	                                         title, metadata, created_by, created_at, updated_at)
	           values ($1, $2, $3, $4, 'in_review', 'active', 'edit', '{"model_type": "Multiconformer"}', $5, $6, $6)`,
		uuid.New(), model.id, model.revisionID, model.file, f.userID, f.tick())
}

// counted gives a model file a set read with conformer counts of the current count version.
func (f *revisionFixture) counted(t *testing.T, file uuid.UUID, residues int, multiConformerResidues int) {
	t.Helper()
	var key any = "label"
	if residues == 0 {
		key = nil
	}
	f.exec(t, `insert into coordinate_index_sets (artifact_id, status, reader_version, read_at, residues_version,
	               conformers, residue_key, residues, multi_conformer_residues, read_as_ensemble_type)
	           values ($1, 'done', '1.1.0', now(), $2, 'counted', $3, $4, $5, false)`,
		file, cif.ResidueCountVersion, key, residues, multiConformerResidues)
}

func jsonText(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return string(data)
}

func (f *revisionFixture) active(t *testing.T, model fixtureModel) models.ModelRevision {
	t.Helper()
	revision, err := f.database.Models.Get(context.Background(), db.ModelRevisionFilters{
		EntryID: &model.entryID,
		ModelID: &model.id,
		State:   new(models.RevisionStateActive),
	})
	require.NoError(t, err)
	return *revision
}

func (f *revisionFixture) revisionCount(t *testing.T, model fixtureModel) int {
	t.Helper()
	var count int
	require.NoError(t, f.raw.Get(&count, `select count(*) from model_revisions where model_id = $1`, model.id))
	return count
}

func (f *revisionFixture) revisionState(t *testing.T, revisionID uuid.UUID) string {
	t.Helper()
	var state string
	require.NoError(t, f.raw.Get(&state, `select state from model_revisions where id = $1`, revisionID))
	return state
}

func (f *revisionFixture) links(t *testing.T, table string, column string, revisionID uuid.UUID) []string {
	t.Helper()
	var ids []string
	require.NoError(t, f.raw.Select(&ids,
		fmt.Sprintf(`select %s::text from %s where model_revision_id = $1 order by 1`, column, table), revisionID))
	return ids
}

func (f *revisionFixture) searchRows(t *testing.T, entryID string) []string {
	t.Helper()
	var rows []string
	require.NoError(t, f.raw.Select(&rows,
		`select model_id from entry_search_index where entry_id = $1 and model_type = 'model_revision'`, entryID))
	return rows
}

func ptr(value float64) *float64 {
	return &value
}
