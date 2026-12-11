package cif

import (
	"bufio"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rowSiteHeader is conformerSiteHeader with a B-factor column.
const rowSiteHeader = conformerSiteHeader + "_atom_site.B_iso_or_equiv\n"

// rowAtom is one atom of rowSiteHeader in chain A (label and author), entity 1. An empty b writes
// "?"; model 0 is model 1.
type rowAtom struct {
	element, atom, alt, compound, labelSeq, authSeq, occupancy, b string
	model                                                         int
}

func rowText(atoms ...rowAtom) string {
	var text strings.Builder
	text.WriteString(rowSiteHeader)
	for id, atom := range atoms {
		model, authSeq, b := atom.model, atom.authSeq, atom.b
		if model == 0 {
			model = 1
		}
		if authSeq == "" {
			authSeq = atom.labelSeq
		}
		if b == "" {
			b = "?"
		}
		fmt.Fprintf(&text, "ATOM %d %s %s %s %s A 1 %s ? %s %s A %d %s\n",
			id+1, atom.element, atom.atom, atom.alt, atom.compound, atom.labelSeq, atom.occupancy, authSeq, model, b)
	}
	return text.String()
}

// pdbRowAtom writes one ATOM record with an alternate location, occupancy, B-factor and element.
func pdbRowAtom(serial int, atom, alt, compound, chain string, residue int, occupancy, b float64, element string) string {
	return fmt.Sprintf("%-6s%5d %-4s%1s%3s %1s%4d%1s   %8.3f%8.3f%8.3f%6.2f%6.2f          %2s\n",
		"ATOM", serial, atom, alt, compound, chain, residue, "", 0.0, 0.0, 0.0, occupancy, b, element)
}

// rowSummary writes a row as "asym seq comp alt key b=… occ=… count=…", values rounded to 3 places,
// "-" for a missing value.
func rowSummary(row ResidueRow) string {
	alt := row.AltID
	if alt == "" {
		alt = "*"
	}
	count := "-"
	if row.ConformerCount != nil {
		count = strconv.Itoa(*row.ConformerCount)
	}
	return fmt.Sprintf("%s %d %s %s %s b=%s occ=%s count=%s",
		row.LabelAsymID, row.LabelSeqID, row.LabelCompID, alt, row.Key, rounded(row.BIso), rounded(row.Occupancy), count)
}

func rowSummaries(rows ResidueRows) []string {
	summaries := make([]string, 0, len(rows.Rows))
	for _, row := range rows.Rows {
		summaries = append(summaries, rowSummary(row))
	}
	return summaries
}

// memberSummaries writes the member report's rows as "model asym seq comp alt owab=… occ=…".
func memberSummaries(rows ResidueRows) []string {
	summaries := []string{}
	for row := range rows.MemberRows() {
		alt := row.AltID
		if alt == "" {
			alt = "*"
		}
		summaries = append(summaries, fmt.Sprintf("%s %s %d %s %s owab=%s occ=%s",
			row.ModelNum, row.LabelAsymID, row.LabelSeqID, row.LabelCompID, alt, rounded(row.OWAB), rounded(row.AverageOccupancy)))
	}
	return summaries
}

func rounded(value *float64) string {
	if value == nil {
		return "-"
	}
	return strconv.FormatFloat(*value, 'f', 3, 64)
}

func Test_should_write_a_whole_residue_row_first_and_one_row_per_heavy_atom_letter_when_a_residue_is_split(t *testing.T) {
	// given: LYS 1 has shared N and CA, CB in conformers A and B, and a hydrogen with letter A; GLY 2
	// is not split.
	text := rowText(
		rowAtom{element: "N", atom: "N", alt: ".", compound: "LYS", labelSeq: "1", occupancy: "1.00", b: "10.0"},
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "LYS", labelSeq: "1", occupancy: "1.00", b: "12.0"},
		rowAtom{element: "C", atom: "CB", alt: "A", compound: "LYS", labelSeq: "1", occupancy: "0.60", b: "20.0"},
		rowAtom{element: "C", atom: "CB", alt: "B", compound: "LYS", labelSeq: "1", occupancy: "0.40", b: "30.0"},
		rowAtom{element: "H", atom: "HB2", alt: "A", compound: "LYS", labelSeq: "1", occupancy: "0.60", b: "99.0"},
		rowAtom{element: "N", atom: "N", alt: ".", compound: "GLY", labelSeq: "2", occupancy: "1.00", b: "8.0"},
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "GLY", labelSeq: "2", occupancy: "1.00", b: "9.0"},
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then: the whole-residue row weighs every heavy atom's B by its occupancy, (10 + 12 + 0.6×20 +
	// 0.4×30) / 3, and has no occupancy; each conformer row weighs only its letter's atoms and gives
	// their mean occupancy; the hydrogen adds nothing; conformer_count sits on the whole-residue row.
	assert.Equal(t, []string{
		"A 1 LYS * label b=15.333 occ=- count=2",
		"A 1 LYS A label b=20.000 occ=0.600 count=-",
		"A 1 LYS B label b=30.000 occ=0.400 count=-",
		"A 2 GLY * label b=8.500 occ=1.000 count=1",
	}, rowSummaries(rows))
	assert.Equal(t, 2, rows.Residues)
	assert.Equal(t, 2, rows.ConformerRows)
	assert.Zero(t, rows.Unnumbered)
	assert.True(t, rows.ConformerRowsWritten)
	assert.Equal(t, 1, rows.Members)
	assert.Empty(t, memberSummaries(rows), "a file with one model frame has no member report")
	first := rows.Rows[0]
	assert.Equal(t, "A", first.AuthAsymID)
	require.NotNil(t, first.AuthSeqID)
	assert.Equal(t, 1, *first.AuthSeqID)
	assert.Empty(t, first.InsCode)
}

func Test_should_write_conformer_rows_for_the_first_letters_and_keep_every_atom_in_the_whole_row_when_a_residue_passes_the_letter_limit(t *testing.T) {
	// given: one residue with maxAltPositionsPerResidue + 2 letters, the letter of index i at
	// B = i.
	atoms := make([]rowAtom, 0, maxAltPositionsPerResidue+2)
	bSum := 0
	for index := range maxAltPositionsPerResidue + 2 {
		atoms = append(atoms, rowAtom{
			element: "C", atom: "CB", alt: fmt.Sprintf("L%02d", index), compound: "LYS", labelSeq: "1",
			occupancy: "0.05", b: strconv.Itoa(index),
		})
		bSum += index
	}

	// when
	rows := readIndex(t, rowText(atoms...), FormatMMCIF).ResidueRows()

	// then: conformer rows for the first letters only; the whole-residue row still pools every atom.
	require.NotEmpty(t, rows.Rows)
	assert.Equal(t, maxAltPositionsPerResidue, rows.ConformerRows)
	require.NotNil(t, rows.Rows[0].BIso)
	assert.InDelta(t, float64(bSum)/float64(maxAltPositionsPerResidue+2), *rows.Rows[0].BIso, 1e-9)
	assert.Equal(t, "L15", rows.Rows[len(rows.Rows)-1].AltID)
}

