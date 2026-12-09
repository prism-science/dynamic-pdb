// Package jobs is the model-rscc job: it gives every X-ray model with its entry's deposited
// structure factors a whole-model RSCC (CC_mask), computed with the pinned cctbx by
// backend/mmtbx/scripts/model_rscc.py, and stores each value in a new revision of the model with
// the run that computed it. When MolProbity is switched on, its calculator (molprobity.go) scores
// the same models after the RSCC, and the job writes both kinds' values in one revision.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	revisions "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/mmtbx"
	"dynamic-pdb/backend/internal/modelcomputation"
	"dynamic-pdb/backend/internal/models"
)

const (
	// runRef names the change's one run, which makes its one metric.
	runRef = "rscc"
	// rsccName names the value in change summaries.
	rsccName = "whole-model RSCC (CC_mask)"
	// reportFilename is the name of the run's output file: the script's JSON report.
	reportFilename = "model_rscc.json"
	// dataFilename is the structure-factor file in the run's working directory; the run's command
	// names it.
	dataFilename = "structure_factors.cif"
)

// The reasons a model gets no value before the script runs, besides the ones every computation
// has (modelcomputation.ReasonEntryNotActive and the rest). The script's own reasons
// (mmtbx.RSCCNoValueReasons) complete the list the job's summary counts by.
const (
	reasonNotXRay           = "not_xray"
	reasonNoDepositedData   = "no_deposited_structure_factors"
	reasonDataFileNotStored = "data_file_not_stored"
	// reasonDataFileUnreadable is also one of the script's reasons: the same file fails the same way.
	reasonDataFileUnreadable = "data_file_unreadable"
)

// Config is the job's settings.
type Config = modelcomputation.Config

// Scorer runs model_rscc.py (mmtbx.Runner).
type Scorer interface {
	CheckVersion(ctx context.Context, script string) (mmtbx.Identity, error)
	ModelRSCC(ctx context.Context, dir string, modelFile string, dataFile string) (mmtbx.RSCCResult, error)
}

// NewModelRSCCJob is the job that scores the models in the model_rscc queue (queue) one at a time,
// then with each of later, the calculators after the RSCC. Several pods share the queues. scorer is
// the image's runner: it also checks the later calculators' scripts, which run in the same image.
func NewModelRSCCJob(
	queue modelcomputation.Queue,
	files modelcomputation.Files,
	scorer Scorer,
	writer modelcomputation.Writer,
	cfg Config,
	logger *slog.Logger,
	later ...modelcomputation.Calculator,
) (*modelcomputation.Job, error) {
	if scorer == nil {
		return nil, errors.New("model rscc job: scorer is required")
	}
	calculators := append([]modelcomputation.Calculator{{Computation: &RSCC{scorer: scorer}, Queue: queue}}, later...)
	return modelcomputation.NewJob(calculators, scorer, files, writer, cfg, logger)
}

// RSCC is the model_rscc kind's computation: a whole-model RSCC from the model's coordinate file
// and its entry's deposited structure factors.
type RSCC struct {
	scorer Scorer
}

func (c *RSCC) Name() string {
	return "model rscc"
}

func (c *RSCC) Script() string {
	return mmtbx.RSCCScript
}

// ineligible is the no-value verdict on a claimed model that cannot get a value as it is now, or
// nil when it can. Rows are queued only for eligible models; a model changes after it is queued.
func ineligible(claim models.ModelComputationClaim) *modelcomputation.Verdict {
	var result modelcomputation.Verdict
	switch {
	case !claim.EntryActive:
		result = modelcomputation.NoValue(modelcomputation.ReasonEntryNotActive, "the entry is not active")
	case !claim.ModelActive:
		result = modelcomputation.NoValue(modelcomputation.ReasonModelNotActive, "the model is not active")
	case claim.Method == nil || *claim.Method != string(models.StructureMethodXRayCrystallography):
		result = modelcomputation.NoValue(reasonNotXRay, "the entry's structure method is not X-ray crystallography")
	case claim.RevisionID == nil || claim.ModelFile == nil:
		result = modelcomputation.NoValue(modelcomputation.ReasonNoModelFile, "the model's active revision has no coordinate file")
	case claim.DataFile == nil:
		result = modelcomputation.NoValue(reasonNoDepositedData,
			"the model's active revision does not link the entry's deposited structure factors")
	default:
		return nil
	}
	return &result
}

