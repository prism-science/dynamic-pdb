package jobs

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/rcsb"
)

func Test_should_keep_depositor_title_when_archive_title_changes(t *testing.T) {
	// given
	current := models.EntryRevision{
		Title:        new("Depositor title"),
		Metadata:     models.EntryMetadata{SpaceGroup: new("P 1")},
		FieldSources: models.FieldSources{models.EntryFieldTitle: {Source: models.FieldSourceDepositor}},
	}
	desired := models.EntryRevision{
		Title:    new("Archive title"),
		Metadata: models.EntryMetadata{SpaceGroup: new("P 1")},
	}

	// when
	keepDepositorEntryFields(current, &desired)
	entryChanged, _ := compareEntryUpdate(current, desired, nil, nil)

	// then
	assert.Equal(t, "Depositor title", *desired.Title)
	assert.False(t, entryChanged)
}

func Test_should_fill_empty_resolution_from_archive_when_depositor_left_it_blank(t *testing.T) {
	// given
	current := models.EntryRevision{
		Title:        new("Depositor title"),
		FieldSources: models.FieldSources{models.EntryFieldTitle: {Source: models.FieldSourceDepositor}},
	}
	desired := models.EntryRevision{
		Title:    new("Archive title"),
		Metadata: models.EntryMetadata{Resolution: new(1.8)},
	}

	// when
	keepDepositorEntryFields(current, &desired)
	entryChanged, _ := compareEntryUpdate(current, desired, nil, nil)

	// then
	assert.Equal(t, 1.8, *desired.Metadata.Resolution)
	assert.True(t, entryChanged)
}

func Test_should_update_every_synced_entry_field_when_revision_predates_sources(t *testing.T) {
	// given
	current := models.EntryRevision{Title: new("Imported title")}
	desired := models.EntryRevision{Title: new("Archive title")}

	// when
	keepDepositorEntryFields(current, &desired)

	// then
	assert.Equal(t, "Archive title", *desired.Title)
}

func Test_should_record_rcsb_source_for_synced_entry_fields_and_keep_depositor_sources(t *testing.T) {
	// given
	retrievedAt := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	current := models.FieldSources{models.EntryFieldTitle: {Source: models.FieldSourceDepositor}}

	source := archiveRevisionSource{pdbID: "1ABC", version: models.ArchiveVersion{Ordinal: 9, Version: "4.3"}}

	// when
	sources := archiveEntryFieldSources(current, source, retrievedAt)

	// then
	require.Len(t, sources, len(models.EntryArchiveFields))
	assert.Equal(t, models.FieldSource{Source: models.FieldSourceDepositor}, sources[models.EntryFieldTitle])
	assert.Equal(t, models.FieldSource{
		Source:      models.FieldSourceRCSB,
		Accession:   new("1ABC"),
		Release:     new("4.3"),
		RetrievedAt: &retrievedAt,
	}, sources[models.EntryFieldResolution])
}

func Test_should_sync_model_only_when_it_is_deposited(t *testing.T) {
	// given
	deposited := models.StructureModelTypeDeposited
	singleConformer := models.StructureModelTypeSingleConformer

	// when
	syncsDeposited := isArchiveModel(models.ModelRevision{Metadata: models.ModelMetadata{ModelType: &deposited}})
	syncsSingleConformer := isArchiveModel(models.ModelRevision{Metadata: models.ModelMetadata{ModelType: &singleConformer}})
	syncsUntyped := isArchiveModel(models.ModelRevision{})

	// then
	assert.True(t, syncsDeposited)
	assert.False(t, syncsSingleConformer)
	assert.False(t, syncsUntyped)
}

func Test_should_keep_depositor_metric_when_archive_metric_changes(t *testing.T) {
	// given
	current := models.ModelRevision{FieldSources: models.FieldSources{
		models.ArchiveMetricField(models.MetricKeyRFree): {Source: models.FieldSourceDepositor},
	}}
	currentMetrics := []models.Metric{
		{Key: models.MetricKeyRFree, Value: 0.25},
		{Key: models.MetricKeyRWork, Value: 0.18},
	}
	desiredMetrics := []models.Metric{
		{Key: models.MetricKeyRFree, Value: 0.21},
		{Key: models.MetricKeyRWork, Value: 0.18},
	}

	// when
	keys := syncedArchiveMetricKeys(current.FieldSources)
	_, metricsChanged := compareModelUpdate(current, current, currentMetrics, desiredMetrics, keys)

	// then
	assert.NotContains(t, keys, models.MetricKeyRFree)
	assert.Contains(t, keys, models.MetricKeyRWork)
	assert.False(t, metricsChanged)
}

