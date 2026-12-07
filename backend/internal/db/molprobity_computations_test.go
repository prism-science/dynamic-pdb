package db_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/models"
)

// setModelType sets the model type of the model's active revision; empty removes it. The fixture's
// revisions are Deposited: archive models.
func (f *computationsTestDB) setModelType(t *testing.T, model computationModel, modelType string) {
	t.Helper()
	if modelType == "" {
		f.exec(t, `update model_revisions set metadata = metadata - 'model_type' where id = $1`, model.revisionID)
		return
	}
	f.exec(t, `update model_revisions set metadata = jsonb_set(metadata, '{model_type}', to_jsonb($2::text))
	           where id = $1`, model.revisionID, modelType)
}

// setOrigin sets the origin of the model's active revision.
func (f *computationsTestDB) setOrigin(t *testing.T, model computationModel, origin string) {
	t.Helper()
	f.exec(t, `update model_revisions set metadata = jsonb_set(metadata, '{origin}', to_jsonb($2::text))
	           where id = $1`, model.revisionID, origin)
}

// multiconformer is a model whose active revision is a Multiconformer model: not an archive model,
// so the calculator may write its clashscore.
func (f *computationsTestDB) multiconformer(t *testing.T, spec modelSpec) computationModel {
	t.Helper()
	model := f.model(t, spec)
	f.setModelType(t, model, "Multiconformer")
	return model
}

// metricRun is how a test's metric was computed: the run's name, software and creator, and the
// file it read; no run (an archive or depositor value) when input is uuid.Nil.
type metricRun struct {
	name     string
	software models.ComputationSoftware
	input    uuid.UUID
	// system: the system user created the run, as the computed revision writer does; otherwise
	// the fixture's user did, as an upload does.
	system bool
}

// ours is a run of the MolProbity calculator with the pinned software that read input.
func ours(input uuid.UUID) metricRun {
	return oursFrom(pinnedSoftware, input)
}

// oursFrom is a run of the MolProbity calculator with software that read input.
func oursFrom(software models.ComputationSoftware, input uuid.UUID) metricRun {
	return metricRun{name: models.MolProbityRunName, software: software, input: input, system: true}
}

// metric links a metric with key, made by run, to the model's active revision. It returns the
// metric's ID.
func (f *computationsTestDB) metric(t *testing.T, model computationModel, key models.MetricKey, run metricRun) uuid.UUID {
	t.Helper()
	var runID *uuid.UUID
	var softwareName, softwareVersion *string
	if run.input != uuid.Nil {
		runID = new(uuid.New())
		softwareName, softwareVersion = &run.software.Name, &run.software.Version
		createdBy := f.userID
		if run.system {
			createdBy = uuid.MustParse(models.SystemUserID)
		}
		f.exec(t, `insert into runs (id, name, created_by) values ($1, $2, $3)`, *runID, run.name, createdBy)
		f.exec(t, `insert into run_artifacts (run_id, artifact_id, direction) values ($1, $2, 'input')`, *runID, run.input)
	}
	metricID := uuid.New()
	f.exec(t, `insert into metrics (id, key, value, software_name, software_version, run_id)
	           values ($1, $2, 2.5, $3, $4, $5)`, metricID, string(key), softwareName, softwareVersion, runID)
	f.exec(t, `insert into model_revision_metrics (model_revision_id, metric_id) values ($1, $2)`,
		model.revisionID, metricID)
	return metricID
}

// archiveMetric links a metric without a run: an archive or depositor value.
func (f *computationsTestDB) archiveMetric(t *testing.T, model computationModel, key models.MetricKey) uuid.UUID {
	t.Helper()
	return f.metric(t, model, key, metricRun{})
}

func (f *computationsTestDB) molProbityRows(t *testing.T) map[string]computationRow {
	t.Helper()
	var rows []computationRow
	require.NoError(t, f.sql.Select(&rows,
		`select model_id, status, reason, attempts, model_artifact_id, model_revision_id
		 from model_computations where kind = 'molprobity'`))
	byModel := map[string]computationRow{}
	for _, row := range rows {
		byModel[row.ModelID] = row
	}
	return byModel
}

