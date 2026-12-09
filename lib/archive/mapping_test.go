package archive

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/lib/rcsb"
)

func readFixture[T any](t *testing.T, name string) T {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	var value T
	require.NoError(t, json.Unmarshal(contents, &value))
	return value
}

func Test_should_map_release_and_revision_fields_when_entry_is_released(t *testing.T) {
	// given
	details := readFixture[rcsb.EntryDetails](t, "entry_4HHB.json")

	// when
	mapping := MapEntry(details)

	// then
	require.NotNil(t, mapping.InitialReleaseDate)
	assert.Equal(t, time.Date(1984, 7, 17, 0, 0, 0, 0, time.UTC), mapping.InitialReleaseDate.UTC())
	require.NotNil(t, mapping.LatestRevisionDate)
	assert.True(t, mapping.LatestRevisionDate.After(*mapping.InitialReleaseDate))
	require.NotNil(t, mapping.LatestVersion)
	assert.Regexp(t, `^\d+\.\d+$`, *mapping.LatestVersion)
	assert.Equal(t, "REL", stringOrEmpty(mapping.StatusCode))
	assert.Contains(t, mapping.RevisionGroups, RevisionGroup{Group: "Advisory", RevisionOrdinal: 3})
	assert.Equal(t, []string{"1HHB"}, mapping.Supersedes)
	assert.Empty(t, mapping.SupersededBy)
	assert.Equal(t, "rcsb_accession_info.initial_release_date", mapping.Provenance["initial_release_date"])
	assert.Equal(t, "rcsb_accession_info.revision_date", mapping.Provenance["latest_revision_date"])
	assert.Equal(t, "pdbx_database_PDB_obs_spr", mapping.Provenance["supersedes"])
}

func Test_should_map_latest_revision_ordinal_when_entry_has_revision_history(t *testing.T) {
	// given
	details := readFixture[rcsb.EntryDetails](t, "entry_4HHB.json")

	// when
	mapping := MapEntry(details)

	// then
	require.NotNil(t, mapping.LatestRevisionOrdinal)
	assert.Equal(t, 9, *mapping.LatestRevisionOrdinal)
	assert.Equal(t, "4.3", *mapping.LatestVersion)
	assert.Equal(t, "pdbx_audit_revision_history.ordinal", mapping.Provenance["latest_revision_ordinal"])
}

func Test_should_warn_and_leave_ordinal_unknown_when_entry_has_no_revision_history(t *testing.T) {
	// given
	details := rcsb.EntryDetails{}

	// when
	mapping := MapEntry(details)

	// then
	assert.Nil(t, mapping.LatestRevisionOrdinal)
	assert.Contains(t, mapping.Warnings, Warning{
		Field:  "latest_revision_ordinal",
		Detail: "RCSB lists no revision history",
	})
}

func Test_should_record_provenance_for_every_field_when_entry_is_mapped(t *testing.T) {
	// given
	details := readFixture[rcsb.EntryDetails](t, "entry_6LU7.json")

	// when
	mapping := MapEntry(details)

	// then
	assert.Equal(t, "struct.title", mapping.Provenance["title"])
	assert.Equal(t, "rcsb_entry_info.resolution_combined[0]", mapping.Provenance["resolution"])
	assert.Equal(t, "exptl[0].method", mapping.Provenance["method"])
	assert.Equal(t, "symmetry.space_group_name_H_M", mapping.Provenance["space_group"])
	assert.Equal(t, "exptl_crystal,exptl_crystal_grow,diffrn", mapping.Provenance["crystallography"])
	require.NotNil(t, mapping.Method)
	assert.Equal(t, MethodXRayCrystallography, *mapping.Method)
}

func Test_should_report_obsolete_entry_when_obsolete_record_names_replacement(t *testing.T) {
	// given
	// The record of the obsoleted entry 1HHB, as its archived mmCIF file reports it.
	details := rcsb.EntryDetails{
		AccessionInfo: rcsb.EntryAccessionInfo{StatusCode: "OBS"},
		ObsoleteRecords: []rcsb.EntryObsoleteRecord{
			{ID: "OBSLTE", PDBID: "2HHB 3HHB 4HHB", ReplacePDBID: "1HHB", Date: "1984-07-18T00:00:00.000+00:00"},
		},
	}

	// when
	mapping := MapEntry(details)

	// then
	assert.Equal(t, []string{"2HHB", "3HHB", "4HHB"}, mapping.SupersededBy)
	assert.Empty(t, mapping.Supersedes)
	assert.Contains(t, mapping.Warnings, Warning{Field: "status_code", Detail: `RCSB status is "OBS", not released`})
}

