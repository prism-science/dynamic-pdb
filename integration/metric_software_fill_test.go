package integration

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type modelMetricsDocument struct {
	Data struct {
		Attributes struct {
			Metrics []struct {
				ID              string  `json:"id"`
				Key             string  `json:"key"`
				SoftwareName    *string `json:"software_name"`
				SoftwareVersion *string `json:"software_version"`
			} `json:"metrics"`
			MissingInfo *[]missingInfoItem `json:"missing_info"`
		} `json:"attributes"`
	} `json:"data"`
}

// fillModel is a model stored for the metric software fill: its primary file in the bucket, one
// run, and metrics that name neither their software nor their run.
type fillModel struct {
	ModelID string
	Metrics map[string]string
}

func Test_should_name_metric_software_from_each_model_file_when_the_fill_applies_after_a_dry_run(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if os.Getenv(integrationRunEnv) != "1" {
		t.Skip("set " + integrationRunEnv + "=1 to run integration tests")
	}

	// given: Multiconformer and Ensemble models from three PHENIX builds; models whose file gives
	// another R-free value, names another program, or cannot be read; a model with two runs; and a
	// Deposited model.
	root := repoRoot(t)
	fillBinaryPath := buildMetricSoftwareFill(t, root)
	backendBinaryPath := buildBackend(t, root)
	database, schemaEnv := setupMigratedSchema(t, root)
	s3 := newS3Stub(t)
	defer s3.Close()
	auth := seedUserAndIssueToken(t, database)
	entryID := seedActiveEntry(t, database, auth.UserID)
	rerefined := seedFillModel(t, database, s3, entryID, auth.UserID, `{"model_type": "Multiconformer"}`, "pdb",
		phenixHeaderFile("PHENIX (2.0_5824: ???)", "0.1578", "0.1803", "4.82", "0.22"),
		[][2]string{{"PHENIX", "2.0_5824"}},
		map[string]float64{"r_work": 0.1578, "r_free": 0.1803, "clashscore": 4.82, "ramachandran_outliers": 0.22})
	qFit := seedFillModel(t, database, s3, entryID, auth.UserID, `{"model_type": "Multiconformer"}`, "cif",
		"data_model_qFit\n_refine.ls_R_factor_R_work 0.1598\n_refine.ls_R_factor_R_free 0.1803\n"+
			"loop_\n_software.name\n_software.version\n_software.classification\nPhenix 2.0_5824 refinement\n\n"+
			"loop_\n_atom_site.group_PDB\n_atom_site.type_symbol\nATOM N\n",
		[][2]string{{"Phenix", "2.0_5824"}}, map[string]float64{"r_work": 0.1598, "r_free": 0.1803})
	ensembleRelease := seedFillModel(t, database, s3, entryID, auth.UserID, `{"model_type": "Ensemble"}`, "pdb",
		phenixHeaderFile("PHENIX (phenix.ensemble_refinement: 1.21.2_5419)", "0.1816", "0.1997", "NULL", "NULL"),
		[][2]string{{"PHENIX", "1.21.2_5419"}}, map[string]float64{"r_work": 0.1816, "r_free": 0.1997})
	ensembleDev := seedFillModel(t, database, s3, entryID, auth.UserID, `{"model_type": "Ensemble"}`, "pdb",
		phenixHeaderFile("PHENIX (phenix.ensemble_refinement: dev_5366)", "0.1612", "0.1921", "NULL", "NULL"),
		[][2]string{{"PHENIX", "phenix.ensemble_refinement"}}, map[string]float64{"r_work": 0.1612, "r_free": 0.1921})
	otherValue := seedFillModel(t, database, s3, entryID, auth.UserID, `{"model_type": "Multiconformer"}`, "pdb",
		phenixHeaderFile("PHENIX (2.0_5824: ???)", "0.1578", "0.2000", "4.82", "0.22"),
		[][2]string{{"PHENIX", "2.0_5824"}}, map[string]float64{"r_work": 0.1578, "r_free": 0.1803})
	otherProgram := seedFillModel(t, database, s3, entryID, auth.UserID, `{"model_type": "Multiconformer"}`, "pdb",
		phenixHeaderFile("REFMAC (5.8.0258)", "0.1578", "0.1803", "4.82", "0.22"),
		[][2]string{{"PHENIX", "2.0_5824"}}, map[string]float64{"r_work": 0.1578})
	twoRuns := seedFillModel(t, database, s3, entryID, auth.UserID, `{"model_type": "Multiconformer"}`, "pdb",
		phenixHeaderFile("PHENIX (2.0_5824: ???)", "0.1578", "0.1803", "4.82", "0.22"),
		[][2]string{{"PHENIX", "2.0_5824"}, {"qFit", "3.0"}}, map[string]float64{"r_work": 0.1578})
	unreadable := seedFillModel(t, database, s3, entryID, auth.UserID, `{"model_type": "Multiconformer"}`, "pdb", "",
		[][2]string{{"PHENIX", "2.0_5824"}}, map[string]float64{"r_work": 0.1578})
	deposited := seedFillModel(t, database, s3, entryID, auth.UserID, `{"model_type": "Deposited"}`, "pdb",
		phenixHeaderFile("PHENIX (2.0_5824: ???)", "0.1578", "0.1803", "4.82", "0.22"),
		[][2]string{{"PHENIX", "2.0_5824"}}, map[string]float64{"r_work": 0.1578})
	_, err := database.Conn.ExecContext(t.Context(),
		`update metrics set software_name = 'MolProbity', software_version = '4.5' where id = $1`,
		rerefined.Metrics["clashscore"])
	require.NoError(t, err)

	// when: a dry run.
	dryRun := runMetricSoftwareFill(t, root, fillBinaryPath, s3.URL(), schemaEnv)

	// then: nothing is written; the report counts what a run would fill and why it leaves the rest.
	assert.Contains(t, dryRun, "metric software fill finished apply=false models=8 models_filled=5 filled=10 "+
		"no_single_run=1 no_file=0 format_unsupported=0 read_failed=1 header_not_found=0 header_cut=0 "+
		"program_mismatch=1 key_not_in_header=0 value_missing_in_file=0 value_differs=1 changed_meanwhile=0 ")
	assert.Contains(t, dryRun, "metric software fill batch ")
	assert.Equal(t, "- -", metricSoftware(t, database, rerefined.Metrics["r_work"]))

	// when: the run that applies, and another one.
	applied := runMetricSoftwareFill(t, root, fillBinaryPath, s3.URL(), schemaEnv, "--apply")
	again := runMetricSoftwareFill(t, root, fillBinaryPath, s3.URL(), schemaEnv, "--apply")

	// then: each metric names the program and version its own file gives; the rest stay as they were.
	assert.Contains(t, applied, "apply=true models=8 models_filled=5 filled=10 ")
	assert.Contains(t, again, "models=4 models_filled=0 filled=0 ")
	assert.Equal(t, "PHENIX 2.0_5824", metricSoftware(t, database, rerefined.Metrics["r_work"]))
	assert.Equal(t, "PHENIX 2.0_5824", metricSoftware(t, database, rerefined.Metrics["ramachandran_outliers"]))
	assert.Equal(t, "MolProbity 4.5", metricSoftware(t, database, rerefined.Metrics["clashscore"]))
	assert.Equal(t, "Phenix 2.0_5824", metricSoftware(t, database, qFit.Metrics["r_free"]))
	assert.Equal(t, "PHENIX 1.21.2_5419", metricSoftware(t, database, ensembleRelease.Metrics["r_free"]))
	assert.Equal(t, "PHENIX dev_5366", metricSoftware(t, database, ensembleDev.Metrics["r_free"]))
	assert.Equal(t, "PHENIX 2.0_5824", metricSoftware(t, database, otherValue.Metrics["r_work"]))
	assert.Equal(t, "- -", metricSoftware(t, database, otherValue.Metrics["r_free"]))
	assert.Equal(t, "- -", metricSoftware(t, database, otherProgram.Metrics["r_work"]))
	assert.Equal(t, "- -", metricSoftware(t, database, twoRuns.Metrics["r_work"]))
	assert.Equal(t, "- -", metricSoftware(t, database, unreadable.Metrics["r_work"]))
	assert.Equal(t, "- -", metricSoftware(t, database, deposited.Metrics["r_work"]))

	// when: the API reads the models.
	backend := startBackendWithEnv(t, root, backendBinaryPath, s3.URL(), schemaEnv)
	modelsURL := backend.URL + "/v1/entries/" + entryID + "/models/"
	rerefinedDocument := getJSON[modelMetricsDocument](t, modelsURL+rerefined.ModelID, auth.AccessToken)
	ensembleDocument := getJSON[modelMetricsDocument](t, modelsURL+ensembleDev.ModelID, auth.AccessToken)
	otherValueDocument := getJSON[modelMetricsDocument](t, modelsURL+otherValue.ModelID, auth.AccessToken)

	// then: a filled model lists no metric software as missing, and two R-free values from
	// different PHENIX builds say which build each came from.
	require.NotNil(t, rerefinedDocument.Data.Attributes.MissingInfo)
	assert.Empty(t, *rerefinedDocument.Data.Attributes.MissingInfo)
	require.NotNil(t, ensembleDocument.Data.Attributes.MissingInfo)
	assert.Empty(t, *ensembleDocument.Data.Attributes.MissingInfo)
	assert.Equal(t, "r_free PHENIX dev_5366", apiMetricSoftware(ensembleDocument, "r_free"))
	assert.Equal(t, "r_free PHENIX 2.0_5824", apiMetricSoftware(rerefinedDocument, "r_free"))
	require.NotNil(t, otherValueDocument.Data.Attributes.MissingInfo)
	assert.Equal(t, []missingInfoItem{{Kind: "metric_software", MetricID: new(otherValue.Metrics["r_free"])}},
		*otherValueDocument.Data.Attributes.MissingInfo)
}

