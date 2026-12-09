package db

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The planner uses an expression index only for a query expression written like the indexed
// one. Each index migration must hold the model search's expression, without its table name.
func TestModelSearchIndexExpressions(t *testing.T) {
	cases := []struct {
		migration  string
		table      string
		expression string
	}{
		{"V20261109120000__model_revisions_active_model_type_idx.sql", "model_revisions", modelTypeExpression},
		{"V20261109120100__model_revisions_active_purpose_idx.sql", "model_revisions", modelPurposeExpression},
		{"V20261109120200__model_revisions_active_archive_idx.sql", "model_revisions", archiveModelExpression},
		{"V20261109120300__entry_revisions_active_resolution_idx.sql", "entry_revisions", entryResolutionExpression},
		{"V20261109120400__entry_revisions_active_ligands_idx.sql", "entry_revisions", entryLigandsExpression},
		{"V20261109120500__entry_revisions_active_cofactors_idx.sql", "entry_revisions", entryCofactorsExpression},
		{"V20261109120600__polymer_entities_source_organisms_idx.sql", "polymer_entities", sourceOrganismsExpression},
		{"V20261109120700__polymer_entities_uniprot_mappings_idx.sql", "polymer_entities", uniProtMappingsExpression},
		{"V20261105120200__model_revisions_active_pdb_ref_idx.sql", "model_revisions", modelPDBIDExpression},
		{"V20261204120000__entry_revisions_active_space_group_idx.sql", "entry_revisions", entrySpaceGroupExpression},
		{"V20261204120100__model_revisions_active_altloc_fraction_idx.sql", "model_revisions", modelAltlocFractionExpression},
		{"V20261204120200__model_revisions_active_authors_idx.sql", "model_revisions", modelAuthorsExpression},
		{"V20261209120000__entry_revisions_active_release_date_idx.sql", "entry_revisions", entryReleaseDateExpression},
		{"V20261209120100__entry_revisions_active_classification_idx.sql", "entry_revisions", entryClassificationExpression},
		{"V20261209120200__entry_revisions_active_oligomeric_state_idx.sql", "entry_revisions", entryOligomericStateExpression},
		{"V20261209120300__entry_revisions_active_molecular_weight_idx.sql", "entry_revisions", entryMolecularWeightExpression},
		{"V20261209120400__polymer_entities_host_organisms_idx.sql", "polymer_entities", hostOrganismsExpression},
		{"V20261209120500__polymer_entities_taxonomy_lineage_idx.sql", "polymer_entities", taxonomyLineageExpression},
		{"V20261209120600__polymer_entities_pfam_domains_idx.sql", "polymer_entities", pfamDomainsExpression},
		{"V20261209120700__polymer_entities_enzyme_classes_idx.sql", "polymer_entities", enzymeClassesExpression},
	}
	for _, tc := range cases {
		t.Run(tc.migration, func(t *testing.T) {
			// given
			contents, err := os.ReadFile(filepath.Join("..", "..", "migrations", "db", "public", "structure", tc.migration))
			require.NoError(t, err)

			// when
			statement := normalizedSQL(withoutSQLComments(string(contents)))
			indexed := normalizedSQL(strings.ReplaceAll(tc.expression, tc.table+".", ""))

			// then
			assert.Contains(t, statement, indexed)
			assert.Contains(t, statement, "on "+tc.table+" ")
		})
	}
}

var sqlWhitespace = regexp.MustCompile(`\s+`)

func normalizedSQL(text string) string {
	text = sqlWhitespace.ReplaceAllString(strings.ToLower(text), " ")
	text = strings.ReplaceAll(text, "( ", "(")
	return strings.ReplaceAll(text, " )", ")")
}

