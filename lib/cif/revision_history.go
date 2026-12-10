package cif

import (
	"errors"
	"fmt"
	"strconv"
)

// revisionHistoryCategory lists the versions an archive file went through, oldest first.
const revisionHistoryCategory = "_pdbx_audit_revision_history"

// ErrNoRevisionHistory reports a file whose text, as far as it was read, has no
// _pdbx_audit_revision_history category.
var ErrNoRevisionHistory = errors.New("the file has no _pdbx_audit_revision_history")

// AuditRevision is one _pdbx_audit_revision_history row: one released version of the file's
// content type ("Structure model" for a coordinate file).
type AuditRevision struct {
	Ordinal         int
	DataContentType string
	MajorRevision   int
	MinorRevision   int
	// RevisionDate is the date as the file writes it, for example 2026-08-12.
	RevisionDate string
}

// Version is the revision's major.minor number, as RCSB names versions.
func (r AuditRevision) Version() string {
	return fmt.Sprintf("%d.%d", r.MajorRevision, r.MinorRevision)
}

// ReadAuditRevisions reads the _pdbx_audit_revision_history rows from the start of an mmCIF file.
// Archive files write the category near the top, so a head of the file is enough; truncated says
// the text is such a head. It fails when the category is missing, when the head ends inside it,
// or when a row has no ordinal or version numbers.
func ReadAuditRevisions(text string, truncated bool) ([]AuditRevision, error) {
	var document *Document
	if truncated {
		document = ParseTruncated(text)
	} else {
		document = Parse(text)
	}
	table := document.Table(revisionHistoryCategory)
	if table == nil {
		return nil, ErrNoRevisionHistory
	}
	if !table.Complete {
		return nil, errors.New("the read ended inside _pdbx_audit_revision_history")
	}
	revisions := make([]AuditRevision, 0, len(table.Rows))
	for _, row := range table.Rows {
		revision, err := auditRevisionOf(table, row)
		if err != nil {
			return nil, fmt.Errorf("_pdbx_audit_revision_history row %d: %w", len(revisions)+1, err)
		}
		revisions = append(revisions, revision)
	}
	if len(revisions) == 0 {
		return nil, ErrNoRevisionHistory
	}
	return revisions, nil
}

func auditRevisionOf(table *Table, row []string) (AuditRevision, error) {
	numbers := map[string]int{}
	for _, column := range []string{"ordinal", "major_revision", "minor_revision"} {
		text := table.Value(row, column)
		number, err := strconv.Atoi(text)
		if err != nil {
			return AuditRevision{}, fmt.Errorf("%s %q is not a whole number", column, text)
		}
		numbers[column] = number
	}
	return AuditRevision{
		Ordinal:         numbers["ordinal"],
		DataContentType: table.Value(row, "data_content_type"),
		MajorRevision:   numbers["major_revision"],
		MinorRevision:   numbers["minor_revision"],
		RevisionDate:    table.Value(row, "revision_date"),
	}, nil
}
