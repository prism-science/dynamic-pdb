package db

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"dynamic-pdb/backend/internal/models"
)

// AltlocFractionsRepository reads what the altloc_fraction recompute (cmd/altloc-recompute) works
// from: the active revisions of one model type, and the coordinate index's residue totals of their
// primary files.
type AltlocFractionsRepository struct {
	db       *sqlx.DB
	queriers *QuerierProvider
}

func NewAltlocFractionsRepository(database *sqlx.DB, queriers *QuerierProvider) *AltlocFractionsRepository {
	return &AltlocFractionsRepository{
		db:       database,
		queriers: queriers,
	}
}

// ResidueTotals is what the coordinate index holds for one model file to derive its
// altloc_fraction from. Status is nil when the file has no coordinate index set; the counts are nil
// until the file is read with conformer counts.
type ResidueTotals struct {
	Status                 *models.CoordinateIndexStatus `db:"status"`
	Conformers             *models.ConformerScope        `db:"conformers"`
	ResiduesVersion        *string                       `db:"residues_version"`
	Residues               *int                          `db:"residues"`
	MultiConformerResidues *int                          `db:"multi_conformer_residues"`
}

// AltlocRevision is an active model revision as the recompute reads it.
type AltlocRevision struct {
	RevisionID        uuid.UUID
	EntryID           string
	ModelID           string
	CreatedAt         time.Time
	PrimaryArtifactID *uuid.UUID
	// AltlocFraction is the stored metadata.altloc_fraction, nil when the revision has none.
	AltlocFraction *float64
	// ParentAltlocFraction is the parent revision's metadata.altloc_fraction, nil when it has
	// none or the revision has no parent. Only the restore listing fills it.
	ParentAltlocFraction *float64
	// MetadataBytes is the stored size of the revision's metadata: about what a new revision of
	// the model adds to the database, since it copies the metadata.
	MetadataBytes int64
	// InReview says the model has a revision waiting for review. A new active revision would make
	// it unapprovable (its parent would no longer be active), so the recompute leaves the model.
	InReview bool
	// Totals are the coordinate index's totals of the revision's primary file.
	Totals ResidueTotals
}

// AltlocPageKey is where a listing of revisions goes on: after this revision, in (created_at, id)
// order.
type AltlocPageKey struct {
	CreatedAt  time.Time
	RevisionID uuid.UUID
}

type altlocRevisionRow struct {
	RevisionID           uuid.UUID  `db:"revision_id"`
	EntryID              string     `db:"entry_id"`
	ModelID              string     `db:"model_id"`
	CreatedAt            time.Time  `db:"created_at"`
	PrimaryArtifactID    *uuid.UUID `db:"primary_artifact_id"`
	AltlocFraction       []byte     `db:"altloc_fraction"`
	ParentAltlocFraction []byte     `db:"parent_altloc_fraction"`
	MetadataBytes        int64      `db:"metadata_bytes"`
	InReview             bool       `db:"in_review"`
	ResidueTotals
}

// altlocRevisionsQuery lists the active revisions of one model type ($5) of active models of
// active entries, through the active revisions' (model_type, created_at, id) index. A deleted
// entry keeps its models' active revisions but loses its search rows, so its models are left out.
// %s adds the listing's own conditions.
const altlocRevisionsQuery = `select revisions.id as revision_id, models.entry_id, revisions.model_id,
		       revisions.created_at, revisions.primary_artifact_id,
		       revisions.metadata -> 'altloc_fraction' as altloc_fraction,
		       parent.metadata -> 'altloc_fraction' as parent_altloc_fraction,
		       pg_column_size(revisions.metadata) as metadata_bytes,
		       exists (select 1 from model_revisions pending
		               where pending.model_id = revisions.model_id and pending.state = 'in_review') as in_review,
		       sets.status, sets.conformers, sets.residues_version, sets.residues, sets.multi_conformer_residues
		from model_revisions revisions
		join models on models.id = revisions.model_id
		join entries on entries.id = models.entry_id and entries.state = 'active'
		left join model_revisions parent on parent.id = revisions.parent_revision_id
		left join coordinate_index_sets sets on sets.artifact_id = revisions.primary_artifact_id
		where revisions.state = 'active'
		  and revisions.model_state = 'active'
		  and revisions.metadata ->> 'model_type' = $5
		  and (revisions.created_at, revisions.id) > ($1, $2)
		  and revisions.created_at < $3
		  %s
		order by revisions.created_at, revisions.id
		limit $4`

