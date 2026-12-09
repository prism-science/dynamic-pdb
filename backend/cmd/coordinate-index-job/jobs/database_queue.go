package jobs

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/cif"
)

// DatabaseQueue is Queue on the coordinate_index_sets table.
type DatabaseQueue struct {
	database *db.DB
}

func NewDatabaseQueue(database *db.DB) *DatabaseQueue {
	return &DatabaseQueue{database: database}
}

func (q *DatabaseQueue) AddMissingSince(ctx context.Context, since time.Time, archiveFiles bool) (int64, error) {
	added, err := q.database.CoordinateIndex.AddMissingSince(ctx, since, archiveFiles)
	if err != nil {
		return 0, fmt.Errorf("coordinate index queue: %w", err)
	}
	return added, nil
}

func (q *DatabaseQueue) AddFillAfter(ctx context.Context, after uuid.UUID, limit int, archiveFiles bool) (models.MissingSetsPage, error) {
	page, err := q.database.CoordinateIndex.AddFillAfter(ctx, after, limit, archiveFiles)
	if err != nil {
		return models.MissingSetsPage{}, fmt.Errorf("coordinate index queue: %w", err)
	}
	return page, nil
}

func (q *DatabaseQueue) HasPendingFill(ctx context.Context) (bool, error) {
	pending, err := q.database.CoordinateIndex.HasPendingFill(ctx)
	if err != nil {
		return false, fmt.Errorf("coordinate index queue: %w", err)
	}
	return pending, nil
}

func (q *DatabaseQueue) RequeueForNewEntries(ctx context.Context, since time.Time, now time.Time) (int64, error) {
	queued, err := q.database.CoordinateIndex.RequeueForNewEntries(ctx, since, now)
	if err != nil {
		return 0, fmt.Errorf("coordinate index queue: %w", err)
	}
	return queued, nil
}

func (q *DatabaseQueue) RequeueForEnsembleTypeChanges(ctx context.Context, since time.Time, now time.Time) (int64, error) {
	queued, err := q.database.CoordinateIndex.RequeueForEnsembleTypeChanges(ctx, since, now)
	if err != nil {
		return 0, fmt.Errorf("coordinate index queue: %w", err)
	}
	return queued, nil
}

func (q *DatabaseQueue) RequeueForDepositedFiles(
	ctx context.Context,
	since time.Time,
	now time.Time,
	retries models.ResidueMappingRetries,
) (int64, error) {
	queued, err := q.database.CoordinateIndex.RequeueForDepositedFiles(ctx, since, now, retries)
	if err != nil {
		return 0, fmt.Errorf("coordinate index queue: %w", err)
	}
	return queued, nil
}

func (q *DatabaseQueue) RequeueForConformersAfter(
	ctx context.Context,
	after uuid.UUID,
	limit int,
	version string,
	now time.Time,
) (models.RequeuedSetsPage, error) {
	page, err := q.database.CoordinateIndex.RequeueForConformersAfter(ctx, after, limit, version, now)
	if err != nil {
		return models.RequeuedSetsPage{}, fmt.Errorf("coordinate index queue: %w", err)
	}
	return page, nil
}

func (q *DatabaseQueue) RequeueForMemberCountsAfter(
	ctx context.Context,
	after uuid.UUID,
	limit int,
	version string,
	now time.Time,
) (models.RequeuedSetsPage, error) {
	page, err := q.database.CoordinateIndex.RequeueForMemberCountsAfter(ctx, after, limit, version, now)
	if err != nil {
		return models.RequeuedSetsPage{}, fmt.Errorf("coordinate index queue: %w", err)
	}
	return page, nil
}

func (q *DatabaseQueue) RequeueForResidueRowsAfter(
	ctx context.Context,
	after uuid.UUID,
	limit int,
	version string,
	archiveCopies bool,
	now time.Time,
) (models.RequeuedSetsPage, error) {
	page, err := q.database.CoordinateIndex.RequeueForResidueRowsAfter(ctx, after, limit, version, archiveCopies, now)
	if err != nil {
		return models.RequeuedSetsPage{}, fmt.Errorf("coordinate index queue: %w", err)
	}
	return page, nil
}

func (q *DatabaseQueue) DepositedFileOf(ctx context.Context, artifactID uuid.UUID) (*models.DepositedFile, error) {
	file, err := q.database.CoordinateIndex.DepositedFileOf(ctx, artifactID)
	if err != nil {
		return nil, fmt.Errorf("coordinate index queue: %w", err)
	}
	return file, nil
}

func (q *DatabaseQueue) ClaimDue(
	ctx context.Context,
	now time.Time,
	limit int,
	lease time.Duration,
	maxAttempts int,
) ([]models.CoordinateIndexClaim, error) {
	claims, err := q.database.CoordinateIndex.ClaimDue(ctx, now, limit, lease, maxAttempts)
	if err != nil {
		return nil, fmt.Errorf("coordinate index queue: %w", err)
	}
	return claims, nil
}

func (q *DatabaseQueue) RecordFailure(ctx context.Context, artifactID uuid.UUID, message string, retryAt *time.Time) error {
	if err := q.database.CoordinateIndex.RecordFailure(ctx, artifactID, message, retryAt); err != nil {
		return fmt.Errorf("coordinate index queue: %w", err)
	}
	return nil
}

func (q *DatabaseQueue) ModelOfFile(ctx context.Context, artifactID uuid.UUID) (*models.FileModel, error) {
	model, err := q.database.CoordinateIndex.ModelOfFile(ctx, artifactID)
	if err != nil {
		return nil, fmt.Errorf("coordinate index queue: %w", err)
	}
	return model, nil
}

func (q *DatabaseQueue) Save(
	ctx context.Context,
	artifactID uuid.UUID,
	read cif.CoordinateIndex,
	mapping *models.FileResidueMapping,
	readAt time.Time,
	conformers bool,
	rows *StoredResidueRows,
) (SavedIndex, error) {
	var saved SavedIndex
	var stored *models.FileConformers
	params := db.SaveCoordinateIndexParams{
		ArtifactID:    artifactID,
		ReaderVersion: cif.CoordinateIndexVersion,
		ReadAt:        readAt,
		MemberCount:   read.MemberCount(),
		Resolve: func(fasta models.ModelFileFASTA) (db.ResolvedIndex, error) {
			resolved, err := resolveIndex(read, fasta)
			if err != nil {
				return db.ResolvedIndex{}, err
			}
			saved = resolved
			return db.ResolvedIndex{Chains: resolved.Chains, Warnings: resolved.Warnings}, nil
		},
	}
	if conformers {
		params.Conformers = func(ensembleType bool) (models.FileConformers, error) {
			resolved, err := storedConformers(read.Conformers, mapping, ensembleType)
			if err != nil {
				return models.FileConformers{}, err
			}
			stored = &resolved
			return resolved, nil
		}
	}
	if rows != nil {
		write, err := residueValueSetWrite(*rows)
		if err != nil {
			return SavedIndex{}, fmt.Errorf("coordinate index queue: residue rows: %w", err)
		}
		params.ResidueRows = &write
	}
	if err := q.database.SaveCoordinateIndex(ctx, params); err != nil {
		return SavedIndex{}, fmt.Errorf("coordinate index queue: %w", err)
	}
	saved.Conformers = stored
	return saved, nil
}
