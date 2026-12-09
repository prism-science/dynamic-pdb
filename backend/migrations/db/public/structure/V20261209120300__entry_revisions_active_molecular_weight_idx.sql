-- Serves the model search's molecular_weight range. A missing or non-numeric weight indexes as
-- null and never matches. Size not measured.
--
-- CONCURRENTLY: takes only SHARE UPDATE EXCLUSIVE, so reads and writes continue. It waits for
-- older transactions to finish, so no lock_timeout is set here. It cannot run in a transaction
-- (executeInTransaction=false), so a failure or interruption is not rolled back: Flyway records
-- the migration as failed and may leave an INVALID index. Recover with:
--   1. DROP INDEX CONCURRENTLY IF EXISTS entry_revisions_active_molecular_weight_idx;
--   2. flyway repair
--   3. flyway migrate
--
-- The indexed expression is written exactly as the model search query in
-- backend/internal/db/model_search.go writes it (without the table name); the planner uses the
-- index only then. TestModelSearchIndexExpressions checks the two agree.
CREATE INDEX CONCURRENTLY IF NOT EXISTS entry_revisions_active_molecular_weight_idx
    ON entry_revisions ((case when jsonb_typeof(metadata #> '{archive_annotations,molecular_weight_kda}') = 'number'
                              then cast(metadata #>> '{archive_annotations,molecular_weight_kda}' as numeric) end))
    WHERE state = 'active';
