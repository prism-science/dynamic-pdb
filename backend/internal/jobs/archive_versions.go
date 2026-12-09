package jobs

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/validation"
	"dynamic-pdb/lib/archive"
	"dynamic-pdb/lib/rcsb"
)

// dataSyncOutcome tells the runner what to store after a job ran.
type dataSyncOutcome struct {
	// archiveVersion is the archive version the job applied or recorded as its baseline; nil when
	// there is nothing new to record.
	archiveVersion *models.ArchiveVersion
	// stopReason, when not empty, stops the job for good.
	stopReason string
	// rejected, when not nil, is an archive version the job did not apply because its values
	// break the schema rules (enforce mode only). It is not recorded, so a later run tries it again.
	rejected *rejectedArchiveVersion
}

// rejectedArchiveVersion is an archive version whose values break the schema rules.
type rejectedArchiveVersion struct {
	pdbID       string
	version     models.ArchiveVersion
	fieldErrors []validation.FieldError
}

// outcomeOfFailedApply turns an error from applying source into the job's outcome. A version
// whose values break the schema rules is rejected: the runner reports it and tries it again at
// the normal cadence. Any other error fails the run, which is retried within the hour.
func outcomeOfFailedApply(err error, source archiveRevisionSource) (dataSyncOutcome, error) {
	var validationError *validation.Error
	if !errors.As(err, &validationError) {
		return dataSyncOutcome{}, err
	}
	return dataSyncOutcome{rejected: &rejectedArchiveVersion{
		pdbID:       source.pdbID,
		version:     source.version,
		fieldErrors: validationError.Fields,
	}}, nil
}

// archiveVersionOf returns the latest version of an RCSB entry.
func archiveVersionOf(mapping archive.EntryMapping) (models.ArchiveVersion, error) {
	if mapping.LatestRevisionOrdinal == nil || mapping.LatestVersion == nil {
		return models.ArchiveVersion{}, errors.New("RCSB entry has no revision history")
	}
	return models.ArchiveVersion{
		Ordinal:      *mapping.LatestRevisionOrdinal,
		Version:      *mapping.LatestVersion,
		RevisionDate: mapping.LatestRevisionDate,
	}, nil
}

// isNewerArchiveVersion reports whether latest comes after the version a job applied. A job with
// no applied version records latest as its baseline instead (decision D2).
func isNewerArchiveVersion(applied *models.ArchiveVersion, latest models.ArchiveVersion) bool {
	return applied != nil && latest.Ordinal > applied.Ordinal
}

// archiveChangeSummary describes a sync revision for its change_summary: the archive version it
// applies and the revision groups RCSB gave the versions since the applied one, for example
// "RCSB version 4.3 (2026-08-12): Data collection; Derived calculations".
func archiveChangeSummary(
	applied models.ArchiveVersion,
	latest models.ArchiveVersion,
	groups []archive.RevisionGroup,
) string {
	var names []string
	for _, group := range groups {
		if group.RevisionOrdinal <= applied.Ordinal || group.RevisionOrdinal > latest.Ordinal {
			continue
		}
		if !slices.Contains(names, group.Group) {
			names = append(names, group.Group)
		}
	}
	summary := "RCSB version " + latest.Version
	if latest.RevisionDate != nil {
		summary += " (" + latest.RevisionDate.UTC().Format(time.DateOnly) + ")"
	}
	if len(names) > 0 {
		summary += ": " + strings.Join(names, "; ")
	}
	return summary
}

// archiveStateOf is the archive state of an entry RCSB removed with statusCode, one per wwPDB
// status code of a removed entry.
func archiveStateOf(statusCode string) (models.EntryArchiveState, error) {
	switch statusCode {
	case rcsb.StatusCodeObsolete:
		return models.EntryArchiveStateObsolete, nil
	case rcsb.StatusCodeWithdrawn:
		return models.EntryArchiveStateWithdrawn, nil
	case rcsb.StatusCodeRemoved:
		return models.EntryArchiveStateRemoved, nil
	case rcsb.StatusCodeTransferred:
		return models.EntryArchiveStateTransferred, nil
	default:
		return "", fmt.Errorf("unknown status code of removed RCSB entry: %s", statusCode)
	}
}

