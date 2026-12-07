package mmtbx

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// molProbityOKJSON (built from the parts below) is molprobity.py's output for PDB entry 4QO4 (its
// test fixture), as the image printed it.
const (
	molProbityIdentityJSON = `"software":{"name":"cctbx","version":"2026.10"},` +
		`"script":{"name":"molprobity.py","version":"1","sha256":"` + sha + `"}`
	// molProbityParametersOpenJSON is the parameters object without its closing brace.
	molProbityParametersOpenJSON = `"parameters":{"altlocs":"no clash between atoms of different altlocs",` +
		`"counts":{"atoms":845,"clashes":25,"hydrogen_atoms_in_file":0,"probe_atoms":1561,"ramachandran_favored":83,` +
		`"ramachandran_residues":85,"rotamer_outliers":5,"rotamer_residues":83},` +
		`"existing_hydrogens":"rebuilt with Reduce","hydrogen_positions":"electron","ligands_without_hydrogen_rules":[],` +
		`"model_sha256":"6296c970a9fb9c3432c7525d28ed6734467bdfae7a762db65386189022410f23",` +
		`"probe_occupancy":"atoms with occupancy <= 0.01 are left out of Probe's contacts",` +
		`"tools":{"geostd_commit":"9003636d676d4602523673d7f4578135cf38ebcb","probe_commit":"f3e0fadd3986d228f3b37c17f4ec20a7391daf37",` +
		`"probe_version":"probe.2.27.101226","reduce_commit":"6749e64de95fd37bc552014c03a0ababba8a8ef3",` +
		`"reduce_version":"reduce.4.17.261012","reference_data_commit":"7b0c33dd2885380f44c49ede639d84d5e87abad9"}`
	molProbityParametersJSON = molProbityParametersOpenJSON + `}`
	molProbityValuesJSON     = `"values":{"clashscore":16.01537475976938,"molprobity_score":2.3755074737192965,` +
		`"ramachandran_favored_percent":97.6470588235294,"rotamer_outliers_percent":6.024096385542169}`
	molProbityOKJSON = `{"status":"ok","reason":"","detail":"",` + molProbityIdentityJSON + `,` +
		molProbityParametersJSON + `,"unavailable":{},` + molProbityValuesJSON + `,"seconds":3.18,"peak_rss_mb":693.6}`
	// molProbityPartialJSON is an ok result of a model without side chains rotalyze scores.
	molProbityPartialJSON = `{"status":"ok","reason":"","detail":"",` + molProbityIdentityJSON + `,` +
		molProbityParametersJSON + `,"unavailable":{"rotamer_outliers_percent":"no_rotamer_residues",` +
		`"molprobity_score":"no_rotamer_residues"},"values":{"clashscore":4.5,"molprobity_score":null,` +
		`"ramachandran_favored_percent":100.0,"rotamer_outliers_percent":null},"seconds":1.0,"peak_rss_mb":600.0}`

	// molProbityEnsembleJSON is a per-member result of a 2-member Ensemble: member 1 is 4QO4, member
	// 2 has other values (its score is MolProbity's formula of them); the model's values are their
	// means, with the spread of the two MolProbity values.
	molProbityMemberCountsJSON = `"counts":{"atoms":845,"clashes":25,"probe_atoms":1561,"ramachandran_favored":83,` +
		`"ramachandran_residues":85,"rotamer_outliers":5,"rotamer_residues":83}`
	molProbityEnsembleJSON = `{"status":"ok","reason":"","detail":"",` + molProbityIdentityJSON + `,` +
		molProbityParametersOpenJSON + `,"ensemble":{"members":2,` +
		`"aggregation":"mean over 2 members, equal weights",` +
		`"member_occupancy":"a member whose atoms share one occupancy is scored at occupancy 1",` +
		`"spread":"population standard deviation over the members (divides by N)"}},"unavailable":{},` +
		`"values":{"clashscore":12.00768737988469,"molprobity_score":2.020131856624654,` +
		`"ramachandran_favored_percent":97.8235294117647,"rotamer_outliers_percent":4.0120481927710845},` +
		`"members":{"1":{` + molProbityValuesJSON + `,"unavailable":{},` + molProbityMemberCountsJSON +
		`,"occupancy_in_file":0.5,"seconds":1.4},` +
		`"2":{"values":{"clashscore":8.0,"molprobity_score":1.6647562395300115,"ramachandran_favored_percent":98.0,` +
		`"rotamer_outliers_percent":2.0},"unavailable":{},` + molProbityMemberCountsJSON + `,"occupancy_in_file":0.5,"seconds":1.3}},` +
		`"spread":{"clashscore":{"max":16.01537475976938,"mean":12.00768737988469,"min":8.0,"n":2,"sd":4.00768737988469},` +
		`"molprobity_score":{"max":2.3755074737192965,"mean":2.020131856624654,"min":1.6647562395300115,"n":2,` +
		`"sd":0.3553756170946425}},"seconds":3.18,"peak_rss_mb":693.6}`
)

