package modelcomputation_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/mmtbx"
	"dynamic-pdb/backend/internal/modelcomputation"
	"dynamic-pdb/backend/internal/modelcomputation/modelcomputationtest"
	"dynamic-pdb/backend/internal/models"
)

// inWorkspace runs use with the workspace of one claimed model and returns the model's row, and
// the files the workspace's directory held after use.
func (test testJob) inWorkspace(
	t *testing.T,
	claim models.ModelComputationClaim,
	use func(ctx context.Context, workspace *modelcomputation.Workspace) modelcomputation.Verdict,
) {
	t.Helper()
	test.queue.Claims = []models.ModelComputationClaim{claim}
	test.computation.score = func(ctx context.Context, _ models.ModelComputationClaim, workspace *modelcomputation.Workspace) (modelcomputation.Verdict, error) {
		return use(ctx, workspace), nil
	}
	require.NoError(t, test.job.Run(context.Background()))
}

func Test_should_download_the_model_unzipped_and_named_by_its_format_when_the_workspace_fetches_it(t *testing.T) {
	cases := map[string]struct {
		stored []byte
		format *string
		name   string
		text   string
	}{
		"gzipped mmCIF":        {format: new("mmcif"), name: "model.cif", text: modelCIF},
		"PDB without a format": {name: "model.pdb", text: modelPDB},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			test := newTestJob(t, testConfig())
			claim := test.claim(t)
			key, _ := test.files.StoredKey(*claim.ModelFile.URI)
			if testCase.format == nil {
				test.files.Objects[key] = []byte(testCase.text)
			}
			claim.ModelFile.Format = testCase.format
			var fetched string

			// when
			test.inWorkspace(t, claim, func(ctx context.Context, workspace *modelcomputation.Workspace) modelcomputation.Verdict {
				var stop *modelcomputation.Verdict
				fetched, stop = workspace.FetchModel(ctx, *claim.ModelFile)
				require.Nil(t, stop)
				return modelcomputation.NoValue("checked", "")
			})

			// then
			assert.Equal(t, testCase.name, fetched)
			assert.Equal(t, map[string]string{testCase.name: testCase.text}, test.computation.files)
		})
	}
}

func Test_should_say_why_a_file_is_not_read_now_when_the_workspace_cannot_fetch_it(t *testing.T) {
	external := "https://files.rcsb.org/download/4N0X-sf.cif"
	cases := map[string]struct {
		file   func(test testJob) models.ComputationFile
		status models.ModelComputationStatus
		reason string
		retry  bool
		waits  bool
	}{
		"not checked yet": {
			file:  func(testJob) models.ComputationFile { return models.ComputationFile{Name: "sf.cif", URI: &external} },
			waits: true,
		},
		"never copied": {
			file: func(testJob) models.ComputationFile {
				return models.ComputationFile{Name: "sf.cif", URI: &external, CopyStatus: new(models.CopyStatusOverLimit)}
			},
			status: models.ModelComputationStatusNoValue, reason: "data_not_stored",
		},
		"gzip header on other bytes": {
			file: func(test testJob) models.ComputationFile {
				test.files.Objects["entry/sf.cif"] = []byte{0x1f, 0x8b, 'n', 'o'}
				return models.ComputationFile{Name: "sf.cif", URI: new(modelcomputationtest.BucketURL + "entry/sf.cif")}
			},
			status: models.ModelComputationStatusNoValue, reason: "data_unreadable",
		},
		"download fails": {
			file: func(test testJob) models.ComputationFile {
				test.files.OpenErr = errors.New("connection reset")
				return models.ComputationFile{Name: "sf.cif", URI: new(modelcomputationtest.BucketURL + "entry/sf.cif")}
			},
			retry: true,
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given
			test := newTestJob(t, testConfig())
			claim := test.claim(t)
			file := testCase.file(test)

			// when
			test.inWorkspace(t, claim, func(ctx context.Context, workspace *modelcomputation.Workspace) modelcomputation.Verdict {
				stop := workspace.FetchFile(ctx, file, "data.cif", "data_not_stored", "data_unreadable")
				require.NotNil(t, stop)
				return *stop
			})

			// then
			switch {
			case testCase.waits:
				assert.Contains(t, test.queue.Deferred, claim.ModelID)
				assert.Contains(t, test.queue.Details[claim.ModelID], "the checksum job has not read sf.cif yet")
			case testCase.retry:
				assert.Contains(t, test.queue.Details[claim.ModelID], modelcomputation.ReasonDownload)
			default:
				assert.Equal(t, testCase.status, test.queue.Finished[claim.ModelID].Status)
				assert.Equal(t, testCase.reason, test.queue.Finished[claim.ModelID].Reason)
			}
		})
	}
}

func Test_should_fail_the_row_or_stop_the_run_when_the_script_run_returns_an_error(t *testing.T) {
	cases := map[string]struct {
		err      error
		status   models.ModelComputationStatus
		reason   string
		stopsRun bool
	}{
		"succeeded":       {status: models.ModelComputationStatusDone},
		"timed out":       {err: mmtbx.ErrTimeout, status: models.ModelComputationStatusFailed, reason: modelcomputation.ReasonTimeout},
		"out of memory":   {err: mmtbx.ErrMemoryLimit, status: models.ModelComputationStatusFailed, reason: modelcomputation.ReasonMemoryLimit},
		"broke contract":  {err: mmtbx.ErrScript, status: models.ModelComputationStatusFailed, reason: modelcomputation.ReasonScriptError},
		"other cctbx":     {err: mmtbx.ErrVersion, stopsRun: true},
		"could not start": {err: errors.New("exec: python: not found"), stopsRun: true},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			// given: a computation that turns its script run's error into its verdict by ScriptFailure
			test := newTestJob(t, testConfig())
			claim := test.claim(t)
			test.queue.Claims = []models.ModelComputationClaim{claim}
			test.computation.score = func(
				ctx context.Context,
				claim models.ModelComputationClaim,
				workspace *modelcomputation.Workspace,
			) (modelcomputation.Verdict, error) {
				verdict, err := modelcomputation.ScriptFailure(ctx, testCase.err)
				switch {
				case err != nil:
					return modelcomputation.Verdict{}, err
				case verdict != nil:
					return *verdict, nil
				default:
					return writes("")(ctx, claim, workspace)
				}
			}

			// when
			err := test.job.Run(context.Background())

			// then
			if testCase.stopsRun {
				require.Error(t, err)
				assert.NotContains(t, test.queue.Finished, claim.ModelID)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, testCase.status, test.queue.Finished[claim.ModelID].Status)
			assert.Equal(t, testCase.reason, test.queue.Finished[claim.ModelID].Reason)
		})
	}
}

func Test_should_record_the_scripts_settings_and_the_script_itself_as_the_runs_parameters_when_a_run_gives_values(t *testing.T) {
	// given
	settings := struct {
		HydrogenPositions string `json:"hydrogen_positions"`
		Counts            struct {
			Atoms int `json:"atoms"`
		} `json:"counts"`
	}{HydrogenPositions: "electron"}
	settings.Counts.Atoms = 845
	script := mmtbx.Script{Name: "molprobity.py", Version: "1", SHA256: "abc"}

	// when
	parameters, err := modelcomputation.RunParameters(settings, script)
	_, nilErr := modelcomputation.RunParameters(nil, script)

	// then
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"hydrogen_positions": "electron",
		"counts":             map[string]any{"atoms": float64(845)},
		"script":             map[string]any{"name": "molprobity.py", "version": "1", "sha256": "abc"},
	}, parameters)
	require.Error(t, nilErr)
}
