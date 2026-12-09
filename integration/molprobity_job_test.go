package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The values molprobity.py gives PDB entry 4QO4 (its test fixture) with electron-cloud hydrogens:
// the clashscore is wwPDB's own.
const (
	molProbity4QO4Clashscore = 16.01537475976938
	molProbity4QO4Score      = 2.3755074737192965
	// archiveClashscore and depositorClashscore are values from elsewhere that the job never
	// replaces.
	archiveClashscore   = 16.07
	depositorClashscore = 9.5
)

// molProbityOn switches the model-rscc job's MolProbity calculator on.
const molProbityOn = "DYNAMIC_PDB_MOLPROBITY_ENABLED=true"

func Test_should_add_molprobity_scores_and_missing_clashscores_and_keep_other_values_when_the_model_rscc_job_runs_with_molprobity_on(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if os.Getenv(integrationRunEnv) != "1" {
		t.Skip("set " + integrationRunEnv + "=1 to run integration tests")
	}

	// given: the mmtbx job image; X-ray models of 4QO4 (two Deposited, one with an archive
	// clashscore, two Multiconformer, one with a depositor's clashscore, an Ensemble of three 4QO4
	// members) and a neutron one; and a Multiconformer synthetic helix with its entry's deposited
	// structure factors, due for the RSCC too
	root := repoRoot(t)
	image := buildMMTBXJobImage(t, root)
	backendBinaryPath := buildBackend(t, root)
	jobBinaryPath := buildModelRSCCJob(t, root)
	// The job queues every due model, so it runs in a schema of its own.
	database, schemaEnv := setupMigratedSchema(t, root)
	auth := seedUserAndIssueToken(t, database)
	s3 := newS3Stub(t)
	defer s3.Close()
	backend := startBackendWithEnv(t, root, backendBinaryPath, s3.URL(), schemaEnv)

	fixture4QO4 := filepath.Join(root, "backend", "mmtbx", "scripts", "tests", "data", "4qo4.pdb")
	modelText := mmCIFFromPDB(t, image, fixture4QO4)
	ensembleText := ensembleMMCIFFromPDB(t, image, fixture4QO4, 3)
	seed := &archiveSeed{
		t: t, database: database, s3: s3, userID: auth.UserID,
		clock: time.Now().UTC().Add(-time.Hour), content: map[uuid.UUID]string{},
	}
	pdbID := func() string { return strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:4]) }
	xray := seed.entry(map[string]any{"method": "X-ray crystallography", "external_refs": map[string]any{"pdb": pdbID()}})
	neutron := seed.entry(map[string]any{"method": "NEUTRON DIFFRACTION", "external_refs": map[string]any{"pdb": pdbID()}})
	modelFile := func() uuid.UUID { return seed.file("seed", "model.cif", "model", "L0", "upload", "", modelText) }
	deposited := map[string]any{"model_type": "Deposited"}
	multiconformer := map[string]any{"model_type": "Multiconformer"}
	// computed is a model the seed made with a run from its own file, as uploads of computed
	// models have.
	computed := func(entryID string, number int, file uuid.UUID, files ...uuid.UUID) archiveModel {
		return seed.model(entryID, number, multiconformer, file, files, []uuid.UUID{file}, []uuid.UUID{file})
	}
	depositedModel := seed.model(xray, 1, deposited, modelFile(), nil, nil, nil)
	withArchive := seed.model(xray, 2, deposited, modelFile(), nil, nil, nil)
	archiveMetric := uuid.New()
	seed.exec(`insert into metrics (id, key, value) values ($1, 'clashscore', $2)`, archiveMetric, archiveClashscore)
	seed.exec(`insert into model_revision_metrics (model_revision_id, metric_id) values ($1, $2)`,
		withArchive.revisionID, archiveMetric)
	ensembleFile := seed.file("seed", "ensemble.cif", "model", "L0", "upload", "", ensembleText)
	ensemble := seed.model(xray, 3, map[string]any{"model_type": "Ensemble"}, ensembleFile,
		nil, []uuid.UUID{ensembleFile}, []uuid.UUID{ensembleFile})
	scored := computed(xray, 4, modelFile())
	withDepositor := computed(xray, 5, modelFile())
	depositorMetric := uuid.New()
	seed.exec(`insert into metrics (id, key, value) values ($1, 'clashscore', $2)`, depositorMetric, depositorClashscore)
	seed.exec(`insert into model_revision_metrics (model_revision_id, metric_id) values ($1, $2)`,
		withDepositor.revisionID, depositorMetric)
	nuclear := computed(neutron, 1, modelFile())
	helixText, helixData := syntheticModelAndData(t, image)
	helixPDBID := pdbID()
	helixEntry := seed.entry(map[string]any{"method": "X-ray crystallography", "external_refs": map[string]any{"pdb": helixPDBID}})
	helixFile := seed.file("seed", "helix.cif", "model", "L0", "upload", "", helixText)
	helixDataFile := seed.file("seed", helixPDBID+"-sf.cif", "structure_factors", "L0", "copied",
		"https://files.rcsb.org/download/"+helixPDBID+"-sf.cif", helixData)
	both := computed(helixEntry, 1, helixFile, helixDataFile)

	// when: a dry run of the image's own binary, then two runs whose scripts run in the image
	dryRun := runInImageWithEnv(t, image, []string{schemaEnv[0], molProbityOn}, "/app/model-rscc-job")
	jobEnv := append([]string{molProbityOn}, schemaEnv...)
	output := runModelRSCCJob(t, root, jobBinaryPath, image, s3.URL(), jobEnv)
	again := runModelRSCCJob(t, root, jobBinaryPath, image, s3.URL(), jobEnv)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("dry run:\n%s\nfirst run:\n%s\nsecond run:\n%s", dryRun, output, again)
		}
	})

	// then: the dry run counted without writing, and the second run found nothing to do
	assert.Contains(t, dryRun, "model rscc dry run models_to_queue=1 ")
	assert.Contains(t, dryRun, "molprobity dry run models_to_queue=7 ")
	assert.Contains(t, output, "molprobity job finished")
	assert.Contains(t, again, "model rscc job started models_queued=0 ")
	assert.Contains(t, again, "molprobity job started models_queued=0 ",
		"the job keeps the values it computed from the current files")

	// then: the Multiconformer model has a new active revision with the run, its report and both
	// values
	scoredRevision := writtenRevision(t, database, scored.id, "molprobity")
	assert.Equal(t,
		"Added MolProbity score and clashscore with cctbx 2026.10 (Reduce and Probe, electron hydrogen positions)",
		changeSummaryOf(t, database, scoredRevision))
	score := metricOf(t, database, scoredRevision, "molprobity_score")
	clashscore := metricOf(t, database, scoredRevision, "clashscore")
	assert.InDelta(t, molProbity4QO4Score, score.value, 1e-9)
	assert.InDelta(t, molProbity4QO4Clashscore, clashscore.value, 1e-9)
	assert.Equal(t, score.runID, clashscore.runID, "one run made both values")
	assert.Equal(t, "cctbx", score.software)
	assert.Equal(t, "2026.10", score.version)
	assert.Equal(t, "MolProbity validation (mmtbx)", runNameOf(t, database, score.runID))
	inputs := textRows(t, database,
		`select artifact_id::text from run_artifacts where run_id = $1 and direction = 'input'`, score.runID)
	assert.Equal(t, []string{seededPrimaryFile(t, database, scored.revisionID)}, inputs)
	assert.Contains(t, string(reportOf(t, database, s3, score.runID)), `"rotamer_outliers_percent"`)

	// then: the archive models get only the MolProbity score: their clashscore is the archive
	// sync's, kept where they have one
	for _, model := range []archiveModel{depositedModel, withArchive} {
		revision := writtenRevision(t, database, model.id, "molprobity")
		assert.Equal(t,
			"Added MolProbity score with cctbx 2026.10 (Reduce and Probe, electron hydrogen positions)",
			changeSummaryOf(t, database, revision))
		assert.InDelta(t, molProbity4QO4Score, metricOf(t, database, revision, "molprobity_score").value, 1e-9)
		assert.Empty(t, textRows(t, database,
			`select metrics.id::text from model_revision_metrics held join metrics on metrics.id = held.metric_id
			 where held.model_revision_id = $1 and metrics.key = 'clashscore' and metrics.run_id is not null`, revision))
	}
	kept := metricOf(t, database, writtenRevision(t, database, withArchive.id, "molprobity"), "clashscore")
	assert.Equal(t, archiveMetric, kept.id)
	assert.InDelta(t, archiveClashscore, kept.value, 0)

	// then: a depositor's clashscore on a Multiconformer model is kept; only the score is added
	depositorRevision := writtenRevision(t, database, withDepositor.id, "molprobity")
	assert.Equal(t,
		"Added MolProbity score with cctbx 2026.10 (Reduce and Probe, electron hydrogen positions)",
		changeSummaryOf(t, database, depositorRevision))
	assert.InDelta(t, molProbity4QO4Score, metricOf(t, database, depositorRevision, "molprobity_score").value, 1e-9)
	keptDepositor := metricOf(t, database, depositorRevision, "clashscore")
	assert.Equal(t, depositorMetric, keptDepositor.id)
	assert.InDelta(t, depositorClashscore, keptDepositor.value, 0)

	// then: the neutron model's hydrogens are at nuclear positions, recorded with the run
	nuclearRevision := writtenRevision(t, database, nuclear.id, "molprobity")
	nuclearScore := metricOf(t, database, nuclearRevision, "molprobity_score")
	var positions string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select parameters ->> 'hydrogen_positions' from runs where id = $1`, nuclearScore.runID).Scan(&positions))
	assert.Equal(t, "nuclear", positions)
	assert.Greater(t, nuclearScore.value, molProbity4QO4Score, "longer X-H bonds give more clashes")

	// then: the helix, due for both, got one revision with both runs: its RSCC, and a clashscore
	// but no MolProbity score (it has no side chains)
	bothRevision := writtenRevision(t, database, both.id, "molprobity")
	assert.Equal(t, bothRevision, writtenRevision(t, database, both.id, "model_rscc"))
	assert.Equal(t, 2, revisionNumberOf(t, database, bothRevision), "one new revision for both kinds")
	assert.Equal(t, "Added whole-model RSCC (CC_mask) computed with cctbx 2026.10; "+
		"added clashscore with cctbx 2026.10 (Reduce and Probe, electron hydrogen positions)",
		changeSummaryOf(t, database, bothRevision))
	assert.Equal(t, "model RSCC (CC_mask)", runNameOf(t, database, metricOf(t, database, bothRevision, "rscc").runID))
	assert.Equal(t, "MolProbity validation (mmtbx)",
		runNameOf(t, database, metricOf(t, database, bothRevision, "clashscore").runID))
	var detail string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select detail from model_computations where model_id = $1 and kind = 'molprobity'`, both.id).Scan(&detail))
	assert.Equal(t, "molprobity_score: no_rotamer_residues", detail)

	// then: the Ensemble's values are its members' means with equal weights. Each member is 4QO4,
	// written at occupancy 1/3 and scored at 1, so the means are 4QO4's own values; the run states
	// the weighting, and its report holds each member's values by PDB model number with the spread.
	ensembleRevision := writtenRevision(t, database, ensemble.id, "molprobity")
	assert.Equal(t, "Added MolProbity score and clashscore with cctbx 2026.10 "+
		"(Reduce and Probe, electron hydrogen positions; mean over 3 members, equal weights)",
		changeSummaryOf(t, database, ensembleRevision))
	ensembleScore := metricOf(t, database, ensembleRevision, "molprobity_score")
	assert.InDelta(t, molProbity4QO4Score, ensembleScore.value, 1e-9)
	assert.InDelta(t, molProbity4QO4Clashscore, metricOf(t, database, ensembleRevision, "clashscore").value, 1e-9)
	var aggregation string
	var members int
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select parameters -> 'ensemble' ->> 'aggregation', (parameters -> 'ensemble' ->> 'members')::int
		 from runs where id = $1`, ensembleScore.runID).Scan(&aggregation, &members))
	assert.Equal(t, "mean over 3 members, equal weights", aggregation)
	assert.Equal(t, 3, members)
	var ensembleReport struct {
		Members map[string]struct {
			Values struct {
				Clashscore float64 `json:"clashscore"`
			} `json:"values"`
		} `json:"members"`
		Spread map[string]struct {
			SD float64 `json:"sd"`
		} `json:"spread"`
	}
	require.NoError(t, json.Unmarshal(reportOf(t, database, s3, ensembleScore.runID), &ensembleReport))
	require.Len(t, ensembleReport.Members, 3)
	for _, number := range []string{"1", "2", "3"} {
		assert.InDelta(t, molProbity4QO4Clashscore, ensembleReport.Members[number].Values.Clashscore, 1e-9)
	}
	assert.InDelta(t, 0, ensembleReport.Spread["clashscore"].SD, 1e-9)

	// then: the model search finds the new values, and a model that cannot have a score stays
	// missing one
	missing := searchModelIDs(t, backend.URL, auth.AccessToken, "/v1/models?metric_missing=molprobity_score")
	assert.Contains(t, missing, both.id)
	assert.NotContains(t, missing, ensemble.id)
	assert.NotContains(t, missing, scored.id)
	assert.Contains(t, searchModelIDs(t, backend.URL, auth.AccessToken, "/v1/models?clashscore_min=16&clashscore_max=16.02"),
		scored.id)
	assert.Contains(t, searchModelIDs(t, backend.URL, auth.AccessToken,
		"/v1/models?molprobity_score_min=2.37&molprobity_score_max=2.38"), scored.id)
	assert.NotContains(t, searchModelIDs(t, backend.URL, auth.AccessToken, "/v1/models?molprobity_score_max=2"), scored.id)
}

type storedMetric struct {
	id       uuid.UUID
	value    float64
	software string
	version  string
	runID    uuid.UUID
}

// writtenRevision is the model's active revision, which its row of kind says the job wrote.
func writtenRevision(t *testing.T, database integrationDB, modelID string, kind string) uuid.UUID {
	t.Helper()
	var status string
	var written uuid.UUID
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select status, model_revision_id from model_computations where model_id = $1 and kind = $2`,
		modelID, kind).Scan(&status, &written))
	assert.Equal(t, "done", status)
	var active uuid.UUID
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select id from model_revisions where model_id = $1 and state = 'active'`, modelID).Scan(&active))
	assert.Equal(t, written, active)
	return active
}

func runNameOf(t *testing.T, database integrationDB, runID uuid.UUID) string {
	t.Helper()
	var name string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select name from runs where id = $1`, runID).Scan(&name))
	return name
}

