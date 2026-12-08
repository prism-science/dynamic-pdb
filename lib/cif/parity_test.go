package cif

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const parityGoldenPath = "testdata/parity-golden.json"

// parityFiles are the files the website preview parser must agree with: the
// website test reads the same files and the same golden.
var parityFiles = []string{
	"4HHB.cif", "3CLN.cif", "6OIM.cif", "193L.cif", "1AKE.cif",
	"184D.cif", "4UG1.cif", "1W53.cif", "4HB1.cif", "1A62.cif", "7LTB.cif", "3CEB.cif",
	"9A8B.cif", "2VSD.cif", "6TQP.cif", "1C0R.cif",
	"parity/instances.cif", "parity/no_metalc.cif", "parity/two_models.cif",
	"parity/wrapped_rows.cif", "parity/ihm_probe.cif", "parity/entity_rules.cif",
	"parity/no_entity_chem_comp.cif", "parity/metal_partner_flags.cif", "parity/pair_form_layout.cif",
	"parity/two_data_blocks.cif", "parity/no_atom_site.cif", "parity/unlocated_metalc.cif",
	"parity/no_entity_3CEB.cif",
	// Alternate conformations (one rule for conformer_count and altloc_fraction, 17 Nov Q1).
	"conformers/deposited_2CO3.cif", "conformers/deposited_7TDY.cif", "conformers/single_conformer_5RGD.cif",
	"conformers/qfit_4hxp.cif", "conformers/qfit_3sjm_dna.cif", "conformers/altloc_ensemble_44PS.cif",
	// A polymer written only as HETATM (all MSE) still has an altloc_fraction.
	"parity/hetatm_polymer.cif", "parity/hetatm_polymer.pdb",
	"1A62.pdb", "3CLN.pdb", "3CEB.pdb", "1II5.pdb", "7LTB.pdb", "6OIM.pdb", "2HQZ.pdb",
	"parity/pdb_rules.pdb", "parity/pdb_no_metal_link.pdb", "parity/pdb_seqres_columns.pdb",
	"parity/pdb_blank_chain.pdb", "parity/no_seqres_3CEB.pdb",
	"conformers/qfit_6llx.pdb", "conformers/ensemble_5ai3.pdb",
}

// parityExcluded is the list name the golden gives a compound left out.
const parityExcluded = "excluded"

