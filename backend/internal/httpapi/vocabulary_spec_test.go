package httpapi

import (
	"maps"
	"slices"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	domainmodels "dynamic-pdb/backend/internal/models"
)

// The website builds its dropdowns from the openapi.yaml enums, and the API checks values
// against the domain lists. Both must hold the same values in the same order. The test
// reads the file, not GetSwagger: the embedded spec leaves out schemas no operation
// references, such as StructureMethod.
func Test_should_list_the_openapi_enum_values_when_domain_vocabularies_are_read(t *testing.T) {
	// given
	spec, err := openapi3.NewLoader().LoadFromFile("../../api/openapi.yaml")
	require.NoError(t, err)
	vocabularies := map[string][]string{
		"StructureMethod":            stringsOf(domainmodels.StructureMethods),
		"ModelPurpose":               stringsOf(domainmodels.ModelPurposes),
		"StructureModelType":         stringsOf(domainmodels.StructureModelTypes),
		"ModelSearchSource":          stringsOf(domainmodels.ModelSearchSources),
		"MetricKey":                  stringsOf(domainmodels.MetricKeys),
		"ArtifactLevel":              stringsOf(domainmodels.ArtifactLevels),
		"ArtifactType":               stringsOf(domainmodels.ArtifactTypes),
		"RunArtifactDirection":       stringsOf(domainmodels.RunArtifactDirections),
		"RelatedDatasetRelation":     stringsOf(domainmodels.RelatedDatasetRelations),
		"RelatedDatasetLinkEvidence": stringsOf(domainmodels.RelatedDatasetLinkEvidences),
	}

	for name, domainValues := range vocabularies {
		t.Run(name, func(t *testing.T) {
			// when
			schema, found := spec.Components.Schemas[name]
			require.True(t, found, "openapi.yaml has no schema %s", name)
			require.NotNil(t, schema.Value)
			specValues := make([]string, 0, len(schema.Value.Enum))
			for _, value := range schema.Value.Enum {
				text, isText := value.(string)
				require.True(t, isText, "%s enum value %v is not a string", name, value)
				specValues = append(specValues, text)
			}

			// then
			assert.Equal(t, specValues, domainValues)
		})
	}
}

// The download and selection lists in responses can gain values. Each carries x-extensible-enum
// with exactly its enum values, so a tool that reads either list sees the same values, and says
// so in its description. Generated Go and TypeScript types still come from enum.
func Test_should_mark_the_download_and_selection_response_lists_extensible_with_their_enum_values(t *testing.T) {
	// given
	spec, err := openapi3.NewLoader().LoadFromFile("../../api/openapi.yaml")
	require.NoError(t, err)
	expected := []string{
		"DownloadFileAvailability", "DownloadFileChoice", "DownloadReasonCode", "DownloadSizeKind",
		"DownloadStatus", "ReuseTerms", "SelectionFileRole", "SelectionSHA256Source",
	}

	// when
	marked := map[string]*openapi3.Schema{}
	for name, schema := range spec.Components.Schemas {
		require.NotNil(t, schema.Value, name)
		if _, found := schema.Value.Extensions["x-extensible-enum"]; found {
			marked[name] = schema.Value
		}
	}

	// then
	assert.ElementsMatch(t, expected, slices.Collect(maps.Keys(marked)))
	for name, schema := range marked {
		assert.Equal(t, schema.Enum, schema.Extensions["x-extensible-enum"],
			"%s: x-extensible-enum must list exactly its enum values", name)
		assert.Contains(t, schema.Description, "Responses may gain values (x-extensible-enum)", name)
	}
}

func stringsOf[T ~string](values []T) []string {
	texts := make([]string, 0, len(values))
	for _, value := range values {
		texts = append(texts, string(value))
	}
	return texts
}
