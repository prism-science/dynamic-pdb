package integration

import (
	"bytes"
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

	// given: the mmtbx job image, whose script tests pass in it, and an X-ray entry with two
	// models: one with the entry's deposited structure factors (the checksum job's copy of the
	// RCSB file), one without any.
	root := repoRoot(t)
	image := buildMMTBXJobImage(t, root)
	scriptTests := runInImage(t, image, "", "python", "-m", "unittest", "discover", "-s", "/app/mmtbx/tests")
	backendBinaryPath := buildBackend(t, root)
	jobBinaryPath := buildModelRSCCJob(t, root)
	// The job queues every due model, so it runs in a schema of its own.
	database, schemaEnv := setupMigratedSchema(t, root)
	auth := seedUserAndIssueToken(t, database)
	s3 := newS3Stub(t)
	defer s3.Close()
	backend := startBackendWithEnv(t, root, backendBinaryPath, s3.URL(), schemaEnv)

	modelText, dataText := syntheticModelAndData(t, image)
	pdbID := strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:4])
	seed := &archiveSeed{
		t: t, database: database, s3: s3, userID: auth.UserID,
		clock: time.Now().UTC().Add(-time.Hour), content: map[uuid.UUID]string{},
	}
	modelFile := seed.file("seed", "model.cif", "model", "L0", "upload", "", modelText)
	dataFile := seed.file("seed", pdbID+"-sf.cif", "structure_factors", "L0", "copied",
		"https://files.rcsb.org/download/"+pdbID+"-sf.cif", dataText)
	otherModelFile := seed.file("seed", "other.cif", "model", "L0", "upload", "", modelText)
	entryID := seed.entry(map[string]any{
		"method":        "X-ray crystallography",
		"external_refs": map[string]any{"pdb": pdbID},
	})
	deposited := map[string]any{"model_type": "Deposited"}
	scored := seed.model(entryID, 1, deposited, modelFile, []uuid.UUID{dataFile}, nil, nil)
	withoutData := seed.model(entryID, 2, deposited, otherModelFile, nil, nil, nil)

	// when: a dry run of the image's own binary, then a run whose script runs in the image
	dryRun := runInImage(t, image, schemaEnv[0], "/app/model-rscc-job")
	output := runModelRSCCJob(t, root, jobBinaryPath, image, s3.URL(), schemaEnv)

	// then: the script's own tests pass in the image, and the dry run counted without writing
	assert.Contains(t, scriptTests, "OK")
	assert.Contains(t, dryRun, "model rscc dry run")
	assert.Contains(t, dryRun, "models_to_queue=1")

	// then: the scored model has a new active revision with the run and the value
	var status string
	var writtenRevision uuid.UUID
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select status, model_revision_id from model_computations where model_id = $1 and kind = 'model_rscc'`,
		scored.id).Scan(&status, &writtenRevision), output)
	assert.Equal(t, "done", status, output)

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
