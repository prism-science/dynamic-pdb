package db

import (
	"context"
	"database/sql"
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
	ErrModelRevisionNotFound = errors.New("db: model revision not found")
	ErrModelRevisionConflict = errors.New("db: model revision not in the expected state")
)

type ModelsRepository struct {
	db       *sqlx.DB
	queriers *QuerierProvider
}

type ModelRevisionFilters struct {
	ID      *uuid.UUID
	EntryID *string
	// EntryIDs matches revisions of models in any of these entries. An empty slice is no filter.
	EntryIDs []string
	ModelID  *string
	// PrimaryArtifactID matches revisions whose model file is this artifact.
	PrimaryArtifactID *uuid.UUID
	State             *models.RevisionState
	States            []models.RevisionState
	ModelState        *models.ModelState
	EntryState        *models.EntryState
	CreatedBy         *uuid.UUID
	IdempotencyKey    *string
	// PDBIDs matches revisions naming one of these PDB IDs. An empty slice is no filter.
	PDBIDs []string
	Limit  *int
	Offset *int
	// After continues the list (ordered by created_at asc, id asc) past this position.
	// It cannot be combined with Offset.
	After *ListPosition
	// ExcludeResidueData leaves metadata.residue_data out of the returned rows.
	// List responses set it because per-residue data is large and only model details return it.
	ExcludeResidueData bool
	// Search narrows the list to the models matching the model search's filters.
	Search *ModelSearch
	// SearchMatchesFew says a count showed that Search matches few models. The list then collects
	// every match before putting them in order, instead of walking all models in list order until
	// it has a page, which reads every model when matches are rare.
	SearchMatchesFew bool
}

func NewModelsRepository(database *sqlx.DB, queriers *QuerierProvider) *ModelsRepository {
	return &ModelsRepository{
		db:       database,
		queriers: queriers,
	}
}

func (r *ModelsRepository) NextID(ctx context.Context, entryID string) (string, error) {
	querier := r.queriers.Querier(ctx, r.db)
	var lockedEntryID string
	if err := querier.GetContext(ctx, &lockedEntryID, `select id from entries where id = $1 for update`, entryID); err != nil {
		return "", fmt.Errorf("lock entry for model ID generation: %w", err)
	}

	var modelNumber int
	if err := querier.GetContext(ctx, &modelNumber, `select count(*) + 1 from models where entry_id = $1`, entryID); err != nil {
		return "", fmt.Errorf("get next model number: %w", err)
	}

	modelID, err := models.NewModelID(lockedEntryID, modelNumber)
	if err != nil {
		return "", fmt.Errorf("generate model ID: %w", err)
	}
	return modelID, nil
}

func (r *ModelsRepository) Create(
	ctx context.Context,
	entryID string,
	revision models.ModelRevision,
) (*models.ModelRevision, error) {
	metadata, err := marshalJSON(revision.Metadata)
	if err != nil {
		return nil, fmt.Errorf("prepare model revision metadata: %w", err)
	}
	fieldSources, err := fieldSourcesToSQL(revision.FieldSources)
	if err != nil {
		return nil, fmt.Errorf("prepare model revision field sources: %w", err)
	}
	modelState := revision.ModelState
	if modelState == "" {
		modelState = models.ModelStateActive
	}

	query := `with ensured_model as (
			    insert into models(id, entry_id, state, created_by, created_at)
			    values (:model_id, :entry_id, 'new', :created_by, :created_at)
			    on conflict (id) do nothing
			    returning id
			  )
			  insert into model_revisions(
			    id,
			    model_id,
			    parent_revision_id,
			    primary_artifact_id,
			    revision_number,
			    state,
			    model_state,
			    change_summary,
			    published_at,
			    title,
			    thumbnail_image_url,
			    metadata,
			    field_sources,
			    idempotency_key,
			    created_by,
			    created_at,
			    updated_at
			  )
			  values (
			    :id,
			    :model_id,
			    :parent_revision_id,
			    :primary_artifact_id,
			    :revision_number,
			    :state,
			    :model_state,
			    :change_summary,
			    :published_at,
			    :title,
			    :thumbnail_image_url,
			    cast(:metadata as jsonb),
			    cast(:field_sources as jsonb),
			    :idempotency_key,
			    :created_by,
			    :created_at,
			    :updated_at
			  )
			  returning id, model_id, parent_revision_id, primary_artifact_id, revision_number,
			            state, model_state, change_summary, published_at, title,
			            thumbnail_image_url, metadata, field_sources, idempotency_key, created_by, created_at, updated_at`

	var row modelRevisionRow
	args := map[string]any{
		"id":                  revision.ID,
		"entry_id":            entryID,
		"model_id":            revision.ModelID,
		"parent_revision_id":  revision.ParentRevisionID,
		"primary_artifact_id": revision.PrimaryArtifactID,
		"revision_number":     revision.RevisionNumber,
		"state":               string(revision.State),
		"model_state":         string(modelState),
		"change_summary":      revision.ChangeSummary,
		"published_at":        revision.PublishedAt,
		"title":               revision.Title,
		"thumbnail_image_url": revision.ThumbnailImageURL,
		"metadata":            metadata,
		"field_sources":       fieldSources,
		"idempotency_key":     revision.IdempotencyKey,
		"created_by":          revision.CreatedBy,
		"created_at":          revision.CreatedAt,
		"updated_at":          revision.UpdatedAt,
	}
	boundQuery, queryArgs, err := sqlx.Named(query, args)
	if err != nil {
		return nil, fmt.Errorf("bind model revision insert query: %w", err)
	}
	boundQuery = sqlx.Rebind(sqlx.DOLLAR, boundQuery)

	if err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &row, boundQuery, queryArgs...); err != nil {
		return nil, fmt.Errorf("insert model revision: %w", err)
	}
	row.EntryID = entryID

	created, err := modelRevisionFromRow(&row)
	if err != nil {
		return nil, fmt.Errorf("decode inserted model revision: %w", err)
	}
	return created, nil
}

