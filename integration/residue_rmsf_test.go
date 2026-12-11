package integration

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rmsfModelDetail is the residue data of GET /v1/entries/{entry_id}/models/{model_id}, with rmsf.
type rmsfModelDetail struct {
	Data struct {
		Attributes struct {
			ResidueData []struct {
				LabelAsymID string   `json:"label_asym_id"`
				LabelSeqID  int      `json:"label_seq_id"`
				LabelCompID string   `json:"label_comp_id"`
				LabelAltID  string   `json:"label_alt_id"`
				RMSF        *float64 `json:"rmsf"`
			} `json:"residue_data"`
			ResidueDataSources map[string]residueValueSource `json:"residue_data_sources"`
		} `json:"attributes"`
	} `json:"data"`
}

// rmsfGolden is lib/cif/testdata/rmsf/rmsf-golden.json: the RMSF of each residue of the test files
// as an independent script computes it.
func rmsfGolden(t *testing.T, root string) map[string]map[string]float64 {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(root, "lib", "cif", "testdata", "rmsf", "rmsf-golden.json"))
	require.NoError(t, err)
	var golden map[string]map[string]float64
	require.NoError(t, json.Unmarshal(content, &golden))
	return golden
}

func Test_should_return_rmsf_with_its_method_only_when_the_model_is_an_ensemble_of_an_x_ray_entry(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if os.Getenv(integrationRunEnv) != "1" {
		t.Skip("set " + integrationRunEnv + "=1 to run integration tests")
	}

	// given: an X-ray entry (between an older edit, rejected, and a newer one, pending, that name
	// another method) with a Deposited model (its deposited mmCIF numbers 194L's residues), two
	// Ensembles (five model frames of 194L in PDB format, typed Ensemble, and 44PS, one model whose
	// residues all carry letters A-F, an Ensemble by its member_count alone) and two Multiconformer
	// models (the same 44PS file, and a qFit model); and
	// an entry that states no method (between two such edits that name X-ray) with the 44PS file as
	// an Ensemble. Each file is in our bucket.
	root := repoRoot(t)
	backendBinaryPath := buildBackend(t, root)
	jobBinaryPath := buildCoordinateIndexJob(t, root)
	database, schemaEnv := setupMigratedSchema(t, root)
	auth := seedUserAndIssueToken(t, database)
	s3 := newS3Stub(t)
	defer s3.Close()
	sourcesOn := append(append([]string{}, schemaEnv...), "DYNAMIC_PDB_RESIDUE_DATA_SOURCES_ENABLED=true")
	backend := startBackendWithEnv(t, root, backendBinaryPath, s3.URL(), sourcesOn)
	testdata := func(path string) string {
		content, err := os.ReadFile(filepath.Join(root, "lib", "cif", "testdata", path))
		require.NoError(t, err)
		return string(content)
	}
	xrayEntryID, _ := seedEntryRevision(t, database, auth.UserID, "active")
	setEntryMethod(t, database, xrayEntryID, "X-ray crystallography")
	deposited := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, xrayEntryID, "194l.cif", "mmcif", depositedSchemeFor194L)
	frameContent := testdata("rmsf/ensemble_194l_trimmed.pdb")
	frameEnsemble := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, xrayEntryID, "194l_final_ensemble.pdb", "pdb", frameContent)
	setModelType(t, database, frameEnsemble, "Ensemble")
	letterEnsemble := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, xrayEntryID, "44ps_ensemble.cif", "mmcif", testdata("conformers/altloc_ensemble_44PS.cif"))
	setMemberCountWithoutModelType(t, database, letterEnsemble, 6)
	lettersAsMulticonformer := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, xrayEntryID, "44ps_qfit.cif", "mmcif", testdata("conformers/altloc_ensemble_44PS.cif"))
	setModelType(t, database, lettersAsMulticonformer, "Multiconformer")
	qfit := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, xrayEntryID, "qfit_4hxp.cif", "mmcif", testdata("conformers/qfit_4hxp.cif"))
	setModelType(t, database, qfit, "Multiconformer")
	activateModelsOfEntry(t, database, xrayEntryID)
	surroundActiveRevisionWithEdits(t, database, xrayEntryID, auth.UserID, "Solution NMR")
	noMethodEntryID, _ := seedEntryRevision(t, database, auth.UserID, "active")
	noMethodEnsemble := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, noMethodEntryID, "44ps_ensemble.cif", "mmcif", testdata("conformers/altloc_ensemble_44PS.cif"))
	setModelType(t, database, noMethodEnsemble, "Ensemble")
	activateModelsOfEntry(t, database, noMethodEntryID)
	surroundActiveRevisionWithEdits(t, database, noMethodEntryID, auth.UserID, "X-ray crystallography")
	files := []uuid.UUID{deposited, frameEnsemble, letterEnsemble, lettersAsMulticonformer, qfit, noMethodEnsemble}
	for _, artifactID := range files {
		markOwnStorage(t, database, artifactID)
	}

	// when
	rowsOn := append(append([]string{}, schemaEnv...), "DYNAMIC_PDB_COORDINATE_INDEX_RESIDUE_ROWS=true")
	output := runCoordinateIndexJob(t, root, jobBinaryPath, s3.URL(), rowsOn)

	// then: every file has its rows; the read computes rmsf for every file of two or more members
	// and records its rule, whatever the model's type.
	for _, artifactID := range files {
		require.Equal(t, "done", coordinateIndexStatus(t, database, artifactID), output)
		require.Equal(t, 1, residueValueSetCount(t, database, artifactID), output)
	}
	assert.True(t, setRecordsRMSFRule(t, database, frameEnsemble))
	assert.True(t, setRecordsRMSFRule(t, database, lettersAsMulticonformer), "the read does not know the model type")
	assert.False(t, setRecordsRMSFRule(t, database, qfit), "a qFit model's letters are not on every residue")
	assert.False(t, setRecordsRMSFRule(t, database, deposited), "one model, no letters")

	// and the Ensemble of model frames gives each residue the independent script's value, in the
	// label numbering of its entry's deposited mmCIF, with a source that names the rule.
	golden := rmsfGolden(t, root)
	frameDetail := getModelDetail[rmsfModelDetail](t, backend.URL, auth.AccessToken, xrayEntryID, database, frameEnsemble).Data.Attributes
	require.Len(t, frameDetail.ResidueData, 10)
	for _, row := range frameDetail.ResidueData {
		expected := golden["ensemble_194l_trimmed.pdb"][fmt.Sprintf("author|A|%d||%s", row.LabelSeqID, row.LabelCompID)]
		require.NotNil(t, row.RMSF, "%d %s", row.LabelSeqID, row.LabelCompID)
		assert.InDelta(t, expected, *row.RMSF, 1e-6, "%d %s", row.LabelSeqID, row.LabelCompID)
	}
	rmsf := frameDetail.ResidueDataSources["rmsf"]
	assert.Equal(t, "computed", rmsf.Source)
	assert.Equal(t, "dynamic-pdb/lib/cif", rmsf.SoftwareName)
	assert.Equal(t, rmsf.Parameters["rules_version"], rmsf.SoftwareVersion, "the RMSF rule's own version")
	assert.NotEmpty(t, rmsf.RunID)
	assert.Equal(t, frameEnsemble.String(), rmsf.ArtifactID)
	assert.Equal(t, sha256Hex(frameContent), rmsf.SHA256)
	assert.Equal(t, "model_frames", rmsf.Parameters["members_from"])
	assert.InDelta(t, 5, rmsf.Parameters["member_count"], 0)
	assert.Equal(t, "none", rmsf.Parameters["superposition"])
	assert.Equal(t, "pooled over 5 members, equal weights", rmsf.Parameters["pooling"], "rmsf's own pooling, not the rows' b_iso's")
	assert.Equal(t, "pooled over 5 members, no member weights; occupancy-weighted over their atoms",
		frameDetail.ResidueDataSources["b_iso"].Parameters["pooling"])
	assert.InDelta(t, 5, rmsf.Parameters["members"], 0, "the same members as the rows' b_iso")
	assert.Equal(t, "Å", rmsf.Parameters["unit"])
	for _, key := range []string{"atom_selection", "atom_match", "per_atom", "aggregation"} {
		assert.NotEmpty(t, rmsf.Parameters[key], key)
	}
	assert.Equal(t, "mapped", rmsf.Parameters["file_residue_key"])
	assert.Equal(t, deposited.String(), rmsf.Parameters["residue_mapping_file"], "the deposited mmCIF that numbered it")

	// and the Ensemble of letters gives each residue's whole-residue row the script's value; its
	// letters are members, not conformers, so it has no conformer rows.
	letterDetail := getModelDetail[rmsfModelDetail](t, backend.URL, auth.AccessToken, xrayEntryID, database, letterEnsemble).Data.Attributes
	require.Len(t, letterDetail.ResidueData, 3)
	for _, row := range letterDetail.ResidueData {
		require.Empty(t, row.LabelAltID, "an Ensemble has no conformer rows: %d %s", row.LabelSeqID, row.LabelAltID)
		expected := golden["altloc_ensemble_44PS.cif"][fmt.Sprintf("label|%s|%d|%s", row.LabelAsymID, row.LabelSeqID, row.LabelCompID)]
		require.NotNil(t, row.RMSF, "%d %s", row.LabelSeqID, row.LabelCompID)
		assert.InDelta(t, expected, *row.RMSF, 1e-6, "%d %s", row.LabelSeqID, row.LabelCompID)
	}
	letterRMSF := letterDetail.ResidueDataSources["rmsf"]
	assert.Equal(t, "altloc_letters", letterRMSF.Parameters["members_from"])
	assert.Equal(t, "pooled over 6 members, equal weights", letterRMSF.Parameters["pooling"])

	// and no other model shows rmsf or its source: not a Multiconformer model whose file has one,
	// not the qFit or Deposited model, not an Ensemble of an entry whose active revision does not
	// say X-ray (though its edits do).
	for name, model := range map[string]struct {
		entryID    string
		artifactID uuid.UUID
	}{
		"Multiconformer with whole-chain letters": {xrayEntryID, lettersAsMulticonformer},
		"qFit Multiconformer":                     {xrayEntryID, qfit},
		"Deposited":                               {xrayEntryID, deposited},
		"Ensemble of an entry with no method":     {noMethodEntryID, noMethodEnsemble},
	} {
		detail := getModelDetail[rmsfModelDetail](t, backend.URL, auth.AccessToken, model.entryID, database, model.artifactID).Data.Attributes
		require.NotEmpty(t, detail.ResidueData, name)
		for _, row := range detail.ResidueData {
			assert.Nil(t, row.RMSF, "%s: %d %s", name, row.LabelSeqID, row.LabelAltID)
		}
		assert.NotContains(t, detail.ResidueDataSources, "rmsf", name)
	}
}