// phenixHeaderFile is a PHENIX-refined PDB-format model file: the header the fill reads, then
// coordinates.
func phenixHeaderFile(program string, rWork string, rFree string, clashscore string, ramachandran string) string {
	return "REMARK   3 REFINEMENT.\n" +
		"REMARK   3   PROGRAM     : " + program + "\n" +
		"REMARK   3   R VALUE            (WORKING SET) : " + rWork + "\n" +
		"REMARK   3   FREE R VALUE                     : " + rFree + "\n" +
		"REMARK   3  MOLPROBITY STATISTICS.\n" +
		"REMARK   3    ALL-ATOM CLASHSCORE : " + clashscore + "\n" +
		"REMARK   3    RAMACHANDRAN PLOT:\n" +
		"REMARK   3      OUTLIERS : " + ramachandran + " %\n" +
		"REMARK   3    ROTAMER:\n" +
		"REMARK   3      OUTLIERS :  9.99 %\n" +
		"ATOM      1  N   ALA A   1      11.104  13.207   9.447  1.00 20.00           N\n" +
		"END\n"
}

// seedFillModel stores a model as an upload does, its file in the bucket: a pending revision gets
// its primary file, its runs (software name and version each) and its metrics, and is then
// published. Empty contents leave the file out of the bucket, so reading it fails.
func seedFillModel(
	t *testing.T,
	database integrationDB,
	s3 *s3Stub,
	entryID string,
	createdBy string,
	metadata string,
	format string,
	contents string,
	runs [][2]string,
	metrics map[string]float64,
) fillModel {
	t.Helper()
	modelID := "model-" + uuid.NewString()
	now := time.Now().UTC()
	seedModel(t, database, entryID, modelID, createdBy, now, metadata, "pending")
	artifactID := uuid.New()
	objectPath := fmt.Sprintf("/dynamic-pdb/%s/models/%s/artifacts/%s/model.%s", entryID, modelID, artifactID, format)
	if contents != "" {
		s3.recordBody(objectPath, []byte(contents))
	}
	seeded := fillModel{ModelID: modelID, Metrics: map[string]string{}}
	runInTransactionForTest(t, database, func(transaction *sql.Tx) {
		exec := func(query string, args ...any) {
			_, err := transaction.ExecContext(t.Context(), query, args...)
			require.NoError(t, err, query)
		}
		var revisionID uuid.UUID
		require.NoError(t, transaction.QueryRowContext(t.Context(),
			`select id from model_revisions where model_id = $1 and state = 'pending'`, modelID).Scan(&revisionID))
		exec(`insert into artifacts(id, name, level, uri, format, metadata, created_by, created_at, type)
		      values ($1, $2, 'L2', $3, $4, '{}'::jsonb, $5, $6, 'model')`,
			artifactID, "model."+format, s3.URL()+objectPath, format, createdBy, now)
		exec(`insert into model_revision_artifacts(model_revision_id, artifact_id) values ($1, $2)`, revisionID, artifactID)
		exec(`update model_revisions set primary_artifact_id = $2 where id = $1`, revisionID, artifactID)
		for _, run := range runs {
			runID := uuid.New()
			exec(`insert into runs(id, name, software_name, software_version, parameters, metadata, created_by, created_at, updated_at)
			      values ($1, 'refinement', $2, $3, '{}'::jsonb, '{}'::jsonb, $4, $5, $5)`, runID, run[0], run[1], createdBy, now)
			exec(`insert into model_revision_runs(model_revision_id, run_id) values ($1, $2)`, revisionID, runID)
		}
		for key, value := range metrics {
			metricID := uuid.New()
			exec(`insert into metrics(id, key, value, created_at) values ($1, $2, $3, $4)`, metricID, key, value, now)
			exec(`insert into model_revision_metrics(model_revision_id, metric_id) values ($1, $2)`, revisionID, metricID)
			seeded.Metrics[key] = metricID.String()
		}
	})
	publishSeededModel(t, database, modelID)
	return seeded
}

