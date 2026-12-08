package manifest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_should_read_member_count_from_the_coordinates_when_a_default_model_is_built(t *testing.T) {
	// given
	formats := map[string]struct{}{".pdb": {}, ".cif": {}}

	// when
	metadata := coordinateModelMetadata(formats)

	// then
	extractions := metadata["member_count"]
	require.Len(t, extractions, 1)
	assert.Equal(t, "coordinates", extractions[0].Source.Artifact)
	require.NotNil(t, extractions[0].Extract.PDB)
	require.NotNil(t, extractions[0].Extract.MMCIF)
	assert.Equal(t, "member_count", extractions[0].Extract.PDB.Field)
	assert.Equal(t, "member_count", extractions[0].Extract.MMCIF.Field)
}
