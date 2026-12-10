// Package modelcomputation runs a job that gives models values computed from their files. Each
// kind of the model_computations queue has a Calculator: a Computation and its queue. The job
// queues the models each kind needs a value for, claims them one model at a time (the model's due
// rows of every kind together), lets each kind's Computation score the model, writes every value
// computed for the model in one new revision, and records what came of it in each row. Several
// pods share the queue.
//
// A Computation only scores: it gets the claimed model and a Workspace that downloads the model's
// files, and returns the Values to write or the Verdict to record. A Verdict may also name the
// kind's own values from earlier files that the current files gave no value for
// (Verdict.RemoveStale): the job removes them in the same revision. The job stores each run's
// report, writes the revision and records the rows.
package modelcomputation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/db"
	revisions "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/mmtbx"
	"dynamic-pdb/backend/internal/modelfiles"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/services/cdn"
)

const (
	// MaxAttempts is when a model whose computation keeps failing for a reason a retry may change
	// (a download, an upload, a refused write) is marked failed.
	MaxAttempts = 3
	// FirstRetryDelay doubles after each failed attempt: 10 min, then 20 min.
	FirstRetryDelay = 10 * time.Minute
	// BaseChangedDelay: the model got a new revision while it was scored; the next claim scores
	// the new one.
	BaseChangedDelay = time.Minute
	// InReviewDelay: a revision of the model waits for review; a new active revision would make it
	// unapprovable, so the model waits.
	InReviewDelay = 6 * time.Hour
	// leaseMargin is how long a claim outlives the longest a model can take, so a model still
	// being scored is never claimed by another pod.
	leaseMargin = 5 * time.Minute
)

// Queue is one kind's rows of the model_computations table, as the job uses them.
type Queue interface {
	// AddDue gives a pending row to every model that needs a value; DueCount says how many it would.
	AddDue(ctx context.Context, now time.Time) (int64, error)
	DueCount(ctx context.Context) (int64, error)
	// ClaimDue fails, instead of claiming, a row already claimed maxAttempts times.
	ClaimDue(ctx context.Context, now time.Time, limit int, lease time.Duration, maxAttempts int) ([]models.ModelComputationClaim, error)
	// ClaimModelDue is ClaimDue for one model's row: none when the model's row is not due.
	ClaimModelDue(ctx context.Context, modelID string, now time.Time, lease time.Duration, maxAttempts int) ([]models.ModelComputationClaim, error)
	// Finish, Retry and Defer record what came of a claim and end it. Each fails with
	// db.ErrModelComputationClaimSuperseded when the claim no longer holds its row.
	Finish(ctx context.Context, claim models.ModelComputationClaim, result models.ModelComputationResult) error
	// Retry keeps the row pending until retryAt; the claim counts as an attempt.
	Retry(ctx context.Context, claim models.ModelComputationClaim, retryAt time.Time, detail string) error
	// Defer keeps the row pending until retryAt; the claim does not count as an attempt.
	Defer(ctx context.Context, claim models.ModelComputationClaim, retryAt time.Time, detail string) error
	Counts(ctx context.Context) ([]models.ModelComputationCount, error)
}

// Files is our bucket: the models' files are read from it, and each run's report is stored in it.
type Files interface {
	modelfiles.StoredFiles
	CopyKey(file cdn.FileUpload) (string, error)
	NewWriter(ctx context.Context, key string) (cdn.ObjectWriter, error)
	URL(key string) (string, error)
}

// Checker checks the image's cctbx and the kind's script before a run (mmtbx.Runner).
type Checker interface {
	CheckVersion(ctx context.Context, script string) (mmtbx.Identity, error)
}

// Writer makes the model's new revision (revisions.ComputedRevisionWriter).
type Writer interface {
	Write(ctx context.Context, change revisions.ComputedChange) (revisions.ComputedOutcome, error)
}

// Computation is one kind's part of the job.
type Computation interface {
	// Name names the kind in the job's logs, such as "model rscc".
	Name() string
	// Script is the kind's script: a run first checks the image runs the pinned cctbx and has it.
	Script() string
	// Score computes the claimed model's values and returns them to write (WriteValues), or the
	// verdict to record when there is nothing to write. It returns an error only when the run
	// cannot go on: the image changed, or a script could not start.
	Score(ctx context.Context, claim models.ModelComputationClaim, workspace *Workspace) (Verdict, error)
}

