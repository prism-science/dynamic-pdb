package integration

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// deposited7TDYResidueData is RCSB's residue data for the residues of the deposited_7TDY.cif
// conformer fixture, as the archive sync stores it on the Deposited revision (b_iso only), plus a
// residue the fixture does not model.
const deposited7TDYResidueData = `[
  {"label_asym_id":"A","label_seq_id":84,"label_comp_id":"ILE","auth_asym_id":"A","auth_seq_id":84,"b_iso":30.1},
  {"label_asym_id":"A","label_seq_id":85,"label_comp_id":"MET","auth_asym_id":"A","auth_seq_id":85,"b_iso":31.2},
  {"label_asym_id":"A","label_seq_id":86,"label_comp_id":"GLU","auth_asym_id":"A","auth_seq_id":86,"b_iso":32.3},
  {"label_asym_id":"A","label_seq_id":87,"label_comp_id":"VAL","auth_asym_id":"A","auth_seq_id":87,"b_iso":33.4},
  {"label_asym_id":"A","label_seq_id":88,"label_comp_id":"GLU","auth_asym_id":"A","auth_seq_id":88,"b_iso":34.5},
  {"label_asym_id":"A","label_seq_id":89,"label_comp_id":"LYS","auth_asym_id":"A","auth_seq_id":89,"b_iso":35.6}
]`

// residueDataAttributes is the part of a model detail response the conformer_count test reads.
type residueDataAttributes struct {
	ResidueData        []map[string]any          `json:"residue_data"`
	ResidueDataSources map[string]map[string]any `json:"residue_data_sources"`
}

type residueDataDetail struct {
	Data struct {
		Attributes residueDataAttributes `json:"attributes"`
	} `json:"data"`
}

