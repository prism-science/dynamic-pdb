package jobs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	revisions "dynamic-pdb/backend/internal/jobs"
	"dynamic-pdb/backend/internal/mmtbx"
	"dynamic-pdb/backend/internal/modelcomputation"
	"dynamic-pdb/backend/internal/models"
)

// The MolProbity calculator gives every model a MolProbity score, and a clashscore where the model
// has none, computed with the pinned cctbx by backend/mmtbx/scripts/molprobity.py (Reduce and
// Probe). An Ensemble's values are the means over its members, each scored alone, with equal
// weights (the researchers' rule). A value from elsewhere (an archive, a depositor, an upload) is
// never replaced; one the calculator computed from another coordinate file or cctbx version is. A
// value the calculator computed from another coordinate file is removed when the revision's file
// gives none for its key, so it never shows next to a file it was not computed from. An archive
// model's clashscore is the archive sync's to write, so it gets only the score.

const (
	// molProbityRunRef names the MolProbity run in the change, which makes its metrics.
	molProbityRunRef = "molprobity"
	// molProbityReportFilename is the name of the run's output file: the script's JSON report.
	molProbityReportFilename = "molprobity.json"
)

// The reasons a model gets no MolProbity value before the script runs. The common ones
// (modelcomputation.Reason…), the script's (mmtbx.MolProbityNoValueReasons and
// mmtbx.MolProbityUnavailableReasons) and these complete the list the job's summary counts by.
const (
	reasonUnknownModelType  = "unknown_model_type"
	reasonUnsupportedMethod = "unsupported_method"
)

// The structure methods the archive import stores under RCSB's names; the API's vocabulary
// (models.StructureMethods) names only X-ray crystallography and CryoEM.
const (
	methodElectronCrystallography = "ELECTRON CRYSTALLOGRAPHY"
	methodNeutronDiffraction      = "NEUTRON DIFFRACTION"
)

// MolProbityScorer runs molprobity.py (mmtbx.Runner).
type MolProbityScorer interface {
	MolProbity(
		ctx context.Context,
		dir string,
		modelFile string,
		positions mmtbx.HydrogenPositions,
		mode mmtbx.MolProbityMode,
	) (mmtbx.MolProbityResult, error)
}

// MolProbityTargets reads what a model revision holds of the calculator's values, current for
// software (db.ModelComputationsRepository).
type MolProbityTargets interface {
	MolProbityTarget(ctx context.Context, software models.ComputationSoftware, revisionID uuid.UUID) (models.MolProbityTarget, error)
}

// MolProbity is the molprobity kind's computation.
type MolProbity struct {
	scorer   MolProbityScorer
	targets  MolProbityTargets
	software models.ComputationSoftware
}

// NewMolProbity is the MolProbity calculator's computation; software is the job's pinned cctbx.
func NewMolProbity(scorer MolProbityScorer, targets MolProbityTargets, software models.ComputationSoftware) (*MolProbity, error) {
	if scorer == nil || targets == nil {
		return nil, errors.New("molprobity: scorer and targets are required")
	}
	if err := software.Validate(); err != nil {
		return nil, fmt.Errorf("molprobity: %w", err)
	}
	return &MolProbity{scorer: scorer, targets: targets, software: software}, nil
}

func (m *MolProbity) Name() string {
	return "molprobity"
}

func (m *MolProbity) Script() string {
	return mmtbx.MolProbityScript
}

// dueValue is a value the model needs: it holds none for the key, or only the calculator's own
// (held, which the new value replaces).
type dueValue struct {
	key  models.MetricKey
	held *models.HeldMetric
}

// Score computes the claimed model's due values and returns them to write, or says why there are
// none. Either way, it removes the calculator's own values from another coordinate file that the
// revision's file gives no value for (staleValues).
func (m *MolProbity) Score(
	ctx context.Context,
	claim models.ModelComputationClaim,
	workspace *modelcomputation.Workspace,
) (modelcomputation.Verdict, error) {
	if reason, detail := modelcomputation.Eligible(claim); reason != "" {
		return modelcomputation.NoValue(reason, detail), nil
	}
	target, err := m.targets.MolProbityTarget(ctx, m.software, *claim.RevisionID)
	if err != nil {
		return modelcomputation.Verdict{}, fmt.Errorf("read the model's molprobity values: %w", err)
	}
	verdict, err := m.score(ctx, claim, workspace, target)
	if err != nil {
		return modelcomputation.Verdict{}, err
	}
	stale, err := staleValues(target)
	if err != nil {
		return modelcomputation.Verdict{}, fmt.Errorf("the model's stale molprobity values: %w", err)
	}
	return verdict.RemoveStale(stale), nil
}

