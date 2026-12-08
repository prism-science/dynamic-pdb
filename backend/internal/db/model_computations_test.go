package db_test

import (
	"context"
	"fmt"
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
)

// computationsTestDB is a schema of its own, so the queue sees only the models a test made.
type computationsTestDB struct {
	database *db.DB
	sql      *sqlx.DB
	userID   uuid.UUID
	entries  int
}

func newComputationsTestDB(t *testing.T) *computationsTestDB {
	t.Helper()

	adminDB, schemaName, err := setupDBTestSchema()
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, dropDBTestSchema(adminDB, schemaName))
		assert.NoError(t, adminDB.Close())
	})
	database, err := db.NewDB(db.Config{
		Host:               "localhost",
		Port:               35432,
		Name:               "dynamic_pdb_local",
		Username:           "postgres",
		Password:           "password",
		ConnectionParams:   "sslmode=disable search_path=" + schemaName,
		MaxOpenConnections: 2,
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, database.Close()) })
	rawSQL, err := sqlx.Connect("postgres", dbTestDSN("sslmode=disable search_path="+schemaName))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, rawSQL.Close()) })

	now := time.Now().UTC()
	user, err := database.Users.Create(context.Background(), models.User{
		ID:          uuid.New(),
		ExternalRef: types.ExternalRef{Source: "test", Value: uuid.NewString()},
		Email:       "user-" + uuid.NewString() + "@example.com",
		DisplayName: "Model Computations Test User",
		CreatedAt:   now,
		UpdatedAt:   now,
	})
	require.NoError(t, err)
	return &computationsTestDB{database: database, sql: rawSQL, userID: user.ID}
}

func (f *computationsTestDB) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	_, err := f.sql.Exec(query, args...)
	require.NoError(t, err)
}

// computationModel is a model made by the fixture: its active revision, coordinate file and
// structure-factor file (uuid.Nil when it links none).
type computationModel struct {
	id         string
	entryID    string
	pdbID      string
	revisionID uuid.UUID
	file       uuid.UUID
	data       uuid.UUID
}

type modelSpec struct {
	method string
	// deposited links the entry's own structure-factor file on files.rcsb.org.
	deposited bool
	// otherDataURI links a structure-factor file from elsewhere; with deposited false and no
	// otherDataURI, the revision links none.
	otherDataURI string
	deleted      bool
}

func xrayModel() modelSpec {
	return modelSpec{method: string(models.StructureMethodXRayCrystallography), deposited: true}
}

func (f *computationsTestDB) artifact(t *testing.T, artifactType models.ArtifactType, uri string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	f.exec(t, `insert into artifacts (id, name, level, type, uri, created_by) values ($1, $2, 'L1', $3, $4, $5)`,
		id, "file-"+id.String(), string(artifactType), uri, f.userID)
	return id
}

// model makes an active entry with one model whose active revision is described by spec.
func (f *computationsTestDB) model(t *testing.T, spec modelSpec) computationModel {
	t.Helper()
	f.entries++
	pdbID := fmt.Sprintf("%dX%02d", 1+f.entries%9, f.entries%100)
	model := computationModel{
		id:      fmt.Sprintf("dpdb_c%07d_m_001", f.entries),
		entryID: fmt.Sprintf("dpdb_c%07d", f.entries),
		pdbID:   pdbID,
	}
	metadata := fmt.Sprintf(`{"method": %q, "external_refs": {"pdb": %q}}`, spec.method, pdbID)
	f.exec(t, `insert into entries (id, created_by, state) values ($1, $2, 'active')`, model.entryID, f.userID)
	f.exec(t, `insert into entry_revisions (id, entry_id, revision_number, state, entry_state, title, metadata,
	                                         created_by, published_at)
	           values ($1, $2, 1, 'active', 'active', 'entry', $3, $4, now())`,
		uuid.New(), model.entryID, metadata, f.userID)
	state := "active"
	if spec.deleted {
		state = "deleted"
	}
	f.exec(t, `insert into models (id, entry_id, created_by, state) values ($1, $2, $3, $4)`,
		model.id, model.entryID, f.userID, state)
	model.file = f.artifact(t, models.ArtifactTypeModel, "https://files.rcsb.org/download/"+pdbID+".cif")
	switch {
	case spec.deposited:
		model.data = f.artifact(t, models.ArtifactTypeStructureFactors,
			"https://files.rcsb.org/download/"+strings.ToLower(pdbID)+"-sf.cif")
	case spec.otherDataURI != "":
		model.data = f.artifact(t, models.ArtifactTypeStructureFactors, spec.otherDataURI)
	}
	model.revisionID = f.revision(t, model, model.file)
	return model
}

