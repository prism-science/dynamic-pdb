package e2etest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"dynamic-pdb/backend/internal/auth"
	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/httpapi"
	"dynamic-pdb/backend/internal/integrations/github"
	"dynamic-pdb/backend/internal/models"
)

type EntriesSuite struct {
	baseSuite
}

func TestEntries(t *testing.T) {
	suite.Run(t, new(EntriesSuite))
}

func (s *EntriesSuite) Test_should_publish_entry_and_model_through_independent_revisions() {
	// given
	ownerToken := issueEntryTokenForGitHubIDForTest(s.T(), "independent-revision-owner", 8101)
	ownerID := tokenUserIDForTest(s.T(), ownerToken)
	entryArtifactID := uuid.New()
	modelArtifactID := uuid.New()
	metricID := uuid.New()
	runID := uuid.New()

	// when
	entry := createEntryForTest(s.T(), ownerToken, map[string]any{
		"entry": map[string]any{
			"title": "independent entry",
			"artifacts": []map[string]any{
				artifactRequest(entryArtifactID, "entry FASTA", "L0", "fasta", "s3://entry/sequence.fasta", map[string]any{
					"records": []map[string]any{{"header": "entry", "sequence": "MACDEFGHIK"}},
				}),
			},
		},
		"model_operations": []map[string]any{{
			"op": "add",
			"data": map[string]any{
				"title": "independent model", "primary_artifact_id": modelArtifactID,
				"metadata": map[string]any{
					"model_type": "Multiconformer",
					"residue_data": []map[string]any{{
						"label_asym_id": "A", "label_seq_id": 1, "label_comp_id": "MET", "rscc": 0.97,
					}},
				},
				"artifacts": []map[string]any{
					artifactRequest(modelArtifactID, "model coordinates", "L2", "cif", "s3://model/model.cif", nil),
				},
				"metrics": []map[string]any{{"id": metricID, "key": "r_free", "value": 0.21, "run_id": runID}},
				"runs": []map[string]any{{
					"id": runID, "name": "refinement", "software_name": "PHENIX", "software_version": "1.21",
					"artifacts": []map[string]any{
						{"artifact_id": entryArtifactID, "direction": "input"},
						{"artifact_id": modelArtifactID, "direction": "output"},
					},
				}},
			},
		}},
	})

	// then
	s.Regexp(`^dpdb_[0-9a-z]{8}$`, entry.EntryId)
	s.Require().Len(entry.ModelResults, 1)
	createdModel := entry.ModelResults[0]
	s.Equal(httpapi.ModelOperationResultOpAdd, createdModel.Op)
	s.Equal(entry.EntryId+"_m_001", createdModel.ModelId)
	entryID := entry.EntryId
	modelID := createdModel.ModelId
	activateEntryRevisionForTest(s.T(), entry)
	publicModelBeforeActivation := getWithToken(s.T(), fmt.Sprintf("/v1/entries/%s/models/%s", entryID, modelID), "")
	s.Equal(http.StatusNotFound, publicModelBeforeActivation.StatusCode)
	s.Require().NoError(publicModelBeforeActivation.Body.Close())

	userModelPath := fmt.Sprintf(
		"/v1/users/%s/entries/%s/models/%s/revisions/%s",
		ownerID, entryID, modelID, createdModel.ModelRevisionId,
	)
	submitted := getModelRevisionForTest(s.T(), userModelPath, ownerToken)
	s.Equal(httpapi.RevisionStateInReview, submitted.State)
	s.Equal(httpapi.ModelStateActive, submitted.ModelState)
	s.Equal([]httpapi.ResidueData{{
		LabelAsymId: "A", LabelSeqId: 1, LabelCompId: new("MET"), Rscc: new(0.97),
	}}, submitted.ResidueData)

	adminModelPath := fmt.Sprintf(
		"/v1/entries/%s/models/%s/revisions/%s",
		entryID, modelID, createdModel.ModelRevisionId,
	)
	active := updateModelRevisionStateForTest(s.T(), adminModelPath, adminToken, "active")
	s.Equal(httpapi.RevisionStateActive, active.State)
	s.Equal(httpapi.ModelStateActive, active.ModelState)

	publicEntry := getEntryForTest(s.T(), entryID)
	s.Equal(ownerID, publicEntry.CreatedBy)
	s.Require().Len(publicEntry.ProteinSequences, 1)
	s.Equal(entryArtifactID, publicEntry.ProteinSequences[0].SourceArtifactId)
	model := getModelForTest(s.T(), entryID, modelID)
	s.Equal("independent model", stringValue(model.Title))
	s.Require().NotNil(metricByKey(model.Metrics, "r_free"))
	s.Require().NotNil(model.ResidueData)
	s.Equal(submitted.ResidueData, *model.ResidueData)
	s.NotContains(model.Metadata, "residue_data")
	listedModels := listEntryModelsForTest(s.T(), entryID)
	s.Require().Len(listedModels, 1)
	s.Nil(listedModels[0].ResidueData, "model lists must not carry residue_data")

	//nolint:bodyclose // decodeJSONResponse closes the response body.
	artifactsResponse := getWithToken(
		s.T(), fmt.Sprintf("/v1/entries/%s/models/%s/artifacts", entryID, modelID), "",
	)
	artifacts := decodeModelArtifactCollectionForTest(s.T(), artifactsResponse)
	s.Require().NotNil(artifactByID(artifacts.Items, modelArtifactID))
	s.Require().NotNil(runByID(artifacts.Runs, runID))
	s.True(runArtifactLinkExists(artifacts.Relations, runID, entryArtifactID, httpapi.Input))
	s.True(runArtifactLinkExists(artifacts.Relations, runID, modelArtifactID, httpapi.Output))
}