func Test_should_list_every_superseded_entry_when_supersede_record_names_several(t *testing.T) {
	// given
	// The record of the live RCSB entry 4V9D.
	details := rcsb.EntryDetails{
		ObsoleteRecords: []rcsb.EntryObsoleteRecord{
			{ID: "SPRSDE", PDBID: "4V9D", ReplacePDBID: "4GD1 4GD2 3R8S 3R8T", Date: "2014-12-10T00:00:00.000+00:00"},
		},
	}

	// when
	mapping := MapEntry(details)

	// then
	assert.Equal(t, []string{"3R8S", "3R8T", "4GD1", "4GD2"}, mapping.Supersedes)
	assert.Empty(t, mapping.SupersededBy)
}

func Test_should_warn_when_obsolete_record_kind_is_unknown(t *testing.T) {
	// given
	details := rcsb.EntryDetails{
		ObsoleteRecords: []rcsb.EntryObsoleteRecord{{ID: "MYSTERY", PDBID: "1ABC", ReplacePDBID: "7XYZ"}},
	}

	// when
	mapping := MapEntry(details)

	// then
	assert.Empty(t, mapping.Supersedes)
	assert.Empty(t, mapping.SupersededBy)
	assert.Contains(t, mapping.Warnings, Warning{Field: "supersedes", Detail: `unknown obsolete record kind "MYSTERY"`})
}

func Test_should_warn_when_release_date_is_malformed(t *testing.T) {
	// given
	details := rcsb.EntryDetails{
		AccessionInfo:   rcsb.EntryAccessionInfo{InitialReleaseDate: "yesterday"},
		RevisionHistory: []rcsb.EntryRevisionHistory{{Ordinal: 1, MajorRevision: 1}},
	}

	// when
	mapping := MapEntry(details)

	// then
	assert.Nil(t, mapping.InitialReleaseDate)
	require.Len(t, mapping.Warnings, 1)
	assert.Equal(t, "initial_release_date", mapping.Warnings[0].Field)
}

func Test_should_report_conflict_when_entry_has_several_methods(t *testing.T) {
	// given
	details := rcsb.EntryDetails{
		Experiments: []rcsb.EntryExperiment{{Method: "X-RAY DIFFRACTION"}, {Method: "ELECTRON MICROSCOPY"}},
		Info:        rcsb.EntryInfo{CombinedResolution: []float64{2.0, 3.5}},
	}

	// when
	mapping := MapEntry(details)

	// then
	require.NotNil(t, mapping.Method)
	assert.Equal(t, MethodXRayCrystallography, *mapping.Method)
	assert.Contains(t, mapping.Conflicts, Conflict{
		Field: "method", Chosen: "X-RAY DIFFRACTION", Others: []string{"ELECTRON MICROSCOPY"},
	})
	assert.Contains(t, mapping.Conflicts, Conflict{Field: "resolution", Chosen: "2", Others: []string{"3.5"}})
}

func Test_should_warn_when_method_is_not_recognized(t *testing.T) {
	// given
	details := rcsb.EntryDetails{Experiments: []rcsb.EntryExperiment{{Method: "NEUTRON DIFFRACTION"}}}

	// when
	mapping := MapEntry(details)

	// then
	require.NotNil(t, mapping.Method)
	assert.Equal(t, "NEUTRON DIFFRACTION", *mapping.Method)
	assert.Contains(t, mapping.Warnings, Warning{Field: "method", Detail: `unrecognized experimental method "NEUTRON DIFFRACTION" kept as reported`})
}

func Test_should_report_conflict_when_refinements_disagree(t *testing.T) {
	// given
	details := rcsb.EntryDetails{
		Refinements: []rcsb.EntryRefinement{
			{RFree: new(0.21), RWork: new(0.18)},
			{RFree: new(0.25), RWork: new(0.18)},
		},
	}

	// when
	mapping := MapModel(details)

	// then
	assert.Equal(t, []Metric{{Key: MetricKeyRFree, Value: 0.21}, {Key: MetricKeyRWork, Value: 0.18}}, mapping.Metrics)
	assert.Equal(t, []Conflict{{Field: "metrics.r_free", Chosen: "0.21", Others: []string{"0.25"}}}, mapping.Conflicts)
	assert.Equal(t, "refine[0].ls_R_factor_R_free", mapping.Provenance["metrics.r_free"])
}

