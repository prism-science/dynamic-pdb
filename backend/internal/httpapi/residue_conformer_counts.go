package httpapi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"dynamic-pdb/backend/internal/db"
	domainmodels "dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
)

// searchedConformerCountsRead returns when the last read of a revision's model file was, where the
// residue search has that read's conformer counts, and nil where it has none: never for an Ensemble
// (by model_type or member_count), and only when the read stored conformer counts
// (coordinate_index_sets.conformers is counted). The search has none for a file with several model
// frames, or one that another revision using it types as an Ensemble.
//
// A revision's conformer_count values are the counts the search reads, so they are shown only where
// this returns a read, and only from rows that read stored (sameReadAsSearchedCounts).
func (s *Server) searchedConformerCountsRead(ctx context.Context, revision domainmodels.ModelRevision) (*time.Time, error) {
	if revision.PrimaryArtifactID == nil || isEnsembleModel(revision.Metadata) {
		return nil, nil
	}
	read, err := s.database.CoordinateIndex.ConformerCountsReadOf(ctx, *revision.PrimaryArtifactID)
	if err != nil {
		return nil, fmt.Errorf("get the conformer counts the residue search has for the model file: %w", err)
	}
	if read == nil || read.Scope != domainmodels.ConformerScopeCounted {
		return nil, nil
	}
	return &read.ReadAt, nil
}

// sameReadAsSearchedCounts reports whether a file's residue rows (set) were stored by the read whose
// conformer counts the residue search has (searchedReadAt): the job writes both in one save, with
// one read time. Rows kept from an earlier read, while residue rows were off and the file was read
// again, give no counts: that read can have counted or mapped the residues differently.
func sameReadAsSearchedCounts(set domainmodels.ResidueValueSet, searchedReadAt *time.Time) bool {
	return searchedReadAt != nil && set.ReadAt.Equal(*searchedReadAt)
}

// fileRowsWithShownConformerCounts leaves the conformer counts out of the rows read from a
// revision's file (fileResidueData, from set) where the residue search has none of that file, or has
// them from another read (searchedConformerCountsRead).
func (s *Server) fileRowsWithShownConformerCounts(
	ctx context.Context,
	data revisionResidueData,
	set domainmodels.ResidueValueSet,
	revision domainmodels.ModelRevision,
) (revisionResidueData, error) {
	if data.sources == nil || data.sources.ConformerCount == nil {
		return data, nil
	}
	searchedReadAt, err := s.searchedConformerCountsRead(ctx, revision)
	if err != nil {
		return revisionResidueData{}, fmt.Errorf("check the conformer counts of the rows read from the model file: %w", err)
	}
	if sameReadAsSearchedCounts(set, searchedReadAt) {
		return data, nil
	}
	return withoutConformerCounts(data), nil
}

// ownRowsWithFileConformerCounts gives the rows a revision holds itself (ownResidueData) the
// conformer counts the coordinate-index job read from the revision's model file, where the residue
// search has the same read's counts (searchedConformerCountsRead, sameReadAsSearchedCounts). It
// reads the file's coordinate_read set; a file not read with rows yet gives no counts.
func (s *Server) ownRowsWithFileConformerCounts(
	ctx context.Context,
	own revisionResidueData,
	revision domainmodels.ModelRevision,
) (revisionResidueData, error) {
	if len(own.rows) == 0 {
		return withoutConformerCounts(own), nil
	}
	searchedReadAt, err := s.searchedConformerCountsRead(ctx, revision)
	if err != nil {
		return revisionResidueData{}, fmt.Errorf("check the conformer counts of the revision's own rows: %w", err)
	}
	if searchedReadAt == nil {
		return withoutConformerCounts(own), nil
	}
	set, err := s.database.ResidueValueSets.Get(ctx, *revision.PrimaryArtifactID, residuevalues.ProducerCoordinateRead)
	if errors.Is(err, db.ErrResidueValueSetNotFound) {
		return withoutConformerCounts(own), nil
	}
	if err != nil {
		return revisionResidueData{}, fmt.Errorf("get the conformer counts of the model file: %w", err)
	}
	if !sameReadAsSearchedCounts(*set, searchedReadAt) {
		return withoutConformerCounts(own), nil
	}
	return withFileConformerCounts(own, *set)
}