// ActiveAfter lists up to limit active revisions of modelType created before `before`, after key
// in (created_at, id) order. `before` is the run's start: the revisions a run makes come later, so
// a run never lists its own.
func (r *AltlocFractionsRepository) ActiveAfter(
	ctx context.Context,
	modelType models.StructureModelType,
	key AltlocPageKey,
	before time.Time,
	limit int,
) ([]AltlocRevision, error) {
	return r.list(ctx, fmt.Sprintf(altlocRevisionsQuery, ""), modelType, key, before, limit)
}

// RecomputedAfter lists, as ActiveAfter does, the revisions the recompute made that are still
// active: made by createdBy, with a change summary that starts with summaryPrefix. Each comes with
// its parent's altloc_fraction, the value before the recompute.
func (r *AltlocFractionsRepository) RecomputedAfter(
	ctx context.Context,
	modelType models.StructureModelType,
	key AltlocPageKey,
	before time.Time,
	limit int,
	createdBy uuid.UUID,
	summaryPrefix string,
) ([]AltlocRevision, error) {
	conditions := `and revisions.created_by = $6 and starts_with(revisions.change_summary, $7)`
	return r.list(ctx, fmt.Sprintf(altlocRevisionsQuery, conditions), modelType, key, before, limit, createdBy, summaryPrefix)
}

func (r *AltlocFractionsRepository) list(
	ctx context.Context,
	query string,
	modelType models.StructureModelType,
	key AltlocPageKey,
	before time.Time,
	limit int,
	extra ...any,
) ([]AltlocRevision, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("page limit must be positive, got %d", limit)
	}
	args := append([]any{key.CreatedAt, key.RevisionID, before, limit, string(modelType)}, extra...)
	var rows []altlocRevisionRow
	if err := r.queriers.Querier(ctx, r.db).SelectContext(ctx, &rows, query, args...); err != nil {
		return nil, fmt.Errorf("list %s revisions after %s: %w", modelType, key.RevisionID, err)
	}
	revisions := make([]AltlocRevision, 0, len(rows))
	for _, row := range rows {
		stored, err := altlocFractionValue(row.AltlocFraction)
		if err != nil {
			return nil, fmt.Errorf("model revision %s: %w", row.RevisionID, err)
		}
		parent, err := altlocFractionValue(row.ParentAltlocFraction)
		if err != nil {
			return nil, fmt.Errorf("parent of model revision %s: %w", row.RevisionID, err)
		}
		revisions = append(revisions, AltlocRevision{
			RevisionID:           row.RevisionID,
			EntryID:              row.EntryID,
			ModelID:              row.ModelID,
			CreatedAt:            row.CreatedAt,
			PrimaryArtifactID:    row.PrimaryArtifactID,
			AltlocFraction:       stored,
			ParentAltlocFraction: parent,
			MetadataBytes:        row.MetadataBytes,
			InReview:             row.InReview,
			Totals:               row.ResidueTotals,
		})
	}
	return revisions, nil
}

// altlocFractionValue decodes a stored altloc_fraction: nil when there is none, an error when it
// is not a number.
func altlocFractionValue(stored []byte) (*float64, error) {
	if stored == nil {
		return nil, nil
	}
	var value float64
	if err := json.Unmarshal(stored, &value); err != nil {
		return nil, fmt.Errorf("stored altloc_fraction %s is not a number: %w", stored, err)
	}
	return &value, nil
}

// ResidueTotalsOf returns the coordinate index's totals of one model file; Status is nil when the
// file has no set.
func (r *AltlocFractionsRepository) ResidueTotalsOf(ctx context.Context, artifactID uuid.UUID) (ResidueTotals, error) {
	var rows []ResidueTotals
	if err := r.queriers.Querier(ctx, r.db).SelectContext(ctx, &rows,
		`select status, conformers, residues_version, residues, multi_conformer_residues
		 from coordinate_index_sets where artifact_id = $1`, artifactID); err != nil {
		return ResidueTotals{}, fmt.Errorf("read residue totals of %s: %w", artifactID, err)
	}
	if len(rows) == 0 {
		return ResidueTotals{}, nil
	}
	return rows[0], nil
}
