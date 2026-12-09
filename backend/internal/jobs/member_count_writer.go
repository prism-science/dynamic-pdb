package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
)

// memberCountSummaryPrefix starts the change summary of every revision the member-count writes
// make, so they can be found in the revision history.
const memberCountSummaryPrefix = "member_count from the coordinate index"

// MemberCountOutcome is what a write did with one listed revision.
type MemberCountOutcome string

const (
	// MemberCountWritten: the model has a new active revision with the member count.
	MemberCountWritten MemberCountOutcome = "written"
	// MemberCountInReview: a revision of the model began waiting for review after the listing.
	MemberCountInReview MemberCountOutcome = "in_review"
	// MemberCountEntryNotActive: the entry was deleted (or is not yet active) after the listing.
	MemberCountEntryNotActive MemberCountOutcome = "entry_not_active"
	// MemberCountModelDeleted: the model was deleted after the listing.
	MemberCountModelDeleted MemberCountOutcome = "model_deleted"
	// MemberCountChangedMeanwhile: the listed revision or its file's set changed after the listing
	// read them; a later run looks at the model again.
	MemberCountChangedMeanwhile MemberCountOutcome = "changed_meanwhile"
)

// MemberCountOutcomes are all the outcomes, in the order a run's log line reports them.
var MemberCountOutcomes = []MemberCountOutcome{
	MemberCountWritten, MemberCountInReview, MemberCountEntryNotActive, MemberCountModelDeleted, MemberCountChangedMeanwhile,
}

// MemberCountReport is what one Write did.
type MemberCountReport struct {
	// Listed counts the revisions the listing found, at most the write's limit.
	Listed   int
	Outcomes map[MemberCountOutcome]int
}

// MemberCountWriter gives each active Ensemble revision without member_count the member count the
// coordinate index read from its primary file (cif.Members, schema v0.3.0 "Counts"; issue #237),
// as a new revision through the ComputedRevisionWriter. Uploads read at most the first 4 MiB of a
// file, and most Ensemble files are larger, so only the coordinate index, which reads every file
// whole, can give it. It never changes a stored member_count: a revision that has one is not
// listed, and the write requires the field to be absent still.
type MemberCountWriter struct {
	database *db.DB
	writer   *ComputedRevisionWriter
	logger   *slog.Logger
}

// NewMemberCountWriter makes a writer that starts at most rate writes a second.
func NewMemberCountWriter(database *db.DB, logger *slog.Logger, rate float64) (*MemberCountWriter, error) {
	if database == nil {
		return nil, errors.New("database is nil")
	}
	if logger == nil {
		logger = slog.Default()
	}
	writer, err := NewComputedRevisionWriter(database, logger, WithMaxWritesPerSecond(rate))
	if err != nil {
		return nil, fmt.Errorf("member count writer: %w", err)
	}
	return &MemberCountWriter{database: database, writer: writer, logger: logger}, nil
}

// Write lists up to limit revisions to give a member count and writes each, one transaction per
// revision, paced by the writer's rate. A write a check refuses under the entry lock is counted,
// not an error; an error means the database failed or ctx ended, and the revisions written before
// it stay.
func (w *MemberCountWriter) Write(ctx context.Context, limit int) (MemberCountReport, error) {
	report := MemberCountReport{Outcomes: map[MemberCountOutcome]int{}}
	targets, err := w.database.MemberCounts.Targets(ctx, limit)
	if err != nil {
		return report, fmt.Errorf("list revisions to give a member count: %w", err)
	}
	report.Listed = len(targets)
	for _, target := range targets {
		outcome, err := w.write(ctx, target)
		if err != nil {
			return report, fmt.Errorf("model %s revision %s: %w", target.ModelID, target.RevisionID, err)
		}
		report.Outcomes[outcome]++
		if outcome != MemberCountWritten {
			w.logger.InfoContext(ctx, "member count left for a later run",
				"entry_id", target.EntryID,
				"model_id", target.ModelID,
				"revision_id", target.RevisionID,
				"artifact_id", target.ArtifactID,
				"outcome", string(outcome))
		}
	}
	return report, nil
}

// write makes one revision. Under the entry lock the ComputedRevisionWriter checks that the listed
// revision is still active, that it still has no member_count and that no revision waits for
// review; the recheck checks that the file's set still holds the listed count.
func (w *MemberCountWriter) write(ctx context.Context, target db.MemberCountTarget) (MemberCountOutcome, error) {
	outcome, err := w.writer.Write(ctx, ComputedChange{
		EntryID:        target.EntryID,
		ModelID:        target.ModelID,
		BaseRevisionID: target.RevisionID,
		ChangeSummary: fmt.Sprintf("%s (reader %s): none → %d",
			memberCountSummaryPrefix, target.ReaderVersion, target.MemberCount),
		Metadata: []ComputedMetadataValue{{
			Field:    ComputedMetadataMemberCount,
			Value:    target.MemberCount,
			Previous: nil,
		}},
		Recheck: func(ctx context.Context, base models.ModelRevision) (bool, error) {
			if base.PrimaryArtifactID == nil || *base.PrimaryArtifactID != target.ArtifactID {
				return false, nil
			}
			count, err := w.database.MemberCounts.FileMemberCount(ctx, target.ArtifactID)
			if err != nil {
				return false, fmt.Errorf("read the file's member count again: %w", err)
			}
			return count != nil && *count == target.MemberCount, nil
		},
	})
	if err != nil {
		return "", fmt.Errorf("save member_count revision: %w", err)
	}
	switch outcome.Status {
	case ComputedWritten:
		return MemberCountWritten, nil
	case ComputedRevisionInReview:
		return MemberCountInReview, nil
	case ComputedEntryNotActive:
		return MemberCountEntryNotActive, nil
	case ComputedModelDeleted:
		return MemberCountModelDeleted, nil
	case ComputedBaseChanged, ComputedPreconditionFailed:
		return MemberCountChangedMeanwhile, nil
	default:
		return "", fmt.Errorf("unknown computed revision status: %s", outcome.Status)
	}
}