// setMemberCountWithoutModelType makes the pending revision of the model using a file an Ensemble
// by its member_count alone: no model_type, which validation allows with a member_count.
func setMemberCountWithoutModelType(t *testing.T, database integrationDB, artifactID uuid.UUID, count int) {
	t.Helper()
	runInTransactionForTest(t, database, func(transaction *sql.Tx) {
		_, err := transaction.ExecContext(t.Context(),
			`update model_revisions set metadata = (metadata - 'model_type') || jsonb_build_object('member_count', cast($2 as int))
			 where primary_artifact_id = $1`, artifactID, count)
		require.NoError(t, err)
	})
}

// setEntryMethod gives every revision of an entry a method, as the archive import writes it.
func setEntryMethod(t *testing.T, database integrationDB, entryID string, method string) {
	t.Helper()
	runInTransactionForTest(t, database, func(transaction *sql.Tx) {
		_, err := transaction.ExecContext(t.Context(),
			`update entry_revisions set metadata = metadata || jsonb_build_object('method', cast($2 as text))
			 where entry_id = $1`, entryID, method)
		require.NoError(t, err)
	})
}

// surroundActiveRevisionWithEdits puts an entry's active revision between two edits that name a
// method: an older one, rejected (revision 1), and a newer one, pending (revision 3). The entry is
// still what its active revision (now revision 2) says; only the edits get the method, so give the
// active revision its own (setEntryMethod) before, not after.
func surroundActiveRevisionWithEdits(t *testing.T, database integrationDB, entryID string, createdBy string, method string) {
	t.Helper()
	now := time.Now().UTC()
	edits := []struct {
		revisionNumber int
		state          string
		createdAt      time.Time
	}{
		{revisionNumber: 1, state: "rejected", createdAt: now.Add(-2 * time.Hour)},
		{revisionNumber: 3, state: "pending", createdAt: now},
	}
	runInTransactionForTest(t, database, func(transaction *sql.Tx) {
		_, err := transaction.ExecContext(t.Context(),
			`update entry_revisions set revision_number = 2, created_at = $2, updated_at = $2
			 where entry_id = $1 and state = 'active'`, entryID, now.Add(-time.Hour))
		require.NoError(t, err)
		for _, edit := range edits {
			_, err := transaction.ExecContext(t.Context(),
				`insert into entry_revisions(
				   id, entry_id, revision_number, state, entry_state, title, metadata, created_by, created_at, updated_at
				 ) values ($1, $2, $3, $4, 'active', 'edit naming another method',
				   jsonb_build_object('method', cast($5 as text)), $6, $7, $7)`,
				uuid.New(), entryID, edit.revisionNumber, edit.state, method, createdBy, edit.createdAt)
			require.NoError(t, err)
		}
	})
}

