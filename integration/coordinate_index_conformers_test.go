package integration

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// conformerModel is one model of the conformer test: a real file cut to a few residues
// (lib/cif/testdata/conformers) and the model type its revision gets.
type conformerModel struct {
	file      string
	format    string
	modelType string
	// scope and rows are what the job stores for the file: rows as "type count xresidues".
	scope string
	key   string
	rows  []string
}

var conformerModels = []conformerModel{
	{"deposited_2CO3.cif", "mmcif", "Deposited", "counted", "label",
		[]string{"ASP 1 x1", "ILE 2 x1", "SER 1 x1", "VAL 1 x1", "VAL 2 x1"}},
	// A re-refinement: a second Deposited model of the same entry, from another file.
	{"deposited_7TDY.cif", "mmcif", "Deposited", "counted", "label",
		[]string{"GLU 1 x2", "ILE 1 x1", "MET 2 x1", "VAL 1 x1"}},
	{"single_conformer_5RGD.cif", "mmcif", "Single Conformer", "counted", "label",
		[]string{"ASP 1 x1", "GLN 2 x1", "ILE 1 x2", "LEU 1 x1", "SER 1 x2"}},
	{"qfit_4hxp.cif", "mmcif", "Multiconformer", "counted", "label",
		[]string{"ARG 2 x1", "ASN 1 x1", "ASN 2 x2", "GLN 1 x1", "LYS 1 x1", "LYS 2 x1", "PRO 2 x2", "SER 1 x1", "THR 2 x1"}},
	{"qfit_6llx.pdb", "pdb", "Multiconformer", "counted", "author",
		[]string{"ALA 1 x1", "LEU 1 x2", "SER 1 x1", "TYR 1 x1"}},
	// Ensembles get no counts: model frames, or one frame with whole-chain letters typed Ensemble.
	{"ensemble_5ai3.pdb", "pdb", "Ensemble", "ensemble_model_frames", "-", nil},
	{"altloc_ensemble_44PS.cif", "mmcif", "Ensemble", "ensemble_model_type", "-", nil},
}

