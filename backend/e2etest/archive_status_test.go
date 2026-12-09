package e2etest

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"github.com/stretchr/testify/suite"

	"dynamic-pdb/backend/internal/httpapi"
	"dynamic-pdb/backend/internal/models"
)

// ArchiveStatusSuite covers archive_status on the entry summaries that lists return: the entry
// list, model search, similar entries and revision groups flag an entry the PDB obsoleted and
// name its successors, as GET /v1/entries/{entry_id} does. It also covers the default exclusion:
// the entry list, model search and new selections leave such entries out unless include_obsolete
// is true or the request names the entry by PDB ID.
type ArchiveStatusSuite struct {
	baseSuite
}

func TestArchiveStatus(t *testing.T) {
	suite.Run(t, new(ArchiveStatusSuite))
}

// obsoletedAtForTest is when the fixture's obsolete entries were obsoleted.
var obsoletedAtForTest = time.Date(2025, 7, 16, 0, 0, 0, 0, time.UTC)

// archiveStatusFixture holds two entries the archive sync marked obsolete, so that every list
// page under test holds several. The first has two successors, one the registry holds and one it
// does not; the second has one the registry holds. A current entry shares their ligand and the
// search token in their titles, and a source entry has a sequence similar to all three.
type archiveStatusFixture struct {
	ownerToken       string
	obsolete         []obsoleteEntryFixture
	successorEntryID string
	successorPDBID   string
	currentEntryID   string
	currentModelID   string
	sourceEntryID    string
	ligand           string
	// searchToken is a word in the titles of the obsolete and current entries only.
	searchToken string
}

// obsoleteEntryFixture is one obsolete entry of the fixture, with the archive status every
// summary of it carries. Its one model is Deposited and carries the entry's PDB ID.
type obsoleteEntryFixture struct {
	entryID           string
	modelID           string
	pdbID             string
	wantArchiveStatus httpapi.EntryArchiveStatus
}

func (s *ArchiveStatusSuite) createFixture() archiveStatusFixture {
	t := s.T()
	fixture := archiveStatusFixture{
		ownerToken:     issueEntryTokenForGitHubIDForTest(t, "archive-status-owner", 9244),
		successorPDBID: unusedPDBIDForTest(t),
		ligand:         randomCompoundIDForTest(),
		searchToken:    "archivestatus" + strings.ReplaceAll(uuid.NewString(), "-", ""),
	}
	fixture.successorEntryID = s.createSuccessor(fixture.ownerToken, fixture.successorPDBID)
	secondSuccessorPDBID := unusedPDBIDForTest(t)
	secondSuccessorEntryID := s.createSuccessor(fixture.ownerToken, secondSuccessorPDBID)
	fixture.obsolete = []obsoleteEntryFixture{
		s.createObsoleteEntry(fixture, "MKTAYIAKQRQISFVKSHFSRQ", []httpapi.EntrySuccessor{
			{PdbId: fixture.successorPDBID, EntryId: &fixture.successorEntryID},
			{PdbId: unusedPDBIDForTest(t)},
		}),
		s.createObsoleteEntry(fixture, "MKTAYIAKQRQISFVKSHFSRA", []httpapi.EntrySuccessor{
			{PdbId: secondSuccessorPDBID, EntryId: &secondSuccessorEntryID},
		}),
	}
	fixture.currentEntryID, fixture.currentModelID = s.createEntryWithSequence(fixture.ownerToken, map[string]any{
		"title": "current " + fixture.searchToken, "ligands": []string{fixture.ligand}, "cofactors": []string{},
	}, map[string]any{}, "MKTAYIAKQRQISFVKSHFSRW")
	fixture.sourceEntryID, _ = s.createEntryWithSequence(fixture.ownerToken, map[string]any{"title": "source"},
		map[string]any{}, "MKTAYIAKQRQISFVKSHFSRY")
	s.storeSimilarities(fixture.sourceEntryID,
		fixture.obsolete[0].entryID, fixture.obsolete[1].entryID, fixture.currentEntryID)
	return fixture
}