// revision makes a new active revision of model with file as its primary file and the model's
// structure-factor file, and archives the previous one.
func (f *computationsTestDB) revision(t *testing.T, model computationModel, file uuid.UUID) uuid.UUID {
	t.Helper()
	revisionID := uuid.New()
	f.exec(t, `update model_revisions set state = 'archived' where model_id = $1 and state = 'active'`, model.id)
	f.exec(t, `insert into model_revisions (id, model_id, primary_artifact_id, revision_number, state, model_state,
	                                         title, metadata, created_by)
	           values ($1, $2, $3,
	                   (select coalesce(max(revision_number), 0) + 1 from model_revisions where model_id = $2),
	                   'pending', 'active', 'model', '{"model_type": "Deposited"}', $4)`,
		revisionID, model.id, file, f.userID)
	f.exec(t, `insert into model_revision_artifacts (model_revision_id, artifact_id) values ($1, $2)`, revisionID, file)
	if model.data != uuid.Nil {
		f.exec(t, `insert into model_revision_artifacts (model_revision_id, artifact_id) values ($1, $2)`,
			revisionID, model.data)
	}
	f.exec(t, `update model_revisions set state = 'active', published_at = now() where id = $1`, revisionID)
	return revisionID
}

// oldFile is a coordinate file the model's active revision does not use.
func (f *computationsTestDB) oldFile(t *testing.T) uuid.UUID {
	t.Helper()
	return f.artifact(t, models.ArtifactTypeModel, "https://files.rcsb.org/download/old.cif")
}

// pinnedSoftware is the job's software in these tests: an rscc from it can be current.
var pinnedSoftware = models.ComputationSoftware{Name: "cctbx", Version: "2026.10"}

// rsccRun is how a test's rscc metric was computed: the software, and the files its run read; no
// run when inputs is empty.
type rsccRun struct {
	software models.ComputationSoftware
	inputs   []uuid.UUID
}

// currentRun is the run of a current rscc: the pinned software read the model's coordinate file
// and the entry's deposited structure factors.
func currentRun(model computationModel) rsccRun {
	return rsccRun{software: pinnedSoftware, inputs: []uuid.UUID{model.file, model.data}}
}

// rscc links an rscc metric made by run to the model's active revision. It returns the metric's ID.
func (f *computationsTestDB) rscc(t *testing.T, model computationModel, run rsccRun) uuid.UUID {
	t.Helper()
	var runID *uuid.UUID
	if len(run.inputs) > 0 {
		runID = new(uuid.New())
		f.exec(t, `insert into runs (id, name, created_by) values ($1, 'model RSCC', $2)`, *runID, f.userID)
		for _, input := range run.inputs {
			f.exec(t, `insert into run_artifacts (run_id, artifact_id, direction) values ($1, $2, 'input')`, *runID, input)
		}
	}
	metricID := uuid.New()
	f.exec(t, `insert into metrics (id, key, value, software_name, software_version, run_id)
	           values ($1, 'rscc', 0.9, $2, $3, $4)`, metricID, run.software.Name, run.software.Version, runID)
	f.exec(t, `insert into model_revision_metrics (model_revision_id, metric_id) values ($1, $2)`,
		model.revisionID, metricID)
	return metricID
}

type computationRow struct {
	ModelID  string         `db:"model_id"`
	Status   string         `db:"status"`
	Reason   *string        `db:"reason"`
	Attempts int            `db:"attempts"`
	File     uuid.UUID      `db:"model_artifact_id"`
	Revision *uuid.NullUUID `db:"model_revision_id"`
}