func revisionNumberOf(t *testing.T, database integrationDB, revisionID uuid.UUID) int {
	t.Helper()
	var number int
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select revision_number from model_revisions where id = $1`, revisionID).Scan(&number))
	return number
}

func changeSummaryOf(t *testing.T, database integrationDB, revisionID uuid.UUID) string {
	t.Helper()
	var summary string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select change_summary from model_revisions where id = $1`, revisionID).Scan(&summary))
	return summary
}

func metricOf(t *testing.T, database integrationDB, revisionID uuid.UUID, key string) storedMetric {
	t.Helper()
	var metric storedMetric
	var software, version *string
	var runID *uuid.UUID
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select metrics.id, metrics.value, metrics.software_name, metrics.software_version, metrics.run_id
		 from model_revision_metrics held join metrics on metrics.id = held.metric_id
		 where held.model_revision_id = $1 and metrics.key = $2`,
		revisionID, key).Scan(&metric.id, &metric.value, &software, &version, &runID))
	if software != nil {
		metric.software = *software
	}
	if version != nil {
		metric.version = *version
	}
	if runID != nil {
		metric.runID = *runID
	}
	return metric
}

func seededPrimaryFile(t *testing.T, database integrationDB, revisionID uuid.UUID) string {
	t.Helper()
	var file string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select primary_artifact_id::text from model_revisions where id = $1`, revisionID).Scan(&file))
	return file
}

