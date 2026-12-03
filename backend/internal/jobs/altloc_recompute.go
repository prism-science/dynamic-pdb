package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/cif"
)

// altlocRecomputeSummaryPrefix starts the change summary of every revision the recompute makes;
// the restore finds them by it.
const altlocRecomputeSummaryPrefix = "altloc_fraction recomputed from the coordinate index"

// altlocRestoreSummaryPrefix starts the change summary of every revision the restore makes.
const altlocRestoreSummaryPrefix = "altloc_fraction restored to its value before the coordinate index recompute"

const altlocRecomputeLockName = "altloc-recompute"

// altlocLoggedSamples is how many would-be changes a dry run logs one by one.
const altlocLoggedSamples = 20

// AltlocRecomputeConfig configures one run of the altloc_fraction recompute.
type AltlocRecomputeConfig struct {
	// ModelType is the type of the models the run looks at: Deposited or Multiconformer.
	ModelType models.StructureModelType
	// Apply writes the new revisions. Without it the run writes nothing and reports what it would
	// change.
	Apply bool
	// Restore gives each model whose active revision the recompute made the value it had before,
	// as a new revision: the rollback.
	Restore bool
	// Limit caps the models one run changes; 0 means no cap.
	Limit int
	// Rate caps the models changed a second.
	Rate float64
	// PageSize is how many revisions one listing reads.
	PageSize int
}

// Validate checks a run's settings before the run starts. The model types are the ones whose files
// the coordinate index counts conformers of: Ensembles get no counts, and Single Conformer models
// have no alternate conformers to count.
func (c AltlocRecomputeConfig) Validate() error {
	switch c.ModelType {
	case models.StructureModelTypeDeposited, models.StructureModelTypeMulticonformer:
	case "":
		return errors.New("model type is required")
	default:
		return fmt.Errorf("unknown model type for the altloc recompute: %s", c.ModelType)
	}
	switch {
	case c.Limit < 0:
		return errors.New("limit must not be negative")
	case !(c.Rate > 0) || math.IsInf(c.Rate, 0):
		return errors.New("rate must be a positive number")
	case c.PageSize <= 0:
		return errors.New("page size must be positive")
	}
	return nil
}

// AltlocRecomputeJob gives the active models of one type (Deposited or Multiconformer) the
// altloc_fraction of the coordinate index: residues with 2 or more conformers ÷ residues of the
// model's primary file (multi_conformer_residues / residues of its counted set,
// cif.ConformerCounts.AltlocFraction), the rule uploads use since lib/cif 1.5.1. Values stored
// before then came from older rules; Deposited models had none.
//
// Each model whose stored value differs gets a new revision through the ComputedRevisionWriter: a
// copy of the active revision with the new value, its links and field sources, and a change
// summary that gives the old and new values. The old revision is archived. A model is left as it
// is, and counted by the reason, when its file has no counted set read with the current count
// version (cif.ResidueCountVersion), counts no residues, or the model has a revision waiting for
// review. A rerun skips the models already at the index's value. With Restore it gives the models
// whose active revision it made their value from before (the parent revision's) again, as a new
// revision.
type AltlocRecomputeJob struct {
	database *db.DB
	writer   *ComputedRevisionWriter
	cfg      AltlocRecomputeConfig
	logger   *slog.Logger
	now      func() time.Time
}