// Calculator is one kind's Computation and its queue.
type Calculator struct {
	Computation Computation
	Queue       Queue
}

// Values is what one computation adds to the model's new revision: its run, the run's report and
// the metrics the run made.
type Values struct {
	// Summary is the computation's part of the revision's change summary, such as "Added …".
	Summary string
	// Run computed the values; the job stores Report as its output before the write.
	Run revisions.ComputedRun
	// ReportFilename names the stored report, next to the model's other files.
	ReportFilename string
	Report         []byte
	// OtherFiles are more files the run wrote, stored as its outputs after the report.
	OtherFiles []File
	Metrics    []revisions.ComputedMetric
	// ResidueSets are residue rows the run computed for one of its input files, stored with the
	// run. Values without metrics and with residue sets make no new revision (see
	// revisions.ComputedChange.ResidueSets).
	ResidueSets []ResidueSet
	// Detail is the done verdict's detail, such as the values the model cannot have.
	Detail string
}

// File is a file a run wrote besides its report.
type File struct {
	Filename string
	// Format is the artifact's format, such as csv.gz.
	Format  string
	Content []byte
}

// ResidueSet is residue rows of the run's input file ArtifactID.
type ResidueSet struct {
	ArtifactID uuid.UUID
	Set        db.RunResidueValueSet
}

type Config struct {
	// DryRun reports how many models the job would queue, and the queue's counts, and writes
	// nothing: no rows, no files, no revisions.
	DryRun bool `mapstructure:"dry_run"`
	// MaxModelsPerRun caps the models one run claims; 0 means no cap.
	MaxModelsPerRun int `mapstructure:"max_models_per_run"`
	// ClaimFor is how long after its start a run keeps claiming models.
	ClaimFor time.Duration `mapstructure:"claim_for"`
	// FileTimeout bounds the download of one input file and the upload of the report.
	FileTimeout time.Duration `mapstructure:"file_timeout"`
	// MaxWritesPerSecond caps the new revisions a pod writes a second.
	MaxWritesPerSecond float64 `mapstructure:"max_writes_per_second"`
	// WorkDir holds each run's input files while it runs; empty is the system's temp directory.
	WorkDir string `mapstructure:"work_dir"`
	// MMTBX is where the image's Python and scripts are, and the limits of one model's run.
	MMTBX mmtbx.Config `mapstructure:"mmtbx"`
}

func (c Config) validate() error {
	switch {
	case c.MaxModelsPerRun < 0:
		return errors.New("max_models_per_run must not be negative")
	case c.ClaimFor <= 0:
		return errors.New("claim_for must be positive")
	case c.FileTimeout <= 0:
		return errors.New("file_timeout must be positive")
	case !(c.MaxWritesPerSecond > 0) || math.IsInf(c.MaxWritesPerSecond, 0):
		return errors.New("max_writes_per_second must be a positive number")
	case c.MMTBX.Timeout <= 0:
		return errors.New("mmtbx timeout must be positive")
	}
	return nil
}

// lease is how long one claim lasts: for each of the model's calculators up to two downloads, the
// run and the upload, then a margin. A model's claims are scored one after another.
func (c Config) lease(calculators int) time.Duration {
	return time.Duration(calculators)*(3*c.FileTimeout+c.MMTBX.Timeout) + leaseMargin
}

// Job scores the models in its calculators' queues one model at a time.
type Job struct {
	calculators []Calculator
	checker     Checker
	files       Files
	writer      Writer
	cfg         Config
	logger      *slog.Logger
	now         func() time.Time
}

