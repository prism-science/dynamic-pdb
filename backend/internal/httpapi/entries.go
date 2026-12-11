package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"dynamic-pdb/backend/internal/archivemodels"
	"dynamic-pdb/backend/internal/db"
	domainmodels "dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/validation"
	"dynamic-pdb/lib/rcsb"
)

var (
	errInvalidRequest = errors.New("invalid request")
	errConflict       = errors.New("conflict")
	// errIDInUse marks a request that sends the ID of a stored artifact, run or metric
	// in a way the write cannot keep.
	errIDInUse = errors.New("id in use")
	// errPDBReferenceTaken marks a create or entry revision whose PDB ID another active
	// entry has. It is an errConflict that names the request field.
	errPDBReferenceTaken = fmt.Errorf("active PDB reference already exists: %w", errConflict)
)

// pdbReferencePointer is where a create or entry revision request names its PDB ID.
const pdbReferencePointer validation.Pointer = "/entry/external_refs/pdb"

// storedIDPrimaryKeys are the primary keys a request hits when it sends the ID of a stored
// artifact, run or metric that the write does not keep.
var storedIDPrimaryKeys = []string{"artifacts_pkey", "runs_pkey", "metrics_pkey"}

const (
	defaultListLimit              = 50
	maxListLimit                  = 100
	maxListFilterValues           = 100
	maxEntrySearchQueryLength     = 256
	maxEntryPDBIDLength           = 64
	minProteinSequenceQueryLength = 8
	proteinSequenceAlphabet       = "ACDEFGHIKLMNPQRSTVWYX"
	entryDataSyncMinimumInterval  = 7 * 24 * time.Hour
	entryDataSyncScheduleJitter   = 7 * 24 * time.Hour
)

func (s *Server) ListEntries(w http.ResponseWriter, r *http.Request, params ListEntriesParams) {
	filters, page, err := entryFiltersFromParams(params)
	if err != nil {
		writeListParamsError(w, err, "invalid entry filters")
		return
	}
	activeState := domainmodels.RevisionStateActive
	activeEntryState := domainmodels.EntryStateActive
	filters.State = &activeState
	filters.EntryState = &activeEntryState

	revisions, proteinSequenceSearch, err := s.listEntryRevisionsForSearch(r.Context(), filters, page)
	if errors.Is(err, errInvalidListCursor) {
		writeListParamsError(w, err, "invalid entry filters")
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "list entries failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list entries")
		return
	}
	revisions, hasNextPage := trimToPage(revisions, page)

	items, err := s.entryListItems(r.Context(), revisions, filters, params)
	if err != nil {
		slog.ErrorContext(r.Context(), "build entry list response failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to build entry list response")
		return
	}
	document := EntryCollectionDocument{Data: items}
	if hasNextPage && len(revisions) > 0 {
		last := revisions[len(revisions)-1]
		document.Links, document.Meta, err = s.nextPageLinks(r, listCursor{
			Kind:                  listCursorKindEntries,
			CreatedAt:             last.CreatedAt,
			ID:                    last.ID,
			ProteinSequenceSearch: proteinSequenceSearch,
		})
		if err != nil {
			slog.ErrorContext(r.Context(), "build entry list links failed", "err", err)
			writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to build entry list response")
			return
		}
	}
	writeJSON(w, http.StatusOK, document)
}

// listEntryRevisionsForSearch lists entry revisions for filters. A text query that matches
// nothing and looks like a protein sequence is retried as a sequence match. It reports
// whether the rows come from that sequence match, so the next page's cursor continues it.
func (s *Server) listEntryRevisionsForSearch(
	ctx context.Context,
	filters db.EntryRevisionFilters,
	page listPage,
) ([]domainmodels.EntryRevision, bool, error) {
	if page.Cursor != nil && page.Cursor.ProteinSequenceSearch {
		proteinSequence, ok := proteinSequenceFromSearchQuery(filters.Query)
		if !ok {
			return nil, false, fmt.Errorf("%w: protein sequence cursor needs a protein sequence query", errInvalidListCursor)
		}
		revisions, err := s.listEntryRevisionsByProteinSequence(ctx, filters, proteinSequence)
		return revisions, true, err
	}

	revisions, err := s.database.Entries.List(ctx, filters)
	if err != nil {
		return nil, false, fmt.Errorf("list entry revisions: %w", err)
	}
	// Under a cursor, an empty page is the end of the text matches, not a reason to switch
	// to sequence matches. Deprecated offset requests keep their old fallback at any depth.
	if len(revisions) > 0 || page.Cursor != nil {
		return revisions, false, nil
	}
	proteinSequence, ok := proteinSequenceFromSearchQuery(filters.Query)
	if !ok {
		return revisions, false, nil
	}
	revisions, err = s.listEntryRevisionsByProteinSequence(ctx, filters, proteinSequence)
	return revisions, true, err
}

func (s *Server) listEntryRevisionsByProteinSequence(
	ctx context.Context,
	filters db.EntryRevisionFilters,
	proteinSequence string,
) ([]domainmodels.EntryRevision, error) {
	filters.Query = ""
	filters.ProteinSequence = proteinSequence
	revisions, err := s.database.Entries.List(ctx, filters)
	if err != nil {
		return nil, fmt.Errorf("list entry revisions by protein sequence: %w", err)
	}
	return revisions, nil
}

func (s *Server) CreateEntry(w http.ResponseWriter, r *http.Request) {
	var req CreateEntryRequest
	_, rawBody, err := decodeRequestBody(r, &req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request body")
		return
	}
	user, ok := UserFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authenticated user is required")
		return
	}
	relatedErr := s.checkRelatedDatasets(validation.Root.Field("entry").Field("related_datasets"), req.Entry.RelatedDatasets)
	if s.writeMutationError(r.Context(), w, relatedErr, "create entry") {
		return
	}
	// Read before validation and outside the write transaction: the entry may keep the
	// archive's method, and the create records which values came from the archive. The
	// lookup may call RCSB, although the form's own lookup a moment earlier has usually
	// filled the cache.
	archive := s.lookUpNewEntryArchive(r.Context(), req.Entry, time.Now().UTC())
	schemaErr := s.checkSchema(r,
		requestKeyErrors(rawBody, CreateEntryRequest{}), createEntryRequestErrors(req, archive.method()))
	if s.writeMutationError(r.Context(), w, schemaErr, "create entry") {
		return
	}

	result, err := s.createInitialEntryRevision(r.Context(), req, archive, user.ID, requestSubject(r))
	if s.writeMutationError(r.Context(), w, err, "create entry") {
		return
	}
	writeJSON(w, http.StatusCreated, CreateEntryRevisionDocument{
		Data: CreateEntryRevisionData{
			Type:       jsonAPITypeEntryRevisionResults,
			Id:         result.RevisionId,
			Attributes: result,
		},
	})
}

func (s *Server) createInitialEntryRevision(
	ctx context.Context,
	req CreateEntryRequest,
	archive newEntryArchive,
	createdBy uuid.UUID,
	subject string,
) (CreateEntryRevisionAttributes, error) {
	if err := validateArtifactRequests(req.Entry.Artifacts, artifactAttachmentScopeEntry); err != nil {
		return CreateEntryRevisionAttributes{}, fmt.Errorf("validate initial entry artifacts: %w", err)
	}
	title := strings.TrimSpace(req.Entry.Title)
	if title == "" {
		return CreateEntryRevisionAttributes{}, invalidRequest("entry title is required")
	}
	entryID, err := domainmodels.NewEntryID()
	if err != nil {
		return CreateEntryRevisionAttributes{}, fmt.Errorf("generate entry id: %w", err)
	}
	metadata, err := entryMetadataFromAPIFields(req.Entry)
	if err != nil {
		return CreateEntryRevisionAttributes{}, fmt.Errorf("decode initial entry metadata: %w", err)
	}
	if metadata.Method != nil && strings.TrimSpace(string(*metadata.Method)) == "" {
		metadata.Method = nil
	}
	metadata.DepositorPolymerEntities = depositorPolymerEntitiesFromRequest(req.Entry.PolymerEntities)
	now := time.Now().UTC()
	attributes := CreateEntryRevisionAttributes{
		EntryId:      entryID,
		State:        CreateEntryRevisionAttributesStateInReview,
		ModelResults: make([]ModelOperationResult, 0),
	}

	err = s.database.Do(ctx, func(ctx context.Context) error {
		revisions, err := s.database.Entries.List(ctx, db.EntryRevisionFilters{EntryID: &entryID})
		if err != nil {
			return fmt.Errorf("check entry id: %w", err)
		}
		if len(revisions) > 0 {
			return fmt.Errorf("entry id already exists: %w", errConflict)
		}
		if err := s.ensurePDBReferenceAvailable(ctx, metadata, nil); err != nil {
			return fmt.Errorf("validate initial entry PDB reference: %w", err)
		}

		initialRevision := domainmodels.EntryRevision{
			ID:                uuid.New(),
			EntryID:           entryID,
			State:             domainmodels.RevisionStateInReview,
			EntryState:        domainmodels.EntryStateActive,
			Title:             &title,
			ThumbnailImageURL: trimmedStringPtr(req.Entry.ThumbnailImageUrl),
			Metadata:          metadata,
			CreatedBy:         createdBy,
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		initialRevision.FieldSources = domainmodels.EntryRevisionFieldSources(nil, initialRevision)
		if archive.found {
			initialRevision.FieldSources = domainmodels.ArchiveEntryFieldSources(
				initialRevision.FieldSources, initialRevision, archive.values, archive.source)
		}
		// createEntryRequestErrors reported the value_sources that cannot be recorded; those
		// values keep their source.
		initialRevision.FieldSources, _ = newEntryRevisionSources(
			validation.Root.Field("entry"), req.Entry, initialRevision.FieldSources)
		revision, err := s.database.Entries.Create(ctx, initialRevision)
		if err != nil {
			return fmt.Errorf("create entry revision: %w", err)
		}
		attributes.RevisionId = revision.ID
		if strings.TrimSpace(metadata.ExternalRefs[domainmodels.EntrySourcePDB]) != "" {
			if err := s.database.DataSyncJobs.Schedule(ctx, domainmodels.DataSyncJob{
				EntryID:     entryID,
				ScheduledAt: nextEntryDataSyncScheduledAt(now),
			}); err != nil {
				return fmt.Errorf("schedule entry data sync: %w", err)
			}
		}

		if req.Entry.Artifacts != nil {
			for _, artifactRequest := range *req.Entry.Artifacts {
				artifact, err := s.createArtifact(ctx, artifactRequest, createdBy, now)
				if err != nil {
					return fmt.Errorf("create initial entry artifact: %w", err)
				}
				if err := s.database.Artifacts.AttachToEntryRevision(ctx, revision.ID, artifact.ID); err != nil {
					return fmt.Errorf("attach artifact to entry revision: %w", err)
				}
			}
		}
		if req.ModelOperations != nil {
			for index, operation := range *req.ModelOperations {
				if operation.Op != AddModelOperationOpAdd {
					return invalidRequest("model operation must be add")
				}
				model, err := s.createInitialModelRevisionForPendingEntry(
					ctx,
					entryID,
					createModelDataFromAddOperation(operation.Data),
					createdBy,
					schemaCheck{subject: subject, at: validation.Root.Field("model_operations").Index(index).Field("data")},
				)
				if err != nil {
					return fmt.Errorf("create model from add operation: %w", err)
				}
				attributes.ModelResults = append(attributes.ModelResults, ModelOperationResult{
					Op:              ModelOperationResultOpAdd,
					ModelId:         model.ModelId,
					ModelRevisionId: model.RevisionId,
				})
			}
		}

		return nil
	})
	if err != nil {
		return CreateEntryRevisionAttributes{}, fmt.Errorf("create initial entry graph: %w", err)
	}
	return attributes, nil
}

// newEntryArchive is what the archive says about the PDB ID a create request names.
type newEntryArchive struct {
	values domainmodels.EntryRevision
	source domainmodels.FieldSource
	found  bool
}

// method is the archive's method for the entry, or nil when the archive gave none.
func (archive newEntryArchive) method() *domainmodels.StructureMethod {
	if !archive.found {
		return nil
	}
	return archive.values.Metadata.Method
}

// lookUpNewEntryArchive reads the archive values for the PDB ID a create request names.
// A request whose entry fields do not decode names no PDB ID here; entryMetadataErrors
// reports it.
func (s *Server) lookUpNewEntryArchive(ctx context.Context, entry CreateEntryData, retrievedAt time.Time) newEntryArchive {
	metadata, err := entryMetadataFromAPIFields(entry)
	if err != nil {
		return newEntryArchive{}
	}
	pdbID := strings.ToUpper(strings.TrimSpace(metadata.ExternalRefs[domainmodels.EntrySourcePDB]))
	values, source, found := s.archiveEntryValues(ctx, pdbID, retrievedAt)
	return newEntryArchive{values: values, source: source, found: found}
}

// archiveEntryValues reads what the archive says about the entry pdbID names, through the
// cached lookup the form has just made, and returns those values with the source a value
// equal to one of them gets. The values go through the conversions a create request goes
// through, so a value the form copied from the lookup compares equal. found is false when
// there is no PDB ID, the lookup is off, or it fails: every value the entry was given is
// then the depositor's.
func (s *Server) archiveEntryValues(
	ctx context.Context,
	pdbID string,
	retrievedAt time.Time,
) (values domainmodels.EntryRevision, source domainmodels.FieldSource, found bool) {
	if pdbID == "" || s.archive == nil {
		return domainmodels.EntryRevision{}, domainmodels.FieldSource{}, false
	}
	lookupCtx, cancel := context.WithTimeout(ctx, archiveLookupTimeout)
	defer cancel()
	result, err := s.archive.Get(lookupCtx, pdbID)
	if err != nil {
		slog.WarnContext(ctx, "archive lookup for a new entry failed; its values stay the depositor's",
			"err", err, "pdb_id", pdbID)
		return domainmodels.EntryRevision{}, domainmodels.FieldSource{}, false
	}
	properties, err := entryPropertiesFromModel(archivemodels.EntryMetadata(result.Entry))
	if err != nil {
		slog.WarnContext(ctx, "convert archive values for a new entry failed; its values stay the depositor's",
			"err", err, "pdb_id", pdbID)
		return domainmodels.EntryRevision{}, domainmodels.FieldSource{}, false
	}
	metadata, err := entryMetadataFromAPIFields(properties)
	if err != nil {
		slog.WarnContext(ctx, "convert archive values for a new entry failed; its values stay the depositor's",
			"err", err, "pdb_id", pdbID)
		return domainmodels.EntryRevision{}, domainmodels.FieldSource{}, false
	}
	values = domainmodels.EntryRevision{Title: trimmedStringPtr(result.Entry.Title), Metadata: metadata}
	source = domainmodels.FieldSource{
		Source:      domainmodels.FieldSourceRCSB,
		Accession:   new(result.PDBID),
		Release:     result.Entry.LatestVersion,
		RetrievedAt: new(retrievedAt),
	}
	return values, source, true
}

func nextEntryDataSyncScheduledAt(now time.Time) time.Time {
	// Scheduling jitter does not require cryptographic randomness.
	//nolint:gosec
	jitter := time.Duration(rand.Int64N(int64(entryDataSyncScheduleJitter)))
	return now.Add(entryDataSyncMinimumInterval + jitter)
}

func applyEntryRevisionChange(
	revision *domainmodels.EntryRevision,
	change EntryRevisionChange,
	fields map[string]json.RawMessage,
) error {
	if err := validateRevisionFields(fields, entryRevisionFields); err != nil {
		return err
	}
	if raw, present := fields["title"]; present {
		if isJSONNull(raw) || change.Title == nil {
			return invalidRequest("entry title cannot be null")
		}
		title := strings.TrimSpace(*change.Title)
		if title == "" {
			return invalidRequest("entry title cannot be empty")
		}
		revision.Title = &title
	}
	if raw, present := fields["thumbnail_image_url"]; present {
		if isJSONNull(raw) {
			revision.ThumbnailImageURL = nil
		} else {
			revision.ThumbnailImageURL = trimmedStringPtr(change.ThumbnailImageUrl)
		}
	}
	metadata, err := entryMetadataFromAPIFields(change)
	if err != nil {
		return fmt.Errorf("decode changed entry fields: %w", err)
	}
	if _, present := fields["external_refs"]; present {
		revision.Metadata.ExternalRefs = metadata.ExternalRefs
	}
	if _, present := fields["details"]; present {
		revision.Metadata.Details = metadata.Details
	}
	if _, present := fields["resolution"]; present {
		revision.Metadata.Resolution = metadata.Resolution
	}
	if _, present := fields["method"]; present {
		revision.Metadata.Method = metadata.Method
	}
	if _, present := fields["space_group"]; present {
		revision.Metadata.SpaceGroup = metadata.SpaceGroup
	}
	if _, present := fields["crystallography"]; present {
		revision.Metadata.Crystallography = metadata.Crystallography
	}
	if _, present := fields["ligands"]; present {
		revision.Metadata.Ligands = metadata.Ligands
	}
	if _, present := fields["cofactors"]; present {
		revision.Metadata.Cofactors = metadata.Cofactors
	}
	if _, present := fields["related_datasets"]; present {
		revision.Metadata.RelatedDatasets = metadata.RelatedDatasets
	}
	if raw, present := fields["change_summary"]; present {
		revision.ChangeSummary = nil
		if !isJSONNull(raw) {
			revision.ChangeSummary = trimmedStringPtr(change.ChangeSummary)
		}
	}
	if raw, present := fields["polymer_entities"]; present {
		if isJSONNull(raw) {
			return invalidRequest("entry polymer_entities cannot be null")
		}
		revision.Metadata.DepositorPolymerEntities = depositorPolymerEntitiesFromRequest(change.PolymerEntities)
	}
	return nil
}

func (s *Server) CreateModel(w http.ResponseWriter, r *http.Request, entryID string) {
	var request CreateModelRequest
	_, rawBody, err := decodeRequestBody(r, &request)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request body")
		return
	}
	user, ok := UserFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authenticated user is required")
		return
	}
	schemaErr := s.checkSchema(r,
		requestKeyErrors(rawBody, CreateModelRequest{}),
		createModelRequestErrors(validation.Root.Field("model"), request.Model))
	if s.writeMutationError(r.Context(), w, schemaErr, "create model") {
		return
	}

	result, err := s.createInitialModelRevision(r.Context(), entryID, request.Model, user.ID,
		schemaCheck{subject: requestSubject(r), at: validation.Root.Field("model")})
	if s.writeMutationError(r.Context(), w, err, "create model") {
		return
	}
	writeJSON(w, http.StatusCreated, CreateModelRevisionDocument{
		Data: CreateModelRevisionData{
			Type:       jsonAPITypeModelRevisionResults,
			Id:         result.RevisionId,
			Attributes: result,
		},
	})
}