func (f *computationsTestDB) addMolProbityDue(t *testing.T) int64 {
	t.Helper()
	added, err := f.database.ModelComputations.AddMolProbityDue(context.Background(), pinnedSoftware, time.Now().UTC())
	require.NoError(t, err)
	return added
}

func (f *computationsTestDB) dueMolProbityCount(t *testing.T) int64 {
	t.Helper()
	count, err := f.database.ModelComputations.DueMolProbityCount(context.Background(), pinnedSoftware)
	require.NoError(t, err)
	return count
}

func (f *computationsTestDB) claimMolProbity(t *testing.T, now time.Time) map[string]models.ModelComputationClaim {
	t.Helper()
	claims, err := f.database.ModelComputations.ClaimDue(
		context.Background(), models.ModelComputationKindMolProbity, pinnedSoftware, now, 100, time.Hour, 3)
	require.NoError(t, err)
	return byModel(claims)
}

func (f *computationsTestDB) claimModelMolProbity(t *testing.T, model computationModel, now time.Time) []models.ModelComputationClaim {
	t.Helper()
	claims, err := f.database.ModelComputations.ClaimModelDue(
		context.Background(), models.ModelComputationKindMolProbity, pinnedSoftware, model.id, now, time.Hour, 3)
	require.NoError(t, err)
	return claims
}

func (f *computationsTestDB) finishMolProbity(t *testing.T, claim models.ModelComputationClaim, result models.ModelComputationResult) {
	t.Helper()
	require.NoError(t, f.database.ModelComputations.Finish(context.Background(), models.ModelComputationKindMolProbity,
		claim.ModelID, claim.ClaimID, result))
}