func Test_should_stop_taking_residues_when_the_residue_limit_is_reached(t *testing.T) {
	// given: an accumulator that takes two residues, and three.
	accumulator := newConformerAccumulator()
	accumulator.maxResidues = 2

	// when
	for _, seq := range []string{"1", "2", "3"} {
		accumulator.addAtom(polymerAtom{
			firstModel: true, chain: "A", authSeqID: seq, compound: "GLY", labelAsymID: "A", labelSeqID: seq,
			atomName: "CA", element: "C", occupancy: "1.00", bIso: "10",
		})
	}

	// then: it stops at two and marks the read as over the limit, which ReadCoordinateIndex refuses,
	// so a file past the limit gets no rows at all.
	assert.True(t, accumulator.overflow)
	assert.Len(t, accumulator.residues, 2)
}

func Test_should_write_a_row_for_a_letter_but_not_count_it_when_its_occupancy_is_below_a_tenth(t *testing.T) {
	// given: conformer B of SER 3 has 0.05 occupancy.
	text := rowText(
		rowAtom{element: "C", atom: "OG", alt: "A", compound: "SER", labelSeq: "3", occupancy: "0.95", b: "10.0"},
		rowAtom{element: "C", atom: "OG", alt: "B", compound: "SER", labelSeq: "3", occupancy: "0.05", b: "40.0"},
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then: a consumer never counts rows to get conformer_count.
	assert.Equal(t, []string{
		"A 3 SER * label b=11.500 occ=- count=1",
		"A 3 SER A label b=10.000 occ=0.950 count=-",
		"A 3 SER B label b=40.000 occ=0.050 count=-",
	}, rowSummaries(rows))
}

func Test_should_write_no_conformer_row_for_a_letter_when_only_hydrogens_carry_it(t *testing.T) {
	// given
	text := rowText(
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "ALA", labelSeq: "4", occupancy: "1.00", b: "11.0"},
		rowAtom{element: "H", atom: "HA", alt: "A", compound: "ALA", labelSeq: "4", occupancy: "0.50", b: "15.0"},
		rowAtom{element: "H", atom: "HA", alt: "B", compound: "ALA", labelSeq: "4", occupancy: "0.50", b: "15.0"},
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then
	assert.Equal(t, []string{"A 4 ALA * label b=11.000 occ=1.000 count=1"}, rowSummaries(rows))
}

func Test_should_leave_a_value_out_when_no_heavy_atom_of_the_row_states_it(t *testing.T) {
	// given: conformer B of THR 5 states no B-factor.
	text := rowText(
		rowAtom{element: "O", atom: "OG1", alt: "A", compound: "THR", labelSeq: "5", occupancy: "0.50", b: "14.0"},
		rowAtom{element: "O", atom: "OG1", alt: "B", compound: "THR", labelSeq: "5", occupancy: "0.50"},
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then: the whole-residue mean takes the atoms that state a B-factor.
	assert.Equal(t, []string{
		"A 5 THR * label b=14.000 occ=- count=2",
		"A 5 THR A label b=14.000 occ=0.500 count=-",
		"A 5 THR B label b=- occ=0.500 count=-",
	}, rowSummaries(rows))
}

func Test_should_pool_every_members_heavy_atoms_by_occupancy_and_report_each_member_when_a_file_has_several_model_frames(t *testing.T) {
	// given: two frames; frame 2 moves VAL 6 and adds a residue the first frame does not have.
	text := rowText(
		rowAtom{element: "C", atom: "CB", alt: "A", compound: "VAL", labelSeq: "6", occupancy: "0.50", b: "10.0", model: 1},
		rowAtom{element: "C", atom: "CB", alt: "B", compound: "VAL", labelSeq: "6", occupancy: "0.50", b: "20.0", model: 1},
		rowAtom{element: "C", atom: "CB", alt: ".", compound: "VAL", labelSeq: "6", occupancy: "1.00", b: "30.0", model: 2},
		rowAtom{element: "C", atom: "CG1", alt: ".", compound: "VAL", labelSeq: "6", occupancy: "1.00", b: "60.0", model: 2},
		rowAtom{element: "H", atom: "HB", alt: ".", compound: "VAL", labelSeq: "6", occupancy: "1.00", b: "90.0", model: 2},
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "GLY", labelSeq: "7", occupancy: "1.00", b: "50.0", model: 2},
	)

	// when
	rows := readIndexWithMemberReport(t, text, FormatMMCIF).ResidueRows()

	// then: one row per residue of the first frame, b_iso pooled over both frames by occupancy,
	// (0.5×10 + 0.5×20 + 30 + 60) / 3, where equal frame weights would give 30; no conformer rows and,
	// as for every ensemble, no conformer_count.
	assert.Equal(t, []string{"A 6 VAL * label b=35.000 occ=- count=-"}, rowSummaries(rows))
	assert.False(t, rows.ConformerRowsWritten)
	assert.Zero(t, rows.ConformerRows)
	assert.Equal(t, 2, rows.Members)
	// and: the member report keys each member's residue as wwPDB does, one row per letter when the
	// member splits it; OWAB divides by the atom count, (0.5×10 + 0.5×20) / 2, and every letter row
	// repeats the residue's values. As in wwPDB's report, the member's hydrogen counts in its OWAB,
	// (30 + 60 + 90) / 3, but not in its average occupancy.
	assert.Equal(t, []string{
		"1 A 6 VAL A owab=7.500 occ=0.500",
		"1 A 6 VAL B owab=7.500 occ=0.500",
		"2 A 6 VAL * owab=60.000 occ=1.000",
	}, memberSummaries(rows))
	assert.Empty(t, rows.MemberRowsWarning())
}

func Test_should_keep_no_member_sums_and_give_the_same_rows_when_a_read_asks_for_no_member_report(t *testing.T) {
	// given: a file with two model frames, split in the first.
	text := rowText(
		rowAtom{element: "C", atom: "CB", alt: "A", compound: "VAL", labelSeq: "6", occupancy: "0.50", b: "10.0", model: 1},
		rowAtom{element: "C", atom: "CB", alt: "B", compound: "VAL", labelSeq: "6", occupancy: "0.50", b: "20.0", model: 1},
		rowAtom{element: "C", atom: "CB", alt: ".", compound: "VAL", labelSeq: "6", occupancy: "1.00", b: "30.0", model: 2},
		rowAtom{element: "H", atom: "HB", alt: ".", compound: "VAL", labelSeq: "6", occupancy: "1.00", b: "90.0", model: 2},
	)

	// when: read without and with the member report
	without := readIndex(t, text, FormatMMCIF)
	with := readIndexWithMemberReport(t, text, FormatMMCIF)

	// then: the read without it keeps no per-frame sums or frames, and gives the same rows with no
	// report and no warning.
	for _, residue := range without.conformerTally.residues {
		assert.Empty(t, residue.members)
	}
	assert.Empty(t, without.conformerTally.frames)
	assert.Zero(t, without.conformerTally.memberEntries)
	rows := without.ResidueRows()
	assert.Equal(t, rowSummaries(with.ResidueRows()), rowSummaries(rows))
	assert.Equal(t, 2, rows.Members)
	assert.Empty(t, memberSummaries(rows))
	assert.Empty(t, rows.MemberRowsWarning())
	assert.NotEmpty(t, memberSummaries(with.ResidueRows()))
}

func Test_should_report_owab_over_every_atom_and_occupancy_over_every_atom_but_hydrogen_when_a_member_has_hydrogens_and_deuteriums(t *testing.T) {
	// given: two frames. In frame 1, ALA 1 has a heavy atom, a hydrogen at 0.5 and a deuterium at
	// 0, and GLY 2 a heavy atom; in frame 2, ALA 1 has a heavy atom and GLY 2 only a hydrogen.
	text := rowText(
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "ALA", labelSeq: "1", occupancy: "1.00", b: "10.0", model: 1},
		rowAtom{element: "H", atom: "HA", alt: ".", compound: "ALA", labelSeq: "1", occupancy: "0.50", b: "40.0", model: 1},
		rowAtom{element: "D", atom: "DB1", alt: ".", compound: "ALA", labelSeq: "1", occupancy: "0.00", b: "20.0", model: 1},
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "GLY", labelSeq: "2", occupancy: "1.00", b: "12.0", model: 1},
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "ALA", labelSeq: "1", occupancy: "1.00", b: "14.0", model: 2},
		rowAtom{element: "H", atom: "HA2", alt: ".", compound: "GLY", labelSeq: "2", occupancy: "1.00", b: "30.0", model: 2},
	)

	// when
	rows := readIndexWithMemberReport(t, text, FormatMMCIF).ResidueRows()

	// then: ALA 1's OWAB in frame 1 counts all three atoms, (10 + 0.5×40 + 0×20) / 3; its average
	// occupancy leaves the hydrogen out and keeps the deuterium, (1 + 0) / 2. GLY 2 has no row in
	// frame 2, which has only its hydrogen.
	assert.Equal(t, []string{
		"1 A 1 ALA * owab=10.000 occ=0.500",
		"1 A 2 GLY * owab=12.000 occ=1.000",
		"2 A 1 ALA * owab=14.000 occ=1.000",
	}, memberSummaries(rows))
	// and: the whole-residue rows still take heavy atoms only.
	assert.Equal(t, []string{
		"A 1 ALA * label b=12.000 occ=- count=-",
		"A 2 GLY * label b=12.000 occ=- count=-",
	}, rowSummaries(rows))
}

