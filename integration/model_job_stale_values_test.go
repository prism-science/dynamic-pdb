package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The run names the job's calculators give their runs (models.MolProbityRunName,
// models.ModelRSCCRunName): with the system user, they mark a value as the job's own.
const (
	molProbityRunName = "MolProbity validation (mmtbx)"
	modelRSCCRunName  = "model RSCC (CC_mask)"
	systemUserID      = "00000000-0000-0000-0000-000000000001"
)

// sfWithoutData is a structure-factor file with Miller indices and no amplitudes or intensities:
// the RSCC script reads no data from it.
const sfWithoutData = "data_r1abcsf\n" +
	"_cell.length_a 10.0\n_cell.length_b 10.0\n_cell.length_c 10.0\n" +
	"_cell.angle_alpha 90\n_cell.angle_beta 90\n_cell.angle_gamma 90\n" +
	"_symmetry.space_group_name_H-M 'P 1'\n" +
	"loop_\n_refln.index_h\n_refln.index_k\n_refln.index_l\n1 0 0\n0 1 0\n0 0 1\n"

func Test_should_remove_the_jobs_own_values_from_earlier_files_and_score_no_value_models_again_after_a_correction_when_the_model_rscc_job_runs(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if os.Getenv(integrationRunEnv) != "1" {
		t.Skip("set " + integrationRunEnv + "=1 to run integration tests")
	}

	// given: the mmtbx job image and a schema of the job's own (it queues every due model)
	root := repoRoot(t)
	image := buildMMTBXJobImage(t, root)
	jobBinaryPath := buildModelRSCCJob(t, root)
	database, schemaEnv := setupMigratedSchema(t, root)
	auth := seedUserAndIssueToken(t, database)
	s3 := newS3Stub(t)
	defer s3.Close()
	seed := &archiveSeed{
		t: t, database: database, s3: s3, userID: auth.UserID,
		clock: time.Now().UTC().Add(-time.Hour), content: map[uuid.UUID]string{},
	}
	fixture4QO4 := filepath.Join(root, "backend", "mmtbx", "scripts", "tests", "data", "4qo4.pdb")
	modelText := mmCIFFromPDB(t, image, fixture4QO4)
	ensembleText := ensembleMMCIFFromPDB(t, image, fixture4QO4, 3)
	pdbID := func() string { return strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:4]) }
	multiconformer := map[string]any{"model_type": "Multiconformer"}

	// given: a Multiconformer model whose MolProbity score and clashscore the job made from its
	// earlier file, now on a file with three MODEL records, which a Multiconformer model cannot be
	// scored from
	xray := seed.entry(map[string]any{"method": "X-ray crystallography", "external_refs": map[string]any{"pdb": pdbID()}})
	earlierFile := seed.file("seed", "model.cif", "model", "L0", "upload", "", modelText)
	retyped := seed.model(xray, 1, multiconformer, earlierFile, nil, nil, nil)
	ownMolProbity := seed.ownRun(molProbityRunName, earlierFile)
	ensembleFile := seed.file("seed", "ensemble.cif", "model", "L0", "upload", "", ensembleText)
	seed.newModelRevision(retyped, 2, multiconformer, ensembleFile, nil,
		ownValues{run: ownMolProbity, values: map[string]float64{"molprobity_score": 2.1, "clashscore": 12.5}})

	// given: a helix due for both calculators, whose rscc and clashscore the job made from its
	// earlier coordinate and structure-factor files, now on new ones; the new structure-factor
	// file has no data
	helixText, helixData := syntheticModelAndData(t, image)
	helixPDBID := pdbID()
	helixEntry := seed.entry(map[string]any{"method": "X-ray crystallography", "external_refs": map[string]any{"pdb": helixPDBID}})
	sfURL := "https://files.rcsb.org/download/" + helixPDBID + "-sf.cif"
	earlierHelix := seed.file("seed", "helix.cif", "model", "L0", "upload", "", helixText)
	earlierData := seed.file("seed", helixPDBID+"-sf.cif", "structure_factors", "L0", "copied", sfURL, helixData)
	helix := seed.model(helixEntry, 1, multiconformer, earlierHelix, []uuid.UUID{earlierData}, nil, nil)
	ownRSCC := seed.ownRun(modelRSCCRunName, earlierHelix, earlierData)
	ownClashscore := seed.ownRun(molProbityRunName, earlierHelix)
	helixFile := seed.file("seed", "helix.cif", "model", "L0", "upload", "", helixText)
	emptyData := seed.file("seed", helixPDBID+"-sf.cif", "structure_factors", "L0", "copied", sfURL, sfWithoutData)
	seed.newModelRevision(helix, 2, multiconformer, helixFile, []uuid.UUID{emptyData},
		ownValues{run: ownRSCC, values: map[string]float64{"rscc": 0.81}},
		ownValues{run: ownClashscore, values: map[string]float64{"clashscore": 3.2}})

	// given: a second helix whose new revision no longer links the deposited structure factors its
	// rscc's run read: it is no longer scored for the RSCC
	unlinkedFile := seed.file("seed", "helix.cif", "model", "L0", "upload", "", helixText)
	unlinked := seed.model(helixEntry, 2, multiconformer, unlinkedFile, []uuid.UUID{earlierData}, nil, nil)
	unlinkedRSCC := seed.ownRun(modelRSCCRunName, unlinkedFile, earlierData)
	seed.newModelRevision(unlinked, 2, multiconformer, unlinkedFile, nil,
		ownValues{run: unlinkedRSCC, values: map[string]float64{"rscc": 0.79}})

	// given: a model of an entry whose structure method MolProbity has no hydrogen positions for
	nmrPDBID := pdbID()
	nmr := seed.entry(map[string]any{"method": "SOLUTION NMR", "external_refs": map[string]any{"pdb": nmrPDBID}})
	misfiled := seed.model(nmr, 1, multiconformer,
		seed.file("seed", "model.cif", "model", "L0", "upload", "", modelText), nil, nil, nil)

	// when: the job runs twice
	jobEnv := append([]string{molProbityOn}, schemaEnv...)
	first := runModelRSCCJob(t, root, jobBinaryPath, image, s3.URL(), jobEnv)
	second := runModelRSCCJob(t, root, jobBinaryPath, image, s3.URL(), jobEnv)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("first run:\n%s\nsecond run:\n%s", first, second)
		}
	})

	// then: the retyped model's stale values are gone in a new revision, with no run, and its
	// no_value row holds for that revision and the entry's
	assert.Contains(t, first, "model rscc job started models_queued=2 ")
	assert.Contains(t, first, "molprobity job started models_queued=4 ")
	retypedRow := computationOf(t, database, retyped.id, "molprobity")
	assert.Equal(t, "no_value", retypedRow.status)
	assert.Equal(t, "multiple_models", retypedRow.reason)
	removed := activeRevision(t, database, retyped.id)
	assert.Equal(t, &removed, retypedRow.modelRevision, "the row holds for the revision without the stale values")
	assert.Equal(t, new(activeEntryRevision(t, database, xray)), retypedRow.entryRevision)
	assert.Equal(t, 3, revisionNumberOf(t, database, removed))
	assert.Equal(t, "Removed MolProbity score and clashscore computed from earlier files "+
		"(no value from the current ones: multiple_models)", changeSummaryOf(t, database, removed))
	assert.Empty(t, heldKeys(t, database, removed))
	assert.Equal(t, []string{ownMolProbity.String()}, runsOf(t, database, removed),
		"the removal adds no run and keeps the earlier one's link")

	// then: the helix's new revision recomputed its clashscore and dropped its stale rscc
	helixWritten := writtenRevision(t, database, helix.id, "molprobity")
	assert.Equal(t, 3, revisionNumberOf(t, database, helixWritten))
	assert.Equal(t, "Removed whole-model RSCC (CC_mask) computed from earlier files "+
		"(no value from the current ones: data_file_unreadable); "+
		"recomputed clashscore with cctbx 2026.10 (Reduce and Probe, electron hydrogen positions)",
		changeSummaryOf(t, database, helixWritten))
	assert.Equal(t, []string{"clashscore"}, heldKeys(t, database, helixWritten))
	clashscore := metricOf(t, database, helixWritten, "clashscore")
	assert.Equal(t, []string{helixFile.String()}, textRows(t, database,
		`select artifact_id::text from run_artifacts where run_id = $1 and direction = 'input'`, clashscore.runID))
	helixRow := computationOf(t, database, helix.id, "model_rscc")
	assert.Equal(t, "no_value", helixRow.status)
	assert.Equal(t, "data_file_unreadable", helixRow.reason)
	assert.Equal(t, &helixWritten, helixRow.modelRevision)

	// then: the helix without its deposited structure factors was queued only to drop its rscc,
	// in the revision that adds its clashscore
	unlinkedWritten := writtenRevision(t, database, unlinked.id, "molprobity")
	assert.Equal(t, "Removed whole-model RSCC (CC_mask) computed from earlier files "+
		"(no value from the current ones: no_deposited_structure_factors); "+
		"added clashscore with cctbx 2026.10 (Reduce and Probe, electron hydrogen positions)",
		changeSummaryOf(t, database, unlinkedWritten))
	assert.Equal(t, []string{"clashscore"}, heldKeys(t, database, unlinkedWritten))
	unlinkedRow := computationOf(t, database, unlinked.id, "model_rscc")
	assert.Equal(t, "no_value", unlinkedRow.status)
	assert.Equal(t, "no_deposited_structure_factors", unlinkedRow.reason)
	assert.Equal(t, &unlinkedWritten, unlinkedRow.modelRevision)

	// then: the NMR model got no value and no revision; its row holds for both active revisions
	misfiledRow := computationOf(t, database, misfiled.id, "molprobity")
	assert.Equal(t, "no_value", misfiledRow.status)
	assert.Equal(t, "unsupported_method", misfiledRow.reason)
	assert.Equal(t, &misfiled.revisionID, misfiledRow.modelRevision)
	assert.Equal(t, new(activeEntryRevision(t, database, nmr)), misfiledRow.entryRevision)

	// then: the second run finds nothing to do: no_value rows stay while their revisions are active
	assert.Contains(t, second, "model rscc job started models_queued=0 ")
	assert.Contains(t, second, "molprobity job started models_queued=0 ")

	// when: a curator types the retyped model an Ensemble on the same file and corrects the NMR
	// entry's method to X-ray, then the job runs again
	seed.newModelRevision(retyped, 4, map[string]any{"model_type": "Ensemble"}, ensembleFile, nil)
	correctedEntry := seed.newEntryRevision(nmr,
		map[string]any{"method": "X-ray crystallography", "external_refs": map[string]any{"pdb": nmrPDBID}})
	third := runModelRSCCJob(t, root, jobBinaryPath, image, s3.URL(), jobEnv)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("third run:\n%s", third)
		}
	})

	// then: both models are scored again and get their values
	assert.Contains(t, third, "model rscc job started models_queued=0 ")
	assert.Contains(t, third, "molprobity job started models_queued=2 ")
	ensembleRevision := writtenRevision(t, database, retyped.id, "molprobity")
	assert.Equal(t, "Added MolProbity score and clashscore with cctbx 2026.10 "+
		"(Reduce and Probe, electron hydrogen positions; mean over 3 members, equal weights)",
		changeSummaryOf(t, database, ensembleRevision))
	assert.InDelta(t, molProbity4QO4Score, metricOf(t, database, ensembleRevision, "molprobity_score").value, 1e-9)
	correctedRevision := writtenRevision(t, database, misfiled.id, "molprobity")
	assert.Equal(t, "Added MolProbity score and clashscore with cctbx 2026.10 "+
		"(Reduce and Probe, electron hydrogen positions)", changeSummaryOf(t, database, correctedRevision))
	assert.InDelta(t, molProbity4QO4Clashscore, metricOf(t, database, correctedRevision, "clashscore").value, 1e-9)
	assert.Equal(t, &correctedEntry, computationOf(t, database, misfiled.id, "molprobity").entryRevision)
}

