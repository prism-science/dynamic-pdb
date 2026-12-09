package integration

import (
	"database/sql"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_should_fill_missing_residue_data_and_record_baseline_when_model_job_first_runs(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if os.Getenv(integrationRunEnv) != "1" {
		t.Skip("set " + integrationRunEnv + "=1 to run integration tests")
	}

	// given: a Deposited model with no residue data, stored before sources were recorded, whose
	// job has not recorded an archive version yet; RCSB serves per-residue values for it
	root := repoRoot(t)
	backendBinaryPath := buildBackend(t, root)
	database := setupDB(t)
	auth := seedUserAndIssueToken(t, database)
	pdbID := integrationPDBID()
	fixture := seedScheduledDataSyncModel(t, database, auth.UserID, pdbID, "Deposited")
	_, err := database.Conn.ExecContext(t.Context(),
		`update data_sync_jobs set archive_revision_ordinal = null, archive_version = null where model_id = $1`,
		fixture.ModelID)
	require.NoError(t, err)
	s3 := newS3Stub(t)
	defer s3.Close()
	rcsb := newRCSBStub(t, pdbID)
	defer rcsb.Close()
	rcsb.setResidueValues(true)
	setRCSBURLs(t, rcsb.URL())

	// when
	startBackendWithEnv(t, root, backendBinaryPath, s3.URL(), []string{"DYNAMIC_PDB_DATA_SYNC_FILL_MISSING_RESIDUE_DATA=true"})
	filledRevisionID := waitForNewActiveModelRevision(t, database, fixture.ModelID, fixture.RevisionID)

	// then: the new revision adds residue data and changes nothing else
	var residueDataJSON []byte
	var atomCount int
	var fieldSources sql.NullString
	var changeSummary string
	var parentRevisionID uuid.UUID
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select metadata -> 'residue_data', (metadata ->> 'atom_count')::int, field_sources::text,
		        change_summary, parent_revision_id
		 from model_revisions where id = $1`,
		filledRevisionID,
	).Scan(&residueDataJSON, &atomCount, &fieldSources, &changeSummary, &parentRevisionID))
	var residueData []map[string]any
	require.NoError(t, json.Unmarshal(residueDataJSON, &residueData))
	assert.Equal(t, []map[string]any{
		{
			"label_asym_id": "A", "label_seq_id": 1.0, "label_comp_id": "ALA", "auth_asym_id": "A",
			"auth_seq_id": 1.0, "b_iso": 12.5, "occupancy": 1.0,
		},
		{
			"label_asym_id": "A", "label_seq_id": 2.0, "label_comp_id": "CYS", "auth_asym_id": "A",
			"auth_seq_id": 2.0, "occupancy": 0.5,
		},
	}, residueData, "wwPDB's per-residue RSCC is left out (#241), and a value RCSB does not give stays null")
	assert.Equal(t, 1, atomCount, "the first run applies no other archive value (decision D2)")
	assert.False(t, fieldSources.Valid, "NULL sources stay NULL (decision D1)")
	assert.Equal(t, "RCSB version 1.1 (2026-08-12): per-residue values added", changeSummary)
	assert.Equal(t, fixture.RevisionID, parentRevisionID)
	assert.Equal(t, 2, countModelRevisions(t, database, fixture.ModelID))
	for _, link := range []struct {
		table string
		want  int
	}{
		{"model_revision_artifacts", 1},
		{"model_revision_runs", 1},
		{"model_revision_metrics", 4},
	} {
		var count int
		require.NoError(t, database.Conn.QueryRowContext(t.Context(),
			`select count(*) from `+link.table+` where model_revision_id = $1`, filledRevisionID,
		).Scan(&count))
		assert.Equal(t, link.want, count, link.table)
	}

	var ordinal sql.NullInt64
	var version sql.NullString
	require.Eventually(t, func() bool {
		err := database.Conn.QueryRowContext(t.Context(),
			`select archive_revision_ordinal, archive_version from data_sync_jobs where model_id = $1`,
			fixture.ModelID,
		).Scan(&ordinal, &version)
		return err == nil && ordinal.Valid
	}, 15*time.Second, 100*time.Millisecond)
	assert.Equal(t, int64(2), ordinal.Int64)
	assert.Equal(t, "1.1", version.String)
}