// parityCompound is one placed compound with the rule that placed it. A
// compound left out has the list "excluded".
type parityCompound struct {
	List   string `json:"list"`
	ID     string `json:"id"`
	Rule   string `json:"rule"`
	Review bool   `json:"needs_review,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type parityEntry struct {
	AtomCount           int     `json:"atom_count"`
	ModeledResidues     int     `json:"modeled_residues"`
	UniqueProteinChains int     `json:"unique_protein_chains"`
	AltlocFraction      float64 `json:"altloc_fraction"`
	// MemberCount is set where extraction gives member_count (fields.go: with modeled residues).
	MemberCount *int             `json:"member_count,omitempty"`
	Compounds   []parityCompound `json:"compounds"`
	Glycans     []Glycan         `json:"glycans,omitempty"`
	// Header is read from mmCIF only: a PDB-format file's header stays the preview's.
	Header *Header `json:"header,omitempty"`
}

// parityExtraction reads a parity file: a .pdb file through PDBExtraction,
// any other through Extract, as the CLI and the extract endpoint do.
func parityExtraction(t *testing.T, name string) Result {
	t.Helper()
	text := readFixture(t, name)
	if !strings.HasSuffix(name, ".pdb") {
		result, err := Extract(Parse(text))
		require.NoError(t, err)
		return result
	}
	extraction, err := PDBExtraction(text, false)
	require.NoError(t, err)
	reference, err := DefaultReference()
	require.NoError(t, err)
	result := Result{CompoundSources: extraction.CompoundSources, ReferenceVersion: reference.Version}
	if count, ok := extraction.Fields["atom_count"].(int); ok {
		result.Atoms = &AtomStats{AtomCount: count}
		result.Atoms.ModeledResidues, _ = extraction.Fields["modeled_residues"].(int)
		result.Atoms.ProteinChains, _ = extraction.Fields["unique_protein_chains"].(int)
		result.Atoms.AltlocFraction, _ = extraction.Fields["altloc_fraction"].(float64)
		if members, ok := extraction.Fields["member_count"].(int); ok {
			result.Atoms.MemberCount = &members
		}
	}
	reviews := map[string]ReviewItem{}
	for _, item := range extraction.Review {
		reviews[item.List+":"+item.ID] = item
	}
	compounds := func(list string) []Compound {
		ids, _ := extraction.Fields[list].([]string)
		listed := []Compound{}
		for _, id := range ids {
			compound := Compound{ID: id}
			if item, flagged := reviews[list+":"+id]; flagged {
				compound.NeedsReview, compound.ReviewReason = true, item.Reason
			}
			listed = append(listed, compound)
		}
		return listed
	}
	result.Ligands, result.Cofactors = compounds(ListLigands), compounds(ListCofactors)
	return result
}

func parityGolden(t *testing.T) map[string]parityEntry {
	t.Helper()
	golden := map[string]parityEntry{}
	for _, name := range parityFiles {
		result := parityExtraction(t, name)
		entry := parityEntry{Compounds: []parityCompound{}}
		if result.Atoms != nil {
			entry.AtomCount = result.Atoms.AtomCount
			entry.ModeledResidues = result.Atoms.ModeledResidues
			entry.UniqueProteinChains = result.Atoms.ProteinChains
			entry.AltlocFraction = result.Atoms.AltlocFraction
			if result.Atoms.ModeledResidues > 0 {
				entry.MemberCount = result.Atoms.MemberCount
			}
		}
		for _, group := range []struct {
			list      string
			compounds []Compound
			sources   map[string]CompoundSource
		}{
			{ListLigands, result.Ligands, result.CompoundSources.Ligands},
			{ListCofactors, result.Cofactors, result.CompoundSources.Cofactors},
		} {
			require.Len(t, group.sources, len(group.compounds), "%s: every %s entry has one source", name, group.list)
			for _, compound := range group.compounds {
				source, ok := group.sources[compound.ID]
				require.True(t, ok, "%s: %s %s has no source", name, group.list, compound.ID)
				entry.Compounds = append(entry.Compounds, parityCompound{
					List: group.list, ID: compound.ID, Rule: source.Rule,
					Review: compound.NeedsReview, Reason: compound.ReviewReason,
				})
			}
		}
		for id, source := range result.CompoundSources.Excluded {
			entry.Compounds = append(entry.Compounds, parityCompound{List: parityExcluded, ID: id, Rule: source.Rule})
		}
		for _, sources := range []map[string]CompoundSource{result.CompoundSources.Ligands, result.CompoundSources.Cofactors, result.CompoundSources.Excluded} {
			for id, source := range sources {
				require.Equal(t, result.ReferenceVersion, source.ListVersion, "%s: %s", name, id)
			}
		}
		if len(result.Glycans) > 0 {
			entry.Glycans = result.Glycans
		}
		if strings.HasSuffix(name, ".cif") {
			entry.Header = &result.Header
		}
		sort.SliceStable(entry.Compounds, func(i, j int) bool {
			left, right := entry.Compounds[i], entry.Compounds[j]
			if left.List != right.List {
				return left.List < right.List
			}
			return left.ID < right.ID
		})
		golden[name] = entry
	}
	return golden
}

// Test_should_match_the_committed_parity_golden_when_files_are_extracted pins
// what the Go parser says about the files the website preview must agree with.
// Run with UPDATE_PARITY_GOLDEN=1 to rewrite the golden after a deliberate change.
func Test_should_match_the_committed_parity_golden_when_files_are_extracted(t *testing.T) {
	// given
	golden := parityGolden(t)
	encoded, err := json.MarshalIndent(golden, "", "  ")
	require.NoError(t, err)
	encoded = append(encoded, '\n')

	// when
	if os.Getenv("UPDATE_PARITY_GOLDEN") != "" {
		require.NoError(t, os.WriteFile(filepath.FromSlash(parityGoldenPath), encoded, 0o644))
	}
	committed, err := os.ReadFile(filepath.FromSlash(parityGoldenPath))

	// then
	require.NoError(t, err)
	assert.JSONEq(t, string(encoded), string(committed), "run UPDATE_PARITY_GOLDEN=1 go test ./cif -run parity_golden to refresh it")
}