func (f *computationsTestDB) rows(t *testing.T) map[string]computationRow {
	t.Helper()
	var rows []computationRow
	require.NoError(t, f.sql.Select(&rows,
		`select model_id, status, reason, attempts, model_artifact_id, model_revision_id
		 from model_computations where kind = 'model_rscc'`))
	byModel := map[string]computationRow{}
	for _, row := range rows {
		byModel[row.ModelID] = row
	}
	return byModel
}

func (f *computationsTestDB) addDue(t *testing.T) int64 {
	t.Helper()
	added, err := f.database.ModelComputations.AddModelRSCCDue(context.Background(), pinnedSoftware, time.Now().UTC())
	require.NoError(t, err)
	return added
}

func (f *computationsTestDB) dueCount(t *testing.T) int64 {
	t.Helper()
	count, err := f.database.ModelComputations.DueModelRSCCCount(context.Background(), pinnedSoftware)
	require.NoError(t, err)
	return count
}

func (f *computationsTestDB) claimAll(t *testing.T, now time.Time) []models.ModelComputationClaim {
	t.Helper()
	claims, err := f.database.ModelComputations.ClaimDue(
		context.Background(), models.ModelComputationKindRSCC, pinnedSoftware, now, 100, time.Hour, 3)
	require.NoError(t, err)
	return claims
}

// claimOne claims the one due row and returns its claim.
func (f *computationsTestDB) claimOne(t *testing.T, now time.Time) models.ModelComputationClaim {
	t.Helper()
	claims := f.claimAll(t, now)
	require.Len(t, claims, 1)
	return claims[0]
}

func byModel(claims []models.ModelComputationClaim) map[string]models.ModelComputationClaim {
	result := make(map[string]models.ModelComputationClaim, len(claims))
	for _, claim := range claims {
		result[claim.ModelID] = claim
	}
	return result
}

func (f *computationsTestDB) finish(t *testing.T, claim models.ModelComputationClaim, result models.ModelComputationResult) error {
	t.Helper()
	return f.database.ModelComputations.Finish(context.Background(), models.ModelComputationKindRSCC,
		claim.ModelID, claim.ClaimID, result)
}

func (f *computationsTestDB) retry(t *testing.T, claim models.ModelComputationClaim, retryAt time.Time, detail string) error {
	t.Helper()
	return f.database.ModelComputations.Retry(context.Background(), models.ModelComputationKindRSCC,
		claim.ModelID, claim.ClaimID, retryAt, detail)
}

func (f *computationsTestDB) deferRow(t *testing.T, claim models.ModelComputationClaim, retryAt time.Time, detail string) error {
	t.Helper()
	return f.database.ModelComputations.Defer(context.Background(), models.ModelComputationKindRSCC,
		claim.ModelID, claim.ClaimID, retryAt, detail)
}

// noValueResult finishes claim no_value with reason, as the job does: with the model's and the
// entry's revisions the verdict holds for.
func noValueResult(claim models.ModelComputationClaim, reason string, at time.Time) models.ModelComputationResult {
	return models.ModelComputationResult{
		Status: models.ModelComputationStatusNoValue, Reason: reason, ModelArtifactID: claim.ModelFile.ArtifactID,
		ModelRevisionID: claim.RevisionID, EntryRevisionID: claim.EntryRevisionID, FinishedAt: at,
	}
}

func doneResult(model computationModel, at time.Time) models.ModelComputationResult {
	return models.ModelComputationResult{
		Status: models.ModelComputationStatusDone, ModelArtifactID: model.file, ModelRevisionID: &model.revisionID, FinishedAt: at,
	}
}

func Test_should_queue_only_active_xray_models_when_their_revision_links_the_entrys_deposited_structure_factors(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	missing := fixture.model(t, xrayModel())
	cryoEM := fixture.model(t, modelSpec{method: string(models.StructureMethodCryoEM), deposited: true})
	noData := fixture.model(t, modelSpec{method: string(models.StructureMethodXRayCrystallography)})
	otherData := fixture.model(t, modelSpec{
		method:       string(models.StructureMethodXRayCrystallography),
		otherDataURI: "https://files.dynamicpdb.com/e/models/m/artifacts/a/synthetic-sf.cif",
	})
	deleted := fixture.model(t, modelSpec{method: string(models.StructureMethodXRayCrystallography), deposited: true, deleted: true})

	// when
	dueBefore := fixture.dueCount(t)
	added := fixture.addDue(t)

	// then
	assert.Equal(t, int64(1), dueBefore)
	assert.Equal(t, int64(1), added)
	assert.Equal(t, int64(0), fixture.dueCount(t))
	rows := fixture.rows(t)
	assert.ElementsMatch(t, []string{missing.id}, keys(rows))
	assert.Equal(t, "pending", rows[missing.id].Status)
	assert.Equal(t, missing.file, rows[missing.id].File)
	for _, skipped := range []computationModel{cryoEM, noData, otherData, deleted} {
		assert.NotContains(t, rows, skipped.id)
	}
}