// createSuccessor creates an active registry entry for the PDB ID and returns its entry ID.
func (s *ArchiveStatusSuite) createSuccessor(token, pdbID string) string {
	return createAndActivateEntryForTest(s.T(), token, map[string]any{
		"entry": map[string]any{"title": "successor " + pdbID, "external_refs": map[string]string{"pdb": pdbID}},
	}).EntryId
}

// createObsoleteEntry creates an entry with the fixture's ligand and search token and the sequence,
// and marks it obsolete, superseded by the successors. A successor with an EntryId is one the
// registry holds.
func (s *ArchiveStatusSuite) createObsoleteEntry(
	fixture archiveStatusFixture,
	sequence string,
	successors []httpapi.EntrySuccessor,
) obsoleteEntryFixture {
	pdbID := unusedPDBIDForTest(s.T())
	entryID, modelID := s.createEntryWithSequence(fixture.ownerToken, map[string]any{
		"title": "obsolete " + pdbID + " " + fixture.searchToken, "external_refs": map[string]string{"pdb": pdbID},
		"ligands": []string{fixture.ligand}, "cofactors": []string{},
	}, map[string]any{"external_refs": map[string]string{"pdb": pdbID}}, sequence)
	successorPDBIDs := make([]string, 0, len(successors))
	for _, successor := range successors {
		successorPDBIDs = append(successorPDBIDs, successor.PdbId)
	}
	s.markObsolete(entryID, successorPDBIDs...)
	return obsoleteEntryFixture{
		entryID: entryID,
		modelID: modelID,
		pdbID:   pdbID,
		wantArchiveStatus: httpapi.EntryArchiveStatus{
			State:        httpapi.EntryArchiveStatusStateObsolete,
			ObsoletedAt:  &obsoletedAtForTest,
			SupersededBy: successors,
		},
	}
}

// createEntryWithSequence creates an active entry with one active Deposited model whose FASTA file
// holds sequence, and returns the entry and model IDs. modelMetadata adds to the model's metadata.
func (s *ArchiveStatusSuite) createEntryWithSequence(
	token string,
	entry map[string]any,
	modelMetadata map[string]any,
	sequence string,
) (string, string) {
	created := createAndActivateEntryForTest(s.T(), token, map[string]any{"entry": entry})
	metadata := map[string]any{"model_type": "Deposited"}
	maps.Copy(metadata, modelMetadata)
	model := createAndActivateModelForTest(s.T(), token, created.EntryId, map[string]any{
		"model": map[string]any{
			"title":    "model with a sequence",
			"metadata": metadata,
			"artifacts": []map[string]any{
				artifactRequest(uuid.New(), "FASTA", "L2", "fasta", "s3://model/"+uuid.NewString()+".fasta", map[string]any{
					"records": []map[string]any{{"header": "protein", "sequence": sequence}},
				}),
			},
		},
	})
	return created.EntryId, model.ModelId
}

// markObsolete gives the entry's active revision the archive status the archive sync writes when
// RCSB obsoletes the entry. No API sets it.
func (s *ArchiveStatusSuite) markObsolete(entryID string, successorPDBIDs ...string) {
	rawDatabase, err := sqlx.Connect("postgres", rawTestDatabaseDSN)
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.NoError(rawDatabase.Close()) })
	result, err := rawDatabase.Exec(`update entry_revisions
		set metadata = metadata || jsonb_build_object('archive_status', jsonb_build_object(
		    'state', 'obsolete', 'obsoleted_at', $2::text, 'superseded_by', to_jsonb($3::text[])))
		where entry_id = $1 and state = 'active'`,
		entryID, obsoletedAtForTest.Format(time.RFC3339), pq.Array(successorPDBIDs))
	s.Require().NoError(err)
	updated, err := result.RowsAffected()
	s.Require().NoError(err)
	s.Require().Equal(int64(1), updated)
}

