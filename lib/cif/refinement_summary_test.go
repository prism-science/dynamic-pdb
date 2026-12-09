package cif

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// phenixPDBHeader is the head of a PHENIX-refined PDB-format model file, shortened.
const phenixPDBHeader = `REMARK   3
REMARK   3 REFINEMENT.
REMARK   3   PROGRAM     : PHENIX (2.0_5824: ???)
REMARK   3   AUTHORS     : Adams,Afonine,Bunkoczi,Burnley,Chen,Dar,Davis,
REMARK   3               : Draizen,Echols,Gildea,Gros,Grosse-Kunstleve,Headd,
REMARK   3  FIT TO DATA USED IN REFINEMENT.
REMARK   3   R VALUE     (WORKING + TEST SET) : 0.1589
REMARK   3   R VALUE            (WORKING SET) : 0.1578
REMARK   3   FREE R VALUE                     : 0.1803
REMARK   3   FREE R VALUE TEST SET SIZE   (%) : 5.00
REMARK   3
REMARK   3  FIT TO DATA USED IN REFINEMENT (IN BINS).
REMARK   3   BIN  RESOLUTION RANGE  COMPL.    NWORK NFREE   RWORK  RFREE  CCWORK
REMARK   3     1   29.09 -    4.32    1.00     3509   188  0.1769 0.2072   0.927
REMARK   3
REMARK   3  MOLPROBITY STATISTICS.
REMARK   3    ALL-ATOM CLASHSCORE : 4.82
REMARK   3    RAMACHANDRAN PLOT:
REMARK   3      OUTLIERS :  0.22 %
REMARK   3      ALLOWED  :  3.02 %
REMARK   3      FAVORED  : 96.76 %
REMARK   3    ROTAMER:
REMARK   3      OUTLIERS :  0.51 %
REMARK   3      ALLOWED  :  3.58 %
REMARK   3    CBETA DEVIATIONS :  0.69 %
REMARK   3
CRYST1   57.195   58.130   69.120  90.00 112.81  90.00 P 1 21 1
`

const summaryAtomLine = "ATOM      1  N   ALA A   1      11.104  13.207   9.447  1.00 20.00           N\n"

// qFitMMCIFHeader is the head of a qFit model file that PHENIX refined, shortened.
const qFitMMCIFHeader = `data_6ni8_qFit
_refine.pdbx_refine_id            'X-RAY DIFFRACTION'
_refine.ls_R_factor_obs           0.1604
_refine.ls_R_factor_R_work        0.1598
_refine.ls_R_factor_R_free        0.1803
_exptl.method                     'X-RAY DIFFRACTION'
loop_
  _software.pdbx_ordinal
  _software.name
  _software.version
  _software.type
  _software.classification
   1 Phenix 2.0_5824 program refinement

loop_
  _em_software.id
  _em_software.name
  _em_software.version
  _em_software.category
   1 Phenix 2.0_5824 'MODEL REFINEMENT'

`

const mmcifAtomSite = `loop_
_atom_site.group_PDB
_atom_site.type_symbol
_atom_site.label_comp_id
ATOM N ALA
`

func Test_should_read_program_and_statistics_when_a_phenix_pdb_header_precedes_the_coordinates(t *testing.T) {
	// when
	summary, err := ReadRefinementSummary(phenixPDBHeader+summaryAtomLine, FormatPDB, true)

	// then: the Ramachandran outliers, not the rotamer outliers written after them.
	require.NoError(t, err)
	assert.Equal(t, Program{Name: "PHENIX", Version: "2.0_5824"}, summary.Program)
	assert.Equal(t, new(0.1578), summary.RWork)
	assert.Equal(t, new(0.1803), summary.RFree)
	assert.Equal(t, new(4.82), summary.Clashscore)
	assert.Equal(t, new(0.22), summary.RamachandranOutliers)
	assert.True(t, summary.HeaderEnded)
}