func Test_should_queue_a_model_when_its_rscc_is_not_from_the_pinned_software_and_its_current_files(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	current := fixture.model(t, xrayModel())
	fixture.rscc(t, current, currentRun(current))
	oldFile := fixture.model(t, xrayModel())
	fixture.rscc(t, oldFile, rsccRun{software: pinnedSoftware, inputs: []uuid.UUID{fixture.oldFile(t), oldFile.data}})
	dataNotRead := fixture.model(t, xrayModel())
	fixture.rscc(t, dataNotRead, rsccRun{software: pinnedSoftware, inputs: []uuid.UUID{dataNotRead.file}})
	otherVersion := fixture.model(t, xrayModel())
	fixture.rscc(t, otherVersion, rsccRun{
		software: models.ComputationSoftware{Name: "cctbx", Version: "2025.4"},
		inputs:   []uuid.UUID{otherVersion.file, otherVersion.data},
	})
	otherProgram := fixture.model(t, xrayModel())
	fixture.rscc(t, otherProgram, rsccRun{
		software: models.ComputationSoftware{Name: "phenix", Version: pinnedSoftware.Version},
		inputs:   []uuid.UUID{otherProgram.file, otherProgram.data},
	})
	withoutRun := fixture.model(t, xrayModel())
	fixture.rscc(t, withoutRun, rsccRun{software: pinnedSoftware})

	// when
	dueBefore := fixture.dueCount(t)
	added := fixture.addDue(t)

	// then
	assert.Equal(t, int64(5), dueBefore)
	assert.Equal(t, int64(5), added)
	assert.ElementsMatch(t,
		[]string{oldFile.id, dataNotRead.id, otherVersion.id, otherProgram.id, withoutRun.id},
		keys(fixture.rows(t)))
}

func Test_should_queue_a_model_again_only_when_its_value_goes_or_its_coordinate_file_changes(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	noValue := fixture.model(t, xrayModel())
	done := fixture.model(t, xrayModel())
	fixture.addDue(t)
	now := time.Now().UTC()
	claims := byModel(fixture.claimAll(t, now))
	require.Len(t, claims, 2)
	require.NoError(t, fixture.finish(t, claims[noValue.id], noValueResult(claims[noValue.id], "no_usable_data", now)))
	require.NoError(t, fixture.finish(t, claims[done.id], doneResult(done, now)))

	// when: a run finds the same files, the no-value model unchanged and the done model's value gone
	dueAgain := fixture.dueCount(t)
	addedAgain := fixture.addDue(t)

	// then
	assert.Equal(t, int64(1), dueAgain)
	assert.Equal(t, int64(1), addedAgain)
	rows := fixture.rows(t)
	assert.Equal(t, "no_value", rows[noValue.id].Status)
	assert.Equal(t, "pending", rows[done.id].Status)
	assert.Equal(t, 0, rows[done.id].Attempts)

	// when: the no-value model gets a new coordinate file
	newFile := fixture.artifact(t, models.ArtifactTypeModel, "https://files.rcsb.org/download/new.cif")
	noValue.revisionID = fixture.revision(t, noValue, newFile)
	addedForNewFile := fixture.addDue(t)

	// then
	assert.Equal(t, int64(1), addedForNewFile)
	rows = fixture.rows(t)
	assert.Equal(t, "pending", rows[noValue.id].Status)
	assert.Nil(t, rows[noValue.id].Reason)
	assert.Equal(t, newFile, rows[noValue.id].File)
}

