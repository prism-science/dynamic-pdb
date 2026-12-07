package jobs

import (
	"maps"
	"slices"
	"time"

	"dynamic-pdb/backend/internal/models"
)

// keepDepositorEntryFields puts the current values of the fields a depositor typed into the
// revision built from the archive, so the sync neither reports them as changed nor overwrites
// them. Every other field keeps the archive's value.
func keepDepositorEntryFields(current models.EntryRevision, desired *models.EntryRevision) {
	sources := current.FieldSources
	if sources.IsUserSupplied(models.EntryFieldTitle) {
		desired.Title = current.Title
	}
	if sources.IsUserSupplied(models.EntryFieldDetails) {
		desired.Metadata.Details = current.Metadata.Details
	}
	if sources.IsUserSupplied(models.EntryFieldResolution) {
		desired.Metadata.Resolution = current.Metadata.Resolution
	}
	if sources.IsUserSupplied(models.EntryFieldMethod) {
		desired.Metadata.Method = current.Metadata.Method
	}
	if sources.IsUserSupplied(models.EntryFieldSpaceGroup) {
		desired.Metadata.SpaceGroup = current.Metadata.SpaceGroup
	}
	if sources.IsUserSupplied(models.EntryFieldCrystallography) {
		desired.Metadata.Crystallography = current.Metadata.Crystallography
	}
	if sources.IsUserSupplied(models.EntryFieldLigands) {
		desired.Metadata.Ligands = current.Metadata.Ligands
	}
	if sources.IsUserSupplied(models.EntryFieldCofactors) {
		desired.Metadata.Cofactors = current.Metadata.Cofactors
	}
}

// keepDepositorModelFields is keepDepositorEntryFields for model revisions. Archive metrics are
// kept by leaving their keys out of syncedArchiveMetricKeys.
func keepDepositorModelFields(current models.ModelRevision, desired *models.ModelRevision) {
	sources := current.FieldSources
	if sources.IsUserSupplied(models.ModelFieldAuthors) {
		desired.Metadata.Authors = current.Metadata.Authors
	}
	if sources.IsUserSupplied(models.ModelFieldDetails) {
		desired.Metadata.Details = current.Metadata.Details
	}
	if sources.IsUserSupplied(models.ModelFieldAffiliation) {
		desired.Metadata.Affiliation = current.Metadata.Affiliation
	}
	if sources.IsUserSupplied(models.ModelFieldAtomCount) {
		desired.Metadata.AtomCount = current.Metadata.AtomCount
	}
	if sources.IsUserSupplied(models.ModelFieldModeledResidues) {
		desired.Metadata.ModeledResidues = current.Metadata.ModeledResidues
	}
	if sources.IsUserSupplied(models.ModelFieldUniqueProteinChains) {
		desired.Metadata.UniqueProteinChains = current.Metadata.UniqueProteinChains
	}
	if sources.IsUserSupplied(models.ModelFieldUnmodeledFraction) {
		desired.Metadata.UnmodeledFraction = current.Metadata.UnmodeledFraction
	}
	if sources.IsUserSupplied(models.ModelFieldLigands) {
		desired.Metadata.Ligands = current.Metadata.Ligands
	}
	if sources.IsUserSupplied(models.ModelFieldResidueData) {
		desired.Metadata.ResidueData = current.Metadata.ResidueData
	}
}

// syncedArchiveMetricKeys returns the archive metrics the sync may write: all of them except
// those a depositor typed.
func syncedArchiveMetricKeys(sources models.FieldSources) []models.MetricKey {
	keys := make([]models.MetricKey, 0, len(models.ArchiveMetricKeys))
	for _, key := range models.ArchiveMetricKeys {
		if !sources.IsUserSupplied(models.ArchiveMetricField(key)) {
			keys = append(keys, key)
		}
	}
	return keys
}

// isArchiveModel reports whether a model revision is an archive deposition. Archive values
// describe that model only, so the sync never copies them onto any other model.
func isArchiveModel(revision models.ModelRevision) bool {
	return revision.Metadata.IsArchiveModel()
}