func Test_should_queue_every_model_ensembles_too_when_it_lacks_a_kept_molprobity_score_or_a_clashscore_the_job_may_write(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	xray := xrayModel()
	missingBoth := fixture.multiconformer(t, xray)
	missingScore := fixture.multiconformer(t, xray)
	fixture.archiveMetric(t, missingScore, models.MetricKeyClashscore)
	missingClashscore := fixture.multiconformer(t, xray)
	fixture.archiveMetric(t, missingClashscore, models.MetricKeyMolProbityScore)
	oursOnOldFile := fixture.multiconformer(t, xray)
	oldFile := fixture.oldFile(t)
	fixture.metric(t, oursOnOldFile, models.MetricKeyClashscore, ours(oldFile))
	fixture.metric(t, oursOnOldFile, models.MetricKeyMolProbityScore, ours(oldFile))
	oursFromOtherCCTBX := fixture.multiconformer(t, xray)
	otherCCTBX := oursFrom(models.ComputationSoftware{Name: "cctbx", Version: "2026.04"}, oursFromOtherCCTBX.file)
	fixture.metric(t, oursFromOtherCCTBX, models.MetricKeyClashscore, otherCCTBX)
	fixture.metric(t, oursFromOtherCCTBX, models.MetricKeyMolProbityScore, otherCCTBX)
	oursCurrent := fixture.multiconformer(t, xray)
	fixture.metric(t, oursCurrent, models.MetricKeyClashscore, ours(oursCurrent.file))
	fixture.metric(t, oursCurrent, models.MetricKeyMolProbityScore, ours(oursCurrent.file))
	fromElsewhere := fixture.multiconformer(t, xray)
	fixture.archiveMetric(t, fromElsewhere, models.MetricKeyClashscore)
	fixture.archiveMetric(t, fromElsewhere, models.MetricKeyMolProbityScore)
	otherRunOnOldFile := fixture.multiconformer(t, xray)
	phenix := metricRun{name: "phenix.molprobity", software: pinnedSoftware, input: fixture.oldFile(t)}
	fixture.metric(t, otherRunOnOldFile, models.MetricKeyClashscore, phenix)
	fixture.metric(t, otherRunOnOldFile, models.MetricKeyMolProbityScore, phenix)
	uploadNamedLikeOurs := fixture.multiconformer(t, xray)
	upload := metricRun{name: models.MolProbityRunName, software: pinnedSoftware, input: fixture.oldFile(t)}
	fixture.metric(t, uploadNamedLikeOurs, models.MetricKeyClashscore, upload)
	fixture.metric(t, uploadNamedLikeOurs, models.MetricKeyMolProbityScore, upload)
	noModelType := fixture.model(t, xray)
	fixture.setModelType(t, noModelType, "")
	depositedMissingBoth := fixture.model(t, xray)
	depositedWithScore := fixture.model(t, xray)
	fixture.metric(t, depositedWithScore, models.MetricKeyMolProbityScore, ours(depositedWithScore.file))
	archiveOriginWithScore := fixture.multiconformer(t, xray)
	fixture.setOrigin(t, archiveOriginWithScore, "archive")
	fixture.metric(t, archiveOriginWithScore, models.MetricKeyMolProbityScore, ours(archiveOriginWithScore.file))
	ensemble := fixture.model(t, xray)
	fixture.setModelType(t, ensemble, "Ensemble")
	ensembleCurrent := fixture.model(t, xray)
	fixture.setModelType(t, ensembleCurrent, "Ensemble")
	fixture.metric(t, ensembleCurrent, models.MetricKeyClashscore, ours(ensembleCurrent.file))
	fixture.metric(t, ensembleCurrent, models.MetricKeyMolProbityScore, ours(ensembleCurrent.file))
	cryoEM := fixture.multiconformer(t, modelSpec{method: string(models.StructureMethodCryoEM)})
	deleted := fixture.model(t, modelSpec{method: string(models.StructureMethodXRayCrystallography), deleted: true})

	// when
	dueBefore := fixture.dueMolProbityCount(t)
	added := fixture.addMolProbityDue(t)

	// then
	queued := []computationModel{missingBoth, missingScore, missingClashscore, oursOnOldFile, oursFromOtherCCTBX,
		noModelType, depositedMissingBoth, cryoEM, ensemble}
	assert.Equal(t, int64(len(queued)), dueBefore)
	assert.Equal(t, int64(len(queued)), added)
	assert.Equal(t, int64(0), fixture.dueMolProbityCount(t))
	rows := fixture.molProbityRows(t)
	queuedIDs := make([]string, 0, len(queued))
	for _, model := range queued {
		queuedIDs = append(queuedIDs, model.id)
		assert.Equal(t, "pending", rows[model.id].Status)
		assert.Equal(t, model.file, rows[model.id].File)
	}
	assert.ElementsMatch(t, queuedIDs, keys(rows),
		"an ensemble is scored per member; a value from elsewhere or a current one is kept; "+
			"an archive model's clashscore is the archive sync's")
	assert.Empty(t, fixture.rows(t), "the molprobity rows are not the model_rscc kind's")
	for _, skipped := range []computationModel{oursCurrent, fromElsewhere, otherRunOnOldFile, uploadNamedLikeOurs, depositedWithScore,
		archiveOriginWithScore, ensembleCurrent, deleted} {
		assert.NotContains(t, rows, skipped.id)
	}
}