func (s *EntriesSuite) Test_should_embed_polymer_entities_in_entry_response() {
	// given
	ctx := context.Background()
	ownerToken := issueEntryTokenForGitHubIDForTest(s.T(), "polymer-entity-owner", 8114)
	entryArtifactID := uuid.New()
	entry := createAndActivateEntryForTest(s.T(), ownerToken, map[string]any{
		"entry": map[string]any{
			"title":   "entry with polymer entity",
			"details": "Additional structure details",
			"crystallography": map[string]any{
				"crystals": []map[string]any{{
					"id": "1",
					"growth": map[string]any{
						"ph":                 7.5,
						"temperature_kelvin": 293.0,
					},
					"diffractions": []map[string]any{{
						"id":                 "1",
						"temperature_kelvin": 100.0,
					}},
				}},
			},
			"artifacts": []map[string]any{
				artifactRequest(entryArtifactID, "entry FASTA", "L0", "fasta", "s3://entry/polymer.fasta", map[string]any{
					"records": []map[string]any{{"header": "polymer", "sequence": "MACDEFGHIK"}},
				}),
			},
		},
	})
	sequences, err := testDatabase.ProteinSequences.List(ctx, db.ProteinSequenceFilters{
		EntryRevisionID: &entry.RevisionId,
	})
	s.Require().NoError(err)
	s.Require().Len(sequences, 1)
	polymerEntityID := uuid.New()
	labelEntityID := "1"
	description := "Spike glycoprotein"
	construct := "receptor-binding domain"
	mutations := []string{"D614G", "N501Y", "E484K"}
	mutationsRaw := "D614G, N501Y, E484K, ENGINEERED MUTATION"
	mutationsStatus := models.MutationsStatusNeedsReview
	taxonomyID := 2697049
	uniProtRelease := "2026_03"
	createdAt := time.Now().UTC()
	_, err = testDatabase.PolymerEntities.Create(ctx, models.PolymerEntity{
		ID:                polymerEntityID,
		ProteinSequenceID: sequences[0].ID,
		Metadata: models.PolymerEntityMetadata{
			LabelEntityID: &labelEntityID,
			Description:   &description,
			SourceOrganisms: []models.PolymerEntityOrganism{{
				ScientificName: "Severe acute respiratory syndrome coronavirus 2",
				NCBITaxonomyID: &taxonomyID,
			}},
			Construct:       &construct,
			Mutations:       mutations,
			MutationsRaw:    &mutationsRaw,
			MutationsStatus: &mutationsStatus,
			UniProtMappings: []models.PolymerEntityUniProtReference{{
				Accession:      "P0DTC2",
				Source:         models.UniProtReferenceSourceSIFTS,
				UniProtRelease: &uniProtRelease,
			}},
		},
		CreatedAt: createdAt,
	})
	s.Require().NoError(err)
	s.Require().NoError(testDatabase.PolymerEntities.AttachToEntryRevision(
		ctx, entry.RevisionId, polymerEntityID,
	))

	// when
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := getWithToken(s.T(), "/v1/entries/"+entry.EntryId, "")
	document := decodeJSONResponse[httpapi.EntryDocument](s.T(), response, http.StatusOK)

	// then
	s.Equal("Additional structure details", stringValue(document.Data.Attributes.Details))
	s.Require().NotNil(document.Data.Attributes.Crystallography)
	s.Require().NotNil(document.Data.Attributes.Crystallography.Crystals)
	s.Require().Len(*document.Data.Attributes.Crystallography.Crystals, 1)
	crystal := (*document.Data.Attributes.Crystallography.Crystals)[0]
	s.Equal("1", crystal.Id)
	s.Require().NotNil(crystal.Growth)
	s.Equal(7.5, *crystal.Growth.Ph)
	s.Equal(293.0, *crystal.Growth.TemperatureKelvin)
	s.Require().NotNil(crystal.Diffractions)
	s.Require().Len(*crystal.Diffractions, 1)
	s.Equal(100.0, *(*crystal.Diffractions)[0].TemperatureKelvin)
	encodedAttributes, err := json.Marshal(document.Data.Attributes)
	s.Require().NoError(err)
	var attributeFields map[string]json.RawMessage
	s.Require().NoError(json.Unmarshal(encodedAttributes, &attributeFields))
	s.NotContains(attributeFields, "metadata")
	s.Require().Len(document.Data.Attributes.PolymerEntities, 1)
	entity := document.Data.Attributes.PolymerEntities[0]
	s.Equal(polymerEntityID, entity.Id)
	s.Equal(labelEntityID, stringValue(entity.LabelEntityId))
	s.Equal(description, stringValue(entity.Description))
	s.Equal(construct, stringValue(entity.Construct))
	s.Equal(mutations, entity.Mutations)
	s.Equal(mutationsRaw, stringValue(entity.MutationsRaw), "text that is not a substitution is not hidden")
	s.Require().NotNil(entity.MutationsStatus)
	s.Equal(httpapi.PolymerEntityMutationsStatusNeedsReview, *entity.MutationsStatus)
	s.Equal([]httpapi.PolymerEntityOrganism{{
		ScientificName: "Severe acute respiratory syndrome coronavirus 2",
		NcbiTaxonomyId: &taxonomyID,
	}}, entity.SourceOrganisms)
	s.Equal([]httpapi.PolymerEntityUniProtMapping{{
		Accession:  "P0DTC2",
		Source:     httpapi.Sifts,
		UnpRelease: &uniProtRelease,
	}}, entity.UniprotMappings)
	encoded, err := json.Marshal(entity)
	s.Require().NoError(err)
	var fields map[string]json.RawMessage
	s.Require().NoError(json.Unmarshal(encoded, &fields))
	s.NotContains(fields, "metadata")
	s.NotContains(fields, "protein_sequence_id")
}

