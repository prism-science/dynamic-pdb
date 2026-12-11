package jobs

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/mmtbx"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
)

// fakeResidueRows holds the coordinate read's residue rows of each model file.
type fakeResidueRows struct {
	rows  map[uuid.UUID][]residuevalues.Row
	err   error
	calls int
}

func newFakeResidueRows() *fakeResidueRows {
	return &fakeResidueRows{rows: map[uuid.UUID][]residuevalues.Row{}}
}

func (f *fakeResidueRows) Get(_ context.Context, artifactID uuid.UUID, producer residuevalues.Producer) (*models.ResidueValueSet, error) {
	f.calls++
	if producer != residuevalues.ProducerCoordinateRead {
		return nil, errors.New("the job reads only the coordinate read's rows")
	}
	if f.err != nil {
		return nil, f.err
	}
	rows, ok := f.rows[artifactID]
	if !ok {
		return nil, db.ErrResidueValueSetNotFound
	}
	return &models.ResidueValueSet{ArtifactID: artifactID, Producer: producer, Rows: rows, ReadAt: coordinateReadAt}, nil
}

// coordinateReadAt is when the fake's coordinate read read each file.
var coordinateReadAt = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

func intPtr(value int) *int { return &value }

// fileRows are a file's rows as the coordinate read stores them: residue A 10 SER, A 11A
// GLY (an insertion code), A 12 ALA with conformers A and B, and two residues numbered alike
// (B 20 LEU), which no author key can tell apart.
func fileRows() []residuevalues.Row {
	bIso, occupancy := 12.5, 1.0
	whole := func(labelSeq int, compID string, chain string, authSeq int, insCode string) residuevalues.Row {
		return residuevalues.Row{LabelAsymID: chain, LabelSeqID: labelSeq, LabelCompID: compID, AuthAsymID: chain,
			AuthSeqID: intPtr(authSeq), InsCode: insCode, Key: residuevalues.KeyMapped, BIso: &bIso, Occupancy: &occupancy}
	}
	conformer := whole(3, "ALA", "A", 12, "")
	conformer.AltID = "A"
	other := conformer
	other.AltID = "B"
	return []residuevalues.Row{
		whole(1, "SER", "A", 10, ""),
		whole(2, "GLY", "A", 11, "A"),
		whole(3, "ALA", "A", 12, ""),
		conformer,
		other,
		whole(1, "LEU", "B", 20, ""),
		whole(2, "LEU", "B", 20, ""),
	}
}

func scriptResidue(chain string, resseq int, icode string, resname string, rscc float64) mmtbx.RSCCResidue {
	return mmtbx.RSCCResidue{Chain: chain, ResSeq: resseq, ICode: icode, ResNames: []string{resname}, AltLocs: []string{}, RSCC: rscc}
}

// withResidues is okResult with per-residue values: three residues the file's rows have, one they
// do not (A 99), and one they number twice (B 20).
func withResidues(result mmtbx.RSCCResult) mmtbx.RSCCResult {
	result.PerResidue = &mmtbx.RSCCPerResidue{Residues: []mmtbx.RSCCResidue{
		scriptResidue("A", 10, "", "SER", 0.81),
		scriptResidue("A", 11, "A", "GLY", 0.72),
		scriptResidue("A", 12, "", "ALA", 0.65),
		scriptResidue("A", 99, "", "LYS", 0.5),
		scriptResidue("B", 20, "", "LEU", 0.4),
	}}
	parameters := *result.Parameters
	parameters.PerResidue = &mmtbx.RSCCPerResidueParameters{Method: mmtbx.RSCCPerResidueMethod, Residues: 5}
	result.Parameters = &parameters
	return result
}

// ensembleReport is the script's report of an Ensemble: its pooled rows and each member's.
const ensembleReport = `{"status":"ok","value":0.9666,"per_residue":{"residues":[{"chain":"A","resseq":10}],` +
	`"per_member":[{"model":1,"residues":[{"chain":"A","resseq":10,"rscc":0.8}]}]},"software":{"name":"cctbx"}}`

// withMembers is withResidues for an Ensemble of two members.
func withMembers(result mmtbx.RSCCResult) mmtbx.RSCCResult {
	result = withResidues(result)
	result.PerResidue.PerMember = []mmtbx.RSCCMember{
		{Model: 1, Residues: []mmtbx.RSCCResidue{scriptResidue("A", 10, "", "SER", 0.8), scriptResidue("A", 99, "", "LYS", 0.3)}},
		{Model: 2, Residues: []mmtbx.RSCCResidue{scriptResidue("A", 10, "", "SER", 0.7), scriptResidue("A", 11, "A", "GLY", 0.6123)}},
	}
	result.Report = []byte(ensembleReport)
	return result
}

// rsccRow is a coordinate row of the file as the per-residue set stores it: the identity, an rscc.
func rsccRow(row residuevalues.Row, rscc float64) residuevalues.Row {
	row.BIso, row.Occupancy, row.ConformerCount = nil, nil, nil
	row.RSCC = &rscc
	return row
}