func Test_should_pass_over_a_member_of_hydrogens_only_when_its_frame_is_not_listed(t *testing.T) {
	// given: LYS 1 has members in frames 0, 1 and 2; frame 1 holds only a hydrogen, and no residue
	// has a heavy atom there, so the report does not list it.
	member := func(frame int, element string, b string) memberSums {
		sums := memberSums{frame: frame}
		sums.add(polymerAtom{element: element, occupancy: "1", bIso: b})
		return sums
	}
	rows := ResidueRows{report: &memberReport{
		frames: []frameModel{{0, "1"}, {2, "3"}},
		residues: []reportResidue{
			{labelAsymID: "A", labelSeqID: 1, labelCompID: "LYS", members: []memberSums{
				member(0, "C", "10"), member(1, "H", "50"), member(2, "C", "30"),
			}},
		},
	}}

	// when
	summaries := memberSummaries(rows)

	// then: each listed frame gets the member of its own frame.
	assert.Equal(t, []string{
		"1 A 1 LYS * owab=10.000 occ=1.000",
		"3 A 1 LYS * owab=30.000 occ=1.000",
	}, summaries)
}

func Test_should_tell_a_hydrogen_from_a_deuterium_by_element_or_atom_name(t *testing.T) {
	// given
	cases := []struct {
		element, atomName string
		hydrogen, protium bool
	}{
		{element: "H", atomName: "HA", hydrogen: true, protium: true},
		{element: "D", atomName: "DA", hydrogen: true, protium: false},
		{element: "C", atomName: "CA", hydrogen: false, protium: false},
		{element: "", atomName: "1HB", hydrogen: true, protium: true},
		{element: "", atomName: " DG1", hydrogen: true, protium: false},
		{element: "", atomName: "CD1", hydrogen: false, protium: false},
	}
	for _, tc := range cases {
		// when
		hydrogen, protium := isHydrogenAtom(tc.element, tc.atomName), isProtiumAtom(tc.element, tc.atomName)

		// then
		assert.Equal(t, tc.hydrogen, hydrogen, "%q %q", tc.element, tc.atomName)
		assert.Equal(t, tc.protium, protium, "%q %q", tc.element, tc.atomName)
	}
}

func Test_should_give_no_author_numbering_when_an_mmcif_file_writes_no_auth_seq_id(t *testing.T) {
	// given: label numbering only; the reader indexes such rows by their label_seq_id.
	text := rowText(
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "GLY", labelSeq: "3", authSeq: "?", occupancy: "1.00", b: "12.0"},
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "ALA", labelSeq: "4", authSeq: "40", occupancy: "1.00", b: "13.0"},
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then: the label number is not reported as an author number.
	require.Len(t, rows.Rows, 2)
	assert.Equal(t, 3, rows.Rows[0].LabelSeqID)
	assert.Nil(t, rows.Rows[0].AuthSeqID)
	assert.Empty(t, rows.Rows[0].AuthAsymID)
	require.NotNil(t, rows.Rows[1].AuthSeqID)
	assert.Equal(t, 40, *rows.Rows[1].AuthSeqID)
	assert.Equal(t, "A", rows.Rows[1].AuthAsymID)
}

