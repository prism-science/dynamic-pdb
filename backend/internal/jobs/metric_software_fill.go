package jobs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/modelfiles"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/services/cdn"
	"dynamic-pdb/lib/cif"
)

// metricSoftwareFillLockName keeps two runs of the fill from working at once.
const metricSoftwareFillLockName = "metric-software-fill"

// gzipMagic starts every gzip stream.
var gzipMagic = []byte{0x1f, 0x8b}

// Why a run stopped before the listing ran out, as its finished line gives it in stopped_by.
const (
	stoppedByLimit = "limit"
	stoppedByError = "error"
)

const (
	// metricSoftwareFirstRead is the head of a file read first. PHENIX headers end within about
	// 8 kB.
	metricSoftwareFirstRead int64 = 16 << 10
	// metricSoftwareLongestRead is the head read again when the first read ended inside the
	// header.
	metricSoftwareLongestRead int64 = 256 << 10
	// metricSoftwareLoggedSamples is how many metrics of each outcome a run logs one by one.
	metricSoftwareLoggedSamples = 20
	// metricSoftwareProgressPages is how many pages a run works through between progress lines.
	metricSoftwareProgressPages = 10
)

// MetricSoftwareFillConfig configures one run of the metric software fill.
type MetricSoftwareFillConfig struct {
	// Apply writes the software. Without it the run writes nothing and reports what it would fill.
	Apply bool
	// Limit caps the models whose metrics one run fills; 0 means no cap.
	Limit int
	// Rate caps the files read a second.
	Rate float64
	// Concurrency caps the file reads in flight.
	Concurrency int
	// PageSize is how many revisions one listing reads.
	PageSize int
}

func (c MetricSoftwareFillConfig) validate() error {
	switch {
	case c.Limit < 0:
		return errors.New("limit must not be negative")
	case !(c.Rate > 0) || math.IsInf(c.Rate, 0):
		return errors.New("rate must be a positive number")
	case c.Concurrency <= 0:
		return errors.New("concurrency must be positive")
	case c.PageSize <= 0:
		return errors.New("page size must be positive")
	}
	return nil
}

// ArtifactHeadReader reads the start of the file an artifact points at. cdn.Service is one: it
// reads only a file in the artifact's own folder.
type ArtifactHeadReader interface {
	ReadArtifactHead(ctx context.Context, artifactID string, objectURL string, limit int64) (cdn.ObjectHead, error)
}

// MetricSoftwareFillJob names the software of computed models' metrics that name neither their
// software nor their run. It never guesses: a metric gets the software only when
// its model's own coordinate file proves it. Each such model has one run, and its primary file
// is that run's output. The refinement program wrote its statistics into the file's header, so
// a metric is filled when:
//   - the model links exactly one run;
//   - the file's header names a refinement program, and it is the run's program (case aside);
//   - the header states a value for the metric's key, equal to the stored value.
//
// The metric then gets the header's program name, and its version, or the run's version when
// the header gives none. run_id stays empty. Every other metric is left as it is and counted by
// why, per upload batch: the dry run's report is the list of batches whose software is unknown.
//
// The fill changes the metric rows in place, as the archive sync names archive metrics'
// software (MetricsRepository.FillMissingSoftware): no new revision. A filled metric drops out
// of the listing, so a rerun goes on where a stopped run ended.
type MetricSoftwareFillJob struct {
	database *db.DB
	files    ArtifactHeadReader
	cfg      MetricSoftwareFillConfig
	logger   *slog.Logger
	now      func() time.Time
	sleep    func(ctx context.Context, pause time.Duration) error
}

