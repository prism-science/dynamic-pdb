package integration

import (
	"bytes"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_should_give_models_the_altloc_fraction_of_their_counted_files_when_the_altloc_recompute_runs(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if os.Getenv(integrationRunEnv) != "1" {
		t.Skip("set " + integrationRunEnv + "=1 to run integration tests")
	}

	// given: Deposited, Multiconformer and Ensemble models without a stored altloc_fraction, their
	// files read by the coordinate index job with conformer counts.
	root := repoRoot(t)
	backendBinaryPath := buildBackend(t, root)
	indexBinaryPath := buildCoordinateIndexJob(t, root)
	recomputeBinaryPath := buildAltlocRecompute(t, root)
	database, schemaEnv := setupMigratedSchema(t, root)
	auth := seedUserAndIssueToken(t, database)
	s3 := newS3Stub(t)
	defer s3.Close()
	backend := startBackendWithEnv(t, root, backendBinaryPath, s3.URL(), schemaEnv)
	entryID, _ := seedEntryRevision(t, database, auth.UserID, "active")
	upload := func(model conformerModel) uuid.UUID {
		content, err := os.ReadFile(filepath.Join(root, "lib", "cif", "testdata", "conformers", model.file))
		require.NoError(t, err)
		artifactID := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, entryID, model.file, model.format, string(content))
		setModelType(t, database, artifactID, model.modelType)
		return artifactID
	}
	// 2CO3: 2 of its 5 residues have 2 conformers; 7TDY: 1 of 5; 4HXP: 7 of 11.
	deposited2CO3 := upload(conformerModels[0])
	deposited7TDY := upload(conformerModels[1])
	multiconformer4HXP := upload(conformerModels[3])
	ensembleFrames := upload(conformerModels[5])
	activateModelsOfEntry(t, database, entryID)
	indexOutput := runCoordinateIndexJob(t, root, indexBinaryPath, s3.URL(), schemaEnv)
	for _, artifactID := range []uuid.UUID{deposited2CO3, deposited7TDY, multiconformer4HXP} {
		require.Equal(t, "counted", conformerScope(t, database, artifactID), indexOutput)
	}
	require.Equal(t, "ensemble_model_frames", conformerScope(t, database, ensembleFrames), indexOutput)
	for _, artifactID := range []uuid.UUID{deposited2CO3, deposited7TDY, multiconformer4HXP, ensembleFrames} {
		require.Nil(t, activeAltlocFraction(t, database, artifactID))
	}

	// when: a dry run
	dryRun := runAltlocRecompute(t, root, recomputeBinaryPath, schemaEnv, "--model-type", "Deposited")

	// then: it reports the two changes and writes nothing
	assert.Contains(t, dryRun, " changed=2 ", dryRun)
	assert.Nil(t, activeAltlocFraction(t, database, deposited2CO3))

	// when: the Deposited run applies
	applied := runAltlocRecompute(t, root, recomputeBinaryPath, schemaEnv, "--model-type", "Deposited", "--apply")

	// then: each Deposited model has its file's value, through the API too; the others have none
	assert.Contains(t, applied, " changed=2 ", applied)
	assert.Equal(t, new(0.4), activeAltlocFraction(t, database, deposited2CO3))
	assert.Equal(t, new(0.2), activeAltlocFraction(t, database, deposited7TDY))
	assert.Nil(t, activeAltlocFraction(t, database, multiconformer4HXP))
	assert.Nil(t, activeAltlocFraction(t, database, ensembleFrames))
	modelURL := backend.URL + "/v1/entries/" + entryID + "/models/" + activeModelID(t, database, deposited2CO3)
	metadata, ok := getRawAttributes(t, modelURL, auth.AccessToken)["metadata"].(map[string]any)
	require.True(t, ok)
	assert.InDelta(t, 0.4, metadata["altloc_fraction"], 0)

	// when: it runs again
	rerun := runAltlocRecompute(t, root, recomputeBinaryPath, schemaEnv, "--model-type", "Deposited", "--apply")

	// then: nothing is left to change
	assert.Contains(t, rerun, " changed=0 ", rerun)
	assert.Contains(t, rerun, " unchanged=2 ", rerun)

	// when: the Multiconformer run applies
	runAltlocRecompute(t, root, recomputeBinaryPath, schemaEnv, "--model-type", "Multiconformer", "--apply")

	// then
	assert.Equal(t, new(7.0/11.0), activeAltlocFraction(t, database, multiconformer4HXP))
	assert.Nil(t, activeAltlocFraction(t, database, ensembleFrames))

	// when: the Deposited run is rolled back
	runAltlocRecompute(t, root, recomputeBinaryPath, schemaEnv, "--model-type", "Deposited", "--apply", "--restore")

	// then: the Deposited models have no value again; the Multiconformer one keeps its value
	assert.Nil(t, activeAltlocFraction(t, database, deposited2CO3))
	assert.Nil(t, activeAltlocFraction(t, database, deposited7TDY))
	assert.Equal(t, new(7.0/11.0), activeAltlocFraction(t, database, multiconformer4HXP))
}

func buildAltlocRecompute(t *testing.T, root string) string {
	t.Helper()
	binaryPath := filepath.Join(t.TempDir(), "dynamic-pdb-altloc-recompute")
	cmd := exec.Command(goCommand(), "build", "-o", binaryPath, "./backend/cmd/altloc-recompute")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOCACHE="+filepath.Join(root, ".tmp", "go-build-cache"))
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))
	return binaryPath
}

func runAltlocRecompute(t *testing.T, root string, binaryPath string, extraEnv []string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), binaryPath, args...)
	cmd.Dir = filepath.Join(root, "backend")
	cmd.Env = append(os.Environ(), "DYNAMIC_PDB_ENV=local")
	cmd.Env = append(cmd.Env, extraEnv...)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	require.NoError(t, cmd.Run(), output.String())
	return output.String()
}

// activeAltlocFraction is the altloc_fraction of the active revision whose primary file is
// artifactID; nil when it has none.
func activeAltlocFraction(t *testing.T, database integrationDB, artifactID uuid.UUID) *float64 {
	t.Helper()
	var value sql.NullFloat64
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select (metadata->>'altloc_fraction')::float8 from model_revisions
		 where primary_artifact_id = $1 and state = 'active'`, artifactID,
	).Scan(&value))
	if !value.Valid {
		return nil
	}
	return &value.Float64
}

func activeModelID(t *testing.T, database integrationDB, artifactID uuid.UUID) string {
	t.Helper()
	var modelID string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select model_id from model_revisions where primary_artifact_id = $1 and state = 'active'`, artifactID,
	).Scan(&modelID))
	return modelID
}
