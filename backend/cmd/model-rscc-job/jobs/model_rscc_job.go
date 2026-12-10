// Package jobs is the model-rscc job: it gives every X-ray model with its entry's deposited
// structure factors a whole-model RSCC (CC_mask), computed with the pinned cctbx by
// backend/mmtbx/scripts/model_rscc.py, and stores each value in a new revision of the model with
// the run that computed it. The same run's per-residue RSCC is stored on the whole-residue rows of
// the model file (residue_rscc.go). When MolProbity is switched on, its calculator (molprobity.go)
// scores the same models after the RSCC, and the job writes both kinds' values in one revision.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/db"
	revisions "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/mmtbx"
	"dynamic-pdb/backend/internal/modelcomputation"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
)

const (
	// runRef names the change's one run, which makes its one metric.
	runRef = "rscc"
	// rsccName names the value in change summaries.
	rsccName = "whole-model RSCC (CC_mask)"
	// residueRSCCName names the per-residue values in change summaries.
	residueRSCCName = "per-residue RSCC"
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
// residues reads the model files' residue rows, which the per-residue values are stored on.
func NewModelRSCCJob(
	queue modelcomputation.Queue,
	files modelcomputation.Files,
	scorer Scorer,
	residues ResidueRows,
	writer modelcomputation.Writer,
	cfg Config,
	logger *slog.Logger,
	later ...modelcomputation.Calculator,
) (*modelcomputation.Job, error) {
	if scorer == nil {
		return nil, errors.New("model rscc job: scorer is required")
	}
	if residues == nil {
		return nil, errors.New("model rscc job: residue rows are required")
	}
	calculators := append([]modelcomputation.Calculator{{Computation: &RSCC{scorer: scorer, residues: residues}, Queue: queue}}, later...)
	return modelcomputation.NewJob(calculators, scorer, files, writer, cfg, logger)
}

// RSCC is the model_rscc kind's computation: a whole-model RSCC from the model's coordinate file
// and its entry's deposited structure factors, and the per-residue RSCC of the same run.
type RSCC struct {
	scorer   Scorer
	residues ResidueRows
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

// score is Score without the stale value. A model with a current value is scored only when its
// file needs per-residue values (claim.ResidueRSCCDue) and has the coordinate read's rows for them.
// The file's rows are read before the script runs, so a failed read wastes no run.
func (c *RSCC) score(
	ctx context.Context,
	claim models.ModelComputationClaim,
	workspace *modelcomputation.Workspace,
) (modelcomputation.Verdict, error) {
	if stop := ineligible(claim); stop != nil {
		return *stop, nil
	}
	current := claim.CurrentRSCCMetricID != nil && !claim.Rescore
	if current && !claim.ResidueRSCCDue {
		return modelcomputation.Current(*claim.RevisionID, currentDetail(claim)), nil
	}
	read, err := readCoordinateRows(ctx, c.residues, claim.ModelFile.ArtifactID)
	if err != nil {
		if ctx.Err() != nil {
			return modelcomputation.Stopped(), nil
		}
		return modelcomputation.Retry(reasonResidueRowsUnreadable, err), nil
	}
	if current && read == nil {
		return modelcomputation.Current(*claim.RevisionID,
			currentDetail(claim)+"; the file has no residue rows to store per-residue values on"), nil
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
		return values(claim, rscc, read, runStarted, runFinished)
	default:
		return modelcomputation.Verdict{}, fmt.Errorf("unknown rscc status %q", rscc.Status)
	}
}

// currentDetail says why a model with a current value needs no new one.
func currentDetail(claim models.ModelComputationClaim) string {
	return "the active revision already has a current rscc: metric " + claim.CurrentRSCCMetricID.String()
}

// values is the run and the values the job writes: the whole-model metric in the model's new
// revision, and the per-residue values on the file's residue rows (read; nil when the file has
// none yet, which leaves the model due for them). A model whose current value the run gives again
// gets only its per-residue values, without a new revision.
func values(
	claim models.ModelComputationClaim,
	rscc mmtbx.RSCCResult,
	read *coordinateRead,
	runStarted time.Time,
	runFinished time.Time,
) (modelcomputation.Verdict, error) {
	if rscc.Value == nil || rscc.PerResidue == nil {
		return modelcomputation.Failed(modelcomputation.ReasonScriptError,
			errors.New("the script's ok result has no value or no per-residue values")), nil
	}
	parameters, err := modelcomputation.RunParameters(rscc.Parameters, rscc.Script)
	if err != nil {
		return modelcomputation.Verdict{}, fmt.Errorf("run parameters: %w", err)
	}
	residues, err := residueValues(claim, rscc, read)
	if err != nil {
		return modelcomputation.Verdict{}, err
	}
	if perResidue, ok := parameters["per_residue"].(map[string]any); ok {
		perResidue["matched_to"] = residueMatchRule
	}
	written := modelcomputation.Values{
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
		Report:         residues.report,
		OtherFiles:     residues.files,
		ResidueSets:    residues.sets,
		Detail:         residues.detail,
	}
	unchanged := claim.CurrentRSCCMetricID != nil && !claim.Rescore && claim.CurrentRSCCValue != nil &&
		*claim.CurrentRSCCValue == *rscc.Value
	if unchanged && len(residues.sets) > 0 {
		written.Summary = "Added " + residueRSCCName + " computed with " + softwareOf(rscc)
		return modelcomputation.WriteValues(written), nil
	}
	written.Metrics = []revisions.ComputedMetric{{
		Key:      models.MetricKeyRSCC,
		Value:    *rscc.Value,
		RunRef:   runRef,
		Replaces: claim.RSCCMetricID,
	}}
	return modelcomputation.WriteValues(written), nil
}

// residueOutputs are what the run stores for its per-residue values: the file's set, an
// Ensemble's member report, the JSON report without the members' rows, and why values are missing.
type residueOutputs struct {
	sets   []modelcomputation.ResidueSet
	files  []modelcomputation.File
	report []byte
	detail string
}

// residueValues matches the run's per-residue values to the file's rows (matchResidues,
// memberReport); without a coordinate read (nil) it stores none and says so.
func residueValues(claim models.ModelComputationClaim, rscc mmtbx.RSCCResult, read *coordinateRead) (residueOutputs, error) {
	var outputs residueOutputs
	var memberReportName *string
	if read == nil {
		outputs.detail = "per-residue rscc not stored: the file has no residue rows yet"
	} else {
		matched, unmatched := matchResidues(read.rows, rscc.PerResidue.Residues)
		outputs.sets = []modelcomputation.ResidueSet{{
			ArtifactID: claim.ModelFile.ArtifactID,
			Set: db.RunResidueValueSet{
				Producer:          residuevalues.ProducerRSCC,
				RulesVersion:      rscc.Script.Version,
				Rows:              matched,
				UnmatchedResidues: unmatched,
				MatchedReadAt:     read.readAt,
			},
		}}
		if unmatched > 0 {
			outputs.detail = fmt.Sprintf("per-residue rscc: %d of %d residues matched no residue row of the file",
				unmatched, len(rscc.PerResidue.Residues))
		}
		content, err := memberReport(read.rows, rscc.PerResidue.PerMember)
		if err != nil {
			return residueOutputs{}, fmt.Errorf("member report: %w", err)
		}
		if content != nil {
			outputs.files = []modelcomputation.File{{Filename: memberReportFilename, Format: memberReportFormat, Content: content}}
			memberReportName = new(memberReportFilename)
		}
	}
	report, err := storedReport(rscc.Report, memberReportName)
	if err != nil {
		return residueOutputs{}, fmt.Errorf("stored report: %w", err)
	}
	outputs.report = report
	return outputs, nil
}

func softwareOf(rscc mmtbx.RSCCResult) string {
	return strings.TrimSpace(rscc.Software.Name + " " + rscc.Software.Version)
}

func changeSummary(claim models.ModelComputationClaim, rscc mmtbx.RSCCResult) string {
	software := softwareOf(rscc)
	if claim.RSCCMetricID != nil {
		return "Recomputed " + rsccName + " with " + software
	}
	return "Added " + rsccName + " computed with " + software
}
