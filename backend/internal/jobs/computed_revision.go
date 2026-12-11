package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/validation"
)

// ComputedRevisionWriter turns values a job computed for a model into a new active revision of
// that model: one Write is one model, one transaction and one new revision. A change whose only
// new values are residue sets (ComputedChange.ResidueSets) makes no revision: its runs and sets are
// stored under the same checks, linked to no revision. It decides nothing
// about which models to change; the caller does, and Write checks the caller's view again under
// the entry lock before it writes.
//
// The new revision is made the way the archive sync makes one (modelSyncStrategy.saveModelUpdate):
// a copy of the active revision with the computed values, its file, run and metric links, the same
// field sources, created by the system user, then activated, with the search row moved to it. The
// old revision is archived.
type ComputedRevisionWriter struct {
	database *db.DB
	logger   *slog.Logger
	now      func() time.Time
	pacer    *writePacer
}

// ComputedRevisionWriterOption configures a ComputedRevisionWriter.
type ComputedRevisionWriterOption func(*ComputedRevisionWriter) error

// WithMaxWritesPerSecond caps how many writes a second the writer starts. A Write that fails its
// validation does not count; one refused under the lock does.
func WithMaxWritesPerSecond(rate float64) ComputedRevisionWriterOption {
	return func(writer *ComputedRevisionWriter) error {
		if !(rate > 0) || math.IsInf(rate, 0) {
			return fmt.Errorf("writes a second must be a positive number, got %v", rate)
		}
		writer.pacer = &writePacer{
			interval: time.Duration(float64(time.Second) / rate),
			now:      writer.now,
			sleep:    sleepContext,
		}
		return nil
	}
}

func NewComputedRevisionWriter(
	database *db.DB,
	logger *slog.Logger,
	options ...ComputedRevisionWriterOption,
) (*ComputedRevisionWriter, error) {
	if database == nil {
		return nil, errors.New("database is nil")
	}
	if logger == nil {
		logger = slog.Default()
	}
	writer := &ComputedRevisionWriter{
		database: database,
		logger:   logger,
		now:      func() time.Time { return time.Now().UTC() },
	}
	for _, option := range options {
		if err := option(writer); err != nil {
			return nil, fmt.Errorf("computed revision writer: %w", err)
		}
	}
	return writer, nil
}

// ComputedChange is what one Write makes: a new revision of a model, from the active revision the
// values were computed from.
type ComputedChange struct {
	EntryID string
	ModelID string
	// BaseRevisionID is the active revision the values were computed from. Write writes nothing
	// when it is no longer the model's active revision.
	BaseRevisionID uuid.UUID
	// ChangeSummary is the new revision's change summary: what was computed, and from what.
	ChangeSummary string
	// Metadata are the metadata values the new revision gets, at most one per field.
	Metadata []ComputedMetadataValue
	// Runs are the runs the new revision gets, each with the files it read and the files it made.
	Runs []ComputedRun
	// Metrics are the metrics the new revision gets, at most one per key, each made by one of Runs.
	// The new revision keeps the base revision's other metrics.
	Metrics []ComputedMetric
	// RemovedMetrics are metrics of the base revision the new revision does not keep, at most one
	// per key, none with a key of Metrics: a value the caller computed earlier from files the base
	// revision no longer has, which its new run could not replace.
	RemovedMetrics []RemovedMetric
	// ResidueSets are residue rows of a model file that a run of Runs computed, at most one per file
	// and producer, each stored with that run (db.ResidueValueSets.StoreForRun). A change with no
	// metadata, metric or removal writes them without a new revision (residuesOnly).
	ResidueSets []ComputedResidueSet
	// Recheck, when set, runs in the write's transaction under the entry lock, after the other
	// checks, with the base revision as the transaction reads it. It lets the caller check again
	// that what it computed from still holds. False writes nothing (ComputedPreconditionFailed).
	Recheck func(ctx context.Context, base models.ModelRevision) (bool, error)
}

// ComputedResidueSet is residue rows of a model file (ArtifactID, one of the run's inputs) that the
// change's run RunRef computed.
type ComputedResidueSet struct {
	RunRef     string
	ArtifactID uuid.UUID
	Set        db.RunResidueValueSet
}

// residuesOnly reports whether the change's only new values are residue sets: it then needs no new
// revision, since a revision holds no residue set (they belong to the model file).
func (change ComputedChange) residuesOnly() bool {
	return len(change.Metadata) == 0 && len(change.Metrics) == 0 && len(change.RemovedMetrics) == 0 &&
		len(change.ResidueSets) > 0
}

// ComputedMetadataField is a model metadata field a computed revision may set. The set is closed:
// a new field is a new case in each switch below.
type ComputedMetadataField string

const (
	// ComputedMetadataAltLocFraction is metadata.altloc_fraction: a float64 between 0 and 1.
	ComputedMetadataAltLocFraction ComputedMetadataField = "altloc_fraction"
	// ComputedMetadataMemberCount is metadata.member_count: an int, 2 or more, on an Ensemble only.
	ComputedMetadataMemberCount ComputedMetadataField = "member_count"
)

