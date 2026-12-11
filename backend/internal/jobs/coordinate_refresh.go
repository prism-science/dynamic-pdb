package jobs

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
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/archive"
	"dynamic-pdb/lib/cif"
	"dynamic-pdb/lib/rcsb"
)

const coordinateRefreshLockName = "coordinate-refresh"

// coordinateRefreshSummaryPrefix starts the change summary of every revision the refresh makes, so
// the refresh revisions can be found again (a rollback, a report).
const coordinateRefreshSummaryPrefix = "Coordinate file refreshed from "

// coordinateFileHeadLimit is how much of the start of a coordinate file the refresh keeps to read
// its revision history, which archive files write in their first few kilobytes.
const coordinateFileHeadLimit = 1 << 20

// structureModelContentType is the content type of the coordinate data in RCSB's revision records.
const structureModelContentType = "Structure model"

// atomSiteCategory is the mmCIF category of the atom coordinates.
const atomSiteCategory = "atom_site"

// CoordinateRefreshConfig configures one run of the coordinate file refresh.
type CoordinateRefreshConfig struct {
	// Apply writes the new revisions. Without it the run writes nothing and reports what it would do.
	Apply bool
	// IncludeAtomSiteChanged also refreshes the models whose coordinates RCSB changed after our
	// copy (an "Atomic model" revision group, or a changed atom_site). Without it they are held.
	IncludeAtomSiteChanged bool
	// Limit caps the models one run refreshes (or would refresh); 0 means no cap.
	Limit int
	// Rate caps the models examined a second. Each one costs two RCSB requests.
	Rate float64
	// PageSize is how many models one listing reads.
	PageSize int
	// PDBIDs, when not empty, limits the run to the models of these PDB IDs.
	PDBIDs []string
}

// Validate checks a run's settings before the run starts.
func (c CoordinateRefreshConfig) Validate() error {
	switch {
	case c.Limit < 0:
		return errors.New("limit must not be negative")
	case !(c.Rate > 0) || math.IsInf(c.Rate, 0):
		return errors.New("rate must be a positive number")
	case c.PageSize <= 0:
		return errors.New("page size must be positive")
	}
	for _, pdbID := range c.PDBIDs {
		if strings.TrimSpace(pdbID) == "" || pdbID != strings.ToUpper(strings.TrimSpace(pdbID)) {
			return fmt.Errorf("PDB ID %q must be upper case without spaces", pdbID)
		}
	}
	return nil
}

// CoordinateRefreshJob gives each Deposited model whose RCSB coordinate file failed its checksum
// (RCSB reissued the file after we described it, so our copy was never kept) the file RCSB serves
// now. The model gets one new revision that links a new artifact for the same URL, with the sha256
// and size of the bytes the run read and the file's RCSB version; every other link, value and
// field source stays. The checksum job then verifies and copies the new file, and the coordinate
// index, the altloc recompute and the model computations read it like any other. The previous
// revision keeps the old artifact, so its declared sha256 and mismatch stay in the history.
//
// A model is left as it is, and counted by the reason, when RCSB's file and entry disagree on the
// latest version (RCSB is mid-update), when the file matches its declared sha256 again, when RCSB
// changed the coordinates since our copy (held unless IncludeAtomSiteChanged), when a revision of
// the model waits for review, or when it changed while the run read RCSB.
type CoordinateRefreshJob struct {
	database   *db.DB
	rcsbClient *rcsb.RemoteClient
	cfg        CoordinateRefreshConfig
	logger     *slog.Logger
	now        func() time.Time
	sleep      func(ctx context.Context, pause time.Duration) error
}

