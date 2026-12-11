package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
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

// archiveAnnotationsSummaryPrefix starts the change summary of every revision the job makes, so
// they can be found in the revision history.
const archiveAnnotationsSummaryPrefix = "archive annotations from RCSB"

type archiveAnnotationOutcome string

const (
	archiveAnnotationAnnotated archiveAnnotationOutcome = "annotated"
	// archiveAnnotationNotInArchive means RCSB has no such entry. The entry gets a revision with
	// empty annotations, so the job does not ask for it again.
	archiveAnnotationNotInArchive archiveAnnotationOutcome = "not_in_archive"
	// archiveAnnotationSkippedNotActive means the revision stopped being the active one, or was
	// changed in place, while the job read RCSB. The active revision is a candidate of the next
	// run.
	archiveAnnotationSkippedNotActive archiveAnnotationOutcome = "skipped_not_active"
	// archiveAnnotationFailed means RCSB could not be read. The entry stays a candidate.
	archiveAnnotationFailed archiveAnnotationOutcome = "failed"
)

// ArchiveAnnotationsJob gives every active archive entry revision that has none the archive
// annotations the entry sync writes when it applies a new archive version: the entry's release
// date, classification, molecular weight, polymer composition and oligomeric state, and its
// polymer entities' host organisms, taxonomy lineage, Pfam domains and enzyme classes. Each entry
// gets them as a new active revision, a copy of the one before with the annotations added and a
// change summary that starts with archiveAnnotationsSummaryPrefix; annotated polymer entities are
// new rows of that revision, so the revision before keeps its own. A revision activated later
// from a draft made before the job ran has no annotations and is a candidate again.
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

// entryArchiveAnnotations is what the job read for one candidate: the revision as it was, and
// what RCSB annotates the entry and its polymer entities with.
type entryArchiveAnnotations struct {
	candidate models.ArchiveAnnotationCandidate
	outcome   archiveAnnotationOutcome
	revision  models.EntryRevision
	entry     models.EntryArchiveAnnotations
	// entities are all the revision's polymer entities, with RCSB's annotations on those it has.
	entities []models.PolymerEntity
	// annotatedEntityCount is how many of them the annotations changed.
	annotatedEntityCount int
}

// Run takes pages of revisions without annotations until none is left, MaxEntriesPerRun is
// reached or RunFor is over. Each page reads its revisions from RCSB, then writes a new revision
// for each, each in its own transaction. After each page it pauses as long as that page's writes
// took.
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

// read reads one candidate's revision and polymer entities, and what RCSB annotates the entry and
// each of them with. An entry RCSB cannot be read for gives a failed outcome.
func (j *ArchiveAnnotationsJob) read(
	ctx context.Context,
	candidate models.ArchiveAnnotationCandidate,
) (entryArchiveAnnotations, error) {
	revision, err := j.database.Entries.Get(ctx, db.EntryRevisionFilters{ID: &candidate.EntryRevisionID})
	if err != nil {
		return entryArchiveAnnotations{}, fmt.Errorf("get revision %s: %w", candidate.EntryRevisionID, err)
	}
	entities, err := j.database.PolymerEntities.List(ctx, db.PolymerEntityFilters{EntryRevisionID: &candidate.EntryRevisionID})
	if err != nil {
		return entryArchiveAnnotations{}, fmt.Errorf("list polymer entities of revision %s: %w", candidate.EntryRevisionID, err)
	}
	read, err := j.readArchive(ctx, candidate, *revision, entities)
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
	revision models.EntryRevision,
	entities []models.PolymerEntity,
) (entryArchiveAnnotations, error) {
	read := entryArchiveAnnotations{
		candidate: candidate,
		outcome:   archiveAnnotationAnnotated,
		revision:  revision,
		entities:  entities,
	}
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
	read.entities = make([]models.PolymerEntity, 0, len(entities))
	for _, entity := range entities {
		annotated, err := j.annotatedPolymerEntity(ctx, candidate.PDBID, entity)
		if err != nil {
			return entryArchiveAnnotations{}, err
		}
		if !hasSameArchiveAnnotations(entity.Metadata, annotated.Metadata) {
			read.annotatedEntityCount++
		}
		read.entities = append(read.entities, annotated)
	}
	return read, nil
}

