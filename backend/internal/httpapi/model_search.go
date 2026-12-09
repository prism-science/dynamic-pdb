package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/db"
	domainmodels "dynamic-pdb/backend/internal/models"
)

const (
	// maxModelSearchValues and maxModelSearchValueLength bound one list filter of the model
	// search, as openapi.yaml documents.
	maxModelSearchValues      = 20
	maxModelSearchValueLength = 100
	// fewModelSearchMatches is the most matches a search may count for its pages to collect every
	// match before ordering them; a search with more matches walks models in list order, where
	// matches are frequent enough to fill a page soon.
	fewModelSearchMatches = 2000
)

// ModelSearchPolicy configures the search filters of GET /v1/models.
type ModelSearchPolicy struct {
	// FiltersEnabled turns on the filters, the capped total, and the entry and review warnings in
	// each result. Off, a filter parameter gets 400 and the list answers as before.
	FiltersEnabled bool
	// ChainFiltersEnabled also turns on the protein chain filters, which read the coordinate-index
	// job's chains. Off, a chain parameter gets 400.
	ChainFiltersEnabled bool
	// ResidueFiltersEnabled also turns on the residue filters, which read the coordinate-index job's
	// conformer counts. Off, a residue parameter gets 400.
	ResidueFiltersEnabled bool
	// RelatedDatasetFiltersEnabled also turns on the related dataset filters
	// (has_related_datasets, related_dataset_relation). Merged dark: off, either gets 400.
	RelatedDatasetFiltersEnabled bool
	// MetadataFiltersEnabled also turns on the filters over stored entry and model metadata
	// (space_group, collection_temperature, growth_ph, altloc_fraction, refinement_software,
	// author). Merged dark: off, any of them gets 400.
	MetadataFiltersEnabled bool
	// ArchiveAnnotationFiltersEnabled also turns on the filters over what the PDB archive annotates
	// an entry and its polymer entities with (release_date, classification, polymer_entity_types,
	// oligomeric_state, molecular_weight, host_organism, taxon_id, pfam, enzyme_class). Merged
	// dark: off, any of them gets 400. They miss entries the annotation fill has not reached.
	ArchiveAnnotationFiltersEnabled bool
	// CountCap is where the total stops counting.
	CountCap int
	// Requests and InternalRequests cap counted searches per client per Window, for clients
	// through the ingress and in-cluster callers. Clients are told apart as by
	// GlobalRateLimitMiddleware, with TrustedProxies.
	Requests         int
	InternalRequests int
	Window           time.Duration
	TrustedProxies   []netip.Prefix
}

// errChainFiltersOff marks a search with protein chain filters where they are off: until the
// coordinate-index job has read every model file, they would miss the models of unread files.
// GET /v1/models and saved selections both refuse such a search.
var errChainFiltersOff = errors.New("protein chain filters are not enabled on this server yet")

// errResidueFiltersOff marks a search with residue filters where they are off: until the
// coordinate-index job has counted the conformers of every model file, they would miss the models of
// uncounted files. GET /v1/models and saved selections both refuse such a search.
var errResidueFiltersOff = errors.New("residue filters are not enabled on this server yet")

// errRelatedDatasetFiltersOff marks a search with related dataset filters where they are off: they
// are merged dark and switched on per environment, dev first. GET /v1/models and saved selections
// both refuse such a search.
var errRelatedDatasetFiltersOff = errors.New("related dataset filters are not enabled on this server yet")

// errMetadataFiltersOff marks a search with metadata filters where they are off: they are merged
// dark and switched on per environment, dev first. GET /v1/models and saved selections both refuse
// such a search.
var errMetadataFiltersOff = errors.New("metadata filters are not enabled on this server yet")

// errArchiveAnnotationFiltersOff marks a search with archive annotation filters where they are
// off: until the annotation fill has read every entry from the archive, they would miss the
// entries it has not reached. GET /v1/models and saved selections both refuse such a search.
var errArchiveAnnotationFiltersOff = errors.New("archive annotation filters are not enabled on this server yet")

// modelSearch is the server's model search setup; the zero value has the filters off.
type modelSearch struct {
	enabled         bool
	chainsEnabled   bool
	residuesEnabled bool
	// relatedDatasetsEnabled turns on has_related_datasets and related_dataset_relation.
	relatedDatasetsEnabled bool
	// metadataEnabled turns on the filters parsedModelSearch.metadataParameters lists.
	metadataEnabled bool
	// archiveAnnotationsEnabled turns on the filters parsedModelSearch.archiveAnnotationParameters
	// lists.
	archiveAnnotationsEnabled bool
	countCap                  int
	limiter                   *routeRateLimiter
}

// WithModelSearch configures the search filters of GET /v1/models.
func (s *Server) WithModelSearch(policy ModelSearchPolicy) *Server {
	s.modelSearch = modelSearch{
		enabled:                   policy.FiltersEnabled,
		chainsEnabled:             policy.ChainFiltersEnabled,
		residuesEnabled:           policy.ResidueFiltersEnabled,
		relatedDatasetsEnabled:    policy.RelatedDatasetFiltersEnabled,
		metadataEnabled:           policy.MetadataFiltersEnabled,
		archiveAnnotationsEnabled: policy.ArchiveAnnotationFiltersEnabled,
		countCap:                  policy.CountCap,
		limiter:                   newModelSearchLimiter(policy),
	}
	return s
}

// newModelSearchLimiter caps searches that count their results, per client, on top of the global
// limit. Paging with a cursor does not count against it.
func newModelSearchLimiter(policy ModelSearchPolicy) *routeRateLimiter {
	return newRouteRateLimiter(policy.Requests, policy.InternalRequests, policy.Window, policy.TrustedProxies,
		fmt.Sprintf("too many searches from this client: each client may run %d searches per %s that count their "+
			"results. Wait the number of seconds in Retry-After. To read more results of the same search, "+
			"follow links.next: paging with a cursor does not count against this limit",
			policy.Requests, policy.Window))
}

