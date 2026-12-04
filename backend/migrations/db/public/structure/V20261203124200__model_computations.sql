-- Work queue of the jobs that compute a value per model with mmtbx: one row per model and kind
-- of computation. kind 'model_rscc' is the whole-model RSCC job; another job adds its kind to the
-- check.
--
-- A job adds a pending row for each model that needs its value (no current one: none yet, or one
-- not computed by the job's pinned software from the model's current files), claims due rows
-- with FOR UPDATE SKIP LOCKED so several pods share the work, and finishes each one:
--   done      the model's active revision has a current value; model_revision_id is that
--             revision: the one the job made, or one that got a current value while the row
--             waited.
--   no_value  the model's files cannot give a value (reason says why); a rerun on the same file
--             gives the same answer, so the row is not retried until the model file changes.
--   failed    the computation failed (reason, detail) after the job's last attempt.
-- model_artifact_id is the coordinate file the row is about. A row whose model gets another
-- primary file is pending again.
--
-- next_attempt_at is when the job may take a pending row. A claim moves it ahead by the lease,
-- so a row held by a job that crashed becomes due again by itself.
--
-- claim_id is the claim that holds a pending row. Each claim sets a new one, and the job records
-- its result only while its claim_id is still the row's, so a run whose row was reset (another
-- coordinate file) or claimed again (its lease ran out) cannot overwrite the newer claim. Every
-- recorded result, reset and lost row clears it.
--
-- rescore is set by hand (deploy/README.md) to score a model again although its value is current,
-- for example after a script change; the job then replaces that value. A finished row clears it.
--
-- The foreign keys take SHARE ROW EXCLUSIVE on models, artifacts and model_revisions for
-- milliseconds; lock_timeout makes the migration fail cleanly (nothing applied, rerun it)
-- instead of queueing behind a long transaction.
SET LOCAL lock_timeout = '5s';

CREATE TABLE model_computations (
    model_id           text NOT NULL REFERENCES models(id),
    kind               text NOT NULL CHECK (kind IN ('model_rscc')),
    status             text NOT NULL DEFAULT 'pending'
                       CHECK (status IN ('pending', 'done', 'no_value', 'failed')),
    model_artifact_id  uuid NOT NULL REFERENCES artifacts(id),
    model_revision_id  uuid REFERENCES model_revisions(id),
    reason             text,
    detail             text,
    attempts           integer NOT NULL DEFAULT 0,
    next_attempt_at    timestamptz NOT NULL DEFAULT now(),
    claim_id           uuid,
    rescore            boolean NOT NULL DEFAULT false,
    created_at         timestamptz NOT NULL DEFAULT now(),
    finished_at        timestamptz,
    PRIMARY KEY (model_id, kind),
    CONSTRAINT model_computations_finished_check CHECK (
        (status = 'pending') = (finished_at IS NULL)
        AND (status IN ('no_value', 'failed')) = (reason IS NOT NULL)
        AND (status = 'done') = (model_revision_id IS NOT NULL)
        AND (status = 'pending' OR claim_id IS NULL)
    )
);

-- The claim's scan: due pending rows of one kind, oldest first.
CREATE INDEX model_computations_due_idx
    ON model_computations (kind, next_attempt_at)
    WHERE status = 'pending';
