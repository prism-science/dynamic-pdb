package e2etest

import (
	"context"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"dynamic-pdb/backend/internal/httpapi"
	"dynamic-pdb/backend/internal/models"
)

// ModelSearchSuite covers the search filters of GET /v1/models on a server that has them on.
// The e2e database is shared, so each test checks the records it made, not whole result lists.
type ModelSearchSuite struct {
	baseSuite
}

func TestModelSearch(t *testing.T) {
	suite.Run(t, new(ModelSearchSuite))
}

func getModelSearchPageForTest(t *testing.T, path string, token string) httpapi.ModelSearchCollectionDocument {
	t.Helper()
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := jsonRequestToServerWithToken(t, modelSearchServer.URL, http.MethodGet, path, nil, token)
	return decodeJSONResponse[httpapi.ModelSearchCollectionDocument](t, response, http.StatusOK)
}

// walkModelSearchForTest follows links.next from firstPath as an anonymous caller and returns
// every page.
func walkModelSearchForTest(t *testing.T, firstPath string) []httpapi.ModelSearchCollectionDocument {
	t.Helper()
	return walkModelSearchWithTokenForTest(t, firstPath, "")
}

// walkModelSearchWithTokenForTest follows links.next from firstPath as the token's user and
// returns every page.
func walkModelSearchWithTokenForTest(t *testing.T, firstPath string, token string) []httpapi.ModelSearchCollectionDocument {
	t.Helper()
	pages := make([]httpapi.ModelSearchCollectionDocument, 0)
	path := firstPath
	for range 50 {
		page := getModelSearchPageForTest(t, path, token)
		pages = append(pages, page)
		if page.Links == nil {
			return pages
		}
		path = pathFromNextLinkForTest(t, page.Links.Next)
	}
	require.FailNow(t, "model search did not reach its last page")
	return nil
}

func modelSearchResultsByIDForTest(pages []httpapi.ModelSearchCollectionDocument) map[string]httpapi.ModelSearchAttributes {
	results := make(map[string]httpapi.ModelSearchAttributes)
	for _, page := range pages {
		for _, item := range page.Data {
			results[item.Id] = item.Attributes
		}
	}
	return results
}

func (s *ModelSearchSuite) createEntryWithModelsForTest(token string, entry map[string]any, modelCount int) []string {
	created := createAndActivateEntryForTest(s.T(), token, map[string]any{"entry": entry})
	modelIDs := make([]string, 0, modelCount)
	for range modelCount {
		model := createAndActivateModelForTest(s.T(), token, created.EntryId, map[string]any{
			"model": map[string]any{"title": "search model", "metadata": map[string]any{"model_type": "Deposited"}},
		})
		modelIDs = append(modelIDs, model.ModelId)
	}
	return modelIDs
}