func (s *Server) ListModelsAcrossEntries(
	w http.ResponseWriter,
	r *http.Request,
	params ListModelsAcrossEntriesParams,
) {
	filters, page, err := modelFiltersFromParams(params)
	if err != nil {
		writeListParamsError(w, err, "invalid model filters")
		return
	}
	search, err := modelSearchFromParams(params)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	searchToRun := modelSearchToRun(search, params.IncludeObsolete)
	filters.Search = &searchToRun
	activeState := domainmodels.RevisionStateActive
	activeEntryState := domainmodels.EntryStateActive
	activeModelState := domainmodels.ModelStateActive
	filters.State = &activeState
	filters.EntryState = &activeEntryState
	filters.ModelState = &activeModelState
	filters.ExcludeResidueData = true

	if !s.modelSearch.enabled {
		if search != nil {
			writeError(w, http.StatusBadRequest, "BAD_REQUEST",
				"model search filters are not enabled on this server; remove "+strings.Join(search.parameters, ", "))
			return
		}
		revisions, err := s.database.Models.List(r.Context(), filters)
		if err != nil {
			slog.ErrorContext(r.Context(), "list models across entries failed", "err", err)
			writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list models")
			return
		}
		s.writeModelListPage(w, r, revisions, page)
		return
	}

	if search != nil && len(search.chainParameters) > 0 && !s.modelSearch.chainsEnabled {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST",
			errChainFiltersOff.Error()+"; remove "+strings.Join(search.chainParameters, ", "))
		return
	}
	if search != nil && len(search.residueParameters) > 0 && !s.modelSearch.residuesEnabled {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST",
			errResidueFiltersOff.Error()+"; remove "+strings.Join(search.residueParameters, ", "))
		return
	}
	if search != nil && len(search.relatedDatasetParameters) > 0 && !s.modelSearch.relatedDatasetsEnabled {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST",
			errRelatedDatasetFiltersOff.Error()+"; remove "+strings.Join(search.relatedDatasetParameters, ", "))
		return
	}
	if search != nil && len(search.metadataParameters) > 0 && !s.modelSearch.metadataEnabled {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST",
			errMetadataFiltersOff.Error()+"; remove "+strings.Join(search.metadataParameters, ", "))
		return
	}
	if search != nil && len(search.archiveAnnotationParameters) > 0 && !s.modelSearch.archiveAnnotationsEnabled {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST",
			errArchiveAnnotationFiltersOff.Error()+"; remove "+strings.Join(search.archiveAnnotationParameters, ", "))
		return
	}

	// Search results say what the caller may know about review flags, so they vary by caller.
	// Every caller may filter by flags; a failed role lookup only costs the caller the issues.
	varyByCaller(w)
	seesReviewFlags := s.seesReviewFlagsOrPublic(r.Context())

	// The first page counts the whole result. It, and the pages of a search with few matches,
	// which read every match, count against the search limit; other pages are cheap.
	firstPage := page.Cursor == nil && page.Offset == nil
	if search != nil {
		filters.SearchMatchesFew = page.Cursor != nil && page.Cursor.ModelSearchMatchesFew
	}
	if (firstPage || filters.SearchMatchesFew) && s.modelSearch.limiter.respondOnLimit(w, r) {
		return
	}
	var total *ModelSearchTotal
	if firstPage {
		count, exact, err := s.database.Models.CountCapped(r.Context(), filters, s.modelSearch.countCap)
		if err != nil {
			s.writeModelSearchFailure(w, r, "count models", err)
			return
		}
		total = &ModelSearchTotal{Count: count, Exact: exact}
		filters.SearchMatchesFew = search != nil && exact && count <= fewModelSearchMatches
	}
	revisions, err := s.database.Models.List(r.Context(), filters)
	if err != nil {
		s.writeModelSearchFailure(w, r, "list models", err)
		return
	}
	s.writeModelSearchPage(w, r, revisions, page, search, seesReviewFlags, total, filters.SearchMatchesFew)
}

// writeModelSearchFailure answers a failed search: 400 for a search the database layer refuses,
// 504 with guidance when it ran past the read deadline, else 500.
func (s *Server) writeModelSearchFailure(w http.ResponseWriter, r *http.Request, action string, err error) {
	if errors.Is(err, db.ErrInvalidModelSearch) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid model search: "+err.Error())
		return
	}
	if errors.Is(r.Context().Err(), context.DeadlineExceeded) {
		slog.WarnContext(r.Context(), "model search ran past the read deadline", "action", action, "err", err)
		w.Header().Set("Retry-After", strconv.Itoa(readTimeoutRetryAfterSeconds))
		writeError(w, http.StatusGatewayTimeout, readTimeoutErrorCode,
			"the search did not finish within the server's time limit. Add filters that narrow the "+
				"result, for example a model type or a resolution range, and try again after "+
				"Retry-After seconds")
		return
	}
	slog.ErrorContext(r.Context(), "model search failed", "action", action, "err", err)
	writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list models")
}

