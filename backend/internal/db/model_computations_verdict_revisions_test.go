package db_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/models"
)

// activeEntryRevision is the active revision of the model's entry.
func (f *computationsTestDB) activeEntryRevision(t *testing.T, model computationModel) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, f.sql.Get(&id, `select id from entry_revisions where entry_id = $1 and state = 'active'`, model.entryID))
	return id
}

// newEntryRevision makes a new active revision of the model's entry with method, as an approved
// edit does, and archives the previous one. The model keeps its revision.
func (f *computationsTestDB) newEntryRevision(t *testing.T, model computationModel, method string) uuid.UUID {
	t.Helper()
	revisionID := uuid.New()
	metadata := fmt.Sprintf(`{"method": %q, "external_refs": {"pdb": %q}}`, method, model.pdbID)
	f.exec(t, `update entry_revisions set state = 'archived' where entry_id = $1 and state = 'active'`, model.entryID)
	f.exec(t, `insert into entry_revisions (id, entry_id, revision_number, state, entry_state, title, metadata,
	                                         created_by, published_at)
	           values ($1, $2, (select max(revision_number) + 1 from entry_revisions where entry_id = $2),
	                   'active', 'active', 'entry', $3, $4, now())`,
		revisionID, model.entryID, metadata, f.userID)
	return revisionID
}

// verdictRevisions are the revisions a row's verdict holds for.
type verdictRevisions struct {
	Model *uuid.UUID `db:"model_revision_id"`
	Entry *uuid.UUID `db:"entry_revision_id"`
}

func (f *computationsTestDB) verdictRevisions(t *testing.T, model computationModel, kind models.ModelComputationKind) verdictRevisions {
	t.Helper()
	var revisions verdictRevisions
	require.NoError(t, f.sql.Get(&revisions,
		`select model_revision_id, entry_revision_id from model_computations where model_id = $1 and kind = $2`,
		model.id, string(kind)))
	return revisions
}

func Test_should_claim_a_model_with_its_entrys_active_revision_and_record_both_revisions_with_a_no_value_verdict(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	model := fixture.model(t, xrayModel())
	fixture.addDue(t)
	now := time.Now().UTC()

	// when
	claim := fixture.claimOne(t, now)
	err := fixture.finish(t, claim, noValueResult(claim, "no_usable_data", now))

	// then
	require.NoError(t, err)
	assert.Equal(t, new(fixture.activeEntryRevision(t, model)), claim.EntryRevisionID)
	assert.Equal(t, verdictRevisions{Model: &model.revisionID, Entry: claim.EntryRevisionID},
		fixture.verdictRevisions(t, model, models.ModelComputationKindRSCC))
}

func Test_should_queue_a_no_value_model_again_only_when_its_model_or_entry_revision_changes(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	typeFixed := fixture.model(t, xrayModel())
	methodFixed := fixture.model(t, xrayModel())
	failed := fixture.model(t, xrayModel())
	fixture.addDue(t)
	now := time.Now().UTC()
	claims := byModel(fixture.claimAll(t, now))
	require.Len(t, claims, 3)
	require.NoError(t, fixture.finish(t, claims[typeFixed.id], noValueResult(claims[typeFixed.id], "no_usable_data", now)))
	require.NoError(t, fixture.finish(t, claims[methodFixed.id], noValueResult(claims[methodFixed.id], "not_xray", now)))
	require.NoError(t, fixture.finish(t, claims[failed.id], models.ModelComputationResult{
		Status: models.ModelComputationStatusFailed, Reason: "timeout", ModelArtifactID: failed.file, FinishedAt: now,
	}))

	// when: two runs find every model as the job left it
	firstDue, firstAdded := fixture.dueCount(t), fixture.addDue(t)
	secondDue, secondAdded := fixture.dueCount(t), fixture.addDue(t)

	// then: no row loops back to pending
	assert.Equal(t, []int64{0, 0, 0, 0}, []int64{firstDue, firstAdded, secondDue, secondAdded})

	// when: one model gets a new revision on the same file (a type correction), another's entry a
	// new revision (a method correction), and the failed model a new revision
	typeFixed.revisionID = fixture.revision(t, typeFixed, typeFixed.file)
	fixture.newEntryRevision(t, methodFixed, string(models.StructureMethodXRayCrystallography))
	failed.revisionID = fixture.revision(t, failed, failed.file)
	due := fixture.dueCount(t)
	added := fixture.addDue(t)

	// then
	assert.Equal(t, int64(2), due)
	assert.Equal(t, int64(2), added)
	rows := fixture.rows(t)
	assert.Equal(t, "pending", rows[typeFixed.id].Status)
	assert.Nil(t, rows[typeFixed.id].Reason)
	assert.Equal(t, "pending", rows[methodFixed.id].Status)
	assert.Equal(t, "failed", rows[failed.id].Status, "a failed row waits for another coordinate file")
	assert.Equal(t, verdictRevisions{}, fixture.verdictRevisions(t, typeFixed, models.ModelComputationKindRSCC),
		"a row back to pending holds for no revision")
}

