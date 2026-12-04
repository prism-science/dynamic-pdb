// Package jobs is the model-rscc job: it gives every X-ray model with its entry's deposited
// structure factors a whole-model RSCC (CC_mask), computed with the pinned cctbx by
// backend/mmtbx/scripts/model_rscc.py, and stores each value in a new revision of the model with
// the run that computed it.
package jobs

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/db"
	revisions "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/mmtbx"
	"dynamic-pdb/backend/internal/modelfiles"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/services/cdn"
	"dynamic-pdb/lib/cif"
)

const (
	// maxAttempts is when a model whose computation keeps failing for a reason a retry may change
	// (a download, an upload, a refused write) is marked failed.
	maxAttempts = 3
	// firstRetryDelay doubles after each failed attempt: 10 min, then 20 min.
	firstRetryDelay = 10 * time.Minute
	// baseChangedDelay: the model got a new revision while it was scored; the next claim scores
	// the new one.
	baseChangedDelay = time.Minute
	// inReviewDelay: a revision of the model waits for review; a new active revision would make it
	// unapprovable, so the model waits.
	inReviewDelay = 6 * time.Hour
	// uncheckedFileDelay: a file is not in our bucket and the checksum job has not read it yet.
	uncheckedFileDelay = time.Hour
	// leaseMargin is how long a claim outlives the longest a model can take, so a model still
	// being scored is never claimed by another pod.
	leaseMargin = 5 * time.Minute

	// runRef names the change's one run, which makes its one metric.
	runRef  = "rscc"
	runName = "model RSCC (CC_mask)"
	// reportFilename is the name of the run's output file: the script's JSON report.
	reportFilename = "model_rscc.json"
	// modelFilenameStem (with the format's extension) and dataFilename are the input files in the
	// run's working directory; the run's command names them.
	modelFilenameStem = "model"
	dataFilename      = "structure_factors.cif"
	readBufferSize    = 64 * 1024
)

// The reasons a model gets no value before the script runs. The script's own reasons
// (mmtbx.RSCCNoValueReasons) and the failure reasons below complete the list the job's summary
// counts by.
const (
	reasonEntryNotActive        = "entry_not_active"
	reasonModelNotActive        = "model_not_active"
	reasonNotXRay               = "not_xray"
	reasonNoModelFile           = "no_model_file"
	reasonNoDepositedData       = "no_deposited_structure_factors"
	reasonModelFileNotStored    = "model_file_not_stored"
	reasonDataFileNotStored     = "data_file_not_stored"
	reasonModelFileNotStructure = "model_file_not_a_structure"
	// reasonDataFileUnreadable is also one of the script's reasons: the same file fails the same way.
	reasonDataFileUnreadable = "data_file_unreadable"
)

// The reasons a computation failed.
const (
	reasonTimeout       = "timeout"
	reasonMemoryLimit   = "memory_limit"
	reasonScriptError   = "script_error"
	reasonDownload      = "download_failed"
	reasonUpload        = "upload_failed"
	reasonWrite         = "write_failed"
	reasonChangedWhile  = "changed_while_scored"
	reasonInputUnlinked = "input_not_linked"
)

// Queue is the model_computations table's model_rscc rows as the job uses them.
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

// Files is our bucket: the model and structure-factor files are read from it, and each run's
// report is stored in it.
type Files interface {
	modelfiles.StoredFiles
	CopyKey(file cdn.FileUpload) (string, error)
	NewWriter(ctx context.Context, key string) (cdn.ObjectWriter, error)
	URL(key string) (string, error)
}

// Scorer runs model_rscc.py (mmtbx.Runner).
type Scorer interface {
	CheckVersion(ctx context.Context, script string) (mmtbx.Identity, error)
	ModelRSCC(ctx context.Context, dir string, modelFile string, dataFile string) (mmtbx.RSCCResult, error)
}