func (r *ModelsRepository) Get(ctx context.Context, filters ModelRevisionFilters) (*models.ModelRevision, error) {
	revisions, err := r.List(ctx, filters)
	if err != nil {
		return nil, fmt.Errorf("list model revisions for get: %w", err)
	}
	if len(revisions) == 0 {
		return nil, ErrModelRevisionNotFound
	}
	if len(revisions) > 1 {
		return nil, fmt.Errorf("model revision get returned %d rows", len(revisions))
	}
	return &revisions[0], nil
}

func (r *ModelsRepository) List(
	ctx context.Context,
	filters ModelRevisionFilters,
) ([]models.ModelRevision, error) {
	query, args, err := modelRevisionListQuery(filters)
	if err != nil {
		return nil, fmt.Errorf("build model revision list query: %w", err)
	}

	rows := make([]modelRevisionRow, 0)
	boundQuery, queryArgs, err := sqlx.Named(query, args)
	if err != nil {
		return nil, fmt.Errorf("bind model revision list query: %w", err)
	}
	boundQuery = sqlx.Rebind(sqlx.DOLLAR, boundQuery)

	if err := r.queriers.Querier(ctx, r.db).SelectContext(ctx, &rows, boundQuery, queryArgs...); err != nil {
		return nil, fmt.Errorf("list model revisions: %w", err)
	}

	revisions := make([]models.ModelRevision, 0, len(rows))
	for _, row := range rows {
		revision, err := modelRevisionFromRow(&row)
		if err != nil {
			return nil, fmt.Errorf("decode model revision: %w", err)
		}
		revisions = append(revisions, *revision)
	}
	return revisions, nil
}

func (r *ModelsRepository) SetRevisionState(
	ctx context.Context,
	revisionID uuid.UUID,
	from []models.RevisionState,
	to models.RevisionState,
) (*models.ModelRevision, error) {
	fromStates := make([]string, 0, len(from))
	for _, state := range from {
		fromStates = append(fromStates, string(state))
	}
	result, err := r.queriers.Querier(ctx, r.db).ExecContext(
		ctx,
		`update model_revisions
		 set state = $3, updated_at = now()
		 where id = $1
		   and state = any($2::text[])`,
		revisionID,
		pq.Array(fromStates),
		string(to),
	)
	if err != nil {
		return nil, fmt.Errorf("set model revision state: %w", err)
	}
	updatedRows, err := result.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("count updated model revisions: %w", err)
	}
	if updatedRows == 0 {
		return nil, ErrModelRevisionConflict
	}
	updated, err := r.Get(ctx, ModelRevisionFilters{ID: &revisionID})
	if err != nil {
		return nil, fmt.Errorf("get updated model revision: %w", err)
	}
	return updated, nil
}

