package mmtbx

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
)

// MolProbityScript is the MolProbity clashscore and MolProbity score script.
const MolProbityScript = "molprobity.py"

// MolProbityStatus is what a molprobity.py run says happened.
type MolProbityStatus string

const (
	// MolProbityStatusOK: the run scored the model. A value the model cannot have is nil, with its
	// reason in Unavailable.
	MolProbityStatusOK MolProbityStatus = "ok"
	// MolProbityStatusNoValue: the file cannot give any value; a rerun on it gives the same answer.
	MolProbityStatusNoValue MolProbityStatus = "no_value"
)

// MolProbityNoValueReasons are the reasons molprobity.py gives with no_value.
var MolProbityNoValueReasons = []string{
	"model_file_unreadable",
	"no_atoms",
	// One pass over a file with several MODEL records would mix the first model's clashscore with
	// figures pooled over all of them.
	"multiple_models",
}

// MolProbityUnavailableReasons are the reasons molprobity.py gives for a single missing value.
var MolProbityUnavailableReasons = []string{
	"no_probe_atoms",
	"no_rotamer_residues",
	"no_ramachandran_residues",
}

// The keys of molprobity.py's values, as its "unavailable" names them.
const (
	MolProbityValueClashscore          = "clashscore"
	MolProbityValueScore               = "molprobity_score"
	MolProbityValueRotamerOutliers     = "rotamer_outliers_percent"
	MolProbityValueRamachandranFavored = "ramachandran_favored_percent"
)

var molProbityValueKeys = []string{
	MolProbityValueClashscore,
	MolProbityValueScore,
	MolProbityValueRotamerOutliers,
	MolProbityValueRamachandranFavored,
}

// HydrogenPositions is where Reduce puts the hydrogens Probe scores.
type HydrogenPositions string

const (
	// HydrogenPositionsElectron: electron-cloud X-H distances, for X-ray and electron diffraction.
	HydrogenPositionsElectron HydrogenPositions = "electron"
	// HydrogenPositionsNuclear: nuclear X-H distances, for neutron diffraction.
	HydrogenPositionsNuclear HydrogenPositions = "nuclear"
)

func (positions HydrogenPositions) validate() error {
	switch positions {
	case HydrogenPositionsElectron, HydrogenPositionsNuclear:
		return nil
	default:
		return fmt.Errorf("unknown hydrogen positions %q", positions)
	}
}

// MolProbityValues are a run's four values; each is nil when the model cannot have it.
type MolProbityValues struct {
	Clashscore                 *float64 `json:"clashscore"`
	MolProbityScore            *float64 `json:"molprobity_score"`
	RotamerOutliersPercent     *float64 `json:"rotamer_outliers_percent"`
	RamachandranFavoredPercent *float64 `json:"ramachandran_favored_percent"`
}

func (values MolProbityValues) byKey() map[string]*float64 {
	return map[string]*float64{
		MolProbityValueClashscore:          values.Clashscore,
		MolProbityValueScore:               values.MolProbityScore,
		MolProbityValueRotamerOutliers:     values.RotamerOutliersPercent,
		MolProbityValueRamachandranFavored: values.RamachandranFavoredPercent,
	}
}

// MolProbityParameters are the settings, tools and counts molprobity.py records with its values.
// The run keeps them as its parameters.
type MolProbityParameters struct {
	HydrogenPositions HydrogenPositions `json:"hydrogen_positions"`
	ExistingHydrogens string            `json:"existing_hydrogens"`
	Altlocs           string            `json:"altlocs"`
	ProbeOccupancy    string            `json:"probe_occupancy"`
	Tools             struct {
		ReduceCommit        string `json:"reduce_commit"`
		ProbeCommit         string `json:"probe_commit"`
		ReferenceDataCommit string `json:"reference_data_commit"`
		GeostdCommit        string `json:"geostd_commit"`
		ReduceVersion       string `json:"reduce_version"`
		ProbeVersion        string `json:"probe_version"`
	} `json:"tools"`
	Counts struct {
		Atoms                int `json:"atoms"`
		HydrogenAtomsInFile  int `json:"hydrogen_atoms_in_file"`
		ProbeAtoms           int `json:"probe_atoms"`
		Clashes              int `json:"clashes"`
		RotamerResidues      int `json:"rotamer_residues"`
		RotamerOutliers      int `json:"rotamer_outliers"`
		RamachandranResidues int `json:"ramachandran_residues"`
		RamachandranFavored  int `json:"ramachandran_favored"`
	} `json:"counts"`
	// LigandsWithoutHydrogenRules are residue names Reduce adds no hydrogens to: their clashes are
	// undercounted.
	LigandsWithoutHydrogenRules []string `json:"ligands_without_hydrogen_rules"`
	ModelSHA256                 string   `json:"model_sha256"`
}