// molProbityEnsembleMemberLackingJSON is molProbityEnsembleJSON with member 2 lacking its rotamer
// value and so its score: the model lacks both, as member_values_missing, without a score spread.
var molProbityEnsembleMemberLackingJSON = replaceEach(molProbityEnsembleJSON,
	`"molprobity_score":1.6647562395300115,"ramachandran_favored_percent":98.0,"rotamer_outliers_percent":2.0},`+
		`"unavailable":{}`,
	`"molprobity_score":null,"ramachandran_favored_percent":98.0,"rotamer_outliers_percent":null},`+
		`"unavailable":{"molprobity_score":"no_rotamer_residues","rotamer_outliers_percent":"no_rotamer_residues"}`,
	`}},"unavailable":{},"values":{"clashscore":12.00768737988469,"molprobity_score":2.020131856624654,`,
	`}},"unavailable":{"molprobity_score":"member_values_missing","rotamer_outliers_percent":"member_values_missing"},`+
		`"values":{"clashscore":12.00768737988469,"molprobity_score":null,`,
	`"rotamer_outliers_percent":4.0120481927710845}`, `"rotamer_outliers_percent":null}`,
	`,"molprobity_score":{"max":2.3755074737192965,"mean":2.020131856624654,"min":1.6647562395300115,"n":2,`+
		`"sd":0.3553756170946425}`, ``,
)

// replaceEach replaces each old with its new in text, once; each old must be in text.
func replaceEach(text string, oldNew ...string) string {
	for i := 0; i < len(oldNew); i += 2 {
		if !strings.Contains(text, oldNew[i]) {
			panic("replaceEach: not found: " + oldNew[i])
		}
		text = strings.Replace(text, oldNew[i], oldNew[i+1], 1)
	}
	return text
}

func newMolProbityRunnerTest(t *testing.T) runnerTest {
	t.Helper()
	scripts := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(scripts, MolProbityScript), []byte(fakeScript), 0o600))
	runner, err := NewRunner(Config{
		Python:        "/bin/sh",
		ScriptsDir:    scripts,
		Timeout:       time.Minute,
		MemoryLimitMB: 3072,
		CCTBXVersion:  "2026.10",
	})
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "model.pdb"), []byte("END\n"), 0o600))
	return runnerTest{runner: runner, dir: dir}
}

func (test runnerTest) molProbity(t *testing.T, output string, positions HydrogenPositions) (MolProbityResult, error) {
	t.Helper()
	return test.molProbityIn(t, output, positions, MolProbityModeWholeModel)
}

func (test runnerTest) molProbityIn(t *testing.T, output string, positions HydrogenPositions, mode MolProbityMode) (MolProbityResult, error) {
	t.Helper()
	t.Setenv("FAKE_OUTPUT", output)
	return test.runner.MolProbity(context.Background(), test.dir, "model.pdb", positions, mode)
}