// score is Score for an eligible model, without the stale values.
func (m *MolProbity) score(
	ctx context.Context,
	claim models.ModelComputationClaim,
	workspace *modelcomputation.Workspace,
	target models.MolProbityTarget,
) (modelcomputation.Verdict, error) {
	positions, reason, detail := hydrogenPositions(claim.Method)
	if reason != "" {
		return modelcomputation.NoValue(reason, detail), nil
	}
	mode, reason, detail := molProbityMode(target.ModelType)
	if reason != "" {
		return modelcomputation.NoValue(reason, detail), nil
	}
	due := dueValues(target, claim.Rescore)
	if len(due) == 0 {
		return modelcomputation.Current(*claim.RevisionID,
			"the active revision already has the molprobity values the calculator keeps"), nil
	}

	modelFile, stop := workspace.FetchModel(ctx, *claim.ModelFile)
	if stop != nil {
		return *stop, nil
	}
	runStarted := workspace.Now()
	result, err := m.scorer.MolProbity(ctx, workspace.Dir, modelFile, positions, mode)
	runFinished := workspace.Now()
	if stop, err := modelcomputation.ScriptFailure(ctx, err); stop != nil || err != nil {
		if err != nil {
			return modelcomputation.Verdict{}, fmt.Errorf("%s: %w", mmtbx.MolProbityScript, err)
		}
		return *stop, nil
	}
	switch result.Status {
	case mmtbx.MolProbityStatusNoValue:
		return modelcomputation.NoValue(result.Reason, result.Detail), nil
	case mmtbx.MolProbityStatusOK:
		return molProbityValues(claim, result, due, runStarted, runFinished)
	default:
		return modelcomputation.Verdict{}, fmt.Errorf("unknown molprobity status %q", result.Status)
	}
}

// hydrogenPositions is where Reduce puts the hydrogens for the entry's structure method:
// electron-cloud positions for X-ray, electron and cryo-EM data, nuclear ones for neutron data.
// An entry that states no method gets electron-cloud positions, MolProbity's default; the run
// records the positions it used.
func hydrogenPositions(method *string) (mmtbx.HydrogenPositions, string, string) {
	if method == nil {
		return mmtbx.HydrogenPositionsElectron, "", ""
	}
	switch *method {
	case string(models.StructureMethodXRayCrystallography), string(models.StructureMethodCryoEM),
		methodElectronCrystallography:
		return mmtbx.HydrogenPositionsElectron, "", ""
	case methodNeutronDiffraction:
		return mmtbx.HydrogenPositionsNuclear, "", ""
	default:
		return "", reasonUnsupportedMethod, fmt.Sprintf("no hydrogen positions are set for structure method %q", *method)
	}
}

// molProbityMode is how a model of this type is scored: an Ensemble per member, every other type
// in one pass. A revision that states no type is scored like a single model. An unknown type gets
// no value, with the reason and detail.
func molProbityMode(modelType *string) (mmtbx.MolProbityMode, string, string) {
	if modelType == nil {
		return mmtbx.MolProbityModeWholeModel, "", ""
	}
	switch models.StructureModelType(*modelType) {
	case models.StructureModelTypeDeposited, models.StructureModelTypeMulticonformer,
		models.StructureModelTypeSingleConformer:
		return mmtbx.MolProbityModeWholeModel, "", ""
	case models.StructureModelTypeEnsemble:
		return mmtbx.MolProbityModePerMember, "", ""
	default:
		return "", reasonUnknownModelType, fmt.Sprintf("unknown model type %q", *modelType)
	}
}

// dueValues are the values the model needs, the MolProbity score first: a key it holds no value
// for, or only one the calculator does not keep (its own, from another coordinate file or cctbx
// version). A row set to rescore replaces the calculator's own values even when they are current.
// An archive model's clashscore is never due: the archive sync writes it (WritesClashscore).
func dueValues(target models.MolProbityTarget, rescore bool) []dueValue {
	candidates := []dueValue{{key: models.MetricKeyMolProbityScore, held: target.MolProbityScore}}
	if target.WritesClashscore() {
		candidates = append(candidates, dueValue{key: models.MetricKeyClashscore, held: target.Clashscore})
	}
	var due []dueValue
	for _, value := range candidates {
		if value.held == nil || !value.held.Kept || (rescore && value.held.Ours) {
			due = append(due, value)
		}
	}
	return due
}

// staleValues are the values the model holds that the calculator computed from another coordinate
// file than the revision's, among those it writes: an archive model's clashscore stays the archive
// sync's.
func staleValues(target models.MolProbityTarget) ([]modelcomputation.Stale, error) {
	candidates := []dueValue{{key: models.MetricKeyMolProbityScore, held: target.MolProbityScore}}
	if target.WritesClashscore() {
		candidates = append(candidates, dueValue{key: models.MetricKeyClashscore, held: target.Clashscore})
	}
	var stale []modelcomputation.Stale
	for _, value := range candidates {
		if value.held == nil || !value.held.Stale {
			continue
		}
		name, err := metricName(value.key)
		if err != nil {
			return nil, fmt.Errorf("name of %s: %w", value.key, err)
		}
		stale = append(stale, modelcomputation.Stale{Key: value.key, MetricID: value.held.ID, Name: name})
	}
	return stale, nil
}

