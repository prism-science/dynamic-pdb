-- Validates residue_value_sets_producer_check, which V20261210120000 replaced NOT VALID. VALIDATE
-- takes SHARE UPDATE EXCLUSIVE on residue_value_sets: the jobs and the API keep reading and writing
-- while it scans the table once, and it writes nothing (every stored row passed the narrower check).
-- lock_timeout makes it fail cleanly instead of queueing behind other DDL on the table.
SET LOCAL lock_timeout = '5s';

ALTER TABLE residue_value_sets VALIDATE CONSTRAINT residue_value_sets_producer_check;
