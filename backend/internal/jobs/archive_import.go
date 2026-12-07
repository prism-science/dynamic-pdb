package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/services/cdn"
	"dynamic-pdb/backend/internal/validation"
	"dynamic-pdb/lib/rcsb"
	"dynamic-pdb/lib/sifts"
)

const (
	// archiveImportLockName keeps the weekly and backfill runs from running at once.
	archiveImportLockName = "archive-import"
	// archiveImportMaxAttempts is how many real runs try a PDB ID that keeps failing.
	archiveImportMaxAttempts = 3
	// archiveImportFinishTimeout bounds storing how a run ended after its context was cancelled.
	archiveImportFinishTimeout = 30 * time.Second
	archiveImportDay           = 24 * time.Hour
)

// ArchiveImportConfig configures the archive import job. Each mode has its own switch, so
// the weekly run and the backfill go on separately, dev first.
type ArchiveImportConfig struct {
	Weekly   ArchiveImportWeeklyConfig   `mapstructure:"weekly"`
	Backfill ArchiveImportBackfillConfig `mapstructure:"backfill"`
	Rule     ArchiveImportRule           `mapstructure:"rule"`
	// DownloadConcurrency caps the entries read from RCSB at once.
	DownloadConcurrency int `mapstructure:"download_concurrency"`
	// RunFor is how long after its start a run keeps taking new pages of entries.
	RunFor time.Duration `mapstructure:"run_for"`
}

// ArchiveImportWeeklyConfig configures the run after each Wednesday PDB release.
type ArchiveImportWeeklyConfig struct {
	Enabled bool `mapstructure:"enabled"`
	// DryRun records what the run would do, in ledger rows marked dry_run, and creates nothing.
	DryRun bool `mapstructure:"dry_run"`
	// FirstReleaseDate (YYYY-MM-DD) is where the first window starts, and no window starts
	// earlier: the switch-on date, so the weekly run never backfills.
	FirstReleaseDate string `mapstructure:"first_release_date"`
	// OverlapDays is how far before the end of the last complete window the next one starts, so
	// an entry RCSB lists late is still seen.
	OverlapDays int `mapstructure:"overlap_days"`
}

// ArchiveImportBackfillConfig configures the batched import of a past release window.
type ArchiveImportBackfillConfig struct {
	Enabled bool `mapstructure:"enabled"`
	// DryRun records what the run would do, in ledger rows marked dry_run, and creates nothing.
	DryRun bool `mapstructure:"dry_run"`
	// ReleasedFrom and ReleasedTo (YYYY-MM-DD, both included) are the release window; a window
	// ending after today ends today.
	ReleasedFrom string `mapstructure:"released_from"`
	ReleasedTo   string `mapstructure:"released_to"`
	// MaxEntriesPerRun stops a run once it added this many entries; 0 means no cap.
	MaxEntriesPerRun int `mapstructure:"max_entries_per_run"`
}

// archiveImportModeSettings are the switches of one mode.
type archiveImportModeSettings struct {
	enabled bool
	dryRun  bool
	// maxEntriesPerRun is the cap on entries one run adds; 0 means no cap. The weekly run has
	// none: RunFor bounds it, and the next run goes on.
	maxEntriesPerRun int
}

func (c ArchiveImportConfig) modeSettings(mode models.ArchiveImportMode) (archiveImportModeSettings, error) {
	switch mode {
	case models.ArchiveImportModeWeekly:
		return archiveImportModeSettings{enabled: c.Weekly.Enabled, dryRun: c.Weekly.DryRun}, nil
	case models.ArchiveImportModeBackfill:
		return archiveImportModeSettings{
			enabled:          c.Backfill.Enabled,
			dryRun:           c.Backfill.DryRun,
			maxEntriesPerRun: c.Backfill.MaxEntriesPerRun,
		}, nil
	default:
		return archiveImportModeSettings{}, fmt.Errorf("unknown archive import mode: %s", mode)
	}
}

