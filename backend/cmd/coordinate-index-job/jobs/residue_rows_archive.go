package jobs

import (
	"fmt"

	"dynamic-pdb/backend/internal/modelfiles"
	"dynamic-pdb/lib/cif"
)

// residueRowsScope is which residue rows a read stores (residueRowsScopeOf).
type residueRowsScope int

const (
	// residueRowsNone stores no rows: any stored rows stay as they are.
	residueRowsNone residueRowsScope = iota
	// residueRowsAll stores every row with every value (a file in our bucket).
	residueRowsAll
	// residueRowsConformerCounts stores the whole-residue rows with a conformer count, and of their
	// values the count only (an archive copy; conformerCountRows).
	residueRowsConformerCounts
)

// residueRowsScopeOf is which residue rows a read of a file stores, by where the file was read from:
// every row for a file in our bucket, the conformer counts for an archive copy while
// ResidueRowsArchiveCopies is on (its models have RCSB's other values), none while ResidueRows is off.
func (j *CoordinateIndexJob) residueRowsScopeOf(from modelfiles.ReadFrom) (residueRowsScope, error) {
	if !j.cfg.ResidueRows {
		return residueRowsNone, nil
	}
	switch from {
	case modelfiles.ReadFromOwnFile:
		return residueRowsAll, nil
	case modelfiles.ReadFromChecksumCopy:
		if j.cfg.ResidueRowsArchiveCopies {
			return residueRowsConformerCounts, nil
		}
		return residueRowsNone, nil
	default:
		return residueRowsNone, fmt.Errorf("unknown place a model file was read from: %q", from)
	}
}

// conformerCountRows keeps of a read's rows what an archive copy stores: the whole-residue rows that
// have a conformer count, with no other value. The schema gives a file with several model frames no
// conformer count, so such a file keeps no rows. Unnumbered still counts the residues the read left
// out for lack of label numbering.
//
// Each kept row is built from the residue's numbering and its count only, so a value added to
// cif.ResidueRow later is not stored for archive copies unless it is added here. The kept rows say
// nothing of the file's members either (Members, ConformerRowsWritten, RMSFMembers):
// residueValueSetWrite records members and pooling for rows with every value only, and their run
// names no rmsf rule.
func conformerCountRows(rows cif.ResidueRows) cif.ResidueRows {
	kept := cif.ResidueRows{Rows: []cif.ResidueRow{}, Unnumbered: rows.Unnumbered}
	for _, row := range rows.Rows {
		if row.AltID != "" || row.ConformerCount == nil {
			continue
		}
		kept.Rows = append(kept.Rows, cif.ResidueRow{
			LabelAsymID:    row.LabelAsymID,
			LabelSeqID:     row.LabelSeqID,
			LabelCompID:    row.LabelCompID,
			AuthAsymID:     row.AuthAsymID,
			AuthSeqID:      row.AuthSeqID,
			InsCode:        row.InsCode,
			Key:            row.Key,
			ConformerCount: row.ConformerCount,
		})
		kept.Residues++
	}
	return kept
}

// archiveCopyRowsNote is what the run of an archive copy's rows records as rows_kept: why its rows
// hold only conformer counts.
const archiveCopyRowsNote = "archive copy: whole-residue rows with a conformer count, and no other value (the models have RCSB's residue values)"