func Test_should_queue_a_no_value_model_that_records_no_revision_once(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	model := fixture.model(t, xrayModel())
	fixture.addDue(t)
	now := time.Now().UTC()
	claim := fixture.claimOne(t, now)
	require.NoError(t, fixture.finish(t, claim, models.ModelComputationResult{
		Status: models.ModelComputationStatusNoValue, Reason: "no_usable_data", ModelArtifactID: model.file, FinishedAt: now,
	}))

	// when
	added := fixture.addDue(t)
	later := time.Now().UTC().Add(time.Second)
	again := fixture.claimOne(t, later)
	require.NoError(t, fixture.finish(t, again, noValueResult(again, "no_usable_data", later)))
	addedAfterRecording := fixture.addDue(t)

	// then
	assert.Equal(t, int64(1), added, "a row recorded before the verdict's revisions were kept is scored once more")
	assert.Equal(t, int64(0), addedAfterRecording)
}

func Test_should_queue_a_no_value_model_for_molprobity_again_when_its_type_or_its_entrys_method_is_corrected(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	typeFixed := fixture.multiconformer(t, xrayModel())
	methodFixed := fixture.multiconformer(t, modelSpec{method: "SOLUTION NMR"})
	fixture.addMolProbityDue(t)
	now := time.Now().UTC()
	claims := fixture.claimMolProbity(t, now)
	require.Len(t, claims, 2)
	fixture.finishMolProbity(t, claims[typeFixed.id], noValueResult(claims[typeFixed.id], "multiple_models", now))
	fixture.finishMolProbity(t, claims[methodFixed.id], noValueResult(claims[methodFixed.id], "unsupported_method", now))

	// when: two runs find both models as the job left them
	firstDue, firstAdded := fixture.dueMolProbityCount(t), fixture.addMolProbityDue(t)
	secondDue, secondAdded := fixture.dueMolProbityCount(t), fixture.addMolProbityDue(t)

	// then
	assert.Equal(t, []int64{0, 0, 0, 0}, []int64{firstDue, firstAdded, secondDue, secondAdded})

	// when: the multi-MODEL model is corrected to an Ensemble on the same file, and the NMR entry's
	// method to X-ray
	typeFixed.revisionID = fixture.revision(t, typeFixed, typeFixed.file)
	fixture.setModelType(t, typeFixed, string(models.StructureModelTypeEnsemble))
	fixture.newEntryRevision(t, methodFixed, string(models.StructureMethodXRayCrystallography))
	added := fixture.addMolProbityDue(t)

	// then
	assert.Equal(t, int64(2), added)
	rows := fixture.molProbityRows(t)
	assert.Equal(t, "pending", rows[typeFixed.id].Status)
	assert.Equal(t, "pending", rows[methodFixed.id].Status)
	reclaimed := fixture.claimMolProbity(t, time.Now().UTC().Add(time.Second))
	require.Len(t, reclaimed, 2)
	assert.Equal(t, new(typeFixed.revisionID), reclaimed[typeFixed.id].RevisionID)
	assert.Equal(t, new(string(models.StructureMethodXRayCrystallography)), reclaimed[methodFixed.id].Method)
}