// ModeEnabled reports whether mode's switch is on.
func (c ArchiveImportConfig) ModeEnabled(mode models.ArchiveImportMode) (bool, error) {
	settings, err := c.modeSettings(mode)
	if err != nil {
		return false, fmt.Errorf("read archive import switches: %w", err)
	}
	return settings.enabled, nil
}

func (c ArchiveImportConfig) validate(mode models.ArchiveImportMode) error {
	if err := c.Rule.validate(); err != nil {
		return fmt.Errorf("rule: %w", err)
	}
	switch {
	case c.DownloadConcurrency <= 0:
		return errors.New("download_concurrency must be positive")
	case c.RunFor <= 0:
		return errors.New("run_for must be positive")
	}
	switch mode {
	case models.ArchiveImportModeWeekly:
		if _, err := parseArchiveImportDate("weekly.first_release_date", c.Weekly.FirstReleaseDate); err != nil {
			return fmt.Errorf("weekly window: %w", err)
		}
		if c.Weekly.OverlapDays < 0 {
			return errors.New("weekly.overlap_days must not be negative")
		}
		return nil
	case models.ArchiveImportModeBackfill:
		from, err := parseArchiveImportDate("backfill.released_from", c.Backfill.ReleasedFrom)
		if err != nil {
			return fmt.Errorf("backfill window: %w", err)
		}
		to, err := parseArchiveImportDate("backfill.released_to", c.Backfill.ReleasedTo)
		if err != nil {
			return fmt.Errorf("backfill window: %w", err)
		}
		if to.Before(from) {
			return errors.New("backfill.released_to must not be before backfill.released_from")
		}
		if c.Backfill.MaxEntriesPerRun < 0 {
			return errors.New("backfill.max_entries_per_run must not be negative")
		}
		return nil
	default:
		return fmt.Errorf("unknown archive import mode: %s", mode)
	}
}

func parseArchiveImportDate(name string, value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, fmt.Errorf("%s is required", name)
	}
	date, err := time.Parse(time.DateOnly, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be a date (YYYY-MM-DD): %w", name, err)
	}
	return date, nil
}

// archiveReleaseSource lists the entries RCSB released in a window and reads their summaries.
type archiveReleaseSource interface {
	ListReleased(ctx context.Context, from time.Time, to time.Time) ([]string, error)
	GetEntrySummaries(ctx context.Context, pdbIDs []string) (map[string]rcsb.EntrySummary, error)
}

// archiveThumbnailStore stores a copy of an entry's RCSB image in our bucket.
type archiveThumbnailStore interface {
	CopyKey(file cdn.FileUpload) (string, error)
	NewWriter(ctx context.Context, key string) (cdn.ObjectWriter, error)
	URL(key string) (string, error)
}

// ArchiveImportJob adds the PDB entries RCSB released in a window that meet the inclusion rule,
// each as an active archive entry with its Deposited model, built with the archive sync's own
// builders, and scheduled for the sync. A re-refinement of an entry Dynamic PDB holds is filed as
// an in-review Deposited model of that entry instead. Every decision goes to the ledger
// (archive_import_items), and every run to archive_import_runs.
type ArchiveImportJob struct {
	database       *db.DB
	rcsbClient     *rcsb.RemoteClient
	releases       archiveReleaseSource
	thumbnails     archiveThumbnailStore
	mode           models.ArchiveImportMode
	cfg            ArchiveImportConfig
	dryRun         bool
	maxEntries     int
	validationMode validation.Mode
	logger         *slog.Logger
	entrySync      *entrySyncStrategy
	modelSync      *modelSyncStrategy
	now            func() time.Time
	sleep          func(ctx context.Context, pause time.Duration) error
	// pageSize is how many PDB IDs one summaries request reads: rcsb.MaxSummaryBatch, smaller
	// in tests.
	pageSize int
}

