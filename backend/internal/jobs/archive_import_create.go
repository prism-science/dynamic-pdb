package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/services/cdn"
	"dynamic-pdb/lib/archive"
	"dynamic-pdb/lib/rcsb"
)

const (
	// archiveImportModelTitle is the title the bulk upload gave every Deposited model.
	archiveImportModelTitle = "Deposited model"
	// archiveImportThumbnailSuffix names RCSB's image of an entry's first assembly, the image the
	// bulk upload copied as each entry's thumbnail.
	archiveImportThumbnailSuffix = "_assembly-1.jpeg"
	// archiveImportStructureFactorsSuffix names an entry's structure factors file at RCSB.
	archiveImportStructureFactorsSuffix = "-sf.cif"
)

// archiveImportAction is what the job does for one PDB ID once it has judged it.
type archiveImportAction string

const (
	// archiveImportActionRecord only records a decision: skipped by rule, or already held.
	archiveImportActionRecord archiveImportAction = "record"
	// archiveImportActionAdd creates the entry and its Deposited model.
	archiveImportActionAdd archiveImportAction = "add"
	// archiveImportActionFile files a re-refinement as an in-review model of the held original.
	archiveImportActionFile archiveImportAction = "file"
)

// archiveImportPlan is the decision for one PDB ID and, for a plan that creates something, what
// the job read from RCSB for it.
type archiveImportPlan struct {
	pdbID   string
	summary *rcsb.EntrySummary
	action  archiveImportAction
	// item is the ledger row of a record plan: its outcome and reason.
	item models.ArchiveImportItem
	// original is the held entry a file plan files the re-refinement under.
	original *archiveHeldEntry
	built    *archiveImportBuild
	buildErr error
}

// creates says whether the plan writes an entry or model, and so needs a build from RCSB.
func (plan archiveImportPlan) creates() bool {
	return plan.action == archiveImportActionAdd || plan.action == archiveImportActionFile
}

// archiveHeldEntry is an entry that holds a PDB ID, as its own or on an active model.
type archiveHeldEntry struct {
	entryID string
	pdbID   string
}

// plan judges one PDB ID. A re-refinement of an entry we hold is filed under it, whatever the
// rule says, and one of an entry whose import failed waits for it (failed too); any other entry
// is added when it meets the rule and nothing already holds it. A dry run counts what it recorded
// as added as held, as a real run would.
func (j *ArchiveImportJob) plan(
	ctx context.Context,
	pdbID string,
	summary *rcsb.EntrySummary,
	pass *archiveImportPass,
) (archiveImportPlan, error) {
	plan := archiveImportPlan{pdbID: pdbID, summary: summary, action: archiveImportActionRecord}
	plan.item = models.ArchiveImportItem{PDBID: pdbID, Rule: new(pass.rule)}
	if summary != nil {
		plan.item.ReleasedOn = summary.ReleasedOn
	}
	if summary != nil && summary.StatusCode == rcsbStatusReleased {
		if originals := rerefinedPDBIDs(*summary); len(originals) > 0 {
			return j.planRerefinement(ctx, plan, originals, pass)
		}
	}
	return j.planByRule(ctx, plan)
}

// planRerefinement judges a PDB ID that re-refines originals. Unless something already holds it,
// it is filed under the first original we hold; when we hold none, it waits for an original whose
// import failed, or else is judged by the rule.
func (j *ArchiveImportJob) planRerefinement(
	ctx context.Context,
	plan archiveImportPlan,
	originals []string,
	pass *archiveImportPass,
) (archiveImportPlan, error) {
	if held, err := j.markHeld(ctx, &plan); err != nil || held {
		return plan, err
	}
	original, err := j.firstHeldOriginal(ctx, originals)
	if err != nil {
		return archiveImportPlan{}, fmt.Errorf("find held original of %s: %w", plan.pdbID, err)
	}
	if original == nil && j.dryRun {
		original = pass.dryRunOriginal(originals)
	}
	if original != nil {
		plan.action, plan.original = archiveImportActionFile, original
		return plan, nil
	}
	if failing := pass.failingOriginal(originals); failing != "" {
		// Judged by the rule now, it would be settled before its original is imported.
		plan.item.Outcome = models.ArchiveImportFailed
		plan.item.Error = new("re-refines " + failing + ", whose import failed; tried again with it")
		return plan, nil
	}
	return j.planByRule(ctx, plan)
}