func Test_should_keep_two_residue_types_at_one_position_as_two_rows_when_the_position_is_microheterogeneous(t *testing.T) {
	// given
	text := rowText(
		rowAtom{element: "C", atom: "CB", alt: "A", compound: "SER", labelSeq: "8", occupancy: "0.50", b: "10.0"},
		rowAtom{element: "C", atom: "CB", alt: "B", compound: "ALA", labelSeq: "8", occupancy: "0.50", b: "20.0"},
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then
	assert.Equal(t, []string{
		"A 8 ALA * label b=20.000 occ=- count=1",
		"A 8 ALA B label b=20.000 occ=0.500 count=-",
		"A 8 SER * label b=10.000 occ=- count=1",
		"A 8 SER A label b=10.000 occ=0.500 count=-",
	}, rowSummaries(rows))
}

func Test_should_number_pdb_format_residues_through_the_mapping_and_leave_one_out_when_the_mapping_lacks_it(t *testing.T) {
	// given: the scheme knows LYS 10 and ARG 11 of chain A; GLY 12 is not in it.
	mapping := readMapping(t, `data_X
loop_
_pdbx_poly_seq_scheme.asym_id
_pdbx_poly_seq_scheme.entity_id
_pdbx_poly_seq_scheme.seq_id
_pdbx_poly_seq_scheme.mon_id
_pdbx_poly_seq_scheme.pdb_seq_num
_pdbx_poly_seq_scheme.auth_seq_num
_pdbx_poly_seq_scheme.pdb_mon_id
_pdbx_poly_seq_scheme.pdb_strand_id
_pdbx_poly_seq_scheme.pdb_ins_code
B 1 1 LYS 10 10 LYS A .
B 1 2 ARG 11 11 ARG A .
`)
	pdb := pdbRowAtom(1, "CB", "A", "LYS", "A", 10, 0.5, 10, "C") +
		pdbRowAtom(2, "CB", "B", "LYS", "A", 10, 0.5, 20, "C") +
		pdbRowAtom(3, "CB", "", "ARG", "A", 11, 1.0, 30, "C") +
		pdbRowAtom(4, "CA", "", "GLY", "A", 12, 1.0, 40, "C") + "END\n"
	index := readIndex(t, pdb, FormatPDB)

	// when
	unmapped := index.ResidueRows()
	rows := index.Mapped(mapping).ResidueRows()

	// then: without a mapping no residue has label numbering; with it, the scheme's label chain and
	// numbers, the file's author numbering on every row.
	assert.Empty(t, unmapped.Rows)
	assert.Equal(t, 3, unmapped.Unnumbered)
	assert.Equal(t, []string{
		"B 1 LYS * mapped b=15.000 occ=- count=2",
		"B 1 LYS A mapped b=10.000 occ=0.500 count=-",
		"B 1 LYS B mapped b=20.000 occ=0.500 count=-",
		"B 2 ARG * mapped b=30.000 occ=1.000 count=1",
	}, rowSummaries(rows))
	assert.Equal(t, 1, rows.Unnumbered)
	assert.Equal(t, "1 residues were left out of the residue rows: they have no integer label residue number (no mapping through the deposited mmCIF covered them)", rows.UnnumberedWarning())
	for _, row := range rows.Rows {
		assert.Equal(t, "A", row.AuthAsymID)
		require.NotNil(t, row.AuthSeqID)
	}
	assert.Equal(t, 10, *rows.Rows[0].AuthSeqID)
	assert.Equal(t, 11, *rows.Rows[3].AuthSeqID)
}

func Test_should_pool_every_member_by_occupancy_and_report_the_model_numbers_when_a_pdb_format_file_has_several(t *testing.T) {
	// given: LYS 10 has two heavy atoms in MODEL 3 and one at half occupancy in MODEL 12.
	mapping := readMapping(t, `data_X
loop_
_pdbx_poly_seq_scheme.asym_id
_pdbx_poly_seq_scheme.entity_id
_pdbx_poly_seq_scheme.seq_id
_pdbx_poly_seq_scheme.mon_id
_pdbx_poly_seq_scheme.pdb_seq_num
_pdbx_poly_seq_scheme.auth_seq_num
_pdbx_poly_seq_scheme.pdb_mon_id
_pdbx_poly_seq_scheme.pdb_strand_id
_pdbx_poly_seq_scheme.pdb_ins_code
A 1 1 LYS 10 10 LYS A .
`)
	pdb := "MODEL        3\n" +
		pdbRowAtom(1, "CA", "", "LYS", "A", 10, 1.0, 10, "C") +
		pdbRowAtom(2, "CB", "", "LYS", "A", 10, 1.0, 20, "C") +
		"ENDMDL\nMODEL       12\n" +
		pdbRowAtom(1, "CA", "", "LYS", "A", 10, 0.5, 30, "C") +
		"ENDMDL\nEND\n"

	// when
	rows := readIndexWithMemberReport(t, pdb, FormatPDB).Mapped(mapping).ResidueRows()

	// then: (10 + 20 + 0.5×30) / 2.5; the report keys each member by its MODEL serial.
	assert.Equal(t, []string{"A 1 LYS * mapped b=18.000 occ=- count=-"}, rowSummaries(rows))
	assert.Equal(t, []string{
		"3 A 1 LYS * owab=15.000 occ=1.000",
		"12 A 1 LYS * owab=15.000 occ=0.500",
	}, memberSummaries(rows))
}

// qfit6LLXWholeResidueB is the whole-residue b_iso of conformers/qfit_6llx.pdb, by author residue
// number: sum(occupancy x B) / sum(occupancy) over each residue's heavy atoms. SER 177 has three
// atoms at 1.00, three of letter A at 0.08 and three of letter B at 0.92. website/test/
// structure-tracks.test.cjs pins its B track to the same numbers on the same file.
var qfit6LLXWholeResidueB = map[int]float64{175: 6.695, 176: 6.45375, 177: 7.2062, 178: 6.05, 179: 84.07 / 12}

func Test_should_give_the_whole_residue_b_the_website_draws_when_reading_a_qfit_pdb_file(t *testing.T) {
	// given: the qFit PDB file, numbered through its entry's scheme.
	mapping := readMapping(t, `data_6LLX
loop_
_pdbx_poly_seq_scheme.asym_id
_pdbx_poly_seq_scheme.entity_id
_pdbx_poly_seq_scheme.seq_id
_pdbx_poly_seq_scheme.mon_id
_pdbx_poly_seq_scheme.pdb_seq_num
_pdbx_poly_seq_scheme.auth_seq_num
_pdbx_poly_seq_scheme.pdb_mon_id
_pdbx_poly_seq_scheme.pdb_strand_id
_pdbx_poly_seq_scheme.pdb_ins_code
A 1 1 LEU 175 175 LEU A .
A 1 2 LEU 176 176 LEU A .
A 1 3 SER 177 177 SER A .
A 1 4 ALA 178 178 ALA A .
A 1 5 TYR 179 179 TYR A .
`)

	// when
	rows := readIndex(t, readFixture(t, "conformers/qfit_6llx.pdb"), FormatPDB).Mapped(mapping).ResidueRows()

	// then
	whole := map[int]float64{}
	for _, row := range rows.Rows {
		if row.AltID == "" {
			require.NotNil(t, row.AuthSeqID)
			require.NotNil(t, row.BIso)
			whole[*row.AuthSeqID] = *row.BIso
		}
	}
	require.Len(t, whole, len(qfit6LLXWholeResidueB))
	for residue, want := range qfit6LLXWholeResidueB {
		assert.InDelta(t, want, whole[residue], 1e-4, "residue %d", residue)
	}
}

func Test_should_weigh_b_by_occupancy_and_leave_an_atom_out_of_a_value_it_does_not_state(t *testing.T) {
	// given: atoms with both values, without a B-factor, without an occupancy, with a negative
	// occupancy, and at zero occupancy.
	var sums valueSums
	for _, atom := range []polymerAtom{
		{occupancy: "1", bIso: "10"},
		{occupancy: "0.5", bIso: ""},
		{occupancy: "", bIso: "99"},
		{occupancy: "-1", bIso: "50"},
		{occupancy: "0.5", bIso: "40"},
		{occupancy: "0", bIso: "70"},
	} {
		sums.add(atom)
	}

	// when
	weighted, owab, occupancy := sums.weightedMeanB(), sums.owab(), sums.meanOccupancy()

	// then: weighted (10 + 0.5×40 + 0×70) / 1.5; OWAB divides the same sum by the 3 atoms that state
	// both; the mean occupancy takes the 4 atoms with an occupancy of 0 or more.
	require.NotNil(t, weighted)
	require.NotNil(t, owab)
	require.NotNil(t, occupancy)
	assert.InDelta(t, 20, *weighted, 1e-9)
	assert.InDelta(t, 10, *owab, 1e-9)
	assert.InDelta(t, 0.5, *occupancy, 1e-9)
}

func Test_should_give_no_weighted_b_when_every_atom_has_zero_occupancy(t *testing.T) {
	// given
	var sums valueSums
	sums.add(polymerAtom{occupancy: "0", bIso: "10"})

	// when
	weighted, owab := sums.weightedMeanB(), sums.owab()

	// then: no weight to divide by; OWAB still divides by the atom count.
	assert.Nil(t, weighted)
	require.NotNil(t, owab)
	assert.Zero(t, *owab)
}

func Test_should_give_a_residue_without_letters_its_mean_heavy_atom_occupancy_when_it_is_modelled_once_at_partial_occupancy(t *testing.T) {
	// given: SER 3 is modelled once, its heavy atoms at 0.60, 0.60 and 0.40, a hydrogen at 0.10; LYS 4
	// is split.
	text := rowText(
		rowAtom{element: "N", atom: "N", alt: ".", compound: "SER", labelSeq: "3", occupancy: "0.60", b: "20.0"},
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "SER", labelSeq: "3", occupancy: "0.60", b: "22.0"},
		rowAtom{element: "O", atom: "OG", alt: ".", compound: "SER", labelSeq: "3", occupancy: "0.40", b: "30.0"},
		rowAtom{element: "H", atom: "HG", alt: ".", compound: "SER", labelSeq: "3", occupancy: "0.10", b: "40.0"},
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "LYS", labelSeq: "4", occupancy: "1.00", b: "10.0"},
		rowAtom{element: "C", atom: "CB", alt: "A", compound: "LYS", labelSeq: "4", occupancy: "0.70", b: "20.0"},
		rowAtom{element: "C", atom: "CB", alt: "B", compound: "LYS", labelSeq: "4", occupancy: "0.30", b: "40.0"},
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then: SER 3's whole-residue row gives the mean occupancy of its heavy atoms, (0.6 + 0.6 + 0.4) / 3
	// (as wwPDB's average_occupancy, which leaves hydrogens out), and b_iso (0.6×20 + 0.6×22 + 0.4×30) / 1.6; LYS
	// 4's whole-residue row has none, its occupancy is on its conformer rows.
	assert.Equal(t, []string{
		"A 3 SER * label b=23.250 occ=0.533 count=1",
		"A 4 LYS * label b=18.000 occ=- count=2",
		"A 4 LYS A label b=20.000 occ=0.700 count=-",
		"A 4 LYS B label b=40.000 occ=0.300 count=-",
	}, rowSummaries(rows))
}

