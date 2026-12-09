-- The MolProbity calculator's rows in the model_computations work queue: kind 'molprobity' gives a
-- model the MolProbity score, and the clashscore where it has none and is not an archive model
-- (backend/cmd/model-rscc-job/jobs/molprobity.go).
--
-- Replacing the check takes ACCESS EXCLUSIVE on model_computations and scans it once;
-- lock_timeout makes the migration fail cleanly (nothing applied, rerun it) instead of queueing
-- behind a claim.
SET LOCAL lock_timeout = '5s';

ALTER TABLE model_computations
    DROP CONSTRAINT model_computations_kind_check,
    ADD CONSTRAINT model_computations_kind_check CHECK (kind IN ('model_rscc', 'molprobity'));
