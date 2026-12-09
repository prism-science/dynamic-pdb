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

// fakeScript stands in for the image's scripts: /bin/sh runs it as "python". It prints
// $FAKE_OUTPUT, and for a run it first checks that the model file is in its working directory and
// keeps its arguments there.
const fakeScript = `if [ "$1" = "--version" ]; then printf '%s' "$FAKE_VERSION_OUTPUT"; exit 0; fi
if [ ! -f "$2" ]; then echo "no model file $2 in $(pwd)" >&2; exit 1; fi
echo "$@" > arguments.txt
printf '%s' "$FAKE_OUTPUT"
if [ -n "$FAKE_STDERR" ]; then printf '%s' "$FAKE_STDERR" >&2; fi
if [ -n "$FAKE_CHILD_PID_FILE" ]; then sleep 30 & echo $! > "$FAKE_CHILD_PID_FILE"; fi
if [ -n "$FAKE_SLEEP" ]; then exec sleep "$FAKE_SLEEP"; fi
exit "${FAKE_EXIT:-0}"
`

const (
	identityJSON = `"software":{"name":"cctbx","version":"2026.10"},` +
		`"script":{"name":"model_rscc.py","version":"1","sha256":"` + sha + `"}`
	sha        = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	parameters = `"parameters":{"metric":"CC_mask","map_type":"2mFo-DFc","phases":"model","model_map":"Fc",` +
		`"map_coefficients":{"fill_missing":true,"isotropize":true,"count":41012},` +
		`"grid":{"resolution_factor":0.25,"n_real":[96,120,64]},` +
		`"mask":{"rule":"mmtbx five_cc model mask","solvent_radius_angstrom":1.1,"shrink_truncation_radius_angstrom":0.9,"point_count":1363322},` +
		`"resolution":{"d_min":1.2,"d_max":40.1},` +
		`"reflections":{"used":41012,"free_flags":true,"free_flags_labels":"_refln.status","free_count":2050},` +
		`"data":{"block":"r4n0xsf","blocks_in_file":2,"labels":"_refln.F_meas_au,_refln.F_meas_sigma_au","kind":"amplitudes",` +
		`"french_wilson":false,"crystal_symmetry_from":"data","space_group":"P 21 21 21"},` +
		`"fmodel":{"bulk_solvent":true,"anisotropic_scaling":true,"twin_law":null,"r_work":0.152,"r_free":0.175},` +
		`"scattering_table":"n_gaussian",` +
		`"atoms":{"included":3120,"hydrogens_removed":0,"with_altloc":412,"waters":301,"protein":2700,"ligands":119,"models_in_file":1},` +
		`"ensemble":{"members":1,"mode":null}}`
	okJSON = `{"status":"ok","value":0.9666,` + identityJSON + `,` + parameters + `,"seconds":6.4,"peak_rss_mb":690.5}`
)

type runnerTest struct {
	runner *Runner
	dir    string
}

func newRunnerTest(t *testing.T, timeout time.Duration) runnerTest {
	t.Helper()
	scripts := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(scripts, RSCCScript), []byte(fakeScript), 0o600))
	runner, err := NewRunner(Config{
		Python:        "/bin/sh",
		ScriptsDir:    scripts,
		Timeout:       timeout,
		MemoryLimitMB: 2048,
		CCTBXVersion:  "2026.10",
	})
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "model.cif"), []byte("data_x\n"), 0o600))
	return runnerTest{runner: runner, dir: dir}
}

func (test runnerTest) score(t *testing.T, output string) (RSCCResult, error) {
	t.Helper()
	t.Setenv("FAKE_OUTPUT", output)
	return test.runner.ModelRSCC(context.Background(), test.dir, "model.cif", "structure_factors.cif")
}

func Test_should_return_the_value_its_parameters_the_report_and_the_command_when_the_script_gives_a_value(t *testing.T) {
	// given
	test := newRunnerTest(t, time.Minute)

	// when
	result, err := test.score(t, okJSON)

	// then
	require.NoError(t, err)
	assert.Equal(t, RSCCStatusOK, result.Status)
	require.NotNil(t, result.Value)
	assert.InDelta(t, 0.9666, *result.Value, 1e-9)
	assert.Equal(t, Software{Name: "cctbx", Version: "2026.10"}, result.Software)
	assert.Equal(t, sha, result.Script.SHA256)
	require.NotNil(t, result.Parameters)
	assert.Equal(t, int64(1363322), result.Parameters.Mask.PointCount)
	assert.InDelta(t, 1.1, result.Parameters.Mask.SolventRadiusAngstrom, 0)
	assert.InDelta(t, 1.2, result.Parameters.Resolution.DMin, 0)
	assert.Equal(t, 3120, result.Parameters.Atoms.Included)
	assert.Equal(t, 119, result.Parameters.Atoms.Ligands)
	assert.InDelta(t, 0.9, result.Parameters.Mask.ShrinkTruncationRadiusAngstrom, 0)
	assert.JSONEq(t, okJSON, string(result.Report))
	scriptPath := filepath.Join(test.runner.cfg.ScriptsDir, RSCCScript)
	assert.Equal(t, "/bin/sh "+scriptPath+" --model model.cif --data structure_factors.cif --memory-limit-mb 2048", result.Command)
	arguments, err := os.ReadFile(filepath.Join(test.dir, "arguments.txt"))
	require.NoError(t, err)
	assert.Equal(t, "--model model.cif --data structure_factors.cif --memory-limit-mb 2048\n", string(arguments),
		"the script runs in the run's directory, with the files named relative to it")
}