// planByRule skips a PDB ID the rule does not take, records one something already holds, and adds
// the rest.
func (j *ArchiveImportJob) planByRule(ctx context.Context, plan archiveImportPlan) (archiveImportPlan, error) {
	if reason := j.cfg.Rule.judge(plan.summary); reason != nil {
		plan.item.Outcome, plan.item.Reason = models.ArchiveImportSkippedRule, reason
		return plan, nil
	}
	if held, err := j.markHeld(ctx, &plan); err != nil || held {
		return plan, err
	}
	plan.action = archiveImportActionAdd
	return plan, nil
}

// markHeld records plan as already held when an entry or model names its PDB ID, and says whether
// one does.
func (j *ArchiveImportJob) markHeld(ctx context.Context, plan *archiveImportPlan) (bool, error) {
	held, err := j.heldState(ctx, plan.pdbID)
	if err != nil {
		return false, fmt.Errorf("check holders of %s: %w", plan.pdbID, err)
	}
	if held == nil {
		return false, nil
	}
	plan.item.Outcome, plan.item.Reason = models.ArchiveImportAlreadyHeld, held
	return true, nil
}

// heldState says whether an entry or model already names pdbID: active, in review, or nil for
// neither. Active is checked first.
func (j *ArchiveImportJob) heldState(ctx context.Context, pdbID string) (*models.ArchiveImportReason, error) {
	held, err := j.activeHolder(ctx, pdbID)
	if err != nil {
		return nil, fmt.Errorf("find active holder: %w", err)
	}
	if held != nil {
		return new(models.ArchiveImportReasonActive), nil
	}
	entries, err := j.database.Entries.List(ctx, db.EntryRevisionFilters{
		State:  new(models.RevisionStateInReview),
		PDBIDs: []string{pdbID},
		Limit:  new(1),
	})
	if err != nil {
		return nil, fmt.Errorf("list entry revisions in review with PDB ID %s: %w", pdbID, err)
	}
	if len(entries) > 0 {
		return new(models.ArchiveImportReasonInReview), nil
	}
	revisions, err := j.database.Models.List(ctx, db.ModelRevisionFilters{
		State:              new(models.RevisionStateInReview),
		PDBIDs:             []string{pdbID},
		Limit:              new(1),
		ExcludeResidueData: true,
	})
	if err != nil {
		return nil, fmt.Errorf("list model revisions in review with PDB ID %s: %w", pdbID, err)
	}
	if len(revisions) > 0 {
		return new(models.ArchiveImportReasonInReview), nil
	}
	return nil, nil
}

// activeHolder returns the active entry that holds pdbID as its own PDB ID or on an active model,
// or nil when none does.
func (j *ArchiveImportJob) activeHolder(ctx context.Context, pdbID string) (*archiveHeldEntry, error) {
	entries, err := j.database.Entries.List(ctx, db.EntryRevisionFilters{
		State:      new(models.RevisionStateActive),
		EntryState: new(models.EntryStateActive),
		PDBIDs:     []string{pdbID},
		Limit:      new(1),
	})
	if err != nil {
		return nil, fmt.Errorf("list active entries with PDB ID %s: %w", pdbID, err)
	}
	if len(entries) > 0 {
		return &archiveHeldEntry{entryID: entries[0].EntryID, pdbID: pdbID}, nil
	}
	revisions, err := j.database.Models.List(ctx, db.ModelRevisionFilters{
		State:              new(models.RevisionStateActive),
		ModelState:         new(models.ModelStateActive),
		EntryState:         new(models.EntryStateActive),
		PDBIDs:             []string{pdbID},
		Limit:              new(1),
		ExcludeResidueData: true,
	})
	if err != nil {
		return nil, fmt.Errorf("list active models with PDB ID %s: %w", pdbID, err)
	}
	if len(revisions) > 0 {
		return &archiveHeldEntry{entryID: revisions[0].EntryID, pdbID: pdbID}, nil
	}
	return nil, nil
}

// firstHeldOriginal returns the first of originals that an active entry holds, or nil.
func (j *ArchiveImportJob) firstHeldOriginal(ctx context.Context, originals []string) (*archiveHeldEntry, error) {
	for _, original := range originals {
		held, err := j.activeHolder(ctx, original)
		if err != nil {
			return nil, fmt.Errorf("find active holder of %s: %w", original, err)
		}
		if held != nil {
			return held, nil
		}
	}
	return nil, nil
}

// archiveImportBuild is what the job read from RCSB for one entry, ready to write.
type archiveImportBuild struct {
	source archiveRevisionSource
	// entry is set for an add plan only.
	entry *archiveImportEntryBuild
	model archiveImportModelBuild
}