func (s *Server) createInitialModelRevision(
	ctx context.Context,
	entryID string,
	data CreateModelData,
	createdBy uuid.UUID,
	check schemaCheck,
) (CreateModelRevisionAttributes, error) {
	return s.createInitialModelRevisionForEntry(ctx, entryID, data, createdBy, true, check)
}

func (s *Server) createInitialModelRevisionForPendingEntry(
	ctx context.Context,
	entryID string,
	data CreateModelData,
	createdBy uuid.UUID,
	check schemaCheck,
) (CreateModelRevisionAttributes, error) {
	return s.createInitialModelRevisionForEntry(ctx, entryID, data, createdBy, false, check)
}

func (s *Server) createInitialModelRevisionForEntry(
	ctx context.Context,
	entryID string,
	data CreateModelData,
	createdBy uuid.UUID,
	requireActiveEntry bool,
	check schemaCheck,
) (CreateModelRevisionAttributes, error) {
	if err := validateArtifactRequests(data.Artifacts, artifactAttachmentScopeModel); err != nil {
		return CreateModelRevisionAttributes{}, fmt.Errorf("validate initial model artifacts: %w", err)
	}
	title := strings.TrimSpace(data.Title)
	if title == "" {
		return CreateModelRevisionAttributes{}, invalidRequest("model title is required")
	}
	metadata, err := modelMetadataFromRequest(data.Metadata)
	if err != nil {
		return CreateModelRevisionAttributes{}, fmt.Errorf("decode model metadata: %w", err)
	}
	now := time.Now().UTC()
	attributes := CreateModelRevisionAttributes{
		EntryId:        entryID,
		IdempotencyKey: modelRevisionIdempotencyKeyFromCreateModelData(data),
		State:          RevisionStateInReview,
	}
	archive := s.lookUpArchiveModel(ctx, metadata, now)
	err = s.database.Do(ctx, func(ctx context.Context) error {
		if attributes.IdempotencyKey != nil {
			activeState := domainmodels.RevisionStateActive
			existing, err := s.database.Models.Get(ctx, db.ModelRevisionFilters{
				State:          &activeState,
				IdempotencyKey: attributes.IdempotencyKey,
			})
			if err == nil {
				attributes = createModelRevisionAttributesFromRevision(*existing)
				return nil
			}
			if !errors.Is(err, db.ErrModelRevisionNotFound) {
				return fmt.Errorf("check model revision idempotency key: %w", err)
			}
		}
		if requireActiveEntry {
			activeState := domainmodels.RevisionStateActive
			activeEntryState := domainmodels.EntryStateActive
			if _, err := s.database.Entries.Get(ctx, db.EntryRevisionFilters{
				EntryID:    &entryID,
				State:      &activeState,
				EntryState: &activeEntryState,
			}); err != nil {
				return fmt.Errorf("get active entry revision: %w", err)
			}
		}
		if err := s.checkRunArtifactLinks(
			ctx, check, entryID, modelRunsFromRequests(data.Runs), artifactIDsFromRequests(data.Artifacts),
		); err != nil {
			return fmt.Errorf("check model run artifacts: %w", err)
		}
		if err := s.ensureModelPDBReferenceAvailable(ctx, check, entryID, metadata); err != nil {
			return fmt.Errorf("validate model PDB reference: %w", err)
		}
		modelID, err := s.database.Models.NextID(ctx, entryID)
		if err != nil {
			return fmt.Errorf("generate model id: %w", err)
		}
		attributes.ModelId = modelID
		if _, err := s.database.Models.Get(ctx, db.ModelRevisionFilters{ModelID: &modelID}); err == nil {
			return fmt.Errorf("model id already exists: %w", errConflict)
		} else if !errors.Is(err, db.ErrModelRevisionNotFound) {
			return fmt.Errorf("check model id: %w", err)
		}
		artifacts, err := s.createArtifacts(ctx, data.Artifacts, nil, createdBy, now)
		if err != nil {
			return fmt.Errorf("create model artifacts: %w", err)
		}
		initialRevision := domainmodels.ModelRevision{
			ID:                uuid.New(),
			ModelID:           modelID,
			PrimaryArtifactID: data.PrimaryArtifactId,
			State:             domainmodels.RevisionStateInReview,
			ModelState:        domainmodels.ModelStateActive,
			Title:             &title,
			ThumbnailImageURL: trimmedStringPtr(data.ThumbnailImageUrl),
			Metadata:          metadata,
			IdempotencyKey:    attributes.IdempotencyKey,
			CreatedBy:         createdBy,
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		// createModelRequestErrors reported the value_sources that cannot be recorded; those
		// values stay the depositor's.
		initialRevision.FieldSources, _ = newModelRevisionSources(validation.Root, data, metadata)
		if archive.found {
			initialRevision.FieldSources = domainmodels.ArchiveModelFieldSources(
				initialRevision.FieldSources, initialRevision, metricsFromRequests(data.Metrics),
				archive.values, archive.metrics, archive.source)
		}
		revision, err := s.database.Models.Create(ctx, entryID, initialRevision)
		if err != nil {
			return fmt.Errorf("create model revision: %w", err)
		}
		attributes.RevisionId = revision.ID
		if err := s.attachModelArtifacts(ctx, revision.ID, artifacts); err != nil {
			return fmt.Errorf("attach model artifacts: %w", err)
		}
		if err := s.checkArchiveModelFile(ctx, check, *revision); err != nil {
			return fmt.Errorf("check archive model file: %w", err)
		}
		// Runs first: a metric may name the run that produced it.
		if data.Runs != nil {
			if err := s.createModelRuns(ctx, revision.ID, *data.Runs, nil, createdBy, now); err != nil {
				return fmt.Errorf("create model runs: %w", err)
			}
		}
		if data.Metrics != nil {
			if err := s.createModelMetrics(ctx, revision.ID, *data.Metrics, nil, now); err != nil {
				return fmt.Errorf("create model metrics: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return CreateModelRevisionAttributes{}, fmt.Errorf("create initial model revision: %w", err)
	}
	return attributes, nil
}

// archiveModelLookup is what the archive says about a new model naming the archive as its origin.
// found is false for any other model, and when the lookup is off or fails: every value the model
// was given then stays the depositor's.
type archiveModelLookup struct {
	values  domainmodels.ModelRevision
	metrics []domainmodels.Metric
	source  domainmodels.FieldSource
	found   bool
}

func (s *Server) lookUpArchiveModel(
	ctx context.Context,
	metadata domainmodels.ModelMetadata,
	retrievedAt time.Time,
) archiveModelLookup {
	pdbID := strings.ToUpper(strings.TrimSpace(metadata.ExternalRefs[domainmodels.ModelSourcePDB]))
	if !metadata.HasArchiveOrigin() || pdbID == "" || s.archive == nil {
		return archiveModelLookup{}
	}
	lookupCtx, cancel := context.WithTimeout(ctx, archiveLookupTimeout)
	defer cancel()
	result, err := s.archive.Get(lookupCtx, pdbID)
	if err != nil {
		slog.WarnContext(ctx, "archive lookup for a new model failed; its values stay the depositor's",
			"err", err, "pdb_id", pdbID)
		return archiveModelLookup{}
	}
	return archiveModelLookup{
		values:  domainmodels.ModelRevision{Metadata: archivemodels.ModelMetadata(result.Model)},
		metrics: archivemodels.Metrics(result.Model),
		source: domainmodels.FieldSource{
			Source:      domainmodels.FieldSourceRCSB,
			Accession:   new(result.PDBID),
			Release:     result.Entry.LatestVersion,
			RetrievedAt: new(retrievedAt),
		},
		found: true,
	}
}

func createModelDataFromAddOperation(data AddModelData) CreateModelData {
	return CreateModelData(data)
}

// createArtifacts creates the requested artifacts, except those whose ID is in stored: they
// are returned as stored, to be linked again.
func (s *Server) createArtifacts(
	ctx context.Context,
	requests *[]CreateArtifactRequest,
	stored map[uuid.UUID]domainmodels.Artifact,
	createdBy uuid.UUID,
	now time.Time,
) ([]domainmodels.Artifact, error) {
	if requests == nil {
		return nil, nil
	}
	artifacts := make([]domainmodels.Artifact, 0, len(*requests))
	for _, request := range *requests {
		if storedArtifact, found := stored[request.Id]; found {
			if err := checkStoredArtifactUnchanged(storedArtifact, request); err != nil {
				return nil, fmt.Errorf("keep stored model artifact: %w", err)
			}
			artifacts = append(artifacts, storedArtifact)
			continue
		}
		artifact, err := s.createArtifact(ctx, request, createdBy, now)
		if err != nil {
			return nil, fmt.Errorf("create model artifact: %w", err)
		}
		artifacts = append(artifacts, *artifact)
	}
	return artifacts, nil
}

func (s *Server) attachModelArtifacts(
	ctx context.Context,
	modelRevisionID uuid.UUID,
	artifacts []domainmodels.Artifact,
) error {
	for _, artifact := range artifacts {
		if err := s.database.Artifacts.AttachToModelRevision(ctx, modelRevisionID, artifact.ID); err != nil {
			return fmt.Errorf("attach artifact to model revision: %w", err)
		}
	}
	return nil
}

func (s *Server) CreateModelRevision(w http.ResponseWriter, r *http.Request, entryID, modelID string) {
	payload, err := decodeCreateModelRevisionPayload(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request body")
		return
	}
	user, ok := UserFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authenticated user is required")
		return
	}
	schemaErr := s.checkSchema(r, requestKeyErrors(payload.RawBody, CreateModelRevisionRequest{}), modelRevisionChangeErrors(payload))
	if s.writeMutationError(r.Context(), w, schemaErr, "create model revision") {
		return
	}

	result, err := s.createModelRevisionGraph(r.Context(), entryID, modelID, payload, user.ID,
		schemaCheck{subject: requestSubject(r), at: validation.Root.Field("model")})
	if s.writeMutationError(r.Context(), w, err, "create model revision") {
		return
	}
	writeJSON(w, http.StatusCreated, CreateModelRevisionDocument{
		Data: CreateModelRevisionData{
			Type:       jsonAPITypeModelRevisionResults,
			Id:         result.RevisionId,
			Attributes: result,
		},
	})
}

func (s *Server) createModelRevisionGraph(
	ctx context.Context,
	entryID, modelID string,
	payload createModelRevisionPayload,
	createdBy uuid.UUID,
	check schemaCheck,
) (CreateModelRevisionAttributes, error) {
	if err := validateRevisionFields(payload.ModelFields, modelRevisionFields); err != nil {
		return CreateModelRevisionAttributes{}, err
	}
	if len(payload.ModelFields) == 0 {
		return CreateModelRevisionAttributes{}, invalidRequest("model change must contain at least one field")
	}
	data := payload.Request.Model
	if err := validateArtifactRequests(data.Artifacts, artifactAttachmentScopeModel); err != nil {
		return CreateModelRevisionAttributes{}, fmt.Errorf("validate model artifacts: %w", err)
	}
	for _, field := range []string{"artifacts", "metrics", "runs"} {
		if raw, present := payload.ModelFields[field]; present && isJSONNull(raw) {
			return CreateModelRevisionAttributes{}, invalidRequest("model %s cannot be null", field)
		}
	}
	now := time.Now().UTC()
	attributes := CreateModelRevisionAttributes{
		EntryId:        entryID,
		IdempotencyKey: modelRevisionIdempotencyKeyFromChange(data),
		ModelId:        modelID,
		State:          RevisionStateInReview,
	}
	err := s.database.Do(ctx, func(ctx context.Context) error {
		base, err := s.activeModelRevisionForMutation(ctx, entryID, modelID)
		if err != nil {
			return fmt.Errorf("get active model revision: %w", err)
		}
		attributes.BaseRevisionId = &base.ID
		if attributes.IdempotencyKey != nil {
			activeState := domainmodels.RevisionStateActive
			existing, err := s.database.Models.Get(ctx, db.ModelRevisionFilters{
				State:          &activeState,
				IdempotencyKey: attributes.IdempotencyKey,
			})
			if err == nil {
				attributes = createModelRevisionAttributesFromRevision(*existing)
				return nil
			}
			if !errors.Is(err, db.ErrModelRevisionNotFound) {
				return fmt.Errorf("check model revision idempotency key: %w", err)
			}
		}
		if err := s.checkModelRevisionChangeProvenance(ctx, check, entryID, payload, *base); err != nil {
			return fmt.Errorf("check model revision provenance: %w", err)
		}
		stored, err := s.loadStoredModelContents(ctx, base.ID, data)
		if err != nil {
			return fmt.Errorf("read stored model contents: %w", err)
		}
		artifacts, err := s.createArtifacts(ctx, data.Artifacts, stored.artifacts, createdBy, now)
		if err != nil {
			return fmt.Errorf("create model artifacts: %w", err)
		}
		revision := domainmodels.ModelRevision{
			ID:                uuid.New(),
			EntryID:           entryID,
			ModelID:           base.ModelID,
			ParentRevisionID:  &base.ID,
			PrimaryArtifactID: base.PrimaryArtifactID,
			State:             domainmodels.RevisionStateInReview,
			ModelState:        domainmodels.ModelStateActive,
			Title:             base.Title,
			ThumbnailImageURL: base.ThumbnailImageURL,
			Metadata:          base.Metadata,
			IdempotencyKey:    attributes.IdempotencyKey,
			CreatedBy:         createdBy,
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		if raw, present := payload.ModelFields["title"]; present {
			if isJSONNull(raw) || data.Title == nil {
				return invalidRequest("model title cannot be null")
			}
			title := strings.TrimSpace(*data.Title)
			if title == "" {
				return invalidRequest("model title cannot be empty")
			}
			revision.Title = &title
		}
		if raw, present := payload.ModelFields["thumbnail_image_url"]; present {
			if isJSONNull(raw) {
				revision.ThumbnailImageURL = nil
			} else {
				revision.ThumbnailImageURL = trimmedStringPtr(data.ThumbnailImageUrl)
			}
		}
		if raw, present := payload.ModelFields["change_summary"]; present {
			revision.ChangeSummary = nil
			if !isJSONNull(raw) {
				revision.ChangeSummary = trimmedStringPtr(data.ChangeSummary)
			}
		}
		if raw, present := payload.ModelFields["primary_artifact_id"]; present {
			if isJSONNull(raw) {
				revision.PrimaryArtifactID = nil
			} else {
				revision.PrimaryArtifactID = data.PrimaryArtifactId
			}
		}
		if raw, present := payload.ModelFields["metadata"]; present {
			if isJSONNull(raw) || data.Metadata == nil {
				return invalidRequest("model metadata cannot be null")
			}
			metadata, err := modelMetadataFromRequest(data.Metadata)
			if err != nil {
				return fmt.Errorf("decode model metadata: %w", err)
			}
			// Responses return residue data beside metadata, never inside it, so a client
			// that sends metadata back cannot include it. Leaving it out keeps the base's.
			if _, sent := (*data.Metadata)["residue_data"]; !sent {
				metadata.ResidueData = base.Metadata.ResidueData
			}
			if metadata.ExternalRefs[domainmodels.ModelSourcePDB] != base.Metadata.ExternalRefs[domainmodels.ModelSourcePDB] {
				if err := s.ensureModelPDBReferenceAvailable(ctx, check, entryID, metadata); err != nil {
					return fmt.Errorf("validate model PDB reference: %w", err)
				}
			}
			revision.Metadata = metadata
		}
		fieldSources, err := s.modelRevisionFieldSources(ctx, *base, revision, data.Metrics)
		if err != nil {
			return fmt.Errorf("record model revision field sources: %w", err)
		}
		revision.FieldSources = fieldSources
		created, err := s.database.Models.Create(ctx, entryID, revision)
		if err != nil {
			return fmt.Errorf("create model revision: %w", err)
		}
		attributes.RevisionId = created.ID
		if err := s.copyOrAttachModelRevisionContents(
			ctx,
			base.ID,
			created.ID,
			data.Artifacts != nil,
			artifacts,
			data.Metrics,
			data.Runs,
			stored,
			createdBy,
			now,
		); err != nil {
			return fmt.Errorf("populate model revision: %w", err)
		}
		if err := s.checkArchiveModelFile(ctx, check, *created); err != nil {
			return fmt.Errorf("check archive model file: %w", err)
		}
		return nil
	})
	if err != nil {
		return CreateModelRevisionAttributes{}, fmt.Errorf("create model revision graph: %w", err)
	}
	return attributes, nil
}

// modelRevisionFieldSources marks the fields of a user's model revision that differ from base as
// the depositor's. Base's metrics are read only when the request replaces the metrics.
func (s *Server) modelRevisionFieldSources(
	ctx context.Context,
	base domainmodels.ModelRevision,
	revision domainmodels.ModelRevision,
	metrics *[]CreateMetricRequest,
) (domainmodels.FieldSources, error) {
	if metrics == nil {
		return domainmodels.ModelRevisionFieldSources(&base, nil, revision, nil), nil
	}
	baseMetrics, err := s.database.Metrics.List(ctx, db.MetricFilters{ModelRevisionID: &base.ID})
	if err != nil {
		return nil, fmt.Errorf("list base model revision metrics: %w", err)
	}
	return domainmodels.ModelRevisionFieldSources(&base, baseMetrics, revision, metricsFromRequests(metrics)), nil
}

func (s *Server) activeModelRevisionForMutation(
	ctx context.Context,
	entryID, modelID string,
) (*domainmodels.ModelRevision, error) {
	activeState := domainmodels.RevisionStateActive
	revision, err := s.database.Models.Get(ctx, db.ModelRevisionFilters{
		EntryID: &entryID,
		ModelID: &modelID,
		State:   &activeState,
	})
	if err != nil {
		return nil, fmt.Errorf("get active model revision: %w", err)
	}
	if revision.ModelState != domainmodels.ModelStateActive {
		return nil, fmt.Errorf("model is deleted: %w", errConflict)
	}
	return revision, nil
}

func (s *Server) copyOrAttachModelRevisionContents(
	ctx context.Context,
	fromRevisionID, toRevisionID uuid.UUID,
	replaceArtifacts bool,
	artifacts []domainmodels.Artifact,
	metrics *[]CreateMetricRequest,
	runs *[]CreateRunRequest,
	stored storedModelContents,
	createdBy uuid.UUID,
	now time.Time,
) error {
	if !replaceArtifacts {
		if err := s.database.Artifacts.CopyModelRevisionLinks(ctx, fromRevisionID, toRevisionID); err != nil {
			return fmt.Errorf("copy model revision artifacts: %w", err)
		}
	} else if err := s.attachModelArtifacts(ctx, toRevisionID, artifacts); err != nil {
		return fmt.Errorf("attach replacement model artifacts: %w", err)
	}
	// Runs first: a metric may name the run that produced it.
	if runs == nil {
		if err := s.database.Runs.CopyModelRevisionLinks(ctx, fromRevisionID, toRevisionID); err != nil {
			return fmt.Errorf("copy model revision runs: %w", err)
		}
	} else if err := s.createModelRuns(ctx, toRevisionID, *runs, stored.runs, createdBy, now); err != nil {
		return fmt.Errorf("create replacement model runs: %w", err)
	}
	if metrics == nil {
		if err := s.database.Metrics.CopyModelRevisionLinks(ctx, fromRevisionID, toRevisionID); err != nil {
			return fmt.Errorf("copy model revision metrics: %w", err)
		}
	} else if err := s.createModelMetrics(ctx, toRevisionID, *metrics, stored.metrics, now); err != nil {
		return fmt.Errorf("create replacement model metrics: %w", err)
	}
	return nil
}

// createModelMetrics creates the requested metrics and links them to the model revision. A
// metric whose ID is in stored is linked as stored.
func (s *Server) createModelMetrics(
	ctx context.Context,
	modelRevisionID uuid.UUID,
	requests []CreateMetricRequest,
	stored map[uuid.UUID]domainmodels.Metric,
	now time.Time,
) error {
	for _, request := range requests {
		metricID := request.Id
		if storedMetric, found := stored[request.Id]; found {
			if err := checkStoredMetricUnchanged(storedMetric, request); err != nil {
				return fmt.Errorf("keep stored model metric: %w", err)
			}
		} else {
			metric, err := s.createMetric(ctx, request, now)
			if err != nil {
				return fmt.Errorf("create model metric: %w", err)
			}
			metricID = metric.ID
		}
		if err := s.database.Metrics.AttachToModelRevision(ctx, modelRevisionID, metricID); err != nil {
			return fmt.Errorf("attach metric to model revision: %w", err)
		}
	}
	return nil
}

// createModelRuns creates the requested runs with their artifact links and links them to the
// model revision. A run whose ID is in stored is linked as stored, with the links it has.
func (s *Server) createModelRuns(
	ctx context.Context,
	modelRevisionID uuid.UUID,
	requests []CreateRunRequest,
	stored map[uuid.UUID]validation.ModelRun,
	createdBy uuid.UUID,
	now time.Time,
) error {
	for _, request := range requests {
		if storedRun, found := stored[request.Id]; found {
			if err := checkStoredRunUnchanged(storedRun, request); err != nil {
				return fmt.Errorf("keep stored model run: %w", err)
			}
			if err := s.database.Runs.AttachToModelRevision(ctx, modelRevisionID, request.Id); err != nil {
				return fmt.Errorf("attach stored run to model revision: %w", err)
			}
			continue
		}
		run, err := s.createRun(ctx, request, createdBy, now)
		if err != nil {
			return fmt.Errorf("create model run: %w", err)
		}
		if err := s.database.Runs.AttachToModelRevision(ctx, modelRevisionID, run.ID); err != nil {
			return fmt.Errorf("attach run to model revision: %w", err)
		}
		if request.Artifacts != nil {
			for _, artifactRequest := range *request.Artifacts {
				if err := s.attachArtifactToRun(ctx, run.ID, artifactRequest); err != nil {
					return fmt.Errorf("attach artifact to model run: %w", err)
				}
			}
		}
	}
	return nil
}

// pdbReferenceHeldError names the record in another entry that already holds a PDB ID, so the
// response can send the person there.
type pdbReferenceHeldError struct {
	pointer validation.Pointer
	detail  string
}

func (err *pdbReferenceHeldError) Error() string { return err.detail }

func (err *pdbReferenceHeldError) Unwrap() error { return errPDBReferenceTaken }

// activeModelsWithPDBID lists the active models that name pdbID, whichever entry holds them.
func (s *Server) activeModelsWithPDBID(ctx context.Context, pdbID string) ([]domainmodels.ModelRevision, error) {
	activeState := domainmodels.RevisionStateActive
	activeModelState := domainmodels.ModelStateActive
	activeEntryState := domainmodels.EntryStateActive
	revisions, err := s.database.Models.List(ctx, db.ModelRevisionFilters{
		State:              &activeState,
		ModelState:         &activeModelState,
		EntryState:         &activeEntryState,
		PDBIDs:             []string{pdbID},
		ExcludeResidueData: true,
	})
	if err != nil {
		return nil, fmt.Errorf("list active models with PDB ID: %w", err)
	}
	return revisions, nil
}

// ensureModelPDBReferenceAvailable refuses a model naming a PDB ID that another entry holds, as its
// own reference or on one of its models. One deposition is one model of one entry.
func (s *Server) ensureModelPDBReferenceAvailable(
	ctx context.Context,
	check schemaCheck,
	entryID string,
	metadata domainmodels.ModelMetadata,
) error {
	pdbID := strings.TrimSpace(metadata.ExternalRefs[domainmodels.ModelSourcePDB])
	if pdbID == "" {
		return nil
	}
	pointer := check.at.Field("metadata").Field("external_refs").Field(string(domainmodels.ModelSourcePDB))
	activeState := domainmodels.RevisionStateActive
	activeEntryState := domainmodels.EntryStateActive
	entries, err := s.database.Entries.List(ctx, db.EntryRevisionFilters{
		State:      &activeState,
		EntryState: &activeEntryState,
		PDBIDs:     []string{pdbID},
	})
	if err != nil {
		return fmt.Errorf("check active entry PDB references: %w", err)
	}
	for _, revision := range entries {
		if revision.EntryID != entryID {
			return &pdbReferenceHeldError{
				pointer: pointer,
				detail:  fmt.Sprintf("entry %s already has PDB ID %s; add this model to that entry instead", revision.EntryID, pdbID),
			}
		}
	}
	models, err := s.activeModelsWithPDBID(ctx, pdbID)
	if err != nil {
		return err
	}
	for _, revision := range models {
		if revision.EntryID != entryID {
			return &pdbReferenceHeldError{
				pointer: pointer,
				detail:  fmt.Sprintf("model %s of entry %s already has PDB ID %s", revision.ModelID, revision.EntryID, pdbID),
			}
		}
	}
	return nil
}

// checkArchiveModelFile checks that a model naming the archive as its origin links RCSB's own
// coordinate file for its PDB ID, so the origin cannot be used to skip the rules for computed models.
func (s *Server) checkArchiveModelFile(
	ctx context.Context,
	check schemaCheck,
	revision domainmodels.ModelRevision,
) error {
	if !revision.Metadata.HasArchiveOrigin() {
		return nil
	}
	pdbID := strings.TrimSpace(revision.Metadata.ExternalRefs[domainmodels.ModelSourcePDB])
	if pdbID == "" {
		return nil
	}
	coordinateFile, err := s.rcsbFiles.GetFile(ctx, pdbID, rcsb.CoordinateFile(pdbID))
	if err != nil {
		return fmt.Errorf("get RCSB coordinate file URL of %s: %w", pdbID, err)
	}
	linked, err := s.database.Artifacts.List(ctx, db.ArtifactFilters{
		ModelRevisionID: &revision.ID,
		Types:           []domainmodels.ArtifactType{domainmodels.ArtifactTypeModel},
	})
	if err != nil {
		return fmt.Errorf("list model files: %w", err)
	}
	if linksCoordinateFile(linked, coordinateFile.URI) {
		return nil
	}
	return s.validationMode.Check(ctx, slog.Default(), check.subject, []validation.FieldError{{
		Pointer: check.at.Field("metadata").Field("origin"),
		Code:    validation.CodeInvalidValue,
		Detail:  "needs a model file linking RCSB's coordinate file " + coordinateFile.URI,
	}})
}

func (s *Server) ensurePDBReferenceAvailable(
	ctx context.Context,
	metadata domainmodels.EntryMetadata,
	excludeEntryID *string,
) error {
	pdbID := strings.TrimSpace(metadata.ExternalRefs[domainmodels.EntrySourcePDB])
	if pdbID == "" {
		return nil
	}
	activeState := domainmodels.RevisionStateActive
	activeEntryState := domainmodels.EntryStateActive
	limit := 2
	revisions, err := s.database.Entries.List(ctx, db.EntryRevisionFilters{
		State:      &activeState,
		EntryState: &activeEntryState,
		PDBIDs:     []string{pdbID},
		Limit:      &limit,
	})
	if err != nil {
		return fmt.Errorf("check active PDB reference: %w", err)
	}
	for _, revision := range revisions {
		if excludeEntryID == nil || revision.EntryID != *excludeEntryID {
			return errPDBReferenceTaken
		}
	}
	models, err := s.activeModelsWithPDBID(ctx, pdbID)
	if err != nil {
		return err
	}
	for _, revision := range models {
		if excludeEntryID == nil || revision.EntryID != *excludeEntryID {
			return &pdbReferenceHeldError{
				pointer: pdbReferencePointer,
				detail: fmt.Sprintf(
					"this PDB ID is already model %s of entry %s; add your models to that entry instead",
					revision.ModelID, revision.EntryID,
				),
			}
		}
	}
	return nil
}

func (s *Server) GetEntry(w http.ResponseWriter, r *http.Request, entryID string) {
	revision, err := s.activeEntryRevision(r.Context(), entryID)
	if errors.Is(err, db.ErrEntryRevisionNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "entry not found")
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "get entry failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to get entry")
		return
	}
	sequences, err := s.database.ProteinSequences.List(r.Context(), db.ProteinSequenceFilters{EntryRevisionID: &revision.ID})
	if err != nil {
		slog.ErrorContext(r.Context(), "list entry protein sequences failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to get entry")
		return
	}
	polymerEntities, err := s.database.PolymerEntities.List(r.Context(), db.PolymerEntityFilters{
		EntryRevisionID: &revision.ID,
	})
	if err != nil {
		slog.ErrorContext(r.Context(), "list entry polymer entities failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to get entry")
		return
	}
	properties, err := entryPropertiesFromModel(revision.Metadata)
	if err != nil {
		slog.ErrorContext(r.Context(), "build entry response failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to get entry")
		return
	}
	archiveStatus, err := s.entryArchiveStatus(r.Context(), revision.Metadata.ArchiveStatus)
	if err != nil {
		slog.ErrorContext(r.Context(), "build entry archive status failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to get entry")
		return
	}
	fieldSources, err := fieldSourcesFromModel(revision.FieldSources)
	if err != nil {
		slog.ErrorContext(r.Context(), "build entry field sources failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to get entry")
		return
	}
	included := make([]EntryProteinSequenceData, 0, len(sequences))
	sequenceIdentifiers := make([]EntryProteinSequenceIdentifier, 0, len(sequences))
	for _, sequence := range sequences {
		included = append(included, EntryProteinSequenceData{
			Type: EntryProteinSequenceDataTypeProteinSequences,
			Id:   sequence.ID,
			Attributes: EntryProteinSequenceAttributes{
				RecordIndex: sequence.RecordIndex,
				Header:      sequence.Header,
				Sequence:    sequence.Sequence,
				CreatedAt:   sequence.CreatedAt,
			},
			Relationships: EntryProteinSequenceRelationships{
				SourceArtifact: EntryProteinSequenceSourceArtifactRelationship{
					Data: EntrySourceArtifactIdentifier{Type: Artifacts, Id: sequence.SourceArtifactID},
				},
			},
		})
		sequenceIdentifiers = append(sequenceIdentifiers, EntryProteinSequenceIdentifier{
			Type: EntryProteinSequenceIdentifierTypeProteinSequences,
			Id:   sequence.ID,
		})
	}
	writeJSON(w, http.StatusOK, EntryDocument{
		Data: EntryData{
			Type: Entries,
			Id:   revision.EntryID,
			Attributes: EntryAttributes{
				Title:             revision.Title,
				ThumbnailImageUrl: revision.ThumbnailImageURL,
				RevisionNumber:    revision.RevisionNumber,
				ExternalRefs:      properties.ExternalRefs,
				Details:           properties.Details,
				Resolution:        properties.Resolution,
				Method:            properties.Method,
				SpaceGroup:        properties.SpaceGroup,
				Crystallography:   properties.Crystallography,
				Ligands:           properties.Ligands,
				Cofactors:         properties.Cofactors,
				RelatedDatasets:   properties.RelatedDatasets,
				PublishedAt:       revision.PublishedAt,
				CreatedAt:         revision.CreatedAt,
				UpdatedAt:         revision.UpdatedAt,
				PolymerEntities:   polymerEntitiesFromModels(polymerEntities),
				DepositorPolymerEntities: depositorPolymerEntitiesFromModels(
					revision.Metadata.DepositorPolymerEntities,
				),
				FieldSources:       fieldSources,
				ArchiveStatus:      archiveStatus,
				ArchiveAnnotations: entryArchiveAnnotationsFromModel(revision.Metadata.ArchiveAnnotations),
			},
			Relationships: EntryRelationships{
				CreatedBy: EntryCreatedByRelationship{
					Data: EntryCreatedByIdentifier{Type: Users, Id: revision.CreatedBy},
				},
				ProteinSequences: EntryProteinSequencesRelationship{
					Data: sequenceIdentifiers,
				},
			},
		},
		Included: &included,
	})
}

func (s *Server) ListSimilarEntries(
	w http.ResponseWriter,
	r *http.Request,
	entryID string,
	params ListSimilarEntriesParams,
) {
	if params.Limit != nil && *params.Limit < 0 {
		writeError(w, http.StatusBadRequest, "INVALID_LIMIT", "limit must be non-negative")
		return
	}
	if params.Offset != nil && *params.Offset < 0 {
		writeError(w, http.StatusBadRequest, "INVALID_OFFSET", "offset must be non-negative")
		return
	}
	page, err := listPageFromParams(params.Limit, params.Offset, params.Cursor, listCursorKindSimilarEntries)
	if err != nil {
		writeListParamsError(w, err, "invalid pagination")
		return
	}
	if _, err := s.activeEntryRevision(r.Context(), entryID); errors.Is(err, db.ErrEntryRevisionNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "entry not found")
		return
	} else if err != nil {
		slog.ErrorContext(r.Context(), "get entry for similar entries failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list similar entries")
		return
	}
	entries, err := s.database.ProteinSequenceSimilarities.ListSimilarEntries(r.Context(), db.SimilarEntryFilters{
		EntryID: entryID,
		Limit:   page.fetchLimit(),
		Offset:  page.Offset,
		After:   page.afterSimilarEntry(),
	})
	if err != nil {
		slog.ErrorContext(r.Context(), "list similar entries failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list similar entries")
		return
	}
	entries, hasNextPage := trimToPage(entries, page)
	statuses := make([]*domainmodels.EntryArchiveStatus, 0, len(entries))
	for _, entry := range entries {
		statuses = append(statuses, entry.Entry.Metadata.ArchiveStatus)
	}
	registryEntries, err := s.registryEntriesOfSuccessors(r.Context(), statuses)
	if err != nil {
		slog.ErrorContext(r.Context(), "read successors of similar entries failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list similar entries")
		return
	}
	data := make([]SimilarEntryData, 0, len(entries))
	for _, entry := range entries {
		info, err := entryInfoAttributesFromRevision(entry.Entry, registryEntries)
		if err != nil {
			slog.ErrorContext(r.Context(), "build similar entry response failed", "err", err)
			writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list similar entries")
			return
		}
		matches := make([]ProteinSequenceSimilarityMatch, 0, len(entry.Matches))
		for _, match := range entry.Matches {
			matches = append(matches, ProteinSequenceSimilarityMatch{
				SourceSequenceId: match.SourceSequenceID,
				SimilarSequence:  proteinSequenceFromModel(match.SimilarSequence),
				Score:            match.Similarity.Score,
				Tool:             match.Similarity.Tool,
				Metadata:         mapFromNil(match.Similarity.Metadata),
				CreatedAt:        match.Similarity.CreatedAt,
			})
		}
		item := SimilarEntryAttributes{Entry: info, Score: entry.Score, Matches: matches}
		data = append(data, SimilarEntryData{
			Type:       jsonAPITypeSimilarEntries,
			Id:         item.Entry.Id,
			Attributes: item,
		})
	}
	links, pageMeta, err := nextPageLinksAfter(s, r, entries, hasNextPage, func(last domainmodels.SimilarEntry) listCursor {
		return listCursor{Kind: listCursorKindSimilarEntries, Score: &last.Score, EntryID: last.Entry.EntryID}
	})
	if err != nil {
		slog.ErrorContext(r.Context(), "build similar entry list links failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list similar entries")
		return
	}
	meta := &SimilarEntryCollectionMeta{
		Limit:  &page.Limit,
		Offset: page.Offset,
	}
	if pageMeta != nil {
		meta.NextCursor = &pageMeta.NextCursor
	}
	writeJSON(w, http.StatusOK, SimilarEntryCollectionDocument{Data: data, Links: links, Meta: meta})
}

func (s *Server) ListModels(w http.ResponseWriter, r *http.Request, entryID string, params ListModelsParams) {
	page, err := listPageFromParams(params.Limit, params.Offset, params.Cursor, listCursorKindModels)
	if err != nil {
		writeListParamsError(w, err, "invalid model filters")
		return
	}
	if _, err := s.activeEntryRevision(r.Context(), entryID); errors.Is(err, db.ErrEntryRevisionNotFound) {
		writeJSON(w, http.StatusOK, modelCollectionDocumentFromAttributes([]ModelAttributes{}))
		return
	} else if err != nil {
		slog.ErrorContext(r.Context(), "get entry for models failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list models")
		return
	}
	activeState := domainmodels.RevisionStateActive
	activeModelState := domainmodels.ModelStateActive
	revisions, err := s.database.Models.List(r.Context(), db.ModelRevisionFilters{
		EntryID:            &entryID,
		State:              &activeState,
		ModelState:         &activeModelState,
		Limit:              page.fetchLimit(),
		Offset:             page.Offset,
		After:              page.after(),
		ExcludeResidueData: true,
	})
	if err != nil {
		slog.ErrorContext(r.Context(), "list models failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list models")
		return
	}
	s.writeModelListPage(w, r, revisions, page)
}

// writeModelListPage writes one page of a model list. revisions holds the extra row
// requested by page.fetchLimit, if it exists.
func (s *Server) writeModelListPage(
	w http.ResponseWriter,
	r *http.Request,
	revisions []domainmodels.ModelRevision,
	page listPage,
) {
	revisions, hasNextPage := trimToPage(revisions, page)
	response, err := s.modelAttributesFromRevisions(r.Context(), revisions)
	if err != nil {
		slog.ErrorContext(r.Context(), "build model list response failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list models")
		return
	}
	document := modelCollectionDocumentFromAttributes(response)
	if hasNextPage && len(revisions) > 0 {
		last := revisions[len(revisions)-1]
		document.Links, document.Meta, err = s.nextPageLinks(r, listCursor{
			Kind:      listCursorKindModels,
			CreatedAt: last.CreatedAt,
			ID:        last.ID,
		})
		if err != nil {
			slog.ErrorContext(r.Context(), "build model list links failed", "err", err)
			writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list models")
			return
		}
	}
	writeJSON(w, http.StatusOK, document)
}

func (s *Server) GetModel(w http.ResponseWriter, r *http.Request, entryID, modelID string) {
	revision, err := s.activeModelRevision(r.Context(), entryID, modelID)
	if errors.Is(err, db.ErrModelRevisionNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "model not found")
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "get model failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to get model")
		return
	}
	metrics, err := s.database.Metrics.List(r.Context(), db.MetricFilters{ModelRevisionID: &revision.ID})
	if err != nil {
		slog.ErrorContext(r.Context(), "list model metrics failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to get model")
		return
	}
	compounds, err := s.modeledCompoundsForRevision(r.Context(), *revision)
	if err != nil {
		slog.ErrorContext(r.Context(), "get model compounds failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to get model")
		return
	}
	residueData, err := s.residueDataForRevision(r.Context(), *revision)
	if err != nil {
		slog.ErrorContext(r.Context(), "get model residue data failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to get model")
		return
	}
	model, err := modelDetailAttributesFromRevision(*revision, metrics, compounds, residueData)
	if err != nil {
		slog.ErrorContext(r.Context(), "build model response failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to get model")
		return
	}
	model.MissingInfo = s.missingInfoForRevision(r.Context(), *revision, metrics)
	// The review flags the caller may see make the body depend on who is asking.
	varyByCaller(w)
	s.addModelReviewFlags(r.Context(), *revision, &model)
	writeJSON(w, http.StatusOK, ModelDocument{
		Data: ModelDetailData{
			Type:       jsonAPITypeModels,
			Id:         model.Id,
			Attributes: model,
		},
	})
}

