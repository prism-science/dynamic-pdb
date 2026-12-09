package db_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
)

func annotations(values map[string]any) map[string]any {
	return map[string]any{"archive_annotations": values}
}

func Test_should_match_the_archive_annotations_of_the_active_entry_revision_when_models_are_searched(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	lyase := fixture.entry(t, annotations(map[string]any{
		"release_date": "2014-01-29", "classification": "LYASE", "molecular_weight_kda": 29.52,
		"polymer_entity_types": "Protein (only)", "oligomeric_state": "Monomer",
	}))
	ribosome := fixture.entry(t, annotations(map[string]any{
		"release_date": "2014-07-09", "classification": "RIBOSOME", "molecular_weight_kda": 4051.28,
		"polymer_entity_types": "Protein/NA", "oligomeric_state": "Hetero 80-mer",
	}))
	readWithoutValues := fixture.entry(t, annotations(map[string]any{}))
	neverRead := fixture.entry(t, map[string]any{})
	fixture.archivedRevision(t, neverRead, annotations(map[string]any{"release_date": "1999-12-31", "classification": "TOXIN"}))
	lyaseModel := fixture.model(t, lyase, map[string]any{})
	ribosomeModel := fixture.model(t, ribosome, map[string]any{})
	fixture.model(t, readWithoutValues, map[string]any{})
	fixture.model(t, neverRead, map[string]any{})

	runModelSearchCases(t, fixture, []modelSearchCase{
		{name: "release date bounds are inclusive",
			search: db.ModelSearch{ReleaseDateMin: ptr("2014-01-29"), ReleaseDateMax: ptr("2014-07-09")},
			want:   []string{lyaseModel.id, ribosomeModel.id}},
		{name: "release date after", search: db.ModelSearch{ReleaseDateMin: ptr("2014-01-30")}, want: []string{ribosomeModel.id}},
		{name: "missing release date never matches", search: db.ModelSearch{ReleaseDateMax: ptr("9999-12-31")},
			want: []string{lyaseModel.id, ribosomeModel.id}},
		{name: "classification ignoring case", search: db.ModelSearch{Classifications: []string{" lyase "}}, want: []string{lyaseModel.id}},
		{name: "the whole classification must match", search: db.ModelSearch{Classifications: []string{"LYA"}}, want: nil},
		{name: "several classifications mean any", search: db.ModelSearch{Classifications: []string{"LYASE", "RIBOSOME"}},
			want: []string{lyaseModel.id, ribosomeModel.id}},
		{name: "archived revision values do not match", search: db.ModelSearch{Classifications: []string{"TOXIN"}}, want: nil},
		{name: "polymer entity types ignoring case", search: db.ModelSearch{PolymerEntityTypes: []string{"protein/na"}},
			want: []string{ribosomeModel.id}},
		{name: "oligomeric state ignoring case", search: db.ModelSearch{OligomericStates: []string{"monomer"}}, want: []string{lyaseModel.id}},
		{name: "molecular weight bounds are inclusive",
			search: db.ModelSearch{MolecularWeightMin: ptr(29.52), MolecularWeightMax: ptr(4051.28)},
			want:   []string{lyaseModel.id, ribosomeModel.id}},
		{name: "missing molecular weight never matches", search: db.ModelSearch{MolecularWeightMin: ptr(0.0)},
			want: []string{lyaseModel.id, ribosomeModel.id}},
		{name: "different filters must all match",
			search: db.ModelSearch{ReleaseDateMin: ptr("2014-01-01"), MolecularWeightMax: ptr(100.0), OligomericStates: []string{"Monomer"}},
			want:   []string{lyaseModel.id}},
	})
}