// writeModelSearchPage writes one page of model search results. revisions holds the extra row
// requested by page.fetchLimit, if it exists; seesReviewFlags says whether results list their
// review flags; total is nil on pages after the first; matchesFew goes into the next page's
// cursor.
func (s *Server) writeModelSearchPage(
	w http.ResponseWriter,
	r *http.Request,
	revisions []domainmodels.ModelRevision,
	page listPage,
	search *parsedModelSearch,
	seesReviewFlags bool,
	total *ModelSearchTotal,
	matchesFew bool,
) {
	revisions, hasNextPage := trimToPage(revisions, page)
	items, err := s.modelSearchItems(r.Context(), revisions, search, seesReviewFlags)
	if err != nil {
		s.writeModelSearchFailure(w, r, "build model search results", err)
		return
	}
	document := ModelSearchCollectionDocument{Data: items}
	meta := ModelSearchCollectionMeta{Total: total}
	if hasNextPage && len(revisions) > 0 {
		last := revisions[len(revisions)-1]
		links, cursorMeta, err := s.nextPageLinks(r, listCursor{
			Kind:                  listCursorKindModels,
			CreatedAt:             last.CreatedAt,
			ID:                    last.ID,
			ModelSearchMatchesFew: matchesFew,
		})
		if err != nil {
			slog.ErrorContext(r.Context(), "build model search links failed", "err", err)
			writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to list models")
			return
		}
		document.Links = links
		meta.NextCursor = &cursorMeta.NextCursor
	}
	if meta.Total != nil || meta.NextCursor != nil {
		document.Meta = &meta
	}
	writeJSON(w, http.StatusOK, document)
}

// modelSearchItems builds the search results of one page: each model with its entry's active
// revision, whether it is flagged for review (with the flags themselves when seesReviewFlags)
// and, for a compound search, the matched compounds that need review.
func (s *Server) modelSearchItems(
	ctx context.Context,
	revisions []domainmodels.ModelRevision,
	search *parsedModelSearch,
	seesReviewFlags bool,
) ([]ModelSearchData, error) {
	modelAttributes, err := s.modelAttributesFromRevisions(ctx, revisions)
	if err != nil {
		return nil, fmt.Errorf("build models of model search results: %w", err)
	}
	revisionIDs := make([]uuid.UUID, 0, len(revisions))
	entryIDs := make([]string, 0, len(revisions))
	primaryArtifactIDs := make([]uuid.UUID, 0, len(revisions))
	for _, revision := range revisions {
		revisionIDs = append(revisionIDs, revision.ID)
		entryIDs = append(entryIDs, revision.EntryID)
		if revision.PrimaryArtifactID != nil {
			primaryArtifactIDs = append(primaryArtifactIDs, *revision.PrimaryArtifactID)
		}
	}
	entries, err := s.activeEntryInfoByID(ctx, entryIDs)
	if err != nil {
		return nil, fmt.Errorf("read entries of model search results: %w", err)
	}
	flags, err := s.database.MigrationReviews.ListOpenForModelRevisions(ctx, revisionIDs)
	if err != nil {
		return nil, fmt.Errorf("list review flags of model search results: %w", err)
	}
	// With the option to exclude them, copies that need review did not count, so no result lists
	// any (researcher question 6, user decision of 13 Nov): the field is present and empty.
	var compounds map[uuid.UUID][]domainmodels.CompoundNeedingReview
	if search != nil && len(search.filters.Compounds) > 0 {
		compounds = map[uuid.UUID][]domainmodels.CompoundNeedingReview{}
		if !search.filters.ExcludeCompoundsNeedingReview {
			compounds, err = s.database.ModeledCompounds.ListNeedingReview(ctx, primaryArtifactIDs, search.filters.Compounds)
			if err != nil {
				return nil, fmt.Errorf("list compounds needing review of model search results: %w", err)
			}
		}
	}

	items := make([]ModelSearchData, 0, len(revisions))
	for index, revision := range revisions {
		attributes, err := modelSearchAttributesFromModel(modelAttributes[index])
		if err != nil {
			return nil, fmt.Errorf("build model search result %s: %w", revision.ModelID, err)
		}
		if entry, found := entries[revision.EntryID]; found {
			attributes.Entry = &entry
		}
		flagged, reviewFlags := reviewFlagFields(flags[revision.ID], seesReviewFlags)
		attributes.FlaggedForReview = &flagged
		attributes.ReviewFlags = reviewFlags
		if compounds != nil {
			attributes.CompoundsNeedingReview = ptr([]CompoundNeedingReview{})
			if revision.PrimaryArtifactID != nil {
				attributes.CompoundsNeedingReview = ptr(compoundsNeedingReviewFromModels(compounds[*revision.PrimaryArtifactID]))
			}
		}
		items = append(items, ModelSearchData{Type: jsonAPITypeModels, Id: attributes.Id, Attributes: attributes})
	}
	return items, nil
}

// activeEntryInfoByID returns the active revision of each entry as entry info, by entry ID.
func (s *Server) activeEntryInfoByID(ctx context.Context, entryIDs []string) (map[string]EntryInfoAttributes, error) {
	entries := make(map[string]EntryInfoAttributes, len(entryIDs))
	if len(entryIDs) == 0 {
		return entries, nil
	}
	activeState := domainmodels.RevisionStateActive
	revisions, err := s.database.Entries.List(ctx, db.EntryRevisionFilters{EntryIDs: entryIDs, State: &activeState})
	if err != nil {
		return nil, fmt.Errorf("list entries of model search results: %w", err)
	}
	registryEntries, err := s.registryEntriesOfSuccessors(ctx, archiveStatusesOf(revisions))
	if err != nil {
		return nil, fmt.Errorf("read successors of model search result entries: %w", err)
	}
	for _, revision := range revisions {
		info, err := entryInfoAttributesFromRevision(revision, registryEntries)
		if err != nil {
			return nil, fmt.Errorf("build entry of model search result: %w", err)
		}
		entries[revision.EntryID] = info
	}
	return entries, nil
}