func Test_should_keep_a_claimed_row_pending_when_a_queue_fill_runs_during_its_claim(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	model := fixture.model(t, xrayModel())
	fixture.addDue(t)
	now := time.Now().UTC()
	claim := fixture.claimOne(t, now)

	// when: another pod's run fills the queue while this claim holds the row
	added := fixture.addDue(t)

	// then
	assert.Equal(t, int64(0), added)
	require.NoError(t, fixture.finish(t, claim, noValueResult(claim, "no_usable_data", now)),
		"the claim still holds its row")
	assert.Equal(t, "no_value", fixture.rows(t)[model.id].Status)
}

func Test_should_refuse_a_model_revision_on_a_pending_or_failed_row_and_a_done_row_without_one(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	model := fixture.model(t, xrayModel())
	fixture.addDue(t)
	entryRevision := fixture.activeEntryRevision(t, model)
	update := func(query string, args ...any) error {
		_, err := fixture.sql.Exec(query, args...)
		return err
	}

	// when
	pendingErr := update(`update model_computations set model_revision_id = $1 where model_id = $2`, model.revisionID, model.id)
	failedErr := update(`update model_computations set status = 'failed', reason = 'timeout', finished_at = now(),
	                     model_revision_id = $1 where model_id = $2`, model.revisionID, model.id)
	doneErr := update(`update model_computations set status = 'done', finished_at = now(), entry_revision_id = $1
	                   where model_id = $2`, entryRevision, model.id)
	noValueErr := update(`update model_computations set status = 'no_value', reason = 'no_usable_data', finished_at = now(),
	                      entry_revision_id = $1 where model_id = $2`, entryRevision, model.id)

	// then
	require.ErrorContains(t, pendingErr, "model_computations_finished_check")
	require.ErrorContains(t, failedErr, "model_computations_finished_check")
	require.ErrorContains(t, doneErr, "model_computations_finished_check")
	require.NoError(t, noValueErr, "a no_value row may hold for an entry revision alone")
}

func Test_should_accept_the_reset_of_the_code_before_entry_revision_id_so_a_revert_keeps_the_queue_fill_working(t *testing.T) {
	// given: a no_value row that holds for both revisions
	fixture := newComputationsTestDB(t)
	model := fixture.model(t, xrayModel())
	fixture.addDue(t)
	fixture.exec(t, `update model_computations set status = 'no_value', reason = 'no_usable_data', finished_at = now(),
	                 model_revision_id = $1, entry_revision_id = $2 where model_id = $3`,
		model.revisionID, fixture.activeEntryRevision(t, model), model.id)

	// when: the reset of the code before this column, which leaves entry_revision_id as it is
	_, err := fixture.sql.Exec(`update model_computations
	                            set status = 'pending', reason = null, detail = null, model_revision_id = null,
	                                attempts = 0, finished_at = null, claim_id = null, next_attempt_at = now()
	                            where model_id = $1`, model.id)

	// then
	require.NoError(t, err)
}