func Test_should_name_archive_software_for_each_metric_when_archive_lists_refinement_program(t *testing.T) {
	// given
	details := readFixture[rcsb.EntryDetails](t, "entry_6LU7.json")

	// when
	mapping := MapModel(details)

	// then
	softwareByKey := map[string][2]*string{}
	for _, metric := range mapping.Metrics {
		softwareByKey[metric.Key] = [2]*string{metric.SoftwareName, metric.SoftwareVersion}
	}
	assert.Equal(t, [2]*string{new("PHENIX"), new("1.17.1_3660")}, softwareByKey[MetricKeyRFree])
	assert.Equal(t, [2]*string{new("PHENIX"), new("1.17.1_3660")}, softwareByKey[MetricKeyRWork])
	assert.Equal(t, [2]*string{new(ValidationPipelineSoftware), nil}, softwareByKey[MetricKeyClashscore])
	assert.Equal(t, [2]*string{new(ValidationPipelineSoftware), nil}, softwareByKey[MetricKeyRamachandranOutliers])
	assert.Equal(t, "software[classification=refinement].name", mapping.Provenance["metrics.refinement_software"])
}

func Test_should_leave_r_factor_software_empty_when_archive_lists_no_refinement_program(t *testing.T) {
	// given
	details := readFixture[rcsb.EntryDetails](t, "entry_4HHB.json")

	// when
	mapping := MapModel(details)

	// then
	for _, metric := range mapping.Metrics {
		switch metric.Key {
		case MetricKeyRWork:
			assert.Nil(t, metric.SoftwareName)
			assert.Nil(t, metric.SoftwareVersion)
		case MetricKeyClashscore, MetricKeyRamachandranOutliers:
			assert.Equal(t, new(ValidationPipelineSoftware), metric.SoftwareName)
		default:
			require.FailNow(t, "unexpected metric", "4HHB has no %s", metric.Key)
		}
	}
}

func Test_should_report_conflict_when_archive_lists_several_refinement_programs(t *testing.T) {
	// given
	details := rcsb.EntryDetails{
		Refinements: []rcsb.EntryRefinement{{RFree: new(0.21)}},
		Software: []rcsb.EntrySoftware{
			{Classification: "refinement", Name: "REFMAC", Version: "5.8", Ordinal: 3},
			{Classification: "data scaling", Name: "XDS", Ordinal: 1},
			{Classification: "Refinement", Name: "PHENIX", Version: "1.21", Ordinal: 2},
		},
	}

	// when
	mapping := MapModel(details)

	// then
	assert.Equal(t, []Metric{{
		Key: MetricKeyRFree, Value: 0.21, SoftwareName: new("PHENIX"), SoftwareVersion: new("1.21"),
	}}, mapping.Metrics)
	assert.Equal(t, []Conflict{{
		Field: "metrics.refinement_software", Chosen: "PHENIX 1.21", Others: []string{"REFMAC 5.8"},
	}}, mapping.Conflicts)
}

func Test_should_map_model_fields_with_provenance_when_model_is_mapped(t *testing.T) {
	// given
	details := readFixture[rcsb.EntryDetails](t, "entry_4HHB.json")

	// when
	mapping := MapModel(details)

	// then
	assert.Equal(t, []string{"Fermi, G.", "Perutz, M.F."}, mapping.Authors)
	require.NotNil(t, mapping.AtomCount)
	assert.Equal(t, 4779, *mapping.AtomCount)
	assert.Equal(t, []string{"HEM"}, mapping.Ligands)
	assert.Equal(t, "audit_author[].name", mapping.Provenance["authors"])
	assert.Equal(t, "rcsb_entry_info.deposited_atom_count", mapping.Provenance["atom_count"])
}

func Test_should_map_alignment_uniprot_source_when_accession_has_no_reference_identifier(t *testing.T) {
	// given
	details := rcsb.PolymerEntityDetails{
		Identifiers: rcsb.PolymerEntityContainerIdentifiers{
			ReferenceSequenceIdentifiers: []rcsb.ReferenceSequenceIdentifier{
				{DatabaseAccession: "P12345", DatabaseName: "UniProt", ProvenanceSource: "SIFTS"},
			},
		},
		Alignments: []rcsb.PolymerEntityAlignment{
			{ProvenanceSource: "SIFTS", ReferenceDatabaseName: "UniProt", ReferenceDatabaseAccession: "P12345"},
			{ProvenanceSource: "SIFTS", ReferenceDatabaseName: "UniProt", ReferenceDatabaseAccession: "Q99999"},
			{ProvenanceSource: "SIFTS", ReferenceDatabaseName: "GenBank", ReferenceDatabaseAccession: "X1"},
		},
	}

	// when
	mapping := MapPolymerEntity(details, "1", new("2026_03"))

	// then
	assert.Equal(t, []UniProtMapping{
		{Accession: "P12345", Source: UniProtSourceSIFTS, UniProtRelease: new("2026_03")},
	}, mapping.UniProtMappings)
	assert.Equal(t, []UniProtMapping{
		{Accession: "Q99999", Source: UniProtSourceAlignment, UniProtRelease: new("2026_03")},
	}, mapping.AlignmentMappings)
}

