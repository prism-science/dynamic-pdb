package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/google/uuid"

	internaljobs "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/modelfiles"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/services/cdn"
	"dynamic-pdb/lib/cif"
)

const (
	// maxAttempts is when a file that keeps failing to read is marked failed.
	maxAttempts = 3
	// firstRetryDelay doubles after each failed attempt: 10 min, then 20 min.
	firstRetryDelay = 10 * time.Minute
	// leaseMargin is how long a claim outlives the file timeout, so a file still being read is
	// never claimed by the next run.
	leaseMargin = 5 * time.Minute
)

// SavedIndex is what a save stored for a read: its chains, with lengths from the entry FASTA
// records where the file states none, and its warnings.
type SavedIndex struct {
	Chains   []models.IndexedChain
	Warnings []string
	// Entries counts the entries of the file's models.
	Entries int
	// Conformers is what the save stored about conformers; nil when it stored none.
	Conformers *models.FileConformers
}

// Queue is the coordinate_index_sets table as the job uses it.
type Queue interface {
	// AddMissingSince gives pending sets to model files in our bucket created since a time that
	// have none; with archiveFiles, also to recent external model files the checksum job copied
	// into our bucket.
	AddMissingSince(ctx context.Context, since time.Time, archiveFiles bool) (int64, error)
	// AddFillAfter gives pending fill sets to the model files without one in the next page of
	// artifacts in id order.
	AddFillAfter(ctx context.Context, after uuid.UUID, limit int, archiveFiles bool) (models.MissingSetsPage, error)
	// HasPendingFill reports whether a set the fill queued is still pending.
	HasPendingFill(ctx context.Context) (bool, error)
	// RequeueForNewEntries queues done sets again of files whose models now belong to other entries
	// than when they were read, looking at model revisions created since a time.
	RequeueForNewEntries(ctx context.Context, since time.Time, now time.Time) (int64, error)
	// RequeueForEnsembleTypeChanges queues done sets again whose last read with conformer counts saw
	// another Ensemble state than the file's models have now: files of model revisions created since
	// a time, and every file read as an Ensemble's by its type.
	RequeueForEnsembleTypeChanges(ctx context.Context, since time.Time, now time.Time) (int64, error)
	// RequeueForDepositedFiles queues done sets again whose last read found no usable deposited
	// mmCIF to map residue numbering through, once their entry gained a Deposited model or that
	// model's file was copied since a time, after the read; only for the outcomes retries names.
	RequeueForDepositedFiles(ctx context.Context, since time.Time, now time.Time, retries models.ResidueMappingRetries) (int64, error)
	// RequeueForConformersAfter sends the done sets in the next page after an artifact id whose
	// conformer counts are missing or from another version back to pending as fill rows.
	RequeueForConformersAfter(ctx context.Context, after uuid.UUID, limit int, version string, now time.Time) (models.RequeuedSetsPage, error)
	// RequeueForMemberCountsAfter sends the done sets in the next page after an artifact id that were
	// read before a reader version without a member count, and whose file is the primary file of an
	// active Ensemble revision without member_count, back to pending as fill rows.
	RequeueForMemberCountsAfter(ctx context.Context, after uuid.UUID, limit int, version string, now time.Time) (models.RequeuedSetsPage, error)
	// RequeueForResidueRowsAfter sends the done sets of files in our bucket (and, with archiveCopies,
	// of archive copies) in the next page after an artifact id whose residue rows are missing, from
	// another version or from an earlier read of the file back to pending as fill rows.
	RequeueForResidueRowsAfter(
		ctx context.Context,
		after uuid.UUID,
		limit int,
		version string,
		archiveCopies bool,
		now time.Time,
	) (models.RequeuedSetsPage, error)
	// DepositedFileOf returns the deposited mmCIF of the entry of a model file's models, nil when
	// there is none to map residue numbering through.
	DepositedFileOf(ctx context.Context, artifactID uuid.UUID) (*models.DepositedFile, error)
	// ModelOfFile returns the model a file was uploaded for and its entry, where the file's member
	// report is stored; nil when no model uses the file.
	ModelOfFile(ctx context.Context, artifactID uuid.UUID) (*models.FileModel, error)
	// ClaimDue fails, instead of claiming, a set already claimed maxAttempts times.
	ClaimDue(ctx context.Context, now time.Time, limit int, lease time.Duration, maxAttempts int) ([]models.CoordinateIndexClaim, error)
	// RecordFailure keeps the set pending until retryAt, or fails it for good when retryAt is nil.
	RecordFailure(ctx context.Context, artifactID uuid.UUID, message string, retryAt *time.Time) error
	// Save takes the lengths the file does not state from the FASTA records of the entries of its
	// models, as the save transaction sees them (resolveIndex), replaces the file's chains and
	// finishes its set. With conformers it also replaces the file's conformer counts
	// (fileConformers), with the models' types as the save transaction sees them, and how residue
	// numbering was mapped (mapping, nil when nothing needed it). With rows it also replaces the
	// file's residue rows and rewrites their run, or records them under a new run when it also
	// records a member report (StoredResidueRows.Report).
	Save(
		ctx context.Context,
		artifactID uuid.UUID,
		read cif.CoordinateIndex,
		mapping *models.FileResidueMapping,
		readAt time.Time,
		conformers bool,
		rows *StoredResidueRows,
	) (SavedIndex, error)
}