// ComputedMetadataValue sets one metadata field.
type ComputedMetadataValue struct {
	Field ComputedMetadataField
	// Value is the field's new value, of the field's type; nil removes the field.
	Value any
	// Previous is the value the caller saw in the base revision, of the field's type; nil when
	// the field was absent. Write writes nothing when the base revision holds another value.
	Previous any
}

// ComputedRun is one run of a program that computed values of the change. The provenance rules
// (validation.ModelRuns) ask every run of a computed model for its software, its version, an
// input file and an output file, so every ComputedRun has them all.
type ComputedRun struct {
	// Ref names the run inside the change; a metric names the run that made it by its Ref.
	Ref             string
	Name            string
	SoftwareName    string
	SoftwareVersion string
	Command         string
	Parameters      map[string]any
	StartedAt       time.Time
	FinishedAt      time.Time
	// Inputs are files the run read. Each must be linked to the base revision.
	Inputs []uuid.UUID
	// Outputs are files the run made, already stored at their URI. Write creates them and links
	// them to the new revision.
	Outputs []ComputedFile
}

// ComputedFile is a file a run made.
type ComputedFile struct {
	ID        uuid.UUID
	Name      string
	Level     models.ArtifactLevel
	Type      models.ArtifactType
	Format    string
	URI       string
	SHA256    string
	SizeBytes int64
}

// ComputedMetric is one metric value a run made.
type ComputedMetric struct {
	Key   models.MetricKey
	Value float64
	// RunRef is the Ref of the run in the change that made the value.
	RunRef string
	// Replaces is the metric with this key the caller saw in the base revision; nil when it saw
	// none. Write writes nothing when the base revision holds another.
	Replaces *uuid.UUID
}

// RemovedMetric is a metric of the base revision the new revision does not keep.
type RemovedMetric struct {
	Key models.MetricKey
	// ID is the metric with this key the caller saw in the base revision. Write writes nothing
	// when the base revision holds another, or none.
	ID uuid.UUID
}

// ComputedStatus is what a Write did.
type ComputedStatus string

const (
	// ComputedWritten: the new revision is made and active.
	ComputedWritten ComputedStatus = "written"
	// ComputedBaseChanged: the base revision is no longer the model's active revision.
	ComputedBaseChanged ComputedStatus = "base_changed"
	// ComputedEntryNotActive: the entry is new or deleted.
	ComputedEntryNotActive ComputedStatus = "entry_not_active"
	// ComputedModelDeleted: the model is deleted.
	ComputedModelDeleted ComputedStatus = "model_deleted"
	// ComputedRevisionInReview: a revision of the model waits for review. A new active revision
	// would make it unapprovable, since its parent would no longer be active.
	ComputedRevisionInReview ComputedStatus = "revision_in_review"
	// ComputedPreconditionFailed: a metadata value's Previous, a metric's Replaces or a removed
	// metric's ID no longer matches the base revision, or Recheck returned false.
	ComputedPreconditionFailed ComputedStatus = "precondition_failed"
	// ComputedInputNotLinked: a run's input file is not linked to the base revision.
	ComputedInputNotLinked ComputedStatus = "input_not_linked"
)

// ComputedOutcome is the result of a Write.
type ComputedOutcome struct {
	Status ComputedStatus
	// RevisionID is the new revision, set when Status is ComputedWritten.
	RevisionID uuid.UUID
	// RunIDs and MetricIDs are the new runs and metrics, in the change's order, set when Status
	// is ComputedWritten.
	RunIDs    []uuid.UUID
	MetricIDs []uuid.UUID
}

// Write checks change, then in one transaction checks it again against the model as the
// transaction reads it and, when every check holds, makes and activates the new revision. A check
// that fails under the lock is an outcome, with nothing written; a change that is wrong in itself,
// or an archive metric for an archive model, is an error.
func (w *ComputedRevisionWriter) Write(ctx context.Context, change ComputedChange) (ComputedOutcome, error) {
	if err := change.validate(); err != nil {
		return ComputedOutcome{}, fmt.Errorf("computed change of model %s: %w", change.ModelID, err)
	}
	if w.pacer != nil {
		if err := w.pacer.wait(ctx); err != nil {
			return ComputedOutcome{}, fmt.Errorf("wait for the write rate: %w", err)
		}
	}
	var outcome ComputedOutcome
	err := w.database.Do(ctx, func(ctx context.Context) error {
		var err error
		outcome, err = w.write(ctx, change)
		return err
	})
	if err != nil {
		return ComputedOutcome{}, fmt.Errorf("write computed revision of model %s: %w", change.ModelID, err)
	}
	if outcome.Status == ComputedWritten && change.residuesOnly() {
		w.logger.InfoContext(ctx, "computed residue values stored without a new revision",
			"entry_id", change.EntryID,
			"model_id", change.ModelID,
			"revision_id", outcome.RevisionID,
			"run_ids", outcome.RunIDs,
		)
	} else if outcome.Status == ComputedWritten {
		w.logger.InfoContext(ctx, "computed model revision activated",
			"entry_id", change.EntryID,
			"model_id", change.ModelID,
			"base_revision_id", change.BaseRevisionID,
			"revision_id", outcome.RevisionID,
			"change_summary", change.ChangeSummary,
		)
	}
	return outcome, nil
}

