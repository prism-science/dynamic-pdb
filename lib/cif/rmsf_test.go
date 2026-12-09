package cif

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rmsfSiteHeader is an _atom_site loop with coordinates, chain A (label and author), entity 1.
const rmsfSiteHeader = `data_TEST
loop_
_atom_site.group_PDB
_atom_site.id
_atom_site.type_symbol
_atom_site.label_atom_id
_atom_site.label_alt_id
_atom_site.label_comp_id
_atom_site.label_asym_id
_atom_site.label_entity_id
_atom_site.label_seq_id
_atom_site.auth_seq_id
_atom_site.auth_asym_id
_atom_site.Cartn_x
_atom_site.Cartn_y
_atom_site.Cartn_z
_atom_site.occupancy
_atom_site.pdbx_PDB_model_num
`

// rmsfRow is one row of rmsfSiteHeader. An empty alt writes "."; an empty labelSeq writes "?"
// (and authSeq then numbers the residue); x "?" writes no coordinates.
type rmsfRow struct {
	model                        int
	element, atom, alt, compound string
	labelSeq, authSeq            string
	x, y, z                      string
	occupancy                    string
}

func rmsfText(rows ...rmsfRow) string {
	var text strings.Builder
	text.WriteString(rmsfSiteHeader)
	for id, row := range rows {
		alt, labelSeq, authSeq, occupancy := row.alt, row.labelSeq, row.authSeq, row.occupancy
		if alt == "" {
			alt = "."
		}
		if authSeq == "" {
			authSeq = labelSeq
		}
		if labelSeq == "" {
			labelSeq = "?"
		}
		if occupancy == "" {
			occupancy = "1.00"
		}
		y, z := row.y, row.z
		if y == "" {
			y = "0"
		}
		if z == "" {
			z = "0"
		}
		fmt.Fprintf(&text, "ATOM %d %s %s %s %s A 1 %s %s A %s %s %s %s %d\n",
			id+1, row.element, row.atom, alt, row.compound, labelSeq, authSeq, row.x, y, z, occupancy, row.model)
	}
	return text.String()
}

// carbon is a carbon atom of GLY 1 in a model, at x along the first axis.
func carbon(model int, atom string, x string) rmsfRow {
	return rmsfRow{model: model, element: "C", atom: atom, compound: "GLY", labelSeq: "1", x: x}
}

// wholeRowRMSF reads text and returns the rmsf of each whole-residue row, "seq comp=value" with
// the value rounded to 4 places ("-" for none), in row order.
func wholeRowRMSF(t *testing.T, rows ResidueRows) []string {
	t.Helper()
	var values []string
	for _, row := range rows.Rows {
		if row.AltID != "" {
			assert.Nil(t, row.RMSF, "a conformer row never carries rmsf")
			continue
		}
		value := "-"
		if row.RMSF != nil {
			value = fmt.Sprintf("%.4f", *row.RMSF)
		}
		values = append(values, fmt.Sprintf("%d %s=%s", row.LabelSeqID, row.LabelCompID, value))
	}
	return values
}

func Test_should_give_half_the_distance_when_two_members_hold_an_atom_one_angstrom_apart(t *testing.T) {
	// given: an alpha carbon at x=0 in model 1 and x=1 in model 2; the mean is 0.5, each position is
	// 0.5 from it.
	text := rmsfText(carbon(1, "CA", "0"), carbon(2, "CA", "1"))

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then
	assert.Equal(t, []string{"1 GLY=0.5000"}, wholeRowRMSF(t, rows))
	require.NotNil(t, rows.RMSFMembers)
	assert.Equal(t, Members{Count: 2, Source: MembersFromModelFrames}, *rows.RMSFMembers)
}

func Test_should_give_zero_when_every_member_holds_an_atom_at_one_position(t *testing.T) {
	// given
	text := rmsfText(carbon(1, "CA", "12.5"), carbon(2, "CA", "12.5"), carbon(3, "CA", "12.5"))

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then
	assert.Equal(t, []string{"1 GLY=0.0000"}, wholeRowRMSF(t, rows))
}

