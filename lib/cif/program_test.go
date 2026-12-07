package cif

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func Test_should_read_the_version_when_a_program_writes_it_alone_or_around_a_colon(t *testing.T) {
	for raw, want := range map[string]string{
		"2.0_5824: ???":                           "2.0_5824",
		"1.21.2_5108: 0e26e8b":                    "1.21.2_5108",
		"dev_2006: ???":                           "dev_2006",
		"phenix.refine: 1.8.2_1309":               "1.8.2_1309",
		"phenix.refine: dev_1009":                 "dev_1009",
		"phenix.ensemble_refinement: 1.21.2_5419": "1.21.2_5419",
		"phenix.ensemble_refinement: dev_5366":    "dev_5366",
		"phenix.ensemble_refinement: ???":         "",
		"phenix.ensemble_refinement":              "",
		"PHENIX.REFINE":                           "",
		"5.8.0258":                                "5.8.0258",
		"refmac_5.8.0258":                         "refmac_5.8.0258",
		"v1.8":                                    "v1.8",
		"dev_5366":                                "dev_5366",
		"???":                                     "",
		"":                                        "",
	} {
		t.Run(raw, func(t *testing.T) {
			// when
			version := CleanVersion(raw)

			// then
			assert.Equal(t, want, version)
		})
	}
}

func Test_should_split_the_program_name_from_its_version_when_a_pdb_header_names_a_phenix_component(t *testing.T) {
	// when
	program := splitProgram("PHENIX (phenix.ensemble_refinement: dev_5366)")

	// then
	assert.Equal(t, Program{Name: "PHENIX", Version: "dev_5366"}, program)
}
