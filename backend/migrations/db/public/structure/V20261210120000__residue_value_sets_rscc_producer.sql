-- residue_value_sets gets a second producer, rscc: the model RSCC job's per-residue RSCC
-- (backend/mmtbx/scripts/model_rscc.py, issue #241), stored on the whole-residue rows of the file's
-- coordinate read with the run that computed it. Its run is the model RSCC run, linked to the model
-- revision that holds the whole-model rscc metric, or to no revision when only the per-residue
-- values were new (the whole-model value had not changed).
--
-- The check is replaced by a wider one, added NOT VALID (no scan; it applies to every insert and
-- update) and validated by V20261210120100. ACCESS EXCLUSIVE on residue_value_sets for
-- milliseconds; lock_timeout makes the migration fail cleanly (nothing applied, rerun it) instead
-- of queueing behind a long transaction.
SET LOCAL lock_timeout = '5s';

ALTER TABLE residue_value_sets
    DROP CONSTRAINT residue_value_sets_producer_check,
    ADD CONSTRAINT residue_value_sets_producer_check CHECK (producer IN ('coordinate_read', 'rscc')) NOT VALID;