// Example 2 of the researchers' request, without its chain part (S2): models whose entry lists
// ADP in Ligands or Cofactors, each with the entry's related raw datasets.
func (s *ModelSearchSuite) Test_should_return_models_of_entries_listing_adp_with_related_datasets_when_searched_by_ligand_or_cofactor() {
	// given
	token := issueEntryTokenForGitHubIDForTest(s.T(), "model-search-adp-owner", 8811)
	inLigands := s.createEntryWithModelsForTest(token, map[string]any{
		"title": "ADP in ligands", "ligands": []string{"ADP", "MG"}, "cofactors": []string{},
		"related_datasets": []map[string]any{
			sbgridDatasetForTest("10.15785/SBGRID/1303"),
			{
				"accession": "EMPIAR-10028", "landing_url": "https://www.ebi.ac.uk/empiar/EMPIAR-10028/",
				"data_type": "EM raw micrographs", "repository": "EMPIAR",
			},
		},
	}, 2)
	inCofactors := s.createEntryWithModelsForTest(token, map[string]any{
		"title": "ADP in cofactors", "ligands": []string{}, "cofactors": []string{"ADP"},
	}, 1)
	otherCompound := s.createEntryWithModelsForTest(token, map[string]any{
		"title": "ATP only", "ligands": []string{"ATP"}, "cofactors": []string{},
	}, 1)
	unknownLists := s.createEntryWithModelsForTest(token, map[string]any{"title": "lists unknown"}, 1)

	// when
	pages := walkModelSearchForTest(s.T(), "/v1/models?ligand_or_cofactor=ADP&limit=2")

	// then
	results := modelSearchResultsByIDForTest(pages)
	for _, modelID := range slices.Concat(inLigands, inCofactors) {
		s.Contains(results, modelID)
	}
	for _, modelID := range slices.Concat(otherCompound, unknownLists) {
		s.NotContains(results, modelID)
	}
	withDatasets := results[inLigands[0]]
	s.Require().NotNil(withDatasets.Entry)
	s.Require().NotNil(withDatasets.Entry.RelatedDatasets)
	datasets := *withDatasets.Entry.RelatedDatasets
	s.Require().Len(datasets, 2)
	s.Equal(new("10.15785/SBGRID/1303"), datasets[0].Doi)
	s.Nil(datasets[1].Doi)
	s.Equal(new("EMPIAR-10028"), datasets[1].Accession)
	s.Equal(new("https://www.ebi.ac.uk/empiar/EMPIAR-10028/"), datasets[1].LandingUrl)
	s.Equal(new(1), withDatasets.Entry.RevisionNumber)
	s.Equal(new(1), withDatasets.RevisionNumber)
	s.Require().NotNil(withDatasets.FlaggedForReview)
	s.False(*withDatasets.FlaggedForReview)
	s.Nil(withDatasets.ReviewFlags, "an anonymous caller does not get the flags")
	s.Require().NotNil(pages[0].Meta)
	s.Require().NotNil(pages[0].Meta.Total)
	s.True(pages[0].Meta.Total.Exact)
	s.GreaterOrEqual(pages[0].Meta.Total.Count, 3)
	s.Require().Greater(len(pages), 1)
	for _, page := range pages[1:] {
		if page.Meta != nil {
			s.Nil(page.Meta.Total, "only the first page counts the result")
		}
	}
	s.Equal(pages[0].Meta.Total.Count, len(results))
}

func (s *ModelSearchSuite) Test_should_keep_every_filter_in_next_link_when_search_has_more_pages() {
	// given
	token := issueEntryTokenForGitHubIDForTest(s.T(), "model-search-links-owner", 8812)
	s.createEntryWithModelsForTest(token, map[string]any{
		"title": "linked pages", "ligands": []string{"GTP"}, "cofactors": []string{},
	}, 3)

	// when
	page := getModelSearchPageForTest(s.T(), "/v1/models?ligand_or_cofactor=GTP&model_type=Deposited&limit=1", "")

	// then
	s.Require().NotNil(page.Links)
	next, err := url.Parse(page.Links.Next)
	s.Require().NoError(err)
	s.Equal("GTP", next.Query().Get("ligand_or_cofactor"))
	s.Equal("Deposited", next.Query().Get("model_type"))
	s.NotEmpty(next.Query().Get("cursor"))
}