// storeSimilarities records the source entry's sequence as similar to each entry's sequence, as
// the similarity job does.
func (s *ArchiveStatusSuite) storeSimilarities(sourceEntryID string, similarEntryIDs ...string) {
	t := s.T()
	now := time.Now().UTC()
	run, err := testDatabase.ProteinSequenceSimilarities.CreateRun(t.Context(), models.ProteinSequenceSimilarityRun{
		ID:         uuid.New(),
		Tool:       "mmseqs2",
		Parameters: map[string]any{},
		State:      models.ProteinSequenceSimilarityRunStateRunning,
		StartedAt:  &now,
		CreatedAt:  now,
	})
	s.Require().NoError(err)
	sourceSequences := getEntryForTest(t, sourceEntryID).ProteinSequences
	s.Require().Len(sourceSequences, 1)
	similarities := make([]models.ProteinSequenceSimilarity, 0, len(similarEntryIDs))
	for _, entryID := range similarEntryIDs {
		sequences := getEntryForTest(t, entryID).ProteinSequences
		s.Require().Len(sequences, 1)
		similarities = append(similarities, models.ProteinSequenceSimilarity{
			RunID:             run.ID,
			SourceSequenceID:  sourceSequences[0].Id,
			SimilarSequenceID: sequences[0].Id,
			Tool:              "mmseqs2",
			Score:             0.9,
			Metadata:          map[string]any{},
		})
	}
	s.Require().NoError(testDatabase.ProteinSequenceSimilarities.Create(t.Context(), similarities))
}

// requireObsoleteEntries checks that the archive statuses a page returned, keyed by entry ID, hold
// each of the fixture's obsolete entries with its archive status.
func (s *ArchiveStatusSuite) requireObsoleteEntries(
	fixture archiveStatusFixture,
	statuses map[string]*httpapi.EntryArchiveStatus,
) {
	for _, obsolete := range fixture.obsolete {
		s.Require().Contains(statuses, obsolete.entryID)
		s.Require().NotNil(statuses[obsolete.entryID], obsolete.entryID)
		s.Equal(obsolete.wantArchiveStatus, normalizedArchiveStatus(*statuses[obsolete.entryID]), obsolete.entryID)
	}
}

func (s *ArchiveStatusSuite) Test_should_return_archive_status_with_registry_successors_when_listing_obsolete_entries() {
	// given
	fixture := s.createFixture()
	query := url.Values{"pdb_id": {fixture.obsolete[0].pdbID, fixture.obsolete[1].pdbID}}

	// when
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	obsoleteResponse := getWithToken(s.T(), "/v1/entries?"+query.Encode(), "")
	obsoletePage := decodeJSONResponse[httpapi.EntryCollectionDocument](s.T(), obsoleteResponse, http.StatusOK)
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	successorResponse := getWithToken(s.T(), "/v1/entries?pdb_id="+url.QueryEscape(fixture.successorPDBID), "")
	successorPage := decodeJSONResponse[httpapi.EntryCollectionDocument](s.T(), successorResponse, http.StatusOK)

	// then
	statuses := map[string]*httpapi.EntryArchiveStatus{}
	for _, item := range obsoletePage.Data {
		statuses[item.Id] = item.Attributes.ArchiveStatus
	}
	s.Require().Len(statuses, 2)
	s.requireObsoleteEntries(fixture, statuses)
	s.Require().Len(successorPage.Data, 1)
	s.Equal(fixture.successorEntryID, successorPage.Data[0].Id)
	s.Nil(successorPage.Data[0].Attributes.ArchiveStatus, "a current entry has no archive status")
}

func (s *ArchiveStatusSuite) Test_should_return_archive_status_on_entries_of_model_search_results_when_entries_are_obsolete() {
	// given
	fixture := s.createFixture()

	// when
	pages := walkModelSearchForTest(s.T(), "/v1/models?include_obsolete=true&ligand_or_cofactor="+fixture.ligand)

	// then
	statuses := map[string]*httpapi.EntryArchiveStatus{}
	for _, result := range modelSearchResultsByIDForTest(pages) {
		s.Require().NotNil(result.Entry)
		statuses[result.Entry.Id] = result.Entry.ArchiveStatus
	}
	s.Require().Len(statuses, 3)
	s.requireObsoleteEntries(fixture, statuses)
	s.Require().Contains(statuses, fixture.currentEntryID)
	s.Nil(statuses[fixture.currentEntryID], "a current entry has no archive status")
}

