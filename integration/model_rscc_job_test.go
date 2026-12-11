package integration

import (
	"bytes"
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

func Test_should_store_a_whole_model_rscc_from_the_pinned_cctbx_when_the_model_rscc_job_runs(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if os.Getenv(integrationRunEnv) != "1" {
		t.Skip("set " + integrationRunEnv + "=1 to run integration tests")
	}

	// given: the mmtbx job image, whose script tests pass in it, and an X-ray entry with three
	// models: one with the entry's deposited structure factors (the checksum job's copy of the
	// RCSB file) and RCSB's per-residue RSCC in its rows, one without any data, and a two-member
	// Ensemble with the same data. No file has residue rows yet.
	root := repoRoot(t)
	image := buildMMTBXJobImage(t, root)
	scriptTests := runInImage(t, image, "", "python", "-m", "unittest", "discover", "-s", "/app/mmtbx/tests")
	backendBinaryPath := buildBackend(t, root)
	jobBinaryPath := buildModelRSCCJob(t, root)
	indexBinaryPath := buildCoordinateIndexJob(t, root)
	// The job queues every due model, so it runs in a schema of its own.
	database, schemaEnv := setupMigratedSchema(t, root)
	auth := seedUserAndIssueToken(t, database)
	s3 := newS3Stub(t)
	defer s3.Close()
	sourcesOn := append(append([]string{}, schemaEnv...), "DYNAMIC_PDB_RESIDUE_DATA_SOURCES_ENABLED=true")
	backend := startBackendWithEnv(t, root, backendBinaryPath, s3.URL(), sourcesOn)

	modelText, dataText := syntheticModelAndData(t, image)
	ensembleText := syntheticEnsemble(t, image)
	pdbID := strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:4])
	seed := &archiveSeed{
		t: t, database: database, s3: s3, userID: auth.UserID,
		clock: time.Now().UTC().Add(-time.Hour), content: map[uuid.UUID]string{},
	}
	modelFile := seed.file("seed", "model.cif", "model", "L0", "upload", "", modelText)
	dataFile := seed.file("seed", pdbID+"-sf.cif", "structure_factors", "L0", "copied",
		"https://files.rcsb.org/download/"+pdbID+"-sf.cif", dataText)
	otherModelFile := seed.file("seed", "other.cif", "model", "L0", "upload", "", modelText)
	ensembleFile := seed.file("seed", "ensemble.cif", "model", "L0", "upload", "", ensembleText)
	entryID := seed.entry(map[string]any{
		"method":        "X-ray crystallography",
		"external_refs": map[string]any{"pdb": pdbID},
	})
	deposited := map[string]any{"model_type": "Deposited"}
	scored := seed.model(entryID, 1, deposited, modelFile, []uuid.UUID{dataFile}, nil, nil)
	withoutData := seed.model(entryID, 2, deposited, otherModelFile, nil, nil, nil)
	ensemble := seed.model(entryID, 3, map[string]any{"model_type": "Ensemble"}, ensembleFile, []uuid.UUID{dataFile}, nil, nil)
	setDepositedResidueData(t, database, modelFile,
		`[{"label_asym_id": "A", "label_seq_id": 1, "label_comp_id": "ALA", "auth_asym_id": "A", "auth_seq_id": 1, "rscc": 0.42}]`)

	// when: a dry run of the image's own binary, then a run whose script runs in the image
	dryRun := runInImage(t, image, schemaEnv[0], "/app/model-rscc-job")
	output := runModelRSCCJob(t, root, jobBinaryPath, image, s3.URL(), schemaEnv)

	// then: the script's own tests pass in the image, and the dry run counted without writing
	assert.Contains(t, scriptTests, "OK")
	assert.Contains(t, dryRun, "model rscc dry run")
	assert.Contains(t, dryRun, "models_to_queue=2")

	// then: the scored model has a new active revision with the run and the value
	var status, detail string
	var writtenRevision uuid.UUID
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select status, model_revision_id, coalesce(detail, '') from model_computations where model_id = $1 and kind = 'model_rscc'`,
		scored.id).Scan(&status, &writtenRevision, &detail), output)
	assert.Equal(t, "done", status, output)
	assert.Contains(t, detail, "per-residue rscc not stored: the file has no residue rows yet")
	assert.Zero(t, residueValueSetCount(t, database, modelFile), "no residue rows to store values on")

	var activeRevision uuid.UUID
	var changeSummary string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select id, change_summary from model_revisions where model_id = $1 and state = 'active'`,
		scored.id).Scan(&activeRevision, &changeSummary))
	assert.Equal(t, writtenRevision, activeRevision)
	assert.Equal(t, "Added whole-model RSCC (CC_mask) computed with cctbx 2026.10", changeSummary)

	var value float64
	var software, version string
	var runID uuid.UUID
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select metrics.value, metrics.software_name, metrics.software_version, metrics.run_id
		 from model_revision_metrics held join metrics on metrics.id = held.metric_id
		 where held.model_revision_id = $1 and metrics.key = 'rscc'`,
		activeRevision).Scan(&value, &software, &version, &runID))
	assert.Greater(t, value, 0.99, "the data are the model's own structure factors")
	assert.Equal(t, "cctbx", software)
	assert.Equal(t, "2026.10", version)

	inputs := textRows(t, database,
		`select artifact_id::text from run_artifacts where run_id = $1 and direction = 'input' order by 1`, runID)
	assert.ElementsMatch(t, []string{modelFile.String(), dataFile.String()}, inputs)
	var reportURI string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select artifacts.uri from run_artifacts join artifacts on artifacts.id = run_artifacts.artifact_id
		 where run_artifacts.run_id = $1 and run_artifacts.direction = 'output'`, runID).Scan(&reportURI))
	report, stored := s3.body(strings.TrimPrefix(reportURI, s3.URL()))
	require.True(t, stored, "the run's report is in our bucket at %s", reportURI)
	assert.Contains(t, string(report), `"status": "ok"`)

	// then: the model search finds the value, and finds the model without data as missing one
	assert.Contains(t, searchModelIDs(t, backend.URL, auth.AccessToken, "/v1/models?rscc_min=0.99"), scored.id)
	missing := searchModelIDs(t, backend.URL, auth.AccessToken, "/v1/models?metric_missing=rscc")
	assert.Contains(t, missing, withoutData.id)
	assert.NotContains(t, missing, scored.id)
	assert.Contains(t, output, "model rscc job finished")

	// when: the coordinate-index job reads the files' residue rows, and the job runs again
	indexOutput := runCoordinateIndexJob(t, root, indexBinaryPath, s3.URL(),
		append(append([]string{}, schemaEnv...), "DYNAMIC_PDB_COORDINATE_INDEX_RESIDUE_ROWS=true"))
	require.Equal(t, 1, residueValueSetCount(t, database, modelFile), indexOutput)
	require.Equal(t, 1, residueValueSetCount(t, database, ensembleFile), indexOutput)
	secondDryRun := runInImage(t, image, schemaEnv[0], "/app/model-rscc-job")
	secondOutput := runModelRSCCJob(t, root, jobBinaryPath, image, s3.URL(), schemaEnv)

	// then: both scored models are queued again for their per-residue values, though their
	// whole-model values are current
	assert.Contains(t, secondDryRun, "models_to_queue=2")
	assertPerResidueRSCC(t, database, backend.URL, auth.AccessToken, entryID, scored.id, modelFile, writtenRevision, secondOutput)
	ensembleRun := assertPerResidueRSCC(t, database, backend.URL, auth.AccessToken, entryID, ensemble.id, ensembleFile, uuid.Nil, secondOutput)

	// and the scored model's rows give the computed value in place of RCSB's
	scoredRows := modelDetail(t, backend.URL, auth.AccessToken, entryID, database, modelFile).Data.Attributes
	require.Len(t, scoredRows.ResidueData, 1, "the revision's own rows")
	require.NotNil(t, scoredRows.ResidueData[0].RSCC)
	assert.Greater(t, *scoredRows.ResidueData[0].RSCC, 0.9, "computed against the model's own data, not RCSB's 0.42")

	// and the Ensemble's file rows each have a value pooled over both members, whose own values
	// are in the run's member report and not in its JSON report
	ensembleRows := modelDetail(t, backend.URL, auth.AccessToken, entryID, database, ensembleFile).Data.Attributes
	require.Len(t, ensembleRows.ResidueData, syntheticHelixResidues, "one whole-residue row per residue")
	for _, row := range ensembleRows.ResidueData {
		assert.Empty(t, row.LabelAltID)
		assert.NotNil(t, row.RSCC, "residue %d", row.LabelSeqID)
	}
	assert.ElementsMatch(t, []string{
		"input " + ensembleFile.String(), "input " + dataFile.String(),
		"output " + memberRSCCReportName, "output model_rscc.json",
	}, runFiles(t, database, ensembleRun.String()))
	header, members := readMemberReport(t, runOutput(t, database, s3, ensembleRun, memberRSCCReportName))
	assert.Equal(t, []string{"PDB_model_num", "label_asym_id", "label_seq_id", "label_comp_id", "label_alt_id", "rscc"}, header)
	assert.Len(t, members, 2*syntheticHelixResidues)
	var storedReport struct {
		PerResidue map[string]any `json:"per_residue"`
	}
	require.NoError(t, json.Unmarshal(runOutput(t, database, s3, ensembleRun, "model_rscc.json"), &storedReport))
	assert.Equal(t, memberRSCCReportName, storedReport.PerResidue["per_member_report"])
	assert.NotContains(t, storedReport.PerResidue, "per_member")
}