func Test_should_claim_a_row_once_with_the_model_as_it_is_now_when_the_row_is_due(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	model := fixture.model(t, xrayModel())
	fixture.exec(t, `insert into artifact_checksums (artifact_id, status, sha256, size_bytes, checked_at, copy_status, stored_uri)
	                 values ($1, 'verified', repeat('a', 64), 10, now(), 'copied', 'https://bucket.example.org/copy-sf.cif')`,
		model.data)
	fixture.addDue(t)
	stale := fixture.rscc(t, model, rsccRun{software: pinnedSoftware, inputs: []uuid.UUID{fixture.oldFile(t), model.data}})
	now := time.Now().UTC()

	// when
	first := fixture.claimAll(t, now)
	second := fixture.claimAll(t, now.Add(30*time.Minute))

	// then
	require.Len(t, first, 1)
	assert.Empty(t, second)
	claim := first[0]
	assert.Equal(t, model.id, claim.ModelID)
	assert.Equal(t, model.entryID, claim.EntryID)
	assert.NotEqual(t, uuid.Nil, claim.ClaimID)
	assert.Equal(t, 1, claim.Attempts)
	assert.Equal(t, model.file, claim.QueuedFileID)
	assert.True(t, claim.EntryActive)
	assert.True(t, claim.ModelActive)
	assert.Equal(t, new(string(models.StructureMethodXRayCrystallography)), claim.Method)
	assert.Equal(t, new(model.pdbID), claim.PDBID)
	assert.Equal(t, new(model.revisionID), claim.RevisionID)
	require.NotNil(t, claim.ModelFile)
	assert.Equal(t, model.file, claim.ModelFile.ArtifactID)
	assert.Nil(t, claim.ModelFile.CopyStatus)
	require.NotNil(t, claim.DataFile)
	assert.Equal(t, model.data, claim.DataFile.ArtifactID)
	assert.Equal(t, new(models.CopyStatusCopied), claim.DataFile.CopyStatus)
	assert.Equal(t, new("https://bucket.example.org/copy-sf.cif"), claim.DataFile.StoredURI)
	assert.Equal(t, new(stale), claim.RSCCMetricID)
	assert.Nil(t, claim.CurrentRSCCMetricID, "a value from an older coordinate file is replaced")
	assert.False(t, claim.Rescore)

	// when the lease is over
	again := fixture.claimAll(t, now.Add(2*time.Hour))

	// then
	require.Len(t, again, 1)
	assert.Equal(t, 2, again[0].Attempts)
	assert.NotEqual(t, claim.ClaimID, again[0].ClaimID)
}

func Test_should_say_in_the_claim_whether_the_value_is_current_when_the_model_got_one_after_it_was_queued(t *testing.T) {
	// given: three queued models; one gets a current value (an approved edit), one a value from
	// another cctbx version, one a value without a run
	fixture := newComputationsTestDB(t)
	current := fixture.model(t, xrayModel())
	otherVersion := fixture.model(t, xrayModel())
	withoutRun := fixture.model(t, xrayModel())
	fixture.addDue(t)
	currentMetric := fixture.rscc(t, current, currentRun(current))
	otherVersionMetric := fixture.rscc(t, otherVersion, rsccRun{
		software: models.ComputationSoftware{Name: "cctbx", Version: "2025.4"},
		inputs:   []uuid.UUID{otherVersion.file, otherVersion.data},
	})
	withoutRunMetric := fixture.rscc(t, withoutRun, rsccRun{software: pinnedSoftware})

	// when
	claims := byModel(fixture.claimAll(t, time.Now().UTC()))

	// then
	require.Len(t, claims, 3)
	assert.Equal(t, new(currentMetric), claims[current.id].CurrentRSCCMetricID)
	assert.Equal(t, new(otherVersionMetric), claims[otherVersion.id].RSCCMetricID)
	assert.Nil(t, claims[otherVersion.id].CurrentRSCCMetricID)
	assert.Equal(t, new(withoutRunMetric), claims[withoutRun.id].RSCCMetricID)
	assert.Nil(t, claims[withoutRun.id].CurrentRSCCMetricID)
}