// removalVerb says what RCSB did to an entry in state, for change summaries and stop reasons:
// "RCSB obsoleted 4YYU".
func removalVerb(state models.EntryArchiveState) (string, error) {
	switch state {
	case models.EntryArchiveStateObsolete:
		return "obsoleted", nil
	case models.EntryArchiveStateWithdrawn:
		return "withdrew", nil
	case models.EntryArchiveStateRemoved:
		return "removed", nil
	case models.EntryArchiveStateTransferred:
		return "transferred", nil
	default:
		return "", fmt.Errorf("unknown entry archive state: %s", state)
	}
}

// removedArchiveStatus is the archive status of an entry RCSB removed, in state, as its removal
// record describes it. An obsoleted entry must have a removal date; RCSB's record of another
// removed entry may have none (a transferred theoretical model has no removal record at all).
func removedArchiveStatus(state models.EntryArchiveState, removed rcsb.RemovedEntry) (models.EntryArchiveStatus, error) {
	status := models.EntryArchiveStatus{State: state, SupersededBy: normalizedUniqueStrings(removed.ReplacedBy)}
	removeDate := strings.TrimSpace(removed.RemoveDate)
	if removeDate == "" && state != models.EntryArchiveStateObsolete {
		return status, nil
	}
	removedAt, err := time.Parse(time.RFC3339, removeDate)
	if err != nil {
		return models.EntryArchiveStatus{}, fmt.Errorf("parse RCSB removal date %q: %w", removed.RemoveDate, err)
	}
	status.ObsoletedAt = &removedAt
	return status, nil
}

// removedEntryUpdate is what the sync writes to an entry RCSB removed.
type removedEntryUpdate struct {
	status models.EntryArchiveStatus
	// title is the title of RCSB's removal record when the entry has none; nil keeps the
	// entry's title.
	title   *string
	summary string
}

// planRemovedEntryUpdate returns what the sync writes to an entry RCSB removed, in state, and
// false when the entry already records all of it, so a rerun of the job adds no revision. The
// title of RCSB's removal record only fills a missing title, never replaces one: some entries were
// imported after RCSB had obsoleted them and got no title.
func planRemovedEntryUpdate(
	pdbID string,
	state models.EntryArchiveState,
	current models.EntryRevision,
	removed rcsb.RemovedEntry,
) (removedEntryUpdate, bool, error) {
	status, err := removedArchiveStatus(state, removed)
	if err != nil {
		return removedEntryUpdate{}, false, err
	}
	statusSummary, err := removalChangeSummary(pdbID, status)
	if err != nil {
		return removedEntryUpdate{}, false, err
	}
	update := removedEntryUpdate{status: status}
	if title := strings.TrimSpace(removed.Title); title != "" && !hasTitle(current) {
		update.title = &title
	}
	statusChanged := !sameArchiveStatus(current.Metadata.ArchiveStatus, status)
	switch {
	case statusChanged && update.title != nil:
		update.summary = statusSummary + "; title from RCSB's removal record"
	case statusChanged:
		update.summary = statusSummary
	case update.title != nil:
		update.summary = "Title from RCSB's removal record of " + pdbID
	default:
		return removedEntryUpdate{}, false, nil
	}
	return update, true, nil
}

func hasTitle(revision models.EntryRevision) bool {
	return revision.Title != nil && strings.TrimSpace(*revision.Title) != ""
}

// sameArchiveStatus reports whether the entry already records status. Dates compare as instants:
// a status read back from the database is in UTC, one parsed from RCSB may carry a zone offset.
func sameArchiveStatus(recorded *models.EntryArchiveStatus, status models.EntryArchiveStatus) bool {
	if recorded == nil || recorded.State != status.State || !slices.Equal(recorded.SupersededBy, status.SupersededBy) {
		return false
	}
	if recorded.ObsoletedAt == nil || status.ObsoletedAt == nil {
		return recorded.ObsoletedAt == nil && status.ObsoletedAt == nil
	}
	return recorded.ObsoletedAt.Equal(*status.ObsoletedAt)
}

// removalChangeSummary describes the sync revision that records how RCSB removed an entry, for
// example "RCSB obsoleted 4YYU on 2024-01-17; superseded by 8R76".
func removalChangeSummary(pdbID string, status models.EntryArchiveStatus) (string, error) {
	verb, err := removalVerb(status.State)
	if err != nil {
		return "", err
	}
	summary := "RCSB " + verb + " " + pdbID
	if status.ObsoletedAt != nil {
		summary += " on " + status.ObsoletedAt.UTC().Format(time.DateOnly)
	}
	if len(status.SupersededBy) > 0 {
		summary += "; superseded by " + strings.Join(status.SupersededBy, ", ")
	}
	return summary, nil
}
