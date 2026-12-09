package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"

	"dynamic-pdb/backend/internal/models"
)

var (
	ErrEntryRevisionNotFound = errors.New("db: entry revision not found")
	ErrEntryRevisionConflict = errors.New("db: entry revision not in the expected state")
)

type EntriesRepository struct {
	db       *sqlx.DB
	queriers *QuerierProvider
}

type EntryRevisionFilters struct {
	ID      *uuid.UUID
	EntryID *string
	// EntryIDs matches revisions of any of these entries. An empty slice is no filter.
	EntryIDs   []string
	State      *models.RevisionState
	States     []models.RevisionState
	EntryState *models.EntryState
	CreatedBy  *uuid.UUID
	PDBIDs     []string
	// EntryOrModelPDBIDs matches entries with one of these PDB IDs, on the entry or on one of its
	// active models.
	EntryOrModelPDBIDs []string
	Limit              *int
	Offset             *int
	// After continues the list (ordered by created_at desc, id desc) past this position.
	// It cannot be combined with Offset.
	After           *ListPosition
	Query           string
	ProteinSequence string
	// ExcludeRemovedEntries leaves out the entries the PDB removed, except those it names. Nil
	// keeps them.
	ExcludeRemovedEntries *RemovedEntryExclusion
}

func (r *EntriesRepository) SetRevisionState(
	ctx context.Context,
	entryID string,
	revisionID uuid.UUID,
	from []models.RevisionState,
	to models.RevisionState,
) (*models.EntryRevision, error) {
	fromStates := make([]string, 0, len(from))
	for _, state := range from {
		fromStates = append(fromStates, string(state))
	}
	query := `update entry_revisions
			  set state = $4, updated_at = now()
			  where id = $2
			    and entry_id = $1
			    and state = any($3::text[])
			  returning id, entry_id, parent_revision_id, revision_number, state, entry_state, change_summary,
			            published_at, title, thumbnail_image_url, metadata, field_sources, compound_sources, glycan_descriptors, created_by,
			            created_at, updated_at`
	updated, err := r.getRevisionWithArgs(ctx, query, entryID, revisionID, pq.Array(fromStates), string(to))
	if errors.Is(err, ErrEntryRevisionNotFound) {
		return nil, ErrEntryRevisionConflict
	}
	if err != nil {
		return nil, fmt.Errorf("set entry revision state: %w", err)
	}
	return updated, nil
}

func (r *EntriesRepository) ActivateRevision(
	ctx context.Context,
	entryID string,
	revisionID uuid.UUID,
) (*models.EntryRevision, error) {
	querier := r.queriers.Querier(ctx, r.db)
	if _, err := querier.ExecContext(
		ctx,
		`update entry_revisions
		 set state = 'archived', updated_at = now()
		 where entry_id = $1 and state = 'active'`,
		entryID,
	); err != nil {
		return nil, fmt.Errorf("archive active entry revision: %w", err)
	}

	query := `update entry_revisions
			  set state = 'active',
			      published_at = now(),
			      revision_number = coalesce(
			          (select max(revision_number) from entry_revisions where entry_id = $1), 0) + 1,
			      updated_at = now()
			  where id = $2
			    and entry_id = $1
			    and state = 'in_review'
			  returning id, entry_id, parent_revision_id, revision_number, state, entry_state, change_summary,
			            published_at, title, thumbnail_image_url, metadata, field_sources, compound_sources, glycan_descriptors, created_by,
			            created_at, updated_at`
	updated, err := r.getRevisionWithArgs(ctx, query, entryID, revisionID)
	if errors.Is(err, ErrEntryRevisionNotFound) {
		return nil, ErrEntryRevisionConflict
	}
	if err != nil {
		return nil, fmt.Errorf("activate entry revision: %w", err)
	}
	if _, err := querier.ExecContext(
		ctx,
		`update entries set state = $2 where id = $1`,
		entryID,
		string(updated.EntryState),
	); err != nil {
		return nil, fmt.Errorf("apply active entry state: %w", err)
	}
	return updated, nil
}