func (r *ModelsRepository) ActivateRevision(
	ctx context.Context,
	revisionID uuid.UUID,
) (*models.ModelRevision, error) {
	querier := r.queriers.Querier(ctx, r.db)
	if _, err := querier.ExecContext(
		ctx,
		`update model_revisions
		 set state = 'archived', updated_at = now()
		 where model_id = (select target.model_id from model_revisions target where target.id = $1)
		   and state = 'active'`,
		revisionID,
	); err != nil {
		return nil, fmt.Errorf("archive active model revisions: %w", err)
	}

	result, err := querier.ExecContext(
		ctx,
		`update model_revisions
		 set state = 'active',
		     published_at = now(),
		     revision_number = coalesce(
		         (select max(previous.revision_number)
		          from model_revisions previous
		          where previous.model_id = model_revisions.model_id), 0) + 1,
		     updated_at = now()
		 where id = $1
		   and state = 'in_review'`,
		revisionID,
	)
	if err != nil {
		return nil, fmt.Errorf("activate model revision: %w", err)
	}
	updatedRows, err := result.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("count activated model revisions: %w", err)
	}
	if updatedRows == 0 {
		return nil, ErrModelRevisionConflict
	}
	updated, err := r.Get(ctx, ModelRevisionFilters{ID: &revisionID})
	if err != nil {
		return nil, fmt.Errorf("get activated model revision: %w", err)
	}

	if _, err := querier.ExecContext(
		ctx,
		`update models set state = $2 where id = $1`,
		updated.ModelID,
		string(updated.ModelState),
	); err != nil {
		return nil, fmt.Errorf("apply active model states: %w", err)
	}
	return updated, nil
}

func (r *ModelsRepository) RejectRevision(
	ctx context.Context,
	revisionID uuid.UUID,
) (*models.ModelRevision, error) {
	result, err := r.queriers.Querier(ctx, r.db).ExecContext(
		ctx,
		`update model_revisions
		 set state = 'rejected',
		     updated_at = now()
		 where id = $1
		   and state = 'in_review'`,
		revisionID,
	)
	if err != nil {
		return nil, fmt.Errorf("reject model revision: %w", err)
	}
	updatedRows, err := result.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("count rejected model revisions: %w", err)
	}
	if updatedRows == 0 {
		return nil, ErrModelRevisionConflict
	}
	updated, err := r.Get(ctx, ModelRevisionFilters{ID: &revisionID})
	if err != nil {
		return nil, fmt.Errorf("get rejected model revision: %w", err)
	}
	return updated, nil
}

// RejectOpenRevisionsForEntry rejects every revision of the entry's models that is still pending
// or in review, and returns how many it rejected.
func (r *ModelsRepository) RejectOpenRevisionsForEntry(ctx context.Context, entryID string) (int64, error) {
	result, err := r.queriers.Querier(ctx, r.db).ExecContext(
		ctx,
		`update model_revisions
		 set state = 'rejected',
		     updated_at = now()
		 where model_id in (select id from models where entry_id = $1)
		   and state in ('pending', 'in_review')`,
		entryID,
	)
	if err != nil {
		return 0, fmt.Errorf("reject open model revisions: %w", err)
	}
	rejected, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count rejected model revisions: %w", err)
	}
	return rejected, nil
}

const modelRevisionReturningColumns = `model_revisions.id, mo.entry_id as entry_id, model_revisions.model_id,
			model_revisions.parent_revision_id, model_revisions.primary_artifact_id, model_revisions.revision_number,
			model_revisions.state, model_revisions.model_state, model_revisions.change_summary, model_revisions.published_at, model_revisions.title,
			model_revisions.thumbnail_image_url, model_revisions.metadata, model_revisions.field_sources,
			model_revisions.idempotency_key, model_revisions.created_by, model_revisions.created_at, model_revisions.updated_at`

// GetState returns the model's state. A missing model is ErrModelRevisionNotFound, as reading its
// revision would be.
func (r *ModelsRepository) GetState(ctx context.Context, modelID string) (models.ModelState, error) {
	var state string
	err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &state, `select state from models where id = $1`, modelID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("model %s: %w", modelID, ErrModelRevisionNotFound)
	}
	if err != nil {
		return "", fmt.Errorf("get model state: %w", err)
	}
	return models.ModelState(state), nil
}