// ownRun stores a run of the job's: named name, by the system user, with inputs.
func (a *archiveSeed) ownRun(name string, inputs ...uuid.UUID) uuid.UUID {
	a.t.Helper()
	runID := uuid.New()
	a.exec(`insert into runs (id, name, software_name, software_version, created_by) values ($1, $2, 'cctbx', '2026.10', $3)`,
		runID, name, systemUserID)
	for _, input := range inputs {
		a.exec(`insert into run_artifacts (run_id, artifact_id, direction) values ($1, $2, 'input')`, runID, input)
	}
	return runID
}

// ownValues are values one of the job's runs made.
type ownValues struct {
	run    uuid.UUID
	values map[string]float64
}

// newModelRevision publishes revision number of the model with metadata, its coordinate file
// primary, files, and the runs and values held: an edit that keeps the earlier revision's runs and
// values but changes its files. Runs and values are linked before publishing, as the API does.
func (a *archiveSeed) newModelRevision(
	model archiveModel,
	number int,
	metadata map[string]any,
	primary uuid.UUID,
	files []uuid.UUID,
	held ...ownValues,
) {
	a.t.Helper()
	revisionID := uuid.New()
	now := a.tick()
	a.exec(`insert into model_revisions (id, model_id, primary_artifact_id, revision_number, state, model_state,
	                                     title, metadata, created_by, created_at, updated_at, published_at)
	        values ($1, $2, $3, $4, 'pending', 'active', 'archive model', $5, $6, $7, $7, $7)`,
		revisionID, model.id, primary, number, jsonForArchiveTest(a.t, metadata), a.userID, now)
	for _, file := range append([]uuid.UUID{primary}, files...) {
		a.exec(`insert into model_revision_artifacts (model_revision_id, artifact_id) values ($1, $2)`, revisionID, file)
	}
	for _, own := range held {
		a.exec(`insert into model_revision_runs (model_revision_id, run_id) values ($1, $2)`, revisionID, own.run)
		for key, value := range own.values {
			metricID := uuid.New()
			a.exec(`insert into metrics (id, key, value, software_name, software_version, run_id)
			        values ($1, $2, $3, 'cctbx', '2026.10', $4)`, metricID, key, value, own.run)
			a.exec(`insert into model_revision_metrics (model_revision_id, metric_id) values ($1, $2)`, revisionID, metricID)
		}
	}
	a.exec(`update model_revisions set state = 'archived' where model_id = $1 and state = 'active'`, model.id)
	a.exec(`update model_revisions set state = 'active' where id = $1`, revisionID)
}