func (s *ModelSearchSuite) Test_should_list_an_open_review_flag_to_a_reviewer_when_the_flagged_record_is_searched() {
	// given
	token := issueEntryTokenForGitHubIDForTest(s.T(), "model-search-flag-owner", 8813)
	reviewerToken := issueReviewerTokenForTest(s.T(), "model-search-flag-reviewer", 8818)
	created := createAndActivateEntryForTest(s.T(), token, map[string]any{"entry": map[string]any{"title": "flagged entry"}})
	model := createAndActivateModelForTest(s.T(), token, created.EntryId, map[string]any{
		"model": map[string]any{"title": "flagged model", "metadata": map[string]any{"model_type": "Deposited"}},
	})
	s.Require().NoError(testDatabase.MigrationReviews.Open(context.Background(), models.MigrationReview{
		ObjectType: "entry", ObjectID: created.EntryId, Issue: "sync_validation_failed", Details: map[string]any{},
	}))

	// when
	pages := walkModelSearchWithTokenForTest(s.T(), "/v1/models?flagged=true&model_type=Deposited&limit=100", reviewerToken)

	// then
	results := modelSearchResultsByIDForTest(pages)
	s.Require().Contains(results, model.ModelId)
	s.Require().NotNil(results[model.ModelId].FlaggedForReview)
	s.True(*results[model.ModelId].FlaggedForReview)
	flags := results[model.ModelId].ReviewFlags
	s.Require().NotNil(flags)
	s.Require().Len(*flags, 1)
	s.Equal("entry", (*flags)[0].ObjectType)
	s.Equal(created.EntryId, (*flags)[0].ObjectId)
	s.Equal("sync_validation_failed", (*flags)[0].Issue)
}

func (s *ModelSearchSuite) Test_should_refuse_filters_and_answer_as_before_when_model_search_is_off() {
	// given
	filtered := "/v1/models?ligand_or_cofactor=ADP"

	// when
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	refused := decodeJSONResponse[httpapi.Error](s.T(), getWithToken(s.T(), filtered, ""), http.StatusBadRequest)
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	unfiltered := decodeJSONResponse[httpapi.ModelSearchCollectionDocument](s.T(), getWithToken(s.T(), "/v1/models?limit=1", ""), http.StatusOK)

	// then
	s.Require().Len(refused.Errors, 1)
	s.Require().NotNil(refused.Errors[0].Detail)
	s.Contains(*refused.Errors[0].Detail, "ligand_or_cofactor")
	if unfiltered.Meta != nil {
		s.Nil(unfiltered.Meta.Total)
	}
	for _, item := range unfiltered.Data {
		s.Nil(item.Attributes.Entry)
		s.Nil(item.Attributes.FlaggedForReview)
		s.Nil(item.Attributes.ReviewFlags)
	}
}

func (s *ModelSearchSuite) Test_should_answer_400_naming_the_parameter_when_a_filter_value_is_unknown() {
	// given
	path := "/v1/models?model_type=Hologram"

	// when
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := jsonRequestToServerWithToken(s.T(), modelSearchServer.URL, http.MethodGet, path, nil, "")
	refused := decodeJSONResponse[httpapi.Error](s.T(), response, http.StatusBadRequest)

	// then
	s.Require().Len(refused.Errors, 1)
	s.Require().NotNil(refused.Errors[0].Detail)
	s.Contains(*refused.Errors[0].Detail, "model_type")
}

func randomCompoundIDForTest() string {
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	code := []byte("Z")
	for range 4 {
		code = append(code, letters[rand.IntN(len(letters))])
	}
	return string(code)
}

func (s *ModelSearchSuite) Test_should_page_through_every_match_once_when_a_search_has_few_matches() {
	// given
	token := issueEntryTokenForGitHubIDForTest(s.T(), "model-search-few-owner", 8814)
	compound := randomCompoundIDForTest()
	created := s.createEntryWithModelsForTest(token, map[string]any{
		"title": "few matches", "ligands": []string{compound}, "cofactors": []string{},
	}, 3)

	// when
	pages := walkModelSearchForTest(s.T(), "/v1/models?cursor=&limit=1&ligand_or_cofactor="+compound)

	// then
	walked := make([]string, 0)
	for _, page := range pages {
		for _, item := range page.Data {
			walked = append(walked, item.Id)
		}
	}
	s.Equal(created, walked)
	s.Require().NotNil(pages[0].Meta)
	s.Require().NotNil(pages[0].Meta.Total, "an empty cursor is the first page")
	s.Equal(httpapi.ModelSearchTotal{Count: 3, Exact: true}, *pages[0].Meta.Total)
}

