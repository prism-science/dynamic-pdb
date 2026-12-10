package integration

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// residueRow is one row of residue_data as GET /v1/entries/{entry_id}/models/{model_id} gives it.
type residueRow struct {
	LabelAsymID     string   `json:"label_asym_id"`
	LabelSeqID      int      `json:"label_seq_id"`
	LabelCompID     string   `json:"label_comp_id"`
	LabelAltID      string   `json:"label_alt_id"`
	AuthAsymID      string   `json:"auth_asym_id"`
	AuthSeqID       *int     `json:"auth_seq_id"`
	ResidueKey      string   `json:"residue_key"`
	BIso            *float64 `json:"b_iso"`
	Occupancy       *float64 `json:"occupancy"`
	ConformerCount  *int     `json:"conformer_count"`
	UniProtPosition *string  `json:"uniprot_position"`
	RSCC            *float64 `json:"rscc"`
}

type residueValueSource struct {
	Source          string            `json:"source"`
	SoftwareName    string            `json:"software_name"`
	SoftwareVersion string            `json:"software_version"`
	RunID           string            `json:"run_id"`
	ArtifactID      string            `json:"artifact_id"`
	SHA256          string            `json:"sha256"`
	Feature         string            `json:"feature"`
	Parameters      map[string]any    `json:"parameters"`
	Definitions     map[string]string `json:"definitions"`
}

type residueModelDetail struct {
	Data struct {
		Attributes struct {
			ResidueData        []residueRow                  `json:"residue_data"`
			ResidueDataSources map[string]residueValueSource `json:"residue_data_sources"`
		} `json:"attributes"`
	} `json:"data"`
}