func (s *EntriesSuite) Test_should_return_archive_annotations_of_the_entry_and_its_polymer_entities() {
	// given: an entry annotated as the archive sync annotates one
	ctx := context.Background()
	ownerToken := issueEntryTokenForGitHubIDForTest(s.T(), "archive-annotations-owner", 8115)
	entry := createAndActivateEntryForTest(s.T(), ownerToken, map[string]any{
		"entry": map[string]any{
			"title": "annotated entry",
			"artifacts": []map[string]any{
				artifactRequest(uuid.New(), "entry FASTA", "L0", "fasta", "s3://entry/annotated.fasta", map[string]any{
					"records": []map[string]any{{"header": "polymer", "sequence": "MACDEFGHIK"}},
				}),
			},
		},
	})
	setArchiveAnnotationsForTest(s.T(), entry.RevisionId, models.EntryArchiveAnnotations{
		ReleaseDate:        new("2009-06-30"),
		Classification:     new("LYASE"),
		MolecularWeightKDa: new(29.6),
		PolymerEntityTypes: new("Protein (only)"),
		OligomericState:    new("Monomer"),
	})
	sequences, err := testDatabase.ProteinSequences.List(ctx, db.ProteinSequenceFilters{EntryRevisionID: &entry.RevisionId})
	s.Require().NoError(err)
	s.Require().Len(sequences, 1)
	polymerEntityID := uuid.New()
	hostTaxonomyID := 562
	_, err = testDatabase.PolymerEntities.Create(ctx, models.PolymerEntity{
		ID:                polymerEntityID,
		ProteinSequenceID: sequences[0].ID,
		Metadata: models.PolymerEntityMetadata{
			LabelEntityID:      new("1"),
			HostOrganisms:      []models.PolymerEntityOrganism{{ScientificName: "Escherichia coli", NCBITaxonomyID: &hostTaxonomyID}},
			TaxonomyLineageIDs: []int{9606, 40674},
			PfamDomains:        []models.PolymerEntityPfamDomain{{Accession: "PF00194", Name: "Carb_anhydrase"}},
			EnzymeClasses:      []string{"4", "4.2", "4.2.1", "4.2.1.1"},
		},
		CreatedAt: time.Now().UTC(),
	})
	s.Require().NoError(err)
	s.Require().NoError(testDatabase.PolymerEntities.AttachToEntryRevision(ctx, entry.RevisionId, polymerEntityID))

	// when
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := getWithToken(s.T(), "/v1/entries/"+entry.EntryId, "")
	document := decodeJSONResponse[httpapi.EntryDocument](s.T(), response, http.StatusOK)

	// then
	s.Equal(&httpapi.EntryArchiveAnnotations{
		ReleaseDate:        new("2009-06-30"),
		Classification:     new("LYASE"),
		MolecularWeightKda: new(29.6),
		PolymerEntityTypes: new("Protein (only)"),
		OligomericState:    new("Monomer"),
	}, document.Data.Attributes.ArchiveAnnotations)
	s.Require().Len(document.Data.Attributes.PolymerEntities, 1)
	entity := document.Data.Attributes.PolymerEntities[0]
	s.Equal(&[]httpapi.PolymerEntityOrganism{{ScientificName: "Escherichia coli", NcbiTaxonomyId: &hostTaxonomyID}}, entity.HostOrganisms)
	s.Equal(&[]int{9606, 40674}, entity.TaxonomyLineageIds)
	s.Equal(&[]httpapi.PolymerEntityPfamDomain{{Accession: "PF00194", Name: new("Carb_anhydrase")}}, entity.PfamDomains)
	s.Equal(&[]string{"4", "4.2", "4.2.1", "4.2.1.1"}, entity.EnzymeClasses)
}

func (s *EntriesSuite) Test_should_leave_archive_annotations_out_when_the_entry_has_none() {
	// given
	ownerToken := issueEntryTokenForGitHubIDForTest(s.T(), "no-archive-annotations-owner", 8116)
	entry := createAndActivateEntryForTest(s.T(), ownerToken, map[string]any{
		"entry": map[string]any{"title": "entry the archive was never read for"},
	})

	// when
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := getWithToken(s.T(), "/v1/entries/"+entry.EntryId, "")
	document := decodeJSONResponse[httpapi.EntryDocument](s.T(), response, http.StatusOK)

	// then
	s.Nil(document.Data.Attributes.ArchiveAnnotations)
}

func (s *EntriesSuite) Test_should_redirect_public_files_from_the_backend() {
	// given
	ownerToken := issueEntryTokenForGitHubIDForTest(s.T(), "files-owner", 8113)
	entryArtifact := artifactRequest(
		uuid.New(), "entry FASTA", "L0", "fasta", "https://files.example/entry.fasta", nil,
	)
	entryArtifact["type"] = "fasta"
	modelArtifactID := uuid.New()
	modelArtifact := artifactRequest(
		modelArtifactID, "model coordinates", "L2", "cif", "https://files.example/model.cif", nil,
	)
	modelArtifact["type"] = "model"
	structureFactorsArtifact := artifactRequest(
		uuid.New(), "structure factors", "L2", "cif", "https://files.example/sf.cif", nil,
	)
	structureFactorsArtifact["type"] = "structure_factors"
	entry := createEntryForTest(s.T(), ownerToken, map[string]any{
		"entry": map[string]any{
			"title":     "files entry",
			"artifacts": []map[string]any{entryArtifact},
		},
		"model_operations": []map[string]any{{
			"op": "add",
			"data": map[string]any{
				"title":               "files model",
				"metadata":            map[string]any{"model_type": "Deposited"},
				"primary_artifact_id": modelArtifactID,
				"artifacts": []map[string]any{
					modelArtifact,
					structureFactorsArtifact,
				},
			},
		}},
	})
	activateEntryRevisionForTest(s.T(), entry)
	s.Require().Len(entry.ModelResults, 1)
	model := entry.ModelResults[0]
	modelPath := fmt.Sprintf(
		"/v1/entries/%s/models/%s/revisions/%s",
		entry.EntryId, model.ModelId, model.ModelRevisionId,
	)
	updateModelRevisionStateForTest(s.T(), modelPath, adminToken, "active")

	// when
	files := []struct {
		method   string
		path     string
		location string
	}{
		{method: http.MethodGet, path: fmt.Sprintf("/v1/files/%s.fasta", entry.EntryId), location: "https://files.example/entry.fasta"},
		{method: http.MethodGet, path: fmt.Sprintf("/v1/files/%s/%s/%s.cif", entry.EntryId, model.ModelId, entry.EntryId), location: "https://files.example/model.cif"},
		{method: http.MethodHead, path: fmt.Sprintf("/v1/files/%s/%s/%s-sf.cif", entry.EntryId, model.ModelId, entry.EntryId), location: "https://files.example/sf.cif"},
	}
	responses := make([]*http.Response, 0, len(files))
	for _, file := range files {
		//nolint:bodyclose // Closed in the assertion loop below.
		responses = append(responses, requestWithoutRedirect(s.T(), file.method, file.path))
	}
	oldStyleResponse := requestWithoutRedirect(
		s.T(), http.MethodGet, fmt.Sprintf("/v1/files/%s/%s/model.cif", entry.EntryId, model.ModelId),
	)

	// then
	for index, file := range files {
		response := responses[index]
		s.Equal(http.StatusFound, response.StatusCode)
		s.Equal(file.location, response.Header.Get("Location"))
		s.Equal("no-store", response.Header.Get("Cache-Control"))
		s.Require().NoError(response.Body.Close())
	}
	s.Equal(http.StatusNotFound, oldStyleResponse.StatusCode)
	s.Require().NoError(oldStyleResponse.Body.Close())
}

