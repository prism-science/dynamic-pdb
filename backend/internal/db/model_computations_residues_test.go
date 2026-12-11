package db_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
)

// residueSet gives file a residue value set of producer, made by run: its software, and the files
// it read. Every set of these tests has the same read_at and no residues, unless residueSetOf says.
func (f *computationsTestDB) residueSet(t *testing.T, file uuid.UUID, producer residuevalues.Producer, run rsccRun) {
	t.Helper()
	f.residueSetOf(t, file, producer, run, setRead, 0)
}

// setRead is the read_at of residueSet's sets.
var setRead = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

// residueSetOf is residueSet with the set's read_at and its count of residues.
func (f *computationsTestDB) residueSetOf(
	t *testing.T, file uuid.UUID, producer residuevalues.Producer, run rsccRun, readAt time.Time, residues int,
) {
	t.Helper()
	runID := uuid.New()
	f.exec(t, `insert into runs (id, name, software_name, software_version, created_by) values ($1, 'run', $2, $3, $4)`,
		runID, run.software.Name, run.software.Version, f.userID)
	for _, input := range run.inputs {
		f.exec(t, `insert into run_artifacts (run_id, artifact_id, direction) values ($1, $2, 'input')`, runID, input)
	}
	data, err := residuevalues.Encode(nil)
	require.NoError(t, err)
	f.exec(t, `insert into residue_value_sets (artifact_id, producer, run_id, rules_version, read_at, residues,
	                                           conformer_rows, unnumbered_residues, data)
	           values ($1, $2, $3, '1', $4, $5, 0, 0, $6)`, file, string(producer), runID, readAt, residues, data)
}

// coordinateRun is a coordinate read of model's file.
func coordinateRun(model computationModel) rsccRun {
	return rsccRun{
		software: models.ComputationSoftware{Name: "dynamic-pdb cif reader", Version: "1.3.0"},
		inputs:   []uuid.UUID{model.file},
	}
}

// residueRows gives the model's coordinate file the coordinate read's residue rows.
func (f *computationsTestDB) residueRows(t *testing.T, model computationModel) {
	t.Helper()
	f.residueSet(t, model.file, residuevalues.ProducerCoordinateRead, coordinateRun(model))
}

func Test_should_queue_a_model_with_a_current_value_when_its_file_has_residue_rows_and_no_current_per_residue_rscc(t *testing.T) {
	// given: models with a current whole-model rscc, whose files differ in their per-residue rscc.
	fixture := newComputationsTestDB(t)
	withoutSet := fixture.model(t, xrayModel())
	withCurrentSet := fixture.model(t, xrayModel())
	withOtherVersionSet := fixture.model(t, xrayModel())
	withSetOfOtherData := fixture.model(t, xrayModel())
	withSetOfOtherFile := fixture.model(t, xrayModel())
	withoutRows := fixture.model(t, xrayModel())
	for _, model := range []computationModel{withoutSet, withCurrentSet, withOtherVersionSet, withSetOfOtherData, withSetOfOtherFile, withoutRows} {
		fixture.rscc(t, model, currentRun(model))
	}
	for _, model := range []computationModel{withoutSet, withCurrentSet, withOtherVersionSet, withSetOfOtherData, withSetOfOtherFile} {
		fixture.residueRows(t, model)
	}
	fixture.residueSet(t, withCurrentSet.file, residuevalues.ProducerRSCC, currentRun(withCurrentSet))
	fixture.residueSet(t, withOtherVersionSet.file, residuevalues.ProducerRSCC, rsccRun{
		software: models.ComputationSoftware{Name: "cctbx", Version: "2025.4"},
		inputs:   []uuid.UUID{withOtherVersionSet.file, withOtherVersionSet.data},
	})
	otherData := fixture.artifact(t, models.ArtifactTypeStructureFactors, "https://files.rcsb.org/download/other-sf.cif")
	fixture.residueSet(t, withSetOfOtherData.file, residuevalues.ProducerRSCC, rsccRun{
		software: pinnedSoftware, inputs: []uuid.UUID{withSetOfOtherData.file, otherData},
	})
	otherFile := fixture.artifact(t, models.ArtifactTypeModel, "https://files.rcsb.org/download/other.cif")
	fixture.residueSet(t, withSetOfOtherFile.file, residuevalues.ProducerRSCC, rsccRun{
		software: pinnedSoftware, inputs: []uuid.UUID{otherFile, withSetOfOtherFile.data},
	})

	// when
	dueBefore := fixture.dueCount(t)
	added := fixture.addDue(t)

	// then: a file without residue rows waits for its coordinate read; a set of the pinned software
	// that read the file is enough, whatever data it read (a file two models share with other data
	// would otherwise be scored for each in turn; the current whole-model value says the data are
	// the revision's).
	assert.Equal(t, int64(3), dueBefore)
	assert.Equal(t, int64(3), added)
	assert.ElementsMatch(t, []string{withoutSet.id, withOtherVersionSet.id, withSetOfOtherFile.id}, keys(fixture.rows(t)))
}