// Writer makes the model's new revision (revisions.ComputedRevisionWriter).
type Writer interface {
	Write(ctx context.Context, change revisions.ComputedChange) (revisions.ComputedOutcome, error)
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

// lease is how long one claim lasts: two downloads, the run, the upload and a margin.
func (c Config) lease() time.Duration {
	return 3*c.FileTimeout + c.MMTBX.Timeout + leaseMargin
}

// ModelRSCCJob scores the models in the queue one at a time. Several pods share the queue.
type ModelRSCCJob struct {
	queue  Queue
	files  Files
	scorer Scorer
	writer Writer
	cfg    Config
	logger *slog.Logger
	now    func() time.Time
}

func NewModelRSCCJob(queue Queue, files Files, scorer Scorer, writer Writer, cfg Config, logger *slog.Logger) (*ModelRSCCJob, error) {
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("model rscc job config: %w", err)
	}
	if queue == nil || files == nil || scorer == nil || writer == nil {
		return nil, errors.New("model rscc job: queue, files, scorer and writer are required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &ModelRSCCJob{
		queue:  queue,
		files:  files,
		scorer: scorer,
		writer: writer,
		cfg:    cfg,
		logger: logger,
		now:    func() time.Time { return time.Now().UTC() },
	}, nil
}

// verdictKind is what one claimed model came to, and so how its row is recorded.
type verdictKind string

const (
	verdictDone verdictKind = "done"
	// verdictCurrent: the model got a current value while its row waited (an edit under review was
	// approved, another claim wrote it); the row is done with the active revision, nothing is written.
	verdictCurrent verdictKind = "already_current"
	verdictNoValue verdictKind = "no_value"
	verdictFailed  verdictKind = "failed"
	// verdictRetry: a failure a retry may change; the row is failed after maxAttempts.
	verdictRetry verdictKind = "retry"
	// verdictDefer: the model waits for something else; the claim is not an attempt.
	verdictDefer verdictKind = "deferred"
	// verdictStopped: the run ended during the model; the claim lapses with its lease.
	verdictStopped verdictKind = "stopped"
	// verdictSuperseded: the row was reset or claimed again while this run scored it; the newer
	// claim records the row, and this run's verdict is dropped.
	verdictSuperseded verdictKind = "superseded"
)

type verdict struct {
	kind   verdictKind
	reason string
	detail string
	// revisionID is the written revision (done).
	revisionID uuid.UUID
	// wait is how long a deferred row waits.
	wait time.Duration
}

func noValue(reason string, detail string) verdict {
	return verdict{kind: verdictNoValue, reason: reason, detail: detail}
}

func failed(reason string, err error) verdict {
	return verdict{kind: verdictFailed, reason: reason, detail: err.Error()}
}

func retry(reason string, err error) verdict {
	return verdict{kind: verdictRetry, reason: reason, detail: err.Error()}
}

func deferFor(wait time.Duration, detail string) verdict {
	return verdict{kind: verdictDefer, wait: wait, detail: detail}
}

// summaryKey is how the run's summary counts a verdict: by kind, and by reason when it has one.
func (v verdict) summaryKey() string {
	return statusKey(string(v.kind), v.reason)
}

// statusKey is "status:reason", or the status alone when there is no reason.
func statusKey(status string, reason string) string {
	if reason == "" {
		return status
	}
	return status + ":" + reason
}

// Run checks the image's cctbx, queues the models that need a value, then claims and scores due
// models until nothing is due, the run's claiming time is over, or MaxModelsPerRun is reached. It
// stops with an error only when the image is wrong, the database fails or ctx ends.
func (j *ModelRSCCJob) Run(ctx context.Context) error {
	started := j.now()
	identity, err := j.scorer.CheckVersion(ctx, mmtbx.RSCCScript)
	if err != nil {
		return fmt.Errorf("check the image: %w", err)
	}
	if j.cfg.DryRun {
		return j.dryRun(ctx)
	}
	added, err := j.queue.AddDue(ctx, started)
	if err != nil {
		return fmt.Errorf("queue models without a current rscc: %w", err)
	}
	j.logger.Info("model rscc job started",
		"models_queued", added,
		"software", identity.Software.Name,
		"software_version", identity.Software.Version,
		"script_sha256", identity.Script.SHA256)

	claimUntil := started.Add(j.cfg.ClaimFor)
	claimed := 0
	outcomes := map[string]int{}
	for (j.cfg.MaxModelsPerRun == 0 || claimed < j.cfg.MaxModelsPerRun) && j.now().Before(claimUntil) {
		claims, err := j.queue.ClaimDue(ctx, j.now(), 1, j.cfg.lease(), maxAttempts)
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
	j.logger.Info("model rscc job finished",
		"models", claimed,
		"outcomes", outcomes,
		"duration", j.now().Sub(started).String())
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("model rscc run stopped: %w", err)
	}
	return nil
}

// dryRun logs how many models a run would queue and where the queue stands.
func (j *ModelRSCCJob) dryRun(ctx context.Context) error {
	due, err := j.queue.DueCount(ctx)
	if err != nil {
		return fmt.Errorf("count models without a current rscc: %w", err)
	}
	counts, err := j.queue.Counts(ctx)
	if err != nil {
		return fmt.Errorf("count queued models: %w", err)
	}
	j.logger.Info("model rscc dry run", "models_to_queue", due, "queue", countsByStatus(counts))
	return nil
}

func countsByStatus(counts []models.ModelComputationCount) map[string]int64 {
	byStatus := make(map[string]int64, len(counts))
	for _, count := range counts {
		byStatus[statusKey(string(count.Status), count.Reason)] += count.Count
	}
	return byStatus
}

// process scores one claimed model and records the verdict. It returns an error only when
// recording fails or the run cannot go on.
func (j *ModelRSCCJob) process(ctx context.Context, claim models.ModelComputationClaim) (verdict, error) {
	started := j.now()
	result, err := j.score(ctx, claim)
	if err != nil {
		return verdict{}, fmt.Errorf("compute: %w", err)
	}
	if result.kind == verdictStopped || ctx.Err() != nil {
		return verdict{kind: verdictStopped}, nil
	}
	if err := j.record(ctx, claim, result); err != nil {
		if ctx.Err() != nil {
			return verdict{kind: verdictStopped}, nil
		}
		if errors.Is(err, db.ErrModelComputationClaimSuperseded) {
			j.logger.Warn("model rscc claim superseded: its verdict is dropped",
				"model_id", claim.ModelID,
				"entry_id", claim.EntryID,
				"outcome", result.kind,
				"reason", result.reason,
				"revision_id", result.revisionID)
			return verdict{kind: verdictSuperseded}, nil
		}
		return verdict{}, fmt.Errorf("record %s: %w", result.summaryKey(), err)
	}
	j.logger.Info("model rscc computation recorded",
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

// record writes the verdict to the model's row.
func (j *ModelRSCCJob) record(ctx context.Context, claim models.ModelComputationClaim, result verdict) error {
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
		if claim.Attempts >= maxAttempts {
			finished.Status = models.ModelComputationStatusFailed
			return j.queue.Finish(ctx, claim, finished)
		}
		retryAt := j.now().Add(firstRetryDelay << (claim.Attempts - 1))
		return j.queue.Retry(ctx, claim, retryAt, result.reason+": "+result.detail)
	case verdictDefer:
		return j.queue.Defer(ctx, claim, j.now().Add(result.wait), result.detail)
	case verdictStopped, verdictSuperseded:
		return fmt.Errorf("a %s computation has nothing to record", result.kind)
	default:
		return fmt.Errorf("unknown verdict %q", result.kind)
	}
}

// ineligible is the no-value verdict on a claimed model that cannot get a value as it is now, or
// nil when it can. Rows are queued only for eligible models; a model changes after it is queued.
func ineligible(claim models.ModelComputationClaim) *verdict {
	var result verdict
	switch {
	case !claim.EntryActive:
		result = noValue(reasonEntryNotActive, "the entry is not active")
	case !claim.ModelActive:
		result = noValue(reasonModelNotActive, "the model is not active")
	case claim.Method == nil || *claim.Method != string(models.StructureMethodXRayCrystallography):
		result = noValue(reasonNotXRay, "the entry's structure method is not X-ray crystallography")
	case claim.RevisionID == nil || claim.ModelFile == nil:
		result = noValue(reasonNoModelFile, "the model's active revision has no coordinate file")
	case claim.DataFile == nil:
		result = noValue(reasonNoDepositedData,
			"the model's active revision does not link the entry's deposited structure factors")
	default:
		return nil
	}
	return &result
}

// score computes the model's value and writes its revision, and says what came of it. It returns
// an error only when the run cannot go on: the image changed, or the script could not start.
func (j *ModelRSCCJob) score(ctx context.Context, claim models.ModelComputationClaim) (verdict, error) {
	if stop := ineligible(claim); stop != nil {
		return *stop, nil
	}
	if claim.CurrentRSCCMetricID != nil && !claim.Rescore {
		return verdict{
			kind:       verdictCurrent,
			detail:     "the active revision already has a current rscc: metric " + claim.CurrentRSCCMetricID.String(),
			revisionID: *claim.RevisionID,
		}, nil
	}
	dir, err := os.MkdirTemp(j.cfg.WorkDir, "model-rscc-")
	if err != nil {
		return verdict{}, fmt.Errorf("make the run's working directory: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			j.logger.Warn("remove the run's working directory failed", "dir", dir, "err", removeErr)
		}
	}()

	modelFile, stop := j.fetchModel(ctx, *claim.ModelFile, dir)
	if stop != nil {
		return *stop, nil
	}
	if stop := j.fetchData(ctx, *claim.DataFile, dir); stop != nil {
		return *stop, nil
	}

	runStarted := j.now()
	rscc, err := j.scorer.ModelRSCC(ctx, dir, modelFile, dataFilename)
	runFinished := j.now()
	switch {
	case ctx.Err() != nil:
		return verdict{kind: verdictStopped}, nil
	case errors.Is(err, mmtbx.ErrTimeout):
		return failed(reasonTimeout, err), nil
	case errors.Is(err, mmtbx.ErrMemoryLimit):
		return failed(reasonMemoryLimit, err), nil
	case errors.Is(err, mmtbx.ErrVersion):
		return verdict{}, fmt.Errorf("the image changed during the run: %w", err)
	case errors.Is(err, mmtbx.ErrScript):
		return failed(reasonScriptError, err), nil
	case err != nil:
		return verdict{}, fmt.Errorf("start %s: %w", mmtbx.RSCCScript, err)
	}
	switch rscc.Status {
	case mmtbx.RSCCStatusNoValue:
		return noValue(rscc.Reason, rscc.Detail), nil
	case mmtbx.RSCCStatusOK:
		return j.store(ctx, claim, rscc, runStarted, runFinished)
	default:
		return verdict{}, fmt.Errorf("unknown rscc status %q", rscc.Status)
	}
}

// fetchModel downloads the model's coordinate file into dir, unzipped, named by its format, and
// returns its name. A non-nil verdict says why the model is not scored now.
func (j *ModelRSCCJob) fetchModel(ctx context.Context, file models.ComputationFile, dir string) (string, *verdict) {
	key, stop := j.locate(file, reasonModelFileNotStored)
	if stop != nil {
		return "", stop
	}
	var name string
	err := j.download(ctx, key, func(source io.Reader) (io.Reader, string, error) {
		body, format, err := modelfiles.OpenStructure(source, file.Format)
		if err != nil {
			return nil, "", err
		}
		name, err = structureFilename(format)
		return body, name, err
	}, dir)
	if err != nil {
		return "", j.fetchFailed(ctx, err, reasonModelFileNotStructure)
	}
	return name, nil
}

// fetchData downloads the structure-factor file into dir, unzipped.
func (j *ModelRSCCJob) fetchData(ctx context.Context, file models.ComputationFile, dir string) *verdict {
	key, stop := j.locate(file, reasonDataFileNotStored)
	if stop != nil {
		return stop
	}
	err := j.download(ctx, key, func(source io.Reader) (io.Reader, string, error) {
		body, err := gunzipped(source)
		return body, dataFilename, err
	}, dir)
	if err != nil {
		return j.fetchFailed(ctx, err, reasonDataFileUnreadable)
	}
	return nil
}

// fetchFailed is the verdict on a failed download: stopped when the run ended, no value when the
// file can never be read (permanentReason), otherwise a retry.
func (j *ModelRSCCJob) fetchFailed(ctx context.Context, err error, permanentReason string) *verdict {
	var result verdict
	switch {
	case ctx.Err() != nil:
		result = verdict{kind: verdictStopped}
	case modelfiles.IsPermanent(err):
		result = noValue(permanentReason, err.Error())
	default:
		result = retry(reasonDownload, err)
	}
	return &result
}

func structureFilename(format cif.StructureFormat) (string, error) {
	switch format {
	case cif.FormatMMCIF:
		return modelFilenameStem + ".cif", nil
	case cif.FormatPDB:
		return modelFilenameStem + ".pdb", nil
	default:
		return "", fmt.Errorf("unknown structure format %d", format)
	}
}

// locate returns the bucket key a file is read from. A non-nil verdict says why it cannot be read
// now: the checksum job has not read the external file yet (deferred), or our bucket holds no
// copy of it (no value, with notStoredReason).
func (j *ModelRSCCJob) locate(file models.ComputationFile, notStoredReason string) (string, *verdict) {
	if file.URI != nil {
		if key, stored := j.files.StoredKey(*file.URI); stored {
			return key, nil
		}
		if file.CopyStatus == nil {
			wait := deferFor(uncheckedFileDelay, fmt.Sprintf("the checksum job has not read %s yet", file.Name))
			return "", &wait
		}
	}
	key, _, err := modelfiles.StoredKey(j.files, modelfiles.Location{
		URI:        file.URI,
		CopyStatus: file.CopyStatus,
		StoredURI:  file.StoredURI,
	})
	if err != nil {
		result := noValue(notStoredReason, fmt.Sprintf("%s: %s", file.Name, err))
		if !modelfiles.IsPermanent(err) {
			result = failed(notStoredReason, err)
		}
		return "", &result
	}
	return key, nil
}

// download writes the object at key into dir, through open, which unzips it and names it.
func (j *ModelRSCCJob) download(
	ctx context.Context,
	key string,
	open func(source io.Reader) (io.Reader, string, error),
	dir string,
) error {
	fileCtx, cancel := context.WithTimeout(ctx, j.cfg.FileTimeout)
	defer cancel()
	object, err := j.files.Open(fileCtx, key)
	if err != nil {
		return fmt.Errorf("open %s: %w", key, err)
	}
	defer func() {
		if closeErr := object.Close(); closeErr != nil {
			j.logger.Warn("close downloaded object failed", "key", key, "err", closeErr)
		}
	}()
	body, name, err := open(object)
	if err != nil {
		return fmt.Errorf("read %s: %w", key, err)
	}
	target, err := os.Create(filepath.Join(dir, name)) //nolint:gosec // name is one of this file's constants
	if err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}
	_, copyErr := io.Copy(target, body)
	if err := errors.Join(copyErr, target.Close()); err != nil {
		return fmt.Errorf("download %s: %w", key, err)
	}
	return nil
}

// gunzipped returns the file's bytes, unzipped when they start with a gzip header.
func gunzipped(source io.Reader) (io.Reader, error) {
	buffered := bufio.NewReaderSize(source, readBufferSize)
	magic, err := buffered.Peek(2)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read the first bytes: %w", err)
	}
	if len(magic) < 2 || magic[0] != 0x1f || magic[1] != 0x8b {
		return buffered, nil
	}
	unzipped, err := gzip.NewReader(buffered)
	if err != nil {
		return nil, fmt.Errorf("read the gzip header: %w: %w", modelfiles.Permanent("the file starts like gzip but is not"), err)
	}
	return unzipped, nil
}