func Test_should_return_the_conformer_counts_the_residue_search_reads_when_model_detail_returns_residue_data(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if os.Getenv(integrationRunEnv) != "1" {
		t.Skip("set " + integrationRunEnv + "=1 to run integration tests")
	}

	// given: an archive entry whose Deposited model has RCSB's residue rows and a copied file, and a
	// qFit model of another entry, its file in our bucket and no rows of its own. Residue data
	// sources are on in the backend.
	root := repoRoot(t)
	backendBinaryPath := buildBackend(t, root)
	jobBinaryPath := buildCoordinateIndexJob(t, root)
	database, schemaEnv := setupMigratedSchema(t, root)
	auth := seedUserAndIssueToken(t, database)
	s3 := newS3Stub(t)
	defer s3.Close()
	backendEnv := append(append([]string{}, schemaEnv...), "DYNAMIC_PDB_RESIDUE_DATA_SOURCES_ENABLED=true")
	backend := startBackendWithEnv(t, root, backendBinaryPath, s3.URL(), backendEnv)
	deposited := readConformerFixture(t, root, "deposited_7TDY.cif")
	archive := seedArchiveModelWithResidueData(t, database, s3, deposited, deposited7TDYResidueData)
	qfitEntryID, _ := seedEntryRevision(t, database, auth.UserID, "active")
	qfitFile := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, qfitEntryID, "qfit_4hxp.cif", "mmcif",
		readConformerFixture(t, root, "qfit_4hxp.cif"))
	setModelType(t, database, qfitFile, "Multiconformer")
	markOwnStorage(t, database, qfitFile)
	activateModelsOfEntry(t, database, qfitEntryID)
	rowsEnv := append(append([]string{}, schemaEnv...),
		"DYNAMIC_PDB_COORDINATE_INDEX_ARCHIVE_FILES=true", "DYNAMIC_PDB_COORDINATE_INDEX_RESIDUE_ROWS=true")
	firstOutput := runCoordinateIndexJob(t, root, jobBinaryPath, s3.URL(), rowsEnv)
	require.Equal(t, "done", coordinateIndexStatus(t, database, archive.ArtifactID), firstOutput)
	require.Equal(t, "done", coordinateIndexStatus(t, database, qfitFile), firstOutput)
	before := modelResidueData(t, backend.URL, auth.AccessToken, archive.EntryID, archive.ModelID)
	for _, row := range before.ResidueData {
		require.NotContains(t, row, "conformer_count", "archive copies get no rows while their switch is off")
	}

	// when: the job runs with rows for archive copies and the residue-rows fill.
	fillEnv := append(append([]string{}, rowsEnv...),
		"DYNAMIC_PDB_COORDINATE_INDEX_RESIDUE_ROWS_ARCHIVE_COPIES=true", "DYNAMIC_PDB_COORDINATE_INDEX_RESIDUE_ROWS_FILL=true")
	output := runCoordinateIndexJob(t, root, jobBinaryPath, s3.URL(), fillEnv)

	// then: the archive copy is read again; RCSB's rows get the counts the residue search reads, the
	// residue the file does not model none, and every other value stays RCSB's.
	assert.Contains(t, output, "residue_rows_fill_sets_requeued=1", "the archive copy; the qFit file has its rows")
	assert.Equal(t, "done", coordinateIndexStatus(t, database, archive.ArtifactID), output)
	detail := modelResidueData(t, backend.URL, auth.AccessToken, archive.EntryID, archive.ModelID)
	assert.Equal(t, []string{"84 ILE 1", "85 MET 2", "86 GLU 1", "87 VAL 1", "88 GLU 1", "89 LYS -"}, residueConformerCounts(detail.ResidueData))
	assert.InDelta(t, 31.2, detail.ResidueData[1]["b_iso"], 1e-9)
	assert.Equal(t, conformerModels[1].rows, countsByTypeFromRows(detail.ResidueData), "equal to the search's histogram")
	assert.Equal(t, conformerModels[1].rows, residueCounts(t, database, archive.ArtifactID))
	assert.Equal(t, "computed", detail.ResidueDataSources["conformer_count"]["source"])
	assert.Equal(t, archive.ArtifactID.String(), detail.ResidueDataSources["conformer_count"]["artifact_id"])
	assert.Equal(t, "rcsb", detail.ResidueDataSources["b_iso"]["source"])

	// and the residue search finds the model by the residue the detail shows with two conformers.
	search := func(query string) []uuid.UUID {
		return searchModelFiles(t, database, backend.URL, auth.AccessToken, "/v1/models?"+query)
	}
	assert.Contains(t, search("residue_type=MET&residue_conformers_min=2"), archive.ArtifactID)
	assert.NotContains(t, search("residue_type=GLU&residue_conformers_min=2"), archive.ArtifactID)

	// and the qFit model, which has no rows of its own, returns its file's rows with the same counts.
	qfitModelID := modelOfFile(t, database, qfitFile)
	qfit := modelResidueData(t, backend.URL, auth.AccessToken, qfitEntryID, qfitModelID)
	assert.Equal(t, conformerModels[3].rows, countsByTypeFromRows(qfit.ResidueData))
	assert.Equal(t, conformerModels[3].rows, residueCounts(t, database, qfitFile))
	assert.Contains(t, search("residue_type=ASN&residue_conformers_min=2"), qfitFile)

	// and once a file is read again without rows (residue rows off), its kept rows are from another
	// read than the search's counts, so neither model shows a count: null, never a value the search
	// may count otherwise. The residue-rows fill reads both files again, and the counts are back.
	files := []uuid.UUID{archive.ArtifactID, qfitFile}
	modelsOfFiles := []struct{ entryID, modelID string }{{archive.EntryID, archive.ModelID}, {qfitEntryID, qfitModelID}}
	assertNoCounts := func(state string) {
		t.Helper()
		for _, model := range modelsOfFiles {
			hidden := modelResidueData(t, backend.URL, auth.AccessToken, model.entryID, model.modelID)
			require.NotEmpty(t, hidden.ResidueData, state, model.modelID)
			assert.Empty(t, countsByTypeFromRows(hidden.ResidueData), state, model.modelID)
			assert.NotContains(t, hidden.ResidueDataSources, "conformer_count", state, model.modelID)
		}
	}
	for _, artifactID := range files {
		markReadAgainWithoutRows(t, database, artifactID)
	}
	assertNoCounts("rows from an earlier read")
	repairOutput := runCoordinateIndexJob(t, root, jobBinaryPath, s3.URL(), fillEnv)
	assert.Contains(t, repairOutput, "residue_rows_fill_sets_requeued=2", "both files' rows are older than their last read")
	repaired := modelResidueData(t, backend.URL, auth.AccessToken, archive.EntryID, archive.ModelID)
	assert.Equal(t, conformerModels[1].rows, countsByTypeFromRows(repaired.ResidueData), "rows from the last read again")
	repairedQfit := modelResidueData(t, backend.URL, auth.AccessToken, qfitEntryID, qfitModelID)
	assert.Equal(t, conformerModels[3].rows, countsByTypeFromRows(repairedQfit.ResidueData))

	// and once the search counts neither file (as a read that saw an Ensemble revision using it
	// stores: scope ensemble_model_type, no histogram), neither model shows a count.
	for _, artifactID := range files {
		markReadAsEnsembleType(t, database, artifactID)
	}
	assert.NotContains(t, search("residue_type=MET&residue_conformers_min=2"), archive.ArtifactID)
	assertNoCounts("ensemble type")
}

