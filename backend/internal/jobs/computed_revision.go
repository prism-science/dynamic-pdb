package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/validation"
)

// ComputedRevisionWriter turns values a job computed for a model into a new active revision of
// that model: one Write is one model, one transaction and one new revision. It decides nothing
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
	// Recheck, when set, runs in the write's transaction under the entry lock, after the other
	// checks, with the base revision as the transaction reads it. It lets the caller check again
	// that what it computed from still holds. False writes nothing (ComputedPreconditionFailed).
	Recheck func(ctx context.Context, base models.ModelRevision) (bool, error)
}

// ComputedMetadataField is a model metadata field a computed revision may set. The set is closed:
// a new field is a new case in each switch below.
type ComputedMetadataField string

const (
	// ComputedMetadataAltLocFraction is metadata.altloc_fraction: a float64 between 0 and 1.
	ComputedMetadataAltLocFraction ComputedMetadataField = "altloc_fraction"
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
	// ComputedPreconditionFailed: a metadata value's Previous no longer matches the base
	// revision, or Recheck returned false.
	ComputedPreconditionFailed ComputedStatus = "precondition_failed"
)

// ComputedOutcome is the result of a Write.
type ComputedOutcome struct {
	Status ComputedStatus
	// RevisionID is the new revision, set when Status is ComputedWritten.
	RevisionID uuid.UUID
}

// Write checks change, then in one transaction checks it again against the model as the
// transaction reads it and, when every check holds, makes and activates the new revision. A check
// that fails under the lock is an outcome, with nothing written; a change that is wrong in itself
// is an error.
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
	if outcome.Status == ComputedWritten {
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
	for _, value := range change.Metadata {
		if !sameComputedValue(value.Field.current(base.Metadata), value.Previous) {
			return ComputedOutcome{Status: ComputedPreconditionFailed}, nil
		}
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
	if err := w.database.Metrics.CopyModelRevisionLinks(ctx, base.ID, created.ID); err != nil {
		return ComputedOutcome{}, fmt.Errorf("copy metric links: %w", err)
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
	return ComputedOutcome{Status: ComputedWritten, RevisionID: activated.ID}, nil
}

// checkBase returns the base revision when the entry is active, the model is not deleted, the
// base is still the model's active revision and no revision of the model waits for review.
// Otherwise it returns the status that says why not.
func (w *ComputedRevisionWriter) checkBase(
	ctx context.Context,
	change ComputedChange,
) (*models.ModelRevision, ComputedStatus, error) {
	entry, err := w.database.Entries.GetStatus(ctx, change.EntryID)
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

	modelState, err := w.database.Models.GetState(ctx, change.ModelID)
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

	base, err := w.database.Models.Get(ctx, db.ModelRevisionFilters{
		EntryID: &change.EntryID,
		ModelID: &change.ModelID,
		State:   new(models.RevisionStateActive),
	})
	if errors.Is(err, db.ErrModelRevisionNotFound) {
		return nil, ComputedBaseChanged, nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("get active model revision: %w", err)
	}
	if base.ID != change.BaseRevisionID {
		return nil, ComputedBaseChanged, nil
	}

	inReview, _, err := w.database.Models.CountCapped(ctx, db.ModelRevisionFilters{
		ModelID: &change.ModelID,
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
	case len(change.Metadata) == 0:
		return errors.New("no computed value to write")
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
