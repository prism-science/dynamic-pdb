package db

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"

	"dynamic-pdb/backend/internal/models"
)

// CoordinateRefreshRepository reads what the coordinate file refresh (cmd/coordinate-refresh)
// works from: the Deposited models whose coordinate file no longer matches the copy we described.
type CoordinateRefreshRepository struct {
	db       *sqlx.DB
	queriers *QuerierProvider
}

func NewCoordinateRefreshRepository(database *sqlx.DB, queriers *QuerierProvider) *CoordinateRefreshRepository {
	return &CoordinateRefreshRepository{
		db:       database,
		queriers: queriers,
	}
}

// MismatchedCoordinateFile is the active revision of a Deposited model whose primary file failed
// its checksum: the bytes the checksum job read differ from the sha256 or size the file declares.
type MismatchedCoordinateFile struct {
	EntryID    string
	ModelID    string
	RevisionID uuid.UUID
	// PDBID is the revision's PDB reference, as the model sync reads it; empty when it has none.
	PDBID string
	// File is the primary coordinate file, with the checksum job's result: the sha256 and size of
	// the bytes it read, and when.
	File     models.Artifact
	InReview bool
	// SyncVersion is the RCSB version the model's data-sync job last applied; nil when the model
	// has no job, or its job has not run yet.
	SyncVersion *models.ArchiveVersion
}

type mismatchedCoordinateFileRow struct {
	EntryID         string         `db:"entry_id"`
	ModelID         string         `db:"model_id"`
	RevisionID      uuid.UUID      `db:"revision_id"`
	PDBID           sql.NullString `db:"pdb_id"`
	InReview        bool           `db:"in_review"`
	SyncOrdinal     sql.NullInt64  `db:"sync_ordinal"`
	SyncVersion     sql.NullString `db:"sync_version"`
	SyncVersionDate sql.NullTime   `db:"sync_version_date"`
	artifactRow
}

// mismatchedCoordinateFilesQuery lists, in model order after $1, the active revisions of active
// Deposited models of active entries whose primary artifact is a model file with a mismatched
// checksum. $3, when not null, keeps only the models whose PDB reference is one of its IDs.
const mismatchedCoordinateFilesQuery = `select models.entry_id, revisions.model_id, revisions.id as revision_id,
		       upper(revisions.metadata -> 'external_refs' ->> 'pdb') as pdb_id,
		       exists (select 1 from model_revisions pending
		               where pending.model_id = revisions.model_id and pending.state = 'in_review') as in_review,
		       jobs.archive_revision_ordinal as sync_ordinal, jobs.archive_version as sync_version,
		       jobs.archive_revision_date as sync_version_date,
		       files.id, files.name, files.level, files.type, files.uri, files.sha256, files.format,
		       files.size_bytes, files.metadata, files.created_by, files.created_at,
		       checksums.status as checksum_status, checksums.sha256 as checksum_sha256,
		       checksums.size_bytes as checksum_size_bytes, checksums.stored_uri as checksum_stored_uri,
		       checksums.copy_status as checksum_copy_status, checksums.checked_at as checksum_checked_at
		from artifact_checksums checksums
		join artifacts files on files.id = checksums.artifact_id and files.type = 'model'
		join model_revisions revisions on revisions.primary_artifact_id = files.id
		join models on models.id = revisions.model_id
		join entries on entries.id = models.entry_id and entries.state = 'active'
		left join data_sync_jobs jobs on jobs.entry_id = models.entry_id and jobs.model_id = models.id
		where checksums.status = 'mismatch'
		  and revisions.state = 'active'
		  and revisions.model_state = 'active'
		  and revisions.metadata ->> 'model_type' = 'Deposited'
		  and revisions.model_id > $1
		  and ($3::text[] is null or upper(revisions.metadata -> 'external_refs' ->> 'pdb') = any($3::text[]))
		order by revisions.model_id
		limit $2`

// MismatchedAfter lists up to limit models with a mismatched coordinate file, after afterModelID
// in model ID order; pdbIDs, when not empty, keeps only the models of those PDB IDs (upper case).
// A refreshed model links a new file, which is not a mismatch, so a rerun no longer lists it.
func (r *CoordinateRefreshRepository) MismatchedAfter(
	ctx context.Context,
	afterModelID string,
	limit int,
	pdbIDs []string,
) ([]MismatchedCoordinateFile, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("page limit must be positive, got %d", limit)
	}
	var filter any
	if len(pdbIDs) > 0 {
		filter = pq.Array(pdbIDs)
	}
	var rows []mismatchedCoordinateFileRow
	if err := r.queriers.Querier(ctx, r.db).SelectContext(
		ctx, &rows, mismatchedCoordinateFilesQuery, afterModelID, limit, filter,
	); err != nil {
		return nil, fmt.Errorf("list mismatched coordinate files after model %q: %w", afterModelID, err)
	}
	files := make([]MismatchedCoordinateFile, 0, len(rows))
	for _, row := range rows {
		file, err := artifactFromRow(&row.artifactRow)
		if err != nil {
			return nil, fmt.Errorf("coordinate file of model %s: %w", row.ModelID, err)
		}
		listed := MismatchedCoordinateFile{
			EntryID:    row.EntryID,
			ModelID:    row.ModelID,
			RevisionID: row.RevisionID,
			PDBID:      row.PDBID.String,
			File:       *file,
			InReview:   row.InReview,
		}
		if row.SyncOrdinal.Valid && row.SyncVersion.Valid {
			listed.SyncVersion = &models.ArchiveVersion{Ordinal: int(row.SyncOrdinal.Int64), Version: row.SyncVersion.String}
			if row.SyncVersionDate.Valid {
				listed.SyncVersion.RevisionDate = &row.SyncVersionDate.Time
			}
		}
		files = append(files, listed)
	}
	return files, nil
}