func withoutSQLComments(text string) string {
	lines := strings.Split(text, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// A broad chain search's page walks the models in list order and checks each one through the
// chain table's primary key; counts and the pages of searches with few matches find the
// matching files once. Either way round is many times slower (see proteinChainCondition).
func TestProteinChainConditionShapes(t *testing.T) {
	probe := normalizedSQL(`exists (select 1 from coordinate_index_chains search_chain
		where search_chain.artifact_id = model_revisions.primary_artifact_id`)
	set := normalizedSQL(`model_revisions.primary_artifact_id in (select search_chain.artifact_id
		from coordinate_index_chains search_chain`)
	limit := 51
	modes := map[string]*ProteinChainFilter{
		"at least": {Mode: ProteinChainsAtLeast, MinChains: 2},
		"every":    {Mode: ProteinChainsEvery, MinChains: 2, MinLength: &limit},
	}
	for name, filter := range modes {
		t.Run(name, func(t *testing.T) {
			// given
			search := ModelSearch{ProteinChains: filter}
			walked := ModelRevisionFilters{Search: &search, Limit: &limit}
			collected := ModelRevisionFilters{Search: &search, Limit: &limit, SearchMatchesFew: true}

			// when
			walkedQuery, _, walkedErr := modelRevisionListQuery(walked)
			collectedQuery, _, collectedErr := modelRevisionListQuery(collected)
			countWhere, _, countErr := modelRevisionFromWhere(walked, searchAsSet)

			// then
			require.NoError(t, walkedErr)
			require.NoError(t, collectedErr)
			require.NoError(t, countErr)
			assert.Contains(t, normalizedSQL(walkedQuery), probe)
			assert.NotContains(t, normalizedSQL(walkedQuery), set)
			assert.Contains(t, normalizedSQL(collectedQuery), set)
			assert.NotContains(t, normalizedSQL(collectedQuery), probe)
			assert.Contains(t, normalizedSQL(countWhere), set)
			assert.NotContains(t, normalizedSQL(countWhere), probe)
		})
	}
}

func TestProteinChainConditionRefusesAnUnknownShape(t *testing.T) {
	// when
	_, err := proteinChainCondition(searchShape(0), "search_chain.protein", "count(*) >= 1")

	// then
	require.EqualError(t, err, "unknown search shape 0")
}

// One model type is an equality, which lets the model-type index give a page its rows in list
// order; several types need any(...).
func TestModelTypeConditionShapes(t *testing.T) {
	cases := map[string]struct {
		types []string
		want  string
		args  map[string]any
	}{
		"one type": {
			types: []string{"Deposited"},
			want:  "(model_revisions.metadata ->> 'model_type') = :search_model_type",
			args:  map[string]any{"search_model_type": "Deposited"},
		},
		"several types": {
			types: []string{"Deposited", "Ensemble"},
			want:  "(model_revisions.metadata ->> 'model_type') = any(cast(:search_model_types as text[]))",
			args:  map[string]any{"search_model_types": pq.StringArray{"Deposited", "Ensemble"}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			args := map[string]any{}

			// when
			condition := modelTypeCondition(tc.types, args)

			// then
			assert.Equal(t, tc.want, condition)
			assert.Equal(t, tc.args, args)
		})
	}
}

// A residue search's page with many matches walks the models in list order and checks each one
// through the counts' primary key; counts and the pages of searches with few matches find the
// matching files once, as an array (see residueCondition).
func TestResidueConditionShapes(t *testing.T) {
	// given
	probe := normalizedSQL(`exists (select 1 from coordinate_index_residue_counts search_residues
		where search_residues.artifact_id = model_revisions.primary_artifact_id`)
	set := normalizedSQL(`model_revisions.primary_artifact_id = any(array(select search_residues.artifact_id
		from coordinate_index_residue_counts search_residues`)
	limit := 51
	search := ModelSearch{Residues: &ResidueFilter{Types: []string{"LYS"}, MinConformers: 4, MinResidues: 1}}
	walked := ModelRevisionFilters{Search: &search, Limit: &limit}
	collected := ModelRevisionFilters{Search: &search, Limit: &limit, SearchMatchesFew: true}

	// when
	walkedQuery, _, walkedErr := modelRevisionListQuery(walked)
	collectedQuery, _, collectedErr := modelRevisionListQuery(collected)
	countWhere, _, countErr := modelRevisionFromWhere(walked, searchAsSet)

	// then
	require.NoError(t, walkedErr)
	require.NoError(t, collectedErr)
	require.NoError(t, countErr)
	assert.Contains(t, normalizedSQL(walkedQuery), probe)
	assert.NotContains(t, normalizedSQL(walkedQuery), set)
	assert.Contains(t, normalizedSQL(collectedQuery), set)
	assert.NotContains(t, normalizedSQL(collectedQuery), probe)
	assert.Contains(t, normalizedSQL(countWhere), set)
	assert.NotContains(t, normalizedSQL(countWhere), probe)
}

func TestResidueConditionRefusesAnUnknownShape(t *testing.T) {
	// when
	_, err := residueCondition(searchShape(0))

	// then
	require.EqualError(t, err, "unknown search shape 0")
}