// setRecordsRMSFRule reports whether the run of a file's residue rows records the rmsf rule, which
// the job writes only for rows with rmsf.
func setRecordsRMSFRule(t *testing.T, database integrationDB, artifactID uuid.UUID) bool {
	t.Helper()
	var recorded bool
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select coalesce(runs.parameters->'fields' ? 'rmsf', false)
		 from residue_value_sets join runs on runs.id = residue_value_sets.run_id
		 where residue_value_sets.artifact_id = $1`, artifactID).Scan(&recorded))
	return recorded
}

// getModelDetail is GET /v1/entries/{entry_id}/models/{model_id} for the active model using a file.
func getModelDetail[T any](t *testing.T, backendURL string, token string, entryID string, database integrationDB, artifactID uuid.UUID) T {
	t.Helper()
	var modelID string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select model_id from model_revisions where primary_artifact_id = $1 and state = 'active'`, artifactID).Scan(&modelID))
	return getJSON[T](t, backendURL+"/v1/entries/"+entryID+"/models/"+modelID, token)
}

// depositedSchemeFor194L is the part of 194L's deposited mmCIF that numbers the residues of
// lib/cif/testdata/rmsf/ensemble_194l_trimmed.pdb (chain A, author numbers 1-10), with one alpha
// carbon each.
const depositedSchemeFor194L = `data_194L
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
A 1 1 LYS 1 1 LYS A .
A 1 2 VAL 2 2 VAL A .
A 1 3 PHE 3 3 PHE A .
A 1 4 GLY 4 4 GLY A .
A 1 5 ARG 5 5 ARG A .
A 1 6 CYS 6 6 CYS A .
A 1 7 GLU 7 7 GLU A .
A 1 8 LEU 8 8 LEU A .
A 1 9 ALA 9 9 ALA A .
A 1 10 ALA 10 10 ALA A .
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
_atom_site.Cartn_x
_atom_site.Cartn_y
_atom_site.Cartn_z
_atom_site.pdbx_PDB_model_num
ATOM C CA LYS A 1 1 A 2.511 10.485 8.945 1
ATOM C CA VAL A 2 2 A 3.8 10 8 1
ATOM C CA PHE A 3 3 A 5.1 10 8 1
ATOM C CA GLY A 4 4 A 6.4 10 8 1
ATOM C CA ARG A 5 5 A 7.7 10 8 1
ATOM C CA CYS A 6 6 A 9.0 10 8 1
ATOM C CA GLU A 7 7 A 10.3 10 8 1
ATOM C CA LEU A 8 8 A 11.6 10 8 1
ATOM C CA ALA A 9 9 A 12.9 10 8 1
ATOM C CA ALA A 10 10 A 14.2 10 8 1
#
`