func Test_should_match_the_archive_annotations_of_a_polymer_entity_when_models_are_searched(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	human := fixture.entry(t, map[string]any{}, map[string]any{
		"source_organisms":     []map[string]any{{"scientific_name": "Homo sapiens", "ncbi_taxonomy_id": 9606}},
		"host_organisms":       []map[string]any{{"scientific_name": "Escherichia coli", "ncbi_taxonomy_id": 562}},
		"taxonomy_lineage_ids": []int{2759, 9606, 40674, 131567},
		"pfam_domains":         []map[string]any{{"accession": "PF00194", "name": "Eukaryotic-type carbonic anhydrase"}},
		"enzyme_classes":       []string{"4", "4.2", "4.2.1", "4.2.1.1"},
	})
	mouse := fixture.entry(t, map[string]any{}, map[string]any{
		"source_organisms":     []map[string]any{{"scientific_name": "Mus musculus", "ncbi_taxonomy_id": 10090}},
		"host_organisms":       []map[string]any{{"scientific_name": "Spodoptera frugiperda", "ncbi_taxonomy_id": 7108}},
		"taxonomy_lineage_ids": []int{2759, 10090, 40674, 131567},
		"pfam_domains":         []map[string]any{{"accession": "PF00042", "name": "Globin"}},
	}, map[string]any{
		"taxonomy_lineage_ids": []int{2, 562, 131567},
		"enzyme_classes":       []string{"3", "3.4", "3.4.21", "3.4.21.4"},
	})
	unannotated := fixture.entry(t, map[string]any{}, map[string]any{
		"source_organisms": []map[string]any{{"scientific_name": "Homo sapiens", "ncbi_taxonomy_id": 9606}},
	})
	humanModel := fixture.model(t, human, map[string]any{})
	mouseModel := fixture.model(t, mouse, map[string]any{})
	fixture.model(t, unannotated, map[string]any{})

	runModelSearchCases(t, fixture, []modelSearchCase{
		{name: "host organism by scientific name ignoring case", search: db.ModelSearch{HostOrganisms: []string{"escherichia COLI"}},
			want: []string{humanModel.id}},
		{name: "host organism by NCBI taxonomy ID", search: db.ModelSearch{HostOrganisms: []string{"7108"}}, want: []string{mouseModel.id}},
		{name: "a source organism is not a host organism", search: db.ModelSearch{HostOrganisms: []string{"Homo sapiens"}}, want: nil},
		{name: "a taxon matches the organisms below it", search: db.ModelSearch{TaxonIDs: []int{40674}},
			want: []string{humanModel.id, mouseModel.id}},
		{name: "a taxon matches the organism itself", search: db.ModelSearch{TaxonIDs: []int{9606}}, want: []string{humanModel.id}},
		{name: "any polymer entity of the entry counts", search: db.ModelSearch{TaxonIDs: []int{2}}, want: []string{mouseModel.id}},
		{name: "several taxa mean any", search: db.ModelSearch{TaxonIDs: []int{9606, 10090}},
			want: []string{humanModel.id, mouseModel.id}},
		{name: "an entity without a lineage never matches", search: db.ModelSearch{TaxonIDs: []int{1}}, want: nil},
		{name: "Pfam accession ignoring case", search: db.ModelSearch{PfamAccessions: []string{"pf00194"}}, want: []string{humanModel.id}},
		{name: "a Pfam name is not an accession", search: db.ModelSearch{PfamAccessions: []string{"Globin"}}, want: nil},
		{name: "an EC number", search: db.ModelSearch{EnzymeClasses: []string{"4.2.1.1"}}, want: []string{humanModel.id}},
		{name: "an enzyme class matches the numbers below it", search: db.ModelSearch{EnzymeClasses: []string{"3.4"}},
			want: []string{mouseModel.id}},
		{name: "dashes and the EC prefix are dropped", search: db.ModelSearch{EnzymeClasses: []string{"EC 3.4.-.-"}},
			want: []string{mouseModel.id}},
		{name: "a class is not a prefix of digits", search: db.ModelSearch{EnzymeClasses: []string{"4.2.1.11"}}, want: nil},
		{name: "different filters may be met by different entities",
			search: db.ModelSearch{PfamAccessions: []string{"PF00042"}, EnzymeClasses: []string{"3.4.21.4"}},
			want:   []string{mouseModel.id}},
	})
}

func Test_should_refuse_an_annotation_bound_that_is_not_a_value_when_models_are_searched(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	cases := map[string]db.ModelSearch{
		"release date not a date":        {ReleaseDateMin: ptr("2014-13-01")},
		"release date not in the format": {ReleaseDateMax: ptr("29/01/2014")},
		"molecular weight not a number":  {MolecularWeightMax: ptr(nan())},
		"taxon ID of zero":               {TaxonIDs: []int{0}},
		"host taxonomy ID of zero":       {HostOrganisms: []string{"000"}},
	}
	for name, search := range cases {
		t.Run(name, func(t *testing.T) {
			// when
			_, err := fixture.database.Models.List(context.Background(), activeSearchFilters(search))

			// then
			require.ErrorIs(t, err, db.ErrInvalidModelSearch)
		})
	}
}