type Config struct {
	// MaxFilesPerRun caps the files one run reads; 0 means no cap.
	MaxFilesPerRun int `mapstructure:"max_files_per_run"`
	// ClaimFor is how long after its start a run keeps claiming files.
	ClaimFor time.Duration `mapstructure:"claim_for"`
	// FileTimeout bounds the reads of one claim, from opening the file to its last line, together
	// with the read of the entry's deposited mmCIF when its residues need mapping.
	FileTimeout time.Duration `mapstructure:"file_timeout"`
	// RecentWindow is how far back each run looks for new model files without a set (an upload
	// an older backend stored while a deploy was rolling out, an archive file copied since), and
	// for model revisions that link a file read earlier to its entry.
	RecentWindow time.Duration `mapstructure:"recent_window"`
	// Fill turns on the paced fill over every artifact, which gives the model files stored before
	// this job existed their sets. A run adds nothing while sets the fill queued are still pending,
	// so the fill is not scanned again every run. Off once a run adds none.
	Fill bool `mapstructure:"fill"`
	// FillBatchSize is how many artifacts one statement of a fill looks at.
	FillBatchSize int `mapstructure:"fill_batch_size"`
	// ArchiveFiles lets the recent window and the fill take archive model files (on RCSB) once the
	// checksum job has copied them into our bucket; the job reads the copy.
	ArchiveFiles bool `mapstructure:"archive_files"`
	// ResidueCounts stores each read's conformer counts (cif.ConformerCounts) with its chains. Off,
	// a read stores its chains only and leaves any stored counts as they are.
	ResidueCounts bool `mapstructure:"residue_counts"`
	// ResidueFill turns on the paced conformer fill: done sets whose counts are missing or from
	// another cif.ResidueCountVersion go back to pending as fill rows, so their files are read
	// again. Like Fill, a run adds nothing while fill rows are pending. It needs ResidueCounts:
	// without it the reads would store no counts and the fill would queue the files forever. Off
	// once a run requeues none.
	ResidueFill bool `mapstructure:"residue_fill"`
	// MemberCounts gives each active Ensemble revision without member_count, whose primary file's
	// set has one, a new revision with it (internaljobs.MemberCountWriter): up to MemberCountsPerRun a
	// run, at most MemberCountsRate a second, before the run reads files. Each read stores its file's
	// member count whatever this says. Off, no revision is written.
	MemberCounts bool `mapstructure:"member_counts"`
	// MemberCountsPerRun caps the revisions one run writes.
	MemberCountsPerRun int `mapstructure:"member_counts_per_run"`
	// MemberCountsRate caps the revisions written a second.
	MemberCountsRate float64 `mapstructure:"member_counts_rate"`
	// MemberCountFill turns on the paced member-count fill: done sets read before
	// cif.CoordinateIndexVersion without a member count, whose file is the primary file of an active
	// Ensemble revision without member_count, go back to pending as fill rows, so their files are
	// read again. Like Fill, a run adds nothing while fill rows are pending. Off once a run requeues
	// none.
	MemberCountFill bool `mapstructure:"member_count_fill"`
	// ResidueRows stores each read's residue rows (cif.CoordinateIndex.ResidueRows) with its chains,
	// for files in our bucket; archive copies get none unless ResidueRowsArchiveCopies is on (their
	// models have RCSB's rows). Off, a read leaves any stored rows as they are. It needs
	// ResidueCounts, so every read that stores rows stores the residue search's counts too: the API
	// gives rows their conformer_count only from the read whose counts the search has (same read
	// time), and a read that kept older counts would pass that check with newer rows.
	ResidueRows bool `mapstructure:"residue_rows"`
	// ResidueRowsArchiveCopies also stores rows for archive copies (the checksum job's copies of
	// archive model files): only the whole-residue rows with a conformer count, and of their values
	// only the count, which the API adds to the rows RCSB gave their models. Their reads write no
	// member report. It needs ResidueRows; with ResidueRowsFill, the fill reads again the archive
	// copies whose last read counted conformers.
	ResidueRowsArchiveCopies bool `mapstructure:"residue_rows_archive_copies"`
	// ResidueRowsFill turns on the paced residue-rows fill: done sets of files in our bucket (and of
	// archive copies, with ResidueRowsArchiveCopies) whose rows are missing, from another
	// cif.ResidueRowsVersion or from an earlier read of the file go back to pending as fill rows.
	// Like Fill, a run adds nothing while fill rows are pending. It needs ResidueRows. Off once a
	// run requeues none.
	ResidueRowsFill bool `mapstructure:"residue_rows_fill"`
	// ResidueMemberReports also writes, for each read with residue rows of a file with several model
	// frames, the member report (cif.ResidueRows.MemberRows): a gzip CSV next to the files of the
	// file's model, recorded as an artifact of the rows' run. It needs ResidueRows. Off, no report is
	// written and reports written before stay.
	ResidueMemberReports bool `mapstructure:"residue_member_reports"`
}