// write runs in Write's transaction.
func (w *ComputedRevisionWriter) write(ctx context.Context, change ComputedChange) (ComputedOutcome, error) {
	if err := w.database.Entries.Lock(ctx, change.EntryID); err != nil {
		return ComputedOutcome{}, fmt.Errorf("lock entry: %w", err)
	}
	base, status, err := w.checkBase(ctx, change)
	if err != nil {
		return ComputedOutcome{}, fmt.Errorf("check base revision: %w", err)
	}
	if status != "" {
		return ComputedOutcome{Status: status}, nil
	}
	if err := change.checkArchiveMetrics(*base); err != nil {
		return ComputedOutcome{}, err
	}
	for _, value := range change.Metadata {
		if !sameComputedValue(value.Field.current(base.Metadata), value.Previous) {
			return ComputedOutcome{Status: ComputedPreconditionFailed}, nil
		}
	}
	status, err = w.checkRunsAndMetrics(ctx, *base, change)
	if err != nil {
		return ComputedOutcome{}, fmt.Errorf("check runs and metrics: %w", err)
	}
	if status != "" {
		return ComputedOutcome{Status: status}, nil
	}
	if change.Recheck != nil {
		holds, err := change.Recheck(ctx, *base)
		if err != nil {
			return ComputedOutcome{}, fmt.Errorf("recheck: %w", err)
		}
		if !holds {
			return ComputedOutcome{Status: ComputedPreconditionFailed}, nil
		}
	}
	if change.residuesOnly() {
		runs, runIDs, err := w.addRuns(ctx, nil, change)
		if err != nil {
			return ComputedOutcome{}, fmt.Errorf("add runs: %w", err)
		}
		if err := w.storeResidueSets(ctx, change, runs); err != nil {
			return ComputedOutcome{}, err
		}
		return ComputedOutcome{Status: ComputedWritten, RevisionID: base.ID, RunIDs: runIDs}, nil
	}

	revision, err := w.newRevision(*base, change)
	if err != nil {
		return ComputedOutcome{}, fmt.Errorf("new revision: %w", err)
	}
	created, err := w.database.Models.Create(ctx, base.EntryID, revision)
	if err != nil {
		return ComputedOutcome{}, fmt.Errorf("create model revision: %w", err)
	}
	if err := w.database.Artifacts.CopyModelRevisionLinks(ctx, base.ID, created.ID); err != nil {
		return ComputedOutcome{}, fmt.Errorf("copy artifact links: %w", err)
	}
	if err := w.database.Runs.CopyModelRevisionLinks(ctx, base.ID, created.ID); err != nil {
		return ComputedOutcome{}, fmt.Errorf("copy run links: %w", err)
	}
	excluded := append(change.metricKeys(), change.removedMetricKeys()...)
	if err := w.database.Metrics.CopyModelRevisionLinksExcludingKeys(ctx, base.ID, created.ID, excluded); err != nil {
		return ComputedOutcome{}, fmt.Errorf("copy metric links: %w", err)
	}
	// Links go on before activation: a published revision refuses new run links and run files.
	runs, runIDs, err := w.addRuns(ctx, &created.ID, change)
	if err != nil {
		return ComputedOutcome{}, fmt.Errorf("add runs: %w", err)
	}
	metricIDs, err := w.addMetrics(ctx, created.ID, change, runs)
	if err != nil {
		return ComputedOutcome{}, fmt.Errorf("add metrics: %w", err)
	}
	if err := w.storeResidueSets(ctx, change, runs); err != nil {
		return ComputedOutcome{}, err
	}
	activated, err := w.database.Models.ActivateRevision(ctx, created.ID)
	if err != nil {
		return ComputedOutcome{}, fmt.Errorf("activate model revision: %w", err)
	}
	if err := w.database.EntrySearch.DeleteModelRevision(ctx, *base); err != nil {
		return ComputedOutcome{}, fmt.Errorf("remove previous model revision from search index: %w", err)
	}
	if err := w.database.EntrySearch.IndexModelRevision(ctx, *activated); err != nil {
		return ComputedOutcome{}, fmt.Errorf("index active model revision: %w", err)
	}
	return ComputedOutcome{Status: ComputedWritten, RevisionID: activated.ID, RunIDs: runIDs, MetricIDs: metricIDs}, nil
}

