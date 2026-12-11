package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var metadataFilterParameters = []string{
	"space_group", "collection_temperature_min", "collection_temperature_max", "growth_ph_min", "growth_ph_max",
	"altloc_fraction_min", "altloc_fraction_max", "refinement_software", "author",
}

func allMetadataFilterParams() ListModelsAcrossEntriesParams {
	return ListModelsAcrossEntriesParams{
		SpaceGroup:               &[]string{" P 21 21 21 "},
		CollectionTemperatureMin: ptr(90.0),
		CollectionTemperatureMax: ptr(110.0),
		GrowthPhMin:              ptr(6.0),
		GrowthPhMax:              ptr(7.5),
		AltlocFractionMin:        ptr(0.05),
		AltlocFractionMax:        ptr(0.5),
		RefinementSoftware:       &[]string{"PHENIX", "phenix.refine"},
		Author:                   &[]string{"Fraser, J.S."},
	}
}

func Test_should_read_every_metadata_filter_and_list_its_parameters(t *testing.T) {
	// given
	params := allMetadataFilterParams()

	// when
	search, err := modelSearchFromParams(params)

	// then
	require.NoError(t, err)
	require.NotNil(t, search)
	assert.Equal(t, []string{"P 21 21 21"}, search.filters.SpaceGroups)
	assert.Equal(t, ptr(90.0), search.filters.CollectionTemperatureMin)
	assert.Equal(t, ptr(110.0), search.filters.CollectionTemperatureMax)
	assert.Equal(t, ptr(6.0), search.filters.GrowthPHMin)
	assert.Equal(t, ptr(7.5), search.filters.GrowthPHMax)
	assert.Equal(t, ptr(0.05), search.filters.AltlocFractionMin)
	assert.Equal(t, ptr(0.5), search.filters.AltlocFractionMax)
	assert.Equal(t, []string{"PHENIX", "phenix.refine"}, search.filters.RefinementSoftware)
	assert.Equal(t, []string{"Fraser, J.S."}, search.filters.Authors)
	assert.Equal(t, metadataFilterParameters, search.metadataParameters)
	assert.Equal(t, metadataFilterParameters, search.parameters)
}

func Test_should_list_no_metadata_parameter_when_a_search_uses_other_filters_only(t *testing.T) {
	// given
	params := ListModelsAcrossEntriesParams{Method: &[]string{"X-ray crystallography"}, ResolutionMax: ptr(2.0)}

	// when
	search, err := modelSearchFromParams(params)

	// then
	require.NoError(t, err)
	require.NotNil(t, search)
	assert.Empty(t, search.metadataParameters)
}

func Test_should_name_the_minimum_when_a_metadata_range_is_empty(t *testing.T) {
	cases := map[string]ListModelsAcrossEntriesParams{
		"collection_temperature_min": {CollectionTemperatureMin: ptr(300.0), CollectionTemperatureMax: ptr(100.0)},
		"growth_ph_min":              {GrowthPhMin: ptr(8.0), GrowthPhMax: ptr(4.0)},
		"altloc_fraction_min":        {AltlocFractionMin: ptr(0.5), AltlocFractionMax: ptr(0.1)},
	}
	for parameter, params := range cases {
		t.Run(parameter, func(t *testing.T) {
			// given: a minimum above its maximum

			// when
			_, err := modelSearchFromParams(params)

			// then
			var paramError *modelSearchParamError
			require.ErrorAs(t, err, &paramError)
			assert.Equal(t, parameter, paramError.parameter)
		})
	}
}

func Test_should_refuse_an_empty_metadata_text_value(t *testing.T) {
	cases := map[string]ListModelsAcrossEntriesParams{
		"space_group":         {SpaceGroup: &[]string{"  "}},
		"refinement_software": {RefinementSoftware: &[]string{""}},
		"author":              {Author: &[]string{" "}},
	}
	for parameter, params := range cases {
		t.Run(parameter, func(t *testing.T) {
			// given: a value of white space only

			// when
			_, err := modelSearchFromParams(params)

			// then
			var paramError *modelSearchParamError
			require.ErrorAs(t, err, &paramError)
			assert.Equal(t, parameter, paramError.parameter)
		})
	}
}

func Test_should_refuse_metadata_filters_and_name_them_when_only_their_switch_is_off(t *testing.T) {
	// given: model search on, metadata filters off.
	server := (&Server{}).WithModelSearch(ModelSearchPolicy{
		FiltersEnabled: true, CountCap: 10, Requests: 10, InternalRequests: 10, Window: time.Minute,
	})
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/v1/models?space_group=P1&author=Fraser%2C+J.S.", nil)

	// when
	server.ListModelsAcrossEntries(recorder, request, ListModelsAcrossEntriesParams{
		SpaceGroup: &[]string{"P1"},
		Author:     &[]string{"Fraser, J.S."},
	})

	// then: refused before the database is read.
	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	errorObject := decodeSingleErrorObject(t, recorder)
	require.NotNil(t, errorObject.Detail)
	assert.Contains(t, *errorObject.Detail, "metadata filters are not enabled")
	assert.Contains(t, *errorObject.Detail, "space_group, author")
}

func Test_should_answer_400_naming_the_metadata_filters_when_a_selection_search_has_them_and_they_are_off(t *testing.T) {
	// given: model search on, metadata filters off
	recorder := httptest.NewRecorder()

	// when
	selectionsTestServer(true).CreateSelection(recorder,
		newSelectionRequest(`{"searches": ["model_type=Ensemble", "altloc_fraction_min=0.1"]}`))

	// then
	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	errorObject := decodeSingleErrorObject(t, recorder)
	require.NotNil(t, errorObject.Detail)
	assert.Contains(t, *errorObject.Detail, "metadata filters are not enabled")
	assert.Contains(t, *errorObject.Detail, "altloc_fraction_min")
	assert.Contains(t, *errorObject.Detail, "search 1")
}