// modelSearchAttributesFromModel copies every model list field into a search result. It goes
// through JSON, as ModelSearchAttributes is ModelAttributes plus the search fields, so a field
// added to ModelAttributes reaches search results without a change here.
func modelSearchAttributesFromModel(model ModelAttributes) (ModelSearchAttributes, error) {
	data, err := json.Marshal(model)
	if err != nil {
		return ModelSearchAttributes{}, fmt.Errorf("marshal model for search result: %w", err)
	}
	var attributes ModelSearchAttributes
	if err := json.Unmarshal(data, &attributes); err != nil {
		return ModelSearchAttributes{}, fmt.Errorf("unmarshal model for search result: %w", err)
	}
	return attributes, nil
}

func compoundsNeedingReviewFromModels(compounds []domainmodels.CompoundNeedingReview) []CompoundNeedingReview {
	items := make([]CompoundNeedingReview, 0, len(compounds))
	for _, compound := range compounds {
		items = append(items, CompoundNeedingReview{CcdId: compound.CCDID, ReviewReason: compound.ReviewReason})
	}
	return items
}

// parsedModelSearch is a request's search filters and the parameters that set them;
// chainParameters are the protein chain ones and residueParameters the residue ones, each with a
// switch of its own.
type parsedModelSearch struct {
	filters           db.ModelSearch
	parameters        []string
	chainParameters   []string
	residueParameters []string
	// relatedDatasetParameters are the related dataset filters the search uses.
	relatedDatasetParameters []string
	// metadataParameters are the metadata filters the search uses.
	metadataParameters []string
	// archiveAnnotationParameters are the archive annotation filters the search uses.
	archiveAnnotationParameters []string
}

// modelSearchParamError is a search parameter the request got wrong.
type modelSearchParamError struct {
	parameter string
	problem   string
}

func (e *modelSearchParamError) Error() string {
	return fmt.Sprintf("invalid model search parameter %s: %s", e.parameter, e.problem)
}

// modelSearchFromParams reads the search filters of GET /v1/models. It returns nil when the
// request sets none.
func modelSearchFromParams(params ListModelsAcrossEntriesParams) (*parsedModelSearch, error) {
	search := &parsedModelSearch{}
	var err error
	if search.filters.Methods, err = search.texts("method", params.Method); err != nil {
		return nil, err
	}
	if search.filters.Organisms, err = search.texts("organism", params.Organism); err != nil {
		return nil, err
	}
	if err := checkTaxonomyIDs("organism", search.filters.Organisms); err != nil {
		return nil, err
	}
	if search.filters.UniProtAccessions, err = search.texts("uniprot", params.Uniprot); err != nil {
		return nil, err
	}
	if search.filters.LigandsOrCofactors, err = search.texts("ligand_or_cofactor", params.LigandOrCofactor); err != nil {
		return nil, err
	}
	if search.filters.Compounds, err = search.texts("compound", params.Compound); err != nil {
		return nil, err
	}
	if search.filters.ExcludeCompoundsNeedingReview, err = search.excludeCompoundsNeedingReview(
		params.ExcludeCompoundsNeedingReview, search.filters.Compounds,
	); err != nil {
		return nil, err
	}
	if search.filters.PDBIDs, err = search.texts("pdb_id", params.PdbId); err != nil {
		return nil, err
	}
	if search.filters.ResolutionMin, search.filters.ResolutionMax, err = search.bounds(
		"resolution", params.ResolutionMin, params.ResolutionMax,
	); err != nil {
		return nil, err
	}
	if search.filters.ModelTypes, err = vocabularyValues[StructureModelType, domainmodels.StructureModelType](
		search, "model_type", params.ModelType,
	); err != nil {
		return nil, err
	}
	if search.filters.Purposes, err = vocabularyValues[ModelPurpose, domainmodels.ModelPurpose](
		search, "purpose", params.Purpose,
	); err != nil {
		return nil, err
	}
	if search.filters.Sources, err = vocabularyValues[ModelSearchSource, domainmodels.ModelSearchSource](
		search, "source", params.Source,
	); err != nil {
		return nil, err
	}
	if search.filters.DataLevels, err = vocabularyValues[ArtifactLevel, domainmodels.ArtifactLevel](
		search, "data_level", params.DataLevel,
	); err != nil {
		return nil, err
	}
	if search.filters.MissingMetrics, err = vocabularyValues[MetricKey, domainmodels.MetricKey](
		search, "metric_missing", params.MetricMissing,
	); err != nil {
		return nil, err
	}
	for _, metric := range metricBoundParams(params) {
		minimum, maximum, err := search.bounds(string(metric.key), metric.min, metric.max)
		if err != nil {
			return nil, err
		}
		if minimum != nil || maximum != nil {
			search.filters.MetricBounds = append(search.filters.MetricBounds,
				db.MetricBound{Key: metric.key, Min: minimum, Max: maximum})
		}
	}
	if search.filters.ProteinChains, err = search.proteinChains(params); err != nil {
		return nil, err
	}
	if search.filters.Residues, err = search.residues(params); err != nil {
		return nil, err
	}
	if err := search.relatedDatasets(params); err != nil {
		return nil, err
	}
	if err := search.metadataFilters(params); err != nil {
		return nil, err
	}
	if err := search.archiveAnnotationFilters(params); err != nil {
		return nil, err
	}
	if params.Flagged != nil {
		search.parameters = append(search.parameters, "flagged")
		search.filters.Flagged = params.Flagged
	}
	if len(search.parameters) == 0 {
		return nil, nil
	}
	return search, nil
}

// modelSearchToRun is the search a GET /v1/models request runs: the filters of parsed (none when
// it is nil) and, unless includeObsolete is true, the default exclusion of entries the PDB
// removed from its archive, which keeps the entries the pdb_id filter names.
func modelSearchToRun(parsed *parsedModelSearch, includeObsolete *bool) db.ModelSearch {
	search := db.ModelSearch{}
	if parsed != nil {
		search = parsed.filters
	}
	if !includesObsolete(includeObsolete) {
		search.ExcludeRemovedEntries = &db.RemovedEntryExclusion{NamedPDBIDs: search.PDBIDs}
	}
	return search
}

