package jobs

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/mmtbx"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
)

const (
	// memberReportFilename names the run's report of an Ensemble's per-member values (issue #241).
	memberReportFilename = "residue-member-rscc.csv.gz"
	// memberReportFormat is its artifact format.
	memberReportFormat = "csv.gz"
	// residueMatchRule is how the script's residues get their rows, as the run's parameters record
	// it (per_residue.matched_to).
	residueMatchRule = "the whole-residue rows of the file's coordinate read, matched by author chain, " +
		"residue number, insertion code and residue type"
	// reasonResidueRowsUnreadable: the file's residue rows could not be read; a retry may read them.
	reasonResidueRowsUnreadable = "residue_rows_unreadable"
)

// memberReportColumns are the validation report's keys for a value of one Ensemble member
// (_pdbx_vrpt_model_instance), then the value. A row is a whole residue, so label_alt_id is empty.
var memberReportColumns = []string{"PDB_model_num", "label_asym_id", "label_seq_id", "label_comp_id", "label_alt_id", "rscc"}

// ResidueRows reads a model file's residue rows (db.ResidueValueSetsRepository): the job reads the
// coordinate read's, to give the script's residues their label numbering.
type ResidueRows interface {
	Get(ctx context.Context, artifactID uuid.UUID, producer residuevalues.Producer) (*models.ResidueValueSet, error)
}

// coordinateRead is the coordinate read's residue rows of a model file, and when it read the file:
// the per-residue values record which read they were matched to (db.RunResidueValueSet).
type coordinateRead struct {
	rows   []residuevalues.Row
	readAt time.Time
}

// readCoordinateRows is the coordinate read of the model file, or nil when the file has none yet
// (db.ErrResidueValueSetNotFound).
func readCoordinateRows(ctx context.Context, residues ResidueRows, file uuid.UUID) (*coordinateRead, error) {
	set, err := residues.Get(ctx, file, residuevalues.ProducerCoordinateRead)
	if errors.Is(err, db.ErrResidueValueSetNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the residue rows of the model file: %w", err)
	}
	read := &coordinateRead{rows: set.Rows, readAt: set.ReadAt}
	if read.rows == nil {
		// A file read with no residues has an empty set: per-residue values can still be stored
		// (none), and the model is not scored again for them until a read gives it rows.
		read.rows = []residuevalues.Row{}
	}
	return read, nil
}

// authorKeys are the author keys a script residue can match: one per residue type its conformers
// have (a residue whose conformers differ in type has a row of each).
func authorKeys(residue mmtbx.RSCCResidue) []residuevalues.AuthorResidue {
	keys := make([]residuevalues.AuthorResidue, 0, len(residue.ResNames))
	for _, name := range residue.ResNames {
		keys = append(keys, residuevalues.AuthorResidue{
			AuthAsymID:  strings.TrimSpace(residue.Chain),
			AuthSeqID:   residue.ResSeq,
			InsCode:     strings.TrimSpace(residue.ICode),
			LabelCompID: strings.TrimSpace(name),
		})
	}
	return keys
}

// matchResidues gives the script's residues the whole-residue rows of the file's coordinate read
// (rows) with the same author numbering and residue type (residueMatchRule): each matched row keeps
// its identity and gets the residue's rscc, and no other value. Rows keep the read's order. A
// residue with no row, or whose author key two rows share (residuevalues.WholeResidueRowsByAuthor),
// is counted in unmatched and not stored.
func matchResidues(rows []residuevalues.Row, residues []mmtbx.RSCCResidue) (matched []residuevalues.Row, unmatched int) {
	index := residuevalues.WholeResidueRowsByAuthor(rows)
	values := make(map[residuevalues.AuthorResidue]float64, len(residues))
	for _, residue := range residues {
		found := false
		for _, key := range authorKeys(residue) {
			if _, ok := index[key]; ok {
				values[key] = residue.RSCC
				found = true
			}
		}
		if !found {
			unmatched++
		}
	}
	matched = []residuevalues.Row{}
	for _, row := range rows {
		if !row.IsWholeResidue() || row.AuthSeqID == nil {
			continue
		}
		key := residuevalues.AuthorResidue{AuthAsymID: row.AuthAsymID, AuthSeqID: *row.AuthSeqID, InsCode: row.InsCode, LabelCompID: row.LabelCompID}
		value, ok := values[key]
		if !ok {
			continue
		}
		matched = append(matched, residuevalues.Row{
			LabelAsymID: row.LabelAsymID, LabelSeqID: row.LabelSeqID, LabelCompID: row.LabelCompID,
			AuthAsymID: row.AuthAsymID, AuthSeqID: row.AuthSeqID, InsCode: row.InsCode, Key: row.Key, RSCC: &value,
		})
	}
	return matched, unmatched
}