// addModelReviewFlags sets whether the model is flagged for review, the same objects a model
// search result counts, and the flags themselves for a caller with the reviewer or admin role.
// Like missing_info, they are left out when they cannot be read, so the rest of the model still
// answers.
func (s *Server) addModelReviewFlags(
	ctx context.Context,
	revision domainmodels.ModelRevision,
	model *ModelDetailAttributes,
) {
	flags, err := s.database.MigrationReviews.ListOpenForModelRevisions(ctx, []uuid.UUID{revision.ID})
	if err != nil {
		slog.ErrorContext(ctx, "list model review flags failed", "err", err, "model_revision_id", revision.ID)
		return
	}
	flagged, reviewFlags := reviewFlagFields(flags[revision.ID], s.seesReviewFlagsOrPublic(ctx))
	model.FlaggedForReview = &flagged
	model.ReviewFlags = reviewFlags
}

// modelDetailAttributesFromRevision is modelAttributesFromRevision plus what only the model
// detail endpoint returns: the residue data and their sources, the field sources and the compounds
// the file models.
func modelDetailAttributesFromRevision(
	revision domainmodels.ModelRevision,
	metrics []domainmodels.Metric,
	compounds ModeledCompounds,
	residueData revisionResidueData,
) (ModelDetailAttributes, error) {
	model, err := modelAttributesFromRevision(revision, metrics)
	if err != nil {
		return ModelDetailAttributes{}, fmt.Errorf("build model attributes: %w", err)
	}
	fieldSources, err := fieldSourcesFromModel(revision.FieldSources)
	if err != nil {
		return ModelDetailAttributes{}, fmt.Errorf("build model field sources: %w", err)
	}
	return ModelDetailAttributes{
		Id:                 model.Id,
		EntryId:            model.EntryId,
		CreatedBy:          model.CreatedBy,
		Title:              model.Title,
		ThumbnailImageUrl:  model.ThumbnailImageUrl,
		IdempotencyKey:     model.IdempotencyKey,
		Metadata:           model.Metadata,
		RevisionNumber:     model.RevisionNumber,
		ResidueData:        ptr(residueData.rows),
		ResidueDataSources: residueData.sources,
		PrimaryArtifactId:  model.PrimaryArtifactId,
		PublishedAt:        model.PublishedAt,
		CreatedAt:          model.CreatedAt,
		UpdatedAt:          model.UpdatedAt,
		Metrics:            model.Metrics,
		FieldSources:       fieldSources,
		ModeledCompounds:   compounds,
	}, nil
}