func Test_should_warn_when_alignment_mapping_has_no_uniprot_release(t *testing.T) {
	// given
	details := rcsb.PolymerEntityDetails{
		Alignments: []rcsb.PolymerEntityAlignment{
			{ProvenanceSource: "SIFTS", ReferenceDatabaseName: "UniProt", ReferenceDatabaseAccession: "Q99999"},
		},
	}

	// when
	mapping := MapPolymerEntity(details, "1", nil)

	// then
	require.Len(t, mapping.AlignmentMappings, 1)
	assert.Nil(t, mapping.AlignmentMappings[0].UniProtRelease)
	assert.Contains(t, mapping.Warnings, Warning{
		Field: "alignment_mappings", Detail: `UniProt release is unknown for alignment mapping "Q99999"`,
	})
}

func Test_should_warn_when_reference_provenance_is_not_supported(t *testing.T) {
	// given
	details := rcsb.PolymerEntityDetails{
		Identifiers: rcsb.PolymerEntityContainerIdentifiers{
			ReferenceSequenceIdentifiers: []rcsb.ReferenceSequenceIdentifier{
				{DatabaseAccession: "P12345", DatabaseName: "UniProt", ProvenanceSource: "OTHER"},
			},
		},
	}

	// when
	mapping := MapPolymerEntity(details, "1", nil)

	// then
	assert.Empty(t, mapping.UniProtMappings)
	assert.Contains(t, mapping.Warnings, Warning{
		Field: "uniprot_mappings", Detail: `unsupported UniProt provenance "OTHER" for accession "P12345"`,
	})
}

func Test_should_parse_insertion_code_when_author_sequence_mapping_has_one(t *testing.T) {
	// given
	mapping := []string{"?", "-2", "52A"}

	// when
	missingPosition, missingInsertionCode := authSequencePosition(mapping, 1)
	negativePosition, negativeInsertionCode := authSequencePosition(mapping, 2)
	insertedPosition, insertionCode := authSequencePosition(mapping, 3)

	// then
	assert.Nil(t, missingPosition)
	assert.Nil(t, missingInsertionCode)
	assert.Equal(t, -2, *negativePosition)
	assert.Nil(t, negativeInsertionCode)
	assert.Equal(t, 52, *insertedPosition)
	assert.Equal(t, "A", *insertionCode)
}

func Test_should_map_component_ids_when_polymer_sequence_has_modified_residue(t *testing.T) {
	// given
	polymer := rcsb.PolymerData{Sequence: "A(SEP)L", Type: "polypeptide(L)"}

	// when
	components := polymerComponentIDs(polymer)

	// then
	assert.Equal(t, map[int]string{1: "ALA", 2: "SEP", 3: "LEU"}, components)
}

func stringOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func Test_should_map_classification_weight_and_polymer_types_when_entry_is_mapped(t *testing.T) {
	// given
	details := readFixture[rcsb.EntryDetails](t, "entry_4HHB.json")

	// when
	mapping := MapEntry(details)

	// then
	assert.Equal(t, "OXYGEN TRANSPORT", stringOrEmpty(mapping.Classification))
	assert.Equal(t, "Protein (only)", stringOrEmpty(mapping.PolymerEntityTypes))
	require.NotNil(t, mapping.MolecularWeightKDa)
	assert.InDelta(t, 64.74, *mapping.MolecularWeightKDa, 1e-9)
	assert.Equal(t, "1", stringOrEmpty(mapping.FirstAssemblyID))
	assert.Equal(t, "struct_keywords.pdbx_keywords", mapping.Provenance["classification"])
	assert.Equal(t, "rcsb_entry_info.molecular_weight", mapping.Provenance["molecular_weight_kda"])
}

