package models

import (
	"time"

	"github.com/google/uuid"
)

// ArchiveImportMode is which of the archive import job's two runs this is. The archive_import
// migration describes each mode.
type ArchiveImportMode string

const (
	ArchiveImportModeWeekly   ArchiveImportMode = "weekly"
	ArchiveImportModeBackfill ArchiveImportMode = "backfill"
)

// ArchiveImportRunStatus is how an archive import run ended.
type ArchiveImportRunStatus string

const (
	ArchiveImportRunRunning  ArchiveImportRunStatus = "running"
	ArchiveImportRunComplete ArchiveImportRunStatus = "complete"
	ArchiveImportRunPartial  ArchiveImportRunStatus = "partial"
	ArchiveImportRunFailed   ArchiveImportRunStatus = "failed"
)

// ArchiveImportOutcome is what the archive import job decided for one PDB ID.
type ArchiveImportOutcome string

const (
	ArchiveImportAdded            ArchiveImportOutcome = "added"
	ArchiveImportSkippedRule      ArchiveImportOutcome = "skipped_rule"
	ArchiveImportHeldRerefinement ArchiveImportOutcome = "held_rerefinement"
	ArchiveImportAlreadyHeld      ArchiveImportOutcome = "already_held"
	ArchiveImportFailed           ArchiveImportOutcome = "failed"
)

// ArchiveImportOutcomes lists every outcome, in the order the run report gives them.
var ArchiveImportOutcomes = []ArchiveImportOutcome{
	ArchiveImportAdded,
	ArchiveImportSkippedRule,
	ArchiveImportHeldRerefinement,
	ArchiveImportAlreadyHeld,
	ArchiveImportFailed,
}

// ArchiveImportReason says more about a skipped_rule or already_held outcome.
type ArchiveImportReason string

const (
	// ArchiveImportReasonMethod: no experimental method of the entry is one the rule takes.
	ArchiveImportReasonMethod ArchiveImportReason = "method"
	// ArchiveImportReasonNoStructureFactors: the rule takes only entries with released structure
	// factors, and the entry has none.
	ArchiveImportReasonNoStructureFactors ArchiveImportReason = "no_structure_factors"
	// ArchiveImportReasonResolution: the entry has no resolution, or not one better than the rule's.
	ArchiveImportReasonResolution ArchiveImportReason = "resolution"
	// ArchiveImportReasonNotReleased: RCSB lists the PDB ID as released in the window but serves no
	// released entry for it (it was obsoleted or withdrawn since).
	ArchiveImportReasonNotReleased ArchiveImportReason = "not_released"
	// ArchiveImportReasonActive: an active entry or model already names the PDB ID.
	ArchiveImportReasonActive ArchiveImportReason = "active"
	// ArchiveImportReasonInReview: an entry or model revision in review names the PDB ID.
	ArchiveImportReasonInReview ArchiveImportReason = "in_review"
)

// ArchiveImportRun is one row of archive_import_runs. Listed counts the entries RCSB released in
// the window, PreviouslyDecided those an earlier run settled, and Counts has this run's count per
// outcome.
type ArchiveImportRun struct {
	ID                uuid.UUID
	Mode              ArchiveImportMode
	DryRun            bool
	ReleasedFrom      time.Time
	ReleasedTo        time.Time
	Status            ArchiveImportRunStatus
	Listed            int
	PreviouslyDecided int
	Counts            map[ArchiveImportOutcome]int
	Error             *string
	StartedAt         time.Time
	FinishedAt        *time.Time
}

// ArchiveImportItem is one row of archive_import_items: the latest decision for one PDB ID.
// EntryID and ModelID name what the job created (added) or filed (held_rerefinement).
type ArchiveImportItem struct {
	PDBID         string
	RunID         uuid.UUID
	Outcome       ArchiveImportOutcome
	Reason        *ArchiveImportReason
	Rule          *string
	ReleasedOn    *time.Time
	EntryID       *string
	ModelID       *string
	OriginalPDBID *string
	Error         *string
	DryRun        bool
	Attempts      int
}