func Test_should_give_no_b_and_occupancy_zero_when_every_heavy_atom_of_a_residue_without_letters_has_occupancy_zero(t *testing.T) {
	// given: GLY 4 is modelled at occupancy 0.
	text := rowText(
		rowAtom{element: "N", atom: "N", alt: ".", compound: "GLY", labelSeq: "4", occupancy: "0.00", b: "10.0"},
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "GLY", labelSeq: "4", occupancy: "0.00", b: "12.0"},
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then: the occupancies sum to 0, so there is no weighted B; the mean occupancy is 0.
	assert.Equal(t, []string{"A 4 GLY * label b=- occ=0.000 count=1"}, rowSummaries(rows))
}

func Test_should_give_no_occupancy_and_pool_over_the_member_count_when_a_file_has_several_model_frames(t *testing.T) {
	// given: three frames of ALA 1, modelled once in each.
	text := rowText(
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "ALA", labelSeq: "1", occupancy: "1.00", b: "10.0", model: 1},
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "ALA", labelSeq: "1", occupancy: "1.00", b: "20.0", model: 2},
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "ALA", labelSeq: "1", occupancy: "1.00", b: "60.0", model: 3},
	)

	// when
	index := readIndex(t, text, FormatMMCIF)
	rows := index.ResidueRows()

	// then: an ensemble's whole-residue row has no occupancy, and its rows pool the file's member count,
	// the number its model's member_count holds.
	assert.Equal(t, []string{"A 1 ALA * label b=30.000 occ=- count=-"}, rowSummaries(rows))
	require.NotNil(t, index.MemberCount())
	assert.Equal(t, 3, *index.MemberCount())
	assert.Equal(t, *index.MemberCount(), rows.Members)
}

func Test_should_take_the_member_count_only_when_the_members_are_model_frames(t *testing.T) {
	// given
	cases := []struct {
		name    string
		members *Members
		want    int
	}{
		{name: "no members", members: nil, want: 1},
		{name: "model frames", members: &Members{Count: 5, Source: MembersFromModelFrames}, want: 5},
		{name: "altloc letters", members: &Members{Count: 4, Source: MembersFromAltlocLetters, Letters: []string{"A", "B", "C", "D"}}, want: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// when
			got := rowMembers(tc.members, 1)

			// then
			assert.Equal(t, tc.want, got)
		})
	}
}

func Test_should_panic_when_the_member_source_is_unknown(t *testing.T) {
	// given
	members := &Members{Count: 2, Source: "frames_and_letters"}

	// when, then
	assert.PanicsWithValue(t, "unknown member source: frames_and_letters", func() { rowMembers(members, 2) })
}

func Test_should_pool_the_members_of_two_parts_of_a_residue_frame_by_frame_when_merging_them(t *testing.T) {
	// given: one part in frames 0 and 2, the other in frames 0, 1 and 3, with letters in frame 0.
	part := func(frames ...int) []memberSums {
		members := make([]memberSums, 0, len(frames))
		for _, frame := range frames {
			members = append(members, memberSums{frame: frame})
		}
		return members
	}
	left, right := part(0, 2), part(0, 1, 3)
	left[0].add(polymerAtom{occupancy: "1", bIso: "10", altID: "B"})
	right[0].add(polymerAtom{occupancy: "1", bIso: "30", altID: "A"})
	right[0].add(polymerAtom{occupancy: "1", bIso: "50", altID: "B"})

	// when
	merged := mergeMembers(left, right)

	// then: one entry per frame in order; frame 0 pools both parts' atoms and letters.
	frames := make([]int, 0, len(merged))
	for _, member := range merged {
		frames = append(frames, member.frame)
	}
	assert.Equal(t, []int{0, 1, 2, 3}, frames)
	owab := merged[0].every.owab()
	require.NotNil(t, owab)
	assert.InDelta(t, 30, *owab, 1e-9)
	assert.Equal(t, []string{"B", "A"}, merged[0].letters)
	assert.Equal(t, []string{"B"}, left[0].letters, "merging leaves the parts as they were")
}