func Test_should_claim_a_model_with_a_current_value_for_rescoring_and_clear_the_flag_when_the_row_is_set_to_rescore(t *testing.T) {
	// given: a model scored by the job, and its row set by hand to rescore (deploy/README.md)
	fixture := newComputationsTestDB(t)
	model := fixture.model(t, xrayModel())
	fixture.addDue(t)
	now := time.Now().UTC()
	require.NoError(t, fixture.finish(t, fixture.claimOne(t, now), doneResult(model, now)))
	metric := fixture.rscc(t, model, currentRun(model))
	fixture.exec(t, `update model_computations set status = 'pending', reason = null, detail = null, finished_at = null,
	                   model_revision_id = null, attempts = 0, next_attempt_at = now(), claim_id = null, rescore = true
	                 where kind = 'model_rscc' and model_id = $1`, model.id)

	// when
	added := fixture.addDue(t)
	claim := fixture.claimOne(t, time.Now().UTC())

	// then: the queue fill leaves the row alone, and the claim asks for a new value
	assert.Equal(t, int64(0), added)
	assert.True(t, claim.Rescore)
	assert.Equal(t, new(metric), claim.CurrentRSCCMetricID)

	// when
	require.NoError(t, fixture.finish(t, claim, doneResult(model, now)))

	// then
	var rescore bool
	require.NoError(t, fixture.sql.Get(&rescore,
		`select rescore from model_computations where kind = 'model_rscc' and model_id = $1`, model.id))
	assert.False(t, rescore)
}

func Test_should_refuse_a_result_from_an_older_claim_when_the_row_was_claimed_again_or_reset(t *testing.T) {
	// given: a claim whose lease ran out and whose row another run claimed again
	fixture := newComputationsTestDB(t)
	leased := fixture.model(t, xrayModel())
	fixture.addDue(t)
	now := time.Now().UTC()
	older := fixture.claimOne(t, now)
	newer := fixture.claimOne(t, now.Add(2*time.Hour))

	// when
	finishErr := fixture.finish(t, older, doneResult(leased, now))
	retryErr := fixture.retry(t, older, now.Add(time.Hour), "upload failed")
	deferErr := fixture.deferRow(t, older, now.Add(time.Hour), "a revision waits for review")

	// then: only the newer claim records the row
	require.ErrorIs(t, finishErr, db.ErrModelComputationClaimSuperseded)
	require.ErrorIs(t, retryErr, db.ErrModelComputationClaimSuperseded)
	require.ErrorIs(t, deferErr, db.ErrModelComputationClaimSuperseded)
	assert.Equal(t, "pending", fixture.rows(t)[leased.id].Status)
	require.NoError(t, fixture.finish(t, newer, doneResult(leased, now)))
	assert.Equal(t, "done", fixture.rows(t)[leased.id].Status)
	fixture.rscc(t, leased, currentRun(leased))

	// given: a claim whose model gets another coordinate file, so the queue fill resets the row
	changed := fixture.model(t, xrayModel())
	fixture.addDue(t)
	claimed := fixture.claimOne(t, time.Now().UTC())
	changed.file = fixture.artifact(t, models.ArtifactTypeModel, "https://files.rcsb.org/download/changed.cif")
	changed.revisionID = fixture.revision(t, changed, changed.file)
	require.Equal(t, int64(1), fixture.addDue(t))

	// when
	resetErr := fixture.finish(t, claimed, doneResult(changed, now))

	// then: the reset row is due now, for the new file, and its new claim records it
	require.ErrorIs(t, resetErr, db.ErrModelComputationClaimSuperseded)
	again := fixture.claimOne(t, time.Now().UTC())
	assert.Equal(t, changed.file, again.QueuedFileID)
	assert.Equal(t, 1, again.Attempts)
	require.NoError(t, fixture.finish(t, again, doneResult(changed, now)))
}

func Test_should_fail_a_row_as_lost_instead_of_claiming_it_when_its_claims_never_came_back(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	model := fixture.model(t, xrayModel())
	fixture.addDue(t)
	now := time.Now().UTC()
	for attempt := range 3 {
		require.Len(t, fixture.claimAll(t, now.Add(time.Duration(attempt)*2*time.Hour)), 1)
	}

	// when
	claims := fixture.claimAll(t, now.Add(10*time.Hour))

	// then
	assert.Empty(t, claims)
	row := fixture.rows(t)[model.id]
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, new("lost"), row.Reason)
}