// archiveImportEntryBuild is a new entry: its revision, FASTA file and polymer entities.
type archiveImportEntryBuild struct {
	entryID  string
	revision models.EntryRevision
	fasta    models.Artifact
	records  []models.FASTARecord
	// sequenceRecords maps the placeholder sequence IDs the polymer entities name to the FASTA
	// record each stands for, until the stored sequences get their own IDs.
	sequenceRecords map[uuid.UUID]int
	entities        []models.PolymerEntity
	// thumbnail is RCSB's image of the entry, nil when RCSB has none.
	thumbnail *rcsb.Artifact
}

// archiveImportModelBuild is a new Deposited model: its revision, files and metrics.
type archiveImportModelBuild struct {
	revision models.ModelRevision
	// files are the coordinate file, then the structure factors when RCSB has them.
	files   []models.Artifact
	metrics []models.Metric
}

func (build archiveImportModelBuild) hasStructureFactors() bool {
	return slices.ContainsFunc(build.files, func(file models.Artifact) bool {
		return file.Type == models.ArtifactTypeStructureFactors
	})
}

// build reads what a plan creates from RCSB, with the archive sync's builders, and checks the
// values with the rules the sync applies.
func (j *ArchiveImportJob) build(ctx context.Context, plan archiveImportPlan) (*archiveImportBuild, error) {
	pdbID := plan.pdbID
	details, err := j.rcsbClient.GetEntryDetails(ctx, pdbID)
	if err != nil {
		return nil, fmt.Errorf("get RCSB entry %s: %w", pdbID, err)
	}
	version, err := archiveVersionOf(archive.MapEntry(details))
	if err != nil {
		return nil, fmt.Errorf("read version of RCSB entry %s: %w", pdbID, err)
	}
	source := archiveRevisionSource{pdbID: pdbID, version: version, summary: archiveImportSummary(pdbID, version)}
	built := &archiveImportBuild{source: source}
	switch plan.action {
	case archiveImportActionAdd:
		built.entry, err = j.buildEntry(ctx, details, source)
		if err != nil {
			return nil, fmt.Errorf("build entry %s: %w", pdbID, err)
		}
		built.model, err = j.buildModel(ctx, details, source, false)
		if err == nil && j.cfg.Rule.RequireStructureFactors && !built.model.hasStructureFactors() {
			// The rule took the entry for its released experimental data. Added without the
			// file, the model would stay without it: the sync does not add files.
			err = fmt.Errorf("RCSB serves no structure factors file of %s, which the rule requires", pdbID)
		}
	case archiveImportActionFile:
		built.model, err = j.buildModel(ctx, details, source, true)
	case archiveImportActionRecord:
		return nil, fmt.Errorf("a %s plan builds nothing", plan.action)
	default:
		return nil, fmt.Errorf("unknown archive import action: %s", plan.action)
	}
	if err != nil {
		return nil, fmt.Errorf("build model of %s: %w", pdbID, err)
	}
	return built, nil
}

// archiveImportSummary is the change_summary of the revisions the import creates.
func archiveImportSummary(pdbID string, version models.ArchiveVersion) string {
	summary := "Imported from RCSB " + pdbID + ", version " + version.Version
	if version.RevisionDate != nil {
		summary += " (" + version.RevisionDate.Format(time.DateOnly) + ")"
	}
	return summary
}

