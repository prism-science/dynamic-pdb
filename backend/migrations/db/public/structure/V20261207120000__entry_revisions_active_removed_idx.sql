-- Serves the default exclusion of entries the PDB removed from its archive (obsolete, withdrawn,
-- removed or transferred entries): GET /v1/entries, GET /v1/models and new selections gather the
-- entry IDs of active revisions that carry an archive_status once per request. Without this index
-- that means reading every active entry revision; the index holds only the few dozen removed
-- entries, so it stays tiny.
--
-- CONCURRENTLY: takes only SHARE UPDATE EXCLUSIVE, so reads and writes continue. It waits for
-- older transactions to finish, so no lock_timeout is set here. It cannot run in a transaction
-- (executeInTransaction=false), so a failure or interruption is not rolled back: Flyway records
-- the migration as failed and may leave an INVALID index. Recover with:
--   1. DROP INDEX CONCURRENTLY IF EXISTS entry_revisions_active_removed_idx;
--   2. flyway repair
--   3. flyway migrate
--
-- The predicate's expression is written exactly as removedEntryArchiveStatusExpression in
-- backend/internal/db/removed_entries.go writes it (without the table alias); the planner uses
-- the index only then. TestRemovedEntryIndexExpression checks the two agree.
CREATE INDEX CONCURRENTLY IF NOT EXISTS entry_revisions_active_removed_idx
    ON entry_revisions (entry_id)
    WHERE state = 'active' AND (metadata -> 'archive_status') IS NOT NULL;