// store stores the run's report and writes the model's new revision with the run and the metric.
func (j *ModelRSCCJob) store(
	ctx context.Context,
	claim models.ModelComputationClaim,
	rscc mmtbx.RSCCResult,
	runStarted time.Time,
	runFinished time.Time,
) (verdict, error) {
	parameters, err := runParameters(rscc)
	if err != nil {
		return verdict{}, fmt.Errorf("run parameters: %w", err)
	}
	// The report is stored before the write, since the run's output file must exist when the
	// revision links it. A write that does not happen leaves the report unlinked in the bucket: a
	// few kB, only when the model changed while it was scored or the database refused the write.
	report, err := j.upload(ctx, claim, rscc.Report)
	if err != nil {
		if ctx.Err() != nil {
			return verdict{kind: verdictStopped}, nil
		}
		return retry(reasonUpload, err), nil
	}
	outcome, err := j.writer.Write(ctx, revisions.ComputedChange{
		EntryID:        claim.EntryID,
		ModelID:        claim.ModelID,
		BaseRevisionID: *claim.RevisionID,
		ChangeSummary:  changeSummary(claim, rscc),
		Runs: []revisions.ComputedRun{{
			Ref:             runRef,
			Name:            runName,
			SoftwareName:    rscc.Software.Name,
			SoftwareVersion: rscc.Software.Version,
			Command:         rscc.Command,
			Parameters:      parameters,
			StartedAt:       runStarted,
			FinishedAt:      runFinished,
			Inputs:          []uuid.UUID{claim.ModelFile.ArtifactID, claim.DataFile.ArtifactID},
			Outputs:         []revisions.ComputedFile{report},
		}},
		Metrics: []revisions.ComputedMetric{{
			Key:      models.MetricKeyRSCC,
			Value:    *rscc.Value,
			RunRef:   runRef,
			Replaces: claim.RSCCMetricID,
		}},
	})
	if err != nil {
		if ctx.Err() != nil {
			return verdict{kind: verdictStopped}, nil
		}
		// A write the database refuses counts as a failed attempt, so it is retried and then failed
		// rather than claimed forever.
		return retry(reasonWrite, err), nil
	}
	switch outcome.Status {
	case revisions.ComputedWritten:
		return verdict{kind: verdictDone, revisionID: outcome.RevisionID}, nil
	case revisions.ComputedBaseChanged:
		return deferFor(baseChangedDelay, "the model got a new revision while it was scored"), nil
	case revisions.ComputedRevisionInReview:
		return deferFor(inReviewDelay, "a revision of the model waits for review"), nil
	case revisions.ComputedEntryNotActive:
		return noValue(reasonEntryNotActive, "the entry stopped being active while the model was scored"), nil
	case revisions.ComputedModelDeleted:
		return noValue(reasonModelNotActive, "the model was deleted while it was scored"), nil
	case revisions.ComputedPreconditionFailed:
		return retry(reasonChangedWhile, errors.New("the model's rscc changed while it was scored")), nil
	case revisions.ComputedInputNotLinked:
		return retry(reasonInputUnlinked, errors.New("an input file is no longer linked to the model's revision")), nil
	default:
		return verdict{}, fmt.Errorf("unknown write outcome %q", outcome.Status)
	}
}