// Score computes the model's value and returns it to write, or says why there is none. Without a
// new value, it removes the calculator's own value from other files than the revision's
// (staleValue). It returns an error only when the run cannot go on: the image changed, or the
// script could not start.
func (c *RSCC) Score(
	ctx context.Context,
	claim models.ModelComputationClaim,
	workspace *modelcomputation.Workspace,
) (modelcomputation.Verdict, error) {
	verdict, err := c.score(ctx, claim, workspace)
	if err != nil {
		return modelcomputation.Verdict{}, err
	}
	return verdict.RemoveStale(staleValue(claim)), nil
}

// staleValue is the model's rscc when the calculator computed it from other files than the
// revision's coordinate file and deposited structure factors, and the model may get a new revision:
// its entry and model are active and its active revision has a coordinate file.
func staleValue(claim models.ModelComputationClaim) []modelcomputation.Stale {
	if reason, _ := modelcomputation.Eligible(claim); reason != "" || claim.StaleRSCCMetricID == nil {
		return nil
	}
	return []modelcomputation.Stale{{Key: models.MetricKeyRSCC, MetricID: *claim.StaleRSCCMetricID, Name: rsccName}}
}

// score is Score without the stale value.
func (c *RSCC) score(
	ctx context.Context,
	claim models.ModelComputationClaim,
	workspace *modelcomputation.Workspace,
) (modelcomputation.Verdict, error) {
	if stop := ineligible(claim); stop != nil {
		return *stop, nil
	}
	if claim.CurrentRSCCMetricID != nil && !claim.Rescore {
		return modelcomputation.Current(*claim.RevisionID,
			"the active revision already has a current rscc: metric "+claim.CurrentRSCCMetricID.String()), nil
	}
	modelFile, stop := workspace.FetchModel(ctx, *claim.ModelFile)
	if stop != nil {
		return *stop, nil
	}
	if stop := workspace.FetchFile(ctx, *claim.DataFile, dataFilename, reasonDataFileNotStored, reasonDataFileUnreadable); stop != nil {
		return *stop, nil
	}

	runStarted := workspace.Now()
	rscc, err := c.scorer.ModelRSCC(ctx, workspace.Dir, modelFile, dataFilename)
	runFinished := workspace.Now()
	if stop, err := modelcomputation.ScriptFailure(ctx, err); stop != nil || err != nil {
		if err != nil {
			return modelcomputation.Verdict{}, fmt.Errorf("%s: %w", mmtbx.RSCCScript, err)
		}
		return *stop, nil
	}
	switch rscc.Status {
	case mmtbx.RSCCStatusNoValue:
		return modelcomputation.NoValue(rscc.Reason, rscc.Detail), nil
	case mmtbx.RSCCStatusOK:
		return values(claim, rscc, runStarted, runFinished)
	default:
		return modelcomputation.Verdict{}, fmt.Errorf("unknown rscc status %q", rscc.Status)
	}
}

// values is the run and the metric the job writes in the model's new revision.
func values(
	claim models.ModelComputationClaim,
	rscc mmtbx.RSCCResult,
	runStarted time.Time,
	runFinished time.Time,
) (modelcomputation.Verdict, error) {
	parameters, err := modelcomputation.RunParameters(rscc.Parameters, rscc.Script)
	if err != nil {
		return modelcomputation.Verdict{}, fmt.Errorf("run parameters: %w", err)
	}
	return modelcomputation.WriteValues(modelcomputation.Values{
		Summary: changeSummary(claim, rscc),
		Run: revisions.ComputedRun{
			Ref:             runRef,
			Name:            models.ModelRSCCRunName,
			SoftwareName:    rscc.Software.Name,
			SoftwareVersion: rscc.Software.Version,
			Command:         rscc.Command,
			Parameters:      parameters,
			StartedAt:       runStarted,
			FinishedAt:      runFinished,
			Inputs:          []uuid.UUID{claim.ModelFile.ArtifactID, claim.DataFile.ArtifactID},
		},
		ReportFilename: reportFilename,
		Report:         rscc.Report,
		Metrics: []revisions.ComputedMetric{{
			Key:      models.MetricKeyRSCC,
			Value:    *rscc.Value,
			RunRef:   runRef,
			Replaces: claim.RSCCMetricID,
		}},
	}), nil
}

func changeSummary(claim models.ModelComputationClaim, rscc mmtbx.RSCCResult) string {
	software := strings.TrimSpace(rscc.Software.Name + " " + rscc.Software.Version)
	if claim.RSCCMetricID != nil {
		return "Recomputed " + rsccName + " with " + software
	}
	return "Added " + rsccName + " computed with " + software
}