func Test_should_write_each_frames_residues_in_row_order_when_residues_have_members_in_different_frames(t *testing.T) {
	// given: a sparse report. LYS 1 has members in frames 0 and 5, GLY 2 in frames 2 and 5 (split
	// there), ALA 3 in frame 9 only; frame 7 has no residue kept.
	member := func(frame int, b string, letters ...string) memberSums {
		sums := memberSums{frame: frame}
		if len(letters) == 0 {
			sums.add(polymerAtom{occupancy: "1", bIso: b})
		}
		for _, letter := range letters {
			sums.add(polymerAtom{occupancy: "0.5", bIso: b, altID: letter})
		}
		return sums
	}
	rows := ResidueRows{report: &memberReport{
		frames: []frameModel{{0, "1"}, {2, "3"}, {5, "6"}, {7, "8"}, {9, "10"}},
		residues: []reportResidue{
			{labelAsymID: "A", labelSeqID: 1, labelCompID: "LYS", members: []memberSums{member(0, "10"), member(5, "11")}},
			{labelAsymID: "A", labelSeqID: 2, labelCompID: "GLY", members: []memberSums{member(2, "20"), member(5, "22", "B", "A")}},
			{labelAsymID: "A", labelSeqID: 3, labelCompID: "ALA", members: []memberSums{member(9, "30")}},
		},
	}}

	// when
	summaries := memberSummaries(rows)

	// then: frame by frame, each frame's residues in row order, a split one by letter.
	assert.Equal(t, []string{
		"1 A 1 LYS * owab=10.000 occ=1.000",
		"3 A 2 GLY * owab=20.000 occ=1.000",
		"6 A 1 LYS * owab=11.000 occ=1.000",
		"6 A 2 GLY A owab=11.000 occ=0.500",
		"6 A 2 GLY B owab=11.000 occ=0.500",
		"10 A 3 ALA * owab=30.000 occ=1.000",
	}, summaries)
}

func Test_should_pool_the_parts_of_a_residue_and_their_members_when_they_are_numbered_differently(t *testing.T) {
	// given: phenix-style rows of one residue in two frames, some with a label_seq_id and some with
	// "?"; the scheme maps author residue 1 to label residue 1.
	mapping := readMapping(t, `data_X
loop_
_pdbx_poly_seq_scheme.asym_id
_pdbx_poly_seq_scheme.entity_id
_pdbx_poly_seq_scheme.seq_id
_pdbx_poly_seq_scheme.mon_id
_pdbx_poly_seq_scheme.pdb_seq_num
_pdbx_poly_seq_scheme.auth_seq_num
_pdbx_poly_seq_scheme.pdb_mon_id
_pdbx_poly_seq_scheme.pdb_strand_id
_pdbx_poly_seq_scheme.pdb_ins_code
A 1 1 DA 1 1 DA A .
`)
	text := rowText(
		rowAtom{element: "C", atom: "C1'", alt: ".", compound: "DA", labelSeq: "1", occupancy: "1.00", b: "10.0", model: 1},
		rowAtom{element: "C", atom: "C2'", alt: ".", compound: "DA", labelSeq: "1", occupancy: "1.00", b: "20.0", model: 1},
		rowAtom{element: "C", atom: "C3'", alt: ".", compound: "DA", labelSeq: "?", authSeq: "1", occupancy: "1.00", b: "60.0", model: 1},
		rowAtom{element: "C", atom: "C1'", alt: ".", compound: "DA", labelSeq: "1", occupancy: "1.00", b: "40.0", model: 2},
		rowAtom{element: "C", atom: "C3'", alt: ".", compound: "DA", labelSeq: "?", authSeq: "1", occupancy: "1.00", b: "80.0", model: 2},
	)

	// when
	rows := readIndexWithMemberReport(t, text, FormatMMCIF).Mapped(mapping).ResidueRows()

	// then: every heavy atom of both frames pooled, (10 + 20 + 60 + 40 + 80) / 5, however the rows
	// were numbered; each member pools the parts' atoms of its frame.
	assert.Equal(t, []string{"A 1 DA * mapped b=42.000 occ=- count=-"}, rowSummaries(rows))
	assert.Equal(t, []string{
		"1 A 1 DA * owab=30.000 occ=1.000",
		"2 A 1 DA * owab=60.000 occ=1.000",
	}, memberSummaries(rows))
}

func Test_should_merge_the_sums_of_a_mapped_residue_when_the_file_has_label_rows_of_the_same_residue(t *testing.T) {
	// given: phenix-style rows of one residue, some with a label_seq_id and some with "?"; the scheme
	// maps author residue 1 to label residue 1.
	mapping := readMapping(t, `data_X
loop_
_pdbx_poly_seq_scheme.asym_id
_pdbx_poly_seq_scheme.entity_id
_pdbx_poly_seq_scheme.seq_id
_pdbx_poly_seq_scheme.mon_id
_pdbx_poly_seq_scheme.pdb_seq_num
_pdbx_poly_seq_scheme.auth_seq_num
_pdbx_poly_seq_scheme.pdb_mon_id
_pdbx_poly_seq_scheme.pdb_strand_id
_pdbx_poly_seq_scheme.pdb_ins_code
A 1 1 DA 1 1 DA A .
`)
	text := rowText(
		rowAtom{element: "C", atom: "C1'", alt: "A", compound: "DA", labelSeq: "1", occupancy: "0.50", b: "10.0"},
		rowAtom{element: "C", atom: "C2'", alt: "B", compound: "DA", labelSeq: "?", authSeq: "1", occupancy: "0.50", b: "30.0"},
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).Mapped(mapping).ResidueRows()

	// then
	assert.Equal(t, []string{
		"A 1 DA * mapped b=20.000 occ=- count=2",
		"A 1 DA A mapped b=10.000 occ=0.500 count=-",
		"A 1 DA B mapped b=30.000 occ=0.500 count=-",
	}, rowSummaries(rows))
}