func Test_should_return_the_values_their_parameters_the_report_and_the_command_when_molprobity_scores_a_model(t *testing.T) {
	// given
	test := newMolProbityRunnerTest(t)

	// when
	result, err := test.molProbity(t, molProbityOKJSON, HydrogenPositionsElectron)

	// then
	require.NoError(t, err)
	assert.Equal(t, MolProbityStatusOK, result.Status)
	require.NotNil(t, result.Values)
	require.NotNil(t, result.Values.Clashscore)
	require.NotNil(t, result.Values.MolProbityScore)
	assert.InDelta(t, 16.01537475976938, *result.Values.Clashscore, 1e-12)
	assert.InDelta(t, 2.3755074737192965, *result.Values.MolProbityScore, 1e-12)
	assert.Empty(t, result.Unavailable)
	assert.Equal(t, Software{Name: "cctbx", Version: "2026.10"}, result.Software)
	require.NotNil(t, result.Parameters)
	assert.Equal(t, 1561, result.Parameters.Counts.ProbeAtoms)
	assert.Equal(t, "6749e64de95fd37bc552014c03a0ababba8a8ef3", result.Parameters.Tools.ReduceCommit)
	assert.JSONEq(t, molProbityOKJSON, string(result.Report))
	scriptPath := filepath.Join(test.runner.cfg.ScriptsDir, MolProbityScript)
	assert.Equal(t, "/bin/sh "+scriptPath+" --model model.pdb --hydrogen-positions electron --memory-limit-mb 3072", result.Command)
	arguments, err := os.ReadFile(filepath.Join(test.dir, "arguments.txt"))
	require.NoError(t, err)
	assert.Equal(t, "--model model.pdb --hydrogen-positions electron --memory-limit-mb 3072\n", string(arguments),
		"the script runs in the run's directory, with the model named relative to it")
}

func Test_should_return_the_values_there_are_and_why_the_others_are_missing_when_molprobity_scores_part_of_a_model(t *testing.T) {
	// given
	test := newMolProbityRunnerTest(t)

	// when
	result, err := test.molProbity(t, molProbityPartialJSON, HydrogenPositionsElectron)

	// then
	require.NoError(t, err)
	require.NotNil(t, result.Values.Clashscore)
	assert.InDelta(t, 4.5, *result.Values.Clashscore, 0)
	assert.Nil(t, result.Values.MolProbityScore)
	assert.Equal(t, "no_rotamer_residues", result.Unavailable[MolProbityValueScore])
}

func Test_should_return_the_members_means_each_members_values_and_the_spread_when_molprobity_scores_an_ensemble_per_member(t *testing.T) {
	// given
	test := newMolProbityRunnerTest(t)

	// when
	result, err := test.molProbityIn(t, molProbityEnsembleJSON, HydrogenPositionsElectron, MolProbityModePerMember)

	// then
	require.NoError(t, err)
	require.NotNil(t, result.Values.Clashscore)
	assert.InDelta(t, 12.00768737988469, *result.Values.Clashscore, 1e-12)
	require.NotNil(t, result.Parameters.Ensemble)
	assert.Equal(t, "mean over 2 members, equal weights", result.Parameters.Ensemble.Aggregation)
	require.Len(t, result.Members, 2)
	assert.InDelta(t, 8.0, *result.Members["2"].Values.Clashscore, 0)
	assert.InDelta(t, 0.5, result.Members["1"].OccupancyInFile, 0)
	assert.InDelta(t, 4.00768737988469, result.Spread[MolProbityValueClashscore].SD, 1e-12)
	assert.Contains(t, result.Command, " --hydrogen-positions electron --per-member --memory-limit-mb 3072")
}

func Test_should_return_the_reason_when_molprobity_finds_no_value(t *testing.T) {
	// given
	test := newMolProbityRunnerTest(t)

	// when
	result, err := test.molProbity(t, `{"status":"no_value","reason":"multiple_models","detail":"2 MODEL records",`+
		`"values":null,"unavailable":null,"parameters":null,"seconds":0,"peak_rss_mb":80.0,`+molProbityIdentityJSON+`}`,
		HydrogenPositionsElectron)

	// then
	require.NoError(t, err)
	assert.Equal(t, MolProbityStatusNoValue, result.Status)
	assert.Equal(t, "multiple_models", result.Reason)
	assert.Nil(t, result.Values)
}

