package modelcomputation

import (
	"context"
	"errors"
	"fmt"
	"time"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
)

// DueRows queues and counts the models one kind needs a value from software for: the kind's own
// selection (db.ModelComputationsRepository's Add…Due and Due…Count).
type DueRows struct {
	Add   func(ctx context.Context, software models.ComputationSoftware, now time.Time) (int64, error)
	Count func(ctx context.Context, software models.ComputationSoftware) (int64, error)
}

// DatabaseQueue is Queue on the model_computations table's rows of one kind. A value is current
// when it came from software, the job's pinned cctbx.
type DatabaseQueue struct {
	computations *db.ModelComputationsRepository
	kind         models.ModelComputationKind
	software     models.ComputationSoftware
	due          DueRows
}

func NewDatabaseQueue(
	computations *db.ModelComputationsRepository,
	kind models.ModelComputationKind,
	software models.ComputationSoftware,
	due DueRows,
) (*DatabaseQueue, error) {
	if err := kind.Validate(); err != nil {
		return nil, fmt.Errorf("model computation queue: %w", err)
	}
	if err := software.Validate(); err != nil {
		return nil, fmt.Errorf("%s queue: %w", kind, err)
	}
	if computations == nil || due.Add == nil || due.Count == nil {
		return nil, errors.New("model computation queue: the repository and the kind's due rows are required")
	}
	return &DatabaseQueue{computations: computations, kind: kind, software: software, due: due}, nil
}

func (q *DatabaseQueue) wrap(err error) error {
	return fmt.Errorf("%s queue: %w", q.kind, err)
}

func (q *DatabaseQueue) AddDue(ctx context.Context, now time.Time) (int64, error) {
	added, err := q.due.Add(ctx, q.software, now)
	if err != nil {
		return 0, q.wrap(err)
	}
	return added, nil
}

func (q *DatabaseQueue) DueCount(ctx context.Context) (int64, error) {
	due, err := q.due.Count(ctx, q.software)
	if err != nil {
		return 0, q.wrap(err)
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
	claims, err := q.computations.ClaimDue(ctx, q.kind, q.software, now, limit, lease, maxAttempts)
	if err != nil {
		return nil, q.wrap(err)
	}
	return claims, nil
}

func (q *DatabaseQueue) ClaimModelDue(
	ctx context.Context,
	modelID string,
	now time.Time,
	lease time.Duration,
	maxAttempts int,
) ([]models.ModelComputationClaim, error) {
	claims, err := q.computations.ClaimModelDue(ctx, q.kind, q.software, modelID, now, lease, maxAttempts)
	if err != nil {
		return nil, q.wrap(err)
	}
	return claims, nil
}

func (q *DatabaseQueue) Finish(ctx context.Context, claim models.ModelComputationClaim, result models.ModelComputationResult) error {
	if err := q.computations.Finish(ctx, q.kind, claim.ModelID, claim.ClaimID, result); err != nil {
		return q.wrap(err)
	}
	return nil
}

func (q *DatabaseQueue) Retry(ctx context.Context, claim models.ModelComputationClaim, retryAt time.Time, detail string) error {
	if err := q.computations.Retry(ctx, q.kind, claim.ModelID, claim.ClaimID, retryAt, detail); err != nil {
		return q.wrap(err)
	}
	return nil
}

func (q *DatabaseQueue) Defer(ctx context.Context, claim models.ModelComputationClaim, retryAt time.Time, detail string) error {
	if err := q.computations.Defer(ctx, q.kind, claim.ModelID, claim.ClaimID, retryAt, detail); err != nil {
		return q.wrap(err)
	}
	return nil
}

func (q *DatabaseQueue) Counts(ctx context.Context) ([]models.ModelComputationCount, error) {
	counts, err := q.computations.Counts(ctx, q.kind)
	if err != nil {
		return nil, q.wrap(err)
	}
	return counts, nil
}