// markReadAgainWithoutRows stores for a file what a later read stores while residue rows are off:
// a newer read time on its set, and its residue rows as they were.
func markReadAgainWithoutRows(t *testing.T, database integrationDB, artifactID uuid.UUID) {
	t.Helper()
	_, err := database.Conn.ExecContext(t.Context(),
		`update coordinate_index_sets set read_at = read_at + interval '1 minute' where artifact_id = $1`, artifactID)
	require.NoError(t, err)
}

// markReadAsEnsembleType stores for a file what a read stores when a revision using the file is an
// Ensemble: scope ensemble_model_type and no conformer counts.
func markReadAsEnsembleType(t *testing.T, database integrationDB, artifactID uuid.UUID) {
	t.Helper()
	runInTransactionForTest(t, database, func(transaction *sql.Tx) {
		_, err := transaction.ExecContext(t.Context(), `delete from coordinate_index_residue_counts where artifact_id = $1`, artifactID)
		require.NoError(t, err)
		_, err = transaction.ExecContext(t.Context(),
			`update coordinate_index_sets
			 set conformers = 'ensemble_model_type', read_as_ensemble_type = true,
			     residue_key = null, residues = null, multi_conformer_residues = null
			 where artifact_id = $1`, artifactID)
		require.NoError(t, err)
	})
}

func readConformerFixture(t *testing.T, root string, name string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(root, "lib", "cif", "testdata", "conformers", name))
	require.NoError(t, err)
	return string(content)
}