// createEntryWithRelatedDatasetsForTest creates and activates an entry through the server that
// accepts relation and link_evidence, then adds models through testServer.
func (s *ModelSearchSuite) createEntryWithRelatedDatasetsForTest(
	token string, entry map[string]any, modelCount int,
) []string {
	s.T().Helper()
	entry["method"] = "X-ray crystallography"
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := jsonRequestToServerWithToken(
		s.T(), relatedDatasetRelationServer.URL, http.MethodPost, "/v1/entries", map[string]any{"entry": entry}, token,
	)
	created := decodeJSONResponse[httpapi.CreateEntryRevisionDocument](s.T(), response, http.StatusCreated)
	activateEntryRevisionForTest(s.T(), created.Data.Attributes)
	modelIDs := make([]string, 0, modelCount)
	for range modelCount {
		model := createAndActivateModelForTest(s.T(), token, created.Data.Attributes.EntryId, map[string]any{
			"model": map[string]any{"title": "search model", "metadata": map[string]any{"model_type": "Deposited"}},
		})
		modelIDs = append(modelIDs, model.ModelId)
	}
	return modelIDs
}

func (s *ModelSearchSuite) Test_should_find_models_by_whether_their_entry_lists_related_datasets_and_by_relation() {
	// given: three entries sharing a ligand no other test uses
	token := issueEntryTokenForGitHubIDForTest(s.T(), "model-search-related-owner", 8812)
	ligand := randomCompoundIDForTest()
	similar := s.createEntryWithRelatedDatasetsForTest(token, map[string]any{
		"title": "similar crystals", "ligands": []string{ligand},
		"related_datasets": []map[string]any{{
			"doi": "10.15785/SBGRID/1301", "data_type": "diffraction image data",
			"relation": "similar_sample", "link_evidence": "repository_text",
		}},
	}, 1)
	sourceAndUnstated := s.createEntryWithRelatedDatasetsForTest(token, map[string]any{
		"title": "source data and an unstated dataset", "ligands": []string{ligand},
		"related_datasets": []map[string]any{
			{
				"doi": "10.15785/SBGRID/1302", "data_type": "diffraction image data",
				"relation": "source_data", "link_evidence": "pdb_record",
			},
			{"doi": "10.15785/SBGRID/1303", "data_type": "diffraction image data"},
		},
	}, 1)
	none := s.createEntryWithModelsForTest(token, map[string]any{"title": "no related data", "ligands": []string{ligand}}, 1)
	base := "/v1/models?ligand_or_cofactor=" + ligand

	// when
	found := func(query string) map[string]httpapi.ModelSearchAttributes {
		return modelSearchResultsByIDForTest(walkModelSearchForTest(s.T(), base+query))
	}
	withAny, withNone := found("&has_related_datasets=true"), found("&has_related_datasets=false")
	similarOnly := found("&related_dataset_relation=similar_sample")
	unstatedOnly := found("&related_dataset_relation=unstated")
	sourceOrSimilar := found("&related_dataset_relation=source_data&related_dataset_relation=similar_sample")

	// then
	s.ElementsMatch([]string{similar[0], sourceAndUnstated[0]}, keysForTest(withAny))
	s.ElementsMatch([]string{none[0]}, keysForTest(withNone))
	s.ElementsMatch([]string{similar[0]}, keysForTest(similarOnly))
	s.ElementsMatch([]string{sourceAndUnstated[0]}, keysForTest(unstatedOnly))
	s.ElementsMatch([]string{similar[0], sourceAndUnstated[0]}, keysForTest(sourceOrSimilar))
}

func (s *ModelSearchSuite) Test_should_answer_400_naming_the_parameter_when_a_related_dataset_filter_is_wrong() {
	for _, path := range []string{
		"/v1/models?related_dataset_relation=sibling",
		"/v1/models?has_related_datasets=maybe",
	} {
		// when
		//nolint:bodyclose // decodeJSONResponse closes the response body.
		response := jsonRequestToServerWithToken(s.T(), modelSearchServer.URL, http.MethodGet, path, nil, "")
		refused := decodeJSONResponse[httpapi.Error](s.T(), response, http.StatusBadRequest)

		// then
		s.Require().NotEmpty(refused.Errors, path)
		s.Require().NotNil(refused.Errors[0].Detail, path)
		s.Contains(*refused.Errors[0].Detail, "related_dataset", path)
	}
}

