package cif

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const memberCountHeader = `data_TEST
_entry.id TEST
#
loop_
_atom_site.group_PDB
_atom_site.id
_atom_site.type_symbol
_atom_site.label_atom_id
_atom_site.label_alt_id
_atom_site.label_comp_id
_atom_site.label_asym_id
_atom_site.label_seq_id
_atom_site.auth_seq_id
_atom_site.auth_asym_id
_atom_site.occupancy
_atom_site.pdbx_PDB_model_num
`

// atomRows lists one alpha carbon per residue and altloc letter, in the given model.
func atomRows(residues int, letters []string, model int) string {
	return atomRowsAt(residues, letters, model, 0.5)
}

// atomRowsAt is atomRows with every atom at the given occupancy.
func atomRowsAt(residues int, letters []string, model int, occupancy float64) string {
	var rows strings.Builder
	for residue := 1; residue <= residues; residue++ {
		for _, letter := range letters {
			fmt.Fprintf(&rows, "ATOM %d C CA %s GLY A %d %d A %.3f %d\n", residue, letter, residue, residue, occupancy, model)
		}
	}
	return rows.String()
}

// letters returns the first n altloc letters, A onwards.
func letters(n int) []string {
	result := make([]string, 0, n)
	for letter := range n {
		result = append(result, string(rune('A'+letter)))
	}
	return result
}

// indexMembers reads text with ReadCoordinateIndex and returns its members.
func indexMembers(t *testing.T, text string, format StructureFormat) *Members {
	t.Helper()
	return readIndex(t, text, format).Members
}

// pdbModels writes a PDB-format file of n MODEL blocks, each with one two-residue chain.
func pdbModels(n int) string {
	var text strings.Builder
	for model := 1; model <= n; model++ {
		fmt.Fprintf(&text, "MODEL     %4d\n", model)
		text.WriteString(pdbAtom("ATOM", 1, "CA", "ALA", "A", 1, ""))
		text.WriteString(pdbAtom("ATOM", 2, "CA", "GLY", "A", 2, ""))
		text.WriteString("ENDMDL\n")
	}
	text.WriteString("END\n")
	return text.String()
}

func extractedMemberCount(t *testing.T, atomSite string) *int {
	t.Helper()
	_, result, err := ExtractText(memberCountHeader+atomSite, false)
	require.NoError(t, err)
	require.NotNil(t, result.Atoms)
	return result.Atoms.MemberCount
}

func Test_should_count_models_when_the_file_lists_several(t *testing.T) {
	// given
	atomSite := atomRows(2, []string{"."}, 1) + atomRows(2, []string{"."}, 2) + atomRows(2, []string{"."}, 3)

	// when
	count := extractedMemberCount(t, atomSite)

	// then
	assert.Equal(t, new(3), count)
}

func Test_should_count_altloc_letters_when_every_polymer_residue_has_them(t *testing.T) {
	// given
	atomSite := atomRows(3, []string{"A", "B", "C", "D", "E", "F"}, 1)

	// when
	count := extractedMemberCount(t, atomSite)

	// then
	assert.Equal(t, new(6), count)
}

func Test_should_ignore_letters_on_waters_when_counting_altloc_letters(t *testing.T) {
	// given
	atomSite := atomRows(2, []string{"A", "B"}, 1) + "HETATM 9 O O c HOH B . 101 B 0.13 1\n"

	// when
	count := extractedMemberCount(t, atomSite)

	// then
	assert.Equal(t, new(2), count)
}

func Test_should_have_no_count_when_some_polymer_residue_lacks_the_letters(t *testing.T) {
	// given
	atomSite := atomRows(2, []string{"A", "B"}, 1) + "ATOM 9 C CA . GLY A 3 3 A 1.00 1\n"

	// when
	count := extractedMemberCount(t, atomSite)

	// then
	assert.Nil(t, count)
}

func Test_should_have_no_count_when_the_file_is_a_single_conformer(t *testing.T) {
	// given
	atomSite := atomRows(2, []string{"."}, 1)

	// when
	count := extractedMemberCount(t, atomSite)

	// then
	assert.Nil(t, count)
}

func Test_should_count_altloc_letters_when_each_is_below_the_conformer_occupancy_floor(t *testing.T) {
	// given: an altloc ensemble of 12 members, each letter at 1/12 (below the 0.1 floor).
	atomSite := atomRowsAt(3, letters(12), 1, 1.0/12)

	// when
	count := extractedMemberCount(t, atomSite)

	// then
	assert.Equal(t, new(12), count)
}

func Test_should_have_no_count_when_a_residue_has_more_letters_than_the_reader_keeps(t *testing.T) {
	// given: 17 letters, one past maxAltPositionsPerResidue, so a letter would go missing.
	atomSite := atomRowsAt(2, letters(maxAltPositionsPerResidue+1), 1, 0.05)

	// when
	count := extractedMemberCount(t, atomSite)

	// then
	assert.Nil(t, count)
}