func Test_should_average_each_atom_over_the_members_that_hold_it_when_members_hold_different_atoms(t *testing.T) {
	// given: CA moves by 1 Å between the two models (0.5); CB is in model 1 only, so it has no value;
	// CG is in model 2 only, not in the first member, so it is not an atom of the residue. C is at
	// 0, 0 and 3 over three models: mean 1, deviations 1, 1, 2, RMSF sqrt(6/3).
	text := rmsfText(
		carbon(1, "CA", "0"), carbon(1, "CB", "5"), carbon(1, "C", "0"),
		carbon(2, "CA", "1"), carbon(2, "CG", "9"), carbon(2, "C", "0"),
		carbon(3, "C", "3"),
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then: CA has 2 members (0.5); C has 3 (sqrt 2); the residue is their mean.
	assert.Equal(t, []string{"1 GLY=0.9571"}, wholeRowRMSF(t, rows))
}

func Test_should_leave_an_atom_out_when_it_is_a_hydrogen_or_has_no_coordinates(t *testing.T) {
	// given: a hydrogen that moves 10 Å, by element and by name with no element, and a carbon with
	// no coordinates in model 2.
	text := rmsfText(
		carbon(1, "CA", "0"), carbon(2, "CA", "1"),
		rmsfRow{model: 1, element: "H", atom: "HA", compound: "GLY", labelSeq: "1", x: "0"},
		rmsfRow{model: 2, element: "H", atom: "HA", compound: "GLY", labelSeq: "1", x: "10"},
		rmsfRow{model: 1, element: "?", atom: "1HB", compound: "GLY", labelSeq: "1", x: "0"},
		rmsfRow{model: 2, element: "?", atom: "1HB", compound: "GLY", labelSeq: "1", x: "10"},
		carbon(1, "C", "0"), rmsfRow{model: 2, element: "C", atom: "C", compound: "GLY", labelSeq: "1", x: "?", y: "?", z: "?"},
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then: only CA has a value; C is in one member.
	assert.Equal(t, []string{"1 GLY=0.5000"}, wholeRowRMSF(t, rows))
}

func Test_should_count_a_row_once_when_a_member_repeats_it(t *testing.T) {
	// given: model 2 writes CA twice; the first row counts.
	text := rmsfText(carbon(1, "CA", "0"), carbon(2, "CA", "1"), carbon(2, "CA", "7"))

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then
	assert.Equal(t, []string{"1 GLY=0.5000"}, wholeRowRMSF(t, rows))
}

func Test_should_match_atoms_by_their_letter_when_the_members_are_model_frames(t *testing.T) {
	// given: two models, each with CA in conformers A and B; A moves by 2 Å, B stays.
	text := rmsfText(
		rmsfRow{model: 1, element: "C", atom: "CA", alt: "A", compound: "GLY", labelSeq: "1", x: "0", occupancy: "0.5"},
		rmsfRow{model: 1, element: "C", atom: "CA", alt: "B", compound: "GLY", labelSeq: "1", x: "5", occupancy: "0.5"},
		rmsfRow{model: 2, element: "C", atom: "CA", alt: "A", compound: "GLY", labelSeq: "1", x: "2", occupancy: "0.5"},
		rmsfRow{model: 2, element: "C", atom: "CA", alt: "B", compound: "GLY", labelSeq: "1", x: "5", occupancy: "0.5"},
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then: CA A has 1.0, CA B has 0; the conformer rows carry none (a file with several frames gets
	// whole-residue rows only).
	assert.Equal(t, []string{"1 GLY=0.5000"}, wholeRowRMSF(t, rows))
}

func Test_should_take_each_letter_as_a_member_and_shared_atoms_as_zero_when_every_residue_carries_the_letters(t *testing.T) {
	// given: one model; residues 1 and 2 each carry letters A and B on CA (2 Å apart, so 1.0 each);
	// N has no letter and is in both members at one position (0); residue 2 also has CB in letter
	// A and a shared CB, which stands in for member B (positions 0 and 4: 2.0); its O has letter C,
	// which not every residue carries, so it is in both members unchanged (0).
	alt := func(seq, atom, letter, x string) rmsfRow {
		return rmsfRow{model: 1, element: atom[:1], atom: atom, alt: letter, compound: "GLY", labelSeq: seq, x: x, occupancy: "0.5"}
	}
	text := rmsfText(
		alt("1", "N", "", "0"), alt("1", "CA", "A", "0"), alt("1", "CA", "B", "2"),
		alt("2", "N", "", "0"), alt("2", "CA", "A", "0"), alt("2", "CA", "B", "2"),
		alt("2", "CB", "A", "0"), alt("2", "CB", "", "4"), alt("2", "O", "C", "3"),
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then: residue 1 is (0 + 1) / 2; residue 2 is (0 + 1 + 2 + 0) / 4.
	assert.Equal(t, []string{"1 GLY=0.5000", "2 GLY=0.7500"}, wholeRowRMSF(t, rows))
	require.NotNil(t, rows.RMSFMembers)
	assert.Equal(t, Members{Count: 2, Source: MembersFromAltlocLetters, Letters: []string{"A", "B"}}, *rows.RMSFMembers)
}

func Test_should_join_the_two_parts_of_a_residue_when_some_of_its_rows_have_no_label_numbering(t *testing.T) {
	// given: one model; each residue's A rows have a label_seq_id and its B rows none, as some
	// refinement programs write the conformers they add. CA is at x=0 in A and x=2 in B: 1.0 each.
	part := func(letter, labelSeq, authSeq, x string) rmsfRow {
		return rmsfRow{model: 1, element: "C", atom: "CA", alt: letter, compound: "GLY", labelSeq: labelSeq, authSeq: authSeq, x: x, occupancy: "0.5"}
	}
	text := rmsfText(
		part("A", "1", "1", "0"), part("B", "", "1", "2"),
		part("A", "2", "2", "0"), part("B", "", "2", "2"),
	)

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then: as the member rule does, the two parts are one residue, whose label-numbered row
	// carries the spread across both letters.
	assert.Equal(t, []string{"1 GLY=1.0000", "2 GLY=1.0000"}, wholeRowRMSF(t, rows))
	require.NotNil(t, rows.RMSFMembers)
	assert.Equal(t, []string{"A", "B"}, rows.RMSFMembers.Letters)
}

// splitResidueFrames is GLY 1 in two model frames, read in two parts: CA has a label_seq_id and
// moves 1 Å (0.5), CB has none and moves 2 Å (1.0). The residue's RMSF is their mean, 0.75.
func splitResidueFrames() string {
	part := func(model int, atom, labelSeq, x string) rmsfRow {
		return rmsfRow{model: model, element: "C", atom: atom, compound: "GLY", labelSeq: labelSeq, authSeq: "1", x: x}
	}
	return rmsfText(part(1, "CA", "1", "0"), part(1, "CB", "", "4"), part(2, "CA", "1", "1"), part(2, "CB", "", "6"))
}

func Test_should_join_the_two_parts_of_a_residue_when_the_members_are_model_frames(t *testing.T) {
	// given
	text := splitResidueFrames()

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then: the label-numbered row carries the spread of both parts' atoms.
	assert.Equal(t, []string{"1 GLY=0.7500"}, wholeRowRMSF(t, rows))
}

func Test_should_give_both_rows_the_whole_residues_rmsf_when_a_mapping_places_its_two_parts_apart(t *testing.T) {
	// given: the scheme numbers author residue 1 as label residue 2, while the file's label rows
	// number it 1 (a file whose label numbering is not the entry's).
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
A 1 2 GLY 1 1 GLY A .
`)

	// when
	rows := readIndex(t, splitResidueFrames(), FormatMMCIF).Mapped(mapping).ResidueRows()

	// then: each row is the one residue, and gives its RMSF.
	assert.Equal(t, []string{"1 GLY=0.7500", "2 GLY=0.7500"}, wholeRowRMSF(t, rows))
}

func Test_should_keep_the_first_in_the_file_when_both_parts_of_a_residue_hold_an_atom(t *testing.T) {
	// given: one model; CA A is written twice, first without a label_seq_id at x=5, then with one
	// at x=0; CA B, without one, is at x=2.
	row := func(letter, labelSeq, x string) rmsfRow {
		return rmsfRow{model: 1, element: "C", atom: "CA", alt: letter, compound: "GLY", labelSeq: labelSeq, authSeq: "1", x: x, occupancy: "0.5"}
	}
	text := rmsfText(row("A", "", "5"), row("A", "1", "0"), row("B", "", "2"))

	// when
	rows := readIndex(t, text, FormatMMCIF).ResidueRows()

	// then: CA A is the first row, at 5, so the spread is |5 - 2| / 2.
	assert.Equal(t, []string{"1 GLY=1.5000"}, wholeRowRMSF(t, rows))
}

func Test_should_give_no_rmsf_when_a_file_has_fewer_than_two_members(t *testing.T) {
	// given: one model with no letters, and a qFit-style model whose letters are on some residues
	// only (a Multiconformer model, not an ensemble).
	single := rmsfText(carbon(1, "CA", "0"), carbon(1, "C", "1"))
	multiconformer := rmsfText(
		rmsfRow{model: 1, element: "C", atom: "CA", alt: "A", compound: "GLY", labelSeq: "1", x: "0", occupancy: "0.5"},
		rmsfRow{model: 1, element: "C", atom: "CA", alt: "B", compound: "GLY", labelSeq: "1", x: "2", occupancy: "0.5"},
		rmsfRow{model: 1, element: "C", atom: "CA", compound: "ALA", labelSeq: "2", x: "4"},
	)

	for name, text := range map[string]string{"single": single, "multiconformer": multiconformer} {
		t.Run(name, func(t *testing.T) {
			// when
			index := readIndex(t, text, FormatMMCIF)
			rows := index.ResidueRows()

			// then
			assert.Nil(t, index.Members)
			assert.Nil(t, rows.RMSFMembers)
			for _, row := range rows.Rows {
				assert.Nil(t, row.RMSF)
			}
		})
	}
}

func Test_should_pool_the_atoms_of_both_parts_when_a_mapping_merges_two_residues(t *testing.T) {
	// given: phenix-style rows of one residue in two models, CA with a label_seq_id (moves 1 Å, 0.5)
	// and CB with "?" (moves 3 Å, 1.5); the scheme maps author residue 1 to label residue 1.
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
A 1 1 GLY 1 1 GLY A .
`)
	part := func(model int, atom, labelSeq, x string) rmsfRow {
		return rmsfRow{model: model, element: "C", atom: atom, compound: "GLY", labelSeq: labelSeq, authSeq: "1", x: x}
	}
	text := rmsfText(part(1, "CA", "1", "0"), part(1, "CB", "", "0"), part(2, "CA", "1", "1"), part(2, "CB", "", "3"))

	// when
	rows := readIndex(t, text, FormatMMCIF).Mapped(mapping).ResidueRows()

	// then: one residue, the mean of both parts' atoms.
	assert.Equal(t, []string{"1 GLY=1.0000"}, wholeRowRMSF(t, rows))
}

func Test_should_give_each_residue_the_rmsf_of_its_model_frames_when_a_pdb_format_file_is_mapped(t *testing.T) {
	// given: a PDB-format file with two MODELs, LYS 10 moving 1 Å; the scheme maps it to label B 1.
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
`)
	atom := func(x float64) string {
		return fmt.Sprintf("%-6s%5d %-4s%1s%3s %1s%4d%1s   %8.3f%8.3f%8.3f%6.2f%6.2f          %2s\n",
			"ATOM", 1, "CA", "", "LYS", "A", 10, "", x, 0.0, 0.0, 1.0, 10.0, "C")
	}
	pdb := "MODEL        1\n" + atom(0) + "ENDMDL\nMODEL        2\n" + atom(1) + "ENDMDL\nEND\n"

	// when
	rows := readIndex(t, pdb, FormatPDB).Mapped(mapping).ResidueRows()

	// then
	assert.Equal(t, []string{"1 LYS=0.5000"}, wholeRowRMSF(t, rows))
}

func Test_should_keep_no_rmsf_and_warn_when_the_first_member_has_more_atoms_than_the_limit(t *testing.T) {
	// given: an accumulator that keeps two atoms, and three in the first frame.
	accumulator := newRMSFAccumulator()
	accumulator.maxAtoms = 2
	for frame, x := range []string{"0", "1"} {
		for _, name := range []string{"N", "CA", "C"} {
			accumulator.addAtom(polymerAtom{
				firstModel: frame == 0, frame: frame, chain: "A", authSeqID: "1", compound: "GLY",
				labelAsymID: "A", labelSeqID: "1", atomName: name, element: name[:1], x: x, y: "0", z: "0",
			})
		}
	}

	// when: the values for two members, and for fewer than two.
	values, warning, err := accumulator.residueValues(&Members{Count: 2, Source: MembersFromModelFrames})
	_, warningWithoutMembers, errWithoutMembers := accumulator.residueValues(nil)

	// then: no value for any residue, never a partial one.
	require.NoError(t, err)
	assert.True(t, accumulator.overflow)
	assert.Nil(t, values)
	assert.Equal(t, "the residue rows carry no rmsf: the first member has more than 2 heavy atoms", warning)

	// and: a file with fewer than two members gets no warning, as it gets no rmsf anyway.
	require.NoError(t, errWithoutMembers)
	assert.Empty(t, warningWithoutMembers)
}

func Test_should_fail_when_the_member_source_is_unknown(t *testing.T) {
	// given
	accumulator := newRMSFAccumulator()
	accumulator.addAtom(polymerAtom{
		firstModel: true, chain: "A", authSeqID: "1", compound: "GLY", labelAsymID: "A", labelSeqID: "1",
		atomName: "CA", element: "C", x: "0", y: "0", z: "0",
	})

	// when
	_, _, err := accumulator.residueValues(&Members{Count: 2, Source: "frames_and_letters"})

	// then
	require.EqualError(t, err, `unknown member source "frames_and_letters"`)
}

func Test_should_name_the_members_in_the_rmsf_rule_when_it_describes_the_method(t *testing.T) {
	// given: the members of a frame ensemble and of a letter ensemble.
	frameMembers := Members{Count: 67, Source: MembersFromModelFrames}
	letterMembers := Members{Count: 6, Source: MembersFromAltlocLetters, Letters: []string{"A", "B", "C", "D", "E", "F"}}

	// when
	frames := ResidueRMSFMethod(frameMembers)
	letters := ResidueRMSFMethod(letterMembers)

	// then: what the issue asks to record (atom selection and aggregation) and how members were found.
	assert.Equal(t, ResidueRMSFVersion, frames["rules_version"])
	assert.Equal(t, "model_frames", frames["members_from"])
	assert.Equal(t, 67, frames["member_count"])
	assert.NotContains(t, frames, "member_letters")
	for _, key := range []string{"atom_selection", "atom_match", "per_atom", "aggregation"} {
		assert.NotEmpty(t, frames[key], key)
	}
	assert.NotContains(t, frames, "rows", "the run's fields.rows says which rows a file gets; the API copies it beside each field's rule")
	assert.Equal(t, "none", frames["superposition"])
	assert.Equal(t, "pooled over 67 members, equal weights", frames["pooling"])
	assert.Equal(t, "pooled over 6 members, equal weights", letters["pooling"])
	assert.Equal(t, "Å", frames["unit"])
	assert.Equal(t, "altloc_letters", letters["members_from"])
	assert.Equal(t, []string{"A", "B", "C", "D", "E", "F"}, letters["member_letters"])
}

// Test_should_match_the_independent_script_when_reading_the_rmsf_fixtures checks the read against
// testdata/rmsf/rmsf_reference.py, an implementation of the rule written apart from this code (see
// testdata/rmsf/README.md): every residue the script gives a value gets the same one within 1e-6 Å,
// and no other residue gets one. The files are a two-model PDB ensemble, a six-letter altloc
// ensemble, five models of the 194L Ensemble model, a qFit Multiconformer model, a single-conformer
// model and a two-model file without coordinates.
func Test_should_match_the_independent_script_when_reading_the_rmsf_fixtures(t *testing.T) {
	// given: the script's values for each fixture, and the fixture files they were computed from.
	contents, err := os.ReadFile(filepath.Join("testdata", "rmsf", "rmsf-golden.json"))
	require.NoError(t, err)
	var golden map[string]map[string]float64
	require.NoError(t, json.Unmarshal(contents, &golden))
	paths := map[string]string{
		"ensemble_5ai3.pdb":         "conformers/ensemble_5ai3.pdb",
		"altloc_ensemble_44PS.cif":  "conformers/altloc_ensemble_44PS.cif",
		"ensemble_194l_trimmed.pdb": "rmsf/ensemble_194l_trimmed.pdb",
		"qfit_4hxp.cif":             "conformers/qfit_4hxp.cif",
		"single_conformer_5RGD.cif": "conformers/single_conformer_5RGD.cif",
		"two_models.cif":            "parity/two_models.cif",
	}
	require.ElementsMatch(t, slices.Collect(maps.Keys(paths)), slices.Collect(maps.Keys(golden)))
	for name, expected := range golden {
		t.Run(name, func(t *testing.T) {
			// given
			format := FormatMMCIF
			if strings.HasSuffix(name, ".pdb") {
				format = FormatPDB
			}

			// when
			index := readIndex(t, readFixture(t, paths[name]), format)

			// then
			got := map[string]float64{}
			for key, value := range index.rmsf {
				got[goldenResidueKey(key)] = *value.value()
			}
			require.ElementsMatch(t, slices.Collect(maps.Keys(expected)), slices.Collect(maps.Keys(got)))
			for residue, value := range expected {
				assert.InDelta(t, value, got[residue], 1e-6, residue)
			}
		})
	}
}

// goldenResidueKey writes a conformerResidueKey as rmsf_reference.py does: "label|asym|seq|comp" or
// "author|chain|seq|ins|comp".
func goldenResidueKey(key string) string {
	parts := strings.Split(key, "\x00")
	switch parts[0] {
	case "L":
		return "label|" + strings.Join(parts[1:], "|")
	case "A":
		return "author|" + strings.Join(parts[1:], "|")
	default:
		panic(fmt.Sprintf("unknown residue key kind %q", parts[0]))
	}
}