func Test_should_read_the_version_of_each_program_line_form_when_phenix_wrote_the_pdb_header(t *testing.T) {
	for line, want := range map[string]Program{
		"PHENIX (2.0_5824: ???)":                           {Name: "PHENIX", Version: "2.0_5824"},
		"PHENIX (phenix.ensemble_refinement: 1.21.2_5419)": {Name: "PHENIX", Version: "1.21.2_5419"},
		"PHENIX (phenix.ensemble_refinement: dev_5366)":    {Name: "PHENIX", Version: "dev_5366"},
	} {
		t.Run(line, func(t *testing.T) {
			// given
			text := "REMARK   3   PROGRAM     : " + line + "\n" + summaryAtomLine

			// when
			summary, err := ReadRefinementSummary(text, FormatPDB, false)

			// then
			require.NoError(t, err)
			assert.Equal(t, want, summary.Program)
		})
	}
}

func Test_should_leave_a_statistic_out_when_the_pdb_header_does_not_state_a_number_for_it(t *testing.T) {
	// given: PHENIX writes NULL for a value it did not compute, and this header has no MolProbity
	// block.
	text := "REMARK   3   PROGRAM     : PHENIX (2.0_5824: ???)\n" +
		"REMARK   3   R VALUE            (WORKING SET) : 0.1578\n" +
		"REMARK   3   FREE R VALUE                     : NULL\n" +
		summaryAtomLine

	// when
	summary, err := ReadRefinementSummary(text, FormatPDB, true)

	// then
	require.NoError(t, err)
	assert.Equal(t, new(0.1578), summary.RWork)
	assert.Nil(t, summary.RFree)
	assert.Nil(t, summary.Clashscore)
	assert.Nil(t, summary.RamachandranOutliers)
	assert.True(t, summary.HeaderEnded)
}

func Test_should_report_the_header_cut_and_drop_the_cut_line_when_the_read_limit_ends_inside_the_pdb_header(t *testing.T) {
	// given: the read limit cut the free R value line after "0.1".
	text := "REMARK   3   PROGRAM     : PHENIX (2.0_5824: ???)\n" +
		"REMARK   3   R VALUE            (WORKING SET) : 0.1578\n" +
		"REMARK   3   FREE R VALUE                     : 0.1"

	// when
	summary, err := ReadRefinementSummary(text, FormatPDB, true)

	// then
	require.NoError(t, err)
	assert.Equal(t, new(0.1578), summary.RWork)
	assert.Nil(t, summary.RFree)
	assert.False(t, summary.HeaderEnded)
}

func Test_should_report_the_header_ended_when_the_whole_pdb_file_was_read_without_coordinates(t *testing.T) {
	// when
	summary, err := ReadRefinementSummary("REMARK   3   FREE R VALUE : 0.1803\n", FormatPDB, false)

	// then
	require.NoError(t, err)
	assert.Equal(t, new(0.1803), summary.RFree)
	assert.True(t, summary.HeaderEnded)
}

func Test_should_read_no_value_when_the_pdb_header_states_it_twice_differently(t *testing.T) {
	// given: two programs and two free R values; the working R value twice the same.
	text := "REMARK   3   PROGRAM     : PHENIX (2.0_5824: ???)\n" +
		"REMARK   3   PROGRAM     : REFMAC 5.8.0258\n" +
		"REMARK   3   R VALUE            (WORKING SET) : 0.1578\n" +
		"REMARK   3   R VALUE            (WORKING SET) : 0.1578\n" +
		"REMARK   3   FREE R VALUE                     : 0.1803\n" +
		"REMARK   3   FREE R VALUE                     : 0.1900\n" +
		summaryAtomLine

	// when
	summary, err := ReadRefinementSummary(text, FormatPDB, false)

	// then
	require.NoError(t, err)
	assert.Equal(t, Program{}, summary.Program)
	assert.Equal(t, new(0.1578), summary.RWork)
	assert.Nil(t, summary.RFree)
}