// MolProbityResult is one molprobity.py run: the decoded JSON object, the JSON itself (kept as the
// run's report file), and the command line that ran.
type MolProbityResult struct {
	Status MolProbityStatus `json:"status"`
	// Reason and Detail are set for no_value.
	Reason string `json:"reason"`
	Detail string `json:"detail"`
	// Values, Unavailable and Parameters are set for ok.
	Values      *MolProbityValues     `json:"values"`
	Unavailable map[string]string     `json:"unavailable"`
	Parameters  *MolProbityParameters `json:"parameters"`
	Software    Software              `json:"software"`
	Script      Script                `json:"script"`
	Seconds     float64               `json:"seconds"`
	PeakRSSMB   float64               `json:"peak_rss_mb"`

	// Report is the JSON object as the script printed it.
	Report []byte `json:"-"`
	// Command is the command line that ran, in the run's working directory.
	Command string `json:"-"`
}

// MolProbity scores the model file, a path relative to dir (the run's working directory), with
// hydrogens at positions. A no_value result is a result; a run that fails is an error (ErrTimeout,
// ErrMemoryLimit, ErrScript).
func (r *Runner) MolProbity(ctx context.Context, dir string, modelFile string, positions HydrogenPositions) (MolProbityResult, error) {
	if err := positions.validate(); err != nil {
		return MolProbityResult{}, fmt.Errorf("hydrogen positions: %w", err)
	}
	args := append([]string{"--model", modelFile, "--hydrogen-positions", string(positions)}, r.memoryLimitArgs()...)
	output, err := r.run(ctx, dir, MolProbityScript, args...)
	if err != nil {
		return MolProbityResult{}, fmt.Errorf("score %s: %w", modelFile, err)
	}
	result, err := decodeMolProbity(output.stdout, r.cfg.CCTBXVersion, positions)
	if err != nil {
		return MolProbityResult{}, fmt.Errorf("%s: %w: %w", output.command, ErrScript, err)
	}
	result.Command = output.command
	return result, nil
}

// decodeMolProbity decodes and checks one molprobity.py result.
func decodeMolProbity(data []byte, pinnedVersion string, positions HydrogenPositions) (MolProbityResult, error) {
	var result MolProbityResult
	if err := decodeStrict(data, &result); err != nil {
		return MolProbityResult{}, fmt.Errorf("decode the result: %w", err)
	}
	result.Report = data
	identity := Identity{Software: result.Software, Script: result.Script}
	if err := identity.checkPinned(pinnedVersion); err != nil {
		return MolProbityResult{}, fmt.Errorf("the result's identity: %w", err)
	}
	switch result.Status {
	case MolProbityStatusOK:
		if err := result.checkValues(positions); err != nil {
			return MolProbityResult{}, fmt.Errorf("the result's values: %w", err)
		}
		return result, nil
	case MolProbityStatusNoValue:
		if !slices.Contains(MolProbityNoValueReasons, result.Reason) {
			return MolProbityResult{}, fmt.Errorf("unknown no_value reason %q", result.Reason)
		}
		if result.Values != nil || result.Unavailable != nil || result.Parameters != nil {
			return MolProbityResult{}, errors.New("no_value with values, unavailable values or parameters")
		}
		return result, nil
	default:
		return MolProbityResult{}, fmt.Errorf("unknown status %q", result.Status)
	}
}

