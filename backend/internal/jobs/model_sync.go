package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/archivemodels"
	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/validation"
	"dynamic-pdb/lib/archive"
	"dynamic-pdb/lib/rcsb"
)

type modelSyncStrategy struct {
	database       *db.DB
	rcsbClient     *rcsb.RemoteClient
	logger         *slog.Logger
	now            func() time.Time
	validationMode validation.Mode
	// coordinateRevisions is DataSyncConfig.CoordinateRevisions.
	coordinateRevisions bool
	// residueDataFill is DataSyncConfig.FillMissingResidueData.
	residueDataFill bool
}

func newModelSyncStrategy(
	database *db.DB,
	rcsbClient *rcsb.RemoteClient,
	logger *slog.Logger,
	now func() time.Time,
	validationMode validation.Mode,
	coordinateRevisions bool,
	residueDataFill bool,
) *modelSyncStrategy {
	return &modelSyncStrategy{
		database:            database,
		rcsbClient:          rcsbClient,
		logger:              logger,
		now:                 now,
		validationMode:      validationMode,
		coordinateRevisions: coordinateRevisions,
		residueDataFill:     residueDataFill,
	}
}

func (*modelSyncStrategy) appliesTo(job models.DataSyncJob) bool {
	return job.ModelID != nil
}

func (s *modelSyncStrategy) sync(ctx context.Context, job models.DataSyncJob) (dataSyncOutcome, error) {
	modelID := strings.TrimSpace(*job.ModelID)
	if modelID == "" {
		return dataSyncOutcome{}, fmt.Errorf("sync model for entry %s: model ID is empty", job.EntryID)
	}
	outcome, err := s.syncModel(ctx, job, modelID)
	if err != nil {
		return dataSyncOutcome{}, fmt.Errorf("sync model %s: %w", modelID, err)
	}
	return outcome, nil
}