// buildEntry builds a new entry as the entry sync builds an entry update: the RCSB entry's values,
// its polymer entities, and the mutations and compounds of the head of its mmCIF.
func (j *ArchiveImportJob) buildEntry(
	ctx context.Context,
	details rcsb.EntryDetails,
	source archiveRevisionSource,
) (*archiveImportEntryBuild, error) {
	pdbID := source.pdbID
	entryID, err := models.NewEntryID()
	if err != nil {
		return nil, fmt.Errorf("generate entry id: %w", err)
	}
	fasta, err := j.rcsbClient.GetFASTA(ctx, pdbID)
	if err != nil {
		return nil, fmt.Errorf("get RCSB FASTA of %s: %w", pdbID, err)
	}
	records := parseFASTARecords(fasta.Contents)
	placeholders := make([]models.ProteinSequence, 0, len(records))
	sequenceRecords := make(map[uuid.UUID]int, len(records))
	for index, record := range records {
		placeholder := models.ProteinSequence{ID: uuid.New(), RecordIndex: index, Header: record.Header, Sequence: record.Sequence}
		placeholders = append(placeholders, placeholder)
		sequenceRecords[placeholder.ID] = index
	}

	revision, entities, err := j.entrySync.buildEntryUpdate(ctx, pdbID, details, placeholders)
	if err != nil {
		return nil, fmt.Errorf("build entry %s: %w", pdbID, err)
	}
	file, err := readArchiveFile(ctx, j.rcsbClient, j.logger, pdbID)
	if err != nil {
		return nil, fmt.Errorf("read archive mmCIF of %s: %w", pdbID, err)
	}
	entities = applyArchiveMutations(entities, nil, file.mutations)
	compositionSynced := applyArchiveComposition(models.EntryRevision{}, &revision, file)
	revision.Metadata.ExternalRefs = map[models.EntrySource]string{models.EntrySourcePDB: pdbID}
	revision.FieldSources = syncEntryFieldSources(nil, source, j.now(), compositionSynced)
	if err := j.validationMode.Check(ctx, j.logger, "archive import entry "+pdbID, entryUpdateErrors(revision, entities)); err != nil {
		return nil, fmt.Errorf("validate entry %s: %w", pdbID, err)
	}

	thumbnail, err := j.rcsbClient.GetImage(ctx, pdbID, strings.ToLower(pdbID)+archiveImportThumbnailSuffix)
	switch {
	case errors.Is(err, rcsb.ErrNotFound):
		j.logger.Warn("archive import found no RCSB image for the thumbnail", "pdb_id", pdbID)
		thumbnail = rcsb.Artifact{}
	case err != nil:
		return nil, fmt.Errorf("get RCSB image of %s: %w", pdbID, err)
	}
	var thumbnailImage *rcsb.Artifact
	if len(thumbnail.Contents) > 0 {
		thumbnailImage = &thumbnail
	}

	digest := sha256.Sum256(fasta.Contents)
	return &archiveImportEntryBuild{
		entryID:  entryID,
		revision: revision,
		fasta: models.Artifact{
			ID:        uuid.New(),
			Name:      fasta.Filename,
			Level:     models.ArtifactLevelL0,
			Type:      models.ArtifactTypeFASTA,
			URI:       new(fasta.URI),
			SHA256:    new(hex.EncodeToString(digest[:])),
			Format:    new(fasta.Format),
			SizeBytes: new(int64(len(fasta.Contents))),
			Metadata:  models.FASTAMetadata{Records: records},
			CreatedBy: dataSyncUserID,
		},
		records:         records,
		sequenceRecords: sequenceRecords,
		entities:        entities,
		thumbnail:       thumbnailImage,
	}, nil
}

// buildModel builds the entry's Deposited model as the model sync builds a model update. A
// re-refinement filed under another entry also names the archive as its origin and carries the
// archive's related entries, as the "add a model from a PDB ID" form files one.
func (j *ArchiveImportJob) buildModel(
	ctx context.Context,
	details rcsb.EntryDetails,
	source archiveRevisionSource,
	archiveOrigin bool,
) (archiveImportModelBuild, error) {
	pdbID := source.pdbID
	revision := models.ModelRevision{Title: new(archiveImportModelTitle)}
	applyRCSBModelDetails(&revision, details)
	residueData, err := j.modelSync.archiveResidueData(ctx, pdbID, details.Identifiers.PolymerEntityIDs, nil)
	if err != nil {
		return archiveImportModelBuild{}, fmt.Errorf("build RCSB residue data for %s: %w", pdbID, err)
	}
	revision.Metadata.ResidueData = residueData
	revision.Metadata.ExternalRefs = map[models.ModelSource]string{models.ModelSourcePDB: pdbID}
	revision.Metadata.ModelType = new(models.StructureModelTypeDeposited)
	revision.Metadata.Purpose = new(models.ModelPurposeReference)
	if archiveOrigin {
		revision.Metadata.Origin = new(models.ModelOriginArchive)
		applyRCSBRelatedEntries(revision, &revision, details)
	}
	metricKeys := syncedArchiveMetricKeys(nil)
	metrics := metricsWithKeys(modelMetricsFromRCSB(details), metricKeys)
	revision.FieldSources = archiveModelFieldSources(nil, source, j.now(), metricKeys, archiveOrigin)
	if err := j.validationMode.Check(ctx, j.logger, "archive import model "+pdbID, modelUpdateErrors(revision, metrics, nil)); err != nil {
		return archiveImportModelBuild{}, fmt.Errorf("validate Deposited model of %s: %w", pdbID, err)
	}

	coordinates, err := j.rcsbClient.GetFile(ctx, pdbID, rcsb.CoordinateFile(pdbID))
	if err != nil {
		return archiveImportModelBuild{}, fmt.Errorf("get RCSB coordinate file of %s: %w", pdbID, err)
	}
	files := []models.Artifact{archiveImportFile(pdbID, coordinates, ".cif", models.ArtifactLevelL2, models.ArtifactTypeModel)}
	structureFactors, found, err := j.structureFactorsFile(ctx, pdbID)
	if err != nil {
		return archiveImportModelBuild{}, err
	}
	if found {
		files = append(files, archiveImportFile(
			pdbID, structureFactors, archiveImportStructureFactorsSuffix, models.ArtifactLevelL1, models.ArtifactTypeStructureFactors,
		))
	}
	return archiveImportModelBuild{revision: revision, files: files, metrics: metrics}, nil
}