func buildMetricSoftwareFill(t *testing.T, root string) string {
	t.Helper()
	binaryPath := filepath.Join(t.TempDir(), "dynamic-pdb-metric-software-fill")
	cmd := exec.Command(goCommand(), "build", "-o", binaryPath, "./backend/cmd/metric-software-fill")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOCACHE="+filepath.Join(root, ".tmp", "go-build-cache"))
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))
	return binaryPath
}

func runMetricSoftwareFill(t *testing.T, root string, binaryPath string, s3URL string, extraEnv []string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), binaryPath, args...)
	cmd.Dir = filepath.Join(root, "backend")
	cmd.Env = append(os.Environ(),
		"DYNAMIC_PDB_ENV=local",
		"DYNAMIC_PDB_CDN_S3_ENDPOINT="+s3URL,
		"DYNAMIC_PDB_CDN_S3_ACCESS_KEY_ID=AKIAEXAMPLE",
		"DYNAMIC_PDB_CDN_S3_SECRET_ACCESS_KEY=secret",
		"AWS_EC2_METADATA_DISABLED=true",
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	require.NoError(t, cmd.Run(), output.String())
	return output.String()
}

// metricSoftware returns a metric's software name and version as stored, "-" for none.
func metricSoftware(t *testing.T, database integrationDB, metricID string) string {
	t.Helper()
	var name, version sql.NullString
	require.NoError(t, database.Conn.QueryRowContext(t.Context(),
		`select software_name, software_version from metrics where id = $1`, metricID).Scan(&name, &version))
	return nullOrDash(name) + " " + nullOrDash(version)
}

func nullOrDash(value sql.NullString) string {
	if !value.Valid {
		return "-"
	}
	return value.String
}

// apiMetricSoftware returns "<key> <software name> <software version>" of a model's metric as the
// API gives it.
func apiMetricSoftware(document modelMetricsDocument, key string) string {
	for _, metric := range document.Data.Attributes.Metrics {
		if metric.Key == key {
			return fmt.Sprintf("%s %s %s", key, optionalText(metric.SoftwareName), optionalText(metric.SoftwareVersion))
		}
	}
	return ""
}

func optionalText(value *string) string {
	if value == nil {
		return "-"
	}
	return *value
}