func (s *Server) ListArtifacts(w http.ResponseWriter, r *http.Request, entryID string, params ListArtifactsParams) {
	filters, page, err := artifactFiltersFromParams(params)
	if err != nil {
		writeListParamsError(w, err, "invalid artifact filters")
		return
	}
	revision, err := s.activeEntryRevision(r.Context(), entryID)
	if errors.Is(err, db.ErrEntryRevisionNotFound) {
		writeJSON(w, http.StatusOK, ArtifactCollectionDocument{Data: []ArtifactData{}})
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "get entry for artifacts failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list artifacts")
		return
	}
	filters.EntryRevisionID = &revision.ID
	artifacts, err := s.database.Artifacts.List(r.Context(), filters)
	if err != nil {
		slog.ErrorContext(r.Context(), "list entry artifacts failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list artifacts")
		return
	}
	data, links, meta, err := s.artifactListPage(r, artifacts, page)
	if err != nil {
		slog.ErrorContext(r.Context(), "build artifact response failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list artifacts")
		return
	}
	writeJSON(w, http.StatusOK, ArtifactCollectionDocument{Data: data, Links: links, Meta: meta})
}

func (s *Server) ListModelArtifacts(
	w http.ResponseWriter,
	r *http.Request,
	entryID, modelID string,
	params ListModelArtifactsParams,
) {
	filters, page, err := modelArtifactFiltersFromParams(params)
	if err != nil {
		writeListParamsError(w, err, "invalid artifact filters")
		return
	}
	revision, err := s.activeModelRevision(r.Context(), entryID, modelID)
	if errors.Is(err, db.ErrModelRevisionNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "model not found")
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "get model for artifacts failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list model artifacts")
		return
	}
	filters.ModelRevisionID = &revision.ID
	artifacts, err := s.database.Artifacts.List(r.Context(), filters)
	if err != nil {
		slog.ErrorContext(r.Context(), "list model artifacts failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list model artifacts")
		return
	}
	runs, err := s.database.Runs.List(r.Context(), db.RunFilters{ModelRevisionID: &revision.ID})
	if err != nil {
		slog.ErrorContext(r.Context(), "list model runs failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list model artifacts")
		return
	}
	links, err := s.database.Runs.ListArtifactLinks(r.Context(), revision.ID)
	if err != nil {
		slog.ErrorContext(r.Context(), "list model run artifact links failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list model artifacts")
		return
	}
	artifactData, pageLinks, pageMeta, err := s.artifactListPage(r, artifacts, page)
	if err != nil {
		slog.ErrorContext(r.Context(), "build artifact response failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list model artifacts")
		return
	}
	runItems := make([]Run, 0, len(runs))
	for _, run := range runs {
		runItems = append(runItems, runFromModel(run))
	}
	relationItems := make([]RunArtifact, 0, len(links))
	for _, link := range links {
		relationItems = append(relationItems, runArtifactFromLink(link))
	}
	meta := ModelArtifactCollectionMeta{
		Runs:      runItems,
		Relations: relationItems,
	}
	if pageMeta != nil {
		meta.NextCursor = &pageMeta.NextCursor
	}
	writeJSON(w, http.StatusOK, ModelArtifactCollectionDocument{
		Data:  artifactData,
		Links: pageLinks,
		Meta:  meta,
	})
}