func Test_should_refuse_output_that_breaks_molprobitys_contract_when_the_script_exits_cleanly(t *testing.T) {
	replace := func(old, replacement string) string {
		require.Contains(t, molProbityOKJSON, old)
		return strings.Replace(molProbityOKJSON, old, replacement, 1)
	}
	cases := map[string]struct {
		output    string
		positions HydrogenPositions
	}{
		"not json":         {output: "Traceback (most recent call last):"},
		"unknown field":    {output: replace(`"seconds":3.18`, `"seconds":3.18,"extra":1`)},
		"unknown status":   {output: replace(`"status":"ok"`, `"status":"maybe"`)},
		"other cctbx":      {output: replace(`"version":"2026.10"`, `"version":"2026.11"`)},
		"no script sha":    {output: replace(`"sha256":"`+sha+`"`, `"sha256":""`)},
		"other positions":  {output: molProbityOKJSON, positions: HydrogenPositionsNuclear},
		"score off":        {output: replace(`"molprobity_score":2.3755074737192965`, `"molprobity_score":2.5`)},
		"negative clashes": {output: replace(`"clashscore":16.01537475976938`, `"clashscore":-1`)},
		"percent over 100": {output: replace(`"ramachandran_favored_percent":97.6470588235294`, `"ramachandran_favored_percent":101`)},
		"missing value without reason": {output: replace(`"molprobity_score":2.3755074737192965`,
			`"molprobity_score":null`)},
		"value with a reason": {output: replace(`"unavailable":{}`,
			`"unavailable":{"clashscore":"no_probe_atoms"}`)},
		"unknown missing reason": {output: strings.Replace(molProbityPartialJSON,
			`"molprobity_score":"no_rotamer_residues"`, `"molprobity_score":"tired"`, 1)},
		"score without components": {output: strings.Replace(molProbityPartialJSON,
			`"molprobity_score":null`, `"molprobity_score":1.2`, 1)},
		"no tool commit": {output: replace(`"reduce_commit":"6749e64de95fd37bc552014c03a0ababba8a8ef3"`,
			`"reduce_commit":""`)},
		"no model sha": {output: replace(`"model_sha256":"6296c970a9fb9c3432c7525d28ed6734467bdfae7a762db65386189022410f23"`,
			`"model_sha256":""`)},
		"unknown no_value reason": {output: `{"status":"no_value","reason":"tired","detail":"","values":null,` +
			`"unavailable":null,"parameters":null,"seconds":0,"peak_rss_mb":1,` + molProbityIdentityJSON + `}`},
		"no_value with values": {output: `{"status":"no_value","reason":"no_atoms","detail":"",` + molProbityValuesJSON +
			`,"unavailable":null,"parameters":null,"seconds":0,"peak_rss_mb":1,` + molProbityIdentityJSON + `}`},
		"whole model with members": {output: molProbityEnsembleJSON},
		"whole model, a member's value missing": {output: replace(`"unavailable":{}`,
			`"unavailable":{"clashscore":"member_values_missing"}`)},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			test := newMolProbityRunnerTest(t)
			positions := testCase.positions
			if positions == "" {
				positions = HydrogenPositionsElectron
			}

			// when
			_, err := test.molProbity(t, testCase.output, positions)

			// then
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrScript)
		})
	}
}

func Test_should_say_a_members_values_are_missing_when_one_member_of_an_ensemble_lacks_them(t *testing.T) {
	// given
	test := newMolProbityRunnerTest(t)

	// when
	result, err := test.molProbityIn(t, molProbityEnsembleMemberLackingJSON, HydrogenPositionsElectron, MolProbityModePerMember)

	// then
	require.NoError(t, err)
	assert.Nil(t, result.Values.MolProbityScore)
	assert.Equal(t, map[string]string{
		MolProbityValueScore:           MolProbityUnavailableMemberValuesMissing,
		MolProbityValueRotamerOutliers: MolProbityUnavailableMemberValuesMissing,
	}, result.Unavailable)
	assert.NotContains(t, result.Spread, MolProbityValueScore)
}