func Test_should_store_conformer_counts_for_every_model_type_when_the_coordinate_index_job_reads_files(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if os.Getenv(integrationRunEnv) != "1" {
		t.Skip("set " + integrationRunEnv + "=1 to run integration tests")
	}

	// given: one entry with a model of every type, each file in our bucket. The job runs first with
	// conformer counts off, as before their switch-on, then with them and the conformer fill on.
	root := repoRoot(t)
	backendBinaryPath := buildBackend(t, root)
	jobBinaryPath := buildCoordinateIndexJob(t, root)
	database, schemaEnv := setupMigratedSchema(t, root)
	auth := seedUserAndIssueToken(t, database)
	s3 := newS3Stub(t)
	defer s3.Close()
	backend := startBackendWithEnv(t, root, backendBinaryPath, s3.URL(), schemaEnv)
	entryID, _ := seedEntryRevision(t, database, auth.UserID, "active")
	files := make([]uuid.UUID, 0, len(conformerModels))
	for _, model := range conformerModels {
		content, err := os.ReadFile(filepath.Join(root, "lib", "cif", "testdata", "conformers", model.file))
		require.NoError(t, err)
		artifactID := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, entryID, model.file, model.format, string(content))
		setModelType(t, database, artifactID, model.modelType)
		files = append(files, artifactID)
	}
	activateModelsOfEntry(t, database, entryID)
	// A second entry for 6LLX: its deposited mmCIF maps the qFit PDB file's author numbering to label
	// numbering (researchers' answer of 17 Nov, Q2). In the first entry, the oldest Deposited model's
	// file (2CO3, cut to _atom_site) has no scheme, so 6LLX stays keyed by author numbering there.
	mappedEntryID, _ := seedEntryRevision(t, database, auth.UserID, "active")
	createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, mappedEntryID, "6llx.cif", "mmcif", depositedSchemeFor6LLX)
	qfit6LLX, err := os.ReadFile(filepath.Join(root, "lib", "cif", "testdata", "conformers", "qfit_6llx.pdb"))
	require.NoError(t, err)
	mappedFile := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, mappedEntryID, "6llx_qfit.pdb", "pdb", string(qfit6LLX))
	setModelType(t, database, mappedFile, "Multiconformer")
	activateModelsOfEntry(t, database, mappedEntryID)
	countsOff := append(append([]string{}, schemaEnv...), "DYNAMIC_PDB_COORDINATE_INDEX_RESIDUE_COUNTS=false")
	firstOutput := runCoordinateIndexJob(t, root, jobBinaryPath, s3.URL(), countsOff)
	for _, artifactID := range files {
		require.Equal(t, "done", coordinateIndexStatus(t, database, artifactID), firstOutput)
		require.Equal(t, "-", conformerScope(t, database, artifactID), "no counts while they are off")
	}

	// when
	fillOn := append(append([]string{}, schemaEnv...), "DYNAMIC_PDB_COORDINATE_INDEX_RESIDUE_FILL=true")
	output := runCoordinateIndexJob(t, root, jobBinaryPath, s3.URL(), fillOn)

	// then: every file read again, with counts for the non-ensembles only, and its chains kept.
	assert.Contains(t, output, "residue_fill_sets_requeued=9")
	for index, model := range conformerModels {
		artifactID := files[index]
		assert.Equal(t, "done", coordinateIndexStatus(t, database, artifactID), model.file)
		assert.Equal(t, model.scope, conformerScope(t, database, artifactID), model.file)
		assert.Equal(t, model.key, residueKey(t, database, artifactID), model.file)
		assert.Equal(t, model.rows, residueCounts(t, database, artifactID), model.file)
		assert.NotEmpty(t, coordinateIndexChains(t, database, artifactID), model.file)
	}

	// and example search 1's residue part, as S4 will ask it: models with a residue of a type with
	// more than k conformations, never an Ensemble.
	assert.Equal(t, "mapped", residueKey(t, database, mappedFile), "6LLX through its entry's deposited mmCIF")
	assert.Equal(t, conformerModels[4].rows, residueCounts(t, database, mappedFile), "mapping renames residues, never recounts them")
	assert.Contains(t, setWarnings(t, database, files[4]), "has no _pdbx_poly_seq_scheme", "6LLX in the first entry")
	assert.ElementsMatch(t, []uuid.UUID{files[0]}, filesWithConformers(t, database, "VAL", 1))
	assert.ElementsMatch(t, []uuid.UUID{files[0], files[1], files[2]}, filesWithConformers(t, database, "ILE", 0))
	assert.ElementsMatch(t, []uuid.UUID{files[3]}, filesWithConformers(t, database, "ASN", 1))
	assert.Empty(t, filesWithConformers(t, database, "SER", 1), "44PS's serine has six letters, but it is an Ensemble")

	// and the same through GET /v1/models, where the residue filters are on (local config, S4):
	// deposited and multiconformer models match, an Ensemble never does.
	search := func(query string) []uuid.UUID {
		return searchModelFiles(t, database, backend.URL, auth.AccessToken, "/v1/models?"+query)
	}
	assert.ElementsMatch(t, []uuid.UUID{files[0]}, search("residue_type=VAL&residue_conformers_min=2"))
	assert.ElementsMatch(t, []uuid.UUID{files[0], files[1], files[2]}, search("residue_type=ile"))
	assert.ElementsMatch(t, []uuid.UUID{files[1]}, search("residue_type=MET&residue_conformers_min=2"), "the re-refinement")
	assert.ElementsMatch(t, []uuid.UUID{files[0], files[2]}, search("residue_type=GLN&residue_type=ILE&residue_conformers_min=2"))
	assert.ElementsMatch(t, []uuid.UUID{files[3]}, search("residue_type=ASN&residue_conformers_min=2&residues_min=2"))
	assert.Empty(t, search("residue_type=LEU&residue_conformers_min=2"), "6LLX's leucines have one conformer each")
	assert.Empty(t, search("residue_type=SER&residue_conformers_min=2"), "no ensemble ever matches")
	assert.Empty(t, search("residue_type=PHE"), "44PS's phenylalanine: its model is an Ensemble")

	// and a saved selection of that search holds the same models.
	selectionResponse := postJSON(t, backend.URL+"/v1/selections", "",
		map[string]any{"searches": []string{"residue_type=GLN&residue_type=ILE&residue_conformers_min=2"}})
	defer func() {
		assert.NoError(t, selectionResponse.Body.Close())
	}()
	require.Equal(t, http.StatusCreated, selectionResponse.StatusCode)
	var selection struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.NewDecoder(selectionResponse.Body).Decode(&selection))
	type selectionModels struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	held := getJSON[selectionModels](t, backend.URL+"/v1/selections/"+selection.Data.ID+"/models", "")
	heldFiles := make([]uuid.UUID, 0, len(held.Data))
	for _, model := range held.Data {
		var artifactID uuid.UUID
		require.NoError(t, database.Conn.QueryRowContext(t.Context(),
			`select primary_artifact_id from model_revisions where model_id = $1 and state = 'active'`, model.ID).Scan(&artifactID))
		heldFiles = append(heldFiles, artifactID)
	}
	assert.ElementsMatch(t, []uuid.UUID{files[0], files[2]}, heldFiles)
}