// artifactListPage trims artifacts to the page and builds their response items, plus
// the next page's links when another page exists.
func (s *Server) artifactListPage(
	r *http.Request,
	artifacts []domainmodels.Artifact,
	page listPage,
) ([]ArtifactData, *CollectionLinks, *CursorPageMeta, error) {
	artifacts, hasNextPage := trimToPage(artifacts, page)
	items, err := artifactAttributesFromModels(artifacts)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("build artifact attributes: %w", err)
	}
	data := make([]ArtifactData, 0, len(items))
	for _, item := range items {
		data = append(data, ArtifactData{
			Type:       jsonAPITypeArtifacts,
			Id:         item.Id,
			Attributes: item,
		})
	}
	links, meta, err := nextPageLinksAfter(s, r, artifacts, hasNextPage, func(last domainmodels.Artifact) listCursor {
		return listCursor{Kind: listCursorKindArtifacts, CreatedAt: last.CreatedAt, ID: last.ID}
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("build artifact list links: %w", err)
	}
	return data, links, meta, nil
}

func (s *Server) createArtifact(
	ctx context.Context,
	req CreateArtifactRequest,
	createdBy uuid.UUID,
	now time.Time,
) (*domainmodels.Artifact, error) {
	if req.Id == uuid.Nil {
		return nil, invalidRequest("artifact id is required")
	}
	artifact := artifactFromRequest(req)
	if artifact.Name == "" {
		return nil, invalidRequest("artifact name is required")
	}
	// In log-only mode a request without a type still reaches here and is stored as other.
	artifactType, err := artifactTypeFromRequest(req.Type)
	if err != nil {
		return nil, fmt.Errorf("validate artifact %s: %w", req.Id, err)
	}
	artifact.Type = artifactType
	artifact.CreatedBy = createdBy
	artifact.CreatedAt = now
	created, err := s.database.Artifacts.Create(ctx, artifact)
	if err != nil {
		return nil, fmt.Errorf("create artifact: %w", err)
	}
	return created, nil
}