// seedArchiveModelWithResidueData seeds an archive entry with an active Deposited model whose
// revision holds residue rows (as the archive sync stores RCSB's) and whose file the checksum job
// copied into the S3 stub.
func seedArchiveModelWithResidueData(t *testing.T, database integrationDB, s3 *s3Stub, content string, residueData string) archiveModelFile {
	t.Helper()
	createdBy := dataSyncUserID
	createdAt := time.Now().Add(-time.Hour)
	fixture := archiveModelFile{EntryID: "entry-" + uuid.NewString(), PDBID: integrationPDBID(), ArtifactID: uuid.New()}
	fixture.ModelID = fixture.EntryID + "_m_001"
	modelMetadata := fmt.Sprintf(`{"external_refs":{"pdb":%q},"model_type":"Deposited","residue_data":%s}`, fixture.PDBID, residueData)
	objectPath := fmt.Sprintf("/dynamic-pdb/%s/models/%s/artifacts/%s/%s.cif", fixture.EntryID, fixture.ModelID, fixture.ArtifactID, fixture.PDBID)
	s3.recordBody(objectPath, []byte(content))
	statements := []struct {
		query string
		args  []any
	}{
		{`insert into entries(id, state, created_by, created_at) values ($1, 'active', $2, $3)`,
			[]any{fixture.EntryID, createdBy, createdAt}},
		{`insert into entry_revisions(
		    id, entry_id, revision_number, state, entry_state, published_at, title, metadata, created_by, created_at, updated_at
		  ) values ($1, $2, 1, 'active', 'active', $3, 'archive entry', $4::jsonb, $5, $3, $3)`,
			[]any{uuid.New(), fixture.EntryID, createdAt, fmt.Sprintf(`{"external_refs":{"pdb":%q}}`, fixture.PDBID), createdBy}},
		{`insert into artifacts(id, name, level, type, uri, sha256, format, size_bytes, metadata, created_by, created_at)
		  values ($1, $2, 'L2', 'model', $3, $4, 'cif', $5, '{}'::jsonb, $6, $7)`,
			[]any{fixture.ArtifactID, fixture.PDBID + ".cif", "https://files.rcsb.org/download/" + fixture.PDBID + ".cif",
				sha256Hex(content), len(content), createdBy, createdAt}},
		{`insert into artifact_checksums(artifact_id, status, sha256, size_bytes, stored_uri, copy_status, checked_at)
		  values ($1, 'verified', $2, $3, $4, 'copied', now())`,
			[]any{fixture.ArtifactID, sha256Hex(content), len(content), s3.URL() + objectPath}},
		{`insert into models(id, entry_id, state, created_by, created_at) values ($1, $2, 'active', $3, $4)`,
			[]any{fixture.ModelID, fixture.EntryID, createdBy, createdAt}},
		{`insert into model_revisions(
		    id, model_id, primary_artifact_id, revision_number, state, model_state, published_at,
		    title, metadata, created_by, created_at, updated_at
		  ) values ($1, $2, $3, 1, 'pending', 'active', $4, 'Deposited model', $5::jsonb, $6, $4, $4)`,
			[]any{uuid.New(), fixture.ModelID, fixture.ArtifactID, createdAt, modelMetadata, createdBy}},
		{`insert into model_revision_artifacts(model_revision_id, artifact_id)
		  select id, primary_artifact_id from model_revisions where model_id = $1`,
			[]any{fixture.ModelID}},
		// Files are linked before the revision is published, as in the app (V20261110170100).
		{`update model_revisions set state = 'active' where model_id = $1`, []any{fixture.ModelID}},
	}
	runInTransactionForTest(t, database, func(transaction *sql.Tx) {
		for _, statement := range statements {
			_, err := transaction.ExecContext(t.Context(), statement.query, statement.args...)
			require.NoError(t, err)
		}
	})
	return fixture
}

func modelResidueData(t *testing.T, backendURL string, token string, entryID string, modelID string) residueDataAttributes {
	t.Helper()
	return getJSON[residueDataDetail](t, backendURL+"/v1/entries/"+entryID+"/models/"+modelID, token).Data.Attributes
}

func modelOfFile(t *testing.T, database integrationDB, artifactID uuid.UUID) string {
	t.Helper()
	var modelID string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select model_id from model_revisions where primary_artifact_id = $1 and state = 'active'`, artifactID).Scan(&modelID))
	return modelID
}

// residueConformerCounts writes each whole-residue row as "label_seq_id label_comp_id count", with
// "-" for no count.
func residueConformerCounts(rows []map[string]any) []string {
	summaries := make([]string, 0, len(rows))
	for _, row := range rows {
		if _, conformer := row["label_alt_id"]; conformer {
			continue
		}
		count := "-"
		if value, ok := row["conformer_count"].(float64); ok {
			count = fmt.Sprint(int(value))
		}
		summaries = append(summaries, fmt.Sprintf("%v %v %s", row["label_seq_id"], row["label_comp_id"], count))
	}
	return summaries
}

// countsByTypeFromRows adds the whole-residue rows with a count up by residue type and count, as
// residueCounts writes the search's histogram: "type count xresidues".
func countsByTypeFromRows(rows []map[string]any) []string {
	totals := map[string]int{}
	for _, row := range rows {
		value, counted := row["conformer_count"].(float64)
		if _, conformer := row["label_alt_id"]; conformer || !counted {
			continue
		}
		totals[fmt.Sprintf("%v %d", row["label_comp_id"], int(value))]++
	}
	summaries := make([]string, 0, len(totals))
	for key, residues := range totals {
		summaries = append(summaries, fmt.Sprintf("%s x%d", key, residues))
	}
	sort.Strings(summaries)
	return summaries
}