func NewAltlocRecomputeJob(database *db.DB, cfg AltlocRecomputeConfig, logger *slog.Logger) (*AltlocRecomputeJob, error) {
	if database == nil {
		return nil, errors.New("database is nil")
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("altloc recompute config: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	writer, err := NewComputedRevisionWriter(database, logger, WithMaxWritesPerSecond(cfg.Rate))
	if err != nil {
		return nil, fmt.Errorf("altloc recompute writer: %w", err)
	}
	return &AltlocRecomputeJob{
		database: database,
		writer:   writer,
		cfg:      cfg,
		logger:   logger,
		now:      func() time.Time { return time.Now().UTC() },
	}, nil
}

// altlocOutcome is what a run did, or would do, with one model.
type altlocOutcome string

const (
	// altlocChanged: the model got, or would get, a new revision.
	altlocChanged altlocOutcome = "changed"
	// altlocUnchanged: the stored value is already the index's (or, restoring, the old one).
	altlocUnchanged altlocOutcome = "unchanged"
	// altlocNoSet: the primary file has no coordinate index set (or the revision no primary file).
	altlocNoSet altlocOutcome = "no_set"
	// altlocNotRead: the file's set is pending: not read yet, or queued again.
	altlocNotRead altlocOutcome = "not_read"
	// altlocReadFailed: the coordinate-index job could not read the file.
	altlocReadFailed altlocOutcome = "read_failed"
	// altlocNotCounted: the file was read without conformer counts.
	altlocNotCounted altlocOutcome = "not_counted"
	// altlocEnsemble: the file was read as an ensemble's, which gets no counts.
	altlocEnsemble altlocOutcome = "ensemble"
	// altlocStaleCounts: the counts come from another count version than cif.ResidueCountVersion.
	altlocStaleCounts altlocOutcome = "stale_counts"
	// altlocNoResidues: the file counts no residues, so it has no altloc_fraction.
	altlocNoResidues altlocOutcome = "no_residues"
	// altlocInReview: the model has a revision waiting for review.
	altlocInReview altlocOutcome = "in_review"
	// altlocChangedMeanwhile: the model's active revision, its file's counts, or its entry's or
	// model's state changed after the listing read them; a rerun looks at the model again.
	altlocChangedMeanwhile altlocOutcome = "changed_meanwhile"
)

// altlocOutcomes are all the outcomes, in the order a run's finished line reports them.
var altlocOutcomes = []altlocOutcome{
	altlocChanged, altlocUnchanged, altlocNoSet, altlocNotRead, altlocReadFailed, altlocNotCounted,
	altlocEnsemble, altlocStaleCounts, altlocNoResidues, altlocInReview, altlocChangedMeanwhile,
}

// altlocFractionOfTotals derives a file's altloc_fraction from its coordinate index totals. With no
// value it returns why: one of the outcomes that leave a model as it is.
func altlocFractionOfTotals(totals db.ResidueTotals) (float64, altlocOutcome, error) {
	if totals.Status == nil {
		return 0, altlocNoSet, nil
	}
	switch *totals.Status {
	case models.CoordinateIndexStatusDone:
	case models.CoordinateIndexStatusPending:
		return 0, altlocNotRead, nil
	case models.CoordinateIndexStatusFailed:
		return 0, altlocReadFailed, nil
	default:
		return 0, "", fmt.Errorf("unknown coordinate index status: %s", *totals.Status)
	}
	if totals.Conformers == nil {
		return 0, altlocNotCounted, nil
	}
	switch *totals.Conformers {
	case models.ConformerScopeCounted:
	case models.ConformerScopeEnsembleModelFrames, models.ConformerScopeEnsembleModelType:
		return 0, altlocEnsemble, nil
	default:
		return 0, "", fmt.Errorf("unknown conformer scope: %s", *totals.Conformers)
	}
	if totals.ResiduesVersion == nil || *totals.ResiduesVersion != cif.ResidueCountVersion {
		return 0, altlocStaleCounts, nil
	}
	if totals.Residues == nil || totals.MultiConformerResidues == nil {
		return 0, "", errors.New("a counted set has no residue totals")
	}
	if *totals.Residues == 0 {
		return 0, altlocNoResidues, nil
	}
	counts := cif.ConformerCounts{Residues: *totals.Residues, MultiConformerResidues: *totals.MultiConformerResidues}
	fraction, counted := counts.AltlocFraction()
	if !counted {
		return 0, "", errors.New("residue totals counted no residues")
	}
	return fraction, "", nil
}

// altlocTarget is the value a model should get, or why it gets none.
type altlocTarget struct {
	outcome altlocOutcome
	// value is the model's new altloc_fraction; nil (restoring) removes it.
	value *float64
}

// recomputeTarget decides what the recompute does with a model whose active revision stores
// stored, given its file's totals.
func recomputeTarget(stored *float64, totals db.ResidueTotals, inReview bool) (altlocTarget, error) {
	value, skipped, err := altlocFractionOfTotals(totals)
	if err != nil {
		return altlocTarget{}, fmt.Errorf("derive the value from the coordinate index: %w", err)
	}
	switch {
	case skipped != "":
		return altlocTarget{outcome: skipped}, nil
	case stored != nil && *stored == value:
		return altlocTarget{outcome: altlocUnchanged}, nil
	case inReview:
		return altlocTarget{outcome: altlocInReview}, nil
	default:
		return altlocTarget{outcome: altlocChanged, value: &value}, nil
	}
}

// restoreTarget decides what the restore does with a model whose active revision the recompute
// made: it gets its parent's value back.
func restoreTarget(stored *float64, parent *float64, inReview bool) altlocTarget {
	switch {
	case sameAltlocFraction(stored, parent):
		return altlocTarget{outcome: altlocUnchanged}
	case inReview:
		return altlocTarget{outcome: altlocInReview}
	default:
		return altlocTarget{outcome: altlocChanged, value: parent}
	}
}

func sameAltlocFraction(a *float64, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// altlocReport counts what a run did. changes buckets the changed models by new value − old
// value; a model without an old value is counted as "no_old_value". metadataBytes adds up the
// stored metadata of the changed models: about what their new revisions add to the database.
type altlocReport struct {
	examined      int
	outcomes      map[altlocOutcome]int
	changes       map[string]int
	metadataBytes int64
}

func newAltlocReport() *altlocReport {
	return &altlocReport{outcomes: map[altlocOutcome]int{}, changes: map[string]int{}}
}

func (r *altlocReport) add(outcome altlocOutcome, revision db.AltlocRevision, value *float64) {
	r.outcomes[outcome]++
	if outcome == altlocChanged {
		r.changes[altlocChangeBucket(revision.AltlocFraction, value)]++
		r.metadataBytes += revision.MetadataBytes
	}
}

// altlocChangeBounds are the ranges of new − old a change is counted in, in order: a change falls
// in the first range whose upper bound it is below.
var altlocChangeBounds = []struct {
	below float64
	label string
}{
	{-0.2, "below_-0.2"},
	{-0.05, "-0.2_to_-0.05"},
	{-0.01, "-0.05_to_-0.01"},
	{0, "-0.01_to_0"},
	{0.01, "0_to_0.01"},
	{0.05, "0.01_to_0.05"},
	{0.2, "0.05_to_0.2"},
	{math.Inf(1), "0.2_and_above"},
}

// altlocChangeBucket names the range new − old falls in.
func altlocChangeBucket(old *float64, value *float64) string {
	switch {
	case old == nil:
		return "no_old_value"
	case value == nil:
		return "no_new_value"
	}
	delta := *value - *old
	for _, bound := range altlocChangeBounds {
		if delta < bound.below {
			return bound.label
		}
	}
	return altlocChangeBounds[len(altlocChangeBounds)-1].label
}

func (r *altlocReport) attributes() []any {
	attributes := []any{"examined", r.examined}
	for _, outcome := range altlocOutcomes {
		attributes = append(attributes, string(outcome), r.outcomes[outcome])
	}
	attributes = append(attributes, "metadata_bytes", r.metadataBytes)
	buckets := []string{"no_old_value", "no_new_value"}
	for _, bound := range altlocChangeBounds {
		buckets = append(buckets, bound.label)
	}
	changes := make([]any, 0, len(buckets))
	for _, bucket := range buckets {
		changes = append(changes, slog.Int(bucket, r.changes[bucket]))
	}
	return append(attributes, slog.Group("change", changes...))
}

// Run works through every listed model, one page at a time, until none is left or Limit models
// are changed. The writer paces the changes to Rate a second; each is its own transaction, so a
// stopped run leaves only whole changes behind. Only one run works at a time.
func (j *AltlocRecomputeJob) Run(ctx context.Context) error {
	ran, err := j.database.RunLocked(ctx, altlocRecomputeLockName, j.run)
	if err != nil {
		return fmt.Errorf("altloc recompute run: %w", err)
	}
	if !ran {
		return errors.New("another altloc recompute run holds the lock")
	}
	return nil
}

// run logs its finished line however it ends, with what it did so far: a run stopped by a signal,
// its deadline or an error says so in stopped_by.
func (j *AltlocRecomputeJob) run(ctx context.Context) (err error) {
	started := j.now()
	j.logger.Info("altloc recompute started",
		"model_type", string(j.cfg.ModelType), "apply", j.cfg.Apply, "restore", j.cfg.Restore,
		"limit", j.cfg.Limit, "rate", j.cfg.Rate, "count_version", cif.ResidueCountVersion)
	report := newAltlocReport()
	key := db.AltlocPageKey{}
	stopped := ""
	defer func() {
		if err != nil {
			stopped = "error"
		}
		j.logger.Info("altloc recompute finished", append([]any{
			"model_type", string(j.cfg.ModelType), "apply", j.cfg.Apply, "restore", j.cfg.Restore,
			"stopped_by", stopped, "took", j.now().Sub(started).Round(time.Second).String(),
		}, report.attributes()...)...)
	}()
pages:
	for {
		revisions, err := j.page(ctx, key, started)
		if err != nil {
			return err
		}
		if len(revisions) == 0 {
			break
		}
		for _, revision := range revisions {
			if j.cfg.Limit > 0 && report.outcomes[altlocChanged] >= j.cfg.Limit {
				stopped = "limit"
				break pages
			}
			report.examined++
			target, err := j.target(revision)
			if err != nil {
				return fmt.Errorf("model %s revision %s: %w", revision.ModelID, revision.RevisionID, err)
			}
			if target.outcome == altlocChanged && j.cfg.Apply {
				target, err = j.write(ctx, revision, target)
				if err != nil {
					return fmt.Errorf("model %s revision %s: %w", revision.ModelID, revision.RevisionID, err)
				}
			}
			report.add(target.outcome, revision, target.value)
			j.logOutcome(revision, target, report)
		}
		last := revisions[len(revisions)-1]
		key = db.AltlocPageKey{CreatedAt: last.CreatedAt, RevisionID: last.RevisionID}
	}
	return nil
}

func (j *AltlocRecomputeJob) page(ctx context.Context, key db.AltlocPageKey, started time.Time) ([]db.AltlocRevision, error) {
	if j.cfg.Restore {
		revisions, err := j.database.AltlocFractions.RecomputedAfter(ctx, j.cfg.ModelType, key, started, j.cfg.PageSize,
			uuid.MustParse(models.SystemUserID), altlocRecomputeSummaryPrefix)
		if err != nil {
			return nil, fmt.Errorf("list recomputed revisions: %w", err)
		}
		return revisions, nil
	}
	revisions, err := j.database.AltlocFractions.ActiveAfter(ctx, j.cfg.ModelType, key, started, j.cfg.PageSize)
	if err != nil {
		return nil, fmt.Errorf("list active revisions: %w", err)
	}
	return revisions, nil
}

// target decides, from a listing's row, what the run does with the model.
func (j *AltlocRecomputeJob) target(revision db.AltlocRevision) (altlocTarget, error) {
	if j.cfg.Restore {
		return restoreTarget(revision.AltlocFraction, revision.ParentAltlocFraction, revision.InReview), nil
	}
	return recomputeTarget(revision.AltlocFraction, revision.Totals, revision.InReview)
}

func (j *AltlocRecomputeJob) logOutcome(revision db.AltlocRevision, target altlocTarget, report *altlocReport) {
	attributes := []any{
		"entry_id", revision.EntryID,
		"model_id", revision.ModelID,
		"revision_id", revision.RevisionID,
		"artifact_id", optionalUUID(revision.PrimaryArtifactID),
		"outcome", string(target.outcome),
	}
	switch target.outcome {
	case altlocUnchanged:
		return
	case altlocChanged:
		if !j.cfg.Apply && report.outcomes[altlocChanged] > altlocLoggedSamples {
			return
		}
		attributes = append(attributes, "old", altlocText(revision.AltlocFraction), "new", altlocText(target.value))
		j.logger.Info("altloc recompute model changed", append(attributes, "dry_run", !j.cfg.Apply)...)
	case altlocNoSet, altlocNotRead, altlocReadFailed, altlocNotCounted, altlocEnsemble, altlocStaleCounts,
		altlocNoResidues, altlocInReview, altlocChangedMeanwhile:
		j.logger.Info("altloc recompute model left as it is", attributes...)
	default:
		panic(fmt.Sprintf("unknown altloc recompute outcome: %s", target.outcome))
	}
}

// write makes the model's new revision through the writer and returns what became of the model. Under the entry lock the writer
// checks that the listed revision is still active, that its value is still the listed one, and
// that no revision waits for review; the recheck decides again from what the transaction reads.
func (j *AltlocRecomputeJob) write(ctx context.Context, listed db.AltlocRevision, target altlocTarget) (altlocTarget, error) {
	outcome, err := j.writer.Write(ctx, ComputedChange{
		EntryID:        listed.EntryID,
		ModelID:        listed.ModelID,
		BaseRevisionID: listed.RevisionID,
		ChangeSummary:  j.changeSummary(listed.AltlocFraction, target.value),
		Metadata: []ComputedMetadataValue{{
			Field:    ComputedMetadataAltLocFraction,
			Value:    computedValueOf(target.value),
			Previous: computedValueOf(listed.AltlocFraction),
		}},
		Recheck: func(ctx context.Context, base models.ModelRevision) (bool, error) {
			rechecked, err := j.transactionTarget(ctx, base, listed)
			if err != nil {
				return false, fmt.Errorf("decide again under the entry lock: %w", err)
			}
			return rechecked.outcome == altlocChanged && sameAltlocFraction(rechecked.value, target.value), nil
		},
	})
	if err != nil {
		return altlocTarget{}, fmt.Errorf("save altloc_fraction revision: %w", err)
	}
	switch outcome.Status {
	case ComputedWritten:
		return target, nil
	case ComputedRevisionInReview:
		return altlocTarget{outcome: altlocInReview}, nil
	case ComputedBaseChanged, ComputedEntryNotActive, ComputedModelDeleted, ComputedPreconditionFailed:
		return altlocTarget{outcome: altlocChangedMeanwhile}, nil
	default:
		return altlocTarget{}, fmt.Errorf("unknown computed revision status: %s", outcome.Status)
	}
}

// transactionTarget decides again from the base revision and the file's totals as the
// transaction reads them. The writer has checked for a revision in review already.
func (j *AltlocRecomputeJob) transactionTarget(
	ctx context.Context,
	base models.ModelRevision,
	listed db.AltlocRevision,
) (altlocTarget, error) {
	if j.cfg.Restore {
		return restoreTarget(base.Metadata.AltLocFraction, listed.ParentAltlocFraction, false), nil
	}
	if base.PrimaryArtifactID == nil {
		return altlocTarget{outcome: altlocNoSet}, nil
	}
	totals, err := j.database.AltlocFractions.ResidueTotalsOf(ctx, *base.PrimaryArtifactID)
	if err != nil {
		return altlocTarget{}, fmt.Errorf("read the file's totals again: %w", err)
	}
	return recomputeTarget(base.Metadata.AltLocFraction, totals, false)
}

// computedValueOf is a value as the writer takes it: a float64, or nil for none.
func computedValueOf(value *float64) any {
	if value == nil {
		return nil
	}
	return *value
}

// changeSummary gives the old and new values, so a reader of the revision history sees both.
func (j *AltlocRecomputeJob) changeSummary(old *float64, value *float64) string {
	if j.cfg.Restore {
		return fmt.Sprintf("%s: %s → %s", altlocRestoreSummaryPrefix, altlocText(old), altlocText(value))
	}
	return fmt.Sprintf("%s (residues with 2 or more conformers ÷ residues, count version %s): %s → %s",
		altlocRecomputeSummaryPrefix, cif.ResidueCountVersion, altlocText(old), altlocText(value))
}

// altlocText writes a value in full, so the summary keeps it exactly; "none" when there is none.
func altlocText(value *float64) string {
	if value == nil {
		return "none"
	}
	return strconv.FormatFloat(*value, 'g', -1, 64)
}

func optionalUUID(id *uuid.UUID) string {
	if id == nil {
		return ""
	}
	return id.String()
}