// modelSearchPagingParameters are the GET /v1/models parameters that choose a page of results,
// not which models match.
var modelSearchPagingParameters = map[string]bool{"limit": true, "offset": true, "cursor": true}

// modelSearchFilterParameters are the filter parameters of GET /v1/models, read from the spec, so
// a filter added there is accepted in a search query with no change here.
var modelSearchFilterParameters = sync.OnceValues(func() (map[string]bool, error) {
	spec, err := GetSwagger()
	if err != nil {
		return nil, fmt.Errorf("read the embedded openapi spec: %w", err)
	}
	path := spec.Paths.Find("/v1/models")
	if path == nil || path.Get == nil {
		return nil, errors.New("the embedded openapi spec has no GET /v1/models")
	}
	names := make(map[string]bool, len(path.Get.Parameters))
	for _, parameter := range path.Get.Parameters {
		if parameter.Value != nil && parameter.Value.In == "query" && !modelSearchPagingParameters[parameter.Value.Name] {
			names[parameter.Value.Name] = true
		}
	}
	return names, nil
})

// modelSearchFromQuery reads a search given as the query string of a GET /v1/models request,
// as POST /v1/selections takes it. It returns the search's filters (nil when the query has
// none), the search to run (modelSearchToRun), and the query in a fixed form: parameters sorted
// by name. A query that GET /v1/models would read
// differently is refused with *modelSearchParamError:
//   - a parameter GET /v1/models does not define, so a misspelled filter never widens the
//     search to every model;
//   - a paging parameter, as the search holds every result, not a page.
//
// Values are read by GET /v1/models's own generated binder, then as modelSearchFromParams reads
// that request's parameters.
func modelSearchFromQuery(ctx context.Context, query string) (*parsedModelSearch, db.ModelSearch, string, error) {
	values, err := url.ParseQuery(strings.TrimPrefix(query, "?"))
	if err != nil {
		return nil, db.ModelSearch{}, "", &modelSearchParamError{
			parameter: "query", problem: "not a URL query string: " + err.Error(),
		}
	}
	filterParameters, err := modelSearchFilterParameters()
	if err != nil {
		return nil, db.ModelSearch{}, "", err
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		switch {
		case modelSearchPagingParameters[name]:
			return nil, db.ModelSearch{}, "", &modelSearchParamError{
				parameter: name,
				problem:   "chooses a page of results; a saved search holds every result, so leave it out",
			}
		case !filterParameters[name]:
			return nil, db.ModelSearch{}, "", &modelSearchParamError{parameter: name, problem: "is not a GET /v1/models filter"}
		}
	}
	params, err := bindModelSearchQuery(ctx, values)
	if err != nil {
		return nil, db.ModelSearch{}, "", err
	}
	search, err := modelSearchFromParams(params)
	if err != nil {
		return nil, db.ModelSearch{}, "", err
	}
	return search, modelSearchToRun(search, params.IncludeObsolete), values.Encode(), nil
}

// bindModelSearchQuery reads values with the generated parameter binder of GET /v1/models, so a
// search query is read exactly as that request's query.
func bindModelSearchQuery(ctx context.Context, values url.Values) (ListModelsAcrossEntriesParams, error) {
	var params ListModelsAcrossEntriesParams
	var bindErr error
	wrapper := ServerInterfaceWrapper{
		Handler: modelSearchParamsCapture{params: &params},
		ErrorHandlerFunc: func(_ http.ResponseWriter, _ *http.Request, err error) {
			bindErr = err
		},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "/v1/models?"+values.Encode(), nil)
	if err != nil {
		return params, fmt.Errorf("build model search request: %w", err)
	}
	wrapper.ListModelsAcrossEntries(discardResponseWriter{}, request)
	if bindErr != nil {
		var paramErr *InvalidParamFormatError
		if errors.As(bindErr, &paramErr) {
			return params, &modelSearchParamError{parameter: paramErr.ParamName, problem: paramErr.Err.Error()}
		}
		return params, &modelSearchParamError{parameter: "query", problem: bindErr.Error()}
	}
	return params, nil
}

// modelSearchParamsCapture keeps the parameters the generated GET /v1/models binder read.
type modelSearchParamsCapture struct {
	Unimplemented
	params *ListModelsAcrossEntriesParams
}

func (c modelSearchParamsCapture) ListModelsAcrossEntries(
	_ http.ResponseWriter,
	_ *http.Request,
	params ListModelsAcrossEntriesParams,
) {
	*c.params = params
}

// discardResponseWriter is the response of a request that only binds parameters.
type discardResponseWriter struct{}

func (discardResponseWriter) Header() http.Header            { return http.Header{} }
func (discardResponseWriter) Write(data []byte) (int, error) { return len(data), nil }
func (discardResponseWriter) WriteHeader(int)                {}

// texts reads a list filter of free text: each value trimmed, none empty or too long.
func (search *parsedModelSearch) texts(parameter string, values *[]string) ([]string, error) {
	if values == nil {
		return nil, nil
	}
	if err := checkModelSearchValueCount(parameter, len(*values)); err != nil {
		return nil, err
	}
	texts := make([]string, 0, len(*values))
	for _, value := range *values {
		text := strings.TrimSpace(value)
		if text == "" {
			return nil, &modelSearchParamError{parameter: parameter, problem: "a value is empty"}
		}
		if len(text) > maxModelSearchValueLength {
			return nil, &modelSearchParamError{
				parameter: parameter,
				problem:   fmt.Sprintf("a value is longer than %d characters", maxModelSearchValueLength),
			}
		}
		texts = append(texts, text)
	}
	search.parameters = append(search.parameters, parameter)
	return texts, nil
}