func Test_should_read_nothing_after_the_coordinates_begin_when_a_pdb_file_has_remarks_later(t *testing.T) {
	// given
	text := "MODEL        1\n" + summaryAtomLine + "REMARK   3   FREE R VALUE : 0.1803\n"

	// when
	summary, err := ReadRefinementSummary(text, FormatPDB, false)

	// then
	require.NoError(t, err)
	assert.Nil(t, summary.RFree)
	assert.True(t, summary.HeaderEnded)
}

func Test_should_read_the_refinement_row_and_r_factors_when_a_qfit_mmcif_header_precedes_the_coordinates(t *testing.T) {
	// when
	summary, err := ReadRefinementSummary(qFitMMCIFHeader+mmcifAtomSite, FormatMMCIF, true)

	// then: mmCIF holds no clashscore or Ramachandran outliers.
	require.NoError(t, err)
	assert.Equal(t, Program{Name: "Phenix", Version: "2.0_5824"}, summary.Program)
	assert.Equal(t, new(0.1598), summary.RWork)
	assert.Equal(t, new(0.1803), summary.RFree)
	assert.Nil(t, summary.Clashscore)
	assert.Nil(t, summary.RamachandranOutliers)
	assert.True(t, summary.HeaderEnded)
}

func Test_should_name_no_program_when_the_read_limit_cuts_the_software_loop(t *testing.T) {
	// given: the head ends inside the _software loop, after its first row.
	head, _, found := strings.Cut(qFitMMCIFHeader, "loop_\n  _em_software")
	require.True(t, found)
	text := strings.TrimRight(head, "\n") + "\n   2 "

	// when
	summary, err := ReadRefinementSummary(text, FormatMMCIF, true)

	// then
	require.NoError(t, err)
	assert.Equal(t, Program{}, summary.Program)
	assert.Equal(t, new(0.1598), summary.RWork)
	assert.False(t, summary.HeaderEnded)
}

func Test_should_name_the_refinement_program_of_the_mmcif_header_only_when_it_names_one(t *testing.T) {
	for name, testCase := range map[string]struct {
		software string
		want     Program
	}{
		"two different refinement rows": {
			software: "loop_\n_software.name\n_software.version\n_software.classification\n" +
				"Phenix 2.0_5824 refinement\nREFMAC 5.8.0258 refinement\n#\n",
			want: Program{},
		},
		"no refinement row": {
			software: "loop_\n_software.name\n_software.version\n_software.classification\n" +
				"qFit 3.0 'model building'\n#\n" +
				"_computing.structure_refinement 'PHENIX (phenix.refine: 1.8.2_1309)'\n",
			want: Program{Name: "PHENIX", Version: "1.8.2_1309"},
		},
		"a single row written as pairs": {
			software: "_software.name Phenix\n_software.version 2.0_5824\n_software.classification refinement\n#\n",
			want:     Program{Name: "Phenix", Version: "2.0_5824"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			// given
			text := "data_model\n" + testCase.software + mmcifAtomSite

			// when
			summary, err := ReadRefinementSummary(text, FormatMMCIF, false)

			// then
			require.NoError(t, err)
			assert.Equal(t, testCase.want, summary.Program)
		})
	}
}

func Test_should_read_no_r_factors_when_the_mmcif_header_writes_refine_as_a_loop(t *testing.T) {
	// given
	text := "data_model\nloop_\n_refine.pdbx_refine_id\n_refine.ls_R_factor_R_work\n_refine.ls_R_factor_R_free\n" +
		"'X-RAY DIFFRACTION' 0.1598 0.1803\n'NEUTRON DIFFRACTION' 0.2100 0.2400\n#\n" + mmcifAtomSite

	// when
	summary, err := ReadRefinementSummary(text, FormatMMCIF, false)

	// then
	require.NoError(t, err)
	assert.Nil(t, summary.RWork)
	assert.Nil(t, summary.RFree)
}

func Test_should_fail_when_the_structure_format_is_unknown(t *testing.T) {
	// when
	_, err := ReadRefinementSummary(phenixPDBHeader, StructureFormat(0), false)

	// then
	require.Error(t, err)
}
