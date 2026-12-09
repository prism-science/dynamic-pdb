package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/rcsb"
)

// ArchiveAnnotationsConfig configures the archive annotations job.
type ArchiveAnnotationsConfig struct {
	// MaxEntriesPerRun caps the revisions one run looks at; 0 means no cap.
	MaxEntriesPerRun int `mapstructure:"max_entries_per_run"`
	// PageSize is how many revisions one page lists and reads from RCSB before writing them.
	PageSize int `mapstructure:"page_size"`
	// DownloadConcurrency caps the entries read from RCSB at once. One entry takes one request
	// for the entry, one for its first assembly and one per polymer entity, in turn.
	DownloadConcurrency int `mapstructure:"download_concurrency"`
	// RunFor is how long after its start a run keeps taking new pages.
	RunFor time.Duration `mapstructure:"run_for"`
	// DryRun reads RCSB and logs what the job would write, and writes nothing.
	DryRun bool `mapstructure:"dry_run"`
}

func (c ArchiveAnnotationsConfig) validate() error {
	switch {
	case c.MaxEntriesPerRun < 0:
		return errors.New("max_entries_per_run must not be negative")
	case c.PageSize <= 0:
		return errors.New("page_size must be positive")
	case c.DownloadConcurrency <= 0:
		return errors.New("download_concurrency must be positive")
	case c.RunFor <= 0:
		return errors.New("run_for must be positive")
	}
	return nil
}

type archiveAnnotationOutcome string

const (
	archiveAnnotationAnnotated archiveAnnotationOutcome = "annotated"
	// archiveAnnotationNotInArchive means RCSB has no such entry. The entry gets empty
	// annotations, so the job does not ask for it again.
	archiveAnnotationNotInArchive archiveAnnotationOutcome = "not_in_archive"
	// archiveAnnotationSkippedNotActive means the revision stopped being the active one while
	// the job read RCSB. The revision that replaced it is a candidate of the next run.
	archiveAnnotationSkippedNotActive archiveAnnotationOutcome = "skipped_not_active"
	// archiveAnnotationFailed means RCSB could not be read. The entry stays a candidate.
	archiveAnnotationFailed archiveAnnotationOutcome = "failed"
)

// ArchiveAnnotationsJob gives every active archive entry revision that has none the archive
// annotations the entry sync writes when it applies a new archive version: the entry's release
// date, classification, molecular weight, polymer composition and oligomeric state, and its
// polymer entities' host organisms, taxonomy lineage, Pfam domains and enzyme classes. It sets
// those keys in place on the active revision, without a new revision, and leaves updated_at as it
// is. A revision activated later from a draft made before the job ran has no annotations and is a
// candidate again.
type ArchiveAnnotationsJob struct {
	database   *db.DB
	rcsbClient *rcsb.RemoteClient
	cfg        ArchiveAnnotationsConfig
	logger     *slog.Logger
	now        func() time.Time
	sleep      func(ctx context.Context, pause time.Duration) error
}

func NewArchiveAnnotationsJob(
	database *db.DB,
	rcsbClient *rcsb.RemoteClient,
	cfg ArchiveAnnotationsConfig,
	logger *slog.Logger,
) (*ArchiveAnnotationsJob, error) {
	if database == nil {
		return nil, errors.New("database is nil")
	}
	if rcsbClient == nil {
		return nil, errors.New("RCSB client is nil")
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("archive annotations config: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &ArchiveAnnotationsJob{
		database:   database,
		rcsbClient: rcsbClient,
		cfg:        cfg,
		logger:     logger,
		now:        func() time.Time { return time.Now().UTC() },
		sleep:      sleepContext,
	}, nil
}

// entryArchiveAnnotations is what the job read from RCSB for one revision.
type entryArchiveAnnotations struct {
	candidate models.ArchiveAnnotationCandidate
	outcome   archiveAnnotationOutcome
	entry     models.EntryArchiveAnnotations
	entities  []models.PolymerEntityArchiveAnnotations
}

// Run takes pages of revisions without annotations until none is left, MaxEntriesPerRun is
// reached or RunFor is over. Each page reads its revisions from RCSB, then writes them, each in
// its own transaction. After each page it pauses as long as that page's writes took.
func (j *ArchiveAnnotationsJob) Run(ctx context.Context) error {
	started := j.now()
	runUntil := started.Add(j.cfg.RunFor)
	j.logger.Info("archive annotations started", "dry_run", j.cfg.DryRun)
	counts := map[archiveAnnotationOutcome]int{}
	revisionCount := 0
	after := uuid.Nil
	for {
		limit := j.cfg.PageSize
		if j.cfg.MaxEntriesPerRun > 0 {
			limit = min(limit, j.cfg.MaxEntriesPerRun-revisionCount)
		}
		if limit <= 0 || !j.now().Before(runUntil) {
			break
		}
		candidates, err := j.database.Entries.ListWithoutArchiveAnnotations(ctx, after, limit)
		if err != nil {
			return fmt.Errorf("list candidates: %w", err)
		}
		if len(candidates) == 0 {
			break
		}
		annotations, err := j.readAll(ctx, candidates)
		if err != nil {
			return fmt.Errorf("read page after revision %s: %w", after, err)
		}
		writesStarted := j.now()
		for _, read := range annotations {
			outcome, err := j.write(ctx, read)
			if err != nil {
				return fmt.Errorf("write revision %s: %w", read.candidate.EntryRevisionID, err)
			}
			counts[outcome]++
		}
		revisionCount += len(candidates)
		after = candidates[len(candidates)-1].EntryRevisionID
		if err := j.sleep(ctx, j.now().Sub(writesStarted)); err != nil {
			return fmt.Errorf("pause after revision %s: %w", after, err)
		}
	}
	j.logger.Info("archive annotations finished",
		"dry_run", j.cfg.DryRun,
		"revisions", revisionCount,
		"annotated", counts[archiveAnnotationAnnotated],
		"not_in_archive", counts[archiveAnnotationNotInArchive],
		"skipped_not_active", counts[archiveAnnotationSkippedNotActive],
		"failed", counts[archiveAnnotationFailed],
		"duration", j.now().Sub(started).String())
	return nil
}

// readAll reads the candidates DownloadConcurrency at a time and returns them in order. It fails
// only when a read of our database fails or the run is cancelled.
func (j *ArchiveAnnotationsJob) readAll(
	ctx context.Context,
	candidates []models.ArchiveAnnotationCandidate,
) ([]entryArchiveAnnotations, error) {
	annotations := make([]entryArchiveAnnotations, len(candidates))
	errs := make([]error, len(candidates))
	slots := make(chan struct{}, j.cfg.DownloadConcurrency)
	var wait sync.WaitGroup
	for index, candidate := range candidates {
		wait.Add(1)
		go func() {
			defer wait.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			annotations[index], errs[index] = j.read(ctx, candidate)
		}()
	}
	wait.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("read revisions: %w", err)
	}
	return annotations, nil
}