func (s *EntriesSuite) Test_should_return_existing_model_revision_when_idempotency_key_is_repeated() {
	// given
	ownerToken := issueEntryTokenForGitHubIDForTest(s.T(), "idempotent-model-owner", 8112)
	entry := createAndActivateEntryForTest(s.T(), ownerToken, map[string]any{
		"entry": map[string]any{"title": "idempotent model entry"},
	})
	entryID := entry.EntryId
	idempotencyKey := uuid.NewString()
	request := map[string]any{
		"model": map[string]any{
			"title": "idempotent model", "idempotency_key": idempotencyKey, "metadata": map[string]any{"model_type": "Deposited"},
		},
	}

	// when
	first := createModelForTest(s.T(), ownerToken, entryID, request)
	activateModelRevisionForTest(s.T(), first)
	second := createModelForTest(s.T(), ownerToken, entryID, request)

	// then
	s.Equal(first.RevisionId, second.RevisionId)
	s.Equal(first.ModelId, second.ModelId)
	s.Equal(idempotencyKey, *second.IdempotencyKey)
	s.Equal(httpapi.RevisionStateActive, second.State)
}

func (s *EntriesSuite) Test_should_reconcile_protein_sequences_only_when_model_revision_activated() {
	// given
	ownerToken := issueEntryTokenForGitHubIDForTest(s.T(), "protein-model-owner", 8102)
	entry := createAndActivateEntryForTest(s.T(), ownerToken, map[string]any{
		"entry": map[string]any{"title": "protein model entry"},
	})
	entryID := entry.EntryId
	initialArtifactID := uuid.New()
	model := createAndActivateModelForTest(s.T(), ownerToken, entryID, map[string]any{
		"model": map[string]any{
			"title":    "protein model",
			"metadata": map[string]any{"model_type": "Deposited"},
			"artifacts": []map[string]any{
				artifactRequest(initialArtifactID, "initial FASTA", "L2", "fasta", "s3://model/initial.fasta", map[string]any{
					"records": []map[string]any{{"header": "initial", "sequence": "MACDEFGHIK"}},
				}),
			},
		},
	})
	modelID := model.ModelId
	initialEntry := getEntryForTest(s.T(), entryID)
	s.Require().Len(initialEntry.ProteinSequences, 1)
	initialSequenceID := initialEntry.ProteinSequences[0].Id

	// when
	renamed := createAndActivateModelRevisionForTest(s.T(), ownerToken, entryID, modelID, map[string]any{
		"model": map[string]any{"title": "renamed protein model"},
	})
	entryAfterRename := getEntryForTest(s.T(), entryID)
	replacementArtifactID := uuid.New()
	replaced := createAndActivateModelRevisionForTest(s.T(), ownerToken, entryID, modelID, map[string]any{
		"model": map[string]any{
			"artifacts": []map[string]any{
				artifactRequest(replacementArtifactID, "replacement FASTA", "L2", "fasta", "s3://model/replacement.fasta", map[string]any{
					"records": []map[string]any{{"header": "replacement", "sequence": "MNPQRSTVWY"}},
				}),
			},
		},
	})
	entryAfterReplacement := getEntryForTest(s.T(), entryID)
	//nolint:bodyclose // assertErrorResponse closes the response body.
	deleteResponse := postJSONWithToken(
		s.T(), fmt.Sprintf("/v1/entries/%s/models/%s/revisions", entryID, modelID), map[string]any{
			"model": map[string]any{"state": "deleted"},
		}, ownerToken)
	entryAfterRejectedDeletion := getEntryForTest(s.T(), entryID)

	// then
	s.NotEqual(renamed.RevisionId, replaced.RevisionId)
	s.Require().Len(entryAfterRename.ProteinSequences, 1)
	s.Equal(initialSequenceID, entryAfterRename.ProteinSequences[0].Id)
	s.Require().Len(entryAfterReplacement.ProteinSequences, 1)
	s.NotEqual(initialSequenceID, entryAfterReplacement.ProteinSequences[0].Id)
	s.Equal(replacementArtifactID, entryAfterReplacement.ProteinSequences[0].SourceArtifactId)
	s.Equal("MNPQRSTVWY", entryAfterReplacement.ProteinSequences[0].Sequence)
	s.Equal([]keyErrorResponse{{Pointer: "/model/state", Code: "UNKNOWN_FIELD"}},
		keyErrorsFromResponse(s.T(), decodeErrorResponseForTest(s.T(), deleteResponse, http.StatusUnprocessableEntity)))
	s.Require().Len(entryAfterRejectedDeletion.ProteinSequences, 1)
	s.Equal(replacementArtifactID, entryAfterRejectedDeletion.ProteinSequences[0].SourceArtifactId)
	s.Equal("renamed protein model", stringValue(getModelForTest(s.T(), entryID, modelID).Title))
}

func (s *EntriesSuite) Test_should_allow_any_authenticated_user_to_create_revisions() {
	// given
	ownerToken := issueEntryTokenForGitHubIDForTest(s.T(), "shared-entry-owner", 8110)
	contributorToken := issueEntryTokenForGitHubIDForTest(s.T(), "shared-entry-contributor", 8111)
	contributorID := tokenUserIDForTest(s.T(), contributorToken)
	entry := createAndActivateEntryForTest(s.T(), ownerToken, map[string]any{
		"entry": map[string]any{"title": "shared entry"},
	})
	entryID := entry.EntryId
	model := createAndActivateModelForTest(s.T(), ownerToken, entryID, map[string]any{
		"model": map[string]any{"title": "shared model", "metadata": map[string]any{"model_type": "Deposited"}},
	})
	modelID := model.ModelId

	// when
	entryRevision := createEntryRevisionForTest(s.T(), contributorToken, entryID, map[string]any{
		"entry": map[string]any{"title": "contributed entry revision"},
	})
	modelRevision := createModelRevisionForTest(s.T(), contributorToken, entryID, modelID, map[string]any{
		"model": map[string]any{"title": "contributed model revision"},
	})
	newModelRevision := createModelForTest(s.T(), contributorToken, entryID, map[string]any{
		"model": map[string]any{"title": "contributed model", "metadata": map[string]any{"model_type": "Deposited"}},
	})
	//nolint:bodyclose // assertErrorResponse closes the response body.
	deleteEntryResponse := postJSONWithToken(
		s.T(), "/v1/entries/"+entryID+"/revisions",
		map[string]any{"entry": map[string]any{"state": "deleted"}}, contributorToken,
	)
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := getWithToken(
		s.T(), fmt.Sprintf("/v1/users/%s/entries/revisions?state=in_review", contributorID), contributorToken,
	)
	groups := decodeEntryRevisionGroupsForTest(s.T(), response)

	// then
	item := entryRevisionGroupByEntryID(groups, entryID)
	s.Require().NotNil(item)
	s.True(entryRevisionSummaryContainsID(item.EntryRevisions, entryRevision.RevisionId))
	s.True(modelRevisionSummaryContainsID(item.ModelRevisions, modelRevision.RevisionId))
	s.True(modelRevisionSummaryContainsID(item.ModelRevisions, newModelRevision.RevisionId))
	s.Equal([]keyErrorResponse{{Pointer: "/entry/state", Code: "UNKNOWN_FIELD"}},
		keyErrorsFromResponse(s.T(), decodeErrorResponseForTest(s.T(), deleteEntryResponse, http.StatusUnprocessableEntity)))
}

