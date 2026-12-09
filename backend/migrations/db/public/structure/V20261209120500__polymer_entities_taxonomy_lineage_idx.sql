-- Serves the model search's taxon_id filter, with containment (@>): the list holds the NCBI
-- taxonomy IDs of the entity's source organisms and of every taxon above them, about 30 numbers
-- for a eukaryote. Size not measured.
--
-- CONCURRENTLY: takes only SHARE UPDATE EXCLUSIVE, so reads and writes continue. It waits for
-- older transactions to finish, so no lock_timeout is set here. It cannot run in a transaction
-- (executeInTransaction=false), so a failure or interruption is not rolled back: Flyway records
-- the migration as failed and may leave an INVALID index. Recover with:
--   1. DROP INDEX CONCURRENTLY IF EXISTS polymer_entities_taxonomy_lineage_idx;
--   2. flyway repair
--   3. flyway migrate
--
-- The indexed expression is written exactly as the model search query in
-- backend/internal/db/model_search.go writes it (without the table name); the planner uses the
-- index only then. TestModelSearchIndexExpressions checks the two agree.
CREATE INDEX CONCURRENTLY IF NOT EXISTS polymer_entities_taxonomy_lineage_idx
    ON polymer_entities USING gin ((metadata -> 'taxonomy_lineage_ids') jsonb_path_ops);