// ArchiveImportSources are the services the archive import reads from and writes files to.
type ArchiveImportSources struct {
	RCSB     *rcsb.RemoteClient
	SIFTS    *sifts.RemoteClient
	Releases archiveReleaseSource
	// Thumbnails stores the copies of the entries' images; *cdn.ArtifactStore in production.
	Thumbnails archiveThumbnailStore
}

func NewArchiveImportJob(
	database *db.DB,
	sources ArchiveImportSources,
	mode models.ArchiveImportMode,
	cfg ArchiveImportConfig,
	validationMode validation.Mode,
	logger *slog.Logger,
) (*ArchiveImportJob, error) {
	switch {
	case database == nil:
		return nil, errors.New("database is nil")
	case sources.RCSB == nil:
		return nil, errors.New("RCSB client is nil")
	case sources.SIFTS == nil:
		return nil, errors.New("SIFTS client is nil")
	case sources.Releases == nil:
		return nil, errors.New("RCSB release source is nil")
	case sources.Thumbnails == nil:
		return nil, errors.New("thumbnail store is nil")
	}
	if err := cfg.validate(mode); err != nil {
		return nil, fmt.Errorf("archive import config: %w", err)
	}
	if err := validationMode.Validate(); err != nil {
		return nil, fmt.Errorf("validation mode: %w", err)
	}
	settings, err := cfg.modeSettings(mode)
	if err != nil {
		return nil, fmt.Errorf("archive import config: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}
	now := func() time.Time { return time.Now().UTC() }
	return &ArchiveImportJob{
		database:       database,
		rcsbClient:     sources.RCSB,
		releases:       sources.Releases,
		thumbnails:     sources.Thumbnails,
		mode:           mode,
		cfg:            cfg,
		dryRun:         settings.dryRun,
		maxEntries:     settings.maxEntriesPerRun,
		validationMode: validationMode,
		logger:         logger,
		// The sync's own builders, so an imported entry has exactly the values a sync gives.
		// Coordinate revisions and the missing-residue-data fill run only in the model sync's
		// syncModel, which the import never calls (it builds residue data itself), so both stay off.
		entrySync: newEntrySyncStrategy(database, sources.RCSB, sources.SIFTS, logger, now, validationMode),
		modelSync: newModelSyncStrategy(database, sources.RCSB, logger, now, validationMode, false, false),
		now:       now,
		sleep:     sleepContext,
		pageSize:  rcsb.MaxSummaryBatch,
	}, nil
}

// archiveImportWindow is the release window of one run, both days included.
type archiveImportWindow struct {
	from time.Time
	to   time.Time
}

func (w archiveImportWindow) empty() bool {
	return w.to.Before(w.from)
}

// Run imports the run's window under the job's database lock. A run that finds the lock taken
// (the other mode is running) does nothing.
func (j *ArchiveImportJob) Run(ctx context.Context) error {
	ran, err := j.database.RunLocked(ctx, archiveImportLockName, j.run)
	if err != nil {
		return fmt.Errorf("archive import: %w", err)
	}
	if !ran {
		j.logger.Info("archive import skipped: another run holds the lock", "mode", j.mode)
	}
	return nil
}

func (j *ArchiveImportJob) run(ctx context.Context) error {
	started := j.now()
	window, err := j.window(ctx, started)
	if err != nil {
		return fmt.Errorf("work out the release window: %w", err)
	}
	run := models.ArchiveImportRun{
		ID:           uuid.New(),
		Mode:         j.mode,
		DryRun:       j.dryRun,
		ReleasedFrom: window.from,
		ReleasedTo:   window.to,
		StartedAt:    started,
		Counts:       map[models.ArchiveImportOutcome]int{},
	}
	if window.empty() {
		// The weekly run's first release date is still ahead: nothing to list yet.
		run.ReleasedTo = window.from
	}
	j.logger.Info("archive import started",
		"mode", j.mode, "dry_run", j.dryRun,
		"released_from", window.from.Format(time.DateOnly),
		"released_to", window.to.Format(time.DateOnly),
		"rule", j.cfg.Rule.fingerprint())
	if err := j.database.ArchiveImports.StartRun(ctx, run); err != nil {
		return fmt.Errorf("start run: %w", err)
	}

	status, runErr := models.ArchiveImportRunComplete, error(nil)
	if !window.empty() {
		status, runErr = j.importWindow(ctx, window, &run)
	}
	if runErr != nil {
		status = models.ArchiveImportRunFailed
		run.Error = new(runErr.Error())
	}
	run.Status = status
	run.FinishedAt = new(j.now())
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), archiveImportFinishTimeout)
	defer cancel()
	finishErr := j.database.ArchiveImports.FinishRun(finishCtx, run)
	j.logReport(run, started)
	if err := errors.Join(runErr, finishErr); err != nil {
		return fmt.Errorf("run %s: %w", run.ID, err)
	}
	return nil
}