// excludeCompoundsNeedingReview reads the compound filter's option to leave out copies the reader
// marked needs review. It only changes how compounds match, so it needs compounds.
func (search *parsedModelSearch) excludeCompoundsNeedingReview(value *bool, compounds []string) (bool, error) {
	const parameter = "exclude_compounds_needing_review"
	if value == nil {
		return false, nil
	}
	if len(compounds) == 0 {
		return false, &modelSearchParamError{parameter: parameter, problem: "it needs the compound filter"}
	}
	search.parameters = append(search.parameters, parameter)
	return *value, nil
}

// bounds reads the <name>_min and <name>_max pair of a numeric filter.
func (search *parsedModelSearch) bounds(name string, minimum, maximum *float64) (*float64, *float64, error) {
	for _, bound := range []struct {
		parameter string
		value     *float64
	}{{name + "_min", minimum}, {name + "_max", maximum}} {
		if bound.value == nil {
			continue
		}
		if math.IsNaN(*bound.value) || math.IsInf(*bound.value, 0) {
			return nil, nil, &modelSearchParamError{parameter: bound.parameter, problem: "not a finite number"}
		}
		search.parameters = append(search.parameters, bound.parameter)
	}
	if minimum != nil && maximum != nil && *minimum > *maximum {
		return nil, nil, &modelSearchParamError{
			parameter: name + "_min",
			problem:   fmt.Sprintf("%v is greater than %s_max %v", *minimum, name, *maximum),
		}
	}
	return minimum, maximum, nil
}

// proteinChains reads protein_chains_min, its length bounds and protein_chain_mode: every number
// at least 1, the length range not empty, every with a bound. The count defaults to 1 and the mode
// to at_least.
func (search *parsedModelSearch) proteinChains(params ListModelsAcrossEntriesParams) (*db.ProteinChainFilter, error) {
	if params.ProteinChainsMin == nil && params.ProteinChainLengthMin == nil && params.ProteinChainLengthMax == nil &&
		params.ProteinChainMode == nil {
		return nil, nil
	}
	filter := &db.ProteinChainFilter{Mode: db.ProteinChainsAtLeast, MinChains: 1}
	if params.ProteinChainMode != nil {
		mode, err := proteinChainMode(*params.ProteinChainMode)
		if err != nil {
			return nil, err
		}
		filter.Mode = mode
		search.parameters = append(search.parameters, "protein_chain_mode")
		search.chainParameters = append(search.chainParameters, "protein_chain_mode")
	}
	for _, value := range []struct {
		parameter string
		value     *int
	}{
		{"protein_chains_min", params.ProteinChainsMin},
		{"protein_chain_length_min", params.ProteinChainLengthMin},
		{"protein_chain_length_max", params.ProteinChainLengthMax},
	} {
		if value.value == nil {
			continue
		}
		if *value.value < 1 {
			return nil, &modelSearchParamError{parameter: value.parameter, problem: "must be at least 1"}
		}
		search.parameters = append(search.parameters, value.parameter)
		search.chainParameters = append(search.chainParameters, value.parameter)
	}
	if params.ProteinChainsMin != nil {
		filter.MinChains = *params.ProteinChainsMin
	}
	filter.MinLength = params.ProteinChainLengthMin
	filter.MaxLength = params.ProteinChainLengthMax
	if filter.MinLength != nil && filter.MaxLength != nil && *filter.MinLength > *filter.MaxLength {
		return nil, &modelSearchParamError{
			parameter: "protein_chain_length_min",
			problem:   fmt.Sprintf("%d is greater than protein_chain_length_max %d", *filter.MinLength, *filter.MaxLength),
		}
	}
	if filter.Mode == db.ProteinChainsEvery && filter.MinLength == nil && filter.MaxLength == nil {
		return nil, &modelSearchParamError{
			parameter: "protein_chain_mode",
			problem:   "every needs protein_chain_length_min or protein_chain_length_max",
		}
	}
	return filter, nil
}

// residues reads residue_type, residue_conformers_min and residues_min: a type is required when
// either number is given, the conformer count is 1 to 16 and the residue count at least 1. Both
// numbers default to 1.
func (search *parsedModelSearch) residues(params ListModelsAcrossEntriesParams) (*db.ResidueFilter, error) {
	if params.ResidueType == nil && params.ResidueConformersMin == nil && params.ResiduesMin == nil {
		return nil, nil
	}
	if params.ResidueType == nil {
		parameter := "residue_conformers_min"
		if params.ResidueConformersMin == nil {
			parameter = "residues_min"
		}
		return nil, &modelSearchParamError{parameter: parameter, problem: "needs residue_type"}
	}
	types, err := search.texts("residue_type", params.ResidueType)
	if err != nil {
		return nil, err
	}
	search.residueParameters = append(search.residueParameters, "residue_type")
	filter := &db.ResidueFilter{Types: types, MinConformers: 1, MinResidues: 1}
	if params.ResidueConformersMin != nil {
		if *params.ResidueConformersMin < 1 || *params.ResidueConformersMin > db.MaxResidueConformers {
			return nil, &modelSearchParamError{
				parameter: "residue_conformers_min",
				problem:   fmt.Sprintf("must be from 1 to %d", db.MaxResidueConformers),
			}
		}
		filter.MinConformers = *params.ResidueConformersMin
		search.parameters = append(search.parameters, "residue_conformers_min")
		search.residueParameters = append(search.residueParameters, "residue_conformers_min")
	}
	if params.ResiduesMin != nil {
		if *params.ResiduesMin < 1 {
			return nil, &modelSearchParamError{parameter: "residues_min", problem: "must be at least 1"}
		}
		filter.MinResidues = *params.ResiduesMin
		search.parameters = append(search.parameters, "residues_min")
		search.residueParameters = append(search.residueParameters, "residues_min")
	}
	return filter, nil
}