// syntheticHelixResidues is the residue count of synthetic.py's helix (RESIDUES).
const syntheticHelixResidues = 12

// memberRSCCReportName is the run output with an Ensemble's per-member residue values.
const memberRSCCReportName = "residue-member-rscc.csv.gz"

// assertPerResidueRSCC checks that the job's second run stored a model's per-residue values under
// a run of its own, with no new revision of the model (its whole-model value was the same), and
// that the API names that run as their source. activeRevision, unless uuid.Nil, is the revision
// the first run wrote. It returns the run.
func assertPerResidueRSCC(
	t *testing.T, database integrationDB, backendURL string, token string, entryID string,
	modelID string, modelFile uuid.UUID, activeRevision uuid.UUID, output string,
) uuid.UUID {
	t.Helper()
	var status string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select status from model_computations where model_id = $1 and kind = 'model_rscc'`, modelID).Scan(&status), output)
	assert.Equal(t, "done", status, output)

	var runID uuid.UUID
	var unnumbered int
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select run_id, unnumbered_residues from residue_value_sets where artifact_id = $1 and producer = 'rscc'`,
		modelFile).Scan(&runID, &unnumbered), output)
	assert.Zero(t, unnumbered, "every residue has a row")
	var linked int
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select count(*) from model_revision_runs where run_id = $1`, runID).Scan(&linked))
	assert.Zero(t, linked, "the run belongs to no revision")
	var revisions int
	var active uuid.UUID
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select count(*), (array_agg(id) filter (where state = 'active'))[1] from model_revisions where model_id = $1`,
		modelID).Scan(&revisions, &active))
	assert.Equal(t, 2, revisions, "the seeded revision and the first run's")
	if activeRevision != uuid.Nil {
		assert.Equal(t, activeRevision, active)
	}

	source := modelDetail(t, backendURL, token, entryID, database, modelFile).Data.Attributes.ResidueDataSources["rscc"]
	assert.Equal(t, "computed", source.Source)
	assert.Equal(t, "cctbx", source.SoftwareName)
	assert.Equal(t, "2026.10", source.SoftwareVersion)
	assert.Equal(t, runID.String(), source.RunID)
	assert.Equal(t, modelFile.String(), source.ArtifactID)
	mask, ok := source.Parameters["mask"].(map[string]any)
	require.True(t, ok, "the per-residue mask: %v", source.Parameters)
	assert.Contains(t, mask, "radius_angstrom")
	return runID
}