func (c Config) validate() error {
	switch {
	case c.MaxFilesPerRun < 0:
		return errors.New("max_files_per_run must not be negative")
	case c.ClaimFor <= 0:
		return errors.New("claim_for must be positive")
	case c.FileTimeout <= 0:
		return errors.New("file_timeout must be positive")
	case c.RecentWindow <= 0:
		return errors.New("recent_window must be positive")
	case c.FillBatchSize <= 0:
		return errors.New("fill_batch_size must be positive")
	case c.ResidueFill && !c.ResidueCounts:
		return errors.New("residue_fill needs residue_counts")
	case c.MemberCounts && c.MemberCountsPerRun <= 0:
		return errors.New("member_counts_per_run must be positive")
	case c.MemberCounts && (!(c.MemberCountsRate > 0) || math.IsInf(c.MemberCountsRate, 0)):
		return errors.New("member_counts_rate must be a positive number")
	case c.ResidueRowsFill && !c.ResidueRows:
		return errors.New("residue_rows_fill needs residue_rows")
	case c.ResidueMemberReports && !c.ResidueRows:
		return errors.New("residue_member_reports needs residue_rows")
	case c.ResidueRowsArchiveCopies && !c.ResidueRows:
		return errors.New("residue_rows_archive_copies needs residue_rows")
	case c.ResidueRows && !c.ResidueCounts:
		return errors.New("residue_rows needs residue_counts")
	}
	return nil
}

// MemberCountWriter writes member_count revisions (internaljobs.MemberCountWriter).
type MemberCountWriter interface {
	// Write writes up to limit revisions and reports what it did.
	Write(ctx context.Context, limit int) (internaljobs.MemberCountReport, error)
}

// Option configures a CoordinateIndexJob.
type Option func(*CoordinateIndexJob)

// WithMemberCounts gives the job the writer of member_count revisions; Config.MemberCounts needs
// it.
func WithMemberCounts(writer MemberCountWriter) Option {
	return func(job *CoordinateIndexJob) {
		job.memberCountWriter = writer
	}
}