func Test_should_have_no_count_when_an_in_chain_hetatm_residue_lacks_the_letters(t *testing.T) {
	// given: a selenomethionine with a label_seq_id is a polymer residue, as the coordinate index
	// reads it, and has no letters.
	atomSite := atomRows(2, []string{"A", "B"}, 1) + "HETATM 9 SE SE . MSE A 3 3 A 1.00 1\n"

	// when
	count := extractedMemberCount(t, atomSite)

	// then
	assert.Nil(t, count)
}

func Test_should_give_no_count_when_the_mmcif_coordinates_are_cut_off(t *testing.T) {
	// given: three models, cut inside the third model's rows.
	text := memberCountHeader + atomRows(2, []string{"."}, 1) + atomRows(2, []string{"."}, 2) + "ATOM 1 C CA . GLY A 1 1 A 0.5"

	// when
	_, result, err := ExtractText(text, true)

	// then
	require.NoError(t, err)
	assert.Nil(t, result.Atoms)
}

func Test_should_count_the_models_when_a_whole_pdb_file_has_several(t *testing.T) {
	// given
	text := pdbModels(3)

	// when
	extraction, err := PDBExtraction(text, false)

	// then
	require.NoError(t, err)
	assert.Equal(t, 3, extraction.Fields["member_count"])
}

func Test_should_give_no_count_when_the_pdb_text_is_only_the_head_of_the_file(t *testing.T) {
	// given: the head holds the first two of a file's models, whole, as a 4 MiB read limit cuts
	// a large ensemble.
	text := strings.TrimSuffix(pdbModels(2), "END\n") + "MODEL        3\n" + pdbAtom("ATOM", 1, "CA", "ALA", "A", 1, "")

	// when
	extraction, err := PDBExtraction(text, true)

	// then: the first model's counts are there; how many models follow is not known.
	require.NoError(t, err)
	assert.Equal(t, 2, extraction.Fields["atom_count"])
	assert.NotContains(t, extraction.Fields, "member_count")
}

func Test_should_count_only_the_pdb_models_with_coordinate_records_when_some_model_blocks_hold_none(t *testing.T) {
	// given: an empty model block, and one with only a water.
	text := strings.TrimSuffix(pdbModels(2), "END\n") +
		"MODEL        3\nENDMDL\nMODEL        4\n" + pdbAtom("HETATM", 1, "O", "HOH", "W", 1, "") + "ENDMDL\nEND\n"

	// when
	members := indexMembers(t, text, FormatPDB)
	extraction, err := PDBExtraction(text, false)

	// then
	require.NoError(t, err)
	assert.Equal(t, &Members{Count: 3, Source: MembersFromModelFrames}, members)
	assert.Equal(t, 3, extraction.Fields["member_count"])
}

func Test_should_give_the_model_frames_as_members_when_the_index_reads_a_multi_model_file(t *testing.T) {
	// given
	mmcif := memberCountHeader + atomRows(2, []string{"."}, 1) + atomRows(2, []string{"."}, 2) + atomRows(2, []string{"."}, 3)
	pdb := readFixture(t, "conformers/ensemble_5ai3.pdb")

	// when
	fromMMCIF := indexMembers(t, mmcif, FormatMMCIF)
	fromPDB := indexMembers(t, pdb, FormatPDB)

	// then
	assert.Equal(t, &Members{Count: 3, Source: MembersFromModelFrames}, fromMMCIF)
	assert.Equal(t, &Members{Count: 2, Source: MembersFromModelFrames}, fromPDB)
}

func Test_should_give_the_altloc_letters_in_file_order_when_one_frame_holds_the_members(t *testing.T) {
	// given: the letters come B, then A, then C.
	text := memberCountHeader + atomRows(2, []string{"B", "A", "C"}, 1)

	// when
	members := indexMembers(t, text, FormatMMCIF)

	// then
	assert.Equal(t, &Members{Count: 3, Source: MembersFromAltlocLetters, Letters: []string{"B", "A", "C"}}, members)
}

func Test_should_give_six_altloc_members_when_the_index_reads_the_44PS_ensemble(t *testing.T) {
	// given
	text := readFixture(t, "conformers/altloc_ensemble_44PS.cif")

	// when
	members := indexMembers(t, text, FormatMMCIF)

	// then
	require.NotNil(t, members)
	assert.Equal(t, 6, members.Count)
	assert.Equal(t, MembersFromAltlocLetters, members.Source)
	assert.Equal(t, []string{"A", "B", "C", "D", "E", "F"}, members.Letters)
}

func Test_should_give_no_members_when_the_file_has_one_frame_without_shared_letters(t *testing.T) {
	// given
	single := memberCountHeader + atomRows(2, []string{"."}, 1)
	partial := memberCountHeader + atomRows(2, []string{"A", "B"}, 1) + "ATOM 9 C CA . GLY A 3 3 A 1.00 1\n"

	// when
	fromSingle := indexMembers(t, single, FormatMMCIF)
	fromPartial := indexMembers(t, partial, FormatMMCIF)

	// then
	assert.Nil(t, fromSingle)
	assert.Nil(t, fromPartial)
}

