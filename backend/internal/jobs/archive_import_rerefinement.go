package jobs

import (
	"context"
	"fmt"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
)

// fileRerefinement files a re-refinement of an entry we hold as a Deposited model of that entry,
// in review, as a curator's "add a model from a PDB ID" filing would be: it is never activated
// here, gets no search row and no sync job until a reviewer approves it. It runs in the caller's
// transaction and returns the new model's ID.
func (j *ArchiveImportJob) fileRerefinement(
	ctx context.Context,
	pdbID string,
	original archiveHeldEntry,
	built archiveImportModelBuild,
) (string, error) {
	// The lock keeps two filings under one entry from taking the same model ID. The holder check
	// comes after it, so a filing of this PDB ID that committed while the job waited is seen.
	if err := j.database.Entries.Lock(ctx, original.entryID); err != nil {
		return "", fmt.Errorf("lock entry %s: %w", original.entryID, err)
	}
	if held, err := j.heldState(ctx, pdbID); err != nil {
		return "", fmt.Errorf("check holders of %s: %w", pdbID, err)
	} else if held != nil {
		return "", &errArchiveImportHeld{reason: *held}
	}
	// The original may have been deleted while the job read RCSB. Then the filing fails, and the
	// next run judges the re-refinement by the rule.
	stillHeld, err := j.database.Entries.List(ctx, db.EntryRevisionFilters{
		EntryID:            new(original.entryID),
		State:              new(models.RevisionStateActive),
		EntryState:         new(models.EntryStateActive),
		EntryOrModelPDBIDs: []string{original.pdbID},
		Limit:              new(1),
	})
	if err != nil {
		return "", fmt.Errorf("check entry %s still holds %s: %w", original.entryID, original.pdbID, err)
	}
	if len(stillHeld) == 0 {
		return "", fmt.Errorf("entry %s no longer holds %s as an active entry", original.entryID, original.pdbID)
	}
	revision := built.revision
	revision.Title = new(archiveImportModelTitle + " (re-refinement " + pdbID + ")")
	revision.ChangeSummary = new("RCSB " + pdbID + " re-refines " + original.pdbID +
		"; filed by the archive import for review")
	built.revision = revision
	created, err := j.createModel(ctx, original.entryID, built, archiveRevisionSource{pdbID: pdbID}, j.now())
	if err != nil {
		return "", fmt.Errorf("create model of entry %s: %w", original.entryID, err)
	}
	return created.ModelID, nil
}