// molProbityValues are the due values the run gave, with the run and its report, to write. A due
// value the model cannot have (a model without side chains has no MolProbity score) is left out,
// and the row says why (Score removes it when the model held the calculator's value from another
// coordinate file); when the run gave none of the due values, there is nothing to write.
func molProbityValues(
	claim models.ModelComputationClaim,
	result mmtbx.MolProbityResult,
	due []dueValue,
	runStarted time.Time,
	runFinished time.Time,
) (modelcomputation.Verdict, error) {
	var metrics []revisions.ComputedMetric
	var missing []string
	firstMissingReason := ""
	for _, value := range due {
		computed, scriptKey, err := scriptValue(result.Values, value.key)
		if err != nil {
			return modelcomputation.Verdict{}, fmt.Errorf("the run's %s: %w", value.key, err)
		}
		if computed == nil {
			reason := result.Unavailable[scriptKey]
			missing = append(missing, string(value.key)+": "+reason)
			if firstMissingReason == "" {
				firstMissingReason = reason
			}
			continue
		}
		metric := revisions.ComputedMetric{Key: value.key, Value: *computed, RunRef: molProbityRunRef}
		if value.held != nil {
			metric.Replaces = &value.held.ID
		}
		metrics = append(metrics, metric)
	}
	missingDetail := strings.Join(missing, "; ")
	if len(metrics) == 0 {
		return modelcomputation.NoValue(firstMissingReason, missingDetail), nil
	}
	parameters, err := modelcomputation.RunParameters(result.Parameters, result.Script)
	if err != nil {
		return modelcomputation.Verdict{}, fmt.Errorf("run parameters: %w", err)
	}
	summary, err := molProbitySummary(metrics, result)
	if err != nil {
		return modelcomputation.Verdict{}, fmt.Errorf("summary: %w", err)
	}
	return modelcomputation.WriteValues(modelcomputation.Values{
		Summary: summary,
		Run: revisions.ComputedRun{
			Ref:             molProbityRunRef,
			Name:            models.MolProbityRunName,
			SoftwareName:    result.Software.Name,
			SoftwareVersion: result.Software.Version,
			Command:         result.Command,
			Parameters:      parameters,
			StartedAt:       runStarted,
			FinishedAt:      runFinished,
			Inputs:          []uuid.UUID{claim.ModelFile.ArtifactID},
		},
		ReportFilename: molProbityReportFilename,
		Report:         result.Report,
		Metrics:        metrics,
		Detail:         missingDetail,
	}), nil
}

// scriptValue is the run's value for the metric key, and the key molprobity.py names it by.
func scriptValue(values *mmtbx.MolProbityValues, key models.MetricKey) (*float64, string, error) {
	switch key {
	case models.MetricKeyMolProbityScore:
		return values.MolProbityScore, mmtbx.MolProbityValueScore, nil
	case models.MetricKeyClashscore:
		return values.Clashscore, mmtbx.MolProbityValueClashscore, nil
	default:
		return nil, "", fmt.Errorf("molprobity.py computes no metric %q", key)
	}
}

func molProbitySummary(metrics []revisions.ComputedMetric, result mmtbx.MolProbityResult) (string, error) {
	names := make([]string, 0, len(metrics))
	replaces := false
	for _, metric := range metrics {
		name, err := metricName(metric.Key)
		if err != nil {
			return "", fmt.Errorf("name of %s: %w", metric.Key, err)
		}
		names = append(names, name)
		replaces = replaces || metric.Replaces != nil
	}
	software := strings.TrimSpace(result.Software.Name + " " + result.Software.Version)
	what := "Added " + strings.Join(names, " and ")
	if replaces {
		what = "Recomputed " + strings.Join(names, " and ")
	}
	how := fmt.Sprintf("Reduce and Probe, %s hydrogen positions", result.Parameters.HydrogenPositions)
	if ensemble := result.Parameters.Ensemble; ensemble != nil {
		how += "; " + ensemble.Aggregation
	}
	return fmt.Sprintf("%s with %s (%s)", what, software, how), nil
}

func metricName(key models.MetricKey) (string, error) {
	switch key {
	case models.MetricKeyMolProbityScore:
		return "MolProbity score", nil
	case models.MetricKeyClashscore:
		return "clashscore", nil
	default:
		return "", fmt.Errorf("no name for metric %q", key)
	}
}