// archiveEntryFieldSources returns the sources of an entry revision the sync creates: fields a
// depositor typed keep their source, and every other synced field comes from the RCSB entry at
// the version the revision applies.
func archiveEntryFieldSources(
	current models.FieldSources,
	source archiveRevisionSource,
	retrievedAt time.Time,
) models.FieldSources {
	return archiveFieldSources(current, models.EntryArchiveFields, source, retrievedAt)
}

// syncEntryFieldSources returns the sources of an entry revision the sync creates when it applies
// a new archive version. When the sync kept the stored lists instead of taking them from the
// entry's mmCIF (applyArchiveComposition), the lists keep the sources they had.
func syncEntryFieldSources(
	current models.FieldSources,
	source archiveRevisionSource,
	retrievedAt time.Time,
	compositionSynced bool,
) models.FieldSources {
	sources := archiveEntryFieldSources(current, source, retrievedAt)
	if compositionSynced {
		return sources
	}
	for _, pointer := range []models.FieldPointer{models.EntryFieldLigands, models.EntryFieldCofactors} {
		if previous, ok := current[pointer]; ok {
			sources[pointer] = previous
		} else {
			delete(sources, pointer)
		}
	}
	return sources
}

// removalTitleFieldSources returns the sources of a sync revision that takes its title from
// RCSB's removal record. NULL sources stay NULL: they mean every field came from the archive
// import (decision D1), which still holds. The removal record has no archive version, so the
// title's source names no release.
func removalTitleFieldSources(current models.FieldSources, pdbID string, retrievedAt time.Time) models.FieldSources {
	if current == nil {
		return nil
	}
	sources := maps.Clone(current)
	sources[models.EntryFieldTitle] = models.FieldSource{
		Source:      models.FieldSourceRCSB,
		Accession:   new(pdbID),
		RetrievedAt: new(retrievedAt),
	}
	return sources
}

// residueDataFillFieldSources returns the sources of a sync revision that only adds residue data
// (fillMissingResidueData): every other field keeps its source. NULL sources stay NULL: every
// value still came from the archive (decision D1), as for removalTitleFieldSources.
func residueDataFillFieldSources(
	current models.FieldSources,
	source archiveRevisionSource,
	retrievedAt time.Time,
) models.FieldSources {
	if current == nil {
		return nil
	}
	sources := maps.Clone(current)
	sources[models.ModelFieldResidueData] = models.FieldSource{
		Source:      models.FieldSourceRCSB,
		Accession:   new(source.pdbID),
		Release:     new(source.version.Version),
		RetrievedAt: new(retrievedAt),
	}
	return sources
}

// archiveModelFieldSources is archiveEntryFieldSources for model revisions, where the synced
// archive metrics also come from the RCSB entry.
func archiveModelFieldSources(
	current models.FieldSources,
	source archiveRevisionSource,
	retrievedAt time.Time,
	metricKeys []models.MetricKey,
	hasArchiveOrigin bool,
) models.FieldSources {
	fields := slices.Clone(models.ModelArchiveFields)
	for _, key := range metricKeys {
		fields = append(fields, models.ArchiveMetricField(key))
	}
	if hasArchiveOrigin {
		fields = append(fields, models.ModelFieldRelatedEntries)
	}
	sources := archiveFieldSources(current, fields, source, retrievedAt)
	for _, key := range models.ArchiveMetricKeys {
		pointer := models.ArchiveMetricField(key)
		if current.IsUserSupplied(pointer) {
			sources[pointer] = current[pointer]
		}
	}
	return sources
}

func archiveFieldSources(
	current models.FieldSources,
	fields []models.FieldPointer,
	source archiveRevisionSource,
	retrievedAt time.Time,
) models.FieldSources {
	sources := make(models.FieldSources, len(fields))
	for _, pointer := range fields {
		if current.IsUserSupplied(pointer) {
			sources[pointer] = current[pointer]
			continue
		}
		sources[pointer] = models.FieldSource{
			Source:      models.FieldSourceRCSB,
			Accession:   new(source.pdbID),
			Release:     new(source.version.Version),
			RetrievedAt: new(retrievedAt),
		}
	}
	return sources
}