// NewJob is the job of calculators, in the order a model is scored. The first claims due models
// from its queue; each later one claims its row of the same model too (ClaimModelDue), so a model
// gets all its values in one revision, and claims due models of its own when no earlier calculator
// has any.
func NewJob(
	calculators []Calculator,
	checker Checker,
	files Files,
	writer Writer,
	cfg Config,
	logger *slog.Logger,
) (*Job, error) {
	if len(calculators) == 0 || checker == nil || files == nil || writer == nil {
		return nil, errors.New("model computation job: calculators, checker, files and writer are required")
	}
	for _, calculator := range calculators {
		if calculator.Computation == nil || calculator.Queue == nil {
			return nil, errors.New("model computation job: each calculator needs a computation and a queue")
		}
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("%s job config: %w", calculators[0].Computation.Name(), err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Job{
		calculators: slices.Clone(calculators),
		checker:     checker,
		files:       files,
		writer:      writer,
		cfg:         cfg,
		logger:      logger,
		now:         func() time.Time { return time.Now().UTC() },
	}, nil
}

// SetClock replaces the job's clock; tests use it.
func (j *Job) SetClock(now func() time.Time) {
	j.now = now
}

// claimed is one claimed row: its calculator (an index into Job.calculators) and its claim.
type claimed struct {
	calculator int
	claim      models.ModelComputationClaim
}

func (j *Job) name(item claimed) string {
	return j.calculators[item.calculator].Computation.Name()
}

// Run checks the image's cctbx and scripts, queues the models that need a value, then claims and
// scores due models until nothing is due, the run's claiming time is over, or MaxModelsPerRun is
// reached. It stops with an error only when the image is wrong, the database fails or ctx ends.
func (j *Job) Run(ctx context.Context) error {
	started := j.now()
	identities := make([]mmtbx.Identity, len(j.calculators))
	for index, calculator := range j.calculators {
		identity, err := j.checker.CheckVersion(ctx, calculator.Computation.Script())
		if err != nil {
			return fmt.Errorf("check the image: %w", err)
		}
		identities[index] = identity
	}
	if j.cfg.DryRun {
		return j.dryRun(ctx)
	}
	for index, calculator := range j.calculators {
		name := calculator.Computation.Name()
		added, err := calculator.Queue.AddDue(ctx, started)
		if err != nil {
			return fmt.Errorf("queue the models due for %s: %w", name, err)
		}
		j.logger.Info(name+" job started",
			"models_queued", added,
			"software", identities[index].Software.Name,
			"software_version", identities[index].Software.Version,
			"script_sha256", identities[index].Script.SHA256)
	}

	claimUntil := started.Add(j.cfg.ClaimFor)
	claimedModels := 0
	scored := make([]int, len(j.calculators))
	outcomes := make([]map[string]int, len(j.calculators))
	for index := range outcomes {
		outcomes[index] = map[string]int{}
	}
	for (j.cfg.MaxModelsPerRun == 0 || claimedModels < j.cfg.MaxModelsPerRun) && j.now().Before(claimUntil) {
		group, err := j.claim(ctx)
		if err != nil {
			return fmt.Errorf("claim a due model: %w", err)
		}
		if len(group) == 0 {
			break
		}
		results, err := j.process(ctx, group)
		if err != nil {
			return fmt.Errorf("model %s: %w", group[0].claim.ModelID, err)
		}
		claimedModels++
		stopped := false
		for index, item := range group {
			scored[item.calculator]++
			outcomes[item.calculator][results[index].summaryKey()]++
			stopped = stopped || results[index].kind == verdictStopped
		}
		if stopped {
			break
		}
	}
	for index, calculator := range j.calculators {
		j.logger.Info(calculator.Computation.Name()+" job finished",
			"models", scored[index],
			"outcomes", outcomes[index],
			"duration", j.now().Sub(started).String())
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%s run stopped: %w", j.calculators[0].Computation.Name(), err)
	}
	return nil
}

// claim claims the next due model: the first calculator with a due row claims it, and each later
// calculator claims its row of the same model when that is due. It returns nothing when no
// calculator has a due row.
func (j *Job) claim(ctx context.Context) ([]claimed, error) {
	lease := j.cfg.lease(len(j.calculators))
	for first, calculator := range j.calculators {
		claims, err := calculator.Queue.ClaimDue(ctx, j.now(), 1, lease, MaxAttempts)
		if err != nil {
			return nil, fmt.Errorf("claim a model due for %s: %w", calculator.Computation.Name(), err)
		}
		if len(claims) == 0 {
			continue
		}
		group := []claimed{{calculator: first, claim: claims[0]}}
		for later := first + 1; later < len(j.calculators); later++ {
			sameModel, err := j.calculators[later].Queue.ClaimModelDue(ctx, claims[0].ModelID, j.now(), lease, MaxAttempts)
			if err != nil {
				return nil, fmt.Errorf("claim model %s for %s: %w",
					claims[0].ModelID, j.calculators[later].Computation.Name(), err)
			}
			for _, claim := range sameModel {
				group = append(group, claimed{calculator: later, claim: claim})
			}
		}
		return group, nil
	}
	return nil, nil
}

// dryRun logs how many models a run would queue and where the queue stands, for each calculator.
func (j *Job) dryRun(ctx context.Context) error {
	for _, calculator := range j.calculators {
		name := calculator.Computation.Name()
		due, err := calculator.Queue.DueCount(ctx)
		if err != nil {
			return fmt.Errorf("count the models due for %s: %w", name, err)
		}
		counts, err := calculator.Queue.Counts(ctx)
		if err != nil {
			return fmt.Errorf("count queued models: %w", err)
		}
		j.logger.Info(name+" dry run", "models_to_queue", due, "queue", countsByStatus(counts))
	}
	return nil
}

func countsByStatus(counts []models.ModelComputationCount) map[string]int64 {
	byStatus := make(map[string]int64, len(counts))
	for _, count := range counts {
		byStatus[statusKey(string(count.Status), count.Reason)] += count.Count
	}
	return byStatus
}

// process scores one claimed model with each of its claims' calculators, writes what they computed
// in one revision and records each claim's verdict. It returns the verdicts in the group's order,
// all stopped when the run ended during the model, and an error only when recording fails or the
// run cannot go on.
func (j *Job) process(ctx context.Context, group []claimed) ([]Verdict, error) {
	started := j.now()
	results := make([]Verdict, len(group))
	for index, item := range group {
		result, err := j.score(ctx, item)
		if err != nil {
			return nil, fmt.Errorf("compute %s: %w", j.name(item), err)
		}
		if result.kind == verdictStopped || ctx.Err() != nil {
			return stoppedAll(group), nil
		}
		results[index] = result
	}
	if err := j.write(ctx, group, results); err != nil {
		return nil, fmt.Errorf("write: %w", err)
	}
	for _, result := range results {
		if result.kind == verdictStopped || ctx.Err() != nil {
			return stoppedAll(group), nil
		}
	}
	for index, item := range group {
		recorded, err := j.recordAndLog(ctx, item, results[index], started)
		if err != nil {
			return nil, fmt.Errorf("record the %s verdict: %w", j.calculators[item.calculator].Computation.Name(), err)
		}
		results[index] = recorded
	}
	return results, nil
}

// stoppedAll is the verdicts of a group the run ended during: the claims lapse with their lease.
func stoppedAll(group []claimed) []Verdict {
	results := make([]Verdict, len(group))
	for index := range results {
		results[index] = Stopped()
	}
	return results
}

// recordAndLog records one claim's verdict and logs it. A claim another one superseded is logged
// and its verdict dropped.
func (j *Job) recordAndLog(ctx context.Context, item claimed, result Verdict, started time.Time) (Verdict, error) {
	name := j.name(item)
	claim := item.claim
	if err := j.record(ctx, item, result); err != nil {
		if ctx.Err() != nil {
			return Stopped(), nil
		}
		if errors.Is(err, db.ErrModelComputationClaimSuperseded) {
			j.logger.Warn(name+" claim superseded: its verdict is dropped",
				"model_id", claim.ModelID,
				"entry_id", claim.EntryID,
				"outcome", result.kind,
				"reason", result.reason,
				"revision_id", result.revisionID)
			return Verdict{kind: verdictSuperseded}, nil
		}
		return Verdict{}, fmt.Errorf("record %s %s: %w", name, result.summaryKey(), err)
	}
	j.logger.Info(name+" computation recorded",
		"model_id", claim.ModelID,
		"entry_id", claim.EntryID,
		"attempt", claim.Attempts,
		"outcome", result.kind,
		"reason", result.reason,
		"detail", result.detail,
		"revision_id", result.revisionID,
		"duration", j.now().Sub(started).String())
	return result, nil
}

// score runs the claim's computation in a working directory of its own, removed afterwards.
func (j *Job) score(ctx context.Context, item claimed) (Verdict, error) {
	computation := j.calculators[item.calculator].Computation
	dir, err := makeWorkDir(j.cfg.WorkDir, computation.Name())
	if err != nil {
		return Verdict{}, fmt.Errorf("make the work directory: %w", err)
	}
	defer j.removeWorkDir(dir)
	return computation.Score(ctx, item.claim, &Workspace{Dir: dir, job: j})
}

// write writes the values of the group's write verdicts (results) in one new revision of the model,
// each with its run and the run's report, removes there the stale values the group's verdicts
// remove (RemoveStale), and replaces each of those verdicts with what came of the write. Each
// report is stored before the write, since a run's output file must exist when the revision links
// it. A write that does not happen leaves the reports unlinked in the bucket: a few kB, only when
// the model changed while it was scored or the database refused the write. A claim made on another
// revision than the first one's waits for the next run; one whose report cannot be stored is
// retried without its values or removals. Once the revision is written, the group's other
// verdicts made on the same revision (no value, already current) hold for the written one too.
func (j *Job) write(ctx context.Context, group []claimed, results []Verdict) error {
	var base *uuid.UUID
	var change revisions.ComputedChange
	var summaries []string
	var written []int
	for index, item := range group {
		result := results[index]
		if result.kind != verdictWrite && result.removal == nil {
			continue
		}
		claim := item.claim
		if claim.RevisionID == nil {
			return fmt.Errorf("%s values to write on a model without an active revision", j.name(item))
		}
		if base == nil {
			base = claim.RevisionID
			change = revisions.ComputedChange{EntryID: claim.EntryID, ModelID: claim.ModelID, BaseRevisionID: *base}
		}
		if *claim.RevisionID != *base {
			results[index] = Defer(BaseChangedDelay, "the model got a new revision while it was scored")
			continue
		}
		if result.kind == verdictWrite {
			values := *result.values
			outputs, err := j.uploadOutputs(ctx, claim, values)
			if err != nil {
				if ctx.Err() != nil {
					results[index] = Stopped()
					return nil
				}
				results[index] = Retry(ReasonUpload, err)
				continue
			}
			run := values.Run
			run.Outputs = append(slices.Clone(run.Outputs), outputs...)
			change.Runs = append(change.Runs, run)
			change.Metrics = append(change.Metrics, values.Metrics...)
			for _, set := range values.ResidueSets {
				change.ResidueSets = append(change.ResidueSets,
					revisions.ComputedResidueSet{RunRef: run.Ref, ArtifactID: set.ArtifactID, Set: set.Set})
			}
			summaries = append(summaries, values.Summary)
		}
		if result.removal != nil {
			change.RemovedMetrics = append(change.RemovedMetrics, result.removal.metrics...)
			summaries = append(summaries, result.removal.summary)
		}
		written = append(written, index)
	}
	if len(written) == 0 {
		return nil
	}
	change.ChangeSummary = joinSummaries(summaries)
	outcome, err := j.writer.Write(ctx, change)
	for _, index := range written {
		result, verdictErr := writeVerdict(ctx, outcome, err, change, results[index])
		if verdictErr != nil {
			return fmt.Errorf("the write's verdict: %w", verdictErr)
		}
		results[index] = result
	}
	if err != nil || outcome.Status != revisions.ComputedWritten {
		return nil
	}
	for index, item := range group {
		claim := item.claim
		if slices.Contains(written, index) || claim.RevisionID == nil || *claim.RevisionID != *base {
			continue
		}
		switch results[index].kind {
		case verdictNoValue, verdictCurrent:
			// The written revision differs from the base only by the values written or removed for
			// the other calculators, so the verdict holds for it; recorded with the base, the row
			// would be queued again by the next run.
			results[index] = results[index].withRevision(outcome.RevisionID)
		case verdictWrite, verdictDone, verdictFailed, verdictRetry, verdictDefer, verdictStopped, verdictSuperseded:
		default:
			return fmt.Errorf("unknown verdict %q", results[index].kind)
		}
	}
	return nil
}

// joinSummaries joins the computations' summaries into the revision's: "Added X; added Y".
func joinSummaries(summaries []string) string {
	joined := slices.Clone(summaries)
	for index := 1; index < len(joined); index++ {
		first, size := utf8.DecodeRuneInString(joined[index])
		joined[index] = string(unicode.ToLower(first)) + joined[index][size:]
	}
	return strings.Join(joined, "; ")
}

// writeVerdict is what came of the write of change (outcome, or err when the writer failed) for one
// of the computations whose values or removals it held (written). Written, a write verdict is done,
// with why the computation left some values out (its values' detail), and a no-value or failed
// verdict is recorded as it is, with the written revision. It returns an error only on an outcome
// or verdict it does not know.
func writeVerdict(
	ctx context.Context,
	outcome revisions.ComputedOutcome,
	err error,
	change revisions.ComputedChange,
	written Verdict,
) (Verdict, error) {
	if err != nil {
		if ctx.Err() != nil {
			return Stopped(), nil
		}
		// A write the database refuses counts as a failed attempt, so it is retried and then failed
		// rather than claimed forever.
		return Retry(ReasonWrite, err), nil
	}
	switch outcome.Status {
	case revisions.ComputedWritten:
		switch written.kind {
		case verdictWrite:
			return done(outcome.RevisionID, written.values.Detail), nil
		case verdictNoValue, verdictFailed:
			return written.withRevision(outcome.RevisionID), nil
		case verdictDone, verdictCurrent, verdictRetry, verdictDefer, verdictStopped, verdictSuperseded:
			return Verdict{}, fmt.Errorf("a %s verdict writes nothing", written.kind)
		default:
			return Verdict{}, fmt.Errorf("unknown verdict %q", written.kind)
		}
	case revisions.ComputedBaseChanged:
		return Defer(BaseChangedDelay, "the model got a new revision while it was scored"), nil
	case revisions.ComputedRevisionInReview:
		return Defer(InReviewDelay, "a revision of the model waits for review"), nil
	case revisions.ComputedEntryNotActive:
		return NoValue(ReasonEntryNotActive, "the entry stopped being active while the model was scored"), nil
	case revisions.ComputedModelDeleted:
		return NoValue(ReasonModelNotActive, "the model was deleted while it was scored"), nil
	case revisions.ComputedPreconditionFailed:
		return Retry(ReasonChangedWhile, fmt.Errorf("the model's %s changed while it was scored", metricKeys(change))), nil
	case revisions.ComputedInputNotLinked:
		return Retry(ReasonInputUnlinked, errors.New("an input file is no longer linked to the model's revision")), nil
	default:
		return Verdict{}, fmt.Errorf("unknown write outcome %q", outcome.Status)
	}
}

// metricKeys names the metrics the change writes or removes, such as "molprobity_score and
// clashscore".
func metricKeys(change revisions.ComputedChange) string {
	keys := make([]string, 0, len(change.Metrics)+len(change.RemovedMetrics))
	for _, metric := range change.Metrics {
		keys = append(keys, string(metric.Key))
	}
	for _, removed := range change.RemovedMetrics {
		keys = append(keys, string(removed.Key))
	}
	return strings.Join(keys, " and ")
}

// uploadOutputs stores the run's report, then its other files, and returns them as the run's
// output files in that order.
func (j *Job) uploadOutputs(ctx context.Context, claim models.ModelComputationClaim, values Values) ([]revisions.ComputedFile, error) {
	files := append([]File{{Filename: values.ReportFilename, Format: "json", Content: values.Report}}, values.OtherFiles...)
	outputs := make([]revisions.ComputedFile, 0, len(files))
	for _, file := range files {
		output, err := j.uploadReport(ctx, claim, file)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file.Filename, err)
		}
		outputs = append(outputs, output)
	}
	return outputs, nil
}