func (s *ModelSearchSuite) Test_should_find_models_by_space_group_crystal_conditions_and_author() {
	// given: two entries sharing a ligand no other test uses
	token := issueEntryTokenForGitHubIDForTest(s.T(), "model-search-metadata-owner", 8813)
	ligand := randomCompoundIDForTest()
	cryo := s.createEntryWithModelsForTest(token, map[string]any{
		"title": "cryogenic collection", "ligands": []string{ligand}, "space_group": "P 21 21 21",
		"crystallography": map[string]any{"crystals": []map[string]any{{
			"id": "1", "growth": map[string]any{"ph": 6.5},
			"diffractions": []map[string]any{{"id": "1", "temperature_kelvin": 100.0}},
		}}},
	}, 1)
	roomTemperature := createAndActivateEntryForTest(s.T(), token, map[string]any{"entry": map[string]any{
		"title": "room temperature collection", "ligands": []string{ligand}, "space_group": "C 1 2 1",
		"crystallography": map[string]any{"crystals": []map[string]any{{
			"id": "1", "growth": map[string]any{"ph": 8.0},
			"diffractions": []map[string]any{{"id": "1", "temperature_kelvin": 293.0}},
		}}},
	}})
	authored := createAndActivateModelForTest(s.T(), token, roomTemperature.EntryId, map[string]any{
		"model": map[string]any{"title": "search model", "metadata": map[string]any{
			"model_type": "Deposited", "authors": []string{"Fraser, J.S."},
		}},
	})
	base := "/v1/models?ligand_or_cofactor=" + ligand

	// when
	found := func(query string) []string {
		return keysForTest(modelSearchResultsByIDForTest(walkModelSearchForTest(s.T(), base+query)))
	}
	bySpaceGroup := found("&space_group=p212121")
	byTemperature := found("&collection_temperature_min=273&collection_temperature_max=300")
	byGrowthPH := found("&growth_ph_max=7")
	byAuthor := found("&author=" + url.QueryEscape("fraser, j.s."))
	byEither := found("&space_group=P212121&space_group=C121")

	// then
	s.ElementsMatch([]string{cryo[0]}, bySpaceGroup)
	s.ElementsMatch([]string{authored.ModelId}, byTemperature)
	s.ElementsMatch([]string{cryo[0]}, byGrowthPH)
	s.ElementsMatch([]string{authored.ModelId}, byAuthor)
	s.ElementsMatch([]string{cryo[0], authored.ModelId}, byEither)
}

func (s *ModelSearchSuite) Test_should_answer_400_naming_the_parameter_when_a_metadata_filter_is_wrong() {
	for parameter, path := range map[string]string{
		"collection_temperature_min": "/v1/models?collection_temperature_min=cold",
		"growth_ph_min":              "/v1/models?growth_ph_min=9&growth_ph_max=4",
		"altloc_fraction_max":        "/v1/models?altloc_fraction_max=half",
		"space_group":                "/v1/models?space_group=",
	} {
		// when
		//nolint:bodyclose // decodeJSONResponse closes the response body.
		response := jsonRequestToServerWithToken(s.T(), modelSearchServer.URL, http.MethodGet, path, nil, "")
		refused := decodeJSONResponse[httpapi.Error](s.T(), response, http.StatusBadRequest)

		// then
		s.Require().NotEmpty(refused.Errors, path)
		s.Require().NotNil(refused.Errors[0].Detail, path)
		s.Contains(*refused.Errors[0].Detail, parameter, path)
	}
}