func Test_should_number_every_residue_through_the_mapping_when_an_mmcif_file_writes_no_label_seq_id(t *testing.T) {
	// given: a qFit-style mmCIF whose rows all write "?" for label_seq_id, as 194L's qFit model does;
	// the scheme maps author residues 5 and 6 to label residues 1 and 2.
	mapping := readMapping(t, `data_X
loop_
_pdbx_poly_seq_scheme.asym_id
_pdbx_poly_seq_scheme.seq_id
_pdbx_poly_seq_scheme.mon_id
_pdbx_poly_seq_scheme.pdb_seq_num
_pdbx_poly_seq_scheme.pdb_mon_id
_pdbx_poly_seq_scheme.pdb_strand_id
_pdbx_poly_seq_scheme.pdb_ins_code
A 1 LYS 5 LYS A .
A 2 GLY 6 GLY A .
`)
	text := rowText(
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "LYS", labelSeq: "?", authSeq: "5", occupancy: "1.00", b: "10.0"},
		rowAtom{element: "C", atom: "CB", alt: "A", compound: "LYS", labelSeq: "?", authSeq: "5", occupancy: "0.70", b: "20.0"},
		rowAtom{element: "C", atom: "CB", alt: "B", compound: "LYS", labelSeq: "?", authSeq: "5", occupancy: "0.30", b: "40.0"},
		rowAtom{element: "C", atom: "CA", alt: ".", compound: "GLY", labelSeq: "?", authSeq: "6", occupancy: "1.00", b: "15.0"},
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).Mapped(mapping).ResidueRows()

	// then: every residue has mapped label numbering, and none is left out.
	assert.Equal(t, []string{
		"A 1 LYS * mapped b=18.000 occ=- count=2",
		"A 1 LYS A mapped b=20.000 occ=0.700 count=-",
		"A 1 LYS B mapped b=40.000 occ=0.300 count=-",
		"A 2 GLY * mapped b=15.000 occ=1.000 count=1",
	}, rowSummaries(rows))
	assert.Zero(t, rows.Unnumbered)
}

func Test_should_leave_a_residue_out_of_the_rows_when_the_mapping_gives_it_the_label_residue_of_another(t *testing.T) {
	// given: the deposited scheme gives author residue 10 label A 1, but this file's own label A 1 is
	// author residue 20, and residue 10 has no label number.
	mapping := readMapping(t, `data_X
loop_
_pdbx_poly_seq_scheme.asym_id
_pdbx_poly_seq_scheme.seq_id
_pdbx_poly_seq_scheme.mon_id
_pdbx_poly_seq_scheme.pdb_seq_num
_pdbx_poly_seq_scheme.pdb_mon_id
_pdbx_poly_seq_scheme.pdb_strand_id
_pdbx_poly_seq_scheme.pdb_ins_code
A 1 LYS 10 LYS A .
`)
	text := rowText(
		rowAtom{element: "C", atom: "CB", alt: ".", compound: "LYS", labelSeq: "1", authSeq: "20", occupancy: "1.00", b: "10.0"},
		rowAtom{element: "C", atom: "CB", alt: ".", compound: "LYS", labelSeq: ".", authSeq: "10", occupancy: "1.00", b: "30.0"},
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).Mapped(mapping).ResidueRows()

	// then: label A 1 keeps its own values only; residue 10 keeps author numbering, so it has no row
	// and is counted as left out.
	assert.Equal(t, []string{"A 1 LYS * label b=10.000 occ=1.000 count=1"}, rowSummaries(rows))
	assert.Equal(t, 1, rows.Unnumbered)
}

func Test_should_give_each_residue_the_conformer_count_the_histogram_counts_when_reading_real_files(t *testing.T) {
	cases := []struct {
		name, file, mapping string
		format              StructureFormat
	}{
		{name: "qFit mmCIF", file: "conformers/qfit_4hxp.cif", format: FormatMMCIF},
		{name: "qFit DNA with ? labels", file: "conformers/qfit_3sjm_dna.cif", format: FormatMMCIF},
		{name: "altloc ensemble", file: "conformers/altloc_ensemble_44PS.cif", format: FormatMMCIF},
		{name: "deposited", file: "conformers/deposited_7TDY.cif", format: FormatMMCIF},
		{name: "pdb format through the mapping", file: "1A62.pdb", mapping: "1A62.cif", format: FormatPDB},
		{name: "pdb format through the mapping 2", file: "6OIM.pdb", mapping: "6OIM.cif", format: FormatPDB},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			// given
			index := readIndex(t, readFixture(t, testCase.file), testCase.format)
			if testCase.mapping != "" {
				index = index.Mapped(readMapping(t, readFixture(t, testCase.mapping)))
			}

			// when
			rows := index.ResidueRows()

			// then: the whole-residue rows of a type and count add up to the histogram's rows, less the
			// residues left out for lack of label numbering.
			histogram := map[string]int{}
			for _, row := range index.Conformers.Rows {
				histogram[fmt.Sprintf("%s %d", row.ResidueType, row.ConformerCount)] += row.Residues
			}
			fromRows := map[string]int{}
			for _, row := range rows.Rows {
				if row.AltID == "" && row.ConformerCount != nil {
					fromRows[fmt.Sprintf("%s %d", row.LabelCompID, *row.ConformerCount)]++
				}
			}
			assert.Equal(t, index.Conformers.Residues, rows.Residues+rows.Unnumbered)
			if rows.Unnumbered == 0 {
				assert.Equal(t, histogram, fromRows)
			}
			assert.NotEmpty(t, rows.Rows)
			assertRowOrder(t, rows)
		})
	}
}

// assertRowOrder checks that rows are in label order with each residue's whole-residue row first.
func assertRowOrder(t *testing.T, rows ResidueRows) {
	t.Helper()
	for index := 1; index < len(rows.Rows); index++ {
		previous, row := rows.Rows[index-1], rows.Rows[index]
		sameResidue := previous.LabelAsymID == row.LabelAsymID && previous.LabelSeqID == row.LabelSeqID && previous.LabelCompID == row.LabelCompID
		if sameResidue {
			require.NotEmpty(t, row.AltID, "only the first row of a residue has no letter: %s", rowSummary(row))
			require.Less(t, previous.AltID, row.AltID)
			continue
		}
		require.Empty(t, row.AltID, "a residue starts with its whole-residue row: %s", rowSummary(row))
		order := strings.Compare(previous.LabelAsymID, row.LabelAsymID)
		if order == 0 {
			order = previous.LabelSeqID - row.LabelSeqID
		}
		if order == 0 {
			order = strings.Compare(previous.LabelCompID, row.LabelCompID)
		}
		require.Negative(t, order, "%s before %s", rowSummary(previous), rowSummary(row))
	}
}

