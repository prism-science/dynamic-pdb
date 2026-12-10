package jobs

import (
	"errors"
	"fmt"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
	"dynamic-pdb/lib/cif"
)

// residueRowsRunName names the run that records a file's residue rows.
const residueRowsRunName = "residue rows read"

// StoredResidueRows is what a save with residue rows stores for the file: the read's rows, how its
// residue numbering was mapped (nil when nothing needed it), the deposited mmCIF the mapping came
// from or was tried on (nil when the entry had none), the residue key of the file as a whole, and
// the member report uploaded for the read (nil when none was written).
type StoredResidueRows struct {
	Rows        cif.ResidueRows
	Mapping     *models.FileResidueMapping
	MappingFile *uuid.UUID
	Key         cif.ResidueKey
	Report      *MemberReport
	// ConformerCountsOnly stores only the conformer counts of the rows (conformerCountRows): the
	// rows of an archive copy.
	ConformerCountsOnly bool
}

// residueValueSetWrite turns a read's residue rows into the set the save stores, under a run naming
// the parser, cif.ResidueRowsVersion and the rules of each value (cif.ResidueRowMethods, and
// cif.ResidueRMSFMethod with the file's members when its rows have rmsf). The run's parameters also
// say how the file was numbered: file_residue_key is the key of the file as a whole (label, mapped,
// mixed or author), while each row carries its own (label or mapped); residue_mapping is how the
// mapping went and residue_mapping_file the deposited mmCIF it used. For a file with several model
// frames, members and pooling say what its rows pool, and member_report describes the report
// written with them. An archive copy's set (ConformerCountsOnly) keeps the conformer counts only,
// under the conformer_count rule alone, with rows_kept saying why; it pools nothing, so it records
// no members or pooling, and it has no report.
func residueValueSetWrite(stored StoredResidueRows) (db.ResidueValueSetWrite, error) {
	if stored.ConformerCountsOnly && stored.Report != nil {
		return db.ResidueValueSetWrite{}, errors.New("an archive copy's conformer counts get no member report")
	}
	fields := cif.ResidueRowMethods()
	if stored.ConformerCountsOnly {
		stored.Rows = conformerCountRows(stored.Rows)
		fields = map[string]any{"conformer_count": fields["conformer_count"]}
	}
	rows := make([]residuevalues.Row, 0, len(stored.Rows.Rows))
	for _, row := range stored.Rows.Rows {
		key, err := residueRowKey(row.Key)
		if err != nil {
			return db.ResidueValueSetWrite{}, fmt.Errorf("row %s %d %s: %w", row.LabelAsymID, row.LabelSeqID, row.LabelCompID, err)
		}
		rows = append(rows, residuevalues.Row{
			LabelAsymID:    row.LabelAsymID,
			LabelSeqID:     row.LabelSeqID,
			LabelCompID:    row.LabelCompID,
			AuthAsymID:     row.AuthAsymID,
			AuthSeqID:      row.AuthSeqID,
			InsCode:        row.InsCode,
			AltID:          row.AltID,
			Key:            key,
			BIso:           row.BIso,
			Occupancy:      row.Occupancy,
			ConformerCount: row.ConformerCount,
			RMSF:           row.RMSF,
		})
	}
	if members := stored.Rows.RMSFMembers; members != nil {
		fields["rmsf"] = cif.ResidueRMSFMethod(*members)
	}
	parameters := map[string]any{
		"fields":               fields,
		"conformer_rows":       stored.Rows.ConformerRowsWritten,
		"unnumbered_residues":  stored.Rows.Unnumbered,
		"residue_rows_version": cif.ResidueRowsVersion,
	}
	if stored.Key != "" {
		key, err := residueKey(stored.Key)
		if err != nil {
			return db.ResidueValueSetWrite{}, fmt.Errorf("residue key of the file: %w", err)
		}
		parameters["file_residue_key"] = string(key)
	}
	if stored.Mapping != nil {
		parameters["residue_mapping"] = string(stored.Mapping.Outcome)
	}
	if stored.MappingFile != nil {
		parameters["residue_mapping_file"] = stored.MappingFile.String()
	}
	if stored.ConformerCountsOnly {
		// The kept rows are whole-residue rows by design (rows_kept says why), not a file whose split
		// residues got no conformer rows, which conformer_rows false would say.
		delete(parameters, "conformer_rows")
		parameters["rows_kept"] = archiveCopyRowsNote
	} else if !stored.Rows.ConformerRowsWritten {
		parameters["members"] = stored.Rows.Members
		parameters["pooling"] = cif.MemberPooling(stored.Rows.Members)
	}
	var report *db.ResidueValueSetReport
	if stored.Report != nil {
		parameters["member_report"] = map[string]any{
			"artifact_id":       stored.Report.File.ID.String(),
			"rows":              stored.Report.Rows,
			"columns":           memberReportColumns,
			"OWAB":              "sum(occupancy x B) / atoms, over every atom of the residue in the member, hydrogens and deuteriums included, every letter and the shared atoms pooled (wwPDB's OWAB)",
			"average_occupancy": "mean occupancy over the same atoms but hydrogens, deuteriums kept (wwPDB's average_occupancy)",
			"keys":              "one row per member and residue, or one per letter when the member splits the residue, each with the residue's values, as wwPDB keys its validation report",
		}
		report = &db.ResidueValueSetReport{File: stored.Report.File}
	}
	return db.ResidueValueSetWrite{
		Producer:           residuevalues.ProducerCoordinateRead,
		RulesVersion:       cif.ResidueRowsVersion,
		Rows:               rows,
		Residues:           stored.Rows.Residues,
		ConformerRows:      stored.Rows.ConformerRows,
		UnnumberedResidues: stored.Rows.Unnumbered,
		Mapping:            stored.Mapping,
		RunName:            residueRowsRunName,
		SoftwareName:       cif.ParserName,
		SoftwareVersion:    cif.ResidueRowsVersion,
		Parameters:         parameters,
		Report:             report,
	}, nil
}

// residueRowKey is a row's numbering key as stored. Rows always have label numbering, from the file
// or mapped, so the author and mixed keys of a file never reach a row.
func residueRowKey(key cif.ResidueKey) (residuevalues.Key, error) {
	switch key {
	case cif.ResidueKeyLabel:
		return residuevalues.KeyLabel, nil
	case cif.ResidueKeyMapped:
		return residuevalues.KeyMapped, nil
	case cif.ResidueKeyAuthor, cif.ResidueKeyMixed:
		return "", fmt.Errorf("a residue row cannot have the residue key %q", key)
	default:
		return "", fmt.Errorf("unknown residue key %q", key)
	}
}