func Test_should_score_a_done_model_once_more_when_its_file_gets_residue_rows_and_not_again_once_its_set_is_stored(t *testing.T) {
	// given: a model the job scored before its file had residue rows.
	fixture := newComputationsTestDB(t)
	model := fixture.model(t, xrayModel())
	fixture.addDue(t)
	now := time.Now().UTC()
	require.NoError(t, fixture.finish(t, fixture.claimOne(t, now), doneResult(model, now)))
	metric := fixture.rscc(t, model, currentRun(model))
	require.Equal(t, int64(0), fixture.addDue(t))

	// when: the coordinate read stores the file's residue rows
	fixture.residueRows(t, model)
	requeued := fixture.addDue(t)
	claim := fixture.claimOne(t, time.Now().UTC())

	// then: the row goes back to pending, and the claim says why and what the value is
	assert.Equal(t, int64(1), requeued)
	assert.True(t, claim.ResidueRSCCDue)
	assert.Equal(t, new(metric), claim.CurrentRSCCMetricID)
	assert.Equal(t, new(0.9), claim.CurrentRSCCValue)
	assert.False(t, claim.Rescore)

	// when: the job stores the file's per-residue rscc and finishes the row
	fixture.residueSet(t, model.file, residuevalues.ProducerRSCC, currentRun(model))
	require.NoError(t, fixture.finish(t, claim, doneResult(model, now)))

	// then
	assert.Equal(t, int64(0), fixture.addDue(t))
}

func Test_should_say_in_the_claim_that_no_per_residue_rscc_is_due_when_the_file_has_no_residue_rows_or_a_current_set(t *testing.T) {
	// given: two queued models without a value; one file has residue rows and a current set.
	fixture := newComputationsTestDB(t)
	withoutRows := fixture.model(t, xrayModel())
	withCurrentSet := fixture.model(t, xrayModel())
	fixture.residueRows(t, withCurrentSet)
	fixture.residueSet(t, withCurrentSet.file, residuevalues.ProducerRSCC, currentRun(withCurrentSet))
	fixture.addDue(t)

	// when
	claims := byModel(fixture.claimAll(t, time.Now().UTC()))

	// then
	require.Len(t, claims, 2)
	assert.False(t, claims[withoutRows.id].ResidueRSCCDue)
	assert.False(t, claims[withCurrentSet.id].ResidueRSCCDue)
	assert.Nil(t, claims[withoutRows.id].CurrentRSCCValue)
}

func Test_should_queue_a_model_once_more_when_its_file_is_read_again_with_residues_its_set_has_no_value_for(t *testing.T) {
	// given: models with a current value and a per-residue set matched to a read of 3 residues;
	// their files were then read again, one with more rows, one with the same rows. A third set was
	// matched to the current read, which has a residue the script gave no value.
	fixture := newComputationsTestDB(t)
	moreRows := fixture.model(t, xrayModel())
	sameRows := fixture.model(t, xrayModel())
	matchedToCurrent := fixture.model(t, xrayModel())
	reread := setRead.Add(time.Hour)
	for model, read := range map[computationModel]struct {
		at       time.Time
		residues int
	}{moreRows: {reread, 4}, sameRows: {reread, 3}, matchedToCurrent: {setRead, 4}} {
		fixture.rscc(t, model, currentRun(model))
		fixture.residueSetOf(t, model.file, residuevalues.ProducerCoordinateRead, coordinateRun(model), read.at, read.residues)
		fixture.residueSetOf(t, model.file, residuevalues.ProducerRSCC, currentRun(model), setRead, 3)
	}

	// when
	added := fixture.addDue(t)

	// then: only the file whose new read has residues the set lacks is scored again; a set matched
	// to the current read is current, so a residue the script cannot score is not retried forever.
	assert.Equal(t, int64(1), added)
	assert.ElementsMatch(t, []string{moreRows.id}, keys(fixture.rows(t)))
}