func Test_should_give_a_models_residue_rows_from_its_file_with_their_sources_when_residue_rows_are_filled(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if os.Getenv(integrationRunEnv) != "1" {
		t.Skip("set " + integrationRunEnv + "=1 to run integration tests")
	}

	// given: one entry with a Deposited model whose revision carries RCSB's rows, a qFit model and an
	// Ensemble written as one frame with whole-chain letters; a second entry with a PDB-format
	// Ensemble of two frames, numbered through that entry's deposited mmCIF. Each file is in our
	// bucket. The job reads them first with residue rows off, as before their switch-on.
	// The rows are then read with member reports on, so the two-frame Ensemble also gets its report.
	root := repoRoot(t)
	backendBinaryPath := buildBackend(t, root)
	jobBinaryPath := buildCoordinateIndexJob(t, root)
	database, schemaEnv := setupMigratedSchema(t, root)
	auth := seedUserAndIssueToken(t, database)
	s3 := newS3Stub(t)
	defer s3.Close()
	sourcesOn := append(append([]string{}, schemaEnv...), "DYNAMIC_PDB_RESIDUE_DATA_SOURCES_ENABLED=true")
	backend := startBackendWithEnv(t, root, backendBinaryPath, s3.URL(), sourcesOn)
	entryID, _ := seedEntryRevision(t, database, auth.UserID, "active")
	readFixture := func(name string) string {
		content, err := os.ReadFile(filepath.Join(root, "lib", "cif", "testdata", "conformers", name))
		require.NoError(t, err)
		return string(content)
	}
	deposited := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, entryID, "deposited_2CO3.cif", "mmcif", readFixture("deposited_2CO3.cif"))
	setDepositedResidueData(t, database, deposited,
		`[{"label_asym_id": "A", "label_seq_id": 15, "label_comp_id": "LYS", "auth_asym_id": "A", "auth_seq_id": 57, "uniprot_position": "120", "rscc": 0.91}]`)
	qfitContent := readFixture("qfit_4hxp.cif")
	qfit := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, entryID, "qfit_4hxp.cif", "mmcif", qfitContent)
	setModelType(t, database, qfit, "Multiconformer")
	ensemble := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, entryID, "altloc_ensemble_44PS.cif", "mmcif", readFixture("altloc_ensemble_44PS.cif"))
	setModelType(t, database, ensemble, "Ensemble")
	activateModelsOfEntry(t, database, entryID)
	mappedEntryID, _ := seedEntryRevision(t, database, auth.UserID, "active")
	mappedDeposited := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, mappedEntryID, "6llx.cif", "mmcif", depositedSchemeFor6LLX)
	frame := strings.TrimSuffix(readFixture("qfit_6llx.pdb"), "END\n")
	pdbEnsemble := createModelWithStoredFile(t, backend.URL, auth.AccessToken, s3, mappedEntryID, "6llx_ensemble.pdb", "pdb",
		"MODEL        1\n"+frame+"ENDMDL\nMODEL        2\n"+frame+"ENDMDL\nEND\n")
	setModelType(t, database, pdbEnsemble, "Ensemble")
	activateModelsOfEntry(t, database, mappedEntryID)
	files := []uuid.UUID{deposited, qfit, ensemble, mappedDeposited, pdbEnsemble}
	for _, artifactID := range files {
		markOwnStorage(t, database, artifactID)
	}
	firstOutput := runCoordinateIndexJob(t, root, jobBinaryPath, s3.URL(), schemaEnv)
	for _, artifactID := range files {
		require.Equal(t, "done", coordinateIndexStatus(t, database, artifactID), firstOutput)
		require.Zero(t, residueValueSetCount(t, database, artifactID), "no rows while they are off")
	}
	require.Empty(t, modelDetail(t, backend.URL, auth.AccessToken, entryID, database, qfit).Data.Attributes.ResidueData,
		"a model with no rows of its own and no stored rows has none")

	// when
	rowsOn := append(append([]string{}, schemaEnv...),
		"DYNAMIC_PDB_COORDINATE_INDEX_RESIDUE_ROWS=true", "DYNAMIC_PDB_COORDINATE_INDEX_RESIDUE_ROWS_FILL=true",
		"DYNAMIC_PDB_COORDINATE_INDEX_RESIDUE_MEMBER_REPORTS=true")
	output := runCoordinateIndexJob(t, root, jobBinaryPath, s3.URL(), rowsOn)

	// then: every file read again, its rows stored under one run.
	assert.Contains(t, output, "residue_rows_fill_sets_requeued=5")
	for _, artifactID := range files {
		assert.Equal(t, "done", coordinateIndexStatus(t, database, artifactID), output)
		assert.Equal(t, 1, residueValueSetCount(t, database, artifactID), output)
	}

	// and the qFit model gives its file's rows: a whole-residue row first, then a row per conformer;
	// a split residue's occupancy only on its conformer rows, a residue without letters' on its
	// whole-residue row.
	qfitDetail := modelDetail(t, backend.URL, auth.AccessToken, entryID, database, qfit).Data.Attributes
	require.NotEmpty(t, qfitDetail.ResidueData)
	assertWholeRowsFirst(t, qfitDetail.ResidueData)
	split := map[string]bool{}
	for _, row := range qfitDetail.ResidueData {
		if row.LabelAltID != "" {
			split[fmt.Sprintf("%s %d %s", row.LabelAsymID, row.LabelSeqID, row.LabelCompID)] = true
		}
	}
	splitResidues, wholeResidues := 0, 0
	for _, row := range qfitDetail.ResidueData {
		assert.Equal(t, "label", row.ResidueKey)
		if row.LabelAltID != "" {
			assert.Nil(t, row.ConformerCount, "a conformer row never repeats the count")
			assert.NotNil(t, row.Occupancy, "a conformer row has its letter's mean occupancy")
			continue
		}
		require.NotNil(t, row.ConformerCount, "a whole-residue row of a qFit model has its count")
		if split[fmt.Sprintf("%s %d %s", row.LabelAsymID, row.LabelSeqID, row.LabelCompID)] {
			assert.Nil(t, row.Occupancy, "a split residue's occupancy is on its conformer rows")
			splitResidues++
		} else {
			assert.NotNil(t, row.Occupancy, "a residue without letters has its mean occupancy")
			wholeResidues++
		}
	}
	assert.Positive(t, splitResidues)
	assert.Positive(t, wholeResidues)
	lysine := wholeRow(t, qfitDetail.ResidueData, "A", 15)
	require.NotNil(t, lysine.UniProtPosition, "joined from the Deposited model's rows by author numbering")
	assert.Equal(t, "120", *lysine.UniProtPosition)
	bIso := qfitDetail.ResidueDataSources["b_iso"]
	assert.Equal(t, "computed", bIso.Source)
	assert.Equal(t, "dynamic-pdb/lib/cif", bIso.SoftwareName)
	assert.NotEmpty(t, bIso.SoftwareVersion)
	assert.NotEmpty(t, bIso.RunID)
	assert.Equal(t, qfit.String(), bIso.ArtifactID)
	assert.Equal(t, sha256Hex(qfitContent), bIso.SHA256)
	assert.Contains(t, bIso.Parameters, "whole_residue_row")
	assert.Equal(t, map[string]string{"whole_residue": "weighted_mean", "conformer": "weighted_mean"}, bIso.Definitions)
	assert.Equal(t, map[string]string{"whole_residue": "average_occupancy", "conformer": "average_occupancy"},
		qfitDetail.ResidueDataSources["occupancy"].Definitions)
	assert.Equal(t, "computed", qfitDetail.ResidueDataSources["conformer_count"].Source)
	assert.Empty(t, qfitDetail.ResidueDataSources["conformer_count"].Definitions)
	assert.Equal(t, "rcsb", qfitDetail.ResidueDataSources["uniprot_position"].Source)
	// and each residue's conformer_count is the one the residue filter counts.
	histogram := map[string]int{}
	for _, row := range qfitDetail.ResidueData {
		if row.LabelAltID == "" {
			histogram[fmt.Sprintf("%s %d", row.LabelCompID, *row.ConformerCount)]++
		}
	}
	rowCounts := make([]string, 0, len(histogram))
	for key, residues := range histogram {
		rowCounts = append(rowCounts, fmt.Sprintf("%s x%d", key, residues))
	}
	assert.ElementsMatch(t, residueCounts(t, database, qfit), rowCounts)

	// and the Ensemble gives whole-residue rows only, with no conformer count and no occupancy: its
	// letters are members, not conformers. One frame, so no member report.
	ensembleDetail := modelDetail(t, backend.URL, auth.AccessToken, entryID, database, ensemble).Data.Attributes
	require.NotEmpty(t, ensembleDetail.ResidueData)
	for _, row := range ensembleDetail.ResidueData {
		description := fmt.Sprintf("%s %d %s", row.LabelAsymID, row.LabelSeqID, row.LabelAltID)
		assert.Empty(t, row.LabelAltID, description)
		assert.Nil(t, row.ConformerCount, description)
		assert.Nil(t, row.Occupancy, description)
	}
	assert.NotContains(t, ensembleDetail.ResidueDataSources, "conformer_count")
	assert.NotContains(t, ensembleDetail.ResidueDataSources, "occupancy")
	assert.Equal(t, map[string]string{"whole_residue": "weighted_mean"}, ensembleDetail.ResidueDataSources["b_iso"].Definitions)
	assert.Empty(t, runFiles(t, database, ensembleDetail.ResidueDataSources["b_iso"].RunID))
	assert.Empty(t, runFiles(t, database, qfitDetail.ResidueDataSources["b_iso"].RunID), "one frame, so no member report")

	// and the PDB-format Ensemble gives one whole-residue row per residue, over both frames, in the
	// label numbering its entry's deposited mmCIF gives, with no conformer rows and no count.
	pdbEnsembleDetail := modelDetail(t, backend.URL, auth.AccessToken, mappedEntryID, database, pdbEnsemble).Data.Attributes
	summaries := make([]string, 0, len(pdbEnsembleDetail.ResidueData))
	for _, row := range pdbEnsembleDetail.ResidueData {
		require.NotNil(t, row.AuthSeqID)
		assert.Empty(t, row.LabelAltID)
		assert.Nil(t, row.ConformerCount)
		summaries = append(summaries, fmt.Sprintf("%s %d %s auth %d %s", row.LabelAsymID, row.LabelSeqID, row.LabelCompID, *row.AuthSeqID, row.ResidueKey))
	}
	assert.Equal(t, []string{
		"A 1 LEU auth 175 mapped", "A 2 LEU auth 176 mapped", "A 3 SER auth 177 mapped", "A 4 ALA auth 178 mapped", "A 5 TYR auth 179 mapped",
	}, summaries)
	ensembleBIso := pdbEnsembleDetail.ResidueDataSources["b_iso"]
	assert.Equal(t, "computed", ensembleBIso.Source)
	assert.Equal(t, "mapped", ensembleBIso.Parameters["file_residue_key"])
	assert.Equal(t, "mapped", ensembleBIso.Parameters["residue_mapping"])
	assert.Equal(t, mappedDeposited.String(), ensembleBIso.Parameters["residue_mapping_file"], "the deposited mmCIF that mapped it")
	assert.InDelta(t, 2, ensembleBIso.Parameters["members"], 0)
	memberCount := indexedMemberCount(t, database, pdbEnsemble)
	require.NotNil(t, memberCount)
	assert.InDelta(t, *memberCount, ensembleBIso.Parameters["members"], 0, "the rows pool the file's member count")
	assert.Equal(t, "pooled over 2 members, no member weights; occupancy-weighted over their atoms", ensembleBIso.Parameters["pooling"])
	assert.Equal(t, map[string]string{"whole_residue": "weighted_mean"}, ensembleBIso.Definitions)
	// b_iso is the occupancy-weighted mean over both members' heavy atoms: SER 177 has three atoms
	// at 1.00, three of letter A at 0.08 and three of letter B at 0.92, so sum(occupancy x B) / 6.
	serine := wholeRow(t, pdbEnsembleDetail.ResidueData, "A", 3)
	require.NotNil(t, serine.BIso)
	assert.InDelta(t, 7.2062, *serine.BIso, 0.001)
	assert.Nil(t, serine.Occupancy)

	// and the two-frame Ensemble's run has its member report: written next to the model's files,
	// read from the model file, one row per member and residue and one per letter where the member
	// splits it, with wwPDB's OWAB (sum(occupancy x B) / atoms) and average occupancy (this file has
	// no hydrogens).
	reportRunFiles := runFiles(t, database, ensembleBIso.RunID)
	assert.Equal(t, []string{"input " + pdbEnsemble.String(), "output residue-member-report.csv.gz"}, reportRunFiles)
	var reportURI string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select artifacts.uri from run_artifacts join artifacts on artifacts.id = run_artifacts.artifact_id
		 where run_artifacts.run_id = $1 and run_artifacts.direction = 'output'`, ensembleBIso.RunID).Scan(&reportURI))
	report, stored := s3.body(strings.TrimPrefix(reportURI, s3.URL()))
	require.True(t, stored, "the run's report is in our bucket at %s", reportURI)
	header, reportRows := readMemberReport(t, report)
	assert.Equal(t, []string{
		"PDB_model_num", "label_asym_id", "label_seq_id", "label_comp_id", "label_alt_id", "OWAB", "average_occupancy",
	}, header)
	type memberRow struct {
		keys      string
		owab      float64
		occupancy float64
	}
	member := []memberRow{
		{"A 1 LEU ", 6.695, 1}, {"A 2 LEU ", 6.45375, 1},
		{"A 3 SER A", 4.804133, 0.666667}, {"A 3 SER B", 4.804133, 0.666667},
		{"A 4 ALA ", 6.05, 1}, {"A 5 TYR ", 7.005833, 1},
	}
	require.Len(t, reportRows, 2*len(member))
	for index, row := range reportRows {
		model := 1 + index/len(member)
		want := member[index%len(member)]
		assert.Equal(t, fmt.Sprintf("%d %s", model, want.keys), strings.Join(row[:5], " "), "row %d", index)
		assert.InDelta(t, want.owab, parseReportValue(t, row[5]), 0.001, "row %d owab", index)
		assert.InDelta(t, want.occupancy, parseReportValue(t, row[6]), 0.001, "row %d occupancy", index)
	}

	// and the Deposited model keeps RCSB's rows, never its file's.
	depositedDetail := modelDetail(t, backend.URL, auth.AccessToken, entryID, database, deposited).Data.Attributes
	require.Len(t, depositedDetail.ResidueData, 1)
	assert.Equal(t, "rcsb", depositedDetail.ResidueDataSources["rscc"].Source)
}

// setDepositedResidueData gives the pending revision of the model using a file RCSB's residue rows,
// as the archive import writes them.
func setDepositedResidueData(t *testing.T, database integrationDB, artifactID uuid.UUID, rows string) {
	t.Helper()
	runInTransactionForTest(t, database, func(transaction *sql.Tx) {
		_, err := transaction.ExecContext(t.Context(),
			`update model_revisions set metadata = metadata || jsonb_build_object('residue_data', cast($2 as jsonb))
			 where primary_artifact_id = $1`, artifactID, rows)
		require.NoError(t, err)
	})
}

// markOwnStorage records the checksum job's check of an uploaded file in our bucket, which the
// residue rows fill reads.
func markOwnStorage(t *testing.T, database integrationDB, artifactID uuid.UUID) {
	t.Helper()
	var sha string
	var size int64
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select sha256, size_bytes from artifacts where id = $1`, artifactID).Scan(&sha, &size))
	_, err := database.Conn.ExecContext(t.Context(),
		`insert into artifact_checksums (artifact_id, status, sha256, size_bytes, copy_status, checked_at)
		 values ($1, 'verified', $2, $3, 'own_storage', now())
		 on conflict (artifact_id) do update
		 set status = 'verified', sha256 = excluded.sha256, size_bytes = excluded.size_bytes, copy_status = 'own_storage', checked_at = now()`,
		artifactID, sha, size)
	require.NoError(t, err)
}