// checkRunsAndMetrics checks the change's runs and metrics against the base revision: every run
// input is linked to it, for every metric key it holds the metric the caller saw (Replaces), or
// none when the caller saw none, and for every removed key it holds exactly the removed metric.
func (w *ComputedRevisionWriter) checkRunsAndMetrics(
	ctx context.Context,
	base models.ModelRevision,
	change ComputedChange,
) (ComputedStatus, error) {
	if len(change.Runs) > 0 {
		linked, err := w.database.Artifacts.ModelRevisionArtifactIDs(ctx, base.ID)
		if err != nil {
			return "", fmt.Errorf("list artifacts of the base revision: %w", err)
		}
		for _, run := range change.Runs {
			for _, input := range run.Inputs {
				if !slices.Contains(linked, input) {
					return ComputedInputNotLinked, nil
				}
			}
		}
	}
	keys := append(change.metricKeys(), change.removedMetricKeys()...)
	if len(keys) == 0 {
		return "", nil
	}
	held, err := w.database.Metrics.List(ctx, db.MetricFilters{ModelRevisionID: &base.ID, Keys: keys})
	if err != nil {
		return "", fmt.Errorf("list metrics of the base revision: %w", err)
	}
	heldIDs := func(key models.MetricKey) []uuid.UUID {
		var ids []uuid.UUID
		for _, heldMetric := range held {
			if heldMetric.Key == key {
				ids = append(ids, heldMetric.ID)
			}
		}
		return ids
	}
	for _, metric := range change.Metrics {
		ids := heldIDs(metric.Key)
		seen := len(ids) == 0
		if metric.Replaces != nil {
			seen = len(ids) == 1 && ids[0] == *metric.Replaces
		}
		if !seen {
			return ComputedPreconditionFailed, nil
		}
	}
	for _, removed := range change.RemovedMetrics {
		if ids := heldIDs(removed.Key); len(ids) != 1 || ids[0] != removed.ID {
			return ComputedPreconditionFailed, nil
		}
	}
	return "", nil
}

// addRuns creates the change's output files and runs, with the runs' file links, and links the
// runs and their output files to the new revision revisionID; to none when it is nil (a
// residues-only change). It returns the runs by Ref, and their IDs in the change's order.
func (w *ComputedRevisionWriter) addRuns(
	ctx context.Context,
	revisionID *uuid.UUID,
	change ComputedChange,
) (map[string]models.Run, []uuid.UUID, error) {
	now := w.now()
	systemUserID := uuid.MustParse(models.SystemUserID)
	runs := make(map[string]models.Run, len(change.Runs))
	// Nil, not empty, when the change has no runs: the outcome then says nothing new.
	var runIDs []uuid.UUID
	for _, computed := range change.Runs {
		for _, output := range computed.Outputs {
			if _, err := w.database.Artifacts.Create(ctx, output.artifact(systemUserID, now)); err != nil {
				return nil, nil, fmt.Errorf("create output file %s of run %s: %w", output.ID, computed.Ref, err)
			}
			if revisionID == nil {
				continue
			}
			if err := w.database.Artifacts.AttachToModelRevision(ctx, *revisionID, output.ID); err != nil {
				return nil, nil, fmt.Errorf("link output file %s: %w", output.ID, err)
			}
		}
		run, err := computed.run(systemUserID, now)
		if err != nil {
			return nil, nil, fmt.Errorf("run %s: %w", computed.Ref, err)
		}
		created, err := w.database.Runs.Create(ctx, run)
		if err != nil {
			return nil, nil, fmt.Errorf("create run %s: %w", computed.Ref, err)
		}
		if revisionID != nil {
			if err := w.database.Runs.AttachToModelRevision(ctx, *revisionID, created.ID); err != nil {
				return nil, nil, fmt.Errorf("link run %s: %w", computed.Ref, err)
			}
		}
		for _, input := range computed.Inputs {
			if err := w.database.Runs.AttachArtifact(ctx, created.ID, input, models.RunArtifactDirectionInput); err != nil {
				return nil, nil, fmt.Errorf("link input %s of run %s: %w", input, computed.Ref, err)
			}
		}
		for _, output := range computed.Outputs {
			if err := w.database.Runs.AttachArtifact(ctx, created.ID, output.ID, models.RunArtifactDirectionOutput); err != nil {
				return nil, nil, fmt.Errorf("link output %s of run %s: %w", output.ID, computed.Ref, err)
			}
		}
		runs[computed.Ref] = *created
		runIDs = append(runIDs, created.ID)
	}
	return runs, runIDs, nil
}

// storeResidueSets stores each of the change's residue sets with the run that made it (runs, by
// Ref, from addRuns).
func (w *ComputedRevisionWriter) storeResidueSets(ctx context.Context, change ComputedChange, runs map[string]models.Run) error {
	for _, computed := range change.ResidueSets {
		run, ok := runs[computed.RunRef]
		if !ok {
			return fmt.Errorf("residue set of %s names run %q, which was not created", computed.ArtifactID, computed.RunRef)
		}
		if err := w.database.ResidueValueSets.StoreForRun(ctx, computed.ArtifactID, computed.Set, run.ID); err != nil {
			return fmt.Errorf("store the %s residue set of %s: %w", computed.Set.Producer, computed.ArtifactID, err)
		}
	}
	return nil
}