func readCSV(t *testing.T, content []byte) [][]string {
	t.Helper()
	reader, err := gzip.NewReader(bytes.NewReader(content))
	require.NoError(t, err)
	text, err := io.ReadAll(reader)
	require.NoError(t, err)
	records, err := csv.NewReader(bytes.NewReader(text)).ReadAll()
	require.NoError(t, err)
	return records
}

func Test_should_store_the_rscc_of_each_residue_on_the_files_whole_residue_rows_when_the_file_has_residue_rows(t *testing.T) {
	// given
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())
	test.residues.rows[claim.ModelFile.ArtifactID] = fileRows()
	test.scorer.result = withResidues(okResult())

	// when
	err := test.job.Run(context.Background())

	// then: the residues the rows have get their rscc on their whole-residue rows, in the rows'
	// order; A 99 and B 20 are counted, not stored; the run's parameters say how residues matched.
	require.NoError(t, err)
	require.Len(t, test.writer.changes, 1)
	change := test.writer.changes[0]
	require.Len(t, change.Metrics, 1)
	rows := fileRows()
	require.Len(t, change.ResidueSets, 1)
	set := change.ResidueSets[0]
	assert.Equal(t, runRef, set.RunRef)
	assert.Equal(t, claim.ModelFile.ArtifactID, set.ArtifactID)
	assert.Equal(t, db.RunResidueValueSet{
		Producer:          residuevalues.ProducerRSCC,
		RulesVersion:      "1",
		Rows:              []residuevalues.Row{rsccRow(rows[0], 0.81), rsccRow(rows[1], 0.72), rsccRow(rows[2], 0.65)},
		UnmatchedResidues: 2,
		MatchedReadAt:     coordinateReadAt,
	}, set.Set)
	perResidue, ok := change.Runs[0].Parameters["per_residue"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, residueMatchRule, perResidue["matched_to"])
	require.Len(t, change.Runs[0].Outputs, 1, "a single model has no member report")
	assert.Equal(t, "per-residue rscc: 2 of 5 residues matched no residue row of the file", test.queue.finished[claim.ModelID].Detail)
}

func Test_should_store_each_members_values_in_a_report_with_label_keys_and_leave_them_out_of_the_json_report_when_the_model_is_an_ensemble(t *testing.T) {
	// given
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())
	test.residues.rows[claim.ModelFile.ArtifactID] = fileRows()
	test.scorer.result = withMembers(okResult())

	// when
	err := test.job.Run(context.Background())

	// then: the member report has the validation report's keys, one row per member and residue the
	// file's rows have; the stored JSON report names it instead of holding the members' rows.
	require.NoError(t, err)
	require.Len(t, test.writer.changes, 1)
	outputs := test.writer.changes[0].Runs[0].Outputs
	require.Len(t, outputs, 2)
	assert.Equal(t, memberReportFilename, outputs[1].Name)
	assert.Equal(t, "csv.gz", outputs[1].Format)
	key := claim.EntryID + "/models/" + claim.ModelID + "/artifacts/"
	assert.Equal(t, [][]string{
		{"PDB_model_num", "label_asym_id", "label_seq_id", "label_comp_id", "label_alt_id", "rscc"},
		{"1", "A", "1", "SER", "", "0.8"},
		{"2", "A", "1", "SER", "", "0.7"},
		{"2", "A", "2", "GLY", "", "0.6123"},
	}, readCSV(t, files.objects[key+outputs[1].ID.String()+"/"+memberReportFilename]))
	var stored map[string]any
	require.NoError(t, json.Unmarshal(files.objects[key+outputs[0].ID.String()+"/"+reportFilename], &stored))
	assert.Equal(t, map[string]any{
		"residues":          []any{map[string]any{"chain": "A", "resseq": float64(10)}},
		"per_member_report": memberReportFilename,
	}, stored["per_residue"])
	assert.Equal(t, 0.9666, stored["value"])
	assert.Equal(t, map[string]any{"name": "cctbx"}, stored["software"])
}

func Test_should_write_the_whole_model_value_without_per_residue_values_when_the_file_has_no_residue_rows_yet(t *testing.T) {
	// given: an Ensemble whose file the coordinate read has not read
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())
	test.scorer.result = withMembers(okResult())

	// when
	err := test.job.Run(context.Background())

	// then: the value, no set and no member report; the JSON report is the script's, so it keeps the
	// members' values. The row says why, and the queue fill scores the model once more after the
	// read (ResidueRSCCDue).
	require.NoError(t, err)
	require.Len(t, test.writer.changes, 1)
	change := test.writer.changes[0]
	require.Len(t, change.Metrics, 1)
	assert.Empty(t, change.ResidueSets)
	require.Len(t, change.Runs[0].Outputs, 1)
	report := files.objects[claim.EntryID+"/models/"+claim.ModelID+"/artifacts/"+change.Runs[0].Outputs[0].ID.String()+"/"+reportFilename]
	assert.Equal(t, ensembleReport, string(report))
	assert.Equal(t, "per-residue rscc not stored: the file has no residue rows yet", test.queue.finished[claim.ModelID].Detail)
}