// withFileConformerCounts sets the conformer_count of a revision's own rows from its file's
// coordinate read (set). The file's read is the only source of conformer_count in a response, so a
// count stored on the rows is replaced, or left out where the read gives none, and the field's
// source is the read's.
//
// A whole-residue row (no label_alt_id) takes the count of the read's whole-residue row with the
// same label_asym_id, label_seq_id and label_comp_id; a conformer row gets none, as conformer_count
// is a value of the whole residue. Where both rows state author numbering, it must agree as well,
// so a row never gets another residue's count when its numbering differs from the file's. The
// source is built as for rows read from the file (computedResidueValueSource).
func withFileConformerCounts(own revisionResidueData, set domainmodels.ResidueValueSet) (revisionResidueData, error) {
	own = withoutConformerCounts(own)
	if !setConformerCounts(own.rows, set.Rows) {
		return own, nil
	}
	source, err := computedResidueValueSource(set, "conformer_count", fieldRulesVersion(set, "conformer_count"), own.rows,
		func(row ResidueData) bool { return row.ConformerCount != nil })
	if err != nil {
		return revisionResidueData{}, fmt.Errorf("the conformer_count source of the model file's read: %w", err)
	}
	sources := ResidueDataSources{}
	if own.sources != nil {
		sources = *own.sources
	}
	sources.ConformerCount = source
	own.sources = &sources
	return own, nil
}

// withoutConformerCounts returns a copy of the data with conformer_count left out of every row and
// its source left out of the sources.
func withoutConformerCounts(data revisionResidueData) revisionResidueData {
	rows := make([]ResidueData, len(data.rows))
	copy(rows, data.rows)
	for index := range rows {
		rows[index].ConformerCount = nil
	}
	without := revisionResidueData{rows: rows}
	if data.sources != nil {
		sources := *data.sources
		sources.ConformerCount = nil
		without.sources = sourcesOrNil(sources)
	}
	return without
}

// labelResidue is a residue by its label numbering and type: the key on which a revision's own
// rows meet the rows read from its file.
type labelResidue struct {
	asymID string
	seqID  int
	compID string
}

// setConformerCounts sets each whole-residue row's conformer_count from the read's whole-residue
// row of the same residue (withFileConformerCounts), and reports whether any row got one.
func setConformerCounts(rows []ResidueData, readRows []residuevalues.Row) bool {
	counted := make(map[labelResidue]residuevalues.Row, len(readRows))
	for _, readRow := range readRows {
		if readRow.AltID != "" || readRow.ConformerCount == nil {
			continue
		}
		counted[labelResidue{asymID: readRow.LabelAsymID, seqID: readRow.LabelSeqID, compID: readRow.LabelCompID}] = readRow
	}
	matched := false
	for index := range rows {
		row := &rows[index]
		if row.LabelAltId != nil || row.LabelCompId == nil {
			continue
		}
		readRow, found := counted[labelResidue{asymID: row.LabelAsymId, seqID: row.LabelSeqId, compID: strings.TrimSpace(*row.LabelCompId)}]
		if !found || !sameAuthorNumbering(*row, readRow) {
			continue
		}
		row.ConformerCount = ptr(*readRow.ConformerCount)
		matched = true
	}
	return matched
}

// sameAuthorNumbering reports whether a revision's row and a row read from its file agree on the
// author numbering both state: chain, residue number and, with the number, insertion code.
func sameAuthorNumbering(row ResidueData, readRow residuevalues.Row) bool {
	if row.AuthAsymId != nil && readRow.AuthAsymID != "" && strings.TrimSpace(*row.AuthAsymId) != readRow.AuthAsymID {
		return false
	}
	if row.AuthSeqId == nil || readRow.AuthSeqID == nil {
		return true
	}
	if *row.AuthSeqId != *readRow.AuthSeqID {
		return false
	}
	ownInsCode := ""
	if row.PdbxPdbInsCode != nil {
		ownInsCode = insertionCode(*row.PdbxPdbInsCode)
	}
	return ownInsCode == insertionCode(readRow.InsCode)
}