// mmCIFFromPDB converts a PDB file to mmCIF with the image's cctbx: the seeded files are declared
// mmCIF.
func mmCIFFromPDB(t *testing.T, image string, pdbPath string) string {
	t.Helper()
	return convertInImage(t, image, pdbPath, "import iotbx.pdb\n"+
		"source = iotbx.pdb.input(file_name='model.pdb')\n"+
		"hierarchy = source.construct_hierarchy()\n"+
		"open('model.cif', 'w').write(hierarchy.as_mmcif_string(crystal_symmetry=source.crystal_symmetry()))\n")
}

// ensembleMMCIFFromPDB is an mmCIF Ensemble of members copies of the PDB file's model, numbered
// from 1, each at occupancy 1/members, as Ensemble refinement writes its members.
func ensembleMMCIFFromPDB(t *testing.T, image string, pdbPath string, members int) string {
	t.Helper()
	return convertInImage(t, image, pdbPath, fmt.Sprintf("import iotbx.pdb\n"+
		"import iotbx.pdb.hierarchy\n"+
		"from scitbx.array_family import flex\n"+
		"source = iotbx.pdb.input(file_name='model.pdb')\n"+
		"model = source.construct_hierarchy().models()[0]\n"+
		"ensemble = iotbx.pdb.hierarchy.root()\n"+
		"for number in range(1, %[1]d + 1):\n"+
		"  member = model.detached_copy()\n"+
		"  member.id = str(number)\n"+
		"  ensemble.append_model(member)\n"+
		"atoms = ensemble.atoms()\n"+
		"atoms.set_occ(flex.double(atoms.size(), 1.0 / %[1]d))\n"+
		"open('model.cif', 'w').write(ensemble.as_mmcif_string(crystal_symmetry=source.crystal_symmetry()))\n",
		members))
}