func Test_should_warn_and_drop_molecular_weight_when_it_is_not_positive(t *testing.T) {
	// given
	weight := 0.0
	details := rcsb.EntryDetails{Info: rcsb.EntryInfo{MolecularWeight: &weight}}

	// when
	mapping := MapEntry(details)

	// then
	assert.Nil(t, mapping.MolecularWeightKDa)
	assert.Contains(t, mapping.Warnings, Warning{
		Field:  "molecular_weight_kda",
		Detail: "molecular weight 0 is not a positive number",
	})
}

func Test_should_read_oligomeric_state_from_global_symmetry_when_assembly_has_several_symmetries(t *testing.T) {
	// given
	assembly := rcsb.AssemblyDetails{Symmetries: []rcsb.AssemblySymmetry{
		{Kind: "Pseudo Symmetry", OligomericState: "Homo 4-mer"},
		{Kind: "Global Symmetry", OligomericState: "Hetero 4-mer"},
	}}

	// when
	state := OligomericState(assembly)
	missing := OligomericState(rcsb.AssemblyDetails{Symmetries: []rcsb.AssemblySymmetry{
		{Kind: "Local Symmetry", OligomericState: "Homo 2-mer"},
	}})

	// then
	assert.Equal(t, "Hetero 4-mer", stringOrEmpty(state))
	assert.Nil(t, missing)
}

func Test_should_map_lineage_and_pfam_when_polymer_entity_is_mapped(t *testing.T) {
	// given
	details := readFixture[rcsb.PolymerEntityDetails](t, "polymer_entity_4HHB_1.json")

	// when
	mapping := MapPolymerEntity(details, "1", nil)

	// then
	assert.Equal(t, []PfamDomain{{Accession: "PF00042", Name: "Globin (Globin)"}}, mapping.PfamDomains)
	assert.Contains(t, mapping.TaxonomyLineageIDs, 9606)
	assert.Contains(t, mapping.TaxonomyLineageIDs, 40674)
	assert.Contains(t, mapping.TaxonomyLineageIDs, 2759)
	assert.IsIncreasing(t, mapping.TaxonomyLineageIDs)
	assert.Empty(t, mapping.HostOrganisms)
	assert.Empty(t, mapping.EnzymeClasses)
	assert.Equal(t, "rcsb_entity_source_organism.taxonomy_lineage", mapping.Provenance["taxonomy_lineage_ids"])
}

func Test_should_map_host_organisms_and_enzyme_classes_when_rcsb_lists_them(t *testing.T) {
	// given
	human, coli := 9606, 562
	details := rcsb.PolymerEntityDetails{
		Entity: rcsb.PolymerEntityData{ECLineage: []rcsb.LineageNode{
			{ID: "4", Name: "Lyases", Depth: 1},
			{ID: "4.2", Name: "Carbon-oxygen lyases", Depth: 2},
			{ID: "4.2.1", Name: "Hydro-lyases", Depth: 3},
			{ID: "4.2.1.1", Name: "carbonic anhydrase", Depth: 4},
			{ID: "4", Name: "Lyases", Depth: 1},
			{ID: "4.2.1.69", Name: "cyanamide hydratase", Depth: 4},
		}},
		SourceOrganisms: []rcsb.SourceOrganism{{ScientificName: "Homo sapiens", NCBITaxonomyID: &human}},
		HostOrganisms: []rcsb.SourceOrganism{
			{},
			{ScientificName: "Escherichia coli", NCBITaxonomyID: &coli},
		},
		Annotations: []rcsb.PolymerEntityAnnotation{
			{Type: "GO", AnnotationID: "GO:0018820", Name: "cyanamide hydratase activity"},
			{Type: "Pfam", AnnotationID: "pf00194", Name: "Eukaryotic-type carbonic anhydrase (Carb_anhydrase)"},
			{Type: "Pfam", AnnotationID: "PF00194", Name: "Eukaryotic-type carbonic anhydrase (Carb_anhydrase)"},
		},
	}

	// when
	mapping := MapPolymerEntity(details, "1", nil)

	// then
	assert.Equal(t, []SourceOrganism{{ScientificName: "Escherichia coli", NCBITaxonomyID: &coli}}, mapping.HostOrganisms)
	assert.Equal(t, []string{"4", "4.2", "4.2.1", "4.2.1.1", "4.2.1.69"}, mapping.EnzymeClasses)
	assert.Equal(t, []PfamDomain{{
		Accession: "PF00194",
		Name:      "Eukaryotic-type carbonic anhydrase (Carb_anhydrase)",
	}}, mapping.PfamDomains)
	assert.Equal(t, []int{9606}, mapping.TaxonomyLineageIDs)
}
