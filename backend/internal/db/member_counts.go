package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
)

// MemberCountsRepository reads what the coordinate-index job's member-count writes (issue #237)
// work from: the active Ensemble revisions without member_count whose primary file's coordinate
// index set has one. The revisions themselves are written through jobs.ComputedRevisionWriter.
type MemberCountsRepository struct {
	db       *sqlx.DB
	queriers *QuerierProvider
}

func NewMemberCountsRepository(database *sqlx.DB, queriers *QuerierProvider) *MemberCountsRepository {
	return &MemberCountsRepository{
		db:       database,
		queriers: queriers,
	}
}

// MemberCountTarget is an active Ensemble revision without member_count whose primary file's last
// read found one.
type MemberCountTarget struct {
	RevisionID uuid.UUID `db:"revision_id"`
	EntryID    string    `db:"entry_id"`
	ModelID    string    `db:"model_id"`
	ArtifactID uuid.UUID `db:"artifact_id"`
	// MemberCount is coordinate_index_sets.member_count of the revision's primary file.
	MemberCount int `db:"member_count"`
	// ReaderVersion is the coordinate index reader version of that read.
	ReaderVersion string `db:"reader_version"`
}

// Targets lists up to limit active Ensemble revisions of active models of active entries that have
// no member_count, whose primary file's set is done with a member_count, in (created_at, id) order
// through the active revisions' (model_type, created_at, id) index. A model with a revision waiting
// for review is left out: a new active revision would make that one unapprovable, and listing it
// every run would take a place of the run's limit. Each written revision drops out of the listing,
// so each run starts again from the first.
func (r *MemberCountsRepository) Targets(ctx context.Context, limit int) ([]MemberCountTarget, error) {
	if limit <= 0 {
		return nil, errors.New("listing limit must be positive")
	}
	query := `select revisions.id as revision_id, models.entry_id, revisions.model_id,
			         sets.artifact_id, sets.member_count, sets.reader_version
			  from model_revisions revisions
			  join models on models.id = revisions.model_id
			  join entries on entries.id = models.entry_id and entries.state = 'active'
			  join coordinate_index_sets sets on sets.artifact_id = revisions.primary_artifact_id
			  where revisions.state = 'active'
			    and revisions.model_state = 'active'
			    and revisions.metadata ->> 'model_type' = 'Ensemble'
			    and jsonb_typeof(revisions.metadata -> 'member_count') is distinct from 'number'
			    and sets.status = 'done'
			    and sets.member_count is not null
			    and not exists (select 1 from model_revisions pending
			                    where pending.model_id = revisions.model_id and pending.state = 'in_review')
			  order by revisions.created_at, revisions.id
			  limit $1`
	targets := []MemberCountTarget{}
	if err := r.queriers.Querier(ctx, r.db).SelectContext(ctx, &targets, query, limit); err != nil {
		return nil, fmt.Errorf("list ensemble revisions without member_count: %w", err)
	}
	return targets, nil
}

// FileMemberCount returns the member_count of a model file's done coordinate index set; nil when the
// set has none, is not done, or does not exist.
func (r *MemberCountsRepository) FileMemberCount(ctx context.Context, artifactID uuid.UUID) (*int, error) {
	var count sql.NullInt64
	query := `select member_count from coordinate_index_sets where artifact_id = $1 and status = 'done'`
	err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &count, query, artifactID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read member_count of model file %s: %w", artifactID, err)
	}
	return intPtrFromSQL(count), nil
}