func Test_should_queue_a_model_for_molprobity_again_only_when_its_revision_file_or_the_jobs_cctbx_changes(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	partial := fixture.multiconformer(t, xrayModel())
	noValue := fixture.multiconformer(t, xrayModel())
	synced := fixture.multiconformer(t, xrayModel())
	fixture.addMolProbityDue(t)
	now := time.Now().UTC()
	claims := fixture.claimMolProbity(t, now)
	require.Len(t, claims, 3)
	// partial: the job wrote a clashscore; the model has no side chains for a MolProbity score.
	partial.revisionID = fixture.revision(t, partial, partial.file)
	fixture.setModelType(t, partial, "Multiconformer")
	fixture.metric(t, partial, models.MetricKeyClashscore, ours(partial.file))
	fixture.finishMolProbity(t, claims[partial.id], doneResult(partial, now))
	fixture.finishMolProbity(t, claims[noValue.id], models.ModelComputationResult{
		Status: models.ModelComputationStatusNoValue, Reason: "multiple_models", ModelArtifactID: noValue.file, FinishedAt: now,
	})
	synced.revisionID = fixture.revision(t, synced, synced.file)
	fixture.setModelType(t, synced, "Multiconformer")
	fixture.metric(t, synced, models.MetricKeyClashscore, ours(synced.file))
	fixture.metric(t, synced, models.MetricKeyMolProbityScore, ours(synced.file))
	fixture.finishMolProbity(t, claims[synced.id], doneResult(synced, now))

	// when: a run finds every model as the job left it
	dueAgain := fixture.dueMolProbityCount(t)
	addedAgain := fixture.addMolProbityDue(t)

	// then
	assert.Equal(t, int64(0), dueAgain, "a rerun on the same revision and file gives the same answer")
	assert.Equal(t, int64(0), addedAgain)
	rows := fixture.molProbityRows(t)
	assert.Equal(t, "done", rows[partial.id].Status)
	assert.Equal(t, "no_value", rows[noValue.id].Status)
	assert.Equal(t, "done", rows[synced.id].Status)

	// when: the job's cctbx changes
	newCCTBX := models.ComputationSoftware{Name: "cctbx", Version: "2027.01"}
	added, err := fixture.database.ModelComputations.AddMolProbityDue(context.Background(), newCCTBX, time.Now().UTC())

	// then: the done rows whose values the job made go back to pending; the no-value row stays
	require.NoError(t, err)
	assert.Equal(t, int64(2), added)
	rows = fixture.molProbityRows(t)
	assert.Equal(t, "pending", rows[partial.id].Status)
	assert.Equal(t, "pending", rows[synced.id].Status)
	assert.Equal(t, "no_value", rows[noValue.id].Status)
}

func Test_should_queue_a_done_model_for_molprobity_again_when_an_archive_sync_or_a_new_file_changes_it(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	partial := fixture.multiconformer(t, xrayModel())
	noValue := fixture.multiconformer(t, xrayModel())
	fixture.addMolProbityDue(t)
	now := time.Now().UTC()
	claims := fixture.claimMolProbity(t, now)
	require.Len(t, claims, 2)
	partial.revisionID = fixture.revision(t, partial, partial.file)
	fixture.setModelType(t, partial, "Multiconformer")
	fixture.metric(t, partial, models.MetricKeyClashscore, ours(partial.file))
	fixture.finishMolProbity(t, claims[partial.id], doneResult(partial, now))
	fixture.finishMolProbity(t, claims[noValue.id], models.ModelComputationResult{
		Status: models.ModelComputationStatusNoValue, Reason: "multiple_models", ModelArtifactID: noValue.file, FinishedAt: now,
	})

	// when: an archive sync makes a new revision of the partial model, and the no-value model gets
	// a new coordinate file
	partial.revisionID = fixture.revision(t, partial, partial.file)
	fixture.setModelType(t, partial, "Multiconformer")
	newFile := fixture.artifact(t, models.ArtifactTypeModel, "https://files.rcsb.org/download/new.cif")
	noValue.revisionID = fixture.revision(t, noValue, newFile)
	fixture.setModelType(t, noValue, "Multiconformer")
	added := fixture.addMolProbityDue(t)

	// then
	assert.Equal(t, int64(2), added)
	rows := fixture.molProbityRows(t)
	assert.Equal(t, "pending", rows[partial.id].Status)
	assert.Equal(t, 0, rows[partial.id].Attempts)
	assert.Nil(t, rows[partial.id].Revision)
	assert.Equal(t, "pending", rows[noValue.id].Status)
	assert.Nil(t, rows[noValue.id].Reason)
	assert.Equal(t, newFile, rows[noValue.id].File)
}