func Test_should_keep_metric_read_from_the_model_file_when_archive_metric_changes(t *testing.T) {
	// given
	current := models.ModelRevision{FieldSources: models.FieldSources{
		models.ArchiveMetricField(models.MetricKeyRFree): {Source: models.FieldSourceFile, SHA256: new("abc")},
	}}
	currentMetrics := []models.Metric{{Key: models.MetricKeyRFree, Value: 0.25}}
	desiredMetrics := []models.Metric{{Key: models.MetricKeyRFree, Value: 0.21}}

	// when
	keys := syncedArchiveMetricKeys(current.FieldSources)
	_, metricsChanged := compareModelUpdate(current, current, currentMetrics, desiredMetrics, keys)

	// then
	assert.NotContains(t, keys, models.MetricKeyRFree)
	assert.False(t, metricsChanged)
}

func Test_should_keep_depositor_atom_count_when_archive_count_changes(t *testing.T) {
	// given
	current := models.ModelRevision{
		Metadata:     models.ModelMetadata{AtomCount: new(1200), Authors: []string{"Doe, J."}},
		FieldSources: models.FieldSources{models.ModelFieldAtomCount: {Source: models.FieldSourceDepositor}},
	}
	desired := models.ModelRevision{Metadata: models.ModelMetadata{AtomCount: new(1383), Authors: []string{"Nelson, R."}}}

	// when
	keepDepositorModelFields(current, &desired)

	// then
	assert.Equal(t, 1200, *desired.Metadata.AtomCount)
	assert.Equal(t, []string{"Nelson, R."}, desired.Metadata.Authors)
}

func Test_should_record_rcsb_source_for_synced_model_fields_and_metrics(t *testing.T) {
	// given
	retrievedAt := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	current := models.FieldSources{
		models.ModelFieldLigands:                         {Source: models.FieldSourceDepositor},
		models.ArchiveMetricField(models.MetricKeyRFree): {Source: models.FieldSourceDepositor},
	}

	// when
	source := archiveRevisionSource{pdbID: "5AMF", version: models.ArchiveVersion{Ordinal: 3, Version: "2.1"}}
	sources := archiveModelFieldSources(current, source, retrievedAt, syncedArchiveMetricKeys(current), false)

	// then
	require.Len(t, sources, len(models.ModelArchiveFields)+len(models.ArchiveMetricKeys))
	assert.True(t, sources.IsUserSupplied(models.ModelFieldLigands))
	assert.True(t, sources.IsUserSupplied(models.ArchiveMetricField(models.MetricKeyRFree)))
	assert.Equal(t, models.FieldSourceRCSB, sources[models.ModelFieldAtomCount].Source)
	assert.Equal(t, models.FieldSourceRCSB, sources[models.ArchiveMetricField(models.MetricKeyClashscore)].Source)
	assert.Equal(t, new("5AMF"), sources[models.ArchiveMetricField(models.MetricKeyClashscore)].Accession)
}

func Test_should_keep_null_field_sources_when_title_comes_from_removal_record(t *testing.T) {
	// given: NULL sources, the mark of an archive import
	var current models.FieldSources

	// when
	sources := removalTitleFieldSources(current, "8PYQ", time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC))

	// then
	assert.Nil(t, sources)
}

func Test_should_record_rcsb_title_source_without_release_when_title_comes_from_removal_record(t *testing.T) {
	// given
	current := models.FieldSources{models.EntryFieldDetails: {Source: models.FieldSourceDepositor}}
	retrievedAt := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)

	// when
	sources := removalTitleFieldSources(current, "8PYQ", retrievedAt)

	// then
	assert.Equal(t, models.FieldSources{
		models.EntryFieldDetails: {Source: models.FieldSourceDepositor},
		models.EntryFieldTitle: {
			Source:      models.FieldSourceRCSB,
			Accession:   new("8PYQ"),
			RetrievedAt: new(retrievedAt),
		},
	}, sources)
	assert.NotContains(t, current, models.EntryFieldTitle)
}

func Test_should_keep_depositor_lists_when_archive_lists_change(t *testing.T) {
	// given
	depositorLigands := []string{"LIG"}
	archiveLigands := []string{"NAG"}
	archiveCofactors := []string{"ZN"}
	current := models.EntryRevision{
		Metadata:     models.EntryMetadata{Ligands: &depositorLigands},
		FieldSources: models.FieldSources{models.EntryFieldLigands: {Source: models.FieldSourceDepositor}},
	}
	desired := models.EntryRevision{
		Metadata: models.EntryMetadata{Ligands: &archiveLigands, Cofactors: &archiveCofactors},
	}

	// when
	keepDepositorEntryFields(current, &desired)

	// then
	assert.Equal(t, &depositorLigands, desired.Metadata.Ligands)
	assert.Equal(t, &archiveCofactors, desired.Metadata.Cofactors)
}

