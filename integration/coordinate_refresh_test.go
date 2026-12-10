package integration

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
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

func Test_should_refresh_a_mismatched_coordinate_file_that_the_data_sync_then_keeps(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if os.Getenv(integrationRunEnv) != "1" {
		t.Skip("set " + integrationRunEnv + "=1 to run integration tests")
	}

	// given: a Deposited model whose coordinate file failed its checksum, its data-sync job at
	// version 1.0, and RCSB serving version 1.1, which changed the atomic model before our copy
	root := repoRoot(t)
	backendBinaryPath := buildBackend(t, root)
	refreshBinaryPath := buildCoordinateRefresh(t, root)
	database, schemaEnv := setupMigratedSchema(t, root)
	auth := seedUserAndIssueToken(t, database)
	pdbID := integrationPDBID()
	rcsb := newRCSBStub(t, pdbID)
	rcsb.revisionGroups = []string{"Atomic model"}
	rcsb.coordinateFile = "data_" + strings.ToLower(pdbID) + `
loop_
_pdbx_audit_revision_history.ordinal
_pdbx_audit_revision_history.data_content_type
_pdbx_audit_revision_history.major_revision
_pdbx_audit_revision_history.minor_revision
_pdbx_audit_revision_history.revision_date
1 'Structure model' 1 0 2020-01-15
2 'Structure model' 1 1 2026-08-12
#
`
	defer rcsb.Close()
	setRCSBURLs(t, rcsb.URL())
	fixture := seedArchiveDepositedModel(t, database, auth.UserID, pdbID, rcsb.URL(), "mismatch")
	s3 := newS3Stub(t)
	defer s3.Close()

	// when: a dry run
	dryRun := runCoordinateRefresh(t, root, refreshBinaryPath, schemaEnv)

	// then: it would refresh the model and writes nothing
	assert.Contains(t, dryRun, " would_refresh=1 ", dryRun)
	assert.Equal(t, fixture.RevisionID, activeRevision(t, database, fixture.ModelID))

	// when: the run applies
	applied := runCoordinateRefresh(t, root, refreshBinaryPath, schemaEnv, "--apply")

	// then: a new revision links the file RCSB serves in the old file's place
	assert.Contains(t, applied, " refreshed=1 ", applied)
	refreshedRevisionID := activeRevision(t, database, fixture.ModelID)
	require.NotEqual(t, fixture.RevisionID, refreshedRevisionID, applied)
	var changeSummary, uri, declaredSHA256, archiveVersion, checksumStatus string
	var refreshedFileID uuid.UUID
	var sizeBytes int64
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select revisions.change_summary, files.id, files.uri, files.sha256, files.size_bytes,
		        files.metadata->>'archive_version', checksums.status
		 from model_revisions revisions
		 join artifacts files on files.id = revisions.primary_artifact_id
		 join artifact_checksums checksums on checksums.artifact_id = files.id
		 where revisions.id = $1`, refreshedRevisionID,
	).Scan(&changeSummary, &refreshedFileID, &uri, &declaredSHA256, &sizeBytes, &archiveVersion, &checksumStatus))
	served := sha256.Sum256([]byte(rcsb.coordinateFile))
	assert.True(t, strings.HasPrefix(changeSummary, "Coordinate file refreshed from RCSB version 1.1 (2026-08-12)."), changeSummary)
	assert.Equal(t, fixture.CoordinateURI, uri)
	assert.Equal(t, hex.EncodeToString(served[:]), declaredSHA256)
	assert.Equal(t, int64(len(rcsb.coordinateFile)), sizeBytes)
	assert.Equal(t, "1.1", archiveVersion)
	assert.Equal(t, "pending", checksumStatus, "the checksum job verifies and copies the new file")
	assert.ElementsMatch(t, []uuid.UUID{refreshedFileID, fixture.StructureFactorsArtifactID},
		modelRevisionArtifactIDs(t, database, refreshedRevisionID))
	assert.ElementsMatch(t, []uuid.UUID{fixture.CoordinateArtifactID, fixture.StructureFactorsArtifactID},
		modelRevisionArtifactIDs(t, database, fixture.RevisionID), "the previous revision keeps the old file")

	// when: the data sync applies version 1.1 with coordinate revisions on
	backend := startBackendWithEnv(t, root, backendBinaryPath, s3.URL(), append([]string{coordinateRevisionsOnEnv}, schemaEnv...))

	// then: it records the version and keeps the refreshed file instead of waiting for its copy
	require.Eventually(t, func() bool {
		return modelJobArchiveVersion(t, database, fixture) == "1.1"
	}, 30*time.Second, 200*time.Millisecond, backend.Logs())
	assert.Contains(t, backend.Logs(), "data sync found the coordinate file already at a version after RCSB's last coordinate change")
	var primaryFileID uuid.UUID
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select primary_artifact_id from model_revisions where model_id = $1 and state = 'active'`, fixture.ModelID,
	).Scan(&primaryFileID))
	assert.Equal(t, refreshedFileID, primaryFileID)

	// when: the refresh runs again
	rerun := runCoordinateRefresh(t, root, refreshBinaryPath, schemaEnv, "--apply")

	// then: it lists nothing
	assert.Contains(t, rerun, " examined=0 ", rerun)
}

func buildCoordinateRefresh(t *testing.T, root string) string {
	t.Helper()
	binaryPath := filepath.Join(t.TempDir(), "dynamic-pdb-coordinate-refresh")
	cmd := exec.Command(goCommand(), "build", "-o", binaryPath, "./backend/cmd/coordinate-refresh")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOCACHE="+filepath.Join(root, ".tmp", "go-build-cache"))
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))
	return binaryPath
}

// runCoordinateRefresh runs the refresh at 100 models a second, reading RCSB at the URLs
// setRCSBURLs gave the environment.
func runCoordinateRefresh(t *testing.T, root string, binaryPath string, extraEnv []string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), binaryPath, append([]string{"--rate", "100"}, args...)...)
	cmd.Dir = filepath.Join(root, "backend")
	cmd.Env = append(os.Environ(), "DYNAMIC_PDB_ENV=local")
	cmd.Env = append(cmd.Env, extraEnv...)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	require.NoError(t, cmd.Run(), output.String())
	return output.String()
}