// newEntryRevision publishes a new revision of the entry with metadata, as an approved edit does,
// and returns its id. The entry's models keep their revisions.
func (a *archiveSeed) newEntryRevision(entryID string, metadata map[string]any) uuid.UUID {
	a.t.Helper()
	revisionID := uuid.New()
	now := a.tick()
	a.exec(`update entry_revisions set state = 'archived' where entry_id = $1 and state = 'active'`, entryID)
	a.exec(`insert into entry_revisions (id, entry_id, revision_number, state, entry_state, published_at, title,
	                                     metadata, created_by, created_at, updated_at)
	        values ($1, $2, (select max(revision_number) + 1 from entry_revisions where entry_id = $2),
	                'active', 'active', $3, 'archive entry', $4, $5, $3, $3)`,
		revisionID, entryID, now, jsonForArchiveTest(a.t, metadata), a.userID)
	return revisionID
}

// storedComputation is a model_computations row's verdict.
type storedComputation struct {
	status        string
	reason        string
	modelRevision *uuid.UUID
	entryRevision *uuid.UUID
}

func computationOf(t *testing.T, database integrationDB, modelID string, kind string) storedComputation {
	t.Helper()
	var row storedComputation
	var reason *string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select status, reason, model_revision_id, entry_revision_id from model_computations
		 where model_id = $1 and kind = $2`, modelID, kind).
		Scan(&row.status, &reason, &row.modelRevision, &row.entryRevision))
	if reason != nil {
		row.reason = *reason
	}
	return row
}

func activeRevision(t *testing.T, database integrationDB, modelID string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select id from model_revisions where model_id = $1 and state = 'active'`, modelID).Scan(&id))
	return id
}

func activeEntryRevision(t *testing.T, database integrationDB, entryID string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select id from entry_revisions where entry_id = $1 and state = 'active'`, entryID).Scan(&id))
	return id
}

// heldKeys are the keys of the metrics the model revision holds, sorted.
func heldKeys(t *testing.T, database integrationDB, revisionID uuid.UUID) []string {
	t.Helper()
	return textRows(t, database,
		`select metrics.key from model_revision_metrics held join metrics on metrics.id = held.metric_id
		 where held.model_revision_id = $1 order by metrics.key`, revisionID)
}

// runsOf are the ids of the runs the model revision links, sorted.
func runsOf(t *testing.T, database integrationDB, revisionID uuid.UUID) []string {
	t.Helper()
	return textRows(t, database,
		`select run_id::text from model_revision_runs where model_revision_id = $1 order by run_id`, revisionID)
}
