-- coordinate_index_sets.member_count is how many whole-model states the file's last read found
-- (cif.Members, coordinate index reader 1.2.0; schema v0.3.0, "Counts", member_count): its model
-- frames when it has several, otherwise the alternate location letters on every polymer residue of
-- its one frame. Null when the read found fewer than two or could not tell (a residue with more
-- letters than the reader keeps), and for sets not read since reader 1.2.0. The coordinate-index
-- job gives an active Ensemble revision without member_count this value (issue #237): only that
-- job reads every file whole, since uploads read at most the first 4 MiB.
--
-- ADD COLUMN without a default changes only the catalog. The check is added NOT VALID (no scan; it
-- applies to every insert and update) and validated by V20261208130100. ACCESS EXCLUSIVE on
-- coordinate_index_sets for milliseconds; lock_timeout makes the migration fail cleanly (nothing
-- applied, rerun it) instead of queueing behind a long transaction.
SET LOCAL lock_timeout = '5s';

ALTER TABLE coordinate_index_sets
    ADD COLUMN member_count integer,
    ADD CONSTRAINT coordinate_index_sets_member_count_check CHECK (member_count IS NULL OR member_count >= 2) NOT VALID;