func Test_should_return_the_reason_when_the_script_finds_no_value(t *testing.T) {
	// given
	test := newRunnerTest(t, time.Minute)

	// when
	result, err := test.score(t, `{"status":"no_value","reason":"no_usable_data","detail":"no amplitudes",`+identityJSON+`}`)

	// then
	require.NoError(t, err)
	assert.Equal(t, RSCCStatusNoValue, result.Status)
	assert.Equal(t, "no_usable_data", result.Reason)
	assert.Equal(t, "no amplitudes", result.Detail)
	assert.Nil(t, result.Value)
}

func Test_should_refuse_output_that_breaks_the_scripts_contract_when_the_script_exits_cleanly(t *testing.T) {
	cases := map[string]string{
		"not json":            "Traceback (most recent call last):",
		"two objects":         okJSON + okJSON,
		"unknown field":       strings.Replace(okJSON, `"seconds"`, `"surprise":1,"seconds"`, 1),
		"unknown nested":      strings.Replace(okJSON, `"rule"`, `"radius":2,"rule"`, 1),
		"unknown status":      strings.Replace(okJSON, `"status":"ok"`, `"status":"maybe"`, 1),
		"value above one":     strings.Replace(okJSON, `"value":0.9666`, `"value":1.5`, 1),
		"no value":            strings.Replace(okJSON, `"value":0.9666,`, ``, 1),
		"other metric":        strings.Replace(okJSON, `"metric":"CC_mask"`, `"metric":"CC_box"`, 1),
		"no mask points":      strings.Replace(okJSON, `"point_count":1363322`, `"point_count":0`, 1),
		"no parameters":       `{"status":"ok","value":0.9,` + identityJSON + `,"seconds":1,"peak_rss_mb":1}`,
		"no script hash":      strings.Replace(okJSON, sha, "", 1),
		"unknown reason":      `{"status":"no_value","reason":"cosmic_rays","detail":"",` + identityJSON + `}`,
		"no value with value": `{"status":"no_value","reason":"no_atoms","detail":"","value":0.5,` + identityJSON + `}`,
	}
	for name, output := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			test := newRunnerTest(t, time.Minute)

			// when
			_, err := test.score(t, output)

			// then
			require.ErrorIs(t, err, ErrScript)
		})
	}
}

func Test_should_refuse_a_value_from_another_cctbx_when_the_run_reports_a_version_that_is_not_pinned(t *testing.T) {
	// given
	test := newRunnerTest(t, time.Minute)

	// when
	_, err := test.score(t, strings.Replace(okJSON, `"version":"2026.10"`, `"version":"2026.11"`, 1))

	// then
	require.ErrorIs(t, err, ErrVersion)
}

func Test_should_say_why_a_run_failed_when_it_hits_the_memory_cap_exits_with_an_error_or_times_out(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		timeout time.Duration
		want    error
		detail  string
	}{
		{name: "memory cap", env: map[string]string{"FAKE_EXIT": "3"}, timeout: time.Minute, want: ErrMemoryLimit},
		{name: "error exit", env: map[string]string{"FAKE_EXIT": "1", "FAKE_STDERR": "Sorry: bad CIF"}, timeout: time.Minute,
			want: ErrScript, detail: "Sorry: bad CIF"},
		{name: "timeout", env: map[string]string{"FAKE_SLEEP": "30"}, timeout: 200 * time.Millisecond, want: ErrTimeout},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			// given
			test := newRunnerTest(t, testCase.timeout)
			for key, value := range testCase.env {
				t.Setenv(key, value)
			}

			// when
			started := time.Now()
			_, err := test.score(t, "")

			// then
			require.ErrorIs(t, err, testCase.want)
			assert.Contains(t, err.Error(), testCase.detail)
			assert.Less(t, time.Since(started), 15*time.Second)
		})
	}
}

func Test_should_check_the_images_cctbx_against_the_pin_when_the_job_starts(t *testing.T) {
	cases := []struct {
		name   string
		output string
		want   error
	}{
		{name: "pinned", output: `{` + identityJSON + `}`},
		{name: "other version", output: `{` + strings.Replace(identityJSON, "2026.10", "2026.11", 1) + `}`, want: ErrVersion},
		{name: "other software", output: `{` + strings.Replace(identityJSON, `"cctbx"`, `"phenix"`, 1) + `}`, want: ErrVersion},
		{name: "not json", output: `cctbx 2026.10`, want: ErrScript},
		{name: "no hash", output: `{` + strings.Replace(identityJSON, sha, "", 1) + `}`, want: ErrScript},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			// given
			test := newRunnerTest(t, time.Minute)
			t.Setenv("FAKE_VERSION_OUTPUT", testCase.output)

			// when
			identity, err := test.runner.CheckVersion(context.Background(), RSCCScript)

			// then
			if testCase.want != nil {
				require.ErrorIs(t, err, testCase.want)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, Software{Name: "cctbx", Version: "2026.10"}, identity.Software)
			assert.Equal(t, sha, identity.Script.SHA256)
		})
	}
}

func Test_should_refuse_a_runner_without_limits_when_the_config_misses_one(t *testing.T) {
	valid := Config{Python: "/bin/sh", ScriptsDir: "/app/mmtbx", Timeout: time.Minute, MemoryLimitMB: 1024, CCTBXVersion: "2026.10"}
	cases := map[string]func(cfg *Config){
		"no python":       func(cfg *Config) { cfg.Python = " " },
		"no scripts":      func(cfg *Config) { cfg.ScriptsDir = "" },
		"no timeout":      func(cfg *Config) { cfg.Timeout = 0 },
		"no memory limit": func(cfg *Config) { cfg.MemoryLimitMB = 0 },
		"no version":      func(cfg *Config) { cfg.CCTBXVersion = "" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			cfg := valid
			change(&cfg)

			// when
			_, err := NewRunner(cfg)

			// then
			require.Error(t, err)
		})
	}
}