// window returns the run's release window. The weekly window ends today and starts OverlapDays
// before the end of the last complete weekly window, never before FirstReleaseDate. The backfill
// window is the configured one, ending today at the latest.
func (j *ArchiveImportJob) window(ctx context.Context, now time.Time) (archiveImportWindow, error) {
	today := now.UTC().Truncate(archiveImportDay)
	switch j.mode {
	case models.ArchiveImportModeWeekly:
		first, err := parseArchiveImportDate("weekly.first_release_date", j.cfg.Weekly.FirstReleaseDate)
		if err != nil {
			return archiveImportWindow{}, fmt.Errorf("weekly window: %w", err)
		}
		from := first
		last, err := j.database.ArchiveImports.LastCompleteWindowEnd(ctx, models.ArchiveImportModeWeekly)
		if err != nil {
			return archiveImportWindow{}, fmt.Errorf("read the last weekly window: %w", err)
		}
		if last != nil {
			from = maxTime(first, last.AddDate(0, 0, -j.cfg.Weekly.OverlapDays))
		}
		return archiveImportWindow{from: from, to: today}, nil
	case models.ArchiveImportModeBackfill:
		from, err := parseArchiveImportDate("backfill.released_from", j.cfg.Backfill.ReleasedFrom)
		if err != nil {
			return archiveImportWindow{}, fmt.Errorf("backfill window: %w", err)
		}
		to, err := parseArchiveImportDate("backfill.released_to", j.cfg.Backfill.ReleasedTo)
		if err != nil {
			return archiveImportWindow{}, fmt.Errorf("backfill window: %w", err)
		}
		if to.After(today) {
			to = today
		}
		return archiveImportWindow{from: from, to: to}, nil
	default:
		return archiveImportWindow{}, fmt.Errorf("unknown archive import mode: %s", j.mode)
	}
}

func maxTime(first time.Time, second time.Time) time.Time {
	if second.After(first) {
		return second
	}
	return first
}