func (s *ArchiveStatusSuite) Test_should_return_archive_status_on_similar_entries_when_similar_entries_are_obsolete() {
	// given
	fixture := s.createFixture()

	// when
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := getWithToken(s.T(), "/v1/entries/"+fixture.sourceEntryID+"/similar-entries", "")
	page := decodeJSONResponse[httpapi.SimilarEntryCollectionDocument](s.T(), response, http.StatusOK)

	// then
	statuses := map[string]*httpapi.EntryArchiveStatus{}
	for _, item := range page.Data {
		statuses[item.Id] = item.Attributes.Entry.ArchiveStatus
	}
	s.Require().Len(statuses, 3)
	s.requireObsoleteEntries(fixture, statuses)
	s.Require().Contains(statuses, fixture.currentEntryID)
	s.Nil(statuses[fixture.currentEntryID], "a current entry has no archive status")
}

func (s *ArchiveStatusSuite) Test_should_return_archive_status_on_revision_groups_when_entries_are_obsolete() {
	// given
	fixture := s.createFixture()
	ownerID := tokenUserIDForTest(s.T(), fixture.ownerToken)
	groupedEntryIDs := []string{fixture.obsolete[0].entryID, fixture.obsolete[1].entryID, fixture.currentEntryID}
	for _, entryID := range groupedEntryIDs {
		createModelForTest(s.T(), fixture.ownerToken, entryID, map[string]any{
			"model": map[string]any{"title": "in-review model", "metadata": map[string]any{"model_type": "Deposited"}},
		})
	}

	// when
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := getWithToken(s.T(),
		fmt.Sprintf("/v1/users/%s/entries/revisions?state=in_review", ownerID), fixture.ownerToken)
	groups := decodeEntryRevisionGroupsForTest(s.T(), response)

	// then
	statuses := map[string]*httpapi.EntryArchiveStatus{}
	for _, entryID := range groupedEntryIDs {
		group := entryRevisionGroupByEntryID(groups, entryID)
		s.Require().NotNil(group, entryID)
		statuses[entryID] = group.Entry.ArchiveStatus
	}
	s.requireObsoleteEntries(fixture, statuses)
	s.Nil(statuses[fixture.currentEntryID], "a current entry has no archive status")
}

func (s *ArchiveStatusSuite) Test_should_leave_obsolete_entries_out_of_the_entry_list_unless_asked_when_listing_entries() {
	// given
	fixture := s.createFixture()

	// when
	defaultPages := walkEntryPagesByLinksForTest(s.T(), "/v1/entries?limit=1&query="+fixture.searchToken)
	includedPages := walkEntryPagesByLinksForTest(s.T(),
		"/v1/entries?limit=1&include_obsolete=true&query="+fixture.searchToken)

	// then
	s.Equal([]string{fixture.currentEntryID}, entryIDsOfPagesForTest(defaultPages))
	included := entryIDsOfPagesForTest(includedPages)
	s.Len(includedPages, 3, "one entry a page, the obsolete ones included")
	s.ElementsMatch([]string{fixture.currentEntryID, fixture.obsolete[0].entryID, fixture.obsolete[1].entryID}, included)
}

func (s *ArchiveStatusSuite) Test_should_find_obsolete_entry_with_its_status_when_query_is_its_pdb_id() {
	// given
	fixture := s.createFixture()
	obsolete := fixture.obsolete[0]

	// when
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := getWithToken(s.T(), "/v1/entries?query="+strings.ToLower(obsolete.pdbID), "")
	page := decodeJSONResponse[httpapi.EntryCollectionDocument](s.T(), response, http.StatusOK)

	// then
	s.Require().Len(page.Data, 1)
	s.Equal(obsolete.entryID, page.Data[0].Id)
	s.Require().NotNil(page.Data[0].Attributes.ArchiveStatus)
	s.Equal(obsolete.wantArchiveStatus, normalizedArchiveStatus(*page.Data[0].Attributes.ArchiveStatus))
}

