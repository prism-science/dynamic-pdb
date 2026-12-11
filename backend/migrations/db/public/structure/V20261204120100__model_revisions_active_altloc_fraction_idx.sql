-- Serves the model search's altloc_fraction range without reading metadata: archive models keep
-- residue_data in metadata, so reading it means unpacking about 10 kB per row. A missing or
-- non-numeric fraction indexes as null and never matches. Size not measured;
-- model_revisions_active_model_type_idx, over the same rows, is about 13 MB.
--
-- CONCURRENTLY: takes only SHARE UPDATE EXCLUSIVE, so reads and writes continue. It waits for
-- older transactions to finish, so no lock_timeout is set here. It cannot run in a transaction
-- (executeInTransaction=false), so a failure or interruption is not rolled back: Flyway records
-- the migration as failed and may leave an INVALID index. Recover with:
--   1. DROP INDEX CONCURRENTLY IF EXISTS model_revisions_active_altloc_fraction_idx;
--   2. flyway repair
--   3. flyway migrate
--
-- The indexed expression is written exactly as the model search query in
-- backend/internal/db/model_search.go writes it (without the table name); the planner uses the
-- index only then. TestModelSearchIndexExpressions checks the two agree.
CREATE INDEX CONCURRENTLY IF NOT EXISTS model_revisions_active_altloc_fraction_idx
    ON model_revisions ((case when jsonb_typeof(metadata -> 'altloc_fraction') = 'number'
                              then cast(metadata ->> 'altloc_fraction' as numeric) end))
    WHERE state = 'active';