// artifactFromRequest maps an artifact request without checking it, so schema checks
// and createArtifact see the same values. A missing type stays empty so the schema
// check can report it; createArtifact applies the default.
func artifactFromRequest(req CreateArtifactRequest) domainmodels.Artifact {
	metadata := map[string]any{}
	if req.Metadata != nil {
		metadata = *req.Metadata
	}
	var artifactType domainmodels.ArtifactType
	if req.Type != nil {
		artifactType = domainmodels.ArtifactType(*req.Type)
	}
	return domainmodels.Artifact{
		ID: req.Id, Name: strings.TrimSpace(req.Name), Level: domainmodels.ArtifactLevel(req.Level),
		Type: artifactType,
		URI:  trimmedStringPtr(req.Uri), SHA256: trimmedStringPtr(req.Sha256),
		Format: trimmedStringPtr(req.Format), SizeBytes: req.SizeBytes, Metadata: metadata,
	}
}

func (s *Server) createMetric(ctx context.Context, req CreateMetricRequest, now time.Time) (*domainmodels.Metric, error) {
	if req.Id == uuid.Nil {
		return nil, invalidRequest("metric id is required")
	}
	metric := metricFromRequest(req)
	if metric.Key == "" {
		return nil, invalidRequest("metric key is required")
	}
	if req.Value == nil {
		return nil, invalidRequest("metric value is required")
	}
	metric.CreatedAt = now
	created, err := s.database.Metrics.Create(ctx, metric)
	if isForeignKeyViolation(err, "metrics_run_id_fkey") {
		return nil, invalidRequest("metric run_id must name a run of the same model revision")
	}
	if err != nil {
		return nil, fmt.Errorf("create metric: %w", err)
	}
	return created, nil
}

// metricFromRequest maps a metric request without checking it, so schema checks and
// createMetric see the same values. A missing value maps to 0; callers check presence.
func metricFromRequest(req CreateMetricRequest) domainmodels.Metric {
	metric := domainmodels.Metric{
		ID:              req.Id,
		Key:             metricKeyFromRequest(string(req.Key)),
		SoftwareName:    trimmedStringPtr(req.SoftwareName),
		SoftwareVersion: trimmedStringPtr(req.SoftwareVersion),
		RunID:           req.RunId,
	}
	if req.Value != nil {
		metric.Value = *req.Value
	}
	return metric
}

func (s *Server) createRun(
	ctx context.Context,
	req CreateRunRequest,
	createdBy uuid.UUID,
	now time.Time,
) (*domainmodels.Run, error) {
	if req.Id == uuid.Nil {
		return nil, invalidRequest("run id is required")
	}
	run := runFromRequest(req)
	if run.Name == "" {
		return nil, invalidRequest("run name is required")
	}
	run.CreatedBy = createdBy
	run.CreatedAt = now
	run.UpdatedAt = now
	created, err := s.database.Runs.Create(ctx, run)
	if err != nil {
		return nil, fmt.Errorf("create run: %w", err)
	}
	return created, nil
}

func metricKeyFromRequest(key string) domainmodels.MetricKey {
	return domainmodels.MetricKey(strings.TrimSpace(key))
}

// runFromRequest maps a run request without checking it, so schema checks and
// createRun see the same values.
func runFromRequest(req CreateRunRequest) domainmodels.Run {
	parameters := map[string]any{}
	if req.Parameters != nil {
		parameters = *req.Parameters
	}
	metadata := map[string]any{}
	if req.Metadata != nil {
		metadata = *req.Metadata
	}
	return domainmodels.Run{
		ID: req.Id, Name: strings.TrimSpace(req.Name), SoftwareName: trimmedStringPtr(req.SoftwareName),
		SoftwareVersion: trimmedStringPtr(req.SoftwareVersion), Command: trimmedStringPtr(req.Command),
		Parameters: parameters, Metadata: metadata, StartedAt: req.StartedAt, FinishedAt: req.FinishedAt,
	}
}

func (s *Server) attachArtifactToRun(ctx context.Context, runID uuid.UUID, req CreateRunArtifactRequest) error {
	if req.ArtifactId == uuid.Nil {
		return invalidRequest("run artifact artifact_id is required")
	}
	if req.Direction == "" {
		return invalidRequest("run artifact direction is required")
	}
	direction := domainmodels.RunArtifactDirection(req.Direction)
	if err := direction.Validate(); err != nil {
		return invalidRequest("run artifact direction: %v", err)
	}
	if err := s.database.Runs.AttachArtifact(ctx, runID, req.ArtifactId, direction); err != nil {
		return fmt.Errorf("attach artifact to run: %w", err)
	}
	return nil
}

func (s *Server) saveProteinSequencesIfFASTA(
	ctx context.Context,
	entryRevisionID uuid.UUID,
	artifact domainmodels.Artifact,
) error {
	if !artifact.IsFASTA() {
		return nil
	}
	records, err := artifact.FASTARecords()
	if err != nil {
		return fmt.Errorf("read artifact FASTA records: %w", err)
	}
	if err := s.database.ProteinSequences.Create(ctx, entryRevisionID, artifact.ID, records); err != nil {
		return fmt.Errorf("save artifact protein sequences: %w", err)
	}
	return nil
}

func modelCollectionDocumentFromAttributes(models []ModelAttributes) ModelCollectionDocument {
	items := make([]ModelData, 0, len(models))
	for _, item := range models {
		items = append(items, ModelData{
			Type:       jsonAPITypeModels,
			Id:         item.Id,
			Attributes: item,
		})
	}
	return ModelCollectionDocument{Data: items}
}

func createModelRevisionAttributesFromRevision(revision domainmodels.ModelRevision) CreateModelRevisionAttributes {
	return CreateModelRevisionAttributes{
		BaseRevisionId: revision.ParentRevisionID,
		EntryId:        revision.EntryID,
		IdempotencyKey: revision.IdempotencyKey,
		ModelId:        revision.ModelID,
		RevisionId:     revision.ID,
		State:          RevisionState(revision.State),
	}
}

func (s *Server) modelAttributesFromRevisions(
	ctx context.Context,
	revisions []domainmodels.ModelRevision,
) ([]ModelAttributes, error) {
	revisionIDs := make([]uuid.UUID, 0, len(revisions))
	for _, revision := range revisions {
		revisionIDs = append(revisionIDs, revision.ID)
	}
	metricsByRevision, err := s.database.Metrics.ListByModelRevisionIDs(ctx, revisionIDs)
	if err != nil {
		return nil, fmt.Errorf("list model metrics: %w", err)
	}

	items := make([]ModelAttributes, 0, len(revisions))
	for _, revision := range revisions {
		item, err := modelAttributesFromRevision(revision, metricsByRevision[revision.ID])
		if err != nil {
			return nil, fmt.Errorf("build model response: %w", err)
		}
		items = append(items, item)
	}
	return items, nil
}

// entryInfoAttributesFromRevision builds an entry's info from one of its revisions.
// registryEntries maps upper-case PDB IDs to the registry entries that hold them, as
// registryEntriesOfSuccessors returns it, so the archive status can name each successor's entry.
func entryInfoAttributesFromRevision(
	revision domainmodels.EntryRevision,
	registryEntries map[string]string,
) (EntryInfoAttributes, error) {
	properties, err := entryPropertiesFromModel(revision.Metadata)
	if err != nil {
		return EntryInfoAttributes{}, fmt.Errorf("build entry fields response: %w", err)
	}
	archiveStatus, err := entryArchiveStatusFromModel(revision.Metadata.ArchiveStatus, registryEntries)
	if err != nil {
		return EntryInfoAttributes{}, fmt.Errorf("build entry archive status response: %w", err)
	}
	return EntryInfoAttributes{Id: revision.EntryID, CreatedBy: revision.CreatedBy, Title: revision.Title,
		ThumbnailImageUrl: revision.ThumbnailImageURL, RevisionNumber: revision.RevisionNumber, ExternalRefs: properties.ExternalRefs,
		Details: properties.Details, Resolution: properties.Resolution, Method: properties.Method,
		SpaceGroup: properties.SpaceGroup, Crystallography: properties.Crystallography,
		Ligands: properties.Ligands, Cofactors: properties.Cofactors, RelatedDatasets: properties.RelatedDatasets,
		ArchiveStatus: archiveStatus,
		PublishedAt:   revision.PublishedAt, CreatedAt: revision.CreatedAt, UpdatedAt: revision.UpdatedAt,
		ArchiveAnnotations: entryArchiveAnnotationsFromModel(revision.Metadata.ArchiveAnnotations)}, nil
}

func modelAttributesFromRevision(revision domainmodels.ModelRevision, metrics []domainmodels.Metric) (ModelAttributes, error) {
	metadata, err := modelMetadataForResponse(revision.Metadata)
	if err != nil {
		return ModelAttributes{}, fmt.Errorf("build model metadata response: %w", err)
	}
	return ModelAttributes{Id: revision.ModelID, EntryId: revision.EntryID, CreatedBy: revision.CreatedBy,
		Title: revision.Title, ThumbnailImageUrl: revision.ThumbnailImageURL,
		IdempotencyKey: revision.IdempotencyKey, Metadata: metadata, RevisionNumber: revision.RevisionNumber,
		PrimaryArtifactId: revision.PrimaryArtifactID, PublishedAt: revision.PublishedAt,
		CreatedAt: revision.CreatedAt, UpdatedAt: revision.UpdatedAt, Metrics: metricsFromModels(metrics)}, nil
}

func artifactAttributesFromModels(artifacts []domainmodels.Artifact) ([]ArtifactAttributes, error) {
	items := make([]ArtifactAttributes, 0, len(artifacts))
	for _, artifact := range artifacts {
		item, err := artifactAttributesFromModel(artifact)
		if err != nil {
			return nil, fmt.Errorf("build artifact response: %w", err)
		}
		items = append(items, item)
	}
	return items, nil
}

func artifactAttributesFromModel(artifact domainmodels.Artifact) (ArtifactAttributes, error) {
	metadata, err := metadataFromValue(artifact.Metadata)
	if err != nil {
		return ArtifactAttributes{}, fmt.Errorf("build artifact metadata response: %w", err)
	}
	return ArtifactAttributes{Id: artifact.ID, Name: artifact.Name, Level: ArtifactLevel(artifact.Level), Type: ArtifactType(artifact.Type), Uri: artifact.URI,
		Sha256: artifact.SHA256, Format: artifact.Format, SizeBytes: artifact.SizeBytes, Metadata: metadata,
		CreatedBy: artifact.CreatedBy, CreatedAt: artifact.CreatedAt, Checksum: artifactChecksumFromModel(artifact.Checksum)}, nil
}

func artifactChecksumFromModel(checksum domainmodels.ArtifactChecksum) ArtifactChecksum {
	return ArtifactChecksum{Status: ArtifactChecksumStatus(checksum.Status), Sha256: checksum.SHA256,
		SizeBytes: checksum.SizeBytes, StoredUri: checksum.StoredURI,
		CopyStatus: (*ArtifactChecksumCopyStatus)(checksum.CopyStatus), CheckedAt: checksum.CheckedAt}
}

type artifactAttachmentScope string

const (
	artifactAttachmentScopeEntry artifactAttachmentScope = "entry"
	artifactAttachmentScopeModel artifactAttachmentScope = "model"
)

func artifactTypeFromRequest(requested *ArtifactType) (domainmodels.ArtifactType, error) {
	if requested == nil {
		return domainmodels.ArtifactTypeOther, nil
	}
	typeValue := domainmodels.ArtifactType(*requested)
	if err := typeValue.Validate(); err != nil {
		return "", invalidRequest("unsupported artifact type %q", *requested)
	}
	return typeValue, nil
}

func validateArtifactRequests(requests *[]CreateArtifactRequest, scope artifactAttachmentScope) error {
	if requests == nil {
		return nil
	}
	counts := make(map[domainmodels.ArtifactType]int)
	for _, request := range *requests {
		artifactType, err := artifactTypeFromRequest(request.Type)
		if err != nil {
			return fmt.Errorf("validate artifact %s: %w", request.Id, err)
		}
		if scope == artifactAttachmentScopeEntry &&
			artifactType != domainmodels.ArtifactTypeFASTA &&
			artifactType != domainmodels.ArtifactTypeOther {
			return invalidRequest("artifact type %q cannot be attached to an entry revision", artifactType)
		}
		if scope == artifactAttachmentScopeModel && artifactType == domainmodels.ArtifactTypeFASTA {
			return invalidRequest("artifact type %q cannot be attached to a model revision", artifactType)
		}
		if artifactType == domainmodels.ArtifactTypeFASTA &&
			(request.Format == nil || strings.TrimSpace(*request.Format) != "fasta") {
			return invalidRequest("artifact type %q requires FASTA format", artifactType)
		}
		counts[artifactType]++
	}

	uniqueTypes := []domainmodels.ArtifactType{domainmodels.ArtifactTypeModel}
	if scope == artifactAttachmentScopeEntry {
		uniqueTypes = []domainmodels.ArtifactType{domainmodels.ArtifactTypeFASTA}
	} else {
		uniqueTypes = append(uniqueTypes, domainmodels.ArtifactTypeStructureFactors)
	}
	for _, artifactType := range uniqueTypes {
		if counts[artifactType] > 1 {
			return invalidRequest("only one artifact of type %q can be attached to a %s revision", artifactType, scope)
		}
	}
	return nil
}

