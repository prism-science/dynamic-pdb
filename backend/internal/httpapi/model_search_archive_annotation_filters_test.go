package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var archiveAnnotationFilterParameters = []string{
	"release_date_min", "release_date_max", "classification", "polymer_entity_types", "oligomeric_state",
	"molecular_weight_min", "molecular_weight_max", "host_organism", "taxon_id", "pfam", "enzyme_class",
}

func Test_should_read_every_archive_annotation_filter_and_list_its_parameters(t *testing.T) {
	// given
	params := ListModelsAcrossEntriesParams{
		ReleaseDateMin:     ptr(" 2020-01-01 "),
		ReleaseDateMax:     ptr("2024-12-31"),
		Classification:     &[]string{" HYDROLASE "},
		PolymerEntityTypes: &[]string{"Protein (only)"},
		OligomericState:    &[]string{"Homo 2-mer", "Monomer"},
		MolecularWeightMin: ptr(10.0),
		MolecularWeightMax: ptr(80.5),
		HostOrganism:       &[]string{"Escherichia coli", "562"},
		TaxonId:            &[]int{9606, 40674},
		Pfam:               &[]string{"PF00042"},
		EnzymeClass:        &[]string{"3.4", "EC 3.4.21.-"},
	}

	// when
	search, err := modelSearchFromParams(params)

	// then
	require.NoError(t, err)
	require.NotNil(t, search)
	assert.Equal(t, ptr("2020-01-01"), search.filters.ReleaseDateMin)
	assert.Equal(t, ptr("2024-12-31"), search.filters.ReleaseDateMax)
	assert.Equal(t, []string{"HYDROLASE"}, search.filters.Classifications)
	assert.Equal(t, []string{"Protein (only)"}, search.filters.PolymerEntityTypes)
	assert.Equal(t, []string{"Homo 2-mer", "Monomer"}, search.filters.OligomericStates)
	assert.Equal(t, ptr(10.0), search.filters.MolecularWeightMin)
	assert.Equal(t, ptr(80.5), search.filters.MolecularWeightMax)
	assert.Equal(t, []string{"Escherichia coli", "562"}, search.filters.HostOrganisms)
	assert.Equal(t, []int{9606, 40674}, search.filters.TaxonIDs)
	assert.Equal(t, []string{"PF00042"}, search.filters.PfamAccessions)
	assert.Equal(t, []string{"3.4", "EC 3.4.21.-"}, search.filters.EnzymeClasses)
	assert.Equal(t, archiveAnnotationFilterParameters, search.archiveAnnotationParameters)
	assert.Equal(t, archiveAnnotationFilterParameters, search.parameters)
	assert.Empty(t, search.metadataParameters)
}

func Test_should_list_no_archive_annotation_parameter_when_a_search_uses_other_filters_only(t *testing.T) {
	// given
	params := ListModelsAcrossEntriesParams{Organism: &[]string{"9606"}, SpaceGroup: &[]string{"P 1"}}

	// when
	search, err := modelSearchFromParams(params)

	// then
	require.NoError(t, err)
	require.NotNil(t, search)
	assert.Empty(t, search.archiveAnnotationParameters)
}

func Test_should_name_the_parameter_when_an_archive_annotation_filter_has_a_bad_value(t *testing.T) {
	cases := map[string]struct {
		parameter string
		params    ListModelsAcrossEntriesParams
	}{
		"release date not a date":         {"release_date_min", ListModelsAcrossEntriesParams{ReleaseDateMin: ptr("2020")}},
		"release date not a calendar day": {"release_date_max", ListModelsAcrossEntriesParams{ReleaseDateMax: ptr("2021-02-30")}},
		"release date range empty": {"release_date_min", ListModelsAcrossEntriesParams{
			ReleaseDateMin: ptr("2024-01-02"), ReleaseDateMax: ptr("2024-01-01"),
		}},
		"molecular weight range empty": {"molecular_weight_min", ListModelsAcrossEntriesParams{
			MolecularWeightMin: ptr(90.0), MolecularWeightMax: ptr(10.0),
		}},
		"classification empty":      {"classification", ListModelsAcrossEntriesParams{Classification: &[]string{" "}}},
		"host organism taxon zero":  {"host_organism", ListModelsAcrossEntriesParams{HostOrganism: &[]string{"0"}}},
		"taxon below one":           {"taxon_id", ListModelsAcrossEntriesParams{TaxonId: &[]int{9606, 0}}},
		"taxon list empty":          {"taxon_id", ListModelsAcrossEntriesParams{TaxonId: &[]int{}}},
		"enzyme class not a number": {"enzyme_class", ListModelsAcrossEntriesParams{EnzymeClass: &[]string{"hydrolase"}}},
		"enzyme class too deep":     {"enzyme_class", ListModelsAcrossEntriesParams{EnzymeClass: &[]string{"3.4.21.4.1"}}},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given: one value the filter cannot read

			// when
			_, err := modelSearchFromParams(testCase.params)

			// then
			var paramError *modelSearchParamError
			require.ErrorAs(t, err, &paramError)
			assert.Equal(t, testCase.parameter, paramError.parameter)
		})
	}
}

func Test_should_refuse_archive_annotation_filters_and_name_them_when_only_their_switch_is_off(t *testing.T) {
	// given: model search and the metadata filters on, archive annotation filters off.
	server := (&Server{}).WithModelSearch(ModelSearchPolicy{
		FiltersEnabled: true, MetadataFiltersEnabled: true,
		CountCap: 10, Requests: 10, InternalRequests: 10, Window: time.Minute,
	})
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/v1/models?taxon_id=9606&pfam=PF00042", nil)

	// when
	server.ListModelsAcrossEntries(recorder, request, ListModelsAcrossEntriesParams{
		TaxonId: &[]int{9606},
		Pfam:    &[]string{"PF00042"},
	})

	// then: refused before the database is read.
	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	errorObject := decodeSingleErrorObject(t, recorder)
	require.NotNil(t, errorObject.Detail)
	assert.Contains(t, *errorObject.Detail, "archive annotation filters are not enabled")
	assert.Contains(t, *errorObject.Detail, "taxon_id, pfam")
}

func Test_should_answer_400_naming_the_archive_annotation_filters_when_a_selection_search_has_them_and_they_are_off(t *testing.T) {
	// given: model search on, archive annotation filters off
	recorder := httptest.NewRecorder()

	// when
	selectionsTestServer(true).CreateSelection(recorder,
		newSelectionRequest(`{"searches": ["model_type=Ensemble", "release_date_min=2020-01-01"]}`))

	// then
	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	errorObject := decodeSingleErrorObject(t, recorder)
	require.NotNil(t, errorObject.Detail)
	assert.Contains(t, *errorObject.Detail, "archive annotation filters are not enabled")
	assert.Contains(t, *errorObject.Detail, "release_date_min")
	assert.Contains(t, *errorObject.Detail, "search 1")
}