// importWindow lists the window's releases, leaves out those an earlier run settled, and decides
// the rest a page of pageSize at a time, oldest first. Failures that still have
// attempts left go first, even when the window no longer lists them. It stops taking pages once
// RunFor is over or the run added maxEntries entries; the run is then partial, and the next run
// goes on where it stopped. After each write batch it pauses as long as the batch's writes took.
func (j *ArchiveImportJob) importWindow(
	ctx context.Context,
	window archiveImportWindow,
	run *models.ArchiveImportRun,
) (models.ArchiveImportRunStatus, error) {
	listed, err := j.releases.ListReleased(ctx, window.from, window.to)
	if err != nil {
		return "", fmt.Errorf("list releases: %w", err)
	}
	run.Listed = len(listed)
	rule := j.cfg.Rule.fingerprint()
	settled, err := j.database.ArchiveImports.Settled(ctx, listed, rule, archiveImportMaxAttempts)
	if err != nil {
		return "", fmt.Errorf("read settled PDB IDs: %w", err)
	}
	retryable, err := j.database.ArchiveImports.Retryable(ctx, archiveImportMaxAttempts)
	if err != nil {
		return "", fmt.Errorf("read retryable PDB IDs: %w", err)
	}
	pending := withRetries(retryable, listed, settled)
	run.PreviouslyDecided = len(settled)
	if outside := len(pending) - (len(listed) - len(settled)); outside > 0 {
		j.logger.Info("archive import retries failures from outside the window", "mode", j.mode, "count", outside)
	}

	pass := newArchiveImportPass(run, rule, retryable)
	runUntil := run.StartedAt.Add(j.cfg.RunFor)
	for len(pending) > 0 {
		if j.roomLeft(*run) == 0 || !j.now().Before(runUntil) {
			return models.ArchiveImportRunPartial, nil
		}
		page := pending[:min(j.pageSize, len(pending))]
		rest := pending[len(page):]
		undecided, rest, err := j.importPage(ctx, page, rest, pass)
		if err != nil {
			return "", fmt.Errorf("import page of %d PDB IDs: %w", len(page), err)
		}
		pending = slices.Concat(undecided, rest)
	}
	return models.ArchiveImportRunComplete, nil
}

// archiveImportPass is what one run keeps while it decides its pending PDB IDs.
type archiveImportPass struct {
	run  *models.ArchiveImportRun
	rule string
	// dryRunAdded holds the PDB IDs a dry run recorded as added. A real run would hold them, so
	// the dry run files their re-refinements under them as the real run would.
	dryRunAdded map[string]bool
	// failing holds the PDB IDs whose import failed and is tried again: the retryable failures
	// the run started with and the failures of this run. A re-refinement of one waits for it.
	failing map[string]bool
}

func newArchiveImportPass(run *models.ArchiveImportRun, rule string, retryable []string) *archiveImportPass {
	failing := make(map[string]bool, len(retryable))
	for _, pdbID := range retryable {
		failing[pdbID] = true
	}
	return &archiveImportPass{
		run:         run,
		rule:        rule,
		dryRunAdded: map[string]bool{},
		failing:     failing,
	}
}

// failingOriginal returns the first of originals whose import failed and is tried again, or "".
func (p *archiveImportPass) failingOriginal(originals []string) string {
	for _, original := range originals {
		if p.failing[original] {
			return original
		}
	}
	return ""
}

// recorded notes the decision a run wrote for one PDB ID.
func (p *archiveImportPass) recorded(item models.ArchiveImportItem) {
	p.run.Counts[item.Outcome]++
	if item.Outcome == models.ArchiveImportFailed {
		p.failing[item.PDBID] = true
	} else {
		delete(p.failing, item.PDBID)
	}
	if item.DryRun && item.Outcome == models.ArchiveImportAdded {
		p.dryRunAdded[item.PDBID] = true
	}
}

// dryRunOriginal returns the first of originals this dry run recorded as added, or nil. It has
// no entry ID: the dry run created no entry.
func (p *archiveImportPass) dryRunOriginal(originals []string) *archiveHeldEntry {
	for _, original := range originals {
		if p.dryRunAdded[original] {
			return &archiveHeldEntry{pdbID: original}
		}
	}
	return nil
}

// withRetries returns the PDB IDs to decide: the retryable failures first, then the listed IDs
// that are neither settled nor among them, each once and in order.
func withRetries(retryable []string, listed []string, settled map[string]bool) []string {
	pending := make([]string, 0, len(retryable)+len(listed))
	seen := make(map[string]bool, len(retryable)+len(listed))
	for _, pdbID := range retryable {
		if !seen[pdbID] {
			seen[pdbID] = true
			pending = append(pending, pdbID)
		}
	}
	for _, pdbID := range listed {
		if !settled[pdbID] && !seen[pdbID] {
			seen[pdbID] = true
			pending = append(pending, pdbID)
		}
	}
	return pending
}