func (r *EntriesRepository) RejectRevision(
	ctx context.Context,
	entryID string,
	revisionID uuid.UUID,
) (*models.EntryRevision, error) {
	query := `update entry_revisions
			  set state = 'rejected',
			      updated_at = now()
			  where id = $2
			    and entry_id = $1
			    and state = 'in_review'
			  returning id, entry_id, parent_revision_id, revision_number, state, entry_state, change_summary,
			            published_at, title, thumbnail_image_url, metadata, field_sources, compound_sources, glycan_descriptors, created_by,
			            created_at, updated_at`
	updated, err := r.getRevisionWithArgs(ctx, query, entryID, revisionID)
	if errors.Is(err, ErrEntryRevisionNotFound) {
		return nil, ErrEntryRevisionConflict
	}
	if err != nil {
		return nil, fmt.Errorf("reject entry revision: %w", err)
	}
	return updated, nil
}

// RejectOpenRevisions rejects every revision of the entry that is still pending or in review,
// and returns how many it rejected.
func (r *EntriesRepository) RejectOpenRevisions(ctx context.Context, entryID string) (int64, error) {
	result, err := r.queriers.Querier(ctx, r.db).ExecContext(
		ctx,
		`update entry_revisions
		 set state = 'rejected',
		     updated_at = now()
		 where entry_id = $1
		   and state in ('pending', 'in_review')`,
		entryID,
	)
	if err != nil {
		return 0, fmt.Errorf("reject open entry revisions: %w", err)
	}
	rejected, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count rejected entry revisions: %w", err)
	}
	return rejected, nil
}

// EntryStatus is an entry's state and whether a revision of it still waits for a decision.
type EntryStatus struct {
	State models.EntryState
	// HasOpenRevision reports a revision that is pending or in review.
	HasOpenRevision bool
}

// GetStatus returns the entry's state and whether it has a pending or in-review revision. A
// missing entry is ErrEntryRevisionNotFound, as reading its revision would be.
func (r *EntriesRepository) GetStatus(ctx context.Context, entryID string) (EntryStatus, error) {
	var row struct {
		State           string `db:"state"`
		HasOpenRevision bool   `db:"has_open_revision"`
	}
	err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &row,
		`select entry.state,
		        exists (
		          select 1
		          from entry_revisions revision
		          where revision.entry_id = entry.id
		            and revision.state in ('pending', 'in_review')
		        ) as has_open_revision
		 from entries entry
		 where entry.id = $1`,
		entryID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return EntryStatus{}, fmt.Errorf("entry %s: %w", entryID, ErrEntryRevisionNotFound)
	}
	if err != nil {
		return EntryStatus{}, fmt.Errorf("get entry status: %w", err)
	}
	return EntryStatus{State: models.EntryState(row.State), HasOpenRevision: row.HasOpenRevision}, nil
}

var liveRevisionStates = []models.RevisionState{
	models.RevisionStatePending,
	models.RevisionStateInReview,
	models.RevisionStateActive,
	models.RevisionStateRejected,
}

func NewEntriesRepository(database *sqlx.DB, queriers *QuerierProvider) *EntriesRepository {
	return &EntriesRepository{
		db:       database,
		queriers: queriers,
	}
}