func Test_should_count_rows_by_status_and_reason_when_one_row_is_retried_and_one_failed(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	retried := fixture.model(t, xrayModel())
	failed := fixture.model(t, xrayModel())
	fixture.addDue(t)
	now := time.Now().UTC()
	claims := byModel(fixture.claimAll(t, now))
	require.Len(t, claims, 2)

	// when
	retryErr := fixture.retry(t, claims[retried.id], now.Add(24*time.Hour), "a revision waits for review")
	failErr := fixture.finish(t, claims[failed.id], models.ModelComputationResult{
		Status: models.ModelComputationStatusFailed, Reason: "timeout", Detail: "over 30m", ModelArtifactID: failed.file, FinishedAt: now,
	})

	// then
	require.NoError(t, retryErr)
	require.NoError(t, failErr)
	assert.Empty(t, fixture.claimAll(t, now.Add(23*time.Hour)))
	assert.Len(t, fixture.claimAll(t, now.Add(25*time.Hour)), 1)
	counts, err := fixture.database.ModelComputations.Counts(context.Background(), models.ModelComputationKindRSCC)
	require.NoError(t, err)
	assert.Equal(t, []models.ModelComputationCount{
		{Status: models.ModelComputationStatusFailed, Reason: "timeout", Count: 1},
		{Status: models.ModelComputationStatusPending, Reason: "", Count: 1},
	}, counts)
}

func Test_should_give_back_the_attempt_when_a_row_is_deferred_so_waiting_never_fails_it_as_lost(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	model := fixture.model(t, xrayModel())
	fixture.addDue(t)
	now := time.Now().UTC()

	// when: the row is claimed and deferred more often than it may be claimed
	for wait := range 5 {
		claimedAt := now.Add(time.Duration(wait) * 2 * time.Hour)
		claim := fixture.claimOne(t, claimedAt)
		require.Equal(t, 1, claim.Attempts)
		require.NoError(t, fixture.deferRow(t, claim, claimedAt.Add(time.Hour), "a revision of the model waits for review"))
	}

	// then
	row := fixture.rows(t)[model.id]
	assert.Equal(t, "pending", row.Status)
	assert.Equal(t, 0, row.Attempts)
	assert.Empty(t, fixture.claimAll(t, now.Add(8*time.Hour+30*time.Minute)))
	assert.Len(t, fixture.claimAll(t, now.Add(9*time.Hour+time.Minute)), 1)
}

func Test_should_refuse_a_result_when_the_row_is_finished_already_or_the_result_finishes_nothing(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	model := fixture.model(t, xrayModel())
	fixture.addDue(t)
	now := time.Now().UTC()
	claim := fixture.claimOne(t, now)
	done := doneResult(model, now)
	require.NoError(t, fixture.finish(t, claim, done))

	// when
	again := fixture.finish(t, claim, done)
	retry := fixture.retry(t, claim, now, "")

	// then
	require.ErrorIs(t, again, db.ErrModelComputationClaimSuperseded)
	require.ErrorIs(t, retry, db.ErrModelComputationClaimSuperseded)
	for name, result := range map[string]models.ModelComputationResult{
		"pending":              {Status: models.ModelComputationStatusPending, ModelArtifactID: model.file},
		"unknown status":       {Status: "skipped", ModelArtifactID: model.file},
		"done without written": {Status: models.ModelComputationStatusDone, ModelArtifactID: model.file},
		"no value w/o reason":  {Status: models.ModelComputationStatusNoValue, ModelArtifactID: model.file},
		"no model file":        {Status: models.ModelComputationStatusFailed, Reason: "timeout"},
	} {
		err := fixture.finish(t, claim, result)
		assert.Error(t, err, name)
	}
	_, err := fixture.database.ModelComputations.ClaimDue(context.Background(), "not_a_kind", pinnedSoftware, now, 1, time.Hour, 3)
	assert.Error(t, err)
	_, err = fixture.database.ModelComputations.ClaimDue(context.Background(), models.ModelComputationKindRSCC,
		models.ComputationSoftware{Name: "cctbx"}, now, 1, time.Hour, 3)
	assert.Error(t, err)
}

func keys[V any](values map[string]V) []string {
	result := make([]string, 0, len(values))
	for key := range values {
		result = append(result, key)
	}
	return result
}