// structureFactorsFile links the entry's structure factors file only when RCSB serves it, as the
// "add a model from a PDB ID" form does: it reads the file's first byte and takes a 404 as none.
func (j *ArchiveImportJob) structureFactorsFile(ctx context.Context, pdbID string) (rcsb.Artifact, bool, error) {
	filename := pdbID + archiveImportStructureFactorsSuffix
	_, err := j.rcsbClient.DownloadFileHead(ctx, pdbID, filename, 1)
	switch {
	case errors.Is(err, rcsb.ErrNotFound):
		return rcsb.Artifact{}, false, nil
	case err != nil:
		return rcsb.Artifact{}, false, fmt.Errorf("check RCSB structure factors of %s: %w", pdbID, err)
	}
	file, err := j.rcsbClient.GetFile(ctx, pdbID, filename)
	if err != nil {
		return rcsb.Artifact{}, false, fmt.Errorf("get RCSB structure factors of %s: %w", pdbID, err)
	}
	return file, true, nil
}

// archiveImportFile is a model file linked by its RCSB URL, named as the bulk upload named it.
// The checksum job copies it into our bucket and records its checksum.
func archiveImportFile(
	pdbID string,
	file rcsb.Artifact,
	suffix string,
	level models.ArtifactLevel,
	artifactType models.ArtifactType,
) models.Artifact {
	return models.Artifact{
		ID:        uuid.New(),
		Name:      strings.ToLower(pdbID) + suffix,
		Level:     level,
		Type:      artifactType,
		URI:       new(file.URI),
		Format:    new(file.Format),
		Metadata:  map[string]any{},
		CreatedBy: dataSyncUserID,
	}
}

// parseFASTARecords reads RCSB's FASTA file: one record per ">" header, its sequence lines joined.
func parseFASTARecords(contents []byte) []models.FASTARecord {
	var records []models.FASTARecord
	var sequence strings.Builder
	header, open := "", false
	flush := func() {
		if open {
			records = append(records, models.FASTARecord{Header: header, Sequence: normalizeProteinSequence(sequence.String())})
		}
		sequence.Reset()
	}
	for _, line := range strings.Split(string(contents), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
			continue
		case strings.HasPrefix(line, ">"):
			flush()
			header, open = strings.TrimSpace(strings.TrimPrefix(line, ">")), true
		default:
			sequence.WriteString(line)
		}
	}
	flush()
	return records
}

// errArchiveImportHeld is returned from inside a write when the PDB ID turned out to be held:
// someone added it since the job judged it.
type errArchiveImportHeld struct {
	reason models.ArchiveImportReason
}

func (err *errArchiveImportHeld) Error() string {
	return "the PDB ID is already held (" + string(err.reason) + ")"
}

// errArchiveImportStore is returned from inside a write when the thumbnail upload failed. The
// bucket is shared by every entry, so the run stops: this is not one entry's failure.
type errArchiveImportStore struct {
	err error
}

func (err *errArchiveImportStore) Error() string {
	return "store thumbnail: " + err.err.Error()
}

func (err *errArchiveImportStore) Unwrap() error {
	return err.err
}