// proteinChainMode reads protein_chain_mode.
func proteinChainMode(mode ProteinChainMode) (db.ProteinChainMode, error) {
	switch mode {
	case ProteinChainModeAtLeast:
		return db.ProteinChainsAtLeast, nil
	case ProteinChainModeEvery:
		return db.ProteinChainsEvery, nil
	default:
		return "", &modelSearchParamError{
			parameter: "protein_chain_mode",
			problem:   fmt.Sprintf("%q is not one of %s, %s", mode, ProteinChainModeAtLeast, ProteinChainModeEvery),
		}
	}
}

// vocabularyValues reads a list filter of one of the API's vocabularies, refusing values outside it.
func vocabularyValues[API ~string, Domain interface {
	~string
	Validate() error
}](search *parsedModelSearch, parameter string, values *[]API) ([]Domain, error) {
	if values == nil {
		return nil, nil
	}
	if err := checkModelSearchValueCount(parameter, len(*values)); err != nil {
		return nil, err
	}
	result := make([]Domain, 0, len(*values))
	for _, value := range *values {
		domainValue := Domain(value)
		if err := domainValue.Validate(); err != nil {
			return nil, &modelSearchParamError{parameter: parameter, problem: err.Error()}
		}
		result = append(result, domainValue)
	}
	search.parameters = append(search.parameters, parameter)
	return result, nil
}

// checkTaxonomyIDs refuses an organism value of digits only that is no NCBI taxonomy ID: IDs start at 1.
func checkTaxonomyIDs(parameter string, organisms []string) error {
	for _, organism := range organisms {
		if strings.Trim(organism, "0123456789") == "" && strings.Trim(organism, "0") == "" {
			return &modelSearchParamError{parameter: parameter, problem: "NCBI taxonomy IDs start at 1"}
		}
	}
	return nil
}

func checkModelSearchValueCount(parameter string, count int) error {
	if count == 0 {
		return &modelSearchParamError{parameter: parameter, problem: "no value given"}
	}
	if count > maxModelSearchValues {
		return &modelSearchParamError{
			parameter: parameter,
			problem:   fmt.Sprintf("more than %d values", maxModelSearchValues),
		}
	}
	return nil
}

// metricBoundParam is the <key>_min and <key>_max pair of one metric.
type metricBoundParam struct {
	key domainmodels.MetricKey
	min *float64
	max *float64
}

// metricBoundParams lists every metric's bound parameters, in domainmodels.MetricKeys order.
func metricBoundParams(params ListModelsAcrossEntriesParams) []metricBoundParam {
	return []metricBoundParam{
		{key: domainmodels.MetricKeyRWork, min: params.RWorkMin, max: params.RWorkMax},
		{key: domainmodels.MetricKeyRFree, min: params.RFreeMin, max: params.RFreeMax},
		{key: domainmodels.MetricKeyCC, min: params.CcMin, max: params.CcMax},
		{key: domainmodels.MetricKeyRSCC, min: params.RsccMin, max: params.RsccMax},
		{key: domainmodels.MetricKeyClashscore, min: params.ClashscoreMin, max: params.ClashscoreMax},
		{key: domainmodels.MetricKeyRamachandranOutliers, min: params.RamachandranOutliersMin, max: params.RamachandranOutliersMax},
		{key: domainmodels.MetricKeySideChainOutliers, min: params.SideChainOutliersMin, max: params.SideChainOutliersMax},
		{key: domainmodels.MetricKeyMolProbityScore, min: params.MolprobityScoreMin, max: params.MolprobityScoreMax},
		{key: domainmodels.MetricKeyWilsonB, min: params.WilsonBMin, max: params.WilsonBMax},
		{key: domainmodels.MetricKeyRMSF, min: params.RmsfMin, max: params.RmsfMax},
	}
}

// relatedDatasetUnstated is the related_dataset_relation value for a dataset that states no relation.
const relatedDatasetUnstated = "unstated"

// relatedDatasets reads has_related_datasets and related_dataset_relation.
func (search *parsedModelSearch) relatedDatasets(params ListModelsAcrossEntriesParams) error {
	if params.HasRelatedDatasets != nil {
		search.parameters = append(search.parameters, "has_related_datasets")
		search.relatedDatasetParameters = append(search.relatedDatasetParameters, "has_related_datasets")
		search.filters.HasRelatedDatasets = params.HasRelatedDatasets
	}
	if params.RelatedDatasetRelation == nil {
		return nil
	}
	const parameter = "related_dataset_relation"
	if err := checkModelSearchValueCount(parameter, len(*params.RelatedDatasetRelation)); err != nil {
		return err
	}
	for _, value := range *params.RelatedDatasetRelation {
		if string(value) == relatedDatasetUnstated {
			search.filters.RelatedDatasetRelationUnstated = true
			continue
		}
		relation := domainmodels.RelatedDatasetRelation(value)
		if err := relation.Validate(); err != nil {
			return &modelSearchParamError{
				parameter: parameter, problem: err.Error() + `, or "` + relatedDatasetUnstated + `"`,
			}
		}
		search.filters.RelatedDatasetRelations = append(search.filters.RelatedDatasetRelations, relation)
	}
	search.parameters = append(search.parameters, parameter)
	search.relatedDatasetParameters = append(search.relatedDatasetParameters, parameter)
	return nil
}