func Test_should_read_the_type_origin_and_which_molprobity_values_the_job_made_and_keeps_when_reading_a_revisions_target(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	model := fixture.multiconformer(t, xrayModel())
	archiveOrigin := fixture.multiconformer(t, xrayModel())
	fixture.setOrigin(t, archiveOrigin, "archive")
	staleScore := fixture.metric(t, model, models.MetricKeyMolProbityScore, ours(fixture.oldFile(t)))
	archiveClashscore := fixture.archiveMetric(t, model, models.MetricKeyClashscore)
	bare := fixture.model(t, xrayModel())
	fixture.setModelType(t, bare, "")
	current := fixture.model(t, xrayModel())
	currentScore := fixture.metric(t, current, models.MetricKeyMolProbityScore, ours(current.file))
	otherCCTBX := fixture.model(t, xrayModel())
	otherCCTBXScore := fixture.metric(t, otherCCTBX, models.MetricKeyMolProbityScore,
		oursFrom(models.ComputationSoftware{Name: "cctbx", Version: "2026.04"}, otherCCTBX.file))
	upload := fixture.model(t, xrayModel())
	uploadScore := fixture.metric(t, upload, models.MetricKeyMolProbityScore,
		metricRun{name: models.MolProbityRunName, software: pinnedSoftware, input: fixture.oldFile(t)})
	read := func(revisionID uuid.UUID) (models.MolProbityTarget, error) {
		return fixture.database.ModelComputations.MolProbityTarget(context.Background(), pinnedSoftware, revisionID)
	}

	// when
	target, err := read(model.revisionID)
	archiveOriginTarget, archiveOriginErr := read(archiveOrigin.revisionID)
	bareTarget, bareErr := read(bare.revisionID)
	currentTarget, currentErr := read(current.revisionID)
	otherCCTBXTarget, otherCCTBXErr := read(otherCCTBX.revisionID)
	uploadTarget, uploadErr := read(upload.revisionID)
	_, missingErr := read(uuid.New())

	// then
	require.NoError(t, err)
	assert.Equal(t, new("Multiconformer"), target.ModelType)
	assert.Nil(t, target.Origin)
	assert.False(t, target.IsArchiveModel())
	assert.True(t, target.WritesClashscore())
	require.NoError(t, archiveOriginErr)
	assert.Equal(t, new("archive"), archiveOriginTarget.Origin)
	assert.True(t, archiveOriginTarget.IsArchiveModel())
	assert.False(t, archiveOriginTarget.WritesClashscore())
	assert.Equal(t, &models.HeldMetric{ID: staleScore, Ours: true, Kept: false}, target.MolProbityScore)
	assert.Equal(t, &models.HeldMetric{ID: archiveClashscore, Ours: false, Kept: true}, target.Clashscore)
	require.NoError(t, bareErr)
	assert.Equal(t, models.MolProbityTarget{}, bareTarget)
	require.NoError(t, currentErr)
	assert.True(t, currentTarget.IsArchiveModel(), "the fixture's revisions are Deposited")
	assert.False(t, currentTarget.WritesClashscore())
	assert.Equal(t, &models.HeldMetric{ID: currentScore, Ours: true, Kept: true}, currentTarget.MolProbityScore)
	assert.Nil(t, currentTarget.Clashscore)
	require.NoError(t, otherCCTBXErr)
	assert.Equal(t, &models.HeldMetric{ID: otherCCTBXScore, Ours: true, Kept: false}, otherCCTBXTarget.MolProbityScore)
	require.NoError(t, uploadErr)
	assert.Equal(t, &models.HeldMetric{ID: uploadScore, Ours: false, Kept: true}, uploadTarget.MolProbityScore,
		"an upload's run named like the calculator's is not the calculator's")
	require.Error(t, missingErr)
}

