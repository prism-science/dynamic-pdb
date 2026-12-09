package db

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The default exclusion of removed entries reads the partial index only when the query writes
// the predicate's expression as the migration does.
func TestRemovedEntryIndexExpression(t *testing.T) {
	// given
	contents, err := os.ReadFile(filepath.Join("..", "..", "migrations", "db", "public", "structure",
		"V20261207120000__entry_revisions_active_removed_idx.sql"))
	require.NoError(t, err)

	// when
	statement := normalizedSQL(withoutSQLComments(string(contents)))
	expression := normalizedSQL(strings.ReplaceAll(removedEntryArchiveStatusExpression, "removed_entry.", ""))

	// then
	assert.Contains(t, statement, "on entry_revisions (entry_id)")
	assert.Contains(t, statement, "where state = 'active' and "+expression+" is not null")
}

func Test_should_gather_removed_entries_once_and_keep_named_ones_when_exclusion_names_pdb_ids(t *testing.T) {
	// given
	args := map[string]any{}

	// when
	condition := removedEntryExclusionCondition("models.entry_id",
		RemovedEntryExclusion{NamedPDBIDs: []string{" 8cm8 ", "8CM8", ""}}, "search_removed_entry_", args)

	// then
	normalized := normalizedSQL(condition)
	assert.True(t, strings.HasPrefix(normalized, "models.entry_id <> all(array(select removed_entry.entry_id"), normalized)
	assert.Contains(t, normalized, "removed_entry.state = 'active' and "+normalizedSQL(removedEntryArchiveStatusExpression)+" is not null")
	assert.Contains(t, normalized, "<> all(:search_removed_entry_named_pdb_ids)")
	require.Contains(t, args, "search_removed_entry_named_pdb_ids")
	assert.Len(t, args, 1)
}

func Test_should_leave_out_every_removed_entry_when_exclusion_names_none(t *testing.T) {
	// given
	args := map[string]any{}

	// when
	condition := removedEntryExclusionCondition("entry_revisions.entry_id", RemovedEntryExclusion{}, "removed_entry_", args)

	// then
	assert.NotContains(t, condition, "named")
	assert.Empty(t, args)
}