// write stores one plan's decision and, in a real run, what it creates, in one transaction: an
// entry is never left without its ledger row. It returns the ledger row it stored.
func (j *ArchiveImportJob) write(ctx context.Context, plan archiveImportPlan, runID uuid.UUID) (models.ArchiveImportItem, error) {
	item := plan.item
	item.RunID, item.DryRun = runID, j.dryRun
	switch plan.action {
	case archiveImportActionRecord:
		return item, j.record(ctx, item)
	case archiveImportActionAdd:
		item.Outcome = models.ArchiveImportAdded
	case archiveImportActionFile:
		item.Outcome = models.ArchiveImportHeldRerefinement
		item.OriginalPDBID = new(plan.original.pdbID)
		if plan.original.entryID != "" {
			// A dry run's original has no entry when the same dry run would add it.
			item.EntryID = new(plan.original.entryID)
		}
	default:
		return models.ArchiveImportItem{}, fmt.Errorf("unknown archive import action: %s", plan.action)
	}
	if plan.buildErr != nil {
		j.logger.Warn("archive import could not read the entry", "pdb_id", plan.pdbID, "err", plan.buildErr)
		return j.recordFailure(ctx, item, plan.buildErr)
	}
	if j.dryRun {
		return item, j.record(ctx, item)
	}

	var thumbnail *archiveImportThumbnail
	if plan.action == archiveImportActionAdd && plan.built.entry.thumbnail != nil {
		placed, err := j.placeThumbnail(plan.built.entry.entryID, *plan.built.entry.thumbnail)
		if err != nil {
			return models.ArchiveImportItem{}, fmt.Errorf("place thumbnail of %s: %w", plan.pdbID, err)
		}
		thumbnail = placed
	}
	err := j.database.Do(ctx, func(ctx context.Context) error {
		switch plan.action {
		case archiveImportActionAdd:
			var thumbnailURL *string
			if thumbnail != nil {
				thumbnailURL = &thumbnail.url
			}
			entryID, modelID, err := j.createEntry(ctx, plan.pdbID, *plan.built, thumbnailURL)
			if err != nil {
				return fmt.Errorf("create entry: %w", err)
			}
			item.EntryID, item.ModelID = &entryID, &modelID
		case archiveImportActionFile:
			modelID, err := j.fileRerefinement(ctx, plan.pdbID, *plan.original, plan.built.model)
			if err != nil {
				return fmt.Errorf("file re-refinement: %w", err)
			}
			item.ModelID = &modelID
		case archiveImportActionRecord:
			return fmt.Errorf("a %s plan writes no entry", plan.action)
		default:
			return fmt.Errorf("unknown archive import action: %s", plan.action)
		}
		if err := j.record(ctx, item); err != nil {
			return err
		}
		// The upload comes last, so a failed upload leaves nothing of the entry stored. Only a
		// commit that fails after it leaves an object that no entry names.
		if thumbnail != nil {
			if err := j.uploadThumbnail(ctx, *thumbnail); err != nil {
				return &errArchiveImportStore{err: err}
			}
		}
		return nil
	})
	var held *errArchiveImportHeld
	var store *errArchiveImportStore
	switch {
	case err == nil:
		j.logger.Info("archive import wrote the entry", "pdb_id", plan.pdbID, "outcome", item.Outcome,
			"entry_id", stringValue(item.EntryID), "model_id", stringValue(item.ModelID))
		return item, nil
	case errors.As(err, &held):
		item = plan.item
		item.RunID, item.DryRun = runID, j.dryRun
		item.Outcome, item.Reason = models.ArchiveImportAlreadyHeld, &held.reason
		return item, j.record(ctx, item)
	case errors.As(err, &store):
		return models.ArchiveImportItem{}, fmt.Errorf("write %s: %w", plan.pdbID, err)
	case ctx.Err() != nil:
		return models.ArchiveImportItem{}, fmt.Errorf("write %s: %w", plan.pdbID, err)
	default:
		j.logger.Warn("archive import could not write the entry", "pdb_id", plan.pdbID, "err", err)
		item.EntryID, item.ModelID = nil, nil
		if plan.action == archiveImportActionFile {
			item.EntryID = new(plan.original.entryID)
		}
		return j.recordFailure(ctx, item, err)
	}
}

func (j *ArchiveImportJob) recordFailure(ctx context.Context, item models.ArchiveImportItem, cause error) (models.ArchiveImportItem, error) {
	item.Outcome, item.Reason, item.Error = models.ArchiveImportFailed, nil, new(cause.Error())
	return item, j.record(ctx, item)
}

func (j *ArchiveImportJob) record(ctx context.Context, item models.ArchiveImportItem) error {
	if err := j.database.ArchiveImports.Record(ctx, item); err != nil {
		return fmt.Errorf("record %s as %s: %w", item.PDBID, item.Outcome, err)
	}
	return nil
}

// archiveImportThumbnail is RCSB's image of an entry and where its copy goes in our bucket.
type archiveImportThumbnail struct {
	image rcsb.Artifact
	key   string
	// url is the copy's public URL, which the entry revision stores.
	url string
}

// placeThumbnail picks where the copy of RCSB's image goes: the entry's folder, as the bulk upload
// did. It uploads nothing.
func (j *ArchiveImportJob) placeThumbnail(entryID string, image rcsb.Artifact) (*archiveImportThumbnail, error) {
	key, err := j.thumbnails.CopyKey(cdn.FileUpload{
		EntryID:          entryID,
		ArtifactID:       uuid.NewString(),
		OriginalFilename: image.Filename,
		Size:             int64(len(image.Contents)),
	})
	if err != nil {
		return nil, fmt.Errorf("thumbnail key: %w", err)
	}
	url, err := j.thumbnails.URL(key)
	if err != nil {
		return nil, fmt.Errorf("thumbnail URL: %w", err)
	}
	return &archiveImportThumbnail{image: image, key: key, url: url}, nil
}