func Test_should_queue_a_model_that_is_no_longer_scored_once_to_remove_the_calculators_rscc_from_other_files(t *testing.T) {
	// given: a model whose active revision no longer links the deposited structure factors its
	// rscc's run read; a cryo-EM model with the calculator's rscc from its current files; and a
	// model without deposited structure factors with an upload's rscc
	fixture := newComputationsTestDB(t)
	xray := string(models.StructureMethodXRayCrystallography)
	unlinked := fixture.model(t, modelSpec{method: xray})
	formerData := fixture.artifact(t, models.ArtifactTypeStructureFactors,
		"https://files.rcsb.org/download/"+unlinked.pdbID+"-sf.cif")
	stale := fixture.rsccFrom(t, unlinked, models.ModelRSCCRunName, true, unlinked.file, formerData)
	cryoEM := fixture.model(t, modelSpec{method: string(models.StructureMethodCryoEM), deposited: true})
	fixture.rsccFrom(t, cryoEM, models.ModelRSCCRunName, true, cryoEM.file, cryoEM.data)
	upload := fixture.model(t, modelSpec{method: xray})
	fixture.rsccFrom(t, upload, "model RSCC", false, upload.file, formerData)
	now := time.Now().UTC().Add(time.Second)

	// when
	dueBefore := fixture.dueCount(t)
	added := fixture.addDue(t)
	claim := fixture.claimOne(t, now)

	// then: only the model with the stale rscc is queued, and its claim names the rscc and no data
	assert.Equal(t, int64(1), dueBefore)
	assert.Equal(t, int64(1), added)
	assert.Equal(t, unlinked.id, claim.ModelID)
	assert.Equal(t, &stale, claim.StaleRSCCMetricID)
	assert.Nil(t, claim.DataFile)

	// when: the job removes it in a new revision and records the no_value verdict with it
	removed := fixture.revision(t, unlinked, unlinked.file)
	result := noValueResult(claim, "no_deposited_structure_factors", now)
	result.ModelRevisionID = &removed
	require.NoError(t, fixture.finish(t, claim, result))

	// then: the next fill finds nothing to do
	assert.Equal(t, int64(0), fixture.dueCount(t))
	assert.Equal(t, int64(0), fixture.addDue(t))
}

func Test_should_say_in_the_claim_which_rscc_the_calculator_made_from_other_files_than_the_models(t *testing.T) {
	// given
	fixture := newComputationsTestDB(t)
	stale := fixture.model(t, xrayModel())
	staleRSCC := fixture.metric(t, stale, models.MetricKeyRSCC,
		metricRun{name: models.ModelRSCCRunName, software: pinnedSoftware, input: fixture.oldFile(t), system: true})
	current := fixture.model(t, xrayModel())
	fixture.rsccFrom(t, current, models.ModelRSCCRunName, true, current.file, current.data)
	upload := fixture.model(t, xrayModel())
	fixture.metric(t, upload, models.MetricKeyRSCC,
		metricRun{name: models.ModelRSCCRunName, software: pinnedSoftware, input: fixture.oldFile(t)})
	fixture.addDue(t)

	// when
	claims := byModel(fixture.claimAll(t, time.Now().UTC()))

	// then
	require.Len(t, claims, 2, "the model with a current rscc is not due")
	assert.Equal(t, new(staleRSCC), claims[stale.id].StaleRSCCMetricID)
	assert.Nil(t, claims[upload.id].StaleRSCCMetricID, "an upload's rscc is never the calculator's to remove")
	currentClaims, err := fixture.database.ModelComputations.ClaimModelDue(context.Background(),
		models.ModelComputationKindRSCC, pinnedSoftware, current.id, time.Now().UTC(), time.Hour, 3)
	require.NoError(t, err)
	assert.Empty(t, currentClaims)
}

// rsccFrom links an rscc metric whose run, named name and made by the system user (system) or
// the fixture's user, read inputs with the pinned software.
func (f *computationsTestDB) rsccFrom(t *testing.T, model computationModel, name string, system bool, inputs ...uuid.UUID) uuid.UUID {
	t.Helper()
	runID := uuid.New()
	createdBy := f.userID
	if system {
		createdBy = uuid.MustParse(models.SystemUserID)
	}
	f.exec(t, `insert into runs (id, name, created_by) values ($1, $2, $3)`, runID, name, createdBy)
	for _, input := range inputs {
		f.exec(t, `insert into run_artifacts (run_id, artifact_id, direction) values ($1, $2, 'input')`, runID, input)
	}
	metricID := uuid.New()
	f.exec(t, `insert into metrics (id, key, value, software_name, software_version, run_id)
	           values ($1, 'rscc', 0.9, $2, $3, $4)`, metricID, pinnedSoftware.Name, pinnedSoftware.Version, runID)
	f.exec(t, `insert into model_revision_metrics (model_revision_id, metric_id) values ($1, $2)`,
		model.revisionID, metricID)
	return metricID
}