// syncModel applies the archive's latest version to the archive's own Deposited model when it is
// newer than the version the job last applied. The job's first run only records that version
// (decision D2). Missing metric software is filled on every run, since that makes no revision.
// When residueDataFill is on, missing residue data is filled on every run that applies no newer
// version, the first included (fillMissingResidueData); a run that applies one builds residue
// data with the rest.
// A version that changed the atomic model also replaces the model's coordinate file (researcher
// answer Q4a) when that is safe; otherwise the rest is applied and the version is not recorded.
func (s *modelSyncStrategy) syncModel(
	ctx context.Context,
	job models.DataSyncJob,
	modelID string,
) (dataSyncOutcome, error) {
	currentRevision, err := s.database.Models.Get(ctx, db.ModelRevisionFilters{
		EntryID:    &job.EntryID,
		ModelID:    &modelID,
		State:      new(models.RevisionStateActive),
		ModelState: new(models.ModelStateActive),
		EntryState: new(models.EntryStateActive),
	})
	if errors.Is(err, db.ErrModelRevisionNotFound) {
		return s.handleModelWithoutActiveRevision(ctx, job.EntryID, modelID, err)
	}
	if err != nil {
		return dataSyncOutcome{}, fmt.Errorf("get current model revision: %w", err)
	}
	pdbID := strings.TrimSpace(currentRevision.Metadata.ExternalRefs[models.ModelSourcePDB])
	if pdbID == "" {
		return dataSyncOutcome{}, nil
	}
	if !isArchiveModel(*currentRevision) {
		s.logger.Warn(
			"data sync skipped a model that is not an archive deposition",
			"entry_id", job.EntryID,
			"model_id", modelID,
			"model_type", modelTypeName(currentRevision.Metadata.ModelType),
		)
		return dataSyncOutcome{}, nil
	}

	details, err := s.rcsbClient.GetEntryDetails(ctx, pdbID)
	if errors.Is(err, rcsb.ErrNotFound) {
		return dataSyncOutcome{
			stopReason: "RCSB serves no entry " + pdbID + "; the entry's own job marks it if RCSB obsoleted it",
		}, nil
	}
	if err != nil {
		return dataSyncOutcome{}, fmt.Errorf("get RCSB entry %s: %w", pdbID, err)
	}
	mapping := archive.MapEntry(details)
	latest, err := archiveVersionOf(mapping)
	if err != nil {
		return dataSyncOutcome{}, fmt.Errorf("read version of RCSB entry %s: %w", pdbID, err)
	}

	metricKeys := syncedArchiveMetricKeys(currentRevision.FieldSources)
	currentMetrics, err := s.database.Metrics.List(ctx, db.MetricFilters{
		ModelRevisionID: &currentRevision.ID,
	})
	if err != nil {
		return dataSyncOutcome{}, fmt.Errorf("list current model metrics: %w", err)
	}
	desiredMetrics := metricsWithKeys(modelMetricsFromRCSB(details), metricKeys)
	if modelMetricsHaveSameData(currentMetrics, desiredMetrics, metricKeys) {
		fills := metricSoftwareFills(currentMetrics, desiredMetrics, metricKeys)
		if err := s.fillMetricSoftware(ctx, modelID, fills); err != nil {
			return dataSyncOutcome{}, fmt.Errorf("fill archive metric software: %w", err)
		}
	}

	if !isNewerArchiveVersion(job.ArchiveVersion, latest) {
		if s.residueDataFill {
			fillSource := archiveRevisionSource{pdbID: pdbID, version: latest, summary: residueDataFillSummary(latest)}
			if err := s.fillMissingResidueData(ctx, *currentRevision, details, fillSource); err != nil {
				return dataSyncOutcome{}, fmt.Errorf("fill missing residue data: %w", err)
			}
		}
		if job.ArchiveVersion == nil {
			return dataSyncOutcome{archiveVersion: &latest}, nil
		}
		return dataSyncOutcome{}, nil
	}
	source := archiveRevisionSource{
		pdbID:   pdbID,
		version: latest,
		summary: archiveChangeSummary(*job.ArchiveVersion, latest, mapping.RevisionGroups),
	}
	var change *coordinateChange
	if hasAtomicModelChange(*job.ArchiveVersion, latest, mapping.RevisionGroups) {
		var reason string
		change, reason, err = s.planCoordinateChange(
			ctx, *currentRevision, pdbID, latest, details.RevisionHistory, mapping.RevisionGroups,
		)
		if err != nil {
			return dataSyncOutcome{}, fmt.Errorf("plan coordinate change: %w", err)
		}
		if reason != "" {
			outcome, err := s.applyWithoutCoordinateChange(
				ctx, *currentRevision, details, currentMetrics, desiredMetrics, metricKeys, source, reason,
			)
			if err != nil {
				return outcomeOfFailedApply(err, source)
			}
			return outcome, nil
		}
	}
	if err := s.applyArchiveVersion(
		ctx, *currentRevision, details, currentMetrics, desiredMetrics, metricKeys, source, change,
	); err != nil {
		return outcomeOfFailedApply(err, source)
	}
	return dataSyncOutcome{archiveVersion: &latest}, nil
}

// handleModelWithoutActiveRevision decides what the job of a model with no active revision does.
// The job stops for good when its entry or model was deleted. Otherwise lookupErr fails the run,
// which is retried within the hour.
func (s *modelSyncStrategy) handleModelWithoutActiveRevision(
	ctx context.Context,
	entryID string,
	modelID string,
	lookupErr error,
) (dataSyncOutcome, error) {
	entry, err := s.database.Entries.GetStatus(ctx, entryID)
	if err != nil {
		return dataSyncOutcome{}, fmt.Errorf("get entry status: %w", err)
	}
	switch entry.State {
	case models.EntryStateDeleted:
		return dataSyncOutcome{stopReason: models.DataSyncStopReasonEntryDeleted}, nil
	case models.EntryStateNew, models.EntryStateActive:
		// The model's own state decides below.
	default:
		return dataSyncOutcome{}, fmt.Errorf("unknown entry state: %s", entry.State)
	}

	modelState, err := s.database.Models.GetState(ctx, modelID)
	if err != nil {
		return dataSyncOutcome{}, fmt.Errorf("get model state: %w", err)
	}
	switch modelState {
	case models.ModelStateDeleted:
		return dataSyncOutcome{stopReason: models.DataSyncStopReasonModelDeleted}, nil
	case models.ModelStateNew, models.ModelStateActive:
		return dataSyncOutcome{}, fmt.Errorf("get current model revision: %w", lookupErr)
	default:
		return dataSyncOutcome{}, fmt.Errorf("unknown model state: %s", modelState)
	}
}