func Test_should_map_a_pdb_file_once_its_entrys_deposited_mmcif_is_copied(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if os.Getenv(integrationRunEnv) != "1" {
		t.Skip("set " + integrationRunEnv + "=1 to run integration tests")
	}

	// given: an archive entry whose Deposited model's file the checksum job has not copied yet, and a
	// qFit PDB file uploaded to it. The job reads the qFit file with conformer counts on.
	root := repoRoot(t)
	backendBinaryPath := buildBackend(t, root)
	jobBinaryPath := buildCoordinateIndexJob(t, root)
	database, schemaEnv := setupMigratedSchema(t, root)
	auth := seedUserAndIssueToken(t, database)
	s3 := newS3Stub(t)
	defer s3.Close()
	backend := startBackendWithEnv(t, root, backendBinaryPath, s3.URL(), schemaEnv)
	archive := seedArchiveModelFile(t, database, time.Now().Add(-time.Hour))
	qfit6LLX, err := os.ReadFile(filepath.Join(root, "lib", "cif", "testdata", "conformers", "qfit_6llx.pdb"))
	require.NoError(t, err)
	qfitFile := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, archive.EntryID, "6llx_qfit.pdb", "pdb", string(qfit6LLX))
	setModelType(t, database, qfitFile, "Multiconformer")
	activateModelsOfEntry(t, database, archive.EntryID)
	firstOutput := runCoordinateIndexJob(t, root, jobBinaryPath, s3.URL(), schemaEnv)
	require.Equal(t, "done", coordinateIndexStatus(t, database, qfitFile), firstOutput)
	require.Equal(t, "author", residueKey(t, database, qfitFile), "no copy of the deposited mmCIF to map through yet")
	require.Equal(t, "deposited_unavailable", residueMapping(t, database, qfitFile))
	require.Contains(t, setWarnings(t, database, qfitFile), "could not be located")

	// when: the checksum job records its copy of the deposited mmCIF, and the job runs again.
	objectPath := fmt.Sprintf("/dynamic-pdb/%s/models/%s/artifacts/%s/%s.cif", archive.EntryID, archive.ModelID, archive.ArtifactID, archive.PDBID)
	s3.recordBody(objectPath, []byte(depositedSchemeFor6LLX))
	_, err = database.Conn.ExecContext(t.Context(),
		`update artifact_checksums
		 set status = 'verified', sha256 = $2, size_bytes = $3, stored_uri = $4, copy_status = 'copied', checked_at = now()
		 where artifact_id = $1`,
		archive.ArtifactID, sha256Hex(depositedSchemeFor6LLX), len(depositedSchemeFor6LLX), s3.URL()+objectPath)
	require.NoError(t, err)
	output := runCoordinateIndexJob(t, root, jobBinaryPath, s3.URL(), schemaEnv)

	// then: the qFit file is read again and mapped through the copy; its counts are unchanged.
	assert.Contains(t, output, "deposited_file_sets_requeued=1")
	assert.Equal(t, "done", coordinateIndexStatus(t, database, qfitFile), output)
	assert.Equal(t, "mapped", residueKey(t, database, qfitFile))
	assert.Equal(t, "mapped", residueMapping(t, database, qfitFile))
	assert.Equal(t, conformerModels[4].rows, residueCounts(t, database, qfitFile))
}