func (r *EntriesRepository) Create(ctx context.Context, revision models.EntryRevision) (*models.EntryRevision, error) {
	metadata, err := marshalJSON(revision.Metadata)
	if err != nil {
		return nil, fmt.Errorf("prepare entry revision metadata: %w", err)
	}
	fieldSources, err := fieldSourcesToSQL(revision.FieldSources)
	if err != nil {
		return nil, fmt.Errorf("prepare entry revision field sources: %w", err)
	}
	compoundSources, err := optionalJSONToSQL(revision.CompoundSources)
	if err != nil {
		return nil, fmt.Errorf("prepare entry revision compound sources: %w", err)
	}
	glycanDescriptors, err := optionalJSONToSQL(revision.GlycanDescriptors)
	if err != nil {
		return nil, fmt.Errorf("prepare entry revision glycan descriptors: %w", err)
	}
	entryState := revision.EntryState
	if entryState == "" {
		entryState = models.EntryStateActive
	}

	query := `with ensured_entry as (
			    insert into entries(id, state, created_by, created_at)
			    values (:entry_id, 'new', :created_by, :created_at)
			    on conflict (id) do nothing
			    returning id
			  )
			  insert into entry_revisions(
			    id,
			    entry_id,
			    parent_revision_id,
			    revision_number,
			    state,
			    entry_state,
			    change_summary,
			    published_at,
			    title,
			    thumbnail_image_url,
			    metadata,
			    field_sources,
			    compound_sources,
			    glycan_descriptors,
			    created_by,
			    created_at,
			    updated_at
			  )
			  values (
			    :id,
			    :entry_id,
			    :parent_revision_id,
			    :revision_number,
			    :state,
			    :entry_state,
			    :change_summary,
			    :published_at,
			    :title,
			    :thumbnail_image_url,
			    cast(:metadata as jsonb),
			    cast(:field_sources as jsonb),
			    cast(:compound_sources as jsonb),
			    cast(:glycan_descriptors as jsonb),
			    :created_by,
			    :created_at,
			    :updated_at
			  )
			  returning id, entry_id, parent_revision_id, revision_number, state, entry_state, change_summary,
			            published_at, title, thumbnail_image_url, metadata, field_sources, compound_sources, glycan_descriptors, created_by,
			            created_at, updated_at`

	var row entryRevisionRow
	args := map[string]any{
		"id":                  revision.ID,
		"entry_id":            revision.EntryID,
		"parent_revision_id":  revision.ParentRevisionID,
		"revision_number":     revision.RevisionNumber,
		"state":               string(revision.State),
		"entry_state":         string(entryState),
		"change_summary":      revision.ChangeSummary,
		"published_at":        revision.PublishedAt,
		"title":               revision.Title,
		"thumbnail_image_url": revision.ThumbnailImageURL,
		"metadata":            metadata,
		"field_sources":       fieldSources,
		"compound_sources":    compoundSources,
		"glycan_descriptors":  glycanDescriptors,
		"created_by":          revision.CreatedBy,
		"created_at":          revision.CreatedAt,
		"updated_at":          revision.UpdatedAt,
	}
	boundQuery, queryArgs, err := sqlx.Named(query, args)
	if err != nil {
		return nil, fmt.Errorf("bind entry revision insert query: %w", err)
	}
	boundQuery = sqlx.Rebind(sqlx.DOLLAR, boundQuery)

	if err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &row, boundQuery, queryArgs...); err != nil {
		return nil, fmt.Errorf("insert entry revision: %w", err)
	}

	created, err := entryRevisionFromRow(&row)
	if err != nil {
		return nil, fmt.Errorf("decode inserted entry revision: %w", err)
	}
	return created, nil
}

func (r *EntriesRepository) Get(ctx context.Context, filters EntryRevisionFilters) (*models.EntryRevision, error) {
	revisions, err := r.List(ctx, filters)
	if err != nil {
		return nil, fmt.Errorf("list entry revisions for get: %w", err)
	}
	if len(revisions) == 0 {
		return nil, ErrEntryRevisionNotFound
	}
	if len(revisions) > 1 {
		return nil, fmt.Errorf("entry revision get returned %d rows", len(revisions))
	}
	return &revisions[0], nil
}

func (r *EntriesRepository) Lock(ctx context.Context, entryID string) error {
	var lockedEntryID string
	if err := r.queriers.Querier(ctx, r.db).GetContext(
		ctx,
		&lockedEntryID,
		`select id from entries where id = $1 for update`,
		entryID,
	); err != nil {
		return fmt.Errorf("lock entry: %w", err)
	}
	return nil
}

func (r *EntriesRepository) List(
	ctx context.Context,
	filters EntryRevisionFilters,
) ([]models.EntryRevision, error) {
	query, args, err := entryRevisionListQuery(filters)
	if err != nil {
		return nil, fmt.Errorf("build entry revision list query: %w", err)
	}

	rows := make([]entryRevisionRow, 0)
	boundQuery, queryArgs, err := sqlx.Named(query, args)
	if err != nil {
		return nil, fmt.Errorf("bind entry revision list query: %w", err)
	}
	boundQuery = sqlx.Rebind(sqlx.DOLLAR, boundQuery)

	if err := r.queriers.Querier(ctx, r.db).SelectContext(ctx, &rows, boundQuery, queryArgs...); err != nil {
		return nil, fmt.Errorf("list entry revisions: %w", err)
	}

	revisions := make([]models.EntryRevision, 0, len(rows))
	for _, row := range rows {
		revision, err := entryRevisionFromRow(&row)
		if err != nil {
			return nil, fmt.Errorf("decode entry revision: %w", err)
		}
		revisions = append(revisions, *revision)
	}
	return revisions, nil
}