func Test_should_give_the_same_member_count_when_upload_extraction_and_the_index_read_a_file(t *testing.T) {
	// given: every parity fixture.
	for _, name := range parityFiles {
		text := readFixture(t, name)
		format := FormatMMCIF
		if strings.HasSuffix(name, ".pdb") {
			format = FormatPDB
		}

		// when
		index, err := ReadCoordinateIndex(t.Context(), strings.NewReader(text), format)
		extracted := parityExtraction(t, name)

		// then: the index gives no count only where extraction gives none.
		require.NoError(t, err, name)
		var fromUpload *int
		if extracted.Atoms != nil && extracted.Atoms.ModeledResidues > 0 {
			fromUpload = extracted.Atoms.MemberCount
		}
		assert.Equal(t, index.MemberCount(), fromUpload, name)
	}
}

// pdbAltlocAtoms writes one alpha carbon per residue and altloc letter, PDB format, chain A.
func pdbAltlocAtoms(residues int, letters []string) string {
	var text strings.Builder
	serial := 0
	for residue := 1; residue <= residues; residue++ {
		for _, letter := range letters {
			serial++
			line := pdbAtom("ATOM", serial, "CA", "GLY", "A", residue, "")
			text.WriteString(line[:16] + letter + line[17:])
		}
	}
	return text.String()
}

func Test_should_count_the_altloc_letters_when_a_single_pdb_model_block_is_followed_by_waters(t *testing.T) {
	// given: one MODEL block whose residues carry letters A, B and C, and waters after its ENDMDL.
	text := "MODEL        1\n" + pdbAltlocAtoms(2, letters(3)) + "ENDMDL\n" +
		pdbAtom("HETATM", 7, "O", "HOH", "W", 1, "") + "END\n"

	// when
	members := indexMembers(t, text, FormatPDB)
	extraction, err := PDBExtraction(text, false)

	// then: the waters outside the block open no second frame.
	require.NoError(t, err)
	assert.Equal(t, &Members{Count: 3, Source: MembersFromAltlocLetters, Letters: letters(3)}, members)
	assert.Equal(t, 3, extraction.Fields["member_count"])
}

func Test_should_count_only_the_model_blocks_when_pdb_coordinates_come_before_the_first_model(t *testing.T) {
	// given
	text := pdbAtom("ATOM", 1, "CA", "ALA", "A", 1, "") + pdbModels(2)

	// when
	members := indexMembers(t, text, FormatPDB)
	extraction, err := PDBExtraction(text, false)

	// then
	require.NoError(t, err)
	assert.Equal(t, &Members{Count: 2, Source: MembersFromModelFrames}, members)
	assert.Equal(t, 2, extraction.Fields["member_count"])
}

func Test_should_give_no_members_when_the_reader_drops_a_polymer_row_of_the_only_frame(t *testing.T) {
	// given: every residue carries letters A, B and C, and one more row has no chain (mmCIF) or no
	// residue number (PDB), so the reader leaves it out unread.
	atomSite := atomRows(2, letters(3), 1) + "ATOM 99 C CA A GLY . 3 3 . 0.500 1\n"
	noResidue := pdbAtom("ATOM", 99, "CA", "GLY", "A", 3, "")
	pdb := pdbAltlocAtoms(2, letters(3)) + noResidue[:22] + "    " + noResidue[26:] + "END\n"

	// when
	fromMMCIF := indexMembers(t, memberCountHeader+atomSite, FormatMMCIF)
	extractedFromMMCIF := extractedMemberCount(t, atomSite)
	fromPDB := indexMembers(t, pdb, FormatPDB)
	extraction, err := PDBExtraction(pdb, false)

	// then
	require.NoError(t, err)
	assert.Nil(t, fromMMCIF)
	assert.Nil(t, extractedFromMMCIF)
	assert.Nil(t, fromPDB)
	assert.NotContains(t, extraction.Fields, "member_count")
}

func Test_should_count_the_altloc_letters_when_a_residue_gives_some_rows_without_label_numbering(t *testing.T) {
	// given: each residue's A rows have a label_seq_id and its B rows none, as some refinement
	// programs write the conformers they add.
	var atomSite strings.Builder
	for residue := 1; residue <= 2; residue++ {
		fmt.Fprintf(&atomSite, "ATOM %d C CA A GLY A %d %d A 0.500 1\n", 2*residue-1, residue, residue)
		fmt.Fprintf(&atomSite, "ATOM %d C CA B GLY A . %d A 0.500 1\n", 2*residue, residue)
	}

	// when
	members := indexMembers(t, memberCountHeader+atomSite.String(), FormatMMCIF)
	extracted := extractedMemberCount(t, atomSite.String())

	// then: the two parts of each residue are one residue with letters A and B.
	assert.Equal(t, &Members{Count: 2, Source: MembersFromAltlocLetters, Letters: []string{"A", "B"}}, members)
	require.NotNil(t, extracted)
	assert.Equal(t, 2, *extracted)
}