// GetLive returns the latest non-archived revision of a model.
func (r *ModelsRepository) GetLive(ctx context.Context, modelID string) (*models.ModelRevision, error) {
	revisions, err := r.List(ctx, ModelRevisionFilters{
		ModelID: &modelID,
		States:  liveRevisionStates,
	})
	if err != nil {
		return nil, fmt.Errorf("list live model revisions: %w", err)
	}
	if len(revisions) == 0 {
		return nil, ErrModelRevisionNotFound
	}
	return &revisions[len(revisions)-1], nil
}

// SaveDraft rewrites the editable fields (and optionally the state) of a model's
// draft. Only pending or rejected revisions can be written.
func (r *ModelsRepository) SaveDraft(ctx context.Context, revision models.ModelRevision) (*models.ModelRevision, error) {
	metadata, err := marshalJSON(revision.Metadata)
	if err != nil {
		return nil, fmt.Errorf("prepare model revision metadata: %w", err)
	}

	query := `update model_revisions
			  set title = :title,
			      thumbnail_image_url = :thumbnail_image_url,
			      primary_artifact_id = :primary_artifact_id,
			      metadata = cast(:metadata as jsonb),
			      state = :state,
			      updated_at = now()
			  from models mo
			  where mo.id = model_revisions.model_id
			    and model_revisions.id = :id
			    and model_revisions.state in ('pending', 'rejected')
			  returning ` + modelRevisionReturningColumns

	updated, err := r.getRevision(ctx, query, map[string]any{
		"id":                  revision.ID,
		"title":               revision.Title,
		"thumbnail_image_url": revision.ThumbnailImageURL,
		"primary_artifact_id": revision.PrimaryArtifactID,
		"metadata":            metadata,
		"state":               string(revision.State),
	})
	if errors.Is(err, ErrModelRevisionNotFound) {
		return nil, ErrModelRevisionConflict
	}
	if err != nil {
		return nil, fmt.Errorf("save model draft: %w", err)
	}
	return updated, nil
}

func (r *ModelsRepository) getRevision(
	ctx context.Context,
	query string,
	args map[string]any,
) (*models.ModelRevision, error) {
	boundQuery, queryArgs, err := sqlx.Named(query, args)
	if err != nil {
		return nil, fmt.Errorf("bind model revision query: %w", err)
	}
	boundQuery = sqlx.Rebind(sqlx.DOLLAR, boundQuery)

	var row modelRevisionRow
	if err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &row, boundQuery, queryArgs...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrModelRevisionNotFound
		}
		return nil, fmt.Errorf("get model revision: %w", err)
	}
	revision, err := modelRevisionFromRow(&row)
	if err != nil {
		return nil, fmt.Errorf("decode model revision: %w", err)
	}
	return revision, nil
}

func modelRevisionListQuery(filters ModelRevisionFilters) (string, map[string]any, error) {
	if filters.Limit != nil && *filters.Limit < 0 {
		return "", nil, errors.New("limit must be non-negative")
	}
	if filters.Offset != nil && *filters.Offset < 0 {
		return "", nil, errors.New("offset must be non-negative")
	}
	if filters.After != nil && filters.Offset != nil {
		return "", nil, errors.New("after and offset cannot be combined")
	}

	// A search with few matches collects them all, then orders them; any other list walks the
	// models in list order until it has a page.
	collectMatches := filters.Search != nil && filters.SearchMatchesFew
	shape := searchWalked
	if collectMatches {
		shape = searchAsSet
	}
	fromWhere, args, err := modelRevisionFromWhere(filters, shape)
	if err != nil {
		return "", nil, err
	}
	if filters.After != nil {
		fromWhere += "\n  and (model_revisions.created_at, model_revisions.id) > (:after_created_at, :after_id)"
		args["after_created_at"] = filters.After.CreatedAt
		args["after_id"] = filters.After.ID
	}
	metadataColumn := "model_revisions.metadata"
	if filters.ExcludeResidueData {
		metadataColumn = "model_revisions.metadata - 'residue_data' as metadata"
	}
	columns := `select model_revisions.id, models.entry_id, model_revisions.model_id, model_revisions.parent_revision_id,
			         model_revisions.primary_artifact_id, model_revisions.revision_number,
			         model_revisions.state, model_revisions.model_state, model_revisions.change_summary, model_revisions.published_at,
			         model_revisions.title, model_revisions.thumbnail_image_url,
			         ` + metadataColumn + `, model_revisions.field_sources, model_revisions.idempotency_key, model_revisions.created_by, model_revisions.created_at,
			         model_revisions.updated_at`
	const order = "\norder by model_revisions.created_at asc, model_revisions.id asc"
	paging := ""
	if filters.Limit != nil {
		paging += "\nlimit :limit"
		args["limit"] = *filters.Limit
	}
	if filters.Offset != nil {
		paging += "\noffset :offset"
		args["offset"] = *filters.Offset
	}

	if collectMatches {
		// The materialized match list keeps the planner from walking every model in list order.
		query := `with search_matches as materialized (
			    select model_revisions.id, model_revisions.created_at
			    ` + fromWhere + `
			  ), search_page as (
			    select search_matches.id
			    from search_matches
			    order by search_matches.created_at asc, search_matches.id asc` + paging + `
			  )
			  ` + columns + `
			  from search_page
			  join model_revisions on model_revisions.id = search_page.id
			  join models on models.id = model_revisions.model_id` + order
		return query, args, nil
	}
	return columns + "\n" + fromWhere + order + paging, args, nil
}