func NewMetricSoftwareFillJob(
	database *db.DB,
	files ArtifactHeadReader,
	cfg MetricSoftwareFillConfig,
	logger *slog.Logger,
) (*MetricSoftwareFillJob, error) {
	if database == nil {
		return nil, errors.New("database is nil")
	}
	if files == nil {
		return nil, errors.New("file reader is nil")
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("metric software fill config: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &MetricSoftwareFillJob{
		database: database,
		files:    files,
		cfg:      cfg,
		logger:   logger,
		now:      func() time.Time { return time.Now().UTC() },
		sleep:    sleepContext,
	}, nil
}

// metricSoftwareOutcome is what a run did, or would do, with one metric.
type metricSoftwareOutcome string

const (
	// softwareFilled: the metric got, or would get, the software.
	softwareFilled metricSoftwareOutcome = "filled"
	// softwareNoSingleRun: the model links no run, or several.
	softwareNoSingleRun metricSoftwareOutcome = "no_single_run"
	// softwareNoFile: the model has no primary file.
	softwareNoFile metricSoftwareOutcome = "no_file"
	// softwareFormatUnsupported: the primary file is not declared mmCIF or PDB format, or it is
	// gzip-compressed.
	softwareFormatUnsupported metricSoftwareOutcome = "format_unsupported"
	// softwareReadFailed: the primary file could not be read.
	softwareReadFailed metricSoftwareOutcome = "read_failed"
	// softwareHeaderNotFound: the file's header names no refinement program, or several.
	softwareHeaderNotFound metricSoftwareOutcome = "header_not_found"
	// softwareHeaderCut: the header goes on past the longest read, and what the metric needs was
	// not in the part read.
	softwareHeaderCut metricSoftwareOutcome = "header_cut"
	// softwareProgramMismatch: the header's program is not the run's.
	softwareProgramMismatch metricSoftwareOutcome = "program_mismatch"
	// softwareKeyNotInHeader: no coordinate file header holds the metric's key (RSCC, for one).
	// A key a header can hold but this one does not state is softwareValueMissing.
	softwareKeyNotInHeader metricSoftwareOutcome = "key_not_in_header"
	// softwareValueMissing: the header states no value for the metric's key.
	softwareValueMissing metricSoftwareOutcome = "value_missing_in_file"
	// softwareValueDiffers: the header's value is not the stored one.
	softwareValueDiffers metricSoftwareOutcome = "value_differs"
	// softwareChangedMeanwhile: the metric's value, software or run changed after the listing.
	softwareChangedMeanwhile metricSoftwareOutcome = "changed_meanwhile"
)

// metricSoftwareOutcomes lists every outcome in the order the report gives them.
var metricSoftwareOutcomes = []metricSoftwareOutcome{
	softwareFilled, softwareNoSingleRun, softwareNoFile, softwareFormatUnsupported, softwareReadFailed,
	softwareHeaderNotFound, softwareHeaderCut, softwareProgramMismatch, softwareKeyNotInHeader, softwareValueMissing,
	softwareValueDiffers, softwareChangedMeanwhile,
}

// primaryFileSummary is what a run read from a revision's primary file.
type primaryFileSummary struct {
	// outcome is set when the file gave no summary: the model has no single run or no file, the
	// file's format is not supported or its read failed. err says why, for the log.
	outcome metricSoftwareOutcome
	err     error
	summary cif.RefinementSummary
}

// metricSoftwareDecision is what a run does, or would do, with one metric.
type metricSoftwareDecision struct {
	metric  models.Metric
	outcome metricSoftwareOutcome
	// fileValue is the value the header states for the metric's key; nil when it states none.
	fileValue *float64
	// softwareName and softwareVersion are what a fill writes.
	softwareName    string
	softwareVersion *string
}

// Run works through every listed revision, one page at a time, until none is left or Limit
// models are filled. File reads start at most Rate a second, Concurrency at a time. Each model's
// metrics are filled in one transaction, so a stopped run leaves only whole models behind. Only
// one run works at a time.
func (j *MetricSoftwareFillJob) Run(ctx context.Context) error {
	ran, err := j.database.RunLocked(ctx, metricSoftwareFillLockName, j.run)
	if err != nil {
		return fmt.Errorf("run under lock %s: %w", metricSoftwareFillLockName, err)
	}
	if !ran {
		return errors.New("another metric software fill run holds the lock")
	}
	return nil
}

// run logs its finished line however it ends, with what it did so far: a run stopped by its
// limit, a signal or an error says so in stopped_by.
func (j *MetricSoftwareFillJob) run(ctx context.Context) (err error) {
	started := j.now()
	j.logger.Info("metric software fill started",
		"apply", j.cfg.Apply, "limit", j.cfg.Limit, "rate", j.cfg.Rate, "concurrency", j.cfg.Concurrency)
	report := newMetricSoftwareReport()
	pace := &pacer{interval: time.Duration(float64(time.Second) / j.cfg.Rate), now: j.now, sleep: j.sleep}
	stopped := ""
	defer func() {
		if err != nil {
			stopped = stoppedByError
		}
		report.log(j.logger, j.cfg.Apply, stopped, j.now().Sub(started))
	}()
	key := db.MissingSoftwarePageKey{}
	for page := 1; ; page++ {
		revisions, err := j.database.Metrics.MissingSoftwareRevisions(ctx, key, j.cfg.PageSize)
		if err != nil {
			return fmt.Errorf("list revisions: %w", err)
		}
		if len(revisions) == 0 {
			return nil
		}
		revisionIDs := make([]uuid.UUID, 0, len(revisions))
		for _, revision := range revisions {
			revisionIDs = append(revisionIDs, revision.RevisionID)
		}
		metrics, err := j.database.Metrics.MissingSoftwareMetrics(ctx, revisionIDs)
		if err != nil {
			return fmt.Errorf("list metrics: %w", err)
		}
		files, err := j.readFiles(ctx, revisions, pace)
		if err != nil {
			return fmt.Errorf("page %d: %w", page, err)
		}
		for index, revision := range revisions {
			if j.cfg.Limit > 0 && report.modelsFilled >= j.cfg.Limit {
				stopped = stoppedByLimit
				return nil
			}
			decisions, err := decideMetricSoftware(revision, files[index], metrics[revision.RevisionID])
			if err != nil {
				return fmt.Errorf("model %s revision %s: %w", revision.ModelID, revision.RevisionID, err)
			}
			if j.cfg.Apply {
				if err := j.fill(ctx, decisions); err != nil {
					return fmt.Errorf("model %s revision %s: %w", revision.ModelID, revision.RevisionID, err)
				}
			}
			report.add(revision, decisions)
			j.logDecisions(revision, files[index], decisions, report)
		}
		if page%metricSoftwareProgressPages == 0 {
			j.logger.Info("metric software fill progress", report.totals(j.cfg.Apply)...)
		}
		last := revisions[len(revisions)-1]
		key = db.MissingSoftwarePageKey{CreatedAt: last.CreatedAt, RevisionID: last.RevisionID}
	}
}

// readFiles reads the primary file of each revision that needs one, Concurrency at a time, and
// returns what it read in the revisions' order. It fails only when the run is cancelled.
func (j *MetricSoftwareFillJob) readFiles(
	ctx context.Context,
	revisions []db.MissingSoftwareRevision,
	pace *pacer,
) ([]primaryFileSummary, error) {
	files := make([]primaryFileSummary, len(revisions))
	errs := make([]error, len(revisions))
	slots := make(chan struct{}, j.cfg.Concurrency)
	var wait sync.WaitGroup
	for index, revision := range revisions {
		wait.Add(1)
		go func() {
			defer wait.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			files[index], errs[index] = j.readFile(ctx, revision, pace)
		}()
	}
	wait.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("read model files: %w", err)
	}
	return files, nil
}

