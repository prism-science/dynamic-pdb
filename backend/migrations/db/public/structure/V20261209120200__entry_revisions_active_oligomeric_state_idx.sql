-- Serves the model search's oligomeric_state filter. The text is lowercased, so a value matches
-- ignoring case. An entry with no oligomeric state indexes as null and never matches. Size not
-- measured.
--
-- CONCURRENTLY: takes only SHARE UPDATE EXCLUSIVE, so reads and writes continue. It waits for
-- older transactions to finish, so no lock_timeout is set here. It cannot run in a transaction
-- (executeInTransaction=false), so a failure or interruption is not rolled back: Flyway records
-- the migration as failed and may leave an INVALID index. Recover with:
--   1. DROP INDEX CONCURRENTLY IF EXISTS entry_revisions_active_oligomeric_state_idx;
--   2. flyway repair
--   3. flyway migrate
--
-- The indexed expression is written exactly as the model search query in
-- backend/internal/db/model_search.go writes it (without the table name); the planner uses the
-- index only then. TestModelSearchIndexExpressions checks the two agree.
CREATE INDEX CONCURRENTLY IF NOT EXISTS entry_revisions_active_oligomeric_state_idx
    ON entry_revisions ((lower(metadata #>> '{archive_annotations,oligomeric_state}')))
    WHERE state = 'active';