// modelRevisionFromWhere is the from and where clauses of a model revision list: every filter
// except paging, with the search's conditions written for shape. The where clause always exists,
// so callers can append "and" conditions.
func modelRevisionFromWhere(filters ModelRevisionFilters, shape searchShape) (string, map[string]any, error) {
	conditions := []string{"true"}
	args := map[string]any{}

	if filters.ID != nil {
		conditions = append(conditions, "model_revisions.id = :id")
		args["id"] = *filters.ID
	}
	if filters.EntryID != nil {
		conditions = append(conditions, "models.entry_id = :entry_id")
		args["entry_id"] = *filters.EntryID
	}
	if len(filters.EntryIDs) > 0 {
		conditions = append(conditions, "models.entry_id = any(cast(:entry_ids as text[]))")
		args["entry_ids"] = pq.StringArray(filters.EntryIDs)
	}
	if filters.ModelID != nil {
		conditions = append(conditions, "model_revisions.model_id = :model_id")
		args["model_id"] = *filters.ModelID
	}
	if pdbIDs := normalizedPDBIDs(filters.PDBIDs); len(pdbIDs) > 0 {
		conditions = append(conditions, `model_revisions.metadata #>> '{external_refs,pdb}' is not null
			and upper(model_revisions.metadata #>> '{external_refs,pdb}') = any(:pdb_ids)`)
		args["pdb_ids"] = pq.Array(pdbIDs)
	}
	if filters.PrimaryArtifactID != nil {
		conditions = append(conditions, "model_revisions.primary_artifact_id = :primary_artifact_id")
		args["primary_artifact_id"] = *filters.PrimaryArtifactID
	}
	if filters.State != nil {
		conditions = append(conditions, "model_revisions.state = :state")
		args["state"] = string(*filters.State)
	}
	if filters.ModelState != nil {
		conditions = append(conditions, "models.state = :model_state")
		args["model_state"] = string(*filters.ModelState)
	}
	if filters.EntryState != nil {
		conditions = append(conditions, "entries.state = :entry_state")
		args["entry_state"] = string(*filters.EntryState)
	}
	if len(filters.States) > 0 {
		states := make([]string, 0, len(filters.States))
		for _, state := range filters.States {
			states = append(states, string(state))
		}
		conditions = append(conditions, "model_revisions.state = any(:states::text[])")
		args["states"] = pq.StringArray(states)
	}
	if filters.CreatedBy != nil {
		conditions = append(conditions, "model_revisions.created_by = :created_by")
		args["created_by"] = *filters.CreatedBy
	}
	if filters.IdempotencyKey != nil {
		conditions = append(conditions, "model_revisions.idempotency_key = :idempotency_key")
		args["idempotency_key"] = *filters.IdempotencyKey
	}
	if filters.Search != nil {
		searchConditions, err := modelSearchConditions(*filters.Search, shape, args)
		if err != nil {
			return "", nil, fmt.Errorf("build model search conditions: %w", err)
		}
		conditions = append(conditions, searchConditions...)
	}

	fromWhere := `from model_revisions
			  join models on models.id = model_revisions.model_id`
	if filters.EntryState != nil {
		fromWhere += "\njoin entries on entries.id = models.entry_id"
	}
	if filters.Search != nil && filters.Search.readsEntryRevision() {
		// At most one active revision per entry (entry_revisions_active_idx), so the join never
		// repeats a model. Entry filters reject the null row of an entry without one. Only searches
		// that read the row join it: the planner cannot drop the join by itself.
		fromWhere += "\nleft join entry_revisions on entry_revisions.entry_id = models.entry_id and entry_revisions.state = 'active'"
	}
	fromWhere += "\nwhere " + strings.Join(conditions, "\n  and ")
	return fromWhere, args, nil
}