func (s *ArchiveStatusSuite) Test_should_leave_obsolete_models_out_of_model_search_and_its_total_unless_asked_when_searching() {
	// given
	fixture := s.createFixture()
	search := "/v1/models?limit=1&ligand_or_cofactor=" + fixture.ligand

	// when
	defaultPages := walkModelSearchForTest(s.T(), search)
	includedPages := walkModelSearchForTest(s.T(), search+"&include_obsolete=true")

	// then
	s.Equal([]string{fixture.currentModelID}, slices.Collect(maps.Keys(modelSearchResultsByIDForTest(defaultPages))))
	s.Require().NotNil(defaultPages[0].Meta.Total)
	s.Equal(1, defaultPages[0].Meta.Total.Count)
	s.ElementsMatch([]string{fixture.currentModelID, fixture.obsolete[0].modelID, fixture.obsolete[1].modelID},
		slices.Collect(maps.Keys(modelSearchResultsByIDForTest(includedPages))))
	s.Require().NotNil(includedPages[0].Meta.Total)
	s.Equal(3, includedPages[0].Meta.Total.Count)
	s.Len(includedPages, 3, "one model a page, the obsolete ones included")
}

func (s *ArchiveStatusSuite) Test_should_find_model_of_obsolete_entry_when_search_names_its_pdb_id() {
	// given
	fixture := s.createFixture()
	obsolete := fixture.obsolete[1]

	// when
	pages := walkModelSearchForTest(s.T(), "/v1/models?pdb_id="+strings.ToLower(obsolete.pdbID))

	// then
	results := modelSearchResultsByIDForTest(pages)
	s.Require().Len(results, 1)
	s.Require().Contains(results, obsolete.modelID)
	s.Require().NotNil(results[obsolete.modelID].Entry)
	s.Require().NotNil(results[obsolete.modelID].Entry.ArchiveStatus)
	s.Equal(obsolete.wantArchiveStatus, normalizedArchiveStatus(*results[obsolete.modelID].Entry.ArchiveStatus))
}

func (s *ArchiveStatusSuite) Test_should_hold_obsolete_models_only_when_asked_or_named_when_a_selection_is_saved() {
	// given
	fixture := s.createFixture()
	search := "ligand_or_cofactor=" + fixture.ligand

	// when
	byDefault := saveSelectionForTest(s.T(), map[string]any{"searches": []string{search}})
	included := saveSelectionForTest(s.T(), map[string]any{"searches": []string{search + "&include_obsolete=true"}})
	named := saveSelectionForTest(s.T(), map[string]any{"model_ids": []string{fixture.obsolete[0].modelID}})

	// then
	s.Equal(1, byDefault.Data.Attributes.ModelCount)
	defaultModels, _ := selectionModelsForTest(s.T(), byDefault.Data.Id, 10)
	s.Require().Len(defaultModels, 1)
	s.Equal(fixture.currentModelID, defaultModels[0].ModelId)
	s.Equal(3, included.Data.Attributes.ModelCount)
	s.Equal([]string{"include_obsolete=true&" + search}, included.Data.Attributes.Request.Searches)
	s.Equal(1, named.Data.Attributes.ModelCount, "a model named by ID is held although its entry is obsolete")
}

// entryIDsOfPagesForTest returns the entry IDs of the pages, in page order.
func entryIDsOfPagesForTest(pages []httpapi.EntryCollectionDocument) []string {
	ids := make([]string, 0)
	for _, page := range pages {
		for _, item := range page.Data {
			ids = append(ids, item.Id)
		}
	}
	return ids
}

// normalizedArchiveStatus returns status with its obsoleted_at in UTC, so it compares with a
// time.Date value.
func normalizedArchiveStatus(status httpapi.EntryArchiveStatus) httpapi.EntryArchiveStatus {
	if status.ObsoletedAt != nil {
		status.ObsoletedAt = new(status.ObsoletedAt.UTC())
	}
	return status
}