// readFile reads the head of a revision's primary file and its refinement summary: the first
// 16 kB, and up to 256 kB when the header goes on past them.
func (j *MetricSoftwareFillJob) readFile(
	ctx context.Context,
	revision db.MissingSoftwareRevision,
	pace *pacer,
) (primaryFileSummary, error) {
	if revision.RunCount != 1 {
		return primaryFileSummary{outcome: softwareNoSingleRun}, nil
	}
	if revision.PrimaryArtifactID == nil || revision.PrimaryArtifactURI == nil {
		return primaryFileSummary{outcome: softwareNoFile}, nil
	}
	if revision.PrimaryArtifactFormat == nil {
		return primaryFileSummary{outcome: softwareFormatUnsupported, err: errors.New("the file declares no format")}, nil
	}
	format, err := modelfiles.DeclaredFormat(*revision.PrimaryArtifactFormat)
	if err != nil {
		return primaryFileSummary{outcome: softwareFormatUnsupported, err: err}, nil
	}
	for limit := metricSoftwareFirstRead; ; limit = metricSoftwareLongestRead {
		if err := pace.wait(ctx); err != nil {
			return primaryFileSummary{}, fmt.Errorf("wait to read %s: %w", *revision.PrimaryArtifactURI, err)
		}
		head, err := j.files.ReadArtifactHead(ctx, revision.PrimaryArtifactID.String(), *revision.PrimaryArtifactURI, limit)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return primaryFileSummary{}, fmt.Errorf("read %s: %w", *revision.PrimaryArtifactURI, ctxErr)
		}
		if err != nil {
			return primaryFileSummary{outcome: softwareReadFailed, err: err}, nil
		}
		// No model file in the fill's scope is compressed, so the fill reads plain text only and
		// reports a compressed one rather than parse its bytes.
		if bytes.HasPrefix(head.Data, gzipMagic) {
			return primaryFileSummary{outcome: softwareFormatUnsupported, err: errors.New("the file is gzip-compressed")}, nil
		}
		truncated := head.TotalSize > int64(len(head.Data))
		summary, err := cif.ReadRefinementSummary(string(head.Data), format, truncated)
		if err != nil {
			return primaryFileSummary{}, fmt.Errorf("read the header of %s: %w", *revision.PrimaryArtifactURI, err)
		}
		if summary.HeaderEnded || limit >= metricSoftwareLongestRead {
			return primaryFileSummary{summary: summary}, nil
		}
	}
}

