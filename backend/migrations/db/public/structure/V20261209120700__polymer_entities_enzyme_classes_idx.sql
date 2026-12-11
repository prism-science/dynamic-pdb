-- Serves the model search's enzyme_class filter, with containment (@>): the list holds the
-- entity's EC numbers and every enzyme class above them, so a class matches as a number does.
-- Size not measured.
--
-- CONCURRENTLY: takes only SHARE UPDATE EXCLUSIVE, so reads and writes continue. It waits for
-- older transactions to finish, so no lock_timeout is set here. It cannot run in a transaction
-- (executeInTransaction=false), so a failure or interruption is not rolled back: Flyway records
-- the migration as failed and may leave an INVALID index. Recover with:
--   1. DROP INDEX CONCURRENTLY IF EXISTS polymer_entities_enzyme_classes_idx;
--   2. flyway repair
--   3. flyway migrate
--
-- The indexed expression is written exactly as the model search query in
-- backend/internal/db/model_search.go writes it (without the table name); the planner uses the
-- index only then. TestModelSearchIndexExpressions checks the two agree.
CREATE INDEX CONCURRENTLY IF NOT EXISTS polymer_entities_enzyme_classes_idx
    ON polymer_entities USING gin ((metadata -> 'enzyme_classes') jsonb_path_ops);