// GetLive returns the latest non-archived revision of an entry. Because an
// update is always a brand-new entry, there is at most one such revision.
func (r *EntriesRepository) GetLive(ctx context.Context, entryID string) (*models.EntryRevision, error) {
	revisions, err := r.List(ctx, EntryRevisionFilters{
		EntryID: &entryID,
		States:  liveRevisionStates,
	})
	if err != nil {
		return nil, fmt.Errorf("list live entry revisions: %w", err)
	}
	if len(revisions) == 0 {
		return nil, ErrEntryRevisionNotFound
	}
	// List orders by created_at asc; the newest live revision is authoritative.
	return &revisions[len(revisions)-1], nil
}

// SaveDraft rewrites the editable fields (and optionally the state) of an
// entry's draft. Only revisions still in the pending or rejected state can be
// written; anything else yields ErrEntryRevisionConflict.
func (r *EntriesRepository) SaveDraft(ctx context.Context, revision models.EntryRevision) (*models.EntryRevision, error) {
	metadata, err := marshalJSON(revision.Metadata)
	if err != nil {
		return nil, fmt.Errorf("prepare entry revision metadata: %w", err)
	}

	query := `update entry_revisions
			  set title = :title,
			      thumbnail_image_url = :thumbnail_image_url,
			      metadata = cast(:metadata as jsonb),
			      state = :state,
			      updated_at = now()
			  where id = :id
			    and state in ('pending', 'rejected')
			  returning id, entry_id, parent_revision_id, revision_number, state, change_summary,
			            published_at, title, thumbnail_image_url, metadata, field_sources, compound_sources, glycan_descriptors, created_by,
			            created_at, updated_at`

	updated, err := r.getRevision(ctx, query, map[string]any{
		"id":                  revision.ID,
		"title":               revision.Title,
		"thumbnail_image_url": revision.ThumbnailImageURL,
		"metadata":            metadata,
		"state":               string(revision.State),
	})
	if errors.Is(err, ErrEntryRevisionNotFound) {
		return nil, ErrEntryRevisionConflict
	}
	if err != nil {
		return nil, fmt.Errorf("save entry draft: %w", err)
	}
	return updated, nil
}

func (r *EntriesRepository) getRevision(
	ctx context.Context,
	query string,
	args map[string]any,
) (*models.EntryRevision, error) {
	boundQuery, queryArgs, err := sqlx.Named(query, args)
	if err != nil {
		return nil, fmt.Errorf("bind entry revision query: %w", err)
	}
	boundQuery = sqlx.Rebind(sqlx.DOLLAR, boundQuery)

	var row entryRevisionRow
	if err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &row, boundQuery, queryArgs...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrEntryRevisionNotFound
		}
		return nil, fmt.Errorf("get entry revision: %w", err)
	}
	revision, err := entryRevisionFromRow(&row)
	if err != nil {
		return nil, fmt.Errorf("decode entry revision: %w", err)
	}
	return revision, nil
}

func (r *EntriesRepository) getRevisionWithArgs(
	ctx context.Context,
	query string,
	args ...any,
) (*models.EntryRevision, error) {
	var row entryRevisionRow
	if err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &row, query, args...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrEntryRevisionNotFound
		}
		return nil, fmt.Errorf("get entry revision: %w", err)
	}
	revision, err := entryRevisionFromRow(&row)
	if err != nil {
		return nil, fmt.Errorf("decode entry revision: %w", err)
	}
	return revision, nil
}