func Test_should_claim_a_molprobity_row_with_the_entrys_method_and_the_models_coordinate_file_when_it_is_due(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	model := fixture.model(t, modelSpec{method: "NEUTRON DIFFRACTION"})
	fixture.addMolProbityDue(t)

	// when
	claims := fixture.claimMolProbity(t, time.Now().UTC())

	// then
	require.Len(t, claims, 1)
	claim := claims[model.id]
	assert.Equal(t, models.ModelComputationKindMolProbity, claim.Kind)
	require.NotNil(t, claim.Method)
	assert.Equal(t, "NEUTRON DIFFRACTION", *claim.Method)
	require.NotNil(t, claim.RevisionID)
	assert.Equal(t, model.revisionID, *claim.RevisionID)
	require.NotNil(t, claim.ModelFile)
	assert.Equal(t, model.file, claim.ModelFile.ArtifactID)
}

func Test_should_claim_only_the_given_models_row_when_a_job_claims_one_model_of_a_kind(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	wanted := fixture.multiconformer(t, xrayModel())
	other := fixture.multiconformer(t, xrayModel())
	notQueued := fixture.multiconformer(t, xrayModel())
	fixture.metric(t, notQueued, models.MetricKeyClashscore, ours(notQueued.file))
	fixture.metric(t, notQueued, models.MetricKeyMolProbityScore, ours(notQueued.file))
	lastAttempt := fixture.multiconformer(t, xrayModel())
	otherLastAttempt := fixture.multiconformer(t, xrayModel())
	fixture.addMolProbityDue(t)
	fixture.exec(t, `update model_computations set attempts = 3 where kind = 'molprobity' and model_id in ($1, $2)`,
		lastAttempt.id, otherLastAttempt.id)
	now := time.Now().UTC()

	// when
	claimed := fixture.claimModelMolProbity(t, wanted, now)
	claimedAgain := fixture.claimModelMolProbity(t, wanted, now)
	nothingDue := fixture.claimModelMolProbity(t, notQueued, now)
	lost := fixture.claimModelMolProbity(t, lastAttempt, now)

	// then
	require.Len(t, claimed, 1)
	assert.Equal(t, wanted.id, claimed[0].ModelID)
	assert.Equal(t, 1, claimed[0].Attempts)
	assert.Empty(t, claimedAgain, "the row's claim holds it until its lease ends")
	assert.Empty(t, nothingDue)
	assert.Empty(t, lost)
	rows := fixture.molProbityRows(t)
	assert.Equal(t, 0, rows[other.id].Attempts, "another model's row stays unclaimed")
	assert.Equal(t, "failed", rows[lastAttempt.id].Status)
	assert.Equal(t, "pending", rows[otherLastAttempt.id].Status, "only the given model's row is failed as lost")
}

func Test_should_leave_a_model_to_the_pod_that_holds_its_row_of_another_kind_when_claiming_by_kind(t *testing.T) {
	// given: a model due for both kinds, and one due for MolProbity only
	fixture := newComputationsTestDB(t)
	both := fixture.multiconformer(t, xrayModel())
	molProbityOnly := fixture.multiconformer(t, modelSpec{method: string(models.StructureMethodCryoEM)})
	fixture.addDue(t)
	fixture.addMolProbityDue(t)
	now := time.Now().UTC()
	rscc := fixture.claimOne(t, now)
	require.Equal(t, both.id, rscc.ModelID)

	// when: another pod claims MolProbity rows, then the holder claims its model's
	others := fixture.claimMolProbity(t, now)
	held := fixture.claimModelMolProbity(t, both, now)

	// then
	assert.Equal(t, []string{molProbityOnly.id}, keys(others), "the model whose rscc row is claimed waits")
	require.Len(t, held, 1)
	assert.Equal(t, both.id, held[0].ModelID)

	// when: the rscc claim's lease has ended
	afterLease := now.Add(2 * time.Hour)
	fixture.exec(t, `update model_computations set claim_id = null, next_attempt_at = $2
	                 where model_id = $1 and kind = 'molprobity'`, both.id, now)

	// then: another pod may claim the model's row again
	assert.Contains(t, keys(fixture.claimMolProbity(t, afterLease)), both.id)
}
