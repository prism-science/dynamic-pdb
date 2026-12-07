// Package modelcomputation runs a job that gives models values computed from their files, one kind
// of the model_computations queue at a time: it queues the models that need a value, claims them
// one by one, lets the kind's Computation score each, writes the values it computed in a new
// revision of the model, and records what came of it in the model's row. Several pods share the
// queue.
//
// A Computation only scores: it gets the claimed model and a Workspace that downloads the model's
// files, and returns the Values to write or the Verdict to record. The job stores each run's
// report, writes the revision and records the row.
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

// Values is what one computation adds to the model's new revision: its run, the run's report and
// the metrics the run made.
type Values struct {
	// Summary is the revision's change summary.
	Summary string
	// Run computed the values; the job stores Report as its output before the write.
	Run revisions.ComputedRun
	// ReportFilename names the stored report, next to the model's other files.
	ReportFilename string
	Report         []byte
	Metrics        []revisions.ComputedMetric
	// Detail is the done verdict's detail, such as the values the model cannot have.
	Detail string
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

// lease is how long one claim lasts: up to two downloads, the run, the upload and a margin.
func (c Config) lease() time.Duration {
	return 3*c.FileTimeout + c.MMTBX.Timeout + leaseMargin
}

// Job scores the models in one kind's queue one at a time.
type Job struct {
	computation Computation
	queue       Queue
	checker     Checker
	files       Files
	writer      Writer
	cfg         Config
	logger      *slog.Logger
	now         func() time.Time
}

func NewJob(
	computation Computation,
	queue Queue,
	checker Checker,
	files Files,
	writer Writer,
	cfg Config,
	logger *slog.Logger,
) (*Job, error) {
	if computation == nil || queue == nil || checker == nil || files == nil || writer == nil {
		return nil, errors.New("model computation job: computation, queue, checker, files and writer are required")
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("%s job config: %w", computation.Name(), err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Job{
		computation: computation,
		queue:       queue,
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

// Run checks the image's cctbx and script, queues the models that need a value, then claims and
// scores due models until nothing is due, the run's claiming time is over, or MaxModelsPerRun is
// reached. It stops with an error only when the image is wrong, the database fails or ctx ends.
func (j *Job) Run(ctx context.Context) error {
	name := j.computation.Name()
	started := j.now()
	identity, err := j.checker.CheckVersion(ctx, j.computation.Script())
	if err != nil {
		return fmt.Errorf("check the image: %w", err)
	}
	if j.cfg.DryRun {
		return j.dryRun(ctx)
	}
	added, err := j.queue.AddDue(ctx, started)
	if err != nil {
		return fmt.Errorf("queue the models due for %s: %w", name, err)
	}
	j.logger.Info(name+" job started",
		"models_queued", added,
		"software", identity.Software.Name,
		"software_version", identity.Software.Version,
		"script_sha256", identity.Script.SHA256)

	claimUntil := started.Add(j.cfg.ClaimFor)
	claimed := 0
	outcomes := map[string]int{}
	for (j.cfg.MaxModelsPerRun == 0 || claimed < j.cfg.MaxModelsPerRun) && j.now().Before(claimUntil) {
		claims, err := j.queue.ClaimDue(ctx, j.now(), 1, j.cfg.lease(), MaxAttempts)
		if err != nil {
			return fmt.Errorf("claim a due model: %w", err)
		}
		if len(claims) == 0 {
			break
		}
		result, err := j.process(ctx, claims[0])
		if err != nil {
			return fmt.Errorf("model %s: %w", claims[0].ModelID, err)
		}
		claimed++
		outcomes[result.summaryKey()]++
		if result.kind == verdictStopped {
			break
		}
	}
	j.logger.Info(name+" job finished",
		"models", claimed,
		"outcomes", outcomes,
		"duration", j.now().Sub(started).String())
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%s run stopped: %w", name, err)
	}
	return nil
}

// dryRun logs how many models a run would queue and where the queue stands.
func (j *Job) dryRun(ctx context.Context) error {
	name := j.computation.Name()
	due, err := j.queue.DueCount(ctx)
	if err != nil {
		return fmt.Errorf("count the models due for %s: %w", name, err)
	}
	counts, err := j.queue.Counts(ctx)
	if err != nil {
		return fmt.Errorf("count queued models: %w", err)
	}
	j.logger.Info(name+" dry run", "models_to_queue", due, "queue", countsByStatus(counts))
	return nil
}

func countsByStatus(counts []models.ModelComputationCount) map[string]int64 {
	byStatus := make(map[string]int64, len(counts))
	for _, count := range counts {
		byStatus[statusKey(string(count.Status), count.Reason)] += count.Count
	}
	return byStatus
}

// process scores one claimed model, writes what it computed and records the verdict. It returns an
// error only when recording fails or the run cannot go on.
func (j *Job) process(ctx context.Context, claim models.ModelComputationClaim) (Verdict, error) {
	name := j.computation.Name()
	started := j.now()
	result, err := j.score(ctx, claim)
	if err != nil {
		return Verdict{}, fmt.Errorf("compute: %w", err)
	}
	if result.kind == verdictWrite {
		if result, err = j.write(ctx, claim, *result.values); err != nil {
			return Verdict{}, fmt.Errorf("write: %w", err)
		}
	}
	if result.kind == verdictStopped || ctx.Err() != nil {
		return Stopped(), nil
	}
	if err := j.record(ctx, claim, result); err != nil {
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
		return Verdict{}, fmt.Errorf("record %s: %w", result.summaryKey(), err)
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

// score runs the computation in a working directory of its own, removed afterwards.
func (j *Job) score(ctx context.Context, claim models.ModelComputationClaim) (Verdict, error) {
	dir, err := makeWorkDir(j.cfg.WorkDir, j.computation.Name())
	if err != nil {
		return Verdict{}, err
	}
	defer j.removeWorkDir(dir)
	return j.computation.Score(ctx, claim, &Workspace{Dir: dir, job: j})
}

// write stores the run's report and writes the model's new revision with the run and its metrics,
// and says what came of it. The report is stored before the write, since the run's output file
// must exist when the revision links it. A write that does not happen leaves the report unlinked
// in the bucket: a few kB, only when the model changed while it was scored or the database refused
// the write.
func (j *Job) write(ctx context.Context, claim models.ModelComputationClaim, values Values) (Verdict, error) {
	if claim.RevisionID == nil {
		return Verdict{}, errors.New("values to write on a model without an active revision")
	}
	report, err := j.uploadReport(ctx, claim, values.ReportFilename, values.Report)
	if err != nil {
		if ctx.Err() != nil {
			return Stopped(), nil
		}
		return Retry(ReasonUpload, err), nil
	}
	run := values.Run
	run.Outputs = append(slices.Clone(run.Outputs), report)
	outcome, err := j.writer.Write(ctx, revisions.ComputedChange{
		EntryID:        claim.EntryID,
		ModelID:        claim.ModelID,
		BaseRevisionID: *claim.RevisionID,
		ChangeSummary:  values.Summary,
		Runs:           []revisions.ComputedRun{run},
		Metrics:        values.Metrics,
	})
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
		return done(outcome.RevisionID, values.Detail), nil
	case revisions.ComputedBaseChanged:
		return Defer(BaseChangedDelay, "the model got a new revision while it was scored"), nil
	case revisions.ComputedRevisionInReview:
		return Defer(InReviewDelay, "a revision of the model waits for review"), nil
	case revisions.ComputedEntryNotActive:
		return NoValue(ReasonEntryNotActive, "the entry stopped being active while the model was scored"), nil
	case revisions.ComputedModelDeleted:
		return NoValue(ReasonModelNotActive, "the model was deleted while it was scored"), nil
	case revisions.ComputedPreconditionFailed:
		return Retry(ReasonChangedWhile, fmt.Errorf("the model's %s changed while it was scored", metricKeys(values.Metrics))), nil
	case revisions.ComputedInputNotLinked:
		return Retry(ReasonInputUnlinked, errors.New("an input file is no longer linked to the model's revision")), nil
	default:
		return Verdict{}, fmt.Errorf("unknown write outcome %q", outcome.Status)
	}
}

// metricKeys names the metrics, such as "molprobity_score and clashscore".
func metricKeys(metrics []revisions.ComputedMetric) string {
	keys := make([]string, 0, len(metrics))
	for _, metric := range metrics {
		keys = append(keys, string(metric.Key))
	}
	return strings.Join(keys, " and ")
}

// uploadReport stores the run's report as a new artifact's file named filename, next to the
// model's other files, and returns it as the run's output file.
func (j *Job) uploadReport(
	ctx context.Context,
	claim models.ModelComputationClaim,
	filename string,
	report []byte,
) (revisions.ComputedFile, error) {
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
		Format:    "json",
		URI:       uri,
		SHA256:    hex.EncodeToString(digest[:]),
		SizeBytes: int64(len(report)),
	}, nil
}

// record writes the verdict to the model's row.
func (j *Job) record(ctx context.Context, claim models.ModelComputationClaim, result Verdict) error {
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
		return j.queue.Finish(ctx, claim, finished)
	case verdictNoValue:
		finished.Status = models.ModelComputationStatusNoValue
		return j.queue.Finish(ctx, claim, finished)
	case verdictFailed:
		finished.Status = models.ModelComputationStatusFailed
		return j.queue.Finish(ctx, claim, finished)
	case verdictRetry:
		if claim.Attempts >= MaxAttempts {
			finished.Status = models.ModelComputationStatusFailed
			return j.queue.Finish(ctx, claim, finished)
		}
		retryAt := j.now().Add(FirstRetryDelay << (claim.Attempts - 1))
		return j.queue.Retry(ctx, claim, retryAt, result.reason+": "+result.detail)
	case verdictDefer:
		return j.queue.Defer(ctx, claim, j.now().Add(result.wait), result.detail)
	case verdictWrite, verdictStopped, verdictSuperseded:
		return fmt.Errorf("a %s computation has nothing to record", result.kind)
	default:
		return fmt.Errorf("unknown verdict %q", result.kind)
	}
}