// addMetrics creates the change's metrics, each with the software and ID of its run (runs, by
// Ref, from addRuns), and links them to the new revision. It returns their IDs in the change's
// order.
func (w *ComputedRevisionWriter) addMetrics(
	ctx context.Context,
	revisionID uuid.UUID,
	change ComputedChange,
	runs map[string]models.Run,
) ([]uuid.UUID, error) {
	now := w.now()
	// Nil, not empty, when the change has no metrics: the outcome then says nothing new.
	var metricIDs []uuid.UUID
	for _, computed := range change.Metrics {
		run := runs[computed.RunRef]
		id, err := uuid.NewV7()
		if err != nil {
			return nil, fmt.Errorf("new metric id: %w", err)
		}
		created, err := w.database.Metrics.Create(ctx, models.Metric{
			ID:              id,
			Key:             computed.Key,
			Value:           computed.Value,
			SoftwareName:    run.SoftwareName,
			SoftwareVersion: run.SoftwareVersion,
			RunID:           new(run.ID),
			CreatedAt:       now,
		})
		if err != nil {
			return nil, fmt.Errorf("create %s metric: %w", computed.Key, err)
		}
		if err := w.database.Metrics.AttachToModelRevision(ctx, revisionID, created.ID); err != nil {
			return nil, fmt.Errorf("link %s metric: %w", computed.Key, err)
		}
		metricIDs = append(metricIDs, created.ID)
	}
	return metricIDs, nil
}

// run is the run as stored, with a new time-ordered ID.
func (computed ComputedRun) run(createdBy uuid.UUID, now time.Time) (models.Run, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return models.Run{}, fmt.Errorf("new run id: %w", err)
	}
	parameters := computed.Parameters
	if parameters == nil {
		parameters = map[string]any{}
	}
	return models.Run{
		ID:              id,
		Name:            computed.Name,
		SoftwareName:    new(computed.SoftwareName),
		SoftwareVersion: new(computed.SoftwareVersion),
		Command:         new(computed.Command),
		Parameters:      parameters,
		Metadata:        map[string]any{},
		StartedAt:       new(computed.StartedAt),
		FinishedAt:      new(computed.FinishedAt),
		CreatedBy:       createdBy,
		CreatedAt:       now,
		UpdatedAt:       now,
	}, nil
}

// artifact is the output file as stored.
func (file ComputedFile) artifact(createdBy uuid.UUID, now time.Time) models.Artifact {
	return models.Artifact{
		ID:        file.ID,
		Name:      file.Name,
		Level:     file.Level,
		Type:      file.Type,
		URI:       new(file.URI),
		SHA256:    new(file.SHA256),
		Format:    new(file.Format),
		SizeBytes: new(file.SizeBytes),
		Metadata:  map[string]any{},
		CreatedBy: createdBy,
		CreatedAt: now,
	}
}

// metricKeys are the keys the change writes.
func (change ComputedChange) metricKeys() []models.MetricKey {
	keys := make([]models.MetricKey, 0, len(change.Metrics))
	for _, metric := range change.Metrics {
		keys = append(keys, metric.Key)
	}
	return keys
}

// removedMetricKeys are the keys the change removes.
func (change ComputedChange) removedMetricKeys() []models.MetricKey {
	keys := make([]models.MetricKey, 0, len(change.RemovedMetrics))
	for _, removed := range change.RemovedMetrics {
		keys = append(keys, removed.Key)
	}
	return keys
}

// checkBase returns the base revision when the entry is active, the model is not deleted, the
// base is still the model's active revision and no revision of the model waits for review.
// Otherwise it returns the status that says why not.
func (w *ComputedRevisionWriter) checkBase(
	ctx context.Context,
	change ComputedChange,
) (*models.ModelRevision, ComputedStatus, error) {
	return activeBaseRevision(ctx, w.database, change.EntryID, change.ModelID, change.BaseRevisionID)
}

// activeBaseRevision returns the model's active revision when the entry is active, the model is
// not deleted, that revision is still baseRevisionID and no revision of the model waits for
// review. Otherwise it returns the status that says why not. Run it in the transaction that
// writes the new revision, after taking the entry lock.
func activeBaseRevision(
	ctx context.Context,
	database *db.DB,
	entryID string,
	modelID string,
	baseRevisionID uuid.UUID,
) (*models.ModelRevision, ComputedStatus, error) {
	entry, err := database.Entries.GetStatus(ctx, entryID)
	if err != nil {
		return nil, "", fmt.Errorf("get entry status: %w", err)
	}
	switch entry.State {
	case models.EntryStateActive:
	case models.EntryStateNew, models.EntryStateDeleted:
		return nil, ComputedEntryNotActive, nil
	default:
		return nil, "", fmt.Errorf("unknown entry state: %s", entry.State)
	}

	modelState, err := database.Models.GetState(ctx, modelID)
	if err != nil {
		return nil, "", fmt.Errorf("get model state: %w", err)
	}
	switch modelState {
	case models.ModelStateActive, models.ModelStateNew:
	case models.ModelStateDeleted:
		return nil, ComputedModelDeleted, nil
	default:
		return nil, "", fmt.Errorf("unknown model state: %s", modelState)
	}

	base, err := database.Models.Get(ctx, db.ModelRevisionFilters{
		EntryID: &entryID,
		ModelID: &modelID,
		State:   new(models.RevisionStateActive),
	})
	if errors.Is(err, db.ErrModelRevisionNotFound) {
		return nil, ComputedBaseChanged, nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("get active model revision: %w", err)
	}
	if base.ID != baseRevisionID {
		return nil, ComputedBaseChanged, nil
	}

	inReview, _, err := database.Models.CountCapped(ctx, db.ModelRevisionFilters{
		ModelID: &modelID,
		State:   new(models.RevisionStateInReview),
	}, 1)
	if err != nil {
		return nil, "", fmt.Errorf("count model revisions in review: %w", err)
	}
	if inReview > 0 {
		return nil, ComputedRevisionInReview, nil
	}
	return base, "", nil
}

