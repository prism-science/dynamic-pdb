-- residue_value_sets: the residue rows derived from a model file, one row per (model file, producer)
-- (schema v0.4.0, "Residue rows"). The API returns them as a model revision's
-- residue_data when the revision has no rows of its own, joined by model_revisions.primary_artifact_id
-- as coordinate_index_chains is: values derived from a file belong to the file, so every revision
-- using it shows them.
--
-- producer: what wrote the row. 'coordinate_read' is the coordinate-index job's read of the file
--   (cif.ReadCoordinateIndex, the same pass that reads the chains and conformer counts), with b_iso,
--   occupancy and conformer_count. A later producer (per-residue RSCC) adds its value to this check.
-- run_id: the run that names the producer's software, rule version and parameters; the API returns
--   them as the per-field source of the values. One run per (file, producer), rewritten by each read
--   of the file: the read replaces the values the run describes. Deleting the superseded run instead
--   would make PostgreSQL scan metrics, which has no run_id index, on every read.
-- rules_version: the producer's rule version (cif.ResidueRowsVersion); the job's residue-rows fill
--   reads files again whose rows are missing or from another version.
-- residues, conformer_rows: the whole-residue rows and conformer rows in data.
-- unnumbered_residues: residues left out of data for lack of label numbering (a residue row needs
--   label_seq_id); also in the read's warnings.
-- residue_mapping, residue_mapping_checked_at: how the read mapped author numbering to label numbering
--   through the entry's deposited mmCIF, as coordinate_index_sets.residue_mapping records it for
--   conformer counts; here also for files with several model frames, whose counts record none. Null
--   when nothing needed mapping.
-- data: the rows, in the compact columnar form of backend/internal/residuevalues (decoded only by the
--   backend). PostgreSQL compresses it further (TOAST).
--
-- A CHECK passes when its expression is NULL, so the mapping check is wrapped in coalesce(..., false).
-- A new, empty table: no lock on any table but runs and artifacts (SHARE ROW EXCLUSIVE for the
-- foreign keys, milliseconds). lock_timeout makes the migration fail cleanly (nothing applied, rerun
-- it) instead of queueing behind a long transaction.
SET LOCAL lock_timeout = '5s';

CREATE TABLE residue_value_sets (
    artifact_id                uuid        NOT NULL REFERENCES artifacts(id),
    producer                   text        NOT NULL,
    run_id                     uuid        NOT NULL REFERENCES runs(id),
    rules_version              text        NOT NULL,
    read_at                    timestamptz NOT NULL,
    residues                   integer     NOT NULL,
    conformer_rows             integer     NOT NULL,
    unnumbered_residues        integer     NOT NULL,
    residue_mapping            text,
    residue_mapping_checked_at timestamptz,
    data                       bytea       NOT NULL,
    PRIMARY KEY (artifact_id, producer),
    -- One run per set, so the run's lookup from the set is by primary key; the index this builds
    -- also serves the foreign key when a run is deleted. Built with the table, so it locks nothing.
    CONSTRAINT residue_value_sets_run_id_key UNIQUE (run_id),
    CONSTRAINT residue_value_sets_producer_check CHECK (producer IN ('coordinate_read')),
    CONSTRAINT residue_value_sets_counts_check CHECK (
        residues >= 0 AND conformer_rows >= 0 AND unnumbered_residues >= 0 AND rules_version <> ''),
    CONSTRAINT residue_value_sets_mapping_check CHECK (coalesce(
        (residue_mapping IS NULL AND residue_mapping_checked_at IS NULL)
        OR (residue_mapping IN ('mapped', 'no_deposited_model', 'deposited_unavailable', 'deposited_unusable')
            AND residue_mapping_checked_at IS NOT NULL),
        false))
);