// memberReport is the gzip CSV of an Ensemble's per-member values (memberReportColumns): one row
// per member and residue that matches a whole-residue row of the file (as matchResidues does), in
// the script's order. It returns no content when no value matched.
func memberReport(rows []residuevalues.Row, members []mmtbx.RSCCMember) ([]byte, error) {
	index := residuevalues.WholeResidueRowsByAuthor(rows)
	var content bytes.Buffer
	compressed := gzip.NewWriter(&content)
	table := csv.NewWriter(compressed)
	if err := table.Write(memberReportColumns); err != nil {
		return nil, fmt.Errorf("write the member report header: %w", err)
	}
	written := 0
	for _, member := range members {
		for _, residue := range member.Residues {
			for _, key := range authorKeys(residue) {
				row, ok := index[key]
				if !ok {
					continue
				}
				record := []string{
					strconv.Itoa(member.Model), row.LabelAsymID, strconv.Itoa(row.LabelSeqID), row.LabelCompID, "",
					strconv.FormatFloat(residue.RSCC, 'f', -1, 64),
				}
				if err := table.Write(record); err != nil {
					return nil, fmt.Errorf("write member report row %d: %w", written+1, err)
				}
				written++
			}
		}
	}
	table.Flush()
	if err := table.Error(); err != nil {
		return nil, fmt.Errorf("write the member report: %w", err)
	}
	if err := compressed.Close(); err != nil {
		return nil, fmt.Errorf("compress the member report: %w", err)
	}
	if written == 0 {
		return nil, nil
	}
	return content.Bytes(), nil
}

// storedReport is the script's JSON report as the run stores it. When the run wrote a member report
// (memberReport), an Ensemble's per-member rows (per_residue.per_member) are left out and
// per_residue.per_member_report names that report, which holds them with label keys; other values
// keep their exact text. Without a member report (nil: the file has no residue rows yet, or no
// member row matched one), the report is stored as the script wrote it, so the members' values,
// keyed by author numbering, are kept.
func storedReport(report []byte, memberReportName *string) ([]byte, error) {
	if memberReportName == nil {
		return report, nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(report, &top); err != nil {
		return nil, fmt.Errorf("read the report: %w", err)
	}
	rawPerResidue, ok := top["per_residue"]
	if !ok {
		return report, nil
	}
	var perResidue map[string]json.RawMessage
	if err := json.Unmarshal(rawPerResidue, &perResidue); err != nil {
		return nil, fmt.Errorf("read the report's per_residue: %w", err)
	}
	if members, ok := perResidue["per_member"]; !ok || string(members) == "null" {
		return report, nil
	}
	delete(perResidue, "per_member")
	name, err := json.Marshal(memberReportName)
	if err != nil {
		return nil, fmt.Errorf("name the member report: %w", err)
	}
	perResidue["per_member_report"] = name
	if top["per_residue"], err = json.Marshal(perResidue); err != nil {
		return nil, fmt.Errorf("write the report's per_residue: %w", err)
	}
	stored, err := json.Marshal(top)
	if err != nil {
		return nil, fmt.Errorf("write the report: %w", err)
	}
	return stored, nil
}