// newRevision is the base revision with the change's values, as a new revision waiting to be
// activated. Its ID is time-ordered, so the revisions of a bulk run go next to each other in the
// revision and link indexes: on a clone of the prod copy that cut a run's WAL by 15 to 35%.
func (w *ComputedRevisionWriter) newRevision(base models.ModelRevision, change ComputedChange) (models.ModelRevision, error) {
	now := w.now()
	revision := base
	for _, value := range change.Metadata {
		value.Field.apply(&revision.Metadata, value.Value)
	}
	if err := writtenFieldErrors(revision.Metadata, change.Metadata); err != nil {
		return models.ModelRevision{}, fmt.Errorf("check the new metadata: %w", err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return models.ModelRevision{}, fmt.Errorf("new revision id: %w", err)
	}
	revision.ID = id
	revision.ParentRevisionID = new(base.ID)
	revision.RevisionNumber = nil
	revision.State = models.RevisionStateInReview
	revision.ChangeSummary = new(change.ChangeSummary)
	revision.PublishedAt = nil
	revision.IdempotencyKey = nil
	revision.CreatedBy = uuid.MustParse(models.SystemUserID)
	revision.CreatedAt = now
	revision.UpdatedAt = now
	return revision, nil
}

// writtenFieldErrors checks the written fields with the rules every model revision meets. It looks
// at the whole new metadata, so a rule that depends on another field holds, and reports only the
// written fields, so an older value elsewhere in the revision does not stop the write.
func writtenFieldErrors(metadata models.ModelMetadata, values []ComputedMetadataValue) error {
	written := map[validation.Pointer]bool{}
	for _, value := range values {
		written[value.Field.pointer()] = true
	}
	var problems []string
	for _, fieldError := range validation.ModelMetadata(computedMetadataRoot, metadata) {
		if written[fieldError.Pointer] {
			problems = append(problems, fmt.Sprintf("%s %s", fieldError.Pointer, fieldError.Detail))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("computed values break the model rules: %s", strings.Join(problems, "; "))
	}
	return nil
}

var computedMetadataRoot = validation.Root.Field("metadata")

// validate checks the change in itself, before any database access. Each value meets the model
// rules on its own here, in a metadata that holds only the written values; newRevision checks them
// again in the whole new metadata.
func (change ComputedChange) validate() error {
	switch {
	case strings.TrimSpace(change.EntryID) == "":
		return errors.New("entry ID is empty")
	case strings.TrimSpace(change.ModelID) == "":
		return errors.New("model ID is empty")
	case change.BaseRevisionID == uuid.Nil:
		return errors.New("base revision ID is empty")
	case strings.TrimSpace(change.ChangeSummary) == "":
		return errors.New("change summary is empty")
	case len(change.Metadata) == 0 && len(change.Metrics) == 0 && len(change.RemovedMetrics) == 0 &&
		len(change.ResidueSets) == 0:
		return errors.New("no computed value to write")
	}
	if err := change.validateRuns(); err != nil {
		return fmt.Errorf("runs: %w", err)
	}
	if err := change.validateMetrics(); err != nil {
		return fmt.Errorf("metrics: %w", err)
	}
	if err := change.validateResidueSets(); err != nil {
		return fmt.Errorf("residue sets: %w", err)
	}
	fields := map[ComputedMetadataField]bool{}
	for _, value := range change.Metadata {
		if err := value.Field.checkValue(value.Value); err != nil {
			return fmt.Errorf("value of %s: %w", value.Field, err)
		}
		if err := value.Field.checkValue(value.Previous); err != nil {
			return fmt.Errorf("previous value of %s: %w", value.Field, err)
		}
		if fields[value.Field] {
			return fmt.Errorf("metadata field %s is set twice", value.Field)
		}
		fields[value.Field] = true
	}
	alone := models.ModelMetadata{}
	for _, value := range change.Metadata {
		value.Field.apply(&alone, value.Value)
	}
	if err := writtenFieldErrors(alone, change.Metadata); err != nil {
		return fmt.Errorf("check the written values: %w", err)
	}
	return nil
}

// validateRuns checks each run in itself: a unique Ref, a name, software and version, and at least
// one input and one output file, each input once in the run and each output once in the change.
func (change ComputedChange) validateRuns() error {
	refs := map[string]bool{}
	// Several runs may read the same file (the model's coordinate file); each output is a new file
	// that one run made, so it is neither another output nor any run's input.
	inputs := map[uuid.UUID]bool{}
	for _, run := range change.Runs {
		switch {
		case strings.TrimSpace(run.Ref) == "":
			return errors.New("a run has no ref")
		case refs[run.Ref]:
			return fmt.Errorf("run ref %s is used twice", run.Ref)
		case strings.TrimSpace(run.Name) == "":
			return fmt.Errorf("run %s has no name", run.Ref)
		case strings.TrimSpace(run.SoftwareName) == "" || strings.TrimSpace(run.SoftwareVersion) == "":
			return fmt.Errorf("run %s does not name its software and version", run.Ref)
		case len(run.Inputs) == 0 || len(run.Outputs) == 0:
			return fmt.Errorf("run %s needs at least one input and one output file", run.Ref)
		}
		refs[run.Ref] = true
		runInputs := map[uuid.UUID]bool{}
		for _, input := range run.Inputs {
			if input == uuid.Nil || runInputs[input] {
				return fmt.Errorf("run %s: input file %s is empty or listed twice", run.Ref, input)
			}
			runInputs[input] = true
			inputs[input] = true
		}
	}
	outputs := map[uuid.UUID]bool{}
	for _, run := range change.Runs {
		for _, output := range run.Outputs {
			if output.ID == uuid.Nil || outputs[output.ID] || inputs[output.ID] {
				return fmt.Errorf("run %s: output file %s is empty, listed twice or also an input", run.Ref, output.ID)
			}
			outputs[output.ID] = true
			if err := output.validate(); err != nil {
				return fmt.Errorf("run %s: output file %s: %w", run.Ref, output.ID, err)
			}
		}
	}
	return nil
}

// validateResidueSets checks each residue set against its run: the Ref of a run in the change
// that read the set's file, and one set per file and producer. In a residues-only change every run
// makes a set, since the change links its runs to no revision and a run without one would be lost.
func (change ComputedChange) validateResidueSets() error {
	runs := make(map[string]ComputedRun, len(change.Runs))
	for _, run := range change.Runs {
		runs[run.Ref] = run
	}
	type fileProducer struct {
		file     uuid.UUID
		producer string
	}
	stored := map[fileProducer]bool{}
	madeSet := map[string]bool{}
	for _, set := range change.ResidueSets {
		run, ok := runs[set.RunRef]
		key := fileProducer{file: set.ArtifactID, producer: string(set.Set.Producer)}
		switch {
		case !ok:
			return fmt.Errorf("the %s set of %s names run %q, which is not in the change", set.Set.Producer, set.ArtifactID, set.RunRef)
		case !slices.Contains(run.Inputs, set.ArtifactID):
			return fmt.Errorf("the %s set of %s: run %s did not read the file", set.Set.Producer, set.ArtifactID, set.RunRef)
		case stored[key]:
			return fmt.Errorf("the %s set of %s is set twice", set.Set.Producer, set.ArtifactID)
		}
		stored[key] = true
		madeSet[set.RunRef] = true
	}
	if !change.residuesOnly() {
		return nil
	}
	for _, run := range change.Runs {
		if !madeSet[run.Ref] {
			return fmt.Errorf("run %s makes no residue set in a change of residue sets only", run.Ref)
		}
	}
	return nil
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (file ComputedFile) validate() error {
	if err := file.Level.Validate(); err != nil {
		return fmt.Errorf("level: %w", err)
	}
	if err := file.Type.Validate(); err != nil {
		return fmt.Errorf("type: %w", err)
	}
	switch {
	case strings.TrimSpace(file.Name) == "":
		return errors.New("has no name")
	case strings.TrimSpace(file.URI) == "":
		return errors.New("has no URI")
	case strings.TrimSpace(file.Format) == "":
		return errors.New("has no format")
	case !sha256Hex.MatchString(file.SHA256):
		return fmt.Errorf("SHA-256 %q is not 64 lowercase hex digits", file.SHA256)
	case file.SizeBytes < 0:
		return fmt.Errorf("size %d is negative", file.SizeBytes)
	}
	return nil
}

// validateMetrics checks each metric in itself: a known key, once per change, a finite value, and
// the Ref of a run in the change; and each removed metric: a known key, once per change and not
// also written, and a metric ID. Whether the model may hold a computed archive metric depends on
// the model (checkArchiveMetrics).
func (change ComputedChange) validateMetrics() error {
	refs := map[string]bool{}
	for _, run := range change.Runs {
		refs[run.Ref] = true
	}
	keys := map[models.MetricKey]bool{}
	for _, metric := range change.Metrics {
		if err := metric.Key.Validate(); err != nil {
			return fmt.Errorf("metric: %w", err)
		}
		switch {
		case keys[metric.Key]:
			return fmt.Errorf("metric %s is set twice", metric.Key)
		case math.IsNaN(metric.Value) || math.IsInf(metric.Value, 0):
			return fmt.Errorf("metric %s value %v is not a finite number", metric.Key, metric.Value)
		case !refs[metric.RunRef]:
			return fmt.Errorf("metric %s names run %q, which is not in the change", metric.Key, metric.RunRef)
		case metric.Replaces != nil && *metric.Replaces == uuid.Nil:
			return fmt.Errorf("metric %s replaces an empty metric ID", metric.Key)
		}
		keys[metric.Key] = true
	}
	removed := map[models.MetricKey]bool{}
	for _, metric := range change.RemovedMetrics {
		if err := metric.Key.Validate(); err != nil {
			return fmt.Errorf("removed metric: %w", err)
		}
		switch {
		case keys[metric.Key]:
			return fmt.Errorf("metric %s is both written and removed", metric.Key)
		case removed[metric.Key]:
			return fmt.Errorf("metric %s is removed twice", metric.Key)
		case metric.ID == uuid.Nil:
			return fmt.Errorf("removed metric %s has an empty metric ID", metric.Key)
		}
		removed[metric.Key] = true
	}
	return nil
}

// checkArchiveMetrics refuses to write or remove an archive metric (models.ArchiveMetricKeys) of
// an archive model: the archive sync copies those from RCSB onto it, with their field sources. Any
// other model gets no archive values, so a computed one is its own.
func (change ComputedChange) checkArchiveMetrics(base models.ModelRevision) error {
	if !base.Metadata.IsArchiveModel() {
		return nil
	}
	keys := append(change.metricKeys(), change.removedMetricKeys()...)
	for _, key := range keys {
		if slices.Contains(models.ArchiveMetricKeys, key) {
			return fmt.Errorf("metric %s is an archive metric, which only the archive sync writes on an archive model",
				key)
		}
	}
	return nil
}

// checkValue checks that the field is known and value has its type; nil (no value) fits every
// known field.
func (field ComputedMetadataField) checkValue(value any) error {
	switch field {
	case ComputedMetadataAltLocFraction:
		if value == nil {
			return nil
		}
		fraction, ok := value.(float64)
		if !ok {
			return fmt.Errorf("is a %T, not a float64", value)
		}
		if math.IsNaN(fraction) || math.IsInf(fraction, 0) {
			return fmt.Errorf("%v is not a finite number", fraction)
		}
		return nil
	case ComputedMetadataMemberCount:
		if value == nil {
			return nil
		}
		if _, ok := value.(int); !ok {
			return fmt.Errorf("is a %T, not an int", value)
		}
		return nil
	default:
		return fmt.Errorf("unknown computed metadata field: %s", field)
	}
}

// current is the field's value in metadata, of the field's type; nil when it has none.
func (field ComputedMetadataField) current(metadata models.ModelMetadata) any {
	switch field {
	case ComputedMetadataAltLocFraction:
		if metadata.AltLocFraction == nil {
			return nil
		}
		return *metadata.AltLocFraction
	case ComputedMetadataMemberCount:
		if metadata.MemberCount == nil {
			return nil
		}
		return *metadata.MemberCount
	default:
		panic(fmt.Sprintf("unknown computed metadata field: %s", field))
	}
}

// apply sets the field in metadata; nil removes it. The value was checked by checkValue.
func (field ComputedMetadataField) apply(metadata *models.ModelMetadata, value any) {
	switch field {
	case ComputedMetadataAltLocFraction:
		if value == nil {
			metadata.AltLocFraction = nil
			return
		}
		metadata.AltLocFraction = new(value.(float64))
	case ComputedMetadataMemberCount:
		if value == nil {
			metadata.MemberCount = nil
			return
		}
		metadata.MemberCount = new(value.(int))
	default:
		panic(fmt.Sprintf("unknown computed metadata field: %s", field))
	}
}

func (field ComputedMetadataField) pointer() validation.Pointer {
	return computedMetadataRoot.Field(string(field))
}

// sameComputedValue compares two values of one field's type, nil meaning none.
func sameComputedValue(current any, previous any) bool {
	if current == nil || previous == nil {
		return current == nil && previous == nil
	}
	return current == previous
}

// writePacer spaces writes at least interval apart.
type writePacer struct {
	mu       sync.Mutex
	interval time.Duration
	// next is the earliest start of the next write.
	next  time.Time
	now   func() time.Time
	sleep func(ctx context.Context, pause time.Duration) error
}

// wait takes the next free start time and waits for it. It holds the lock only to take the
// time, so a caller whose context ends stops waiting at once, even while others wait.
func (p *writePacer) wait(ctx context.Context) error {
	p.mu.Lock()
	now := p.now()
	start := p.next
	if start.Before(now) {
		start = now
	}
	p.next = start.Add(p.interval)
	p.mu.Unlock()
	return p.sleep(ctx, start.Sub(now))
}