func Test_should_match_qfits_b_factor_script_where_a_residues_atoms_share_one_occupancy_when_reading_a_qfit_model(t *testing.T) {
	// given: a qFit mmCIF. qFit's scripts/post/b_factor.py takes the ATOM records, drops element H,
	// and averages B over (chain, residue number, insertion code), every alternate location pooled,
	// unweighted; expected re-implements it on the file's own lines.
	text := readFixture(t, "conformers/qfit_4hxp.cif")
	expected := qfitResidueB(t, text)

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then: where every heavy atom of a residue has one occupancy, the weighted mean is qFit's mean;
	// elsewhere the two differ, and the difference is logged (the difference report: a comparison,
	// not a target).
	compared, equalWeights := 0, 0
	sumDifference, maxDifference := 0.0, 0.0
	var overOne []string
	occupancies := conformerOccupancies(rows)
	for _, row := range rows.Rows {
		if row.AltID != "" {
			continue
		}
		key := fmt.Sprintf("%s %d %s", row.AuthAsymID, *row.AuthSeqID, row.InsCode)
		want, known := expected[key]
		require.True(t, known, "residue %s", key)
		require.NotNil(t, row.BIso)
		compared++
		if want.oneOccupancy {
			assert.InDelta(t, want.meanB, *row.BIso, 1e-9, key)
			equalWeights++
			continue
		}
		difference := math.Abs(*row.BIso - want.meanB)
		sumDifference += difference
		maxDifference = max(maxDifference, difference)
		if difference > 1 {
			overOne = append(overOne, fmt.Sprintf("%s %s Δ %.2f (%s)", key, row.LabelCompID, difference,
				occupancies[fmt.Sprintf("%s %d", row.LabelAsymID, row.LabelSeqID)]))
		}
	}
	assert.Equal(t, len(expected), compared)
	assert.Positive(t, equalWeights)
	t.Logf("difference report, weighted_mean vs b_factor.py: %d residues, %d with one occupancy (equal), %d with several: mean |Δ| %.3f, max |Δ| %.3f, %d over 1 Å²",
		compared, equalWeights, compared-equalWeights, sumDifference/float64(max(1, compared-equalWeights)), maxDifference, len(overOne))
	for _, residue := range overOne {
		t.Logf("over 1 Å²: %s", residue)
	}
}

// conformerOccupancies gives each split residue's conformer occupancies, "A 0.600, B 0.400", by
// label chain and residue number.
func conformerOccupancies(rows ResidueRows) map[string]string {
	occupancies := map[string]string{}
	for _, row := range rows.Rows {
		if row.AltID == "" {
			continue
		}
		key := fmt.Sprintf("%s %d", row.LabelAsymID, row.LabelSeqID)
		if occupancies[key] != "" {
			occupancies[key] += ", "
		}
		occupancies[key] += row.AltID + " " + rounded(row.Occupancy)
	}
	return occupancies
}

// qfitResidue is qFit's b_factor.py value of one residue, and whether its atoms share one occupancy.
type qfitResidue struct {
	meanB        float64
	oneOccupancy bool
}

// qfitResidueB is qFit's b_factor.py on an mmCIF's atom lines: the mean B_iso_or_equiv of the ATOM
// rows whose type_symbol is not H, by auth_asym_id, auth_seq_id and pdbx_PDB_ins_code ("" for "?").
func qfitResidueB(t *testing.T, text string) map[string]qfitResidue {
	t.Helper()
	var columns []string
	sums, counts := map[string]float64{}, map[string]int{}
	occupancies := map[string]map[string]bool{}
	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "_atom_site.") {
			columns = append(columns, strings.TrimPrefix(line, "_atom_site."))
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != len(columns) || len(columns) == 0 {
			continue
		}
		value := func(name string) string {
			for index, column := range columns {
				if column == name {
					return fields[index]
				}
			}
			t.Fatalf("no column %s", name)
			return ""
		}
		if value("group_PDB") != "ATOM" || strings.EqualFold(value("type_symbol"), "H") {
			continue
		}
		b, err := strconv.ParseFloat(value("B_iso_or_equiv"), 64)
		require.NoError(t, err)
		insCode := value("pdbx_PDB_ins_code")
		if insCode == "?" || insCode == "." {
			insCode = ""
		}
		key := fmt.Sprintf("%s %s %s", value("auth_asym_id"), value("auth_seq_id"), insCode)
		sums[key] += b
		counts[key]++
		if occupancies[key] == nil {
			occupancies[key] = map[string]bool{}
		}
		occupancies[key][value("occupancy")] = true
	}
	require.NoError(t, scanner.Err())
	require.NotEmpty(t, counts)
	residues := make(map[string]qfitResidue, len(sums))
	for key, sum := range sums {
		residues[key] = qfitResidue{meanB: sum / float64(counts[key]), oneOccupancy: len(occupancies[key]) == 1}
	}
	return residues
}

func Test_should_read_no_finite_number_when_a_value_is_missing_or_not_finite(t *testing.T) {
	// given: values that are missing, not numbers, or past float32's range.
	refused := []string{"", "NaN", "Inf", "-Inf", "abc", "1e40", "-1e40", "1e308"}

	// when
	read := map[string]bool{}
	for _, raw := range refused {
		_, read[raw] = parseOptionalNumber(raw)
	}
	value, ok := parseOptionalNumber("-1.5")
	largest, largestOK := parseOptionalNumber("3.4e38")

	// then
	for _, raw := range refused {
		assert.False(t, read[raw], raw)
	}
	assert.True(t, ok)
	assert.InDelta(t, -1.5, value, math.SmallestNonzeroFloat64)
	assert.True(t, largestOK, "a value inside float32 still counts")
	assert.InDelta(t, 3.4e38, largest, 1e30)
}

func Test_should_write_rows_but_no_member_report_when_a_file_has_more_residue_members_than_a_read_keeps(t *testing.T) {
	// given: an accumulator that keeps two residue-member sums, and one residue in three frames.
	accumulator := newConformerAccumulator()
	accumulator.keepMembers = true
	accumulator.maxMembers = 2
	for frame := range 3 {
		accumulator.addAtom(polymerAtom{
			firstModel: frame == 0, frame: frame, model: strconv.Itoa(frame + 1), chain: "A", authSeqID: "1",
			compound: "GLY", labelAsymID: "A", labelSeqID: "1", atomName: "CA", element: "C", occupancy: "1.00",
			bIso: strconv.Itoa(10 * (frame + 1)),
		})
	}
	index := CoordinateIndex{conformerTally: accumulator, multipleModelFrames: true}

	// when
	rows := index.ResidueRows()

	// then: the row still pools all three frames, (10 + 20 + 30) / 3; the report is left out, with a
	// warning, rather than written for some members only.
	assert.Equal(t, []string{"A 1 GLY * label b=20.000 occ=- count=-"}, rowSummaries(rows))
	assert.Equal(t, 3, rows.Members)
	assert.Empty(t, memberSummaries(rows))
	assert.Equal(t, "the member report was left out: the file has more than 2 residue and model frame pairs", rows.MemberRowsWarning())
}

func Test_should_have_no_rows_when_the_first_model_has_no_polymer_residues(t *testing.T) {
	// given
	text := conformerSiteHeader + "HETATM 1 O O . HOH B 2 . ? 1.00 1 B 1\n"

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then
	assert.Empty(t, rows.Rows)
	assert.NotNil(t, rows.Rows)
	assert.Zero(t, rows.Unnumbered)
}