func (s *EntriesSuite) Test_should_keep_entry_and_model_revision_lifecycles_independent() {
	// given
	ownerToken := issueEntryTokenForGitHubIDForTest(s.T(), "separate-lifecycle-owner", 8103)
	ownerID := tokenUserIDForTest(s.T(), ownerToken)
	entry := createAndActivateEntryForTest(s.T(), ownerToken, map[string]any{
		"entry": map[string]any{"title": "original entry"},
	})
	entryID := entry.EntryId
	model := createAndActivateModelForTest(s.T(), ownerToken, entryID, map[string]any{
		"model": map[string]any{"title": "original model", "metadata": map[string]any{"model_type": "Deposited"}},
	})
	modelID := model.ModelId
	modelRevision := createModelRevisionForTest(s.T(), ownerToken, entryID, modelID, map[string]any{
		"model": map[string]any{"title": "updated model"},
	})
	modelUserPath := fmt.Sprintf(
		"/v1/users/%s/entries/%s/models/%s/revisions/%s",
		ownerID, entryID, modelID, modelRevision.RevisionId,
	)
	entryRevision := createEntryRevisionForTest(s.T(), ownerToken, entryID, map[string]any{
		"entry": map[string]any{"title": "updated entry"},
	})

	// when
	activateEntryRevisionForTest(s.T(), entryRevision)
	pendingModel := getModelRevisionForTest(s.T(), modelUserPath, ownerToken)

	// then
	s.Equal("updated entry", getEntryForTest(s.T(), entryID).Title)
	s.Equal("original model", stringValue(getModelForTest(s.T(), entryID, modelID).Title))
	s.Equal(httpapi.RevisionStateInReview, pendingModel.State)

	adminModelPath := fmt.Sprintf(
		"/v1/entries/%s/models/%s/revisions/%s",
		entryID, modelID, modelRevision.RevisionId,
	)
	updateModelRevisionStateForTest(s.T(), adminModelPath, adminToken, "active")
	s.Equal("updated model", stringValue(getModelForTest(s.T(), entryID, modelID).Title))
}

func (s *EntriesSuite) Test_should_group_entry_and_model_revisions_by_entry() {
	// given
	ownerToken := issueEntryTokenForGitHubIDForTest(s.T(), "revision-group-owner", 8104)
	ownerID := tokenUserIDForTest(s.T(), ownerToken)
	otherToken := issueEntryTokenForGitHubIDForTest(s.T(), "revision-group-other", 8105)
	otherID := tokenUserIDForTest(s.T(), otherToken)
	entry := createAndActivateEntryForTest(s.T(), ownerToken, map[string]any{
		"entry": map[string]any{"title": "revision group entry"},
	})
	entryID := entry.EntryId
	entryRevision := createEntryRevisionForTest(s.T(), ownerToken, entryID, map[string]any{
		"entry": map[string]any{"title": "in-review entry change"},
	})
	modelRevision := createModelForTest(s.T(), ownerToken, entryID, map[string]any{
		"model": map[string]any{"title": "in-review model", "metadata": map[string]any{"model_type": "Deposited"}},
	})

	// when
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	userResponse := getWithToken(
		s.T(), fmt.Sprintf("/v1/users/%s/entries/revisions?state=in_review", ownerID), ownerToken,
	)
	userGroups := decodeEntryRevisionGroupsForTest(s.T(), userResponse)
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	adminResponse := getWithToken(s.T(), "/v1/entries/revisions?state=in_review", adminToken)
	adminGroups := decodeEntryRevisionGroupsForTest(s.T(), adminResponse)
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	otherResponse := getWithToken(
		s.T(), fmt.Sprintf("/v1/users/%s/entries/revisions?state=in_review", otherID), otherToken,
	)
	otherGroups := decodeEntryRevisionGroupsForTest(s.T(), otherResponse)

	// then
	userItem := entryRevisionGroupByEntryID(userGroups, entryID)
	s.Require().NotNil(userItem)
	s.True(entryRevisionSummaryContainsID(userItem.EntryRevisions, entryRevision.RevisionId))
	s.True(modelRevisionSummaryContainsID(userItem.ModelRevisions, modelRevision.RevisionId))
	adminItem := entryRevisionGroupByEntryID(adminGroups, entryID)
	s.Require().NotNil(adminItem)
	s.True(entryRevisionSummaryContainsID(adminItem.EntryRevisions, entryRevision.RevisionId))
	s.True(modelRevisionSummaryContainsID(adminItem.ModelRevisions, modelRevision.RevisionId))
	s.Nil(entryRevisionGroupByEntryID(otherGroups, entryID))

	forbiddenResponse := getWithToken(s.T(), "/v1/entries/revisions?state=in_review", ownerToken)
	s.Equal(http.StatusForbidden, forbiddenResponse.StatusCode)
	s.Require().NoError(forbiddenResponse.Body.Close())
	missingStateResponse := getWithToken(s.T(), "/v1/entries/revisions", adminToken)
	s.Equal(http.StatusBadRequest, missingStateResponse.StatusCode)
	s.Require().NoError(missingStateResponse.Body.Close())
}

func (s *EntriesSuite) Test_should_reject_and_resubmit_model_revision_without_changing_active_model() {
	// given
	ownerToken := issueEntryTokenForGitHubIDForTest(s.T(), "model-rejection-owner", 8106)
	ownerID := tokenUserIDForTest(s.T(), ownerToken)
	entry := createAndActivateEntryForTest(s.T(), ownerToken, map[string]any{
		"entry": map[string]any{"title": "model rejection entry"},
	})
	entryID := entry.EntryId
	model := createAndActivateModelForTest(s.T(), ownerToken, entryID, map[string]any{
		"model": map[string]any{"title": "active model", "metadata": map[string]any{"model_type": "Deposited"}},
	})
	modelID := model.ModelId
	revision := createModelRevisionForTest(s.T(), ownerToken, entryID, modelID, map[string]any{
		"model": map[string]any{"title": "proposed model"},
	})
	userPath := fmt.Sprintf(
		"/v1/users/%s/entries/%s/models/%s/revisions/%s",
		ownerID, entryID, modelID, revision.RevisionId,
	)
	adminPath := fmt.Sprintf(
		"/v1/entries/%s/models/%s/revisions/%s",
		entryID, modelID, revision.RevisionId,
	)

	// when
	rejected := updateModelRevisionStateForTest(s.T(), adminPath, adminToken, "rejected")
	resubmitted := updateModelRevisionStateForTest(s.T(), userPath, ownerToken, "in_review")
	active := updateModelRevisionStateForTest(s.T(), adminPath, adminToken, "active")

	// then
	s.Equal(httpapi.RevisionStateRejected, rejected.State)
	s.Equal(httpapi.RevisionStateInReview, resubmitted.State)
	s.Equal(httpapi.RevisionStateActive, active.State)
	s.Equal("proposed model", stringValue(getModelForTest(s.T(), entryID, modelID).Title))
}