// uploadThumbnail copies RCSB's image to where placeThumbnail put it.
func (j *ArchiveImportJob) uploadThumbnail(ctx context.Context, thumbnail archiveImportThumbnail) error {
	writer, err := j.thumbnails.NewWriter(ctx, thumbnail.key)
	if err != nil {
		return fmt.Errorf("start thumbnail upload: %w", err)
	}
	if _, err := writer.Write(thumbnail.image.Contents); err != nil {
		return errors.Join(fmt.Errorf("write thumbnail: %w", err), writer.Abort())
	}
	if err := writer.Complete(); err != nil {
		return fmt.Errorf("complete thumbnail upload: %w", err)
	}
	return nil
}

// createEntry writes a new active entry with its FASTA file, protein sequences, polymer entities
// and active Deposited model, indexes them for search, and schedules both for the sync 7 to 14
// days out, with the archive version they were built from as the version the sync last applied.
// It runs in the caller's transaction and returns the entry and model IDs.
func (j *ArchiveImportJob) createEntry(
	ctx context.Context,
	pdbID string,
	built archiveImportBuild,
	thumbnailURL *string,
) (string, string, error) {
	if held, err := j.heldState(ctx, pdbID); err != nil {
		return "", "", fmt.Errorf("check holders of %s: %w", pdbID, err)
	} else if held != nil {
		return "", "", &errArchiveImportHeld{reason: *held}
	}
	entry := built.entry
	now := j.now()
	revision := entry.revision
	revision.ID = uuid.New()
	revision.EntryID = entry.entryID
	revision.State = models.RevisionStateInReview
	revision.EntryState = models.EntryStateActive
	revision.ChangeSummary = new(built.source.summary)
	revision.ThumbnailImageURL = thumbnailURL
	revision.CreatedBy = dataSyncUserID
	revision.CreatedAt, revision.UpdatedAt = now, now
	created, err := j.database.Entries.Create(ctx, revision)
	if err != nil {
		return "", "", fmt.Errorf("create entry revision: %w", err)
	}

	fasta := entry.fasta
	fasta.CreatedAt = now
	if _, err := j.database.Artifacts.Create(ctx, fasta); err != nil {
		return "", "", fmt.Errorf("create FASTA file: %w", err)
	}
	if err := j.database.Artifacts.AttachToEntryRevision(ctx, created.ID, fasta.ID); err != nil {
		return "", "", fmt.Errorf("attach FASTA file: %w", err)
	}
	if err := j.database.ProteinSequences.Create(ctx, created.ID, fasta.ID, entry.records); err != nil {
		return "", "", fmt.Errorf("create protein sequences: %w", err)
	}
	if err := j.createPolymerEntities(ctx, created.ID, entry, now); err != nil {
		return "", "", fmt.Errorf("create polymer entities: %w", err)
	}
	activated, err := j.database.Entries.ActivateRevision(ctx, entry.entryID, created.ID)
	if err != nil {
		return "", "", fmt.Errorf("activate entry revision: %w", err)
	}

	model, err := j.createModel(ctx, entry.entryID, built.model, built.source, now)
	if err != nil {
		return "", "", fmt.Errorf("create Deposited model: %w", err)
	}
	activatedModel, err := j.database.Models.ActivateRevision(ctx, model.ID)
	if err != nil {
		return "", "", fmt.Errorf("activate model revision: %w", err)
	}
	if err := j.database.EntrySearch.IndexEntryRevision(ctx, *activated); err != nil {
		return "", "", fmt.Errorf("index entry revision: %w", err)
	}
	if err := j.database.EntrySearch.IndexModelRevision(ctx, *activatedModel); err != nil {
		return "", "", fmt.Errorf("index model revision: %w", err)
	}
	if err := j.scheduleSync(ctx, entry.entryID, nil, built.source.version, now); err != nil {
		return "", "", fmt.Errorf("schedule entry sync: %w", err)
	}
	if err := j.scheduleSync(ctx, entry.entryID, &activatedModel.ModelID, built.source.version, now); err != nil {
		return "", "", fmt.Errorf("schedule model sync: %w", err)
	}
	return entry.entryID, activatedModel.ModelID, nil
}