func entryRevisionListQuery(filters EntryRevisionFilters) (string, map[string]any, error) {
	if filters.Limit != nil && *filters.Limit < 0 {
		return "", nil, errors.New("limit must be non-negative")
	}
	if filters.Offset != nil && *filters.Offset < 0 {
		return "", nil, errors.New("offset must be non-negative")
	}
	if filters.After != nil && filters.Offset != nil {
		return "", nil, errors.New("after and offset cannot be combined")
	}

	args := map[string]any{}
	conditions := make([]string, 0)

	queryText := strings.TrimSpace(filters.Query)
	proteinSequence := strings.ToUpper(strings.Join(strings.Fields(filters.ProteinSequence), ""))
	if queryText != "" && proteinSequence != "" {
		return "", nil, errors.New("query and protein sequence cannot be combined")
	}

	if filters.ID != nil {
		conditions = append(conditions, "id = :id")
		args["id"] = *filters.ID
	}
	if filters.EntryID != nil {
		conditions = append(conditions, "entry_id = :entry_id")
		args["entry_id"] = *filters.EntryID
	}
	if len(filters.EntryIDs) > 0 {
		conditions = append(conditions, "entry_id = any(cast(:entry_ids as text[]))")
		args["entry_ids"] = pq.StringArray(filters.EntryIDs)
	}
	if filters.State != nil {
		conditions = append(conditions, "state = :state")
		args["state"] = string(*filters.State)
	}
	if filters.EntryState != nil {
		conditions = append(conditions, `exists (
			select 1
			from entries e
			where e.id = entry_revisions.entry_id
			  and e.state = :entry_state
		)`)
		args["entry_state"] = string(*filters.EntryState)
	}
	if len(filters.States) > 0 {
		states := make([]string, 0, len(filters.States))
		for _, state := range filters.States {
			states = append(states, string(state))
		}
		conditions = append(conditions, "state = any(:states::text[])")
		args["states"] = pq.StringArray(states)
	}
	if filters.CreatedBy != nil {
		conditions = append(conditions, "created_by = :created_by")
		args["created_by"] = *filters.CreatedBy
	}
	pdbIDs := normalizedPDBIDs(filters.PDBIDs)
	if len(pdbIDs) > 0 {
		conditions = append(conditions, "upper(metadata #>> '{external_refs,pdb}') = any(:pdb_ids)")
		args["pdb_ids"] = pq.Array(pdbIDs)
	}
	entryOrModelPDBIDs := normalizedPDBIDs(filters.EntryOrModelPDBIDs)
	if len(entryOrModelPDBIDs) > 0 {
		conditions = append(conditions, `entry_revisions.entry_id in (
			select entry.entry_id
			from entry_revisions entry
			where entry.state = 'active'
			  and upper(entry.metadata #>> '{external_refs,pdb}') = any(:entry_or_model_pdb_ids)
			union
			select model.entry_id
			from model_revisions model_revision
			join models model on model.id = model_revision.model_id
			where model_revision.state = 'active'
			  and model.state = 'active'
			  and model_revision.metadata #>> '{external_refs,pdb}' is not null
			  and upper(model_revision.metadata #>> '{external_refs,pdb}') = any(:entry_or_model_pdb_ids)
		)`)
		args["entry_or_model_pdb_ids"] = pq.Array(entryOrModelPDBIDs)
	}
	if queryText != "" {
		conditions = append(conditions, `exists (
			select 1
			from entry_search_index idx
			where idx.entry_id = entry_revisions.entry_id
			  and idx.search_tsv @@ plainto_tsquery('simple', :search_query)
		)`)
		args["search_query"] = queryText
	}
	if proteinSequence != "" {
		conditions = append(conditions, `exists (
			select 1
			from protein_sequences protein_sequence
			where protein_sequence.entry_revision_id = entry_revisions.id
			  and protein_sequence.sequence like '%' || :protein_sequence || '%'
		)`)
		args["protein_sequence"] = proteinSequence
	}
	if filters.ExcludeRemovedEntries != nil {
		conditions = append(conditions, removedEntryExclusionCondition(
			"entry_revisions.entry_id", *filters.ExcludeRemovedEntries, "removed_entry_", args))
	}
	if filters.After != nil {
		conditions = append(conditions, "(created_at, id) < (:after_created_at, :after_id)")
		args["after_created_at"] = filters.After.CreatedAt
		args["after_id"] = filters.After.ID
	}

	query := `select id, entry_id, parent_revision_id, revision_number, state,
			         entry_state,
			         change_summary,
			         published_at, title, thumbnail_image_url, metadata, field_sources, compound_sources, glycan_descriptors, created_by,
			         created_at, updated_at
			  from entry_revisions`
	if len(conditions) > 0 {
		query += "\nwhere " + strings.Join(conditions, "\n  and ")
	}
	query += "\norder by created_at desc, id desc"

	if filters.Limit != nil {
		query += "\nlimit :limit"
		args["limit"] = *filters.Limit
	}
	if filters.Offset != nil {
		query += "\noffset :offset"
		args["offset"] = *filters.Offset
	}

	return query, args, nil
}