func (s *EntriesSuite) Test_should_reject_old_create_shape_and_require_authentication() {
	// given
	ownerToken := issueEntryTokenForGitHubIDForTest(s.T(), "invalid-create-owner", 8107)

	// when
	//nolint:bodyclose // decodeErrorResponseForTest closes the response body.
	oldShapeResponse := postJSONWithToken(s.T(), "/v1/entries", map[string]any{"name": "old shape"}, ownerToken)
	unauthenticatedResponse := postJSON(s.T(), "/v1/entries", map[string]any{
		"entry": map[string]any{"title": "no token"},
	})

	// then
	oldShapeErrors := decodeErrorResponseForTest(s.T(), oldShapeResponse, http.StatusUnprocessableEntity)
	s.Equal([]keyErrorResponse{
		{Pointer: "/name", Code: "UNKNOWN_FIELD"},
		{Pointer: "/entry/title", Code: "REQUIRED"},
		{Pointer: "/entry/method", Code: "REQUIRED"},
	}, keyErrorsFromResponse(s.T(), oldShapeErrors))
	s.Equal(http.StatusUnauthorized, unauthenticatedResponse.StatusCode)
	s.Require().NoError(unauthenticatedResponse.Body.Close())
}

func createEntryForTest(t *testing.T, token string, request map[string]any) httpapi.CreateEntryRevisionAttributes {
	t.Helper()
	if entry, ok := request["entry"].(map[string]any); ok {
		if _, hasMethod := entry["method"]; !hasMethod {
			entry["method"] = "X-ray crystallography"
		}
	}
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := postJSONWithToken(t, "/v1/entries", request, token)
	document := decodeJSONResponse[httpapi.CreateEntryRevisionDocument](t, response, http.StatusCreated)
	return document.Data.Attributes
}

func createAndActivateEntryForTest(
	t *testing.T,
	ownerToken string,
	request map[string]any,
) httpapi.CreateEntryRevisionAttributes {
	t.Helper()
	created := createEntryForTest(t, ownerToken, request)
	activateEntryRevisionForTest(t, created)
	return created
}

func activateEntryRevisionForTest(
	t *testing.T,
	created httpapi.CreateEntryRevisionAttributes,
) {
	t.Helper()
	adminPath := fmt.Sprintf("/v1/entries/%s/revisions/%s", created.EntryId, created.RevisionId)
	updateEntryRevisionStateForTest(t, adminPath, adminToken, "active")
}

func createEntryRevisionForTest(
	t *testing.T,
	token string,
	entryID string,
	request map[string]any,
) httpapi.CreateEntryRevisionAttributes {
	t.Helper()
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := postJSONWithToken(t, "/v1/entries/"+entryID+"/revisions", request, token)
	document := decodeJSONResponse[httpapi.CreateEntryRevisionDocument](t, response, http.StatusCreated)
	return document.Data.Attributes
}

func createModelForTest(
	t *testing.T,
	token string,
	entryID string,
	request map[string]any,
) httpapi.CreateModelRevisionAttributes {
	t.Helper()
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := postJSONWithToken(t, "/v1/entries/"+entryID+"/models", request, token)
	document := decodeJSONResponse[httpapi.CreateModelRevisionDocument](t, response, http.StatusCreated)
	return document.Data.Attributes
}

func createAndActivateModelForTest(
	t *testing.T,
	ownerToken string,
	entryID string,
	request map[string]any,
) httpapi.CreateModelRevisionAttributes {
	t.Helper()
	created := createModelForTest(t, ownerToken, entryID, request)
	activateModelRevisionForTest(t, created)
	return created
}

func createModelRevisionForTest(
	t *testing.T,
	token string,
	entryID, modelID string,
	request map[string]any,
) httpapi.CreateModelRevisionAttributes {
	t.Helper()
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := postJSONWithToken(
		t,
		fmt.Sprintf("/v1/entries/%s/models/%s/revisions", entryID, modelID),
		request,
		token,
	)
	document := decodeJSONResponse[httpapi.CreateModelRevisionDocument](t, response, http.StatusCreated)
	return document.Data.Attributes
}

func createAndActivateModelRevisionForTest(
	t *testing.T,
	ownerToken string,
	entryID, modelID string,
	request map[string]any,
) httpapi.CreateModelRevisionAttributes {
	t.Helper()
	created := createModelRevisionForTest(t, ownerToken, entryID, modelID, request)
	activateModelRevisionForTest(t, created)
	return created
}

func activateModelRevisionForTest(
	t *testing.T,
	created httpapi.CreateModelRevisionAttributes,
) {
	t.Helper()
	adminPath := fmt.Sprintf(
		"/v1/entries/%s/models/%s/revisions/%s",
		created.EntryId, created.ModelId, created.RevisionId,
	)
	updateModelRevisionStateForTest(t, adminPath, adminToken, "active")
}

func updateEntryRevisionStateForTest(
	t *testing.T,
	path, token, state string,
) httpapi.EntryRevisionAttributes {
	t.Helper()
	request := map[string]any{"state": state}
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := patchJSONWithToken(t, path, request, token)
	document := decodeJSONResponse[httpapi.EntryRevisionDocument](t, response, http.StatusOK)
	return document.Data.Attributes
}

func updateModelRevisionStateForTest(
	t *testing.T,
	path, token, state string,
) httpapi.ModelRevisionAttributes {
	t.Helper()
	request := map[string]any{"state": state}
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := patchJSONWithToken(t, path, request, token)
	document := decodeJSONResponse[httpapi.ModelRevisionDocument](t, response, http.StatusOK)
	return document.Data.Attributes
}

func getModelRevisionForTest(t *testing.T, path, token string) httpapi.ModelRevisionAttributes {
	t.Helper()
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := getWithToken(t, path, token)
	document := decodeJSONResponse[httpapi.ModelRevisionDocument](t, response, http.StatusOK)
	return document.Data.Attributes
}

