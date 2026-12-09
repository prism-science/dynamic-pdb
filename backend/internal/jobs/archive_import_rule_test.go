package jobs

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/rcsb"
)

// defaultArchiveImportRule is the rule the job's config defaults to.
func defaultArchiveImportRule() ArchiveImportRule {
	return ArchiveImportRule{Methods: []string{"X-RAY DIFFRACTION"}, RequireStructureFactors: true, ResolutionBelow: 2.0}
}

// qualifyingSummary is a released X-ray entry with structure factors at 1.5 Å.
func qualifyingSummary(pdbID string) rcsb.EntrySummary {
	return rcsb.EntrySummary{
		PDBID:               pdbID,
		StatusCode:          rcsbStatusReleased,
		Methods:             []string{"X-RAY DIFFRACTION"},
		HasExperimentalData: true,
		Resolution:          new(1.5),
	}
}

func Test_should_judge_entry_by_each_rule_when_summary_varies(t *testing.T) {
	testCases := []struct {
		name    string
		summary *rcsb.EntrySummary
		want    *models.ArchiveImportReason
	}{
		{
			name:    "qualifying entry",
			summary: new(qualifyingSummary("9ABC")),
			want:    nil,
		},
		{
			name:    "no released entry",
			summary: nil,
			want:    new(models.ArchiveImportReasonNotReleased),
		},
		{
			name: "entry obsoleted since release",
			summary: func() *rcsb.EntrySummary {
				summary := qualifyingSummary("9ABC")
				summary.StatusCode = "OBS"
				return &summary
			}(),
			want: new(models.ArchiveImportReasonNotReleased),
		},
		{
			name: "method the rule does not take",
			summary: func() *rcsb.EntrySummary {
				summary := qualifyingSummary("9ABC")
				summary.Methods = []string{"ELECTRON MICROSCOPY"}
				return &summary
			}(),
			want: new(models.ArchiveImportReasonMethod),
		},
		{
			name: "no method at all",
			summary: func() *rcsb.EntrySummary {
				summary := qualifyingSummary("9ABC")
				summary.Methods = nil
				return &summary
			}(),
			want: new(models.ArchiveImportReasonMethod),
		},
		{
			name: "no structure factors",
			summary: func() *rcsb.EntrySummary {
				summary := qualifyingSummary("9ABC")
				summary.HasExperimentalData = false
				return &summary
			}(),
			want: new(models.ArchiveImportReasonNoStructureFactors),
		},
		{
			name: "resolution at the limit",
			summary: func() *rcsb.EntrySummary {
				summary := qualifyingSummary("9ABC")
				summary.Resolution = new(2.0)
				return &summary
			}(),
			want: new(models.ArchiveImportReasonResolution),
		},
		{
			name: "no resolution",
			summary: func() *rcsb.EntrySummary {
				summary := qualifyingSummary("9ABC")
				summary.Resolution = nil
				return &summary
			}(),
			want: new(models.ArchiveImportReasonResolution),
		},
		{
			name: "method checked before resolution",
			summary: func() *rcsb.EntrySummary {
				summary := qualifyingSummary("9ABC")
				summary.Methods = []string{"SOLUTION NMR"}
				summary.Resolution = nil
				return &summary
			}(),
			want: new(models.ArchiveImportReasonMethod),
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			// when
			reason := defaultArchiveImportRule().judge(testCase.summary)

			// then
			assert.Equal(t, testCase.want, reason)
		})
	}
}

func Test_should_take_entry_when_any_of_its_methods_matches_in_any_case(t *testing.T) {
	// given
	summary := qualifyingSummary("9ABC")
	summary.Methods = []string{"NEUTRON DIFFRACTION", "x-ray diffraction"}

	// when
	reason := defaultArchiveImportRule().judge(&summary)

	// then
	assert.Nil(t, reason)
}

func Test_should_take_entry_without_structure_factors_when_rule_does_not_require_them(t *testing.T) {
	// given
	rule := defaultArchiveImportRule()
	rule.RequireStructureFactors = false
	summary := qualifyingSummary("9ABC")
	summary.HasExperimentalData = false

	// when
	reason := rule.judge(&summary)

	// then
	assert.Nil(t, reason)
}

func Test_should_name_rule_the_same_way_when_methods_differ_only_in_order_and_case(t *testing.T) {
	// given
	first := ArchiveImportRule{Methods: []string{"X-RAY DIFFRACTION", "neutron diffraction"}, ResolutionBelow: 2}
	second := ArchiveImportRule{Methods: []string{" NEUTRON DIFFRACTION", "x-ray diffraction"}, ResolutionBelow: 2.0}

	// when
	fingerprint := first.fingerprint()

	// then
	assert.Equal(t, "methods=NEUTRON DIFFRACTION,X-RAY DIFFRACTION;structure_factors=any;resolution_below=2", fingerprint)
	assert.Equal(t, fingerprint, second.fingerprint())
	assert.NotEqual(t, fingerprint, defaultArchiveImportRule().fingerprint())
}

func Test_should_reject_rule_when_its_values_are_unusable(t *testing.T) {
	testCases := []struct {
		name string
		rule ArchiveImportRule
		want string
	}{
		{name: "no methods", rule: ArchiveImportRule{ResolutionBelow: 2}, want: "rule methods must not be empty"},
		{name: "blank method", rule: ArchiveImportRule{Methods: []string{" "}, ResolutionBelow: 2}, want: "rule methods must not be blank"},
		{name: "no resolution", rule: ArchiveImportRule{Methods: []string{"X-RAY DIFFRACTION"}}, want: "rule resolution_below must be positive"},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			// when
			err := testCase.rule.validate()

			// then
			require.Error(t, err)
			assert.EqualError(t, err, testCase.want)
		})
	}
}

func Test_should_list_rerefined_pdb_entries_once_when_entry_names_several_related_rows(t *testing.T) {
	// given
	summary := qualifyingSummary("9ABC")
	summary.Related = []rcsb.EntryRelatedEntry{
		{DBName: "PDB", DBID: "1abc", ContentType: "re-refinement"},
		{DBName: "PDB", DBID: "2DEF", ContentType: "unspecified"},
		{DBName: "EMDB", DBID: "EMD-1234", ContentType: "re-refinement"},
		{DBName: "PDB", DBID: "3GHI", ContentType: "re-refinement"},
		{DBName: "PDB", DBID: "1ABC", ContentType: "re-refinement"},
		{DBName: "PDB", DBID: "9ABC", ContentType: "re-refinement"},
		{DBName: "PDB", DBID: " ", ContentType: "re-refinement"},
	}

	// when
	originals := rerefinedPDBIDs(summary)

	// then
	assert.Equal(t, []string{"1ABC", "3GHI"}, originals)
}

func Test_should_list_no_rerefined_entries_when_entry_has_no_related_rows(t *testing.T) {
	// when
	originals := rerefinedPDBIDs(qualifyingSummary("9ABC"))

	// then
	assert.Empty(t, originals)
}
