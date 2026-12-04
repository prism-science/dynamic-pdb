package jobs

import (
	"context"
	"fmt"
	"time"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
)

// DatabaseQueue is Queue on the model_computations table's model_rscc rows. A value is current
// when it came from software, the job's pinned cctbx.
type DatabaseQueue struct {
	computations *db.ModelComputationsRepository
	software     models.ComputationSoftware
}

func NewDatabaseQueue(database *db.DB, software models.ComputationSoftware) (*DatabaseQueue, error) {
	if err := software.Validate(); err != nil {
		return nil, fmt.Errorf("model rscc queue: %w", err)
	}
	return &DatabaseQueue{computations: database.ModelComputations, software: software}, nil
}

const rsccKind = models.ModelComputationKindRSCC

func (q *DatabaseQueue) AddDue(ctx context.Context, now time.Time) (int64, error) {
	added, err := q.computations.AddModelRSCCDue(ctx, q.software, now)
	if err != nil {
		return 0, fmt.Errorf("model rscc queue: %w", err)
	}
	return added, nil
}

func (q *DatabaseQueue) DueCount(ctx context.Context) (int64, error) {
	due, err := q.computations.DueModelRSCCCount(ctx, q.software)
	if err != nil {
		return 0, fmt.Errorf("model rscc queue: %w", err)
	}
	return due, nil
}

func (q *DatabaseQueue) ClaimDue(
	ctx context.Context,
	now time.Time,
	limit int,
	lease time.Duration,
	maxAttempts int,
) ([]models.ModelComputationClaim, error) {
	claims, err := q.computations.ClaimDue(ctx, rsccKind, q.software, now, limit, lease, maxAttempts)
	if err != nil {
		return nil, fmt.Errorf("model rscc queue: %w", err)
	}
	return claims, nil
}

func (q *DatabaseQueue) Finish(ctx context.Context, claim models.ModelComputationClaim, result models.ModelComputationResult) error {
	if err := q.computations.Finish(ctx, rsccKind, claim.ModelID, claim.ClaimID, result); err != nil {
		return fmt.Errorf("model rscc queue: %w", err)
	}
	return nil
}

func (q *DatabaseQueue) Retry(ctx context.Context, claim models.ModelComputationClaim, retryAt time.Time, detail string) error {
	if err := q.computations.Retry(ctx, rsccKind, claim.ModelID, claim.ClaimID, retryAt, detail); err != nil {
		return fmt.Errorf("model rscc queue: %w", err)
	}
	return nil
}

func (q *DatabaseQueue) Defer(ctx context.Context, claim models.ModelComputationClaim, retryAt time.Time, detail string) error {
	if err := q.computations.Defer(ctx, rsccKind, claim.ModelID, claim.ClaimID, retryAt, detail); err != nil {
		return fmt.Errorf("model rscc queue: %w", err)
	}
	return nil
}

func (q *DatabaseQueue) Counts(ctx context.Context) ([]models.ModelComputationCount, error) {
	counts, err := q.computations.Counts(ctx, rsccKind)
	if err != nil {
		return nil, fmt.Errorf("model rscc queue: %w", err)
	}
	return counts, nil
}