type entryForTest struct {
	CreatedBy        uuid.UUID
	Title            string
	Ligands          *[]string
	Cofactors        *[]string
	ProteinSequences []httpapi.ProteinSequence
}

func getEntryForTest(t *testing.T, entryID string) entryForTest {
	t.Helper()
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := getWithToken(t, "/v1/entries/"+entryID, "")
	document := decodeJSONResponse[httpapi.EntryDocument](t, response, http.StatusOK)
	return entryForTest{
		CreatedBy:        document.Data.Relationships.CreatedBy.Data.Id,
		Title:            stringValue(document.Data.Attributes.Title),
		Ligands:          document.Data.Attributes.Ligands,
		Cofactors:        document.Data.Attributes.Cofactors,
		ProteinSequences: proteinSequencesFromEntryDocumentForTest(document),
	}
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func proteinSequencesFromEntryDocumentForTest(document httpapi.EntryDocument) []httpapi.ProteinSequence {
	if document.Included == nil {
		return nil
	}

	sequences := make([]httpapi.ProteinSequence, 0, len(*document.Included))
	for _, resource := range *document.Included {
		sequences = append(sequences, httpapi.ProteinSequence{
			Id:               resource.Id,
			SourceArtifactId: resource.Relationships.SourceArtifact.Data.Id,
			RecordIndex:      resource.Attributes.RecordIndex,
			Header:           resource.Attributes.Header,
			Sequence:         resource.Attributes.Sequence,
			CreatedAt:        resource.Attributes.CreatedAt,
		})
	}
	return sequences
}

func getModelForTest(t *testing.T, entryID, modelID string) httpapi.ModelDetailAttributes {
	t.Helper()
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := getWithToken(t, fmt.Sprintf("/v1/entries/%s/models/%s", entryID, modelID), "")
	document := decodeJSONResponse[httpapi.ModelDocument](t, response, http.StatusOK)
	return document.Data.Attributes
}

func listEntryModelsForTest(t *testing.T, entryID string) []httpapi.ModelAttributes {
	t.Helper()
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := getWithToken(t, fmt.Sprintf("/v1/entries/%s/models", entryID), "")
	document := decodeJSONResponse[httpapi.ModelCollectionDocument](t, response, http.StatusOK)
	models := make([]httpapi.ModelAttributes, 0, len(document.Data))
	for _, item := range document.Data {
		models = append(models, item.Attributes)
	}
	return models
}

func decodeJSONResponse[T any](t *testing.T, response *http.Response, expectedStatus int) T {
	t.Helper()
	defer func() {
		require.NoError(t, response.Body.Close())
	}()
	require.Equal(t, expectedStatus, response.StatusCode)
	var body T
	require.NoError(t, json.NewDecoder(response.Body).Decode(&body))
	return body
}

type modelArtifactCollectionForTest struct {
	Items     []httpapi.ArtifactAttributes
	Runs      []httpapi.Run
	Relations []httpapi.RunArtifact
}

func decodeModelArtifactCollectionForTest(t *testing.T, response *http.Response) modelArtifactCollectionForTest {
	t.Helper()
	document := decodeJSONResponse[httpapi.ModelArtifactCollectionDocument](t, response, http.StatusOK)
	return modelArtifactCollectionForTest{
		Items:     artifactsFromData(document.Data),
		Runs:      document.Meta.Runs,
		Relations: document.Meta.Relations,
	}
}

func artifactsFromData(data []httpapi.ArtifactData) []httpapi.ArtifactAttributes {
	items := make([]httpapi.ArtifactAttributes, 0, len(data))
	for _, item := range data {
		items = append(items, item.Attributes)
	}
	return items
}

func decodeEntryRevisionGroupsForTest(t *testing.T, response *http.Response) []httpapi.EntryRevisionGroupAttributes {
	t.Helper()
	document := decodeJSONResponse[httpapi.EntryRevisionGroupCollectionDocument](t, response, http.StatusOK)
	items := make([]httpapi.EntryRevisionGroupAttributes, 0, len(document.Data))
	for _, resource := range document.Data {
		items = append(items, resource.Attributes)
	}
	return items
}

func tokenUserIDForTest(t *testing.T, token string) uuid.UUID {
	t.Helper()
	userID, err := auth.NewJWT(testJWTSecret, testJWTIssuer, testJWTTTL).Parse(token)
	require.NoError(t, err)
	return userID
}

func issueEntryTokenForTest(t *testing.T, accessToken string) string {
	t.Helper()
	return issueEntryTokenForGitHubIDForTest(t, accessToken, 8000)
}

func issueEntryTokenForGitHubIDForTest(t *testing.T, accessToken string, githubID int64) string {
	t.Helper()
	githubClient.On("GetUser", mock.Anything, accessToken).
		Return(github.User{ID: githubID, Login: accessToken, Name: "Entry Test", Email: accessToken + "@example.com"}, nil)
	githubClient.On("ListOrgs", mock.Anything, accessToken).
		Return([]github.Organization{{ID: 1, Login: "Astera-org"}}, nil)
	return issueTokenForTest(t, accessToken).AccessToken
}

func issueTokenForTest(t *testing.T, accessToken string) httpapi.TokenAttributes {
	t.Helper()
	//nolint:bodyclose // decodeJSONResponse closes the response body.
	response := ExchangeGithubToken(t, accessToken)
	document := decodeJSONResponse[httpapi.TokenDocument](t, response, http.StatusOK)
	return document.Data.Attributes
}

func entryRevisionGroupByEntryID(
	items []httpapi.EntryRevisionGroupAttributes,
	entryID string,
) *httpapi.EntryRevisionGroupAttributes {
	for index := range items {
		if items[index].Entry.Id == entryID {
			return &items[index]
		}
	}
	return nil
}

func entryRevisionSummaryContainsID(items []httpapi.EntryRevisionSummaryAttributes, revisionID uuid.UUID) bool {
	for _, item := range items {
		if item.Id == revisionID {
			return true
		}
	}
	return false
}

func modelRevisionSummaryContainsID(items []httpapi.ModelRevisionSummaryAttributes, revisionID uuid.UUID) bool {
	for _, item := range items {
		if item.Id == revisionID {
			return true
		}
	}
	return false
}

func artifactByID(artifacts []httpapi.ArtifactAttributes, id uuid.UUID) *httpapi.ArtifactAttributes {
	for index := range artifacts {
		if artifacts[index].Id == id {
			return &artifacts[index]
		}
	}
	return nil
}

func runByID(runs []httpapi.Run, id uuid.UUID) *httpapi.Run {
	for index := range runs {
		if runs[index].Id == id {
			return &runs[index]
		}
	}
	return nil
}

func metricByKey(metrics []httpapi.Metric, key string) *httpapi.Metric {
	for index := range metrics {
		if string(metrics[index].Key) == key {
			return &metrics[index]
		}
	}
	return nil
}

func runArtifactLinkExists(
	links []httpapi.RunArtifact,
	runID uuid.UUID,
	artifactID uuid.UUID,
	direction httpapi.RunArtifactDirection,
) bool {
	for _, link := range links {
		if link.RunId == runID && link.ArtifactId == artifactID && link.Direction == direction {
			return true
		}
	}
	return false
}

func artifactRequest(
	id uuid.UUID,
	name string,
	level string,
	format string,
	uri string,
	metadata map[string]any,
) map[string]any {
	request := map[string]any{
		"id": id, "name": name, "level": level, "type": "other", "format": format, "uri": uri,
	}
	if metadata != nil {
		request["metadata"] = metadata
	}
	return request
}

func assertErrorResponse(t *testing.T, response *http.Response, code, message string) {
	t.Helper()
	defer func() {
		require.NoError(t, response.Body.Close())
	}()
	var body httpapi.Error
	require.NoError(t, json.NewDecoder(response.Body).Decode(&body))
	require.Len(t, body.Errors, 1)
	require.NotNil(t, body.Errors[0].Code)
	require.NotNil(t, body.Errors[0].Detail)
	require.Equal(t, code, *body.Errors[0].Code)
	require.Contains(t, strings.ToLower(*body.Errors[0].Detail), strings.ToLower(message))
}

func (s *EntriesSuite) Test_should_keep_entry_ligands_and_cofactors_when_new_entry_revision_changes_only_title() {
	// given
	ownerToken := issueEntryTokenForGitHubIDForTest(s.T(), "entry-composition-owner", 8121)
	entry := createAndActivateEntryForTest(s.T(), ownerToken, map[string]any{
		"entry": map[string]any{
			"title": "entry with composition", "ligands": []string{"ZN", "ATP"}, "cofactors": []string{},
		},
	})

	// when
	next := createEntryRevisionForTest(s.T(), ownerToken, entry.EntryId, map[string]any{
		"entry": map[string]any{"title": "retitled entry"},
	})
	activateEntryRevisionForTest(s.T(), next)
	published := getEntryForTest(s.T(), entry.EntryId)

	// then
	s.Equal("retitled entry", published.Title)
	s.Require().NotNil(published.Ligands)
	s.Equal([]string{"ZN", "ATP"}, *published.Ligands)
	s.Require().NotNil(published.Cofactors)
	s.Empty(*published.Cofactors, "[] stays known-empty rather than becoming unknown")
}

func (s *EntriesSuite) Test_should_change_entry_ligands_only_when_request_names_them() {
	// given
	ownerToken := issueEntryTokenForGitHubIDForTest(s.T(), "entry-composition-change-owner", 8122)
	entry := createAndActivateEntryForTest(s.T(), ownerToken, map[string]any{
		"entry": map[string]any{"title": "entry with composition", "ligands": []string{"ZN"}, "cofactors": []string{"MG"}},
	})

	// when
	next := createEntryRevisionForTest(s.T(), ownerToken, entry.EntryId, map[string]any{
		"entry": map[string]any{"ligands": []string{"HEM"}},
	})
	activateEntryRevisionForTest(s.T(), next)
	published := getEntryForTest(s.T(), entry.EntryId)

	// then
	s.Require().NotNil(published.Ligands)
	s.Equal([]string{"HEM"}, *published.Ligands)
	s.Require().NotNil(published.Cofactors)
	s.Equal([]string{"MG"}, *published.Cofactors)
}

func (s *EntriesSuite) Test_should_create_model_revision_when_active_revision_has_quarantined_duplicate_metrics() {
	// given
	ownerToken := issueEntryTokenForGitHubIDForTest(s.T(), "quarantined-metrics-owner", 8123)
	entry := createAndActivateEntryForTest(s.T(), ownerToken, map[string]any{
		"entry": map[string]any{"title": "entry with quarantined metrics"},
	})
	model := createAndActivateModelForTest(s.T(), ownerToken, entry.EntryId, map[string]any{
		"model": map[string]any{
			"title":    "model with a metric",
			"metadata": map[string]any{"model_type": "Deposited"},
			"metrics":  []map[string]any{{"id": uuid.New(), "key": "r_free", "value": 0.21}},
		},
	})
	duplicateMetricID := uuid.New()
	rawDatabase, err := sqlx.Connect("postgres", rawTestDatabaseDSN)
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.NoError(rawDatabase.Close()) })
	_, err = rawDatabase.Exec(`insert into metrics(id, key, value) values ($1, 'r_free', 0.3)`, duplicateMetricID)
	s.Require().NoError(err)
	// the state the schema migration leaves a duplicate in
	_, err = rawDatabase.Exec(`insert into model_revision_metrics(model_revision_id, metric_id, metric_key)
		values ($1, $2, $3)`, model.RevisionId, duplicateMetricID, "r_free#duplicate#"+duplicateMetricID.String())
	s.Require().NoError(err)

	// when
	renamed := createAndActivateModelRevisionForTest(s.T(), ownerToken, entry.EntryId, model.ModelId, map[string]any{
		"model": map[string]any{"title": "renamed model"},
	})
	published := getModelForTest(s.T(), entry.EntryId, model.ModelId)

	// then
	s.NotEqual(model.RevisionId, renamed.RevisionId)
	s.Equal("renamed model", stringValue(published.Title))
	s.Len(published.Metrics, 2, "both quarantined metrics are copied, none dropped")
}

// setArchiveAnnotationsForTest gives the entry revision the archive annotations the archive sync
// and the annotation fill write. No API sets them.
func setArchiveAnnotationsForTest(t *testing.T, revisionID uuid.UUID, annotations models.EntryArchiveAnnotations) {
	t.Helper()
	encoded, err := json.Marshal(annotations)
	require.NoError(t, err)
	rawDatabase, err := sqlx.Connect("postgres", rawTestDatabaseDSN)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, rawDatabase.Close()) })
	result, err := rawDatabase.Exec(`update entry_revisions
		set metadata = jsonb_set(metadata, '{archive_annotations}', cast($2 as jsonb))
		where id = $1`, revisionID, string(encoded))
	require.NoError(t, err)
	updated, err := result.RowsAffected()
	require.NoError(t, err)
	require.Equal(t, int64(1), updated)
}
