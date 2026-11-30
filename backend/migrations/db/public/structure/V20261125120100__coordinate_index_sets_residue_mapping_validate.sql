-- Validates coordinate_index_sets_residue_mapping_check, which V20261125120000 added NOT VALID.
-- VALIDATE takes SHARE UPDATE EXCLUSIVE on coordinate_index_sets: the job and the API keep reading
-- and writing while it scans the table once, and it writes nothing (every row is null until the job
-- stores conformer counts). lock_timeout makes it fail cleanly instead of queueing behind other DDL
-- on the table.
SET LOCAL lock_timeout = '5s';

ALTER TABLE coordinate_index_sets VALIDATE CONSTRAINT coordinate_index_sets_residue_mapping_check;