// roomLeft is how many more entries the run may add: -1 when it has no cap.
func (j *ArchiveImportJob) roomLeft(run models.ArchiveImportRun) int {
	if j.maxEntries == 0 {
		return -1
	}
	return max(0, j.maxEntries-run.Counts[models.ArchiveImportAdded])
}

// importPage decides one page of PDB IDs. First it moves into the page every original, pending
// later in rest, of an entry of the page (withOriginals), so an entry is decided after its
// originals and filed under one the run adds. It returns the IDs it left undecided, in order,
// because the run may add no more entries, and rest without the originals it moved.
func (j *ArchiveImportJob) importPage(
	ctx context.Context,
	page []string,
	rest []string,
	pass *archiveImportPass,
) (undecided []string, remainingRest []string, err error) {
	page, summaries, rest, err := j.withOriginals(ctx, page, rest)
	if err != nil {
		return nil, nil, err
	}
	remaining := page
	for len(remaining) > 0 {
		batch, later := splitRerefinementsOfOthers(remaining, summaries)
		decided, err := j.decideBatch(ctx, batch, summaries, j.roomLeft(*pass.run), pass)
		if err != nil {
			return nil, nil, err
		}
		if decided < len(batch) {
			return slices.Concat(batch[decided:], later), rest, nil
		}
		remaining = later
	}
	return nil, rest, nil
}

// withOriginals reads the summaries of page and moves into it, from rest, each original an entry
// of the page re-refines, then the originals of those, until no original is left in rest. It
// returns the grown page, the summaries of all its IDs and rest without the moved IDs. Each move
// takes an ID out of rest, so it ends; entries that re-refine each other end up in one page.
func (j *ArchiveImportJob) withOriginals(
	ctx context.Context,
	page []string,
	rest []string,
) ([]string, map[string]rcsb.EntrySummary, []string, error) {
	inRest := make(map[string]bool, len(rest))
	for _, pdbID := range rest {
		inRest[pdbID] = true
	}
	// page is a slice of the caller's pending list: grow a copy, never its backing array.
	grown := slices.Clone(page)
	summaries := make(map[string]rcsb.EntrySummary, len(page))
	toRead := page
	for len(toRead) > 0 {
		read, err := j.readSummaries(ctx, toRead)
		if err != nil {
			return nil, nil, nil, err
		}
		var moved []string
		for _, pdbID := range toRead {
			summary, found := read[pdbID]
			if !found {
				continue
			}
			summaries[pdbID] = summary
			for _, original := range rerefinedPDBIDs(summary) {
				if inRest[original] {
					delete(inRest, original)
					moved = append(moved, original)
				}
			}
		}
		grown = append(grown, moved...)
		toRead = moved
	}
	if len(grown) == len(page) {
		return grown, summaries, rest, nil
	}
	return grown, summaries, slices.DeleteFunc(slices.Clone(rest), func(pdbID string) bool { return !inRest[pdbID] }), nil
}

// readSummaries reads the summaries of pdbIDs, at most one page of IDs per request.
func (j *ArchiveImportJob) readSummaries(ctx context.Context, pdbIDs []string) (map[string]rcsb.EntrySummary, error) {
	summaries := make(map[string]rcsb.EntrySummary, len(pdbIDs))
	for chunk := range slices.Chunk(pdbIDs, j.pageSize) {
		read, err := j.releases.GetEntrySummaries(ctx, chunk)
		if err != nil {
			return nil, fmt.Errorf("read summaries of %s..%s: %w", chunk[0], chunk[len(chunk)-1], err)
		}
		maps.Copy(summaries, read)
	}
	return summaries, nil
}