func normalizedPDBIDs(values []string) []string {
	result := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		normalized := strings.ToUpper(strings.TrimSpace(value))
		if normalized == "" {
			continue
		}
		if _, ok := seen[normalized]; ok {
			continue
		}
		seen[normalized] = struct{}{}
		result = append(result, normalized)
	}
	return result
}

func entryRevisionFromRow(row *entryRevisionRow) (*models.EntryRevision, error) {
	var metadata models.EntryMetadata
	if err := unmarshalJSON(row.Metadata, &metadata); err != nil {
		return nil, fmt.Errorf("decode metadata: %w", err)
	}
	fieldSources, err := fieldSourcesFromSQL(row.FieldSources)
	if err != nil {
		return nil, fmt.Errorf("decode field sources: %w", err)
	}
	compoundSources, err := optionalJSONFromSQL[models.CompoundSources](row.CompoundSources)
	if err != nil {
		return nil, fmt.Errorf("decode compound sources: %w", err)
	}
	glycanDescriptors, err := optionalJSONFromSQL[[]models.Glycan](row.GlycanDescriptors)
	if err != nil {
		return nil, fmt.Errorf("decode glycan descriptors: %w", err)
	}

	return &models.EntryRevision{
		ID:                row.ID,
		EntryID:           row.EntryID,
		ParentRevisionID:  uuidPtrFromSQL(row.ParentRevisionID),
		RevisionNumber:    intPtrFromSQL(row.RevisionNumber),
		State:             models.RevisionState(row.State),
		EntryState:        models.EntryState(row.EntryState),
		ChangeSummary:     stringPtrFromSQL(row.ChangeSummary),
		PublishedAt:       timePtrFromSQL(row.PublishedAt),
		Title:             stringPtrFromSQL(row.Title),
		ThumbnailImageURL: stringPtrFromSQL(row.ThumbnailImageURL),
		Metadata:          metadata,
		FieldSources:      fieldSources,
		CompoundSources:   compoundSources,
		GlycanDescriptors: glycanDescriptors,
		CreatedBy:         row.CreatedBy,
		CreatedAt:         row.CreatedAt,
		UpdatedAt:         row.UpdatedAt,
	}, nil
}

type entryRevisionRow struct {
	ID                uuid.UUID      `db:"id"`
	EntryID           string         `db:"entry_id"`
	ParentRevisionID  uuid.NullUUID  `db:"parent_revision_id"`
	RevisionNumber    sql.NullInt64  `db:"revision_number"`
	State             string         `db:"state"`
	EntryState        string         `db:"entry_state"`
	ChangeSummary     sql.NullString `db:"change_summary"`
	PublishedAt       sql.NullTime   `db:"published_at"`
	Title             sql.NullString `db:"title"`
	ThumbnailImageURL sql.NullString `db:"thumbnail_image_url"`
	Metadata          []byte         `db:"metadata"`
	FieldSources      []byte         `db:"field_sources"`
	CompoundSources   []byte         `db:"compound_sources"`
	GlycanDescriptors []byte         `db:"glycan_descriptors"`
	CreatedBy         uuid.UUID      `db:"created_by"`
	CreatedAt         time.Time      `db:"created_at"`
	UpdatedAt         time.Time      `db:"updated_at"`
}