// Files is our bucket: model files are read from it, and member reports are stored in it.
type Files interface {
	modelfiles.StoredFiles
	CopyKey(file cdn.FileUpload) (string, error)
	NewWriter(ctx context.Context, key string) (cdn.ObjectWriter, error)
	URL(key string) (string, error)
}

// CoordinateIndexJob reads every model file with a pending set and stores its chains
// (cif.ReadCoordinateIndex), one file at a time. A chain whose length the file does not state
// takes it from the entry's FASTA records.
type CoordinateIndexJob struct {
	queue  Queue
	files  Files
	cfg    Config
	logger *slog.Logger
	now    func() time.Time
	sleep  func(ctx context.Context, pause time.Duration) error
	// mappings caches the deposited mmCIFs' residue mappings read this run, by deposited file.
	mappings *residueMappings
	// memberCountWriter writes member_count revisions; set when Config.MemberCounts is on.
	memberCountWriter MemberCountWriter
}

func NewCoordinateIndexJob(
	queue Queue,
	files Files,
	cfg Config,
	logger *slog.Logger,
	options ...Option,
) (*CoordinateIndexJob, error) {
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("coordinate index job config: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	job := &CoordinateIndexJob{
		queue:    queue,
		files:    files,
		cfg:      cfg,
		logger:   logger,
		now:      func() time.Time { return time.Now().UTC() },
		sleep:    sleepContext,
		mappings: newResidueMappings(),
	}
	for _, option := range options {
		option(job)
	}
	if cfg.MemberCounts && job.memberCountWriter == nil {
		return nil, errors.New("coordinate index job config: member_counts needs a member count writer")
	}
	return job, nil
}