// upload stores the report as a new artifact's file, next to the model's other files.
func (j *ModelRSCCJob) upload(ctx context.Context, claim models.ModelComputationClaim, report []byte) (revisions.ComputedFile, error) {
	artifactID, err := uuid.NewV7()
	if err != nil {
		return revisions.ComputedFile{}, fmt.Errorf("new artifact id: %w", err)
	}
	key, err := j.files.CopyKey(cdn.FileUpload{
		EntryID:          claim.EntryID,
		ModelID:          claim.ModelID,
		ArtifactID:       artifactID.String(),
		OriginalFilename: reportFilename,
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
		Name:      reportFilename,
		Level:     models.ArtifactLevelL3,
		Type:      models.ArtifactTypeOther,
		Format:    "json",
		URI:       uri,
		SHA256:    hex.EncodeToString(digest[:]),
		SizeBytes: int64(len(report)),
	}, nil
}

// runParameters are the run's parameters: the settings and counts the script recorded, and the
// script itself.
func runParameters(rscc mmtbx.RSCCResult) (map[string]any, error) {
	encoded, err := json.Marshal(rscc.Parameters)
	if err != nil {
		return nil, fmt.Errorf("encode the run parameters: %w", err)
	}
	var parameters map[string]any
	if err := json.Unmarshal(encoded, &parameters); err != nil {
		return nil, fmt.Errorf("decode the run parameters: %w", err)
	}
	parameters["script"] = map[string]any{
		"name":    rscc.Script.Name,
		"version": rscc.Script.Version,
		"sha256":  rscc.Script.SHA256,
	}
	return parameters, nil
}

func changeSummary(claim models.ModelComputationClaim, rscc mmtbx.RSCCResult) string {
	software := strings.TrimSpace(rscc.Software.Name + " " + rscc.Software.Version)
	if claim.RSCCMetricID != nil {
		return "Recomputed whole-model RSCC (CC_mask) with " + software
	}
	return "Added whole-model RSCC (CC_mask) computed with " + software
}