// CountCapped counts the model revisions matching filters, ignoring paging, but stops at limit.
// It returns the count and whether it is exact: a count of limit with exact false means more
// than limit revisions match.
func (r *ModelsRepository) CountCapped(ctx context.Context, filters ModelRevisionFilters, limit int) (int, bool, error) {
	if limit < 0 {
		return 0, false, errors.New("count limit must be non-negative")
	}
	// A count gathers every match, up to limit.
	fromWhere, args, err := modelRevisionFromWhere(filters, searchAsSet)
	if err != nil {
		return 0, false, fmt.Errorf("build model revision count query: %w", err)
	}
	args["count_limit"] = limit + 1
	query := "select count(*) from (select 1 " + fromWhere + "\nlimit :count_limit) as capped"
	boundQuery, queryArgs, err := sqlx.Named(query, args)
	if err != nil {
		return 0, false, fmt.Errorf("bind model revision count query: %w", err)
	}
	boundQuery = sqlx.Rebind(sqlx.DOLLAR, boundQuery)

	var count int
	if err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &count, boundQuery, queryArgs...); err != nil {
		return 0, false, fmt.Errorf("count model revisions: %w", err)
	}
	if count > limit {
		return limit, false, nil
	}
	return count, true, nil
}

func modelRevisionFromRow(row *modelRevisionRow) (*models.ModelRevision, error) {
	var metadata models.ModelMetadata
	if err := unmarshalJSON(row.Metadata, &metadata); err != nil {
		return nil, fmt.Errorf("decode metadata: %w", err)
	}
	fieldSources, err := fieldSourcesFromSQL(row.FieldSources)
	if err != nil {
		return nil, fmt.Errorf("decode field sources: %w", err)
	}

	return &models.ModelRevision{
		ID:                row.ID,
		EntryID:           row.EntryID,
		ModelID:           row.ModelID,
		ParentRevisionID:  uuidPtrFromSQL(row.ParentRevisionID),
		PrimaryArtifactID: uuidPtrFromSQL(row.PrimaryArtifactID),
		RevisionNumber:    intPtrFromSQL(row.RevisionNumber),
		State:             models.RevisionState(row.State),
		ModelState:        models.ModelState(row.ModelState),
		ChangeSummary:     stringPtrFromSQL(row.ChangeSummary),
		PublishedAt:       timePtrFromSQL(row.PublishedAt),
		Title:             stringPtrFromSQL(row.Title),
		ThumbnailImageURL: stringPtrFromSQL(row.ThumbnailImageURL),
		Metadata:          metadata,
		FieldSources:      fieldSources,
		IdempotencyKey:    stringPtrFromSQL(row.IdempotencyKey),
		CreatedBy:         row.CreatedBy,
		CreatedAt:         row.CreatedAt,
		UpdatedAt:         row.UpdatedAt,
	}, nil
}

type modelRevisionRow struct {
	ID                uuid.UUID      `db:"id"`
	EntryID           string         `db:"entry_id"`
	ModelID           string         `db:"model_id"`
	ParentRevisionID  uuid.NullUUID  `db:"parent_revision_id"`
	PrimaryArtifactID uuid.NullUUID  `db:"primary_artifact_id"`
	RevisionNumber    sql.NullInt64  `db:"revision_number"`
	State             string         `db:"state"`
	ModelState        string         `db:"model_state"`
	ChangeSummary     sql.NullString `db:"change_summary"`
	PublishedAt       sql.NullTime   `db:"published_at"`
	Title             sql.NullString `db:"title"`
	ThumbnailImageURL sql.NullString `db:"thumbnail_image_url"`
	Metadata          []byte         `db:"metadata"`
	FieldSources      []byte         `db:"field_sources"`
	IdempotencyKey    sql.NullString `db:"idempotency_key"`
	CreatedBy         uuid.UUID      `db:"created_by"`
	CreatedAt         time.Time      `db:"created_at"`
	UpdatedAt         time.Time      `db:"updated_at"`
}