// depositedSchemeFor6LLX is a deposited mmCIF for the 6LLX qFit fixture's residues A 175–179: one
// atom each, and the _pdbx_poly_seq_scheme mapping them to label chain A residues 1–5.
const depositedSchemeFor6LLX = `data_6LLX
loop_
_pdbx_poly_seq_scheme.asym_id
_pdbx_poly_seq_scheme.entity_id
_pdbx_poly_seq_scheme.seq_id
_pdbx_poly_seq_scheme.mon_id
_pdbx_poly_seq_scheme.pdb_seq_num
_pdbx_poly_seq_scheme.auth_seq_num
_pdbx_poly_seq_scheme.pdb_mon_id
_pdbx_poly_seq_scheme.pdb_strand_id
_pdbx_poly_seq_scheme.pdb_ins_code
A 1 1 LEU 175 175 LEU A .
A 1 2 LEU 176 176 LEU A .
A 1 3 SER 177 177 SER A .
A 1 4 ALA 178 178 ALA A .
A 1 5 TYR 179 179 TYR A .
#
loop_
_atom_site.group_PDB
_atom_site.type_symbol
_atom_site.label_atom_id
_atom_site.label_comp_id
_atom_site.label_asym_id
_atom_site.label_seq_id
_atom_site.auth_seq_id
_atom_site.auth_asym_id
_atom_site.pdbx_PDB_model_num
ATOM C CA LEU A 1 175 A 1
ATOM C CA LEU A 2 176 A 1
ATOM C CA SER A 3 177 A 1
ATOM C CA ALA A 4 178 A 1
ATOM C CA TYR A 5 179 A 1
#
`

func setWarnings(t *testing.T, database integrationDB, artifactID uuid.UUID) string {
	t.Helper()
	var warnings string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select warnings::text from coordinate_index_sets where artifact_id = $1`, artifactID).Scan(&warnings))
	return warnings
}

// setModelType gives the pending revision of the model using a file a model type, as an upload of
// that type would.
func setModelType(t *testing.T, database integrationDB, artifactID uuid.UUID, modelType string) {
	t.Helper()
	runInTransactionForTest(t, database, func(transaction *sql.Tx) {
		_, err := transaction.ExecContext(t.Context(),
			`update model_revisions set metadata = metadata || jsonb_build_object('model_type', cast($2 as text))
			 where primary_artifact_id = $1`, artifactID, modelType)
		require.NoError(t, err)
	})
}

func conformerScope(t *testing.T, database integrationDB, artifactID uuid.UUID) string {
	t.Helper()
	var scope string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select coalesce(conformers, '-') from coordinate_index_sets where artifact_id = $1`, artifactID).Scan(&scope))
	return scope
}

func residueKey(t *testing.T, database integrationDB, artifactID uuid.UUID) string {
	t.Helper()
	var key string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select coalesce(residue_key, '-') from coordinate_index_sets where artifact_id = $1`, artifactID).Scan(&key))
	return key
}

// residueCounts writes each count row of a file as "type count xresidues", nil when it has none.
func residueMapping(t *testing.T, database integrationDB, artifactID uuid.UUID) string {
	t.Helper()
	var mapping string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select coalesce(residue_mapping, '-') from coordinate_index_sets where artifact_id = $1`, artifactID).Scan(&mapping))
	return mapping
}

func residueCounts(t *testing.T, database integrationDB, artifactID uuid.UUID) []string {
	t.Helper()
	rows := textRows(t, database,
		`select residue_type || ' ' || conformer_count || ' x' || residues
		 from coordinate_index_residue_counts where artifact_id = $1 order by residue_type, conformer_count`, artifactID)
	if len(rows) == 0 {
		return nil
	}
	return rows
}

// filesWithConformers returns the files of active non-Ensemble models with a residue of a type
// with more than moreThan conformations.
func filesWithConformers(t *testing.T, database integrationDB, residueType string, moreThan int) []uuid.UUID {
	t.Helper()
	rows, err := database.Conn.QueryContext(t.Context(),
		`select distinct model_revisions.primary_artifact_id
		 from model_revisions
		 join coordinate_index_residue_counts counts on counts.artifact_id = model_revisions.primary_artifact_id
		 where model_revisions.state = 'active'
		   and coalesce(model_revisions.metadata ->> 'model_type', '') <> 'Ensemble'
		   and counts.residue_type = $1 and counts.conformer_count > $2`, residueType, moreThan)
	require.NoError(t, err)
	defer func() {
		assert.NoError(t, rows.Close())
	}()
	files := []uuid.UUID{}
	for rows.Next() {
		var artifactID uuid.UUID
		require.NoError(t, rows.Scan(&artifactID))
		files = append(files, artifactID)
	}
	require.NoError(t, rows.Err())
	return files
}