// applyWithoutCoordinateChange applies a version whose coordinate change must wait: every other
// value is applied, the previous coordinate file stays linked, and the version is not recorded,
// so a later run makes the coordinate change.
func (s *modelSyncStrategy) applyWithoutCoordinateChange(
	ctx context.Context,
	currentRevision models.ModelRevision,
	details rcsb.EntryDetails,
	currentMetrics []models.Metric,
	desiredMetrics []models.Metric,
	metricKeys []models.MetricKey,
	source archiveRevisionSource,
	reason string,
) (dataSyncOutcome, error) {
	s.logger.Warn(
		"data sync left the RCSB coordinate change for a later run; the version stays unrecorded",
		"entry_id", currentRevision.EntryID,
		"model_id", currentRevision.ModelID,
		"pdb_id", source.pdbID,
		"archive_version", source.version.Version,
		"reason", reason,
	)
	source.summary += coordinateFileKeptNote
	if err := s.applyArchiveVersion(
		ctx, currentRevision, details, currentMetrics, desiredMetrics, metricKeys, source, nil,
	); err != nil {
		return dataSyncOutcome{}, err
	}
	return dataSyncOutcome{}, nil
}

// applyArchiveVersion activates a sync revision with the archive's values when they differ from
// the active revision's, or when change replaces its coordinate file. Values and metrics a
// depositor typed stay as they are.
func (s *modelSyncStrategy) applyArchiveVersion(
	ctx context.Context,
	currentRevision models.ModelRevision,
	details rcsb.EntryDetails,
	currentMetrics []models.Metric,
	desiredMetrics []models.Metric,
	metricKeys []models.MetricKey,
	source archiveRevisionSource,
	change *coordinateChange,
) error {
	desiredRevision := models.ModelRevision{}
	applyRCSBModelDetails(&desiredRevision, details)
	residueData, err := s.archiveResidueData(
		ctx, source.pdbID, details.Identifiers.PolymerEntityIDs, currentRevision.Metadata.ResidueData,
	)
	if err != nil {
		return fmt.Errorf("build RCSB residue data for %s: %w", source.pdbID, err)
	}
	desiredRevision.Metadata.ResidueData = residueData
	keepDepositorModelFields(currentRevision, &desiredRevision)
	applyRCSBRelatedEntries(currentRevision, &desiredRevision, details)

	modelRevisionChanged, metricsChanged := compareModelUpdate(
		currentRevision,
		desiredRevision,
		currentMetrics,
		desiredMetrics,
		metricKeys,
	)
	if !modelRevisionChanged && !metricsChanged && change == nil {
		return nil
	}
	fieldErrors := modelUpdateErrors(desiredRevision, desiredMetrics, change)
	if err := s.validationMode.Check(ctx, s.logger, "data sync model "+currentRevision.ModelID, fieldErrors); err != nil {
		return fmt.Errorf("validate model update: %w", err)
	}

	if err := s.saveModelUpdate(
		ctx,
		currentRevision,
		desiredRevision,
		desiredMetrics,
		metricsChanged,
		metricKeys,
		source,
		change,
	); err != nil {
		return fmt.Errorf("save model update: %w", err)
	}
	return nil
}

// archiveResidueData is the residue data the archive gives a model whose residue data is now
// current: RCSB's per-residue values, without wwPDB's per-residue RSCC unless current already
// shows an rscc. Per-residue rscc is computed with mmtbx for every model type (#241), so RCSB's
// value is never added to a model that shows none; one a model already shows stays, at RCSB's
// value for the version applied, until a computed value replaces it. A new model has no current
// residue data.
func (s *modelSyncStrategy) archiveResidueData(
	ctx context.Context,
	pdbID string,
	polymerEntityIDs []string,
	current []models.ResidueData,
) ([]models.ResidueData, error) {
	residues, err := s.buildResidueData(ctx, pdbID, polymerEntityIDs)
	if err != nil {
		return nil, err
	}
	if showsRSCC(current) {
		return residues, nil
	}
	return withoutRSCC(residues), nil
}

func showsRSCC(residues []models.ResidueData) bool {
	return slices.ContainsFunc(residues, func(residue models.ResidueData) bool { return residue.RSCC != nil })
}

// withoutRSCC drops rscc from RCSB's residues and leaves out a residue left with no value, as
// RCSB's mapping leaves out one with none. It returns nil when no residue is left, as
// buildResidueData does, so a model with no residue data does not count as changed.
func withoutRSCC(residues []models.ResidueData) []models.ResidueData {
	var kept []models.ResidueData
	for _, residue := range residues {
		residue.RSCC = nil
		if residue.BIso == nil && residue.Occupancy == nil {
			continue
		}
		kept = append(kept, residue)
	}
	return kept
}

