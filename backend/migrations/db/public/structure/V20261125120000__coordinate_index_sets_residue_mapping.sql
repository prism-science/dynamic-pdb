-- coordinate_index_sets.residue_mapping records how the last read with conformer counts mapped the
-- residues a file writes without label numbering (PDB format) to label numbering through the
-- entry's deposited mmCIF (researchers' answer of 17 Nov, Q2):
--   mapped                 the deposited mmCIF's _pdbx_poly_seq_scheme was read and applied;
--   no_deposited_model     the file's models had no single entry with an active Deposited model;
--   deposited_unavailable  the deposited file could not be located, opened or read to the end (not
--                          copied yet, say);
--   deposited_unusable     the deposited file is not mmCIF, has no usable scheme or is over the
--                          read limit.
-- Null when the read had nothing to map (counts off, an ensemble, every residue label-numbered).
-- residue_mapping_checked_at is when that read looked for the entry's deposited mmCIF, set with it.
-- The coordinate-index job reads a no_deposited_model or deposited_unavailable file again once its
-- entry gains a Deposited model or that model's file is copied after that time
-- (RequeueForDepositedFiles). A CHECK passes when its expression is NULL, so it is wrapped in
-- coalesce(..., false).
--
-- ADD COLUMN without a default changes only the catalog. The check is added NOT VALID (no scan; it
-- applies to every insert and update) and validated by V20261125120100. ACCESS EXCLUSIVE on
-- coordinate_index_sets for milliseconds; lock_timeout makes the migration fail cleanly (nothing
-- applied, rerun it) instead of queueing behind a long transaction.
SET LOCAL lock_timeout = '5s';

ALTER TABLE coordinate_index_sets
    ADD COLUMN residue_mapping            text,
    ADD COLUMN residue_mapping_checked_at timestamptz,
    ADD CONSTRAINT coordinate_index_sets_residue_mapping_check CHECK (coalesce(
        (residue_mapping IS NULL AND residue_mapping_checked_at IS NULL)
        OR (residue_mapping IN ('mapped', 'no_deposited_model', 'deposited_unavailable', 'deposited_unusable')
            AND residue_mapping_checked_at IS NOT NULL),
        false)
    ) NOT VALID;
