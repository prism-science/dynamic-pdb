package db

import (
	"fmt"

	"github.com/lib/pq"
)

// RemovedEntryExclusion leaves out of a list the entries the PDB removed from its archive, and
// their models: entries whose active revision carries an archive_status (obsolete, withdrawn,
// removed or transferred). A request that names such an entry by PDB ID still finds it.
type RemovedEntryExclusion struct {
	// NamedPDBIDs keeps a removed entry whose own PDB ID, or the PDB ID of one of its active
	// models, is one of these, ignoring case.
	NamedPDBIDs []string
}

// removedEntryArchiveStatusExpression is the archive status of an active entry revision, null
// while the PDB serves the entry. The partial index of migration
// V20261207120000__entry_revisions_active_removed_idx is written with the same expression
// (without the table alias): the planner uses the index only then.
// TestRemovedEntryIndexExpression checks the two agree. It reads the key with "->", not the jsonb
// "?" operator, which sqlx.Rebind would take for a bind variable.
const removedEntryArchiveStatusExpression = `(removed_entry.metadata -> 'archive_status')`

// removedEntryExclusionCondition is the SQL condition that keeps the entry whose ID is
// entryIDColumn unless exclusion leaves it out. It adds its arguments to args under names that
// start with prefix, so two conditions can share args.
//
// The removed entries are gathered once, into an array, from the partial index: a few dozen rows.
// Keep that form: written as "not exists", the planner guesses that a large share of entries
// carry an archive status, so it joins every model before ordering them, and the first page of
// GET /v1/models becomes thousands of times slower.
func removedEntryExclusionCondition(
	entryIDColumn string,
	exclusion RemovedEntryExclusion,
	prefix string,
	args map[string]any,
) string {
	namedPDBIDs := normalizedPDBIDs(exclusion.NamedPDBIDs)
	named := ""
	if len(namedPDBIDs) > 0 {
		argument := prefix + "named_pdb_ids"
		args[argument] = pq.Array(namedPDBIDs)
		// coalesce: an entry without a PDB ID is never named, and "<> all" of null would be null.
		named = fmt.Sprintf(`
			    and coalesce(upper(removed_entry.metadata #>> '{external_refs,pdb}'), '') <> all(:%[1]s)
			    and not exists (
			      select 1
			      from models named_model
			      join model_revisions named_model_revision on named_model_revision.model_id = named_model.id
			      where named_model.entry_id = removed_entry.entry_id
			        and named_model.state = 'active'
			        and named_model_revision.state = 'active'
			        and upper(named_model_revision.metadata #>> '{external_refs,pdb}') = any(:%[1]s)
			    )`, argument)
	}
	return fmt.Sprintf(`%s <> all(array(
			  select removed_entry.entry_id
			  from entry_revisions removed_entry
			  where removed_entry.state = 'active'
			    and %s is not null%s
			))`, entryIDColumn, removedEntryArchiveStatusExpression, named)
}