// buildResidueData reads RCSB's per-residue values (rscc, b_iso, occupancy) of the entry's
// polymer instances, wwPDB's per-residue RSCC included; archiveResidueData decides what a model
// keeps.
func (s *modelSyncStrategy) buildResidueData(
	ctx context.Context,
	pdbID string,
	polymerEntityIDs []string,
) ([]models.ResidueData, error) {
	var residues []models.ResidueData
	for _, entityID := range normalizedUniqueStrings(polymerEntityIDs) {
		entity, err := s.rcsbClient.GetPolymerEntityDetails(ctx, pdbID, entityID)
		if err != nil {
			return nil, fmt.Errorf("get polymer entity %s_%s: %w", pdbID, entityID, err)
		}
		for _, asymID := range normalizedUniqueStrings(entity.Identifiers.AsymIDs) {
			instance, err := s.rcsbClient.GetPolymerEntityInstanceDetails(ctx, pdbID, asymID)
			if err != nil {
				return nil, fmt.Errorf("get polymer entity instance %s.%s: %w", pdbID, asymID, err)
			}
			residues = append(residues, residueDataFromRCSB(entity, instance, asymID)...)
		}
	}
	sort.Slice(residues, func(first int, second int) bool {
		if residues[first].LabelAsymID != residues[second].LabelAsymID {
			return residues[first].LabelAsymID < residues[second].LabelAsymID
		}
		if residues[first].LabelSeqID != residues[second].LabelSeqID {
			return residues[first].LabelSeqID < residues[second].LabelSeqID
		}
		return stringValue(residues[first].LabelAltID) < stringValue(residues[second].LabelAltID)
	})
	return residues, nil
}

// fillMissingResidueData gives an archive model whose active revision has no residue data the
// residue data RCSB serves now, without wwPDB's per-residue RSCC (archiveResidueData), in a sync
// revision that changes nothing else. Creating an archive model builds none, and a job's first
// run only records RCSB's version (decision D2).
// A failed read and residue data that breaks the schema rules are logged and left to the next
// run, so the fill never keeps a run from recording the version. Saving can still fail the run.
func (s *modelSyncStrategy) fillMissingResidueData(
	ctx context.Context,
	currentRevision models.ModelRevision,
	details rcsb.EntryDetails,
	source archiveRevisionSource,
) error {
	if len(currentRevision.Metadata.ResidueData) > 0 ||
		currentRevision.FieldSources.IsUserSupplied(models.ModelFieldResidueData) {
		return nil
	}
	residueData, err := s.archiveResidueData(
		ctx, source.pdbID, details.Identifiers.PolymerEntityIDs, currentRevision.Metadata.ResidueData,
	)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("build RCSB residue data for %s: %w", source.pdbID, err)
		}
		s.logger.Warn(
			"data sync could not read RCSB residue data; the next run tries again",
			"entry_id", currentRevision.EntryID,
			"model_id", currentRevision.ModelID,
			"pdb_id", source.pdbID,
			"err", err,
		)
		return nil
	}
	if len(residueData) == 0 {
		return nil
	}
	filled := models.ModelRevision{Metadata: models.ModelMetadata{ResidueData: residueData}}
	fieldErrors := modelUpdateErrors(filled, nil, nil)
	if err := s.validationMode.Check(ctx, s.logger, "data sync model "+currentRevision.ModelID, fieldErrors); err != nil {
		var validationError *validation.Error
		if !errors.As(err, &validationError) {
			return fmt.Errorf("validate residue data fill: %w", err)
		}
		s.logger.Warn(
			"data sync left RCSB residue data that breaks the schema rules unfilled; the next run tries again",
			"entry_id", currentRevision.EntryID,
			"model_id", currentRevision.ModelID,
			"pdb_id", source.pdbID,
			"errors", describeFieldErrors(validationError.Fields),
		)
		return nil
	}
	if err := s.saveResidueDataFill(ctx, currentRevision, residueData, source); err != nil {
		return fmt.Errorf("save residue data fill: %w", err)
	}
	return nil
}