// uploadReport stores a file the run wrote as a new artifact's file named file.Filename, next to
// the model's other files, and returns it as the run's output file.
func (j *Job) uploadReport(
	ctx context.Context,
	claim models.ModelComputationClaim,
	file File,
) (revisions.ComputedFile, error) {
	filename, report := file.Filename, file.Content
	artifactID, err := uuid.NewV7()
	if err != nil {
		return revisions.ComputedFile{}, fmt.Errorf("new artifact id: %w", err)
	}
	key, err := j.files.CopyKey(cdn.FileUpload{
		EntryID:          claim.EntryID,
		ModelID:          claim.ModelID,
		ArtifactID:       artifactID.String(),
		OriginalFilename: filename,
	})
	if err != nil {
		return revisions.ComputedFile{}, fmt.Errorf("report key: %w", err)
	}
	uploadCtx, cancel := context.WithTimeout(ctx, j.cfg.FileTimeout)
	defer cancel()
	writer, err := j.files.NewWriter(uploadCtx, key)
	if err != nil {
		return revisions.ComputedFile{}, fmt.Errorf("start the report upload: %w", err)
	}
	if _, err := io.Copy(writer, bytes.NewReader(report)); err != nil {
		return revisions.ComputedFile{}, errors.Join(fmt.Errorf("upload the report: %w", err), writer.Abort())
	}
	if err := writer.Complete(); err != nil {
		return revisions.ComputedFile{}, fmt.Errorf("complete the report upload: %w", err)
	}
	uri, err := j.files.URL(key)
	if err != nil {
		return revisions.ComputedFile{}, fmt.Errorf("report url: %w", err)
	}
	digest := sha256.Sum256(report)
	return revisions.ComputedFile{
		ID:        artifactID,
		Name:      filename,
		Level:     models.ArtifactLevelL3,
		Type:      models.ArtifactTypeOther,
		Format:    file.Format,
		URI:       uri,
		SHA256:    hex.EncodeToString(digest[:]),
		SizeBytes: int64(len(report)),
	}, nil
}