func Test_should_store_only_the_per_residue_values_without_a_new_revision_when_a_current_value_is_unchanged(t *testing.T) {
	// given: a model scored before its file had residue rows, and the same value again
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	current := uuid.New()
	claim.RSCCMetricID, claim.CurrentRSCCMetricID, claim.CurrentRSCCValue = &current, &current, new(0.9666)
	claim.ResidueRSCCDue = true
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())
	test.residues.rows[claim.ModelFile.ArtifactID] = fileRows()
	test.scorer.result = withResidues(okResult())
	test.writer.outcome.RevisionID = *claim.RevisionID

	// when
	err := test.job.Run(context.Background())

	// then: a change of the run and its set only, which the writer stores without a revision
	require.NoError(t, err)
	assert.Equal(t, 1, test.scorer.calls)
	require.Len(t, test.writer.changes, 1)
	change := test.writer.changes[0]
	assert.Empty(t, change.Metrics)
	require.Len(t, change.ResidueSets, 1)
	assert.Equal(t, "Added per-residue RSCC computed with cctbx 2026.10", change.ChangeSummary)
	finished := test.queue.finished[claim.ModelID]
	assert.Equal(t, models.ModelComputationStatusDone, finished.Status)
	assert.Equal(t, claim.RevisionID, finished.ModelRevisionID)
}

func Test_should_replace_the_current_value_with_the_per_residue_values_when_the_rescored_value_changed(t *testing.T) {
	// given
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	current := uuid.New()
	claim.RSCCMetricID, claim.CurrentRSCCMetricID, claim.CurrentRSCCValue = &current, &current, new(0.95)
	claim.ResidueRSCCDue = true
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())
	test.residues.rows[claim.ModelFile.ArtifactID] = fileRows()
	test.scorer.result = withResidues(okResult())

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	require.Len(t, test.writer.changes, 1)
	change := test.writer.changes[0]
	require.Len(t, change.Metrics, 1)
	assert.Equal(t, &current, change.Metrics[0].Replaces)
	assert.Equal(t, 0.9666, change.Metrics[0].Value)
	require.Len(t, change.ResidueSets, 1)
	assert.Equal(t, "Recomputed whole-model RSCC (CC_mask) with cctbx 2026.10", change.ChangeSummary)
}

func Test_should_finish_without_scoring_when_per_residue_values_are_due_but_the_file_has_no_residue_rows(t *testing.T) {
	// given: the claim says the file's rows are stored, but they are not there
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	current := uuid.New()
	claim.RSCCMetricID, claim.CurrentRSCCMetricID, claim.CurrentRSCCValue = &current, &current, new(0.9666)
	claim.ResidueRSCCDue = true
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Zero(t, test.scorer.calls)
	assert.Empty(t, test.writer.changes)
	finished := test.queue.finished[claim.ModelID]
	assert.Equal(t, models.ModelComputationStatusDone, finished.Status)
	assert.Equal(t, "the active revision already has a current rscc: metric "+current.String()+
		"; the file has no residue rows to store per-residue values on", finished.Detail)
}

func Test_should_retry_without_scoring_when_the_files_residue_rows_cannot_be_read(t *testing.T) {
	// given
	files := newFakeFiles()
	claim := eligibleClaim(t, files)
	test := newTestJob(t, newFakeQueue(claim), files, testConfig())
	test.residues.err = errors.New("connection reset")

	// when
	err := test.job.Run(context.Background())

	// then
	require.NoError(t, err)
	assert.Zero(t, test.scorer.calls)
	assert.Empty(t, test.writer.changes)
	assert.Contains(t, test.queue.retried, claim.ModelID)
	assert.Equal(t, reasonResidueRowsUnreadable+": read the residue rows of the model file: connection reset", test.queue.details[claim.ModelID])
}

func Test_should_give_a_residue_every_row_of_its_residue_types_when_its_conformers_differ_in_type(t *testing.T) {
	// given: a residue whose conformers are SER and THR (microheterogeneity), each with a row
	rows := []residuevalues.Row{
		{LabelAsymID: "A", LabelSeqID: 5, LabelCompID: "SER", AuthAsymID: "A", AuthSeqID: intPtr(5), Key: residuevalues.KeyLabel},
		{LabelAsymID: "A", LabelSeqID: 5, LabelCompID: "THR", AuthAsymID: "A", AuthSeqID: intPtr(5), Key: residuevalues.KeyLabel},
	}
	residues := []mmtbx.RSCCResidue{{Chain: "A", ResSeq: 5, ResNames: []string{"SER", "THR"}, AltLocs: []string{"A", "B"}, RSCC: 0.7}}

	// when
	matched, unmatched := matchResidues(rows, residues)

	// then
	assert.Equal(t, []residuevalues.Row{rsccRow(rows[0], 0.7), rsccRow(rows[1], 0.7)}, matched)
	assert.Zero(t, unmatched)
}
