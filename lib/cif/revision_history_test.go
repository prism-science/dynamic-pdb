package cif

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const revisionHistoryHead = `data_3GAH
#
_entry.id 3GAH
#
loop_
_pdbx_audit_revision_history.ordinal
_pdbx_audit_revision_history.data_content_type
_pdbx_audit_revision_history.major_revision
_pdbx_audit_revision_history.minor_revision
_pdbx_audit_revision_history.revision_date
_pdbx_audit_revision_history.part_number
1 'Structure model' 1 0 2009-07-07 ?
6 'Structure model' 1 5 2024-02-21 ?
7 'Structure model' 2 0 2026-08-12 ?
#
loop_
_pdbx_audit_revision_details.ordinal
`

func Test_should_read_every_revision_when_the_head_holds_the_whole_history(t *testing.T) {
	// when
	revisions, err := ReadAuditRevisions(revisionHistoryHead, true)

	// then
	require.NoError(t, err)
	assert.Equal(t, []AuditRevision{
		{Ordinal: 1, DataContentType: "Structure model", MajorRevision: 1, MinorRevision: 0, RevisionDate: "2009-07-07"},
		{Ordinal: 6, DataContentType: "Structure model", MajorRevision: 1, MinorRevision: 5, RevisionDate: "2024-02-21"},
		{Ordinal: 7, DataContentType: "Structure model", MajorRevision: 2, MinorRevision: 0, RevisionDate: "2026-08-12"},
	}, revisions)
	assert.Equal(t, "2.0", revisions[2].Version())
}

func Test_should_read_a_single_revision_when_the_file_writes_it_as_pairs(t *testing.T) {
	// given
	text := `data_1ABC
_pdbx_audit_revision_history.ordinal 1
_pdbx_audit_revision_history.data_content_type 'Structure model'
_pdbx_audit_revision_history.major_revision 1
_pdbx_audit_revision_history.minor_revision 0
_pdbx_audit_revision_history.revision_date 2020-01-01
#
`

	// when
	revisions, err := ReadAuditRevisions(text, false)

	// then
	require.NoError(t, err)
	require.Len(t, revisions, 1)
	assert.Equal(t, "1.0", revisions[0].Version())
}

func Test_should_fail_when_the_head_ends_inside_the_history(t *testing.T) {
	// given
	cut, _, found := strings.Cut(revisionHistoryHead, "7 'Structure")
	require.True(t, found)

	// when
	_, err := ReadAuditRevisions(cut, true)

	// then
	require.Error(t, err)
	assert.ErrorContains(t, err, "ended inside")
}

func Test_should_report_no_history_when_the_file_has_none(t *testing.T) {
	// when
	_, err := ReadAuditRevisions("data_1ABC\n_entry.id 1ABC\n#\n", false)

	// then
	require.ErrorIs(t, err, ErrNoRevisionHistory)
}

func Test_should_fail_when_a_revision_has_no_version_number(t *testing.T) {
	// given
	text := strings.Replace(revisionHistoryHead, "7 'Structure model' 2 0", "7 'Structure model' ? 0", 1)

	// when
	_, err := ReadAuditRevisions(text, true)

	// then
	require.Error(t, err)
	assert.ErrorContains(t, err, `major_revision "" is not a whole number`)
}