// metadataFilters reads the filters over stored entry and model metadata, which share one switch:
// space_group, collection_temperature, growth_ph, altloc_fraction, refinement_software and author.
func (search *parsedModelSearch) metadataFilters(params ListModelsAcrossEntriesParams) error {
	before := len(search.parameters)
	var err error
	if search.filters.SpaceGroups, err = search.texts("space_group", params.SpaceGroup); err != nil {
		return err
	}
	if search.filters.CollectionTemperatureMin, search.filters.CollectionTemperatureMax, err = search.bounds(
		"collection_temperature", params.CollectionTemperatureMin, params.CollectionTemperatureMax,
	); err != nil {
		return err
	}
	if search.filters.GrowthPHMin, search.filters.GrowthPHMax, err = search.bounds(
		"growth_ph", params.GrowthPhMin, params.GrowthPhMax,
	); err != nil {
		return err
	}
	if search.filters.AltlocFractionMin, search.filters.AltlocFractionMax, err = search.bounds(
		"altloc_fraction", params.AltlocFractionMin, params.AltlocFractionMax,
	); err != nil {
		return err
	}
	if search.filters.RefinementSoftware, err = search.texts("refinement_software", params.RefinementSoftware); err != nil {
		return err
	}
	if search.filters.Authors, err = search.texts("author", params.Author); err != nil {
		return err
	}
	search.metadataParameters = slices.Clone(search.parameters[before:])
	return nil
}

// archiveAnnotationFilters reads the filters over what the PDB archive annotates an entry and its
// polymer entities with, which share one switch.
func (search *parsedModelSearch) archiveAnnotationFilters(params ListModelsAcrossEntriesParams) error {
	before := len(search.parameters)
	var err error
	if search.filters.ReleaseDateMin, search.filters.ReleaseDateMax, err = search.days(
		"release_date", params.ReleaseDateMin, params.ReleaseDateMax,
	); err != nil {
		return err
	}
	if search.filters.Classifications, err = search.texts("classification", params.Classification); err != nil {
		return err
	}
	if search.filters.PolymerEntityTypes, err = search.texts("polymer_entity_types", params.PolymerEntityTypes); err != nil {
		return err
	}
	if search.filters.OligomericStates, err = search.texts("oligomeric_state", params.OligomericState); err != nil {
		return err
	}
	if search.filters.MolecularWeightMin, search.filters.MolecularWeightMax, err = search.bounds(
		"molecular_weight", params.MolecularWeightMin, params.MolecularWeightMax,
	); err != nil {
		return err
	}
	if search.filters.HostOrganisms, err = search.texts("host_organism", params.HostOrganism); err != nil {
		return err
	}
	if err := checkTaxonomyIDs("host_organism", search.filters.HostOrganisms); err != nil {
		return err
	}
	if search.filters.TaxonIDs, err = search.taxonIDs(params.TaxonId); err != nil {
		return err
	}
	if search.filters.PfamAccessions, err = search.texts("pfam", params.Pfam); err != nil {
		return err
	}
	if search.filters.EnzymeClasses, err = search.enzymeClasses(params.EnzymeClass); err != nil {
		return err
	}
	search.archiveAnnotationParameters = slices.Clone(search.parameters[before:])
	return nil
}

// days reads a <name>_min and <name>_max pair of calendar days, each YYYY-MM-DD, and refuses an
// empty range.
func (search *parsedModelSearch) days(name string, minimum, maximum *string) (*string, *string, error) {
	days := make([]*string, 0, 2)
	for _, bound := range []struct {
		parameter string
		value     *string
	}{{name + "_min", minimum}, {name + "_max", maximum}} {
		if bound.value == nil {
			days = append(days, nil)
			continue
		}
		day, err := time.Parse(time.DateOnly, strings.TrimSpace(*bound.value))
		if err != nil {
			return nil, nil, &modelSearchParamError{parameter: bound.parameter, problem: "not a YYYY-MM-DD date"}
		}
		days = append(days, ptr(day.Format(time.DateOnly)))
		search.parameters = append(search.parameters, bound.parameter)
	}
	if days[0] != nil && days[1] != nil && *days[0] > *days[1] {
		return nil, nil, &modelSearchParamError{
			parameter: name + "_min",
			problem:   fmt.Sprintf("%s is later than %s_max %s", *days[0], name, *days[1]),
		}
	}
	return days[0], days[1], nil
}

func (search *parsedModelSearch) taxonIDs(values *[]int) ([]int, error) {
	const parameter = "taxon_id"
	if values == nil {
		return nil, nil
	}
	if err := checkModelSearchValueCount(parameter, len(*values)); err != nil {
		return nil, err
	}
	for _, taxonID := range *values {
		if taxonID < 1 {
			return nil, &modelSearchParamError{parameter: parameter, problem: "NCBI taxonomy IDs start at 1"}
		}
	}
	search.parameters = append(search.parameters, parameter)
	return slices.Clone(*values), nil
}

var enzymeClassPattern = regexp.MustCompile(`^(?i:ec[: ]*)?[1-7](\.([0-9]+|-)){0,3}$`)

// enzymeClasses reads enzyme_class: an EC number or one of its classes, with an optional "EC"
// prefix and dashes for the levels left open.
func (search *parsedModelSearch) enzymeClasses(values *[]string) ([]string, error) {
	const parameter = "enzyme_class"
	classes, err := search.texts(parameter, values)
	if err != nil {
		return nil, err
	}
	for _, class := range classes {
		if !enzymeClassPattern.MatchString(class) {
			return nil, &modelSearchParamError{
				parameter: parameter,
				problem:   fmt.Sprintf("%q is not an EC number or class such as 3, 3.4 or 3.4.21.4", class),
			}
		}
	}
	return classes, nil
}