func NewCoordinateRefreshJob(
	database *db.DB,
	rcsbClient *rcsb.RemoteClient,
	cfg CoordinateRefreshConfig,
	logger *slog.Logger,
) (*CoordinateRefreshJob, error) {
	if database == nil {
		return nil, errors.New("database is nil")
	}
	if rcsbClient == nil {
		return nil, errors.New("RCSB client is nil")
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("coordinate refresh config: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &CoordinateRefreshJob{
		database:   database,
		rcsbClient: rcsbClient,
		cfg:        cfg,
		logger:     logger,
		now:        func() time.Time { return time.Now().UTC() },
		sleep:      sleepContext,
	}, nil
}

// coordinateRefreshOutcome is what a run did, or would do, with one model.
type coordinateRefreshOutcome string

const (
	// refreshRefresh: the model got (or, in a dry run, would get) the new file.
	refreshRefresh coordinateRefreshOutcome = "refresh"
	// refreshAtomSiteChanged: RCSB changed the coordinates since our copy; held without
	// IncludeAtomSiteChanged.
	refreshAtomSiteChanged coordinateRefreshOutcome = "atom_site_changed"
	// refreshMatchesAgain: RCSB serves bytes that match the declared sha256 and size again.
	refreshMatchesAgain coordinateRefreshOutcome = "matches_again"
	// refreshVersionDisagrees: the file's latest version is not the entry's; RCSB is mid-update.
	refreshVersionDisagrees coordinateRefreshOutcome = "version_disagrees"
	// refreshRCSBNotFound: RCSB serves no entry or no coordinate file for the PDB ID.
	refreshRCSBNotFound coordinateRefreshOutcome = "rcsb_not_found"
	// refreshNotRCSBFile: the model has no PDB ID, or its file is not RCSB's coordinate file.
	refreshNotRCSBFile coordinateRefreshOutcome = "not_rcsb_file"
	// refreshInReview: a revision of the model waits for review.
	refreshInReview coordinateRefreshOutcome = "in_review"
	// refreshChangedMeanwhile: the model's active revision, or its entry's or model's state,
	// changed after the listing; a rerun looks at the model again.
	refreshChangedMeanwhile coordinateRefreshOutcome = "changed_meanwhile"
	// refreshFailed: RCSB could not be read, or its file or entry could not be understood.
	refreshFailed coordinateRefreshOutcome = "failed"
)

// coordinateRefreshOutcomes are all the outcomes, in the order a run's finished line reports them.
var coordinateRefreshOutcomes = []coordinateRefreshOutcome{
	refreshRefresh, refreshAtomSiteChanged, refreshMatchesAgain, refreshVersionDisagrees, refreshRCSBNotFound,
	refreshNotRCSBFile, refreshInReview, refreshChangedMeanwhile, refreshFailed,
}

// summaryKey is the outcome's name in a run's finished line: a dry run reports what it would do.
func (o coordinateRefreshOutcome) summaryKey(apply bool) string {
	if o == refreshRefresh {
		if apply {
			return "refreshed"
		}
		return "would_refresh"
	}
	return string(o)
}

// rcsbRevisionsSinceCopy is what RCSB's revision records say happened to an entry's structure
// model since our copy of its coordinate file.
type rcsbRevisionsSinceCopy struct {
	versions   []string
	groups     []string
	categories []string
	// otherContentTypes are content types other than the structure model with revisions since the
	// copy (structure factors, for example); they do not change the coordinate file.
	otherContentTypes []string
	// atomSiteChanged says a version since the copy changed the coordinates.
	atomSiteChanged bool
}

// revisionsSinceCopy reads RCSB's revision records of an entry for the versions released on or
// after the day of our copy. RCSB dates a version by its release day and a copy taken that day may
// predate the release, so the day itself counts: a held model is the safe side of the doubt.
func revisionsSinceCopy(details rcsb.EntryDetails, copiedAt time.Time) (rcsbRevisionsSinceCopy, error) {
	copyDay := copiedAt.UTC().Format(time.DateOnly)
	since := map[int]bool{}
	var result rcsbRevisionsSinceCopy
	history := slices.Clone(details.RevisionHistory)
	sort.Slice(history, func(first int, second int) bool { return history[first].Ordinal < history[second].Ordinal })
	for _, revision := range history {
		released, err := time.Parse(time.RFC3339, revision.RevisionDate)
		if err != nil {
			return rcsbRevisionsSinceCopy{}, fmt.Errorf("revision %d has date %q: %w", revision.Ordinal, revision.RevisionDate, err)
		}
		releaseDay := released.UTC().Format(time.DateOnly)
		if releaseDay < copyDay {
			continue
		}
		if !isStructureModel(revision.DataContentType) {
			result.otherContentTypes = appendNew(result.otherContentTypes, revision.DataContentType)
			continue
		}
		since[revision.Ordinal] = true
		result.versions = append(result.versions,
			fmt.Sprintf("%d.%d (%s)", revision.MajorRevision, revision.MinorRevision, releaseDay))
	}
	for _, group := range details.RevisionGroups {
		if !since[group.RevisionOrdinal] || !isStructureModel(group.DataContentType) {
			continue
		}
		result.groups = appendNew(result.groups, strings.TrimSpace(group.Group))
		if strings.TrimSpace(group.Group) == atomicModelGroup {
			result.atomSiteChanged = true
		}
	}
	for _, category := range details.RevisionCategories {
		if !since[category.RevisionOrdinal] || !isStructureModel(category.DataContentType) {
			continue
		}
		result.categories = appendNew(result.categories, strings.TrimSpace(category.Category))
		if strings.TrimSpace(category.Category) == atomSiteCategory {
			result.atomSiteChanged = true
		}
	}
	return result, nil
}

// isStructureModel says a revision record is about the coordinates. Records without a content
// type are read as the structure model's, the only content type the entry API lists.
func isStructureModel(contentType string) bool {
	contentType = strings.TrimSpace(contentType)
	return contentType == "" || contentType == structureModelContentType
}

func appendNew(values []string, value string) []string {
	if slices.Contains(values, value) {
		return values
	}
	return append(values, value)
}

// groupSplit names a combination of revision groups for the run's split lines; "none" when RCSB
// recorded no structure model version since the copy.
func (s rcsbRevisionsSinceCopy) groupSplit() string {
	if len(s.groups) == 0 {
		return "none"
	}
	groups := slices.Clone(s.groups)
	slices.Sort(groups)
	return strings.Join(groups, "; ")
}

// coordinateFileRead is what the run read of the file RCSB serves now.
type coordinateFileRead struct {
	sha256 string
	size   int64
	// version is the latest structure model version the file's own revision history lists.
	version cif.AuditRevision
}

// limitedBuffer keeps the first limit bytes written to it and accepts the rest unkept.
type limitedBuffer struct {
	buffer bytes.Buffer
	limit  int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.buffer.Len(); room > 0 {
		b.buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// readCoordinateFile streams the coordinate file RCSB serves for pdbID once: its sha256 and size
// from every byte, its latest version from the revision history in its head.
func (j *CoordinateRefreshJob) readCoordinateFile(ctx context.Context, pdbID string) (coordinateFileRead, error) {
	hash := sha256.New()
	head := &limitedBuffer{limit: coordinateFileHeadLimit}
	var size int64
	if _, err := j.rcsbClient.ReadFile(ctx, pdbID, rcsb.CoordinateFile(pdbID), func(body io.Reader) error {
		read, err := io.Copy(io.MultiWriter(hash, head), body)
		size = read
		return err
	}); err != nil {
		return coordinateFileRead{}, fmt.Errorf("read the coordinate file: %w", err)
	}
	// RCSB's .cif files are plain text; a gzip stream would hash fine but read as no history.
	if bytes.HasPrefix(head.buffer.Bytes(), gzipMagic) {
		return coordinateFileRead{}, errors.New("RCSB served a gzip-compressed coordinate file")
	}
	revisions, err := cif.ReadAuditRevisions(head.buffer.String(), size > int64(head.buffer.Len()))
	if err != nil {
		return coordinateFileRead{}, fmt.Errorf("read the coordinate file's revision history: %w", err)
	}
	latest, found := cif.AuditRevision{}, false
	for _, revision := range revisions {
		if isStructureModel(revision.DataContentType) && (!found || revision.Ordinal > latest.Ordinal) {
			latest, found = revision, true
		}
	}
	if !found {
		return coordinateFileRead{}, errors.New("the coordinate file's revision history has no structure model version")
	}
	return coordinateFileRead{sha256: hex.EncodeToString(hash.Sum(nil)), size: size, version: latest}, nil
}

// examination is what the run found for one model, and what it does with it.
type examination struct {
	outcome coordinateRefreshOutcome
	err     error
	latest  models.ArchiveVersion
	since   rcsbRevisionsSinceCopy
	file    coordinateFileRead
	// syncBehind says the model's data-sync job applied an older RCSB version than the latest:
	// the sync catches it up on its next visit, without replacing the refreshed file.
	syncBehind bool
}

// coordinateRefreshReport counts what a run did.
type coordinateRefreshReport struct {
	examined   int
	outcomes   map[coordinateRefreshOutcome]int
	syncBehind int
	// splits counts the examined models by the revision groups RCSB recorded since our copy.
	splits map[string]*coordinateRefreshSplit
}

type coordinateRefreshSplit struct {
	models          int
	atomSiteChanged int
	refresh         int
}

func newCoordinateRefreshReport() *coordinateRefreshReport {
	return &coordinateRefreshReport{
		outcomes: map[coordinateRefreshOutcome]int{},
		splits:   map[string]*coordinateRefreshSplit{},
	}
}

func (r *coordinateRefreshReport) add(found examination) {
	r.outcomes[found.outcome]++
	if found.syncBehind {
		r.syncBehind++
	}
	if found.latest.Version == "" {
		// RCSB was not read (or not understood): the model has no split.
		return
	}
	key := found.since.groupSplit()
	split, ok := r.splits[key]
	if !ok {
		split = &coordinateRefreshSplit{}
		r.splits[key] = split
	}
	split.models++
	if found.since.atomSiteChanged {
		split.atomSiteChanged++
	}
	if found.outcome == refreshRefresh {
		split.refresh++
	}
}

func (r *coordinateRefreshReport) attributes(apply bool) []any {
	attributes := []any{"examined", r.examined}
	for _, outcome := range coordinateRefreshOutcomes {
		attributes = append(attributes, outcome.summaryKey(apply), r.outcomes[outcome])
	}
	return append(attributes, "sync_version_behind", r.syncBehind)
}

// Run works through every listed model, one page at a time, until none is left or Limit models
// are refreshed. Each refresh is its own transaction, so a stopped run leaves only whole changes
// behind. Only one run works at a time.
func (j *CoordinateRefreshJob) Run(ctx context.Context) error {
	ran, err := j.database.RunLocked(ctx, coordinateRefreshLockName, j.run)
	if err != nil {
		return fmt.Errorf("coordinate refresh run: %w", err)
	}
	if !ran {
		return errors.New("another coordinate refresh run holds the lock")
	}
	return nil
}

// run logs its finished line however it ends, with what it did so far: a run stopped by a signal,
// its deadline or an error says so in stopped_by.
func (j *CoordinateRefreshJob) run(ctx context.Context) (err error) {
	started := j.now()
	j.logger.Info("coordinate refresh started",
		"apply", j.cfg.Apply, "include_atom_site_changed", j.cfg.IncludeAtomSiteChanged,
		"limit", j.cfg.Limit, "rate", j.cfg.Rate, "pdb_ids", len(j.cfg.PDBIDs))
	report := newCoordinateRefreshReport()
	stopped := ""
	defer func() {
		if err != nil {
			stopped = "error"
		}
		j.logSplits(report)
		j.logger.Info("coordinate refresh finished", append([]any{
			"apply", j.cfg.Apply, "include_atom_site_changed", j.cfg.IncludeAtomSiteChanged,
			"stopped_by", stopped, "took", j.now().Sub(started).Round(time.Second).String(),
		}, report.attributes(j.cfg.Apply)...)...)
	}()
	pace := &pacer{interval: time.Duration(float64(time.Second) / j.cfg.Rate), now: j.now, sleep: j.sleep}
	afterModelID := ""
pages:
	for {
		listed, err := j.database.CoordinateRefresh.MismatchedAfter(ctx, afterModelID, j.cfg.PageSize, j.cfg.PDBIDs)
		if err != nil {
			return fmt.Errorf("list models with a mismatched coordinate file: %w", err)
		}
		if len(listed) == 0 {
			break
		}
		for _, model := range listed {
			if j.cfg.Limit > 0 && report.outcomes[refreshRefresh] >= j.cfg.Limit {
				stopped = "limit"
				break pages
			}
			if err := pace.wait(ctx); err != nil {
				return fmt.Errorf("model %s: %w", model.ModelID, err)
			}
			report.examined++
			found, err := j.examine(ctx, model)
			if err != nil {
				return fmt.Errorf("model %s: %w", model.ModelID, err)
			}
			if found.outcome == refreshRefresh && j.cfg.Apply {
				found.outcome, err = j.write(ctx, model, found)
				if err != nil {
					return fmt.Errorf("model %s: %w", model.ModelID, err)
				}
			}
			report.add(found)
			j.logModel(model, found)
		}
		afterModelID = listed[len(listed)-1].ModelID
	}
	return nil
}

// examine reads RCSB's entry and coordinate file for a listed model and decides what the run does
// with it. RCSB errors become the model's outcome; only a stopped run returns an error.
func (j *CoordinateRefreshJob) examine(ctx context.Context, listed db.MismatchedCoordinateFile) (examination, error) {
	found, err := j.readRCSB(ctx, listed)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return examination{}, fmt.Errorf("read RCSB: %w", ctxErr)
	}
	if err != nil {
		found.err = err
		if errors.Is(err, rcsb.ErrNotFound) {
			found.outcome = refreshRCSBNotFound
		} else {
			found.outcome = refreshFailed
		}
		return found, nil
	}
	if found.outcome != "" {
		return found, nil
	}
	found.syncBehind = listed.SyncVersion != nil && listed.SyncVersion.Ordinal < found.latest.Ordinal
	switch {
	case found.file.version.Version() != found.latest.Version:
		found.outcome = refreshVersionDisagrees
	case listed.File.SHA256 != nil && *listed.File.SHA256 == found.file.sha256 &&
		listed.File.SizeBytes != nil && *listed.File.SizeBytes == found.file.size:
		found.outcome = refreshMatchesAgain
	case found.since.atomSiteChanged && !j.cfg.IncludeAtomSiteChanged:
		found.outcome = refreshAtomSiteChanged
	case listed.InReview:
		found.outcome = refreshInReview
	default:
		found.outcome = refreshRefresh
	}
	return found, nil
}

// readRCSB reads what examine decides from. It sets the outcome itself only for a model whose file
// is not RCSB's coordinate file.
func (j *CoordinateRefreshJob) readRCSB(ctx context.Context, listed db.MismatchedCoordinateFile) (examination, error) {
	pdbID := strings.TrimSpace(listed.PDBID)
	if pdbID == "" {
		return examination{outcome: refreshNotRCSBFile, err: errors.New("the model has no PDB ID")}, nil
	}
	coordinateFile, err := j.rcsbClient.GetFile(ctx, pdbID, rcsb.CoordinateFile(pdbID))
	if err != nil {
		return examination{}, fmt.Errorf("get the RCSB coordinate file URL: %w", err)
	}
	if stringValue(listed.File.URI) != coordinateFile.URI {
		return examination{
			outcome: refreshNotRCSBFile,
			err:     fmt.Errorf("the model's file is %s, not RCSB's coordinate file %s", stringValue(listed.File.URI), coordinateFile.URI),
		}, nil
	}
	details, err := j.rcsbClient.GetEntryDetails(ctx, pdbID)
	if err != nil {
		return examination{}, fmt.Errorf("get the RCSB entry: %w", err)
	}
	latest, err := archiveVersionOf(archive.MapEntry(details))
	if err != nil {
		return examination{}, fmt.Errorf("read the RCSB entry's version: %w", err)
	}
	since, err := revisionsSinceCopy(details, listed.File.CreatedAt)
	if err != nil {
		return examination{latest: latest}, fmt.Errorf("read the RCSB entry's revision records: %w", err)
	}
	file, err := j.readCoordinateFile(ctx, pdbID)
	if err != nil {
		return examination{latest: latest, since: since}, err
	}
	return examination{latest: latest, since: since, file: file}, nil
}

// write makes the model's refresh revision and returns what became of the model. Under the entry
// lock it checks that the listed revision is still active and that no revision waits for review.
func (j *CoordinateRefreshJob) write(
	ctx context.Context,
	listed db.MismatchedCoordinateFile,
	found examination,
) (coordinateRefreshOutcome, error) {
	now := j.now()
	replacement, err := newCoordinateArtifact(listed.File, found.latest, now)
	if err != nil {
		return "", fmt.Errorf("prepare the new coordinate file: %w", err)
	}
	replacement.SHA256 = &found.file.sha256
	replacement.SizeBytes = &found.file.size
	if fieldErrors := coordinateFileErrors(replacement); len(fieldErrors) > 0 {
		return "", fmt.Errorf("the new coordinate file breaks the artifact rules: %v", fieldErrors)
	}
	revisionID, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("new revision id: %w", err)
	}
	summary := coordinateRefreshSummary(listed.File, found)
	outcome := refreshRefresh
	if err := j.database.Do(ctx, func(ctx context.Context) error {
		if err := j.database.Entries.Lock(ctx, listed.EntryID); err != nil {
			return fmt.Errorf("lock entry: %w", err)
		}
		base, status, err := activeBaseRevision(ctx, j.database, listed.EntryID, listed.ModelID, listed.RevisionID)
		if err != nil {
			return err
		}
		switch status {
		case "":
		case ComputedRevisionInReview:
			outcome = refreshInReview
			return nil
		case ComputedBaseChanged, ComputedEntryNotActive, ComputedModelDeleted:
			outcome = refreshChangedMeanwhile
			return nil
		default:
			return fmt.Errorf("unknown computed revision status: %s", status)
		}
		if base.PrimaryArtifactID == nil || *base.PrimaryArtifactID != listed.File.ID {
			outcome = refreshChangedMeanwhile
			return nil
		}
		return j.saveRefresh(ctx, *base, listed.File.ID, replacement, revisionID, summary, now)
	}); err != nil {
		return "", fmt.Errorf("save the coordinate refresh revision: %w", err)
	}
	return outcome, nil
}

// saveRefresh creates the new file and the revision that links it in the previous file's place,
// then activates the revision and moves the model's search row to it. It runs in the transaction
// that checked base.
func (j *CoordinateRefreshJob) saveRefresh(
	ctx context.Context,
	base models.ModelRevision,
	previousFileID uuid.UUID,
	replacement models.Artifact,
	revisionID uuid.UUID,
	summary string,
	now time.Time,
) error {
	if _, err := j.database.Artifacts.Create(ctx, replacement); err != nil {
		return fmt.Errorf("create the new coordinate file: %w", err)
	}
	revision := base
	revision.ID = revisionID
	revision.ParentRevisionID = new(base.ID)
	revision.RevisionNumber = nil
	revision.State = models.RevisionStateInReview
	revision.ChangeSummary = new(summary)
	revision.PublishedAt = nil
	revision.IdempotencyKey = nil
	revision.CreatedBy = dataSyncUserID
	revision.CreatedAt = now
	revision.UpdatedAt = now
	revision.PrimaryArtifactID = coordinatePrimaryArtifact(base.PrimaryArtifactID, previousFileID, replacement.ID)
	revision.Metadata.AltLocFraction = coordinateAltlocFraction(base.Metadata.AltLocFraction, base.PrimaryArtifactID, previousFileID)
	created, err := j.database.Models.Create(ctx, base.EntryID, revision)
	if err != nil {
		return fmt.Errorf("create model revision: %w", err)
	}
	parentLinks, err := j.database.Artifacts.ModelRevisionArtifactIDs(ctx, base.ID)
	if err != nil {
		return fmt.Errorf("list parent artifact links: %w", err)
	}
	for _, artifactID := range coordinateArtifactLinks(parentLinks, previousFileID, replacement.ID) {
		if err := j.database.Artifacts.AttachToModelRevision(ctx, created.ID, artifactID); err != nil {
			return fmt.Errorf("link artifact %s: %w", artifactID, err)
		}
	}
	if err := j.database.Runs.CopyModelRevisionLinks(ctx, base.ID, created.ID); err != nil {
		return fmt.Errorf("copy run links: %w", err)
	}
	if err := j.database.Metrics.CopyModelRevisionLinks(ctx, base.ID, created.ID); err != nil {
		return fmt.Errorf("copy metric links: %w", err)
	}
	activated, err := j.database.Models.ActivateRevision(ctx, created.ID)
	if err != nil {
		return fmt.Errorf("activate model revision: %w", err)
	}
	if err := j.database.EntrySearch.DeleteModelRevision(ctx, base); err != nil {
		return fmt.Errorf("remove previous model revision from search index: %w", err)
	}
	if err := j.database.EntrySearch.IndexModelRevision(ctx, *activated); err != nil {
		return fmt.Errorf("index active model revision: %w", err)
	}
	return nil
}

// coordinateRefreshSummary is the change summary of a refresh revision, for example "Coordinate
// file refreshed from RCSB version 2.0 (2026-08-12): Derived calculations; Structure summary. The
// file read on 2026-08-10 (sha256 3f9a1b2c4d5e…) stays on the previous revision."
func coordinateRefreshSummary(previous models.Artifact, found examination) string {
	summary := coordinateRefreshSummaryPrefix + archiveChangeSummary(found.latest, found.latest, nil)
	if len(found.since.groups) > 0 {
		summary += ": " + strings.Join(found.since.groups, "; ")
	}
	summary += ". The file read on " + previous.CreatedAt.UTC().Format(time.DateOnly)
	if previous.SHA256 != nil && len(*previous.SHA256) > 12 {
		summary += " (sha256 " + (*previous.SHA256)[:12] + "…)"
	}
	return summary + " stays on the previous revision."
}

func (j *CoordinateRefreshJob) logModel(listed db.MismatchedCoordinateFile, found examination) {
	attributes := []any{
		"entry_id", listed.EntryID,
		"model_id", listed.ModelID,
		"revision_id", listed.RevisionID,
		"pdb_id", listed.PDBID,
		"artifact_id", listed.File.ID,
		"outcome", found.outcome.summaryKey(j.cfg.Apply),
		"copied_on", listed.File.CreatedAt.UTC().Format(time.DateOnly),
		"declared_sha256", stringValue(listed.File.SHA256),
	}
	if found.latest.Version != "" {
		attributes = append(attributes,
			"rcsb_version", found.latest.Version,
			"versions_since_copy", strings.Join(found.since.versions, "; "),
			"groups_since_copy", strings.Join(found.since.groups, "; "),
			"categories_since_copy", strings.Join(found.since.categories, "; "),
			"other_content_types_since_copy", strings.Join(found.since.otherContentTypes, "; "),
			"atom_site_changed", found.since.atomSiteChanged,
			"sync_version_behind", found.syncBehind,
		)
	}
	if found.file.sha256 != "" {
		attributes = append(attributes,
			"file_version", found.file.version.Version(),
			"file_sha256", found.file.sha256,
			"file_size", found.file.size,
		)
	}
	switch found.outcome {
	case refreshRefresh, refreshAtomSiteChanged, refreshMatchesAgain, refreshVersionDisagrees, refreshInReview,
		refreshChangedMeanwhile:
		j.logger.Info("coordinate refresh model", append(attributes, "dry_run", !j.cfg.Apply)...)
	case refreshRCSBNotFound, refreshNotRCSBFile, refreshFailed:
		j.logger.Warn("coordinate refresh model", append(attributes, "dry_run", !j.cfg.Apply, "err", found.err)...)
	default:
		panic(fmt.Sprintf("unknown coordinate refresh outcome: %s", found.outcome))
	}
}

// logSplits logs one line per combination of revision groups RCSB recorded since our copy, most
// models first: how many models, how many of them had their coordinates changed, how many the run
// refreshed (or would refresh).
func (j *CoordinateRefreshJob) logSplits(report *coordinateRefreshReport) {
	keys := make([]string, 0, len(report.splits))
	for key := range report.splits {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(first int, second int) bool {
		if report.splits[keys[first]].models != report.splits[keys[second]].models {
			return report.splits[keys[first]].models > report.splits[keys[second]].models
		}
		return keys[first] < keys[second]
	})
	for _, key := range keys {
		split := report.splits[key]
		j.logger.Info("coordinate refresh split",
			"groups_since_copy", key, "models", split.models, "atom_site_changed", split.atomSiteChanged,
			refreshRefresh.summaryKey(j.cfg.Apply), split.refresh)
	}
}