// decideMetricSoftware decides, for each metric of a revision, whether its file proves the
// metric's software.
func decideMetricSoftware(
	revision db.MissingSoftwareRevision,
	file primaryFileSummary,
	metrics []models.Metric,
) ([]metricSoftwareDecision, error) {
	revisionOutcome := file.outcome
	if revisionOutcome == "" {
		revisionOutcome = programOutcome(revision, file.summary)
	}
	decisions := make([]metricSoftwareDecision, 0, len(metrics))
	for _, metric := range metrics {
		decision := metricSoftwareDecision{metric: metric, outcome: revisionOutcome}
		if revisionOutcome == "" {
			value, headerHasKey, err := summaryValue(file.summary, metric.Key)
			if err != nil {
				return nil, fmt.Errorf("metric %s: %w", metric.ID, err)
			}
			decision.fileValue = value
			switch {
			case !headerHasKey:
				decision.outcome = softwareKeyNotInHeader
			case value == nil && !file.summary.HeaderEnded:
				decision.outcome = softwareHeaderCut
			case value == nil:
				decision.outcome = softwareValueMissing
			case *value != metric.Value:
				decision.outcome = softwareValueDiffers
			default:
				decision.outcome = softwareFilled
				decision.softwareName = strings.TrimSpace(file.summary.Program.Name)
				decision.softwareVersion = fillVersion(revision, file.summary)
			}
		}
		decisions = append(decisions, decision)
	}
	return decisions, nil
}

// programOutcome says why the header's program does not prove the run's program; "" when it does.
func programOutcome(revision db.MissingSoftwareRevision, summary cif.RefinementSummary) metricSoftwareOutcome {
	fileProgram := strings.TrimSpace(summary.Program.Name)
	switch {
	case fileProgram == "" && !summary.HeaderEnded:
		return softwareHeaderCut
	case fileProgram == "":
		return softwareHeaderNotFound
	case revision.RunSoftwareName == nil || !strings.EqualFold(strings.TrimSpace(*revision.RunSoftwareName), fileProgram):
		return softwareProgramMismatch
	}
	return ""
}

// summaryValue is the value a header summary states for a metric key. headerHasKey is false for
// the keys no coordinate file header holds.
func summaryValue(summary cif.RefinementSummary, key models.MetricKey) (value *float64, headerHasKey bool, err error) {
	switch key {
	case models.MetricKeyRWork:
		return summary.RWork, true, nil
	case models.MetricKeyRFree:
		return summary.RFree, true, nil
	case models.MetricKeyClashscore:
		return summary.Clashscore, true, nil
	case models.MetricKeyRamachandranOutliers:
		return summary.RamachandranOutliers, true, nil
	case models.MetricKeyMolProbityScore, models.MetricKeyRSCC, models.MetricKeyCC,
		models.MetricKeySideChainOutliers, models.MetricKeyWilsonB, models.MetricKeyRMSF:
		return nil, false, nil
	default:
		return nil, false, fmt.Errorf("unknown metric key: %s", key)
	}
}