func metricsFromModels(metrics []domainmodels.Metric) []Metric {
	items := make([]Metric, 0, len(metrics))
	for _, metric := range metrics {
		items = append(items, Metric{
			Id: metric.ID, Key: MetricKey(metric.Key), Value: metric.Value,
			SoftwareName: metric.SoftwareName, SoftwareVersion: metric.SoftwareVersion, RunId: metric.RunID,
			CreatedAt: metric.CreatedAt,
		})
	}
	return items
}

func residueDataFromModels(residues []domainmodels.ResidueData) []ResidueData {
	items := make([]ResidueData, 0, len(residues))
	for _, residue := range residues {
		items = append(items, ResidueData{
			LabelAsymId:     residue.LabelAsymID,
			LabelSeqId:      residue.LabelSeqID,
			LabelCompId:     trimmedStringValuePtr(residue.LabelCompID),
			AuthAsymId:      residue.AuthAsymID,
			AuthSeqId:       residue.AuthSeqID,
			PdbxPdbInsCode:  residue.PDBxPDBInsCode,
			LabelAltId:      residue.LabelAltID,
			UniprotPosition: residue.UniProtPosition,
			Rscc:            residue.RSCC,
			BIso:            residue.BIso,
			Occupancy:       residue.Occupancy,
			ConformerCount:  residue.ConformerCount,
			Rmsf:            residue.RMSF,
		})
	}
	return items
}

func runFromModel(run domainmodels.Run) Run {
	return Run{Id: run.ID, Name: run.Name, SoftwareName: run.SoftwareName, SoftwareVersion: run.SoftwareVersion,
		Command: run.Command, Parameters: mapFromNil(run.Parameters), Metadata: mapFromNil(run.Metadata),
		StartedAt: run.StartedAt, FinishedAt: run.FinishedAt, CreatedBy: run.CreatedBy,
		CreatedAt: run.CreatedAt, UpdatedAt: run.UpdatedAt}
}

func runArtifactFromLink(link db.RunArtifactLink) RunArtifact {
	return RunArtifact{RunId: link.RunID, ArtifactId: link.ArtifactID, Direction: RunArtifactDirection(link.Direction)}
}

func proteinSequencesFromModels(sequences []domainmodels.ProteinSequence) []ProteinSequence {
	items := make([]ProteinSequence, 0, len(sequences))
	for _, sequence := range sequences {
		items = append(items, proteinSequenceFromModel(sequence))
	}
	return items
}

func proteinSequenceFromModel(sequence domainmodels.ProteinSequence) ProteinSequence {
	return ProteinSequence{Id: sequence.ID, SourceArtifactId: sequence.SourceArtifactID,
		RecordIndex: sequence.RecordIndex, Header: sequence.Header, Sequence: sequence.Sequence,
		CreatedAt: sequence.CreatedAt}
}

func polymerEntitiesFromModels(entities []domainmodels.PolymerEntity) []PolymerEntity {
	items := make([]PolymerEntity, 0, len(entities))
	for _, entity := range entities {
		sourceOrganisms := make([]PolymerEntityOrganism, 0, len(entity.Metadata.SourceOrganisms))
		for _, organism := range entity.Metadata.SourceOrganisms {
			sourceOrganisms = append(sourceOrganisms, PolymerEntityOrganism{
				ScientificName: organism.ScientificName,
				NcbiTaxonomyId: organism.NCBITaxonomyID,
			})
		}

		uniProtMappings := make([]PolymerEntityUniProtMapping, 0, len(entity.Metadata.UniProtMappings))
		for _, mapping := range entity.Metadata.UniProtMappings {
			uniProtMappings = append(uniProtMappings, PolymerEntityUniProtMapping{
				Accession:  mapping.Accession,
				Source:     PolymerEntityUniProtMappingSource(mapping.Source),
				UnpRelease: mapping.UniProtRelease,
			})
		}

		mutations := entity.Metadata.Mutations
		if mutations == nil {
			mutations = []string{}
		}

		item := PolymerEntity{
			Id:              entity.ID,
			LabelEntityId:   entity.Metadata.LabelEntityID,
			Description:     entity.Metadata.Description,
			SourceOrganisms: sourceOrganisms,
			Construct:       entity.Metadata.Construct,
			Mutations:       mutations,
			MutationsRaw:    entity.Metadata.MutationsRaw,
			MutationsStatus: mutationsStatusFromModel(entity.Metadata.MutationsStatus),
			UniprotMappings: uniProtMappings,
			CreatedAt:       entity.CreatedAt,
		}
		if len(entity.Metadata.HostOrganisms) > 0 {
			hostOrganisms := make([]PolymerEntityOrganism, 0, len(entity.Metadata.HostOrganisms))
			for _, organism := range entity.Metadata.HostOrganisms {
				hostOrganisms = append(hostOrganisms, PolymerEntityOrganism{
					ScientificName: organism.ScientificName,
					NcbiTaxonomyId: organism.NCBITaxonomyID,
				})
			}
			item.HostOrganisms = &hostOrganisms
		}
		if len(entity.Metadata.TaxonomyLineageIDs) > 0 {
			item.TaxonomyLineageIds = new(slices.Clone(entity.Metadata.TaxonomyLineageIDs))
		}
		if len(entity.Metadata.PfamDomains) > 0 {
			pfamDomains := make([]PolymerEntityPfamDomain, 0, len(entity.Metadata.PfamDomains))
			for _, domain := range entity.Metadata.PfamDomains {
				pfamDomains = append(pfamDomains, PolymerEntityPfamDomain{
					Accession: domain.Accession,
					Name:      optionalText(domain.Name),
				})
			}
			item.PfamDomains = &pfamDomains
		}
		if len(entity.Metadata.EnzymeClasses) > 0 {
			item.EnzymeClasses = new(slices.Clone(entity.Metadata.EnzymeClasses))
		}
		items = append(items, item)
	}
	return items
}

// entryArchiveAnnotationsFromModel converts an entry's archive annotations for a response.
func entryArchiveAnnotationsFromModel(annotations *domainmodels.EntryArchiveAnnotations) *EntryArchiveAnnotations {
	if annotations == nil {
		return nil
	}
	return &EntryArchiveAnnotations{
		ReleaseDate:        annotations.ReleaseDate,
		Classification:     annotations.Classification,
		MolecularWeightKda: annotations.MolecularWeightKDa,
		PolymerEntityTypes: annotations.PolymerEntityTypes,
		OligomericState:    annotations.OligomericState,
	}
}

// depositorPolymerEntitiesFromModels returns the typed values as the request sent them, so an
// edit form can start from them. The list is never null.
func depositorPolymerEntitiesFromModels(entities []domainmodels.DepositorPolymerEntity) DepositorPolymerEntities {
	result := make(DepositorPolymerEntities, 0, len(entities))
	for _, entity := range entities {
		item := DepositorPolymerEntity{
			LabelEntityId: entity.LabelEntityID,
			Construct:     entity.Construct,
		}
		if len(entity.Mutations) > 0 {
			item.Mutations = new(slices.Clone(entity.Mutations))
		}
		if len(entity.SourceOrganisms) > 0 {
			organisms := make([]PolymerEntityOrganism, 0, len(entity.SourceOrganisms))
			for _, organism := range entity.SourceOrganisms {
				organisms = append(organisms, PolymerEntityOrganism{
					ScientificName: organism.ScientificName,
					NcbiTaxonomyId: organism.NCBITaxonomyID,
				})
			}
			item.SourceOrganisms = &organisms
		}
		result = append(result, item)
	}
	return result
}

func mutationsStatusFromModel(status *domainmodels.MutationsStatus) *PolymerEntityMutationsStatus {
	if status == nil {
		return nil
	}
	return new(PolymerEntityMutationsStatus(*status))
}

func metadataFromValue(value any) (map[string]interface{}, error) {
	if value == nil {
		return map[string]interface{}{}, nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("marshal metadata: %w", err)
	}
	metadata := map[string]interface{}{}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return nil, fmt.Errorf("unmarshal metadata: %w", err)
	}
	return metadata, nil
}

func modelMetadataForResponse(metadata domainmodels.ModelMetadata) (map[string]interface{}, error) {
	metadata.ResidueData = nil
	return metadataFromValue(metadata)
}

func mapFromNil(value map[string]any) map[string]interface{} {
	if value == nil {
		return map[string]interface{}{}
	}
	return value
}

func entryFiltersFromParams(params ListEntriesParams) (db.EntryRevisionFilters, listPage, error) {
	page, err := listPageFromParams(params.Limit, params.Offset, params.Cursor, listCursorKindEntries)
	if err != nil {
		return db.EntryRevisionFilters{}, listPage{}, fmt.Errorf("entry list page: %w", err)
	}
	filters := db.EntryRevisionFilters{Limit: page.fetchLimit(), Offset: page.Offset, After: page.after()}
	if params.Query != nil {
		filters.Query = boundedString(strings.TrimSpace(*params.Query), maxEntrySearchQueryLength)
	}
	if params.PdbId != nil {
		filters.EntryOrModelPDBIDs = boundedSearchFilterValues(*params.PdbId)
	}
	if !includesObsolete(params.IncludeObsolete) {
		// A pdb_id value or the whole query names an entry by PDB ID, so the list keeps it.
		named := slices.Clone(filters.EntryOrModelPDBIDs)
		if filters.Query != "" {
			named = append(named, filters.Query)
		}
		filters.ExcludeRemovedEntries = &db.RemovedEntryExclusion{NamedPDBIDs: named}
	}
	return filters, page, nil
}

// includesObsolete reads include_obsolete of the entry and model lists: only true brings back
// the entries the PDB removed from its archive.
func includesObsolete(value *bool) bool {
	return value != nil && *value
}

func modelFiltersFromParams(params ListModelsAcrossEntriesParams) (db.ModelRevisionFilters, listPage, error) {
	page, err := listPageFromParams(params.Limit, params.Offset, params.Cursor, listCursorKindModels)
	if err != nil {
		return db.ModelRevisionFilters{}, listPage{}, fmt.Errorf("model list page: %w", err)
	}
	filters := db.ModelRevisionFilters{Limit: page.fetchLimit(), Offset: page.Offset, After: page.after()}
	return filters, page, nil
}

func proteinSequenceFromSearchQuery(value string) (string, bool) {
	normalized := strings.ToUpper(strings.Join(strings.Fields(value), ""))
	if len(normalized) < minProteinSequenceQueryLength {
		return "", false
	}
	for _, symbol := range normalized {
		if !strings.ContainsRune(proteinSequenceAlphabet, symbol) {
			return "", false
		}
	}
	return normalized, true
}

func artifactFiltersFromParams(params ListArtifactsParams) (db.ArtifactFilters, listPage, error) {
	page, err := listPageFromParams(params.Limit, params.Offset, params.Cursor, listCursorKindArtifacts)
	if err != nil {
		return db.ArtifactFilters{}, listPage{}, fmt.Errorf("artifact list page: %w", err)
	}
	return artifactPageFilters(page, params.Levels), page, nil
}

func modelArtifactFiltersFromParams(params ListModelArtifactsParams) (db.ArtifactFilters, listPage, error) {
	page, err := listPageFromParams(params.Limit, params.Offset, params.Cursor, listCursorKindArtifacts)
	if err != nil {
		return db.ArtifactFilters{}, listPage{}, fmt.Errorf("model artifact list page: %w", err)
	}
	return artifactPageFilters(page, params.Levels), page, nil
}

func artifactPageFilters(page listPage, levels *[]ArtifactLevel) db.ArtifactFilters {
	filters := db.ArtifactFilters{Limit: page.fetchLimit(), Offset: page.Offset, After: page.after()}
	if levels != nil {
		filters.Levels = boundedArtifactLevels(*levels)
	}
	return filters
}

func (s *Server) activeEntryRevision(ctx context.Context, entryID string) (*domainmodels.EntryRevision, error) {
	activeState := domainmodels.RevisionStateActive
	activeEntry := domainmodels.EntryStateActive
	revision, err := s.database.Entries.Get(ctx, db.EntryRevisionFilters{
		EntryID: &entryID, State: &activeState, EntryState: &activeEntry,
	})
	if err != nil {
		return nil, fmt.Errorf("get active entry revision: %w", err)
	}
	return revision, nil
}

// entryArchiveStatus returns an entry's archive status for a response, with the registry entry of
// each successor the registry holds, or nil while the archive still serves the entry.
func (s *Server) entryArchiveStatus(
	ctx context.Context,
	status *domainmodels.EntryArchiveStatus,
) (*EntryArchiveStatus, error) {
	registryEntries, err := s.registryEntriesOfSuccessors(ctx, []*domainmodels.EntryArchiveStatus{status})
	if err != nil {
		return nil, fmt.Errorf("read successors of entry: %w", err)
	}
	return entryArchiveStatusFromModel(status, registryEntries)
}