// sleepContext waits for pause, or returns the context's error if it ends first.
func sleepContext(ctx context.Context, pause time.Duration) error {
	timer := time.NewTimer(pause)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("pause interrupted: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}

// outcome is what one claimed file came to.
type outcome int

const (
	outcomeDone outcome = iota
	outcomeRetryLater
	outcomeFailed
	// outcomeStopped: the run ended during the read; the claim lapses with its lease.
	outcomeStopped
)

type runSummary struct {
	files    int
	outcomes map[outcome]int
}

// Run queues the model files that lack a set and the done files whose models changed entries, adds a
// page of the fill when it is on, then claims and reads due files until nothing is due, the run's
// claiming time is over, or MaxFilesPerRun is reached. It stops with an error only when the
// database fails or ctx ends.
func (j *CoordinateIndexJob) Run(ctx context.Context) error {
	started := j.now()
	claimUntil := started.Add(j.cfg.ClaimFor)
	windowStart := started.Add(-j.cfg.RecentWindow)
	recent, err := j.queue.AddMissingSince(ctx, windowStart, j.cfg.ArchiveFiles)
	if err != nil {
		return fmt.Errorf("add sets for recent model files: %w", err)
	}
	requeued, err := j.queue.RequeueForNewEntries(ctx, windowStart, started)
	if err != nil {
		return fmt.Errorf("queue model files whose models changed entries: %w", err)
	}
	// Only while counts are stored: a read without them keeps the Ensemble state it found, so the
	// same files would be queued on every run.
	ensembleTypeChanges, depositedFiles := int64(0), int64(0)
	if j.cfg.ResidueCounts {
		ensembleTypeChanges, err = j.queue.RequeueForEnsembleTypeChanges(ctx, windowStart, started)
		if err != nil {
			return fmt.Errorf("queue model files whose ensemble type changed: %w", err)
		}
	}
	// Only reads with counts or rows map residue numbering, and each rewrites only its own outcome,
	// so only the outcomes of what this run stores are retried.
	if j.cfg.ResidueCounts || j.cfg.ResidueRows {
		retries := models.ResidueMappingRetries{Counts: j.cfg.ResidueCounts, ResidueRows: j.cfg.ResidueRows}
		depositedFiles, err = j.queue.RequeueForDepositedFiles(ctx, windowStart, started, retries)
		if err != nil {
			return fmt.Errorf("queue model files whose entry's deposited mmCIF became usable: %w", err)
		}
	}
	fill, fillWaiting := int64(0), false
	if j.cfg.Fill {
		fill, fillWaiting, err = j.fill(ctx)
		if err != nil {
			return fmt.Errorf("add sets for stored model files: %w", err)
		}
	}
	residueFill, residueFillWaiting := int64(0), false
	if j.cfg.ResidueFill {
		residueFill, residueFillWaiting, err = j.residueFill(ctx)
		if err != nil {
			return fmt.Errorf("queue model files for conformer counts: %w", err)
		}
	}
	memberCountFill, memberCountFillWaiting := int64(0), false
	if j.cfg.MemberCountFill {
		memberCountFill, memberCountFillWaiting, err = j.memberCountFill(ctx)
		if err != nil {
			return fmt.Errorf("queue model files for member counts: %w", err)
		}
	}
	residueRowsFill, residueRowsFillWaiting := int64(0), false
	if j.cfg.ResidueRowsFill {
		residueRowsFill, residueRowsFillWaiting, err = j.residueRowsFill(ctx)
		if err != nil {
			return fmt.Errorf("queue model files for residue rows: %w", err)
		}
	}
	j.logger.Info("coordinate index job started",
		"recent_sets_added", recent,
		"new_entry_sets_requeued", requeued,
		"ensemble_type_sets_requeued", ensembleTypeChanges,
		"deposited_file_sets_requeued", depositedFiles,
		"fill_sets_added", fill,
		"fill_waiting_for_pending", fillWaiting,
		"residue_counts", j.cfg.ResidueCounts,
		"residue_fill_sets_requeued", residueFill,
		"residue_fill_waiting_for_pending", residueFillWaiting,
		"member_count_fill_sets_requeued", memberCountFill,
		"member_count_fill_waiting_for_pending", memberCountFillWaiting,
		"residue_rows", j.cfg.ResidueRows,
		"residue_rows_archive_copies", j.cfg.ResidueRowsArchiveCopies,
		"residue_rows_fill_sets_requeued", residueRowsFill,
		"residue_rows_fill_waiting_for_pending", residueRowsFillWaiting)
	// Before the reads, so the writes have their time however many files are due; the files read
	// this run give their counts to the next one. The writes spend the run's claim window
	// (ClaimFor), at most MemberCountsPerRun / MemberCountsRate seconds of it. A failed write keeps
	// no file from being read: the run reads, then fails with the write's error.
	var memberCountErr error
	if j.cfg.MemberCounts {
		memberCountErr = j.writeMemberCounts(ctx)
	}
	summary := runSummary{outcomes: map[outcome]int{}}
	for (j.cfg.MaxFilesPerRun == 0 || summary.files < j.cfg.MaxFilesPerRun) && j.now().Before(claimUntil) {
		claims, err := j.queue.ClaimDue(ctx, j.now(), 1, j.cfg.FileTimeout+leaseMargin, maxAttempts)
		if err != nil {
			return errors.Join(memberCountErr, fmt.Errorf("claim a due model file: %w", err))
		}
		if len(claims) == 0 {
			break
		}
		result, err := j.readClaim(ctx, claims[0])
		if err != nil {
			return errors.Join(memberCountErr, fmt.Errorf("read model file of artifact %s: %w", claims[0].ArtifactID, err))
		}
		summary.files++
		summary.outcomes[result]++
		if result == outcomeStopped {
			break
		}
	}
	j.logger.Info("coordinate index job finished",
		"files", summary.files,
		"done", summary.outcomes[outcomeDone],
		"retry_later", summary.outcomes[outcomeRetryLater],
		"failed", summary.outcomes[outcomeFailed],
		"duration", j.now().Sub(started).String())
	if err := ctx.Err(); err != nil {
		return errors.Join(memberCountErr, fmt.Errorf("coordinate index run stopped: %w", err))
	}
	return memberCountErr
}

// fill gives a pending fill set to every model file that has none, and returns how many it added.
// While sets an earlier fill queued are still pending it adds nothing and reports waiting: the
// queue holds about 225,000 fill sets after the first fill run, which the job reads over a day or
// more, and scanning every artifact again each run would find none to add.
//
// It walks pages of FillBatchSize artifacts in id order, from the first, until a page is short.
// After each full page it pauses as long as that page took, so the fill keeps the database at
// most about half busy, as the checksum job does. Each page commits on its own.
func (j *CoordinateIndexJob) fill(ctx context.Context) (int64, bool, error) {
	waiting, err := j.queue.HasPendingFill(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("check pending fill sets: %w", err)
	}
	if waiting {
		return 0, true, nil
	}
	var added int64
	// uuid.Nil sorts before every real artifact id, so the first page starts at the beginning.
	after := uuid.Nil
	for {
		pageStarted := j.now()
		page, err := j.queue.AddFillAfter(ctx, after, j.cfg.FillBatchSize, j.cfg.ArchiveFiles)
		if err != nil {
			return added, false, fmt.Errorf("page after artifact %s: %w", after, err)
		}
		added += page.Added
		if page.Scanned < j.cfg.FillBatchSize {
			return added, false, nil
		}
		after = page.LastArtifactID
		if err := j.sleep(ctx, j.now().Sub(pageStarted)); err != nil {
			return added, false, fmt.Errorf("pause after artifact %s: %w", after, err)
		}
	}
}

// residueFill sends every done set whose conformer counts are missing or from another
// cif.ResidueCountVersion back to pending as a fill row, and returns how many it sent. While fill
// rows are pending (from this fill or the set fill) it sends none and reports waiting, as fill does:
// after its first run the queue holds every such file, which the job reads over a day or more.
//
// It walks pages of FillBatchSize sets in artifact order and pauses after each full page as long as
// the page took, as fill does. Each page commits on its own. A set whose read with counts fails is
// marked failed; its chains stay, and a later run of this fill leaves it alone.
func (j *CoordinateIndexJob) residueFill(ctx context.Context) (int64, bool, error) {
	return j.requeueFill(ctx, cif.ResidueCountVersion, j.queue.RequeueForConformersAfter)
}

// memberCountFill sends every done set read before cif.CoordinateIndexVersion without a member
// count, whose file is the primary file of an active Ensemble revision without member_count, back
// to pending as a fill row, and returns how many it sent; paced and waiting as residueFill. Only
// these files are read again: NMR Deposited files with several models get their count on their next
// read for another reason.
func (j *CoordinateIndexJob) memberCountFill(ctx context.Context) (int64, bool, error) {
	return j.requeueFill(ctx, cif.CoordinateIndexVersion, j.queue.RequeueForMemberCountsAfter)
}

// writeMemberCounts gives up to MemberCountsPerRun active Ensemble revisions the member count of
// their file, and logs what it did.
func (j *CoordinateIndexJob) writeMemberCounts(ctx context.Context) error {
	started := j.now()
	report, err := j.memberCountWriter.Write(ctx, j.cfg.MemberCountsPerRun)
	attributes := []any{"listed", report.Listed}
	for _, outcome := range internaljobs.MemberCountOutcomes {
		attributes = append(attributes, string(outcome), report.Outcomes[outcome])
	}
	attributes = append(attributes, "per_run", j.cfg.MemberCountsPerRun, "duration", j.now().Sub(started).String())
	if err != nil {
		j.logger.Error("member counts stopped", append(attributes, "err", err)...)
		return fmt.Errorf("write member counts: %w", err)
	}
	j.logger.Info("member counts written", attributes...)
	return nil
}

// residueRowsFill sends every done set of a file in our bucket (and, while archive copies get rows,
// of an archive copy) whose residue rows are missing, from another cif.ResidueRowsVersion or from an
// earlier read of the file back to pending as a fill row, and returns how many it sent; paced and
// waiting as residueFill.
func (j *CoordinateIndexJob) residueRowsFill(ctx context.Context) (int64, bool, error) {
	requeue := func(ctx context.Context, after uuid.UUID, limit int, version string, now time.Time) (models.RequeuedSetsPage, error) {
		return j.queue.RequeueForResidueRowsAfter(ctx, after, limit, version, j.cfg.ResidueRowsArchiveCopies, now)
	}
	return j.requeueFill(ctx, cif.ResidueRowsVersion, requeue)
}

// requeuePage is one page of a requeueing fill (Queue.RequeueForConformersAfter,
// Queue.RequeueForResidueRowsAfter with the archive-copies switch bound by residueRowsFill,
// Queue.RequeueForMemberCountsAfter).
type requeuePage func(ctx context.Context, after uuid.UUID, limit int, version string, now time.Time) (models.RequeuedSetsPage, error)

// requeueFill walks the sets with requeue, as residueFill describes.
func (j *CoordinateIndexJob) requeueFill(ctx context.Context, version string, requeue requeuePage) (int64, bool, error) {
	waiting, err := j.queue.HasPendingFill(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("check pending fill sets: %w", err)
	}
	if waiting {
		return 0, true, nil
	}
	var requeued int64
	// uuid.Nil sorts before every real artifact id, so the first page starts at the beginning.
	after := uuid.Nil
	for {
		pageStarted := j.now()
		page, err := requeue(ctx, after, j.cfg.FillBatchSize, version, pageStarted)
		if err != nil {
			return requeued, false, fmt.Errorf("page after artifact %s: %w", after, err)
		}
		requeued += page.Requeued
		if page.Scanned < j.cfg.FillBatchSize {
			return requeued, false, nil
		}
		after = page.LastArtifactID
		if err := j.sleep(ctx, j.now().Sub(pageStarted)); err != nil {
			return requeued, false, fmt.Errorf("pause after artifact %s: %w", after, err)
		}
	}
}

// readClaim reads one claimed file and records the outcome. It returns an error only when
// recording fails.
func (j *CoordinateIndexJob) readClaim(ctx context.Context, claim models.CoordinateIndexClaim) (outcome, error) {
	started := j.now()
	// One deadline for every read of the claim, so a claim never outlives its lease (FileTimeout +
	// leaseMargin) or the run's deadline.
	readCtx, cancel := context.WithTimeout(ctx, j.cfg.FileTimeout)
	defer cancel()
	read, from, readErr := j.read(readCtx, claim)
	var numbering residueNumbering
	rowsScope := residueRowsNone
	if readErr == nil {
		rowsScope, readErr = j.residueRowsScopeOf(from)
	}
	if readErr == nil {
		read, numbering, readErr = j.mapResidues(readCtx, claim, read, rowsScope != residueRowsNone)
	}
	if ctx.Err() != nil {
		return outcomeStopped, nil
	}
	if readErr != nil {
		return j.recordFailure(ctx, claim, readErr)
	}
	var rows *StoredResidueRows
	if rowsScope != residueRowsNone {
		residueRows := read.ResidueRows()
		if warning := residueRows.UnnumberedWarning(); warning != "" {
			read.Warnings = append(read.Warnings, warning)
		}
		rows = &StoredResidueRows{
			Rows:                residueRows,
			Mapping:             numbering.mapping,
			MappingFile:         numbering.depositedFile,
			Key:                 read.Conformers.Key,
			ConformerCountsOnly: rowsScope == residueRowsConformerCounts,
		}
		// A member report gives each member's values; an archive copy's set holds conformer counts
		// only, so only a read storing every row writes one.
		if j.cfg.ResidueMemberReports && rowsScope == residueRowsAll {
			report, warning, err := j.memberReport(readCtx, claim, residueRows)
			if ctx.Err() != nil {
				return outcomeStopped, nil
			}
			if err != nil {
				return j.recordFailure(ctx, claim, fmt.Errorf("member report: %w", err))
			}
			if warning != "" {
				read.Warnings = append(read.Warnings, warning)
			}
			rows.Report = report
		}
	}
	saved, err := j.queue.Save(ctx, claim.ArtifactID, read, numbering.mapping, j.now(), j.cfg.ResidueCounts, rows)
	if err != nil {
		if ctx.Err() != nil {
			return outcomeStopped, nil
		}
		// A save the database refuses counts as a failed attempt, so it is retried and then
		// failed rather than claimed forever; only a failure to record that stops the run.
		return j.recordFailure(ctx, claim, fmt.Errorf("save the chains: %w", err))
	}
	proteinChains, withLength := 0, 0
	for _, chain := range saved.Chains {
		if chain.Protein {
			proteinChains++
		}
		if chain.DepositedLength != nil {
			withLength++
		}
	}
	attributes := []any{
		"artifact_id", claim.ArtifactID,
		"read_from", from,
		"chains", len(saved.Chains),
		"protein_chains", proteinChains,
		"chains_with_length", withLength,
		"entries", saved.Entries,
		"warnings", len(saved.Warnings),
	}
	if conformers := saved.Conformers; conformers != nil {
		attributes = append(attributes, "conformers", string(conformers.Scope), "residue_count_rows", len(conformers.Counts))
		if conformers.Key != nil {
			attributes = append(attributes, "residue_key", string(*conformers.Key))
		}
		if conformers.Mapping != nil {
			attributes = append(attributes, "residue_mapping", string(conformers.Mapping.Outcome))
		}
		if conformers.Residues != nil && conformers.MultiConformerResidues != nil {
			attributes = append(attributes,
				"residues", *conformers.Residues,
				"multi_conformer_residues", *conformers.MultiConformerResidues)
		}
	}
	if rows != nil {
		attributes = append(attributes,
			"residue_rows", rows.Rows.Residues,
			"conformer_rows", rows.Rows.ConformerRows,
			"unnumbered_residues", rows.Rows.Unnumbered)
		if rows.Report != nil {
			attributes = append(attributes, "member_report_rows", rows.Report.Rows, "member_report_artifact_id", rows.Report.File.ID)
		}
	}
	attributes = append(attributes, "duration", j.now().Sub(started).String())
	j.logger.Info("model file read", attributes...)
	return outcomeDone, nil
}

// recordFailure records a failed attempt: retried after a doubling delay, or failed for good after
// maxAttempts or when no retry can change the outcome.
func (j *CoordinateIndexJob) recordFailure(ctx context.Context, claim models.CoordinateIndexClaim, readErr error) (outcome, error) {
	var retryAt *time.Time
	result := outcomeFailed
	final := modelfiles.IsPermanent(readErr) || errors.Is(readErr, cif.ErrCoordinateIndexLimit)
	if !final && claim.Attempts < maxAttempts {
		next := j.now().Add(firstRetryDelay << (claim.Attempts - 1))
		retryAt = &next
		result = outcomeRetryLater
	}
	if err := j.queue.RecordFailure(ctx, claim.ArtifactID, readErr.Error(), retryAt); err != nil {
		return result, fmt.Errorf("record the failure: %w", err)
	}
	j.logger.Warn("model file not read",
		"artifact_id", claim.ArtifactID,
		"attempt", claim.Attempts,
		"retry_at", retryAt,
		"err", readErr)
	return result, nil
}

// read opens a claimed file in our bucket, or our copy of it, and reads its chains.
func (j *CoordinateIndexJob) read(ctx context.Context, claim models.CoordinateIndexClaim) (cif.CoordinateIndex, modelfiles.ReadFrom, error) {
	key, from, err := modelfiles.StoredKey(j.files, modelfiles.Location{
		URI:        claim.URI,
		CopyStatus: claim.CopyStatus,
		StoredURI:  claim.StoredURI,
	})
	if err != nil {
		return cif.CoordinateIndex{}, "", fmt.Errorf("locate the file: %w", err)
	}
	file, err := j.files.Open(ctx, key)
	if err != nil {
		return cif.CoordinateIndex{}, from, fmt.Errorf("open the file: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			j.logger.Warn("close model file failed", "artifact_id", claim.ArtifactID, "err", closeErr)
		}
	}()
	body, format, err := modelfiles.OpenStructure(file, claim.Format)
	if err != nil {
		return cif.CoordinateIndex{}, from, fmt.Errorf("open the structure: %w", err)
	}
	var options []cif.ReadOption
	if j.cfg.ResidueMemberReports {
		// Only a run writing member reports keeps the per-member sums they are made of.
		options = append(options, cif.WithMemberReport())
	}
	index, err := cif.ReadCoordinateIndex(ctx, body, format, options...)
	if err != nil {
		return cif.CoordinateIndex{}, from, fmt.Errorf("read the file: %w", err)
	}
	return index, from, nil
}