// ListWithoutArchiveAnnotations returns, in id order after the given id, at most limit active
// revisions of active entries with a PDB ID whose metadata has no archive_annotations yet.
func (r *EntriesRepository) ListWithoutArchiveAnnotations(
	ctx context.Context,
	after uuid.UUID,
	limit int,
) ([]models.ArchiveAnnotationCandidate, error) {
	if limit <= 0 {
		return nil, errors.New("candidate limit must be positive")
	}
	var rows []struct {
		EntryRevisionID uuid.UUID `db:"id"`
		EntryID         string    `db:"entry_id"`
		PDBID           string    `db:"pdb_id"`
	}
	err := r.queriers.Querier(ctx, r.db).SelectContext(ctx, &rows,
		`select revision.id, revision.entry_id,
		        upper(btrim(revision.metadata -> 'external_refs' ->> 'pdb')) as pdb_id
		 from entry_revisions revision
		 join entries on entries.id = revision.entry_id
		 where revision.state = 'active'
		   and revision.entry_state = 'active'
		   and entries.state = 'active'
		   and coalesce(btrim(revision.metadata -> 'external_refs' ->> 'pdb'), '') <> ''
		   and revision.metadata -> 'archive_annotations' is null
		   and revision.id > $1
		 order by revision.id
		 limit $2`,
		after, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list entry revisions without archive annotations: %w", err)
	}
	candidates := make([]models.ArchiveAnnotationCandidate, 0, len(rows))
	for _, row := range rows {
		candidates = append(candidates, models.ArchiveAnnotationCandidate{
			EntryRevisionID: row.EntryRevisionID,
			EntryID:         row.EntryID,
			PDBID:           row.PDBID,
		})
	}
	return candidates, nil
}

// SetArchiveAnnotations sets the archive annotations of an active entry revision in place, for
// the archive annotations job. The other metadata keys and updated_at stay as they are.
func (r *EntriesRepository) SetArchiveAnnotations(
	ctx context.Context,
	revisionID uuid.UUID,
	annotations models.EntryArchiveAnnotations,
) error {
	encoded, err := json.Marshal(annotations)
	if err != nil {
		return fmt.Errorf("prepare archive annotations: %w", err)
	}
	result, err := r.queriers.Querier(ctx, r.db).ExecContext(ctx,
		`update entry_revisions
		 set metadata = jsonb_set(metadata, '{archive_annotations}', cast($2 as jsonb))
		 where id = $1 and state = 'active'`,
		revisionID, string(encoded),
	)
	if err != nil {
		return fmt.Errorf("set archive annotations of entry revision %s: %w", revisionID, err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count updated entry revisions: %w", err)
	}
	if updated != 1 {
		return ErrEntryRevisionNotFound
	}
	return nil
}

// UpdateComposition sets the composition of an active entry revision in place, for the archive
// re-derivation job. It changes only those values: the
// other metadata keys and updated_at stay as they are.
func (r *EntriesRepository) UpdateComposition(
	ctx context.Context,
	revisionID uuid.UUID,
	composition models.EntryComposition,
) error {
	ligands, err := json.Marshal(composition.Ligands)
	if err != nil {
		return fmt.Errorf("prepare ligands: %w", err)
	}
	cofactors, err := json.Marshal(composition.Cofactors)
	if err != nil {
		return fmt.Errorf("prepare cofactors: %w", err)
	}
	compoundSources, err := optionalJSONToSQL(composition.CompoundSources)
	if err != nil {
		return fmt.Errorf("prepare compound sources: %w", err)
	}
	glycanDescriptors, err := optionalJSONToSQL(composition.GlycanDescriptors)
	if err != nil {
		return fmt.Errorf("prepare glycan descriptors: %w", err)
	}
	// A nil list is unset, so its key is removed rather than set to JSON null.
	result, err := r.queriers.Querier(ctx, r.db).ExecContext(ctx,
		`update entry_revisions
		 set metadata = (metadata - 'ligands' - 'cofactors')
		       || jsonb_strip_nulls(jsonb_build_object('ligands', cast($2 as jsonb), 'cofactors', cast($3 as jsonb))),
		     compound_sources = cast($4 as jsonb),
		     glycan_descriptors = cast($5 as jsonb)
		 where id = $1 and state = 'active'`,
		revisionID, string(ligands), string(cofactors), compoundSources, glycanDescriptors,
	)
	if err != nil {
		return fmt.Errorf("update composition of entry revision %s: %w", revisionID, err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count updated entry revisions: %w", err)
	}
	if updated != 1 {
		return ErrEntryRevisionNotFound
	}
	return nil
}