// fillVersion is the header's program version, or the run's when the header gives none and the
// run's reads as a version.
func fillVersion(revision db.MissingSoftwareRevision, summary cif.RefinementSummary) *string {
	if version := strings.TrimSpace(summary.Program.Version); version != "" {
		return &version
	}
	if revision.RunSoftwareVersion != nil {
		// Older uploads stored a component name such as phenix.ensemble_refinement as the run's
		// version. Read with the same rule as the header, that is no version.
		if version := cif.CleanVersion(strings.TrimSpace(*revision.RunSoftwareVersion)); version != "" {
			return &version
		}
	}
	return nil
}

// fill writes a revision's filled metrics in one transaction. A metric whose value, software or
// run changed after the listing read it is left as it is.
func (j *MetricSoftwareFillJob) fill(ctx context.Context, decisions []metricSoftwareDecision) error {
	if !slices.ContainsFunc(decisions, func(decision metricSoftwareDecision) bool {
		return decision.outcome == softwareFilled
	}) {
		return nil
	}
	outcomes := make([]metricSoftwareOutcome, len(decisions))
	err := j.database.Do(ctx, func(ctx context.Context) error {
		for index, decision := range decisions {
			outcomes[index] = decision.outcome
			if decision.outcome != softwareFilled {
				continue
			}
			updated, err := j.database.Metrics.FillMissingSoftwareOfValue(
				ctx, decision.metric.ID, decision.metric.Value, decision.softwareName, decision.softwareVersion)
			if err != nil {
				return fmt.Errorf("fill metric %s: %w", decision.metric.ID, err)
			}
			if !updated {
				outcomes[index] = softwareChangedMeanwhile
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("fill metric software: %w", err)
	}
	for index := range decisions {
		decisions[index].outcome = outcomes[index]
	}
	return nil
}

func (j *MetricSoftwareFillJob) logDecisions(
	revision db.MissingSoftwareRevision,
	file primaryFileSummary,
	decisions []metricSoftwareDecision,
	report *metricSoftwareReport,
) {
	for _, decision := range decisions {
		if !report.takeSample(decision.outcome) {
			continue
		}
		attributes := []any{
			"outcome", string(decision.outcome),
			"entry_id", revision.EntryID,
			"model_id", revision.ModelID,
			"revision_id", revision.RevisionID,
			"metric_id", decision.metric.ID,
			"key", string(decision.metric.Key),
			"stored_value", decision.metric.Value,
			"file_value", optionalNumberText(decision.fileValue),
			"file_program", file.summary.Program.Name,
			"file_version", file.summary.Program.Version,
			"run_software", stringValue(revision.RunSoftwareName),
			"run_version", stringValue(revision.RunSoftwareVersion),
		}
		if file.err != nil {
			attributes = append(attributes, "err", file.err.Error())
		}
		if decision.outcome == softwareFilled {
			attributes = append(attributes,
				"software_name", decision.softwareName,
				"software_version", stringValue(decision.softwareVersion),
				"dry_run", !j.cfg.Apply)
			j.logger.Info("metric software fill metric filled", attributes...)
			continue
		}
		j.logger.Info("metric software fill metric left as it is", attributes...)
	}
}

// metricSoftwareBatch is how models were uploaded together: who uploaded them on which day, under
// which title and model type, with which run software and file format. A researcher is asked
// about a whole batch.
type metricSoftwareBatch struct {
	uploadedBy  uuid.UUID
	uploadDay   string
	title       string
	modelType   string
	runSoftware string
	runVersion  string
	fileFormat  string
}

func batchOf(revision db.MissingSoftwareRevision) metricSoftwareBatch {
	return metricSoftwareBatch{
		uploadedBy:  revision.CreatedBy,
		uploadDay:   revision.CreatedAt.UTC().Format(time.DateOnly),
		title:       revision.Title,
		modelType:   stringValue(revision.ModelType),
		runSoftware: stringValue(revision.RunSoftwareName),
		runVersion:  stringValue(revision.RunSoftwareVersion),
		fileFormat:  stringValue(revision.PrimaryArtifactFormat),
	}
}

// metricSoftwareReport counts what a run did: models, and metrics by outcome, in all and per batch.
type metricSoftwareReport struct {
	models       int
	modelsFilled int
	outcomes     map[metricSoftwareOutcome]int
	batches      map[metricSoftwareBatch]*metricSoftwareBatchCounts
	logged       map[metricSoftwareOutcome]int
}

type metricSoftwareBatchCounts struct {
	models   int
	outcomes map[metricSoftwareOutcome]int
}

func newMetricSoftwareReport() *metricSoftwareReport {
	return &metricSoftwareReport{
		outcomes: map[metricSoftwareOutcome]int{},
		batches:  map[metricSoftwareBatch]*metricSoftwareBatchCounts{},
		logged:   map[metricSoftwareOutcome]int{},
	}
}

func (r *metricSoftwareReport) add(revision db.MissingSoftwareRevision, decisions []metricSoftwareDecision) {
	r.models++
	batch := batchOf(revision)
	counts := r.batches[batch]
	if counts == nil {
		counts = &metricSoftwareBatchCounts{outcomes: map[metricSoftwareOutcome]int{}}
		r.batches[batch] = counts
	}
	counts.models++
	filled := false
	for _, decision := range decisions {
		r.outcomes[decision.outcome]++
		counts.outcomes[decision.outcome]++
		filled = filled || decision.outcome == softwareFilled
	}
	if filled {
		r.modelsFilled++
	}
}

// takeSample says whether a metric of this outcome is still logged one by one.
func (r *metricSoftwareReport) takeSample(outcome metricSoftwareOutcome) bool {
	r.logged[outcome]++
	return r.logged[outcome] <= metricSoftwareLoggedSamples
}

func (r *metricSoftwareReport) totals(apply bool) []any {
	attributes := []any{"apply", apply, "models", r.models, "models_filled", r.modelsFilled}
	return append(attributes, outcomeAttributes(r.outcomes)...)
}

// log writes the finished line, then one line per batch in a stable order.
func (r *metricSoftwareReport) log(logger *slog.Logger, apply bool, stopped string, took time.Duration) {
	logger.Info("metric software fill finished", append(r.totals(apply),
		"stopped_by", stopped, "took", took.Round(time.Second).String(), "batches", len(r.batches))...)
	batches := make([]metricSoftwareBatch, 0, len(r.batches))
	for batch := range r.batches {
		batches = append(batches, batch)
	}
	slices.SortFunc(batches, func(a, b metricSoftwareBatch) int {
		return strings.Compare(a.sortKey(), b.sortKey())
	})
	for _, batch := range batches {
		counts := r.batches[batch]
		logger.Info("metric software fill batch", append([]any{
			"uploaded_by", batch.uploadedBy, "upload_day", batch.uploadDay, "title", batch.title,
			"model_type", batch.modelType, "run_software", batch.runSoftware, "run_version", batch.runVersion,
			"file_format", batch.fileFormat, "models", counts.models,
		}, outcomeAttributes(counts.outcomes)...)...)
	}
}

func (b metricSoftwareBatch) sortKey() string {
	return strings.Join([]string{
		b.uploadDay, b.uploadedBy.String(), b.title, b.modelType, b.runSoftware, b.runVersion, b.fileFormat,
	}, "\x00")
}

func outcomeAttributes(counts map[metricSoftwareOutcome]int) []any {
	attributes := make([]any, 0, 2*len(metricSoftwareOutcomes))
	for _, outcome := range metricSoftwareOutcomes {
		attributes = append(attributes, string(outcome), counts[outcome])
	}
	return attributes
}

// pacer spaces the starts of file reads, across goroutines, to at most one per interval.
type pacer struct {
	mu       sync.Mutex
	next     time.Time
	interval time.Duration
	now      func() time.Time
	sleep    func(ctx context.Context, pause time.Duration) error
}

func (p *pacer) wait(ctx context.Context) error {
	p.mu.Lock()
	now := p.now()
	start := p.next
	if start.Before(now) {
		start = now
	}
	p.next = start.Add(p.interval)
	p.mu.Unlock()
	if err := p.sleep(ctx, start.Sub(now)); err != nil {
		return fmt.Errorf("pace file reads: %w", err)
	}
	return nil
}

func optionalNumberText(value *float64) string {
	if value == nil {
		return ""
	}
	return strconv.FormatFloat(*value, 'g', -1, 64)
}
