-- The revisions a model_computations row's verdict holds for. A no_value row is about the model as
-- it was: a correction on the same coordinate file (the model's type, the entry's structure
-- method) can change the answer, so the queue fill takes the row back when the model's or the
-- entry's active revision is no longer the one recorded, and leaves it as it is otherwise.
--   model_revision_id  done: the revision that has the value (as before). no_value: the model's
--                      active revision the verdict held for.
--   entry_revision_id  done and no_value: the entry's active revision the verdict held for; null
--                      when the entry had none.
-- Pending and failed rows have neither. The check holds that for model_revision_id only: the
-- code before this column resets a row to pending without clearing entry_revision_id, and a
-- revert to it must keep filling the queue. That code never reads the column.
--
-- The new column changes no row. Replacing the check takes ACCESS EXCLUSIVE on model_computations
-- and scans it once; the foreign key takes SHARE ROW EXCLUSIVE on entry_revisions for
-- milliseconds. lock_timeout makes the migration fail cleanly (nothing applied, rerun it) instead
-- of queueing behind a claim or a long transaction.
SET LOCAL lock_timeout = '5s';

ALTER TABLE model_computations
    ADD COLUMN entry_revision_id uuid REFERENCES entry_revisions(id),
    DROP CONSTRAINT model_computations_finished_check,
    ADD CONSTRAINT model_computations_finished_check CHECK (
        (status = 'pending') = (finished_at IS NULL)
        AND (status IN ('no_value', 'failed')) = (reason IS NOT NULL)
        AND (status <> 'done' OR model_revision_id IS NOT NULL)
        AND (status IN ('done', 'no_value') OR model_revision_id IS NULL)
        AND (status = 'pending' OR claim_id IS NULL)
    );