// runOutput reads a run's output file of that name from the S3 stub.
func runOutput(t *testing.T, database integrationDB, s3 *s3Stub, runID uuid.UUID, name string) []byte {
	t.Helper()
	var uri string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select artifacts.uri from run_artifacts join artifacts on artifacts.id = run_artifacts.artifact_id
		 where run_artifacts.run_id = $1 and run_artifacts.direction = 'output' and artifacts.name = $2`,
		runID, name).Scan(&uri))
	body, stored := s3.body(strings.TrimPrefix(uri, s3.URL()))
	require.True(t, stored, "%s is in our bucket at %s", name, uri)
	return body
}

// mmtbxBaseImageOverrides maps each base-image ARG in backend/mmtbx/Dockerfile to the
// environment variable that overrides it; unset variables keep the Dockerfile's Harbor defaults.
var mmtbxBaseImageOverrides = []struct {
	buildArg string
	env      string
}{
	{buildArg: "GO_IMAGE", env: "DYNAMIC_PDB_MMTBX_GO_IMAGE"},
	{buildArg: "RUNTIME_IMAGE", env: "DYNAMIC_PDB_MMTBX_RUNTIME_IMAGE"},
	{buildArg: "TOOLS_IMAGE", env: "DYNAMIC_PDB_MMTBX_TOOLS_IMAGE"},
}

func buildMMTBXJobImage(t *testing.T, root string) string {
	t.Helper()
	image := "dynamic-pdb-mmtbx-job-integration:" + strings.ReplaceAll(uuid.NewString(), "-", "")
	args := []string{"build", "--build-context", "lib=lib", "-f", "backend/mmtbx/Dockerfile", "-t", image}
	for _, override := range mmtbxBaseImageOverrides {
		if value := strings.TrimSpace(os.Getenv(override.env)); value != "" {
			args = append(args, "--build-arg", override.buildArg+"="+value)
		}
	}
	args = append(args, "backend")
	cmd := exec.Command(dockerCommand(), args...)
	cmd.Dir = root
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	require.NoError(t, cmd.Run(), output.String())
	t.Cleanup(func() {
		removeOutput, err := exec.Command(dockerCommand(), "rmi", "-f", image).CombinedOutput()
		if err != nil {
			t.Logf("remove mmtbx job image failed: %v: %s", err, string(removeOutput))
		}
	})
	return image
}

// runInImage runs command in the image, with the jobs' database settings for the local Postgres
// (and schemaEnv, when set) and their dry runs on, and returns its output.
func runInImage(t *testing.T, image string, schemaEnv string, command ...string) string {
	t.Helper()
	return runInImageWithEnv(t, image, []string{schemaEnv}, command...)
}

// runInImageWithEnv is runInImage with more environment variables (empty ones are skipped).
func runInImageWithEnv(t *testing.T, image string, env []string, command ...string) string {
	t.Helper()
	args := []string{
		"run", "--rm",
		"--add-host=host.docker.internal:host-gateway",
		"-e", "DYNAMIC_PDB_ENV=local",
		"-e", "DYNAMIC_PDB_DB_HOST=host.docker.internal",
		"-e", "DYNAMIC_PDB_DB_PORT=35432",
		"-e", "DYNAMIC_PDB_DB_NAME=dynamic_pdb_local",
		"-e", "DYNAMIC_PDB_DB_USERNAME=postgres",
		"-e", "DYNAMIC_PDB_DB_PASSWORD=password",
		"-e", "DYNAMIC_PDB_MODEL_RSCC_DRY_RUN=true",
		"-e", "AWS_EC2_METADATA_DISABLED=true",
	}
	for _, variable := range env {
		if variable != "" {
			args = append(args, "-e", variable)
		}
	}
	args = append(append(args, image), command...)
	output, err := exec.Command(dockerCommand(), args...).CombinedOutput()
	require.NoError(t, err, string(output))
	return string(output)
}

// syntheticModelAndData writes a small model and its own structure factors with the image's
// backend/mmtbx/scripts/tests/synthetic.py.
func syntheticModelAndData(t *testing.T, image string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	output, err := exec.Command(dockerCommand(), "run", "--rm",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"-v", dir+":/data", image,
		"python", "/app/mmtbx/tests/synthetic.py", "--model", "/data/model.cif", "--data", "/data/sf.cif",
	).CombinedOutput()
	require.NoError(t, err, string(output))
	model, err := os.ReadFile(filepath.Join(dir, "model.cif"))
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(dir, "sf.cif"))
	require.NoError(t, err)
	return string(model), string(data)
}

// syntheticEnsemble writes a two-member Ensemble of syntheticModelAndData's helix, which that
// helix's structure factors score.
func syntheticEnsemble(t *testing.T, image string) string {
	t.Helper()
	dir := t.TempDir()
	output, err := exec.Command(dockerCommand(), "run", "--rm",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"-v", dir+":/data", image,
		"python", "/app/mmtbx/tests/synthetic.py", "--model", "/data/model.cif", "--data", "/data/sf.cif",
		"--ensemble", "/data/ensemble.cif",
	).CombinedOutput()
	require.NoError(t, err, string(output))
	ensemble, err := os.ReadFile(filepath.Join(dir, "ensemble.cif"))
	require.NoError(t, err)
	return string(ensemble)
}

func buildModelRSCCJob(t *testing.T, root string) string {
	t.Helper()
	binaryPath := filepath.Join(t.TempDir(), "dynamic-pdb-model-rscc-job")
	cmd := exec.Command(goCommand(), "build", "-o", binaryPath, "./backend/cmd/model-rscc-job")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOCACHE="+filepath.Join(root, ".tmp", "go-build-cache"))
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))
	return binaryPath
}

// runModelRSCCJob runs the job on this machine, against the S3 stub, with a "python" that runs
// the image's Python in the run's working directory, so the script and cctbx are the image's.
func runModelRSCCJob(t *testing.T, root string, binaryPath string, image string, s3URL string, extraEnv []string) string {
	t.Helper()
	tools := t.TempDir()
	python := filepath.Join(tools, "python")
	wrapper := fmt.Sprintf("#!/bin/sh\nexec %s run --rm --user %d:%d -v \"$PWD:$PWD:ro\" -w \"$PWD\" %s python \"$@\"\n",
		dockerCommand(), os.Getuid(), os.Getgid(), image)
	require.NoError(t, os.WriteFile(python, []byte(wrapper), 0o700))
	cmd := exec.CommandContext(t.Context(), binaryPath)
	cmd.Dir = filepath.Join(root, "backend")
	cmd.Env = append(os.Environ(),
		"DYNAMIC_PDB_ENV=local",
		"DYNAMIC_PDB_CDN_S3_ENDPOINT="+s3URL,
		"DYNAMIC_PDB_CDN_S3_ACCESS_KEY_ID=AKIAEXAMPLE",
		"DYNAMIC_PDB_CDN_S3_SECRET_ACCESS_KEY=secret",
		"AWS_EC2_METADATA_DISABLED=true",
		"DYNAMIC_PDB_MODEL_RSCC_MMTBX_PYTHON="+python,
		"DYNAMIC_PDB_MODEL_RSCC_WORK_DIR="+t.TempDir(),
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	require.NoError(t, cmd.Run(), output.String())
	return output.String()
}

func searchModelIDs(t *testing.T, backendURL string, token string, path string) []string {
	t.Helper()
	type modelList struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	list := getJSON[modelList](t, backendURL+path, token)
	ids := make([]string, 0, len(list.Data))
	for _, model := range list.Data {
		ids = append(ids, model.ID)
	}
	return ids
}