// splitRerefinementsOfOthers splits pdbIDs, keeping their order, into those to decide now and
// those that re-refine another of them, decided after it. When every ID re-refines another (a
// cycle), all are decided now.
func splitRerefinementsOfOthers(
	pdbIDs []string,
	summaries map[string]rcsb.EntrySummary,
) (now []string, later []string) {
	among := make(map[string]bool, len(pdbIDs))
	for _, pdbID := range pdbIDs {
		among[pdbID] = true
	}
	for _, pdbID := range pdbIDs {
		summary, found := summaries[pdbID]
		if found && rerefinesAny(summary, among) {
			later = append(later, pdbID)
			continue
		}
		now = append(now, pdbID)
	}
	if len(now) == 0 {
		return pdbIDs, nil
	}
	return now, later
}

// rerefinesAny says whether the entry re-refines one of pdbIDs.
func rerefinesAny(summary rcsb.EntrySummary, pdbIDs map[string]bool) bool {
	return slices.ContainsFunc(rerefinedPDBIDs(summary), func(original string) bool { return pdbIDs[original] })
}

// decideBatch decides PDB IDs, in order, and returns how many it decided: fewer than all when
// the run may add only room more entries (room -1 means no cap).
func (j *ArchiveImportJob) decideBatch(
	ctx context.Context,
	batch []string,
	summaries map[string]rcsb.EntrySummary,
	room int,
	pass *archiveImportPass,
) (int, error) {
	plans := make([]archiveImportPlan, 0, len(batch))
	toAdd := 0
	for _, pdbID := range batch {
		var summary *rcsb.EntrySummary
		if found, ok := summaries[pdbID]; ok {
			summary = &found
		}
		plan, err := j.plan(ctx, pdbID, summary, pass)
		if err != nil {
			return 0, fmt.Errorf("decide %s: %w", pdbID, err)
		}
		if plan.creates() {
			if room >= 0 && toAdd == room {
				break
			}
			if plan.action == archiveImportActionAdd {
				toAdd++
			}
		}
		plans = append(plans, plan)
	}
	if len(plans) == 0 {
		return 0, nil
	}

	j.buildAll(ctx, plans)
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("read entries from RCSB: %w", err)
	}
	writesStarted := j.now()
	for _, plan := range plans {
		item, err := j.write(ctx, plan, pass.run.ID)
		if err != nil {
			return 0, fmt.Errorf("write %s: %w", plan.pdbID, err)
		}
		pass.recorded(item)
	}
	if err := j.sleep(ctx, j.now().Sub(writesStarted)); err != nil {
		return 0, fmt.Errorf("pause after %s: %w", plans[len(plans)-1].pdbID, err)
	}
	return len(plans), nil
}

// buildAll reads from RCSB, DownloadConcurrency at a time, what the plans that create something
// need. A plan whose read fails keeps the error and is recorded as failed.
func (j *ArchiveImportJob) buildAll(ctx context.Context, plans []archiveImportPlan) {
	slots := make(chan struct{}, j.cfg.DownloadConcurrency)
	var wait sync.WaitGroup
	for index := range plans {
		if !plans[index].creates() {
			continue
		}
		wait.Add(1)
		go func() {
			defer wait.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			plan := &plans[index]
			plan.built, plan.buildErr = j.build(ctx, *plan)
		}()
	}
	wait.Wait()
}

func (j *ArchiveImportJob) logReport(run models.ArchiveImportRun, started time.Time) {
	attributes := []any{
		"mode", run.Mode,
		"dry_run", run.DryRun,
		"run_id", run.ID,
		"status", run.Status,
		"released_from", run.ReleasedFrom.Format(time.DateOnly),
		"released_to", run.ReleasedTo.Format(time.DateOnly),
		"listed", run.Listed,
		"previously_decided", run.PreviouslyDecided,
	}
	for _, outcome := range models.ArchiveImportOutcomes {
		attributes = append(attributes, string(outcome), run.Counts[outcome])
	}
	attributes = append(attributes, "duration", j.now().Sub(started).String())
	if run.Error != nil {
		attributes = append(attributes, "err", *run.Error)
		j.logger.Error("archive import finished", attributes...)
		return
	}
	j.logger.Info("archive import finished", attributes...)
}