func Test_should_sync_model_when_it_names_the_archive_as_its_origin(t *testing.T) {
	// given
	origin := models.ModelOriginArchive
	ensemble := models.StructureModelTypeEnsemble

	// when
	syncs := isArchiveModel(models.ModelRevision{Metadata: models.ModelMetadata{ModelType: &ensemble, Origin: &origin}})

	// then
	assert.True(t, syncs)
}

func Test_should_record_the_source_of_related_entries_when_an_archive_origin_model_syncs(t *testing.T) {
	// when
	sources := archiveModelFieldSources(nil, archiveRevisionSource{pdbID: "44PS"}, time.Now(), nil, true)
	withoutOrigin := archiveModelFieldSources(nil, archiveRevisionSource{pdbID: "7KR0"}, time.Now(), nil, false)

	// then
	assert.Equal(t, models.FieldSourceRCSB, sources[models.ModelFieldRelatedEntries].Source)
	assert.NotContains(t, withoutOrigin, models.ModelFieldRelatedEntries)
}

func Test_should_keep_related_entries_current_when_an_archive_origin_model_syncs(t *testing.T) {
	// given
	origin := models.ModelOriginArchive
	ensemble := models.StructureModelTypeEnsemble
	stored := []models.RelatedEntry{{DBName: "PDB", DBID: "7KR0", ContentType: "re-refinement"}}
	current := models.ModelRevision{Metadata: models.ModelMetadata{
		Origin: &origin, ModelType: &ensemble, RelatedEntries: stored,
	}}
	details := rcsb.EntryDetails{RelatedEntries: []rcsb.EntryRelatedEntry{
		{DBName: "PDB", DBID: "7KR0", ContentType: "re-refinement"},
	}}

	// when
	desired := models.ModelRevision{}
	applyRCSBModelDetails(&desired, details)
	keepDepositorModelFields(current, &desired)
	applyRCSBRelatedEntries(current, &desired, details)

	// then
	assert.Equal(t, stored, desired.Metadata.RelatedEntries)
}

func Test_should_ignore_related_entries_when_a_deposited_model_syncs(t *testing.T) {
	// given
	deposited := models.StructureModelTypeDeposited
	current := models.ModelRevision{Metadata: models.ModelMetadata{ModelType: &deposited}}
	details := rcsb.EntryDetails{RelatedEntries: []rcsb.EntryRelatedEntry{
		{DBName: "PDB", DBID: "5KXL", ContentType: "unspecified"},
	}}

	// when
	desired := models.ModelRevision{}
	applyRCSBModelDetails(&desired, details)
	keepDepositorModelFields(current, &desired)
	applyRCSBRelatedEntries(current, &desired, details)

	// then
	assert.Nil(t, desired.Metadata.RelatedEntries)
}

func Test_should_keep_typed_related_entries_when_an_archive_origin_model_syncs(t *testing.T) {
	// given
	origin := models.ModelOriginArchive
	typed := []models.RelatedEntry{{DBName: "PDB", DBID: "4PSS", ContentType: "re-refinement"}}
	current := models.ModelRevision{
		Metadata:     models.ModelMetadata{Origin: &origin, RelatedEntries: typed},
		FieldSources: models.FieldSources{models.ModelFieldRelatedEntries: {Source: models.FieldSourceDepositor}},
	}

	// when
	desired := models.ModelRevision{}
	applyRCSBRelatedEntries(current, &desired, rcsb.EntryDetails{})

	// then
	assert.Equal(t, typed, desired.Metadata.RelatedEntries)
}

func Test_should_keep_null_sources_when_sync_only_adds_residue_data(t *testing.T) {
	// given
	source := archiveRevisionSource{pdbID: "1ABC", version: models.ArchiveVersion{Ordinal: 9, Version: "4.3"}}

	// when
	sources := residueDataFillFieldSources(nil, source, time.Now())

	// then
	assert.Nil(t, sources)
}

func Test_should_mark_only_residue_data_when_sync_adds_it_to_revision_with_sources(t *testing.T) {
	// given
	current := models.FieldSources{
		models.ModelFieldAuthors:     {Source: models.FieldSourceDepositor},
		models.ModelFieldResidueData: {Source: models.FieldSourceRCSB, Release: new("4.1")},
	}
	source := archiveRevisionSource{pdbID: "1ABC", version: models.ArchiveVersion{Ordinal: 9, Version: "4.3"}}
	retrievedAt := time.Date(2026, 12, 3, 4, 0, 0, 0, time.UTC)

	// when
	sources := residueDataFillFieldSources(current, source, retrievedAt)

	// then
	assert.Equal(t, models.FieldSources{
		models.ModelFieldAuthors: {Source: models.FieldSourceDepositor},
		models.ModelFieldResidueData: {
			Source: models.FieldSourceRCSB, Accession: new("1ABC"), Release: new("4.3"), RetrievedAt: &retrievedAt,
		},
	}, sources)
	assert.Equal(t, new("4.1"), current[models.ModelFieldResidueData].Release, "the current sources are not changed")
}
