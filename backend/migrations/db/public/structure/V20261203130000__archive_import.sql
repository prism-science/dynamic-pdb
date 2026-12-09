-- The archive import job's ledger (#249). The job lists the PDB entries RCSB released in a window,
-- judges each against the inclusion rule in backend/config/<env>.yml, and creates the ones that
-- qualify as archive entries with their Deposited model.
--
-- archive_import_runs has one row per run: its mode, release window, state and counts.
--   mode      weekly   the scheduled run after each Wednesday PDB release; its window starts 14
--                      days before the window of the last complete weekly run ended.
--             backfill the batched run over a configured release window, oldest first.
--   status    running  the run has not ended (or the job was killed; finished_at stays null).
--             complete the run looked at every entry of its window.
--             partial  the run stopped at max_entries_per_run or run_for; the next run goes on.
--             failed   the run stopped on an error (error says which).
--   listed    how many entries RCSB released in the window; previously_decided of them needed no
--             new decision (an earlier run added or filed them, found them held, skipped them by
--             the same rule, or failed on them three times); the outcome counts are this run's.
--
-- archive_import_items has one row per PDB ID the job decided on, and keeps the latest decision.
--   outcome   added              the job created the entry and its Deposited model.
--             skipped_rule       the entry does not meet the rule; reason names the first rule
--                                it fails: method, no_structure_factors, resolution or
--                                not_released. rule is the rule it was judged by, so a changed
--                                rule judges it again.
--             held_rerefinement  the entry re-refines one we hold (original_pdb_id); the job filed
--                                it as an in-review Deposited model of that entry, model_id.
--             already_held       an entry or model already names the PDB ID; reason says whether
--                                it is active or in review.
--             failed             RCSB or the database failed for this entry (error says why); the
--                                next runs try again until attempts reaches 3.
-- attempts counts the real runs in a row that reached the same outcome, so a failure is tried by
-- three runs. dry_run rows record what a dry run would do; nothing else was written. A dry run
-- writes rows only for PDB IDs that have none or a dry_run row, and a real run replaces them.
--
-- Both tables start empty and nothing references them, so the migration takes no lock on an
-- existing table.
CREATE TABLE archive_import_runs (
    id                 uuid PRIMARY KEY,
    mode               text NOT NULL,
    dry_run            boolean NOT NULL,
    released_from      date NOT NULL,
    released_to        date NOT NULL,
    status             text NOT NULL,
    listed             integer NOT NULL DEFAULT 0,
    previously_decided integer NOT NULL DEFAULT 0,
    added              integer NOT NULL DEFAULT 0,
    skipped_rule       integer NOT NULL DEFAULT 0,
    held_rerefinement  integer NOT NULL DEFAULT 0,
    already_held       integer NOT NULL DEFAULT 0,
    failed             integer NOT NULL DEFAULT 0,
    error              text,
    started_at         timestamptz NOT NULL,
    finished_at        timestamptz,
    CONSTRAINT archive_import_runs_mode_check CHECK (mode IN ('weekly', 'backfill')),
    CONSTRAINT archive_import_runs_status_check CHECK (status IN ('running', 'complete', 'partial', 'failed')),
    CONSTRAINT archive_import_runs_window_check CHECK (released_from <= released_to),
    CONSTRAINT archive_import_runs_error_check CHECK ((status = 'failed') = (error IS NOT NULL)),
    CONSTRAINT archive_import_runs_finished_check CHECK ((status = 'running') = (finished_at IS NULL))
);

-- The weekly window starts from the last complete real weekly run.
CREATE INDEX archive_import_runs_mode_status_idx ON archive_import_runs (mode, status, released_to)
    WHERE NOT dry_run;

CREATE TABLE archive_import_items (
    pdb_id           text PRIMARY KEY,
    run_id           uuid NOT NULL REFERENCES archive_import_runs(id),
    outcome          text NOT NULL,
    reason           text,
    rule             text,
    released_on      date,
    entry_id         text,
    model_id         text,
    original_pdb_id  text,
    error            text,
    dry_run          boolean NOT NULL DEFAULT false,
    attempts         integer NOT NULL DEFAULT 1 CHECK (attempts >= 1),
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT archive_import_items_pdb_id_check CHECK (pdb_id = upper(btrim(pdb_id)) AND pdb_id <> ''),
    CONSTRAINT archive_import_items_outcome_check CHECK (outcome IN (
        'added', 'skipped_rule', 'held_rerefinement', 'already_held', 'failed'
    )),
    CONSTRAINT archive_import_items_reason_check CHECK (CASE outcome
        WHEN 'skipped_rule' THEN reason IS NOT NULL AND rule IS NOT NULL
            AND reason IN ('method', 'no_structure_factors', 'resolution', 'not_released')
        WHEN 'already_held' THEN reason IS NOT NULL AND reason IN ('active', 'in_review')
        ELSE reason IS NULL
    END),
    CONSTRAINT archive_import_items_error_check CHECK ((outcome = 'failed') = (error IS NOT NULL)),
    -- A dry run creates nothing, so only real rows name what the job created.
    CONSTRAINT archive_import_items_created_check CHECK (
        dry_run OR outcome NOT IN ('added', 'held_rerefinement') OR (entry_id IS NOT NULL AND model_id IS NOT NULL)
    ),
    CONSTRAINT archive_import_items_rerefinement_check CHECK (
        outcome <> 'held_rerefinement' OR original_pdb_id IS NOT NULL
    )
);

CREATE INDEX archive_import_items_run_id_idx ON archive_import_items (run_id);