// saveResidueDataFill activates a sync revision that is the active revision with residueData
// added. It saves the revision the way saveModelUpdate does (entry lock, parent still active,
// the parent's artifact, run and metric links, search index), but keeps every other field's
// value and source: saveModelUpdate marks every synced field as read at source's version,
// which a fill does not read.
func (s *modelSyncStrategy) saveResidueDataFill(
	ctx context.Context,
	currentRevision models.ModelRevision,
	residueData []models.ResidueData,
	source archiveRevisionSource,
) error {
	now := s.now()
	parentRevisionID := currentRevision.ID
	revision := currentRevision
	revision.Metadata.ResidueData = residueData
	revision.FieldSources = residueDataFillFieldSources(currentRevision.FieldSources, source, now)
	revision.ParentRevisionID = new(parentRevisionID)
	revision.ID = uuid.New()
	revision.RevisionNumber = nil
	revision.State = models.RevisionStateInReview
	revision.ChangeSummary = new(source.summary)
	revision.PublishedAt = nil
	revision.IdempotencyKey = nil
	revision.CreatedBy = dataSyncUserID
	revision.CreatedAt = now
	revision.UpdatedAt = now

	if err := s.database.Do(ctx, func(ctx context.Context) error {
		if err := s.database.Entries.Lock(ctx, currentRevision.EntryID); err != nil {
			return fmt.Errorf("lock entry: %w", err)
		}
		activeRevision, err := s.database.Models.Get(ctx, db.ModelRevisionFilters{
			EntryID: &currentRevision.EntryID,
			ModelID: &currentRevision.ModelID,
			State:   new(models.RevisionStateActive),
		})
		if err != nil {
			return fmt.Errorf("get active parent revision: %w", err)
		}
		if activeRevision.ID != parentRevisionID {
			return fmt.Errorf("model revision parent is no longer active: %w", db.ErrModelRevisionConflict)
		}
		createdRevision, err := s.database.Models.Create(ctx, currentRevision.EntryID, revision)
		if err != nil {
			return fmt.Errorf("create model revision: %w", err)
		}
		if err := s.saveModelRevisionData(ctx, parentRevisionID, createdRevision.ID, nil, false, nil, nil, now); err != nil {
			return fmt.Errorf("save model revision data: %w", err)
		}
		activatedRevision, err := s.database.Models.ActivateRevision(ctx, createdRevision.ID)
		if err != nil {
			return fmt.Errorf("activate model revision: %w", err)
		}
		if err := s.database.EntrySearch.DeleteModelRevision(ctx, currentRevision); err != nil {
			return fmt.Errorf("remove previous model revision from search index: %w", err)
		}
		if err := s.database.EntrySearch.IndexModelRevision(ctx, *activatedRevision); err != nil {
			return fmt.Errorf("index active model revision: %w", err)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("save model revision update: %w", err)
	}

	s.logger.Info(
		"data sync filled model residue data",
		"entry_id", currentRevision.EntryID,
		"model_id", currentRevision.ModelID,
		"revision_id", revision.ID,
		"pdb_id", source.pdbID,
		"archive_version", source.version.Version,
		"residues", len(residueData),
	)
	return nil
}

// residueDataFillSummary is the change_summary of a revision fillMissingResidueData creates.
func residueDataFillSummary(version models.ArchiveVersion) string {
	return archiveChangeSummary(version, version, nil) + ": per-residue values added"
}

func compareModelUpdate(
	currentRevision models.ModelRevision,
	desiredRevision models.ModelRevision,
	currentMetrics []models.Metric,
	desiredMetrics []models.Metric,
	metricKeys []models.MetricKey,
) (bool, bool) {
	modelRevisionChanged := !reflect.DeepEqual(currentRevision.Metadata.Authors, desiredRevision.Metadata.Authors) ||
		!reflect.DeepEqual(currentRevision.Metadata.Details, desiredRevision.Metadata.Details) ||
		!reflect.DeepEqual(currentRevision.Metadata.Affiliation, desiredRevision.Metadata.Affiliation) ||
		!reflect.DeepEqual(currentRevision.Metadata.AtomCount, desiredRevision.Metadata.AtomCount) ||
		!reflect.DeepEqual(currentRevision.Metadata.ModeledResidues, desiredRevision.Metadata.ModeledResidues) ||
		!reflect.DeepEqual(currentRevision.Metadata.UniqueProteinChains, desiredRevision.Metadata.UniqueProteinChains) ||
		!reflect.DeepEqual(currentRevision.Metadata.UnmodeledFraction, desiredRevision.Metadata.UnmodeledFraction) ||
		!reflect.DeepEqual(currentRevision.Metadata.Ligands, desiredRevision.Metadata.Ligands) ||
		!reflect.DeepEqual(currentRevision.Metadata.ResidueData, desiredRevision.Metadata.ResidueData) ||
		!reflect.DeepEqual(currentRevision.Metadata.RelatedEntries, desiredRevision.Metadata.RelatedEntries)
	metricsChanged := !modelMetricsHaveSameData(currentMetrics, desiredMetrics, metricKeys)
	return modelRevisionChanged, metricsChanged
}

func (s *modelSyncStrategy) saveModelUpdate(
	ctx context.Context,
	currentRevision models.ModelRevision,
	desiredRevision models.ModelRevision,
	desiredMetrics []models.Metric,
	metricsChanged bool,
	metricKeys []models.MetricKey,
	source archiveRevisionSource,
	change *coordinateChange,
) error {
	now := s.now()
	parentRevisionID := currentRevision.ID
	revision := currentRevision
	revision.Metadata.Authors = desiredRevision.Metadata.Authors
	revision.Metadata.Details = desiredRevision.Metadata.Details
	revision.Metadata.Affiliation = desiredRevision.Metadata.Affiliation
	revision.Metadata.AtomCount = desiredRevision.Metadata.AtomCount
	revision.Metadata.ModeledResidues = desiredRevision.Metadata.ModeledResidues
	revision.Metadata.UniqueProteinChains = desiredRevision.Metadata.UniqueProteinChains
	revision.Metadata.UnmodeledFraction = desiredRevision.Metadata.UnmodeledFraction
	revision.Metadata.Ligands = desiredRevision.Metadata.Ligands
	revision.Metadata.ResidueData = desiredRevision.Metadata.ResidueData
	revision.Metadata.RelatedEntries = desiredRevision.Metadata.RelatedEntries
	revision.FieldSources = archiveModelFieldSources(
		currentRevision.FieldSources, source, now, metricKeys, currentRevision.Metadata.HasArchiveOrigin(),
	)
	revision.ParentRevisionID = new(parentRevisionID)
	revision.ID = uuid.New()
	revision.RevisionNumber = nil
	revision.State = models.RevisionStateInReview
	revision.ChangeSummary = new(source.summary)
	revision.PublishedAt = nil
	revision.IdempotencyKey = nil
	revision.CreatedBy = dataSyncUserID
	revision.CreatedAt = now
	revision.UpdatedAt = now
	if change != nil {
		revision.PrimaryArtifactID = coordinatePrimaryArtifact(
			currentRevision.PrimaryArtifactID, change.previous.ID, change.replacement.ID,
		)
		revision.Metadata.AltLocFraction = coordinateAltlocFraction(
			currentRevision.Metadata.AltLocFraction, currentRevision.PrimaryArtifactID, change.previous.ID,
		)
	}

	if err := s.database.Do(ctx, func(ctx context.Context) error {
		if err := s.database.Entries.Lock(ctx, currentRevision.EntryID); err != nil {
			return fmt.Errorf("lock entry: %w", err)
		}
		activeRevision, err := s.database.Models.Get(ctx, db.ModelRevisionFilters{
			EntryID: &currentRevision.EntryID,
			ModelID: &currentRevision.ModelID,
			State:   new(models.RevisionStateActive),
		})
		if err != nil {
			return fmt.Errorf("get active parent revision: %w", err)
		}
		if activeRevision.ID != parentRevisionID {
			return fmt.Errorf("model revision parent is no longer active: %w", db.ErrModelRevisionConflict)
		}

		if change != nil {
			if _, err := s.database.Artifacts.Create(ctx, change.replacement); err != nil {
				return fmt.Errorf("create new coordinate file: %w", err)
			}
		}
		createdRevision, err := s.database.Models.Create(ctx, currentRevision.EntryID, revision)
		if err != nil {
			return fmt.Errorf("create model revision: %w", err)
		}
		if err := s.saveModelRevisionData(
			ctx,
			parentRevisionID,
			createdRevision.ID,
			desiredMetrics,
			metricsChanged,
			metricKeys,
			change,
			now,
		); err != nil {
			return fmt.Errorf("save model revision data: %w", err)
		}
		activatedRevision, err := s.database.Models.ActivateRevision(ctx, createdRevision.ID)
		if err != nil {
			return fmt.Errorf("activate model revision: %w", err)
		}
		if err := s.database.EntrySearch.DeleteModelRevision(ctx, currentRevision); err != nil {
			return fmt.Errorf("remove previous model revision from search index: %w", err)
		}
		if err := s.database.EntrySearch.IndexModelRevision(ctx, *activatedRevision); err != nil {
			return fmt.Errorf("index active model revision: %w", err)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("save model revision update: %w", err)
	}

	attributes := []any{
		"entry_id", currentRevision.EntryID,
		"model_id", currentRevision.ModelID,
		"revision_id", revision.ID,
		"change_summary", source.summary,
	}
	if change != nil {
		attributes = append(attributes,
			"previous_coordinate_artifact_id", change.previous.ID,
			"coordinate_artifact_id", change.replacement.ID,
		)
	}
	s.logger.Info("data sync model revision activated", attributes...)
	return nil
}

// saveModelRevisionData gives a sync revision its parent's artifact, run and metric links, with
// the coordinate file replaced when change is set and the archive metrics replaced when they
// changed.
func (s *modelSyncStrategy) saveModelRevisionData(
	ctx context.Context,
	fromRevisionID uuid.UUID,
	toRevisionID uuid.UUID,
	desiredMetrics []models.Metric,
	metricsChanged bool,
	metricKeys []models.MetricKey,
	change *coordinateChange,
	createdAt time.Time,
) error {
	if err := s.saveArtifactLinks(ctx, fromRevisionID, toRevisionID, change); err != nil {
		return fmt.Errorf("save artifact links: %w", err)
	}
	if err := s.database.Runs.CopyModelRevisionLinks(ctx, fromRevisionID, toRevisionID); err != nil {
		return fmt.Errorf("copy run links: %w", err)
	}
	if !metricsChanged {
		if err := s.database.Metrics.CopyModelRevisionLinks(ctx, fromRevisionID, toRevisionID); err != nil {
			return fmt.Errorf("copy metric links: %w", err)
		}
		return nil
	}

	if err := s.database.Metrics.CopyModelRevisionLinksExcludingKeys(
		ctx, fromRevisionID, toRevisionID, metricKeys,
	); err != nil {
		return fmt.Errorf("copy metric links the sync does not replace: %w", err)
	}
	for _, desiredMetric := range desiredMetrics {
		desiredMetric.ID = uuid.New()
		desiredMetric.CreatedAt = createdAt
		createdMetric, err := s.database.Metrics.Create(ctx, desiredMetric)
		if err != nil {
			return fmt.Errorf("create metric %s: %w", desiredMetric.Key, err)
		}
		if err := s.database.Metrics.AttachToModelRevision(ctx, toRevisionID, createdMetric.ID); err != nil {
			return fmt.Errorf("attach metric %s: %w", desiredMetric.Key, err)
		}
	}
	return nil
}

func (s *modelSyncStrategy) saveArtifactLinks(
	ctx context.Context,
	fromRevisionID uuid.UUID,
	toRevisionID uuid.UUID,
	change *coordinateChange,
) error {
	if change == nil {
		if err := s.database.Artifacts.CopyModelRevisionLinks(ctx, fromRevisionID, toRevisionID); err != nil {
			return fmt.Errorf("copy artifact links: %w", err)
		}
		return nil
	}
	parentLinks, err := s.database.Artifacts.ModelRevisionArtifactIDs(ctx, fromRevisionID)
	if err != nil {
		return fmt.Errorf("list parent artifact links: %w", err)
	}
	for _, artifactID := range coordinateArtifactLinks(parentLinks, change.previous.ID, change.replacement.ID) {
		if err := s.database.Artifacts.AttachToModelRevision(ctx, toRevisionID, artifactID); err != nil {
			return fmt.Errorf("link artifact %s: %w", artifactID, err)
		}
	}
	return nil
}

func modelMetricsHaveSameData(current []models.Metric, desired []models.Metric, keys []models.MetricKey) bool {
	current = metricsWithKeys(current, keys)
	desired = metricsWithKeys(desired, keys)
	if len(current) != len(desired) {
		return false
	}
	for index := range desired {
		if current[index].Key != desired[index].Key || current[index].Value != desired[index].Value {
			return false
		}
	}
	return true
}

// metricsWithKeys returns the metrics whose key is one of keys, sorted by key and value.
func metricsWithKeys(metrics []models.Metric, keys []models.MetricKey) []models.Metric {
	result := make([]models.Metric, 0, len(metrics))
	for _, metric := range metrics {
		if slices.Contains(keys, metric.Key) {
			result = append(result, metric)
		}
	}
	sort.Slice(result, func(first int, second int) bool {
		if result[first].Key != result[second].Key {
			return result[first].Key < result[second].Key
		}
		return result[first].Value < result[second].Value
	})
	return result
}

// modelUpdateErrors checks the values the sync takes from RCSB, and the coordinate file it
// creates when change is not nil, with the rules that apply to API submissions. Pointers
// address the model revision; the new coordinate file is at coordinateFilePointer. Synced
// metrics are archive values, so the accession is their provenance and software stays optional.
func modelUpdateErrors(
	revision models.ModelRevision,
	metrics []models.Metric,
	change *coordinateChange,
) []validation.FieldError {
	fieldErrors := validation.ModelMetadata(validation.Root.Field("metadata"), revision.Metadata)
	fieldErrors = append(fieldErrors, validation.Metrics(validation.Root.Field("metrics"), metrics)...)
	if change != nil {
		fieldErrors = append(fieldErrors, coordinateFileErrors(change.replacement)...)
	}
	return fieldErrors
}

// metricSoftwareFill is software the archive names for a stored metric that has none.
type metricSoftwareFill struct {
	metricID        uuid.UUID
	softwareName    string
	softwareVersion *string
}

// metricSoftwareFills returns the archive's software for the stored metrics with keys that name
// none, when stored and archive values are the same; it never replaces named software.
func metricSoftwareFills(current []models.Metric, desired []models.Metric, keys []models.MetricKey) []metricSoftwareFill {
	current = metricsWithKeys(current, keys)
	desired = metricsWithKeys(desired, keys)
	if !modelMetricsHaveSameData(current, desired, keys) {
		return nil
	}
	var fills []metricSoftwareFill
	for index, stored := range current {
		archived := desired[index]
		if stored.SoftwareName != nil || archived.SoftwareName == nil {
			continue
		}
		fills = append(fills, metricSoftwareFill{
			metricID:        stored.ID,
			softwareName:    *archived.SoftwareName,
			softwareVersion: archived.SoftwareVersion,
		})
	}
	return fills
}

func (s *modelSyncStrategy) fillMetricSoftware(ctx context.Context, modelID string, fills []metricSoftwareFill) error {
	filled := 0
	for _, fill := range fills {
		updated, err := s.database.Metrics.FillMissingSoftware(ctx, fill.metricID, fill.softwareName, fill.softwareVersion)
		if err != nil {
			return fmt.Errorf("fill software of metric %s: %w", fill.metricID, err)
		}
		if updated {
			filled++
		}
	}
	if filled > 0 {
		s.logger.Info("data sync filled archive metric software", "model_id", modelID, "metrics", filled)
	}
	return nil
}

func applyRCSBModelDetails(revision *models.ModelRevision, details rcsb.EntryDetails) {
	metadata := archivemodels.ModelMetadata(archive.MapModel(details))
	revision.Metadata.Authors = metadata.Authors
	revision.Metadata.Details = metadata.Details
	revision.Metadata.Affiliation = metadata.Affiliation
	revision.Metadata.AtomCount = metadata.AtomCount
	revision.Metadata.ModeledResidues = metadata.ModeledResidues
	revision.Metadata.UniqueProteinChains = metadata.UniqueProteinChains
	revision.Metadata.UnmodeledFraction = metadata.UnmodeledFraction
	revision.Metadata.Ligands = metadata.Ligands
}

// applyRCSBRelatedEntries gives a model naming the archive as its origin the archive's related
// entries. Only such a model syncs them, so a Deposited model gets no new revision for them.
func applyRCSBRelatedEntries(current models.ModelRevision, desired *models.ModelRevision, details rcsb.EntryDetails) {
	desired.Metadata.RelatedEntries = current.Metadata.RelatedEntries
	if current.Metadata.HasArchiveOrigin() && !current.FieldSources.IsUserSupplied(models.ModelFieldRelatedEntries) {
		desired.Metadata.RelatedEntries = archivemodels.ModelMetadata(archive.MapModel(details)).RelatedEntries
	}
}

func modelMetricsFromRCSB(details rcsb.EntryDetails) []models.Metric {
	return archivemodels.Metrics(archive.MapModel(details))
}

func modelTypeName(modelType *models.StructureModelType) string {
	if modelType == nil {
		return ""
	}
	return string(*modelType)
}