// read reads one candidate's polymer entities and what RCSB annotates the entry and each of them
// with. An entry RCSB cannot be read for gives a failed outcome.
func (j *ArchiveAnnotationsJob) read(
	ctx context.Context,
	candidate models.ArchiveAnnotationCandidate,
) (entryArchiveAnnotations, error) {
	entities, err := j.database.PolymerEntities.List(ctx, db.PolymerEntityFilters{EntryRevisionID: &candidate.EntryRevisionID})
	if err != nil {
		return entryArchiveAnnotations{}, fmt.Errorf("list polymer entities of revision %s: %w", candidate.EntryRevisionID, err)
	}
	read, err := j.readArchive(ctx, candidate, entities)
	if ctx.Err() != nil {
		return entryArchiveAnnotations{}, fmt.Errorf("read %s: %w", candidate.PDBID, ctx.Err())
	}
	if err != nil {
		j.logger.Warn("archive annotations failed", "pdb_id", candidate.PDBID, "err", err)
		return entryArchiveAnnotations{candidate: candidate, outcome: archiveAnnotationFailed}, nil
	}
	return read, nil
}

func (j *ArchiveAnnotationsJob) readArchive(
	ctx context.Context,
	candidate models.ArchiveAnnotationCandidate,
	entities []models.PolymerEntity,
) (entryArchiveAnnotations, error) {
	read := entryArchiveAnnotations{candidate: candidate, outcome: archiveAnnotationAnnotated}
	details, err := j.rcsbClient.GetEntryDetails(ctx, candidate.PDBID)
	if errors.Is(err, rcsb.ErrNotFound) {
		read.outcome = archiveAnnotationNotInArchive
		return read, nil
	}
	if err != nil {
		return entryArchiveAnnotations{}, fmt.Errorf("get entry: %w", err)
	}
	annotations, err := archiveAnnotationsFromRCSB(ctx, j.rcsbClient, candidate.PDBID, details)
	if err != nil {
		return entryArchiveAnnotations{}, fmt.Errorf("read entry annotations: %w", err)
	}
	read.entry = *annotations
	for _, entity := range entities {
		labelEntityID := strings.TrimSpace(stringValue(entity.Metadata.LabelEntityID))
		if labelEntityID == "" {
			continue
		}
		entityDetails, err := j.rcsbClient.GetPolymerEntityDetails(ctx, candidate.PDBID, labelEntityID)
		if errors.Is(err, rcsb.ErrNotFound) {
			continue
		}
		if err != nil {
			return entryArchiveAnnotations{}, fmt.Errorf("get polymer entity %s: %w", labelEntityID, err)
		}
		metadata := polymerEntityMetadataFromRCSB(entityDetails, labelEntityID, nil)
		read.entities = append(read.entities, models.PolymerEntityArchiveAnnotations{
			ID:                 entity.ID,
			HostOrganisms:      metadata.HostOrganisms,
			TaxonomyLineageIDs: metadata.TaxonomyLineageIDs,
			PfamDomains:        metadata.PfamDomains,
			EnzymeClasses:      metadata.EnzymeClasses,
		})
	}
	return read, nil
}

// write sets one revision's annotations and its polymer entities', in one transaction, and
// returns the outcome. It writes nothing in a dry run, for a failed read, or when the revision is
// no longer the active one.
func (j *ArchiveAnnotationsJob) write(ctx context.Context, read entryArchiveAnnotations) (archiveAnnotationOutcome, error) {
	if j.cfg.DryRun || read.outcome == archiveAnnotationFailed {
		return read.outcome, nil
	}
	outcome := read.outcome
	err := j.database.Do(ctx, func(ctx context.Context) error {
		err := j.database.Entries.SetArchiveAnnotations(ctx, read.candidate.EntryRevisionID, read.entry)
		if errors.Is(err, db.ErrEntryRevisionNotFound) {
			outcome = archiveAnnotationSkippedNotActive
			return nil
		}
		if err != nil {
			return fmt.Errorf("set entry annotations: %w", err)
		}
		for _, entity := range read.entities {
			if err := j.database.PolymerEntities.SetArchiveAnnotations(ctx, entity); err != nil {
				return fmt.Errorf("set annotations of polymer entity %s: %w", entity.ID, err)
			}
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("write in one transaction: %w", err)
	}
	return outcome, nil
}
