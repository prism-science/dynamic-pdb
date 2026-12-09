package integration

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ensembleModels is the number of MODEL blocks in multiModelEnsemblePDB.
const ensembleModels = 30

// multiModelEnsemblePDB is a PDB-format ensemble of ensembleModels models of 2,000 CA atoms each:
// about 4.9 MB, so an upload's 4 MiB head holds only the first 25 or so models.
func multiModelEnsemblePDB() string {
	var text strings.Builder
	for model := 1; model <= ensembleModels; model++ {
		fmt.Fprintf(&text, "MODEL     %4d\n", model)
		for residue := 1; residue <= 2000; residue++ {
			fmt.Fprintf(&text, "ATOM  %5d  CA  ALA A%4d    %8.3f%8.3f%8.3f  1.00 20.00           C\n",
				residue, residue, float64(residue%100), float64(model), 1.0)
		}
		text.WriteString("ENDMDL\n")
	}
	text.WriteString("END\n")
	return text.String()
}

func Test_should_give_an_ensemble_its_member_count_when_the_coordinate_index_job_reads_its_whole_file(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if os.Getenv(integrationRunEnv) != "1" {
		t.Skip("set " + integrationRunEnv + "=1 to run integration tests")
	}

	// given: an Ensemble whose file is longer than an upload reads, read before the job counted
	// members (reader 1.1.0, no count).
	root := repoRoot(t)
	backendBinaryPath := buildBackend(t, root)
	jobBinaryPath := buildCoordinateIndexJob(t, root)
	database, schemaEnv := setupMigratedSchema(t, root)
	auth := seedUserAndIssueToken(t, database)
	s3 := newS3Stub(t)
	defer s3.Close()
	backend := startBackendWithEnv(t, root, backendBinaryPath, s3.URL(), schemaEnv)
	entryID, _ := seedEntryRevision(t, database, auth.UserID, "active")
	content := multiModelEnsemblePDB()
	require.Greater(t, len(content), 4<<20)
	ensemble := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, entryID, "ensemble.pdb", "pdb", content)
	setModelType(t, database, ensemble, "Ensemble")
	activateModelsOfEntry(t, database, entryID)
	firstOutput := runCoordinateIndexJob(t, root, jobBinaryPath, s3.URL(), schemaEnv)
	require.Equal(t, "done", coordinateIndexStatus(t, database, ensemble), firstOutput)
	require.Equal(t, new(ensembleModels), indexedMemberCount(t, database, ensemble), firstOutput)
	readBeforeMemberCounts(t, database, ensemble)
	modelURL := backend.URL + "/v1/entries/" + entryID + "/models/" + activeModelID(t, database, ensemble)
	before := activeRevisionID(t, database, ensemble)

	// when: member counts and their fill are switched on
	memberCountsOn := append(append([]string{}, schemaEnv...),
		"DYNAMIC_PDB_COORDINATE_INDEX_MEMBER_COUNTS=true",
		"DYNAMIC_PDB_COORDINATE_INDEX_MEMBER_COUNT_FILL=true")
	fillRun := runCoordinateIndexJob(t, root, jobBinaryPath, s3.URL(), memberCountsOn)

	// then: the fill queues the file and the run reads it whole; the revision waits for the next
	// run's writes, which come before its reads.
	assert.Contains(t, fillRun, "member_count_fill_sets_requeued=1", fillRun)
	assert.Contains(t, fillRun, "member counts written", fillRun)
	assert.Equal(t, "done", coordinateIndexStatus(t, database, ensemble), fillRun)
	assert.Equal(t, new(ensembleModels), indexedMemberCount(t, database, ensemble), fillRun)
	assert.Equal(t, before, activeRevisionID(t, database, ensemble))

	// when
	writeRun := runCoordinateIndexJob(t, root, jobBinaryPath, s3.URL(), memberCountsOn)

	// then: a new active revision has the count, through the API too
	assert.Contains(t, writeRun, "listed=1 written=1", writeRun)
	assert.NotEqual(t, before, activeRevisionID(t, database, ensemble))
	metadata, ok := getRawAttributes(t, modelURL, auth.AccessToken)["metadata"].(map[string]any)
	require.True(t, ok)
	assert.InDelta(t, ensembleModels, metadata["member_count"], 0)
	assert.Equal(t, "Ensemble", metadata["model_type"])

	// when: it runs again
	rerun := runCoordinateIndexJob(t, root, jobBinaryPath, s3.URL(), memberCountsOn)

	// then: nothing is left to write, and the new revision queued no read of its file
	assert.Contains(t, rerun, "listed=0 written=0", rerun)
	assert.Contains(t, rerun, "member_count_fill_sets_requeued=0", rerun)
	assert.Contains(t, rerun, "files=0", rerun)
	assert.Equal(t, "done", coordinateIndexStatus(t, database, ensemble), rerun)
}

// indexedMemberCount is the member_count of a model file's coordinate index set; nil when it has none.
func indexedMemberCount(t *testing.T, database integrationDB, artifactID uuid.UUID) *int {
	t.Helper()
	var count sql.NullInt64
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select member_count from coordinate_index_sets where artifact_id = $1`, artifactID).Scan(&count))
	if !count.Valid {
		return nil
	}
	return new(int(count.Int64))
}

// readBeforeMemberCounts makes a file's set look read by the reader before member counts.
func readBeforeMemberCounts(t *testing.T, database integrationDB, artifactID uuid.UUID) {
	t.Helper()
	runInTransactionForTest(t, database, func(transaction *sql.Tx) {
		_, err := transaction.ExecContext(t.Context(),
			`update coordinate_index_sets set reader_version = '1.1.0', member_count = null where artifact_id = $1`, artifactID)
		require.NoError(t, err)
	})
}

func activeRevisionID(t *testing.T, database integrationDB, artifactID uuid.UUID) uuid.UUID {
	t.Helper()
	var revisionID uuid.UUID
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select id from model_revisions where primary_artifact_id = $1 and state = 'active'`, artifactID,
	).Scan(&revisionID))
	return revisionID
}