// record writes the verdict to the claim's row.
func (j *Job) record(ctx context.Context, item claimed, result Verdict) error {
	queue := j.calculators[item.calculator].Queue
	claim := item.claim
	finished := models.ModelComputationResult{
		Reason:          result.reason,
		Detail:          result.detail,
		ModelArtifactID: claim.QueuedFileID,
		FinishedAt:      j.now(),
	}
	if claim.ModelFile != nil {
		finished.ModelArtifactID = claim.ModelFile.ArtifactID
	}
	switch result.kind {
	case verdictDone, verdictCurrent:
		finished.Status = models.ModelComputationStatusDone
		finished.ModelRevisionID = &result.revisionID
		finished.EntryRevisionID = claim.EntryRevisionID
		return queue.Finish(ctx, claim, finished)
	case verdictNoValue:
		// The revisions the verdict holds for: the queue fill takes the row back when the model or
		// its entry gets another one (a type or method correction on the same file), and only then.
		finished.Status = models.ModelComputationStatusNoValue
		finished.ModelRevisionID = claim.RevisionID
		if result.revisionID != uuid.Nil {
			finished.ModelRevisionID = &result.revisionID
		}
		finished.EntryRevisionID = claim.EntryRevisionID
		return queue.Finish(ctx, claim, finished)
	case verdictFailed:
		finished.Status = models.ModelComputationStatusFailed
		return queue.Finish(ctx, claim, finished)
	case verdictRetry:
		if claim.Attempts >= MaxAttempts {
			finished.Status = models.ModelComputationStatusFailed
			return queue.Finish(ctx, claim, finished)
		}
		retryAt := j.now().Add(FirstRetryDelay << (claim.Attempts - 1))
		return queue.Retry(ctx, claim, retryAt, result.reason+": "+result.detail)
	case verdictDefer:
		return queue.Defer(ctx, claim, j.now().Add(result.wait), result.detail)
	case verdictWrite, verdictStopped, verdictSuperseded:
		return fmt.Errorf("a %s computation has nothing to record", result.kind)
	default:
		return fmt.Errorf("unknown verdict %q", result.kind)
	}
}