// runFiles lists a run's file links as "<direction> <model file id or report file name>".
func runFiles(t *testing.T, database integrationDB, runID string) []string {
	t.Helper()
	return textRows(t, database,
		`select run_artifacts.direction || ' ' ||
		        case when run_artifacts.direction = 'input' then artifacts.id::text else artifacts.name end
		 from run_artifacts join artifacts on artifacts.id = run_artifacts.artifact_id
		 where run_artifacts.run_id = $1 order by 1`, runID)
}

// readMemberReport reads a gzip CSV member report into its header and rows.
func readMemberReport(t *testing.T, report []byte) ([]string, [][]string) {
	t.Helper()
	unzipped, err := gzip.NewReader(bytes.NewReader(report))
	require.NoError(t, err)
	content, err := io.ReadAll(unzipped)
	require.NoError(t, err)
	records, err := csv.NewReader(bytes.NewReader(content)).ReadAll()
	require.NoError(t, err)
	require.NotEmpty(t, records, "a report has its header")
	return records[0], records[1:]
}

func parseReportValue(t *testing.T, value string) float64 {
	t.Helper()
	number, err := strconv.ParseFloat(value, 64)
	require.NoError(t, err, "a report value: %q", value)
	return number
}

func residueValueSetCount(t *testing.T, database integrationDB, artifactID uuid.UUID) int {
	t.Helper()
	var count int
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select count(*) from residue_value_sets where artifact_id = $1`, artifactID).Scan(&count))
	return count
}

func modelDetail(t *testing.T, backendURL string, token string, entryID string, database integrationDB, artifactID uuid.UUID) residueModelDetail {
	t.Helper()
	var modelID string
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select model_id from model_revisions where primary_artifact_id = $1 and state = 'active'`, artifactID).Scan(&modelID))
	return getJSON[residueModelDetail](t, backendURL+"/v1/entries/"+entryID+"/models/"+modelID, token)
}

// assertWholeRowsFirst checks that each residue's rows start with its one whole-residue row.
func assertWholeRowsFirst(t *testing.T, rows []residueRow) {
	t.Helper()
	type residue struct {
		asym string
		seq  int
	}
	seen := map[residue]bool{}
	for _, row := range rows {
		key := residue{row.LabelAsymID, row.LabelSeqID}
		if row.LabelAltID == "" {
			assert.False(t, seen[key], "one whole-residue row for %v", key)
			seen[key] = true
			continue
		}
		assert.True(t, seen[key], "conformer row %s of %v after its whole-residue row", row.LabelAltID, key)
	}
}

func wholeRow(t *testing.T, rows []residueRow, asym string, seq int) residueRow {
	t.Helper()
	for _, row := range rows {
		if row.LabelAsymID == asym && row.LabelSeqID == seq && row.LabelAltID == "" {
			return row
		}
	}
	require.FailNow(t, "no whole-residue row", "%s %d", asym, seq)
	return residueRow{}
}