// createPolymerEntities links each polymer entity to the stored protein sequence of the FASTA
// record its placeholder stood for.
func (j *ArchiveImportJob) createPolymerEntities(
	ctx context.Context,
	revisionID uuid.UUID,
	entry *archiveImportEntryBuild,
	now time.Time,
) error {
	stored, err := j.database.ProteinSequences.List(ctx, db.ProteinSequenceFilters{EntryRevisionID: &revisionID})
	if err != nil {
		return fmt.Errorf("list protein sequences: %w", err)
	}
	byRecord := make(map[int]uuid.UUID, len(stored))
	for _, sequence := range stored {
		byRecord[sequence.RecordIndex] = sequence.ID
	}
	for _, entity := range entry.entities {
		record, ok := entry.sequenceRecords[entity.ProteinSequenceID]
		if !ok {
			return fmt.Errorf("polymer entity %s names no FASTA record", stringValue(entity.Metadata.LabelEntityID))
		}
		sequenceID, ok := byRecord[record]
		if !ok {
			return fmt.Errorf("FASTA record %d has no stored protein sequence", record)
		}
		createdEntity, err := j.database.PolymerEntities.Create(ctx, models.PolymerEntity{
			ID:                uuid.New(),
			ProteinSequenceID: sequenceID,
			Metadata:          entity.Metadata,
			CreatedAt:         now,
		})
		if err != nil {
			return fmt.Errorf("create polymer entity %s: %w", stringValue(entity.Metadata.LabelEntityID), err)
		}
		if err := j.database.PolymerEntities.AttachToEntryRevision(ctx, revisionID, createdEntity.ID); err != nil {
			return fmt.Errorf("attach polymer entity %s: %w", stringValue(entity.Metadata.LabelEntityID), err)
		}
	}
	return nil
}

// createModel writes a new model of entryID in review, with its files and metrics.
func (j *ArchiveImportJob) createModel(
	ctx context.Context,
	entryID string,
	built archiveImportModelBuild,
	source archiveRevisionSource,
	now time.Time,
) (*models.ModelRevision, error) {
	modelID, err := j.database.Models.NextID(ctx, entryID)
	if err != nil {
		return nil, fmt.Errorf("generate model id: %w", err)
	}
	for _, file := range built.files {
		file.CreatedAt = now
		if _, err := j.database.Artifacts.Create(ctx, file); err != nil {
			return nil, fmt.Errorf("create model file %s: %w", file.Name, err)
		}
	}
	revision := built.revision
	revision.ID = uuid.New()
	revision.ModelID = modelID
	revision.PrimaryArtifactID = new(built.files[0].ID)
	revision.State = models.RevisionStateInReview
	revision.ModelState = models.ModelStateActive
	if revision.ChangeSummary == nil {
		revision.ChangeSummary = new(source.summary)
	}
	revision.CreatedBy = dataSyncUserID
	revision.CreatedAt, revision.UpdatedAt = now, now
	created, err := j.database.Models.Create(ctx, entryID, revision)
	if err != nil {
		return nil, fmt.Errorf("create model revision: %w", err)
	}
	for _, file := range built.files {
		if err := j.database.Artifacts.AttachToModelRevision(ctx, created.ID, file.ID); err != nil {
			return nil, fmt.Errorf("attach model file %s: %w", file.Name, err)
		}
	}
	for _, metric := range built.metrics {
		metric.ID = uuid.New()
		metric.CreatedAt = now
		createdMetric, err := j.database.Metrics.Create(ctx, metric)
		if err != nil {
			return nil, fmt.Errorf("create metric %s: %w", metric.Key, err)
		}
		if err := j.database.Metrics.AttachToModelRevision(ctx, created.ID, createdMetric.ID); err != nil {
			return nil, fmt.Errorf("attach metric %s: %w", metric.Key, err)
		}
	}
	return created, nil
}

// scheduleSync adds the sync job of the entry (modelID nil) or of its model, 7 to 14 days out as
// for an entry created through the API, with version as the version it last applied: the sync
// changes the entry only once RCSB has a newer one.
func (j *ArchiveImportJob) scheduleSync(
	ctx context.Context,
	entryID string,
	modelID *string,
	version models.ArchiveVersion,
	now time.Time,
) error {
	job := models.DataSyncJob{EntryID: entryID, ModelID: modelID, ScheduledAt: nextDataSyncScheduledAt(now)}
	if err := j.database.DataSyncJobs.Schedule(ctx, job); err != nil {
		return fmt.Errorf("schedule sync of %s %s: %w", entryID, stringValue(modelID), err)
	}
	if err := j.database.DataSyncJobs.RecordArchiveVersion(ctx, job, version); err != nil {
		return fmt.Errorf("record synced version of %s %s: %w", entryID, stringValue(modelID), err)
	}
	return nil
}