// registryEntriesOfSuccessors maps the upper-case PDB ID of every successor the archive statuses
// name to the active registry entry that holds it. It reads the registry once for all of them,
// and not at all when no status names a successor (nil statuses are entries the archive still
// serves).
func (s *Server) registryEntriesOfSuccessors(
	ctx context.Context,
	statuses []*domainmodels.EntryArchiveStatus,
) (map[string]string, error) {
	var successorPDBIDs []string
	for _, status := range statuses {
		if status != nil {
			successorPDBIDs = append(successorPDBIDs, status.SupersededBy...)
		}
	}
	if len(successorPDBIDs) == 0 {
		return nil, nil
	}
	successors, err := s.database.Entries.List(ctx, db.EntryRevisionFilters{
		PDBIDs:     successorPDBIDs,
		State:      new(domainmodels.RevisionStateActive),
		EntryState: new(domainmodels.EntryStateActive),
	})
	if err != nil {
		return nil, fmt.Errorf("list successor entries: %w", err)
	}
	registryEntries := make(map[string]string, len(successors))
	for _, successor := range successors {
		pdbID := strings.ToUpper(strings.TrimSpace(successor.Metadata.ExternalRefs[domainmodels.EntrySourcePDB]))
		registryEntries[pdbID] = successor.EntryID
	}
	return registryEntries, nil
}

// archiveStatusesOf returns the archive status of each revision, nil where the archive still
// serves the entry.
func archiveStatusesOf(revisions []domainmodels.EntryRevision) []*domainmodels.EntryArchiveStatus {
	statuses := make([]*domainmodels.EntryArchiveStatus, 0, len(revisions))
	for _, revision := range revisions {
		statuses = append(statuses, revision.Metadata.ArchiveStatus)
	}
	return statuses
}

// entryArchiveStatusFromModel converts an entry's archive status. registryEntries maps upper-case
// PDB IDs to the registry entries that hold them.
func entryArchiveStatusFromModel(
	status *domainmodels.EntryArchiveStatus,
	registryEntries map[string]string,
) (*EntryArchiveStatus, error) {
	if status == nil {
		return nil, nil
	}
	var state EntryArchiveStatusState
	switch status.State {
	case domainmodels.EntryArchiveStateObsolete:
		state = EntryArchiveStatusStateObsolete
	case domainmodels.EntryArchiveStateWithdrawn:
		state = EntryArchiveStatusStateWithdrawn
	case domainmodels.EntryArchiveStateRemoved:
		state = EntryArchiveStatusStateRemoved
	case domainmodels.EntryArchiveStateTransferred:
		state = EntryArchiveStatusStateTransferred
	default:
		return nil, fmt.Errorf("unknown entry archive state: %s", status.State)
	}
	successors := make([]EntrySuccessor, 0, len(status.SupersededBy))
	for _, pdbID := range status.SupersededBy {
		successor := EntrySuccessor{PdbId: pdbID}
		if entryID, ok := registryEntries[strings.ToUpper(pdbID)]; ok {
			successor.EntryId = new(entryID)
		}
		successors = append(successors, successor)
	}
	return &EntryArchiveStatus{
		State:        state,
		ObsoletedAt:  status.ObsoletedAt,
		SupersededBy: successors,
	}, nil
}

func (s *Server) activeModelRevision(
	ctx context.Context,
	entryID, modelID string,
) (*domainmodels.ModelRevision, error) {
	if _, err := s.activeEntryRevision(ctx, entryID); errors.Is(err, db.ErrEntryRevisionNotFound) {
		return nil, db.ErrModelRevisionNotFound
	} else if err != nil {
		return nil, fmt.Errorf("get active entry for model: %w", err)
	}
	activeState := domainmodels.RevisionStateActive
	activeModel := domainmodels.ModelStateActive
	revision, err := s.database.Models.Get(ctx, db.ModelRevisionFilters{
		EntryID: &entryID, ModelID: &modelID, State: &activeState, ModelState: &activeModel,
	})
	if err != nil {
		return nil, fmt.Errorf("get active model revision: %w", err)
	}
	return revision, nil
}

func entryMetadataFromAPIFields(fields any) (domainmodels.EntryMetadata, error) {
	data, err := json.Marshal(fields)
	if err != nil {
		return domainmodels.EntryMetadata{}, invalidPayloadRequest("encode entry fields", err)
	}
	var result domainmodels.EntryMetadata
	if err := json.Unmarshal(data, &result); err != nil {
		return domainmodels.EntryMetadata{}, invalidPayloadRequest("decode entry fields", err)
	}
	result.RelatedDatasets = domainmodels.NormalizeRelatedDatasets(result.RelatedDatasets)
	return result, nil
}

func entryPropertiesFromModel(metadata domainmodels.EntryMetadata) (EntryProperties, error) {
	data, err := json.Marshal(metadata)
	if err != nil {
		return EntryProperties{}, fmt.Errorf("marshal entry fields: %w", err)
	}
	var result EntryProperties
	if err := json.Unmarshal(data, &result); err != nil {
		return EntryProperties{}, fmt.Errorf("unmarshal entry fields: %w", err)
	}
	return result, nil
}

func modelMetadataFromRequest(metadata *map[string]interface{}) (domainmodels.ModelMetadata, error) {
	if metadata == nil {
		return domainmodels.ModelMetadata{}, nil
	}
	var result domainmodels.ModelMetadata
	if err := decodeMetadataRequest(*metadata, &result); err != nil {
		return domainmodels.ModelMetadata{}, invalidPayloadRequest("decode model metadata", err)
	}
	result.RelatedEntries = domainmodels.NormalizeRelatedEntries(result.RelatedEntries)
	return result, nil
}

func decodeMetadataRequest(metadata map[string]interface{}, dest any) error {
	data, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("marshal metadata: %w", err)
	}
	if err := json.Unmarshal(data, dest); err != nil {
		return fmt.Errorf("unmarshal metadata: %w", err)
	}
	return nil
}

func trimmedStringPtr(value *string) *string {
	if value == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func trimmedStringValuePtr(value string) *string {
	return trimmedStringPtr(&value)
}

func modelRevisionIdempotencyKeyFromCreateModelData(data CreateModelData) *string {
	return trimmedStringPtr(data.IdempotencyKey)
}

func modelRevisionIdempotencyKeyFromChange(change ModelRevisionChange) *string {
	return trimmedStringPtr(change.IdempotencyKey)
}

func limitOrDefault(limit *int) *int {
	if limit == nil {
		return ptr(defaultListLimit)
	}
	return ptr(min(*limit, maxListLimit))
}

func boundedSearchFilterValues(values []string) []string {
	valueCount := min(len(values), maxListFilterValues)
	bounded := make([]string, 0, valueCount)
	for _, value := range values[:valueCount] {
		bounded = append(bounded, boundedString(strings.TrimSpace(value), maxEntryPDBIDLength))
	}
	return bounded
}

func boundedArtifactLevels(values []ArtifactLevel) []domainmodels.ArtifactLevel {
	valueCount := min(len(values), maxListFilterValues)
	bounded := make([]domainmodels.ArtifactLevel, 0, valueCount)
	for _, value := range values[:valueCount] {
		bounded = append(bounded, domainmodels.ArtifactLevel(value))
	}
	return bounded
}

func boundedString(value string, maxLength int) string {
	runeCount := 0
	for index := range value {
		if runeCount == maxLength {
			return value[:index]
		}
		runeCount++
	}
	return value
}

func ptr[T any](value T) *T { return &value }

type createEntryRevisionPayload struct {
	Request     CreateEntryRevisionRequest
	EntryFields map[string]json.RawMessage
	// RawBody is the whole body as plain JSON values, for requestKeyErrors.
	RawBody any
}

type rawCreateEntryRevisionPayload struct {
	Entry map[string]json.RawMessage `json:"entry"`
}

func decodeCreateEntryRevisionPayload(r *http.Request) (createEntryRevisionPayload, error) {
	var request CreateEntryRevisionRequest
	data, rawBody, err := decodeRequestBody(r, &request)
	if err != nil {
		return createEntryRevisionPayload{}, fmt.Errorf("decode entry revision request: %w", err)
	}
	var raw rawCreateEntryRevisionPayload
	if err := json.Unmarshal(data, &raw); err != nil {
		return createEntryRevisionPayload{}, fmt.Errorf("decode entry revision field presence: %w", err)
	}
	return createEntryRevisionPayload{
		Request:     request,
		EntryFields: raw.Entry,
		RawBody:     rawBody,
	}, nil
}

type createModelRevisionPayload struct {
	Request     CreateModelRevisionRequest
	ModelFields map[string]json.RawMessage
	// RawBody is the whole body as plain JSON values, for requestKeyErrors.
	RawBody any
}

type rawCreateModelRevisionPayload struct {
	Model map[string]json.RawMessage `json:"model"`
}

func decodeCreateModelRevisionPayload(r *http.Request) (createModelRevisionPayload, error) {
	var request CreateModelRevisionRequest
	data, rawBody, err := decodeRequestBody(r, &request)
	if err != nil {
		return createModelRevisionPayload{}, fmt.Errorf("decode model revision request: %w", err)
	}
	var raw rawCreateModelRevisionPayload
	if err := json.Unmarshal(data, &raw); err != nil {
		return createModelRevisionPayload{}, fmt.Errorf("decode model revision field presence: %w", err)
	}
	return createModelRevisionPayload{Request: request, ModelFields: raw.Model, RawBody: rawBody}, nil
}

var entryRevisionFields = map[string]struct{}{
	"title": {}, "thumbnail_image_url": {}, "external_refs": {}, "details": {},
	"resolution": {}, "method": {}, "space_group": {}, "crystallography": {},
	"ligands": {}, "cofactors": {}, "related_datasets": {}, "change_summary": {}, "polymer_entities": {},
}

var modelRevisionFields = map[string]struct{}{
	"title": {}, "thumbnail_image_url": {}, "metadata": {},
	"idempotency_key": {}, "primary_artifact_id": {}, "artifacts": {}, "runs": {}, "metrics": {},
	"change_summary": {},
}

func validateRevisionFields(fields map[string]json.RawMessage, allowed map[string]struct{}) error {
	for field := range fields {
		if _, ok := allowed[field]; !ok {
			return invalidRequest("revision field %q is not allowed", field)
		}
	}
	return nil
}

func isJSONNull(value json.RawMessage) bool {
	return strings.TrimSpace(string(value)) == "null"
}

func invalidRequest(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errInvalidRequest, fmt.Sprintf(format, args...))
}

func invalidPayloadRequest(description string, err error) error {
	return fmt.Errorf("%s: %w", description, invalidRequest("%v", err))
}

func idInUse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errIDInUse, fmt.Sprintf(format, args...))
}

// modelRevisionMetricKeyIndex is the unique index on (model revision, metric key).
const modelRevisionMetricKeyIndex = "model_revision_metrics_revision_key_idx"

func isUniqueConstraint(err error, constraint string) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "23505" && pqErr.Constraint == constraint
}

func isStoredIDPrimaryKey(err error) bool {
	return slices.ContainsFunc(storedIDPrimaryKeys, func(constraint string) bool {
		return isUniqueConstraint(err, constraint)
	})
}

func isForeignKeyViolation(err error, constraint string) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "23503" && pqErr.Constraint == constraint
}

// checkViolation returns the database CHECK constraint err breaks (SQLSTATE 23514), if any.
func checkViolation(err error) (string, bool) {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23514" {
		return pqErr.Constraint, true
	}
	return "", false
}

func (s *Server) writeMutationError(ctx context.Context, w http.ResponseWriter, err error, action string) bool {
	var validationError *validation.Error
	var heldError *pdbReferenceHeldError
	violatedCheck, isCheckViolation := checkViolation(err)
	switch {
	case err == nil:
		return false
	case errors.Is(err, db.ErrEntryRevisionNotFound), errors.Is(err, db.ErrModelRevisionNotFound):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "entry or model not found")
	case errors.As(err, &validationError):
		writeFieldErrors(w, validationError.Fields)
	case errors.Is(err, errInvalidRequest):
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
	case errors.As(err, &heldError):
		writeErrorAt(w, http.StatusConflict, "CONFLICT", heldError.pointer, heldError.detail)
	case errors.Is(err, errPDBReferenceTaken):
		writeErrorAt(w, http.StatusConflict, "CONFLICT", pdbReferencePointer,
			"another entry already has this PDB ID; add your models to that entry instead")
	case errors.Is(err, errConflict), errors.Is(err, db.ErrEntryRevisionConflict), errors.Is(err, db.ErrModelRevisionConflict),
		isUniqueConstraint(err, "entry_revisions_active_pdb_ref_idx"):
		writeError(w, http.StatusConflict, "CONFLICT", "revision conflicts with the current active state")
	case isUniqueConstraint(err, modelRevisionMetricKeyIndex):
		writeError(w, http.StatusConflict, "CONFLICT", "a model revision can have only one metric per key")
	case errors.Is(err, errIDInUse):
		writeError(w, http.StatusConflict, "CONFLICT", err.Error())
	case isStoredIDPrimaryKey(err):
		writeError(w, http.StatusConflict, "CONFLICT",
			"an artifact, run or metric with this id is already stored and is not part of the revision this request changes; send a new id")
	case isCheckViolation:
		// The database rejected a value the request validators let through. The constraint does
		// not know which request field held it, so the error has no source pointer.
		writeError(w, http.StatusUnprocessableEntity, "CONSTRAINT_VIOLATION",
			"the change breaks the database check "+violatedCheck)
	default:
		slog.ErrorContext(ctx, action+" failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to "+action)
	}
	return true
}