// checkValues checks an ok result: every value is in its range or says why it is missing, the
// score is MolProbity's formula of the other three, and the tools and settings are recorded.
func (result MolProbityResult) checkValues(positions HydrogenPositions) error {
	switch {
	case result.Reason != "" || result.Detail != "":
		return errors.New("ok with a no_value reason")
	case result.Values == nil || result.Unavailable == nil || result.Parameters == nil:
		return errors.New("ok without values, unavailable values or parameters")
	}
	for key := range result.Unavailable {
		if !slices.Contains(molProbityValueKeys, key) {
			return fmt.Errorf("unavailable names an unknown value %q", key)
		}
	}
	for key, value := range result.Values.byKey() {
		reason, missing := result.Unavailable[key]
		switch {
		case value == nil && !missing:
			return fmt.Errorf("%s is missing without a reason", key)
		case value == nil && !slices.Contains(MolProbityUnavailableReasons, reason):
			return fmt.Errorf("%s is missing for an unknown reason %q", key, reason)
		case value != nil && missing:
			return fmt.Errorf("%s has a value and a reason it is missing", key)
		case value != nil:
			if err := checkRange(key, *value); err != nil {
				return fmt.Errorf("the run's values: %w", err)
			}
		}
	}
	if err := result.Values.checkScore(); err != nil {
		return fmt.Errorf("the score: %w", err)
	}
	parameters := result.Parameters
	tools := parameters.Tools
	switch {
	case parameters.HydrogenPositions != positions:
		return fmt.Errorf("scored with %q hydrogen positions, asked for %q", parameters.HydrogenPositions, positions)
	case strings.TrimSpace(parameters.ExistingHydrogens) == "" || strings.TrimSpace(parameters.Altlocs) == "" ||
		strings.TrimSpace(parameters.ProbeOccupancy) == "":
		return errors.New("no hydrogen, altloc or occupancy rule")
	case tools.ReduceCommit == "" || tools.ProbeCommit == "" || tools.ReferenceDataCommit == "" ||
		tools.GeostdCommit == "" || tools.ReduceVersion == "" || tools.ProbeVersion == "":
		return errors.New("no tool commit or version")
	case parameters.Counts.Atoms <= 0:
		return errors.New("no atoms counted")
	case len(parameters.ModelSHA256) != 64:
		return errors.New("no SHA-256 of the model file")
	}
	return nil
}

// checkRange checks the value of key (one of molProbityValueKeys) against its range.
func checkRange(key string, value float64) error {
	var inRange bool
	switch key {
	case MolProbityValueClashscore:
		inRange = value >= 0
	case MolProbityValueScore:
		inRange = value > 0
	case MolProbityValueRotamerOutliers, MolProbityValueRamachandranFavored:
		inRange = value >= 0 && value <= 100
	default:
		return fmt.Errorf("unknown molprobity value %s", key)
	}
	if !inRange || math.IsNaN(value) || math.IsInf(value, 0) {
		return fmt.Errorf("%s %v is out of range", key, value)
	}
	return nil
}

// molProbityScoreTolerance is how far the script's score may be from the formula: rounding only.
const molProbityScoreTolerance = 1e-6

// checkScore checks that the score is there exactly when its three components are, and that it is
// MolProbity's formula of them (mmtbx.validation.utils.molprobity_score):
// 0.426·ln(1+clashscore) + 0.33·ln(1+max(0, rotamer outliers − 1)) +
// 0.25·ln(1+max(0, (100 − Ramachandran favoured) − 2)) + 0.5.
func (values MolProbityValues) checkScore() error {
	componentsPresent := values.Clashscore != nil && values.RotamerOutliersPercent != nil &&
		values.RamachandranFavoredPercent != nil
	switch {
	case componentsPresent != (values.MolProbityScore != nil):
		return errors.New("molprobity_score is not there exactly when its three components are")
	case !componentsPresent:
		return nil
	}
	expected := 0.426*math.Log(1+*values.Clashscore) +
		0.33*math.Log(1+math.Max(0, *values.RotamerOutliersPercent-1)) +
		0.25*math.Log(1+math.Max(0, (100-*values.RamachandranFavoredPercent)-2)) +
		0.5
	if math.Abs(expected-*values.MolProbityScore) > molProbityScoreTolerance {
		return fmt.Errorf("molprobity_score %v is not MolProbity's formula of its components (%v)",
			*values.MolProbityScore, expected)
	}
	return nil
}