// annotatedPolymerEntity returns the entity with what RCSB annotates it with. An entity without a
// label, or one RCSB has no record of, comes back as it is.
func (j *ArchiveAnnotationsJob) annotatedPolymerEntity(
	ctx context.Context,
	pdbID string,
	entity models.PolymerEntity,
) (models.PolymerEntity, error) {
	labelEntityID := strings.TrimSpace(stringValue(entity.Metadata.LabelEntityID))
	if labelEntityID == "" {
		return entity, nil
	}
	entityDetails, err := j.rcsbClient.GetPolymerEntityDetails(ctx, pdbID, labelEntityID)
	if errors.Is(err, rcsb.ErrNotFound) {
		return entity, nil
	}
	if err != nil {
		return models.PolymerEntity{}, fmt.Errorf("get polymer entity %s: %w", labelEntityID, err)
	}
	metadata := polymerEntityMetadataFromRCSB(entityDetails, labelEntityID, nil)
	entity.Metadata.HostOrganisms = metadata.HostOrganisms
	entity.Metadata.TaxonomyLineageIDs = metadata.TaxonomyLineageIDs
	entity.Metadata.PfamDomains = metadata.PfamDomains
	entity.Metadata.EnzymeClasses = metadata.EnzymeClasses
	return entity, nil
}

// hasSameArchiveAnnotations compares the four archive annotations of a polymer entity; an empty
// list and a missing one are the same.
func hasSameArchiveAnnotations(first models.PolymerEntityMetadata, second models.PolymerEntityMetadata) bool {
	return sameList(first.HostOrganisms, second.HostOrganisms) &&
		sameList(first.TaxonomyLineageIDs, second.TaxonomyLineageIDs) &&
		sameList(first.PfamDomains, second.PfamDomains) &&
		sameList(first.EnzymeClasses, second.EnzymeClasses)
}

func sameList[T any](first []T, second []T) bool {
	return len(first) == 0 && len(second) == 0 || reflect.DeepEqual(first, second)
}

// write gives one entry its annotations as a new active revision, with its polymer entities', in
// one transaction, and returns the outcome. It writes nothing in a dry run, for a failed read, or
// when the revision it read is no longer the active one or was changed since.
func (j *ArchiveAnnotationsJob) write(ctx context.Context, read entryArchiveAnnotations) (archiveAnnotationOutcome, error) {
	if j.cfg.DryRun || read.outcome == archiveAnnotationFailed {
		return read.outcome, nil
	}
	revision := newSyncEntryRevision(read.revision, archiveAnnotationsSummary(read), j.now())
	revision.Metadata.ArchiveAnnotations = &read.entry
	err := activateSyncEntryRevision(ctx, j.database, read.revision, revision, read.entities, read.annotatedEntityCount > 0)
	if errors.Is(err, db.ErrEntryRevisionConflict) || errors.Is(err, db.ErrEntryRevisionNotFound) {
		return archiveAnnotationSkippedNotActive, nil
	}
	if err != nil {
		return "", fmt.Errorf("activate the annotated revision: %w", err)
	}
	return read.outcome, nil
}

// archiveAnnotationsSummary is the change summary of the revision the job makes for one entry: the
// entry values RCSB gave and how many polymer entities it annotated.
func archiveAnnotationsSummary(read entryArchiveAnnotations) string {
	if read.outcome == archiveAnnotationNotInArchive {
		return archiveAnnotationsSummaryPrefix + ": RCSB has no such entry, none added"
	}
	added := make([]string, 0, 5)
	for _, value := range []struct {
		name    string
		present bool
	}{
		{"release_date", read.entry.ReleaseDate != nil},
		{"classification", read.entry.Classification != nil},
		{"molecular_weight_kda", read.entry.MolecularWeightKDa != nil},
		{"polymer_entity_types", read.entry.PolymerEntityTypes != nil},
		{"oligomeric_state", read.entry.OligomericState != nil},
	} {
		if value.present {
			added = append(added, value.name)
		}
	}
	entryValues := "no entry values"
	if len(added) > 0 {
		entryValues = strings.Join(added, ", ") + " added"
	}
	return fmt.Sprintf("%s: %s; %d of %d polymer entities annotated",
		archiveAnnotationsSummaryPrefix, entryValues, read.annotatedEntityCount, len(read.entities))
}