// convertInImage runs script, Python in the image, in a directory holding the PDB file as
// model.pdb, and returns the model.cif it writes.
func convertInImage(t *testing.T, image string, pdbPath string, script string) string {
	t.Helper()
	dir := t.TempDir()
	pdb, err := os.ReadFile(pdbPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "model.pdb"), pdb, 0o600))
	output, err := exec.Command(dockerCommand(), "run", "--rm",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"-v", dir+":/data", "-w", "/data", image, "python", "-c", script,
	).CombinedOutput()
	require.NoError(t, err, string(output))
	model, err := os.ReadFile(filepath.Join(dir, "model.cif"))
	require.NoError(t, err)
	return string(model)
}

// reportOf is the report file the run wrote to our bucket.
func reportOf(t *testing.T, database integrationDB, s3 *s3Stub, runID uuid.UUID) []byte {
	t.Helper()
	var reportURI string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select artifacts.uri from run_artifacts join artifacts on artifacts.id = run_artifacts.artifact_id
		 where run_artifacts.run_id = $1 and run_artifacts.direction = 'output'`, runID).Scan(&reportURI))
	report, stored := s3.body(strings.TrimPrefix(reportURI, s3.URL()))
	require.True(t, stored, "the run's report is in our bucket at %s", reportURI)
	return report
}