func Test_should_accept_a_member_at_occupancy_0_when_a_pdb_file_rounds_one_over_n_below_0_005(t *testing.T) {
	// given -- an Ensemble of more than 200 members, written with two decimals
	test := newMolProbityRunnerTest(t)
	output := strings.ReplaceAll(molProbityEnsembleJSON, `"occupancy_in_file":0.5`, `"occupancy_in_file":0.0`)

	// when
	result, err := test.molProbityIn(t, output, HydrogenPositionsElectron, MolProbityModePerMember)

	// then
	require.NoError(t, err)
	assert.InDelta(t, 0.0, result.Members["2"].OccupancyInFile, 0)
}

func Test_should_refuse_a_per_member_result_that_breaks_the_ensembles_contract_when_the_script_exits_cleanly(t *testing.T) {
	replace := func(old, replacement string) string {
		require.Contains(t, molProbityEnsembleJSON, old)
		return strings.Replace(molProbityEnsembleJSON, old, replacement, 1)
	}
	cases := map[string]string{
		"a whole-model result": molProbityOKJSON,
		"mean off":             replace(`"values":{"clashscore":12.00768737988469`, `"values":{"clashscore":12.5`),
		"other aggregation":    replace(`"aggregation":"mean over 2 members, equal weights"`, `"aggregation":"median"`),
		"members miscounted":   replace(`"ensemble":{"members":2`, `"ensemble":{"members":3`),
		"member score off": replace(`"molprobity_score":1.6647562395300115,"ramachandran_favored_percent":98.0`,
			`"molprobity_score":1.7,"ramachandran_favored_percent":98.0`),
		"member occupancy above 1":          replace(`"occupancy_in_file":0.5,"seconds":1.3`, `"occupancy_in_file":1.5,"seconds":1.3`),
		"member not a model number":         replace(`"members":{"1":{`, `"members":{"garbage":{`),
		"member number with a leading zero": replace(`"members":{"1":{`, `"members":{"01":{`),
		"member number 0":                   replace(`"members":{"1":{`, `"members":{"0":{`),
		"missing for a member's reason though another member has it": strings.ReplaceAll(
			molProbityEnsembleMemberLackingJSON, `"member_values_missing"`, `"no_rotamer_residues"`),
		"value though a member lacks it": replace(
			`"molprobity_score":1.6647562395300115,"ramachandran_favored_percent":98.0,`+
				`"rotamer_outliers_percent":2.0},"unavailable":{}`,
			`"molprobity_score":null,"ramachandran_favored_percent":98.0,"rotamer_outliers_percent":null},`+
				`"unavailable":{"molprobity_score":"no_rotamer_residues","rotamer_outliers_percent":"no_rotamer_residues"}`),
		"spread missing": replace(`"spread":{"clashscore":{"max":16.01537475976938,"mean":12.00768737988469,"min":8.0,"n":2,"sd":4.00768737988469},`,
			`"spread":{`),
		"spread off":    replace(`"min":8.0,"n":2`, `"min":7.0,"n":2`),
		"spread sd off": replace(`"min":8.0,"n":2,"sd":4.00768737988469`, `"min":8.0,"n":2,"sd":0`),
	}
	for name, output := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			test := newMolProbityRunnerTest(t)

			// when
			_, err := test.molProbityIn(t, output, HydrogenPositionsElectron, MolProbityModePerMember)

			// then
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrScript)
		})
	}
}

func Test_should_refuse_to_run_when_the_mode_is_unknown(t *testing.T) {
	// given
	test := newMolProbityRunnerTest(t)

	// when
	_, err := test.molProbityIn(t, molProbityOKJSON, HydrogenPositionsElectron, MolProbityMode("pooled"))

	// then
	require.Error(t, err)
	_, statErr := os.Stat(filepath.Join(test.dir, "arguments.txt"))
	assert.True(t, os.IsNotExist(statErr), "the script did not run")
}

func Test_should_refuse_to_run_when_the_hydrogen_positions_are_unknown(t *testing.T) {
	// given
	test := newMolProbityRunnerTest(t)

	// when
	_, err := test.molProbity(t, molProbityOKJSON, HydrogenPositions("riding"))

	// then
	require.Error(t, err)
	_, statErr := os.Stat(filepath.Join(test.dir, "arguments.txt"))
	assert.True(t, os.IsNotExist(statErr), "the script did not run")
}