func (s *ModelSearchSuite) Test_should_find_models_by_the_archive_annotations_of_their_entry() {
	// given: two entries sharing a ligand no other test uses, annotated as the archive sync does
	ctx := context.Background()
	token := issueEntryTokenForGitHubIDForTest(s.T(), "model-search-annotations-owner", 8814)
	ligand := randomCompoundIDForTest()
	modelIDs := make(map[string]string)
	for name, annotations := range map[string]models.EntryArchiveAnnotations{
		"hydrolase": {
			ReleaseDate: new("2020-02-05"), Classification: new("HYDROLASE"), MolecularWeightKDa: new(33.8),
			PolymerEntityTypes: new("Protein (only)"), OligomericState: new("Homo 2-mer"),
		},
		"transport": {
			ReleaseDate: new("1984-07-17"), Classification: new("OXYGEN TRANSPORT"), MolecularWeightKDa: new(64.74),
			PolymerEntityTypes: new("Protein (only)"), OligomericState: new("Hetero 4-mer"),
		},
	} {
		entry := createAndActivateEntryForTest(s.T(), token, map[string]any{"entry": map[string]any{
			"title": name + " entry", "ligands": []string{ligand},
		}})
		s.Require().NoError(testDatabase.Entries.SetArchiveAnnotations(ctx, entry.RevisionId, annotations))
		model := createAndActivateModelForTest(s.T(), token, entry.EntryId, map[string]any{
			"model": map[string]any{"title": "search model", "metadata": map[string]any{"model_type": "Deposited"}},
		})
		modelIDs[name] = model.ModelId
	}
	base := "/v1/models?ligand_or_cofactor=" + ligand

	// when
	found := func(query string) []string {
		return keysForTest(modelSearchResultsByIDForTest(walkModelSearchForTest(s.T(), base+query)))
	}
	byReleaseDate := found("&release_date_min=2000-01-01&release_date_max=2020-02-05")
	byClassification := found("&classification=" + url.QueryEscape("oxygen transport"))
	byOligomericState := found("&oligomeric_state=" + url.QueryEscape("Homo 2-mer"))
	byWeight := found("&molecular_weight_min=50")
	byPolymerTypes := found("&polymer_entity_types=" + url.QueryEscape("Protein (only)"))
	byTaxon := found("&taxon_id=9606")

	// then
	s.ElementsMatch([]string{modelIDs["hydrolase"]}, byReleaseDate)
	s.ElementsMatch([]string{modelIDs["transport"]}, byClassification)
	s.ElementsMatch([]string{modelIDs["hydrolase"]}, byOligomericState)
	s.ElementsMatch([]string{modelIDs["transport"]}, byWeight)
	s.ElementsMatch([]string{modelIDs["hydrolase"], modelIDs["transport"]}, byPolymerTypes)
	s.Empty(byTaxon)
}

func (s *ModelSearchSuite) Test_should_answer_400_naming_the_parameter_when_an_archive_annotation_filter_is_wrong() {
	for parameter, path := range map[string]string{
		"release_date_min":     "/v1/models?release_date_min=yesterday",
		"release_date_max":     "/v1/models?release_date_max=2021-02-30",
		"molecular_weight_min": "/v1/models?molecular_weight_min=90&molecular_weight_max=10",
		"taxon_id":             "/v1/models?taxon_id=human",
		"enzyme_class":         "/v1/models?enzyme_class=hydrolase",
		"pfam":                 "/v1/models?pfam=",
	} {
		// when
		//nolint:bodyclose // decodeJSONResponse closes the response body.
		response := jsonRequestToServerWithToken(s.T(), modelSearchServer.URL, http.MethodGet, path, nil, "")
		refused := decodeJSONResponse[httpapi.Error](s.T(), response, http.StatusBadRequest)

		// then
		s.Require().NotEmpty(refused.Errors, path)
		s.Require().NotNil(refused.Errors[0].Detail, path)
		s.Contains(*refused.Errors[0].Detail, parameter, path)
	}
}

func keysForTest(results map[string]httpapi.ModelSearchAttributes) []string {
	keys := make([]string, 0, len(results))
	for key := range results {
		keys = append(keys, key)
	}
	return keys
}
