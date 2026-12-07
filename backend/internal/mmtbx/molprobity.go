package mmtbx

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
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
	// figures pooled over all of them (MolProbityModePerMember scores an Ensemble's).
	"multiple_models",
	// MolProbityModePerMember: the file has one MODEL record, so the Ensemble's members are not
	// MODEL records (an Ensemble stored as altloc letters).
	"ensemble_without_model_records",
	// MolProbityModePerMember: a member's atoms have different occupancies, so no one occupancy is
	// the member's Ensemble weight.
	"member_occupancy_mixed",
}

// MolProbityUnavailableReasons are the reasons molprobity.py gives for a single missing value.
var MolProbityUnavailableReasons = []string{
	"no_probe_atoms",
	"no_rotamer_residues",
	"no_ramachandran_residues",
	MolProbityUnavailableMemberValuesMissing,
}

// MolProbityUnavailableMemberValuesMissing (MolProbityModePerMember only): some members have the
// value and some do not, so there is no mean over all of them.
const MolProbityUnavailableMemberValuesMissing = "member_values_missing"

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

// molProbitySpreadKeys are the values whose spread over an Ensemble's members a per-member result
// reports.
var molProbitySpreadKeys = []string{MolProbityValueClashscore, MolProbityValueScore}

// MolProbityMode is how molprobity.py scores the model file.
type MolProbityMode string

const (
	// MolProbityModeWholeModel: one pass over a file of one MODEL record.
	MolProbityModeWholeModel MolProbityMode = "whole_model"
	// MolProbityModePerMember: an Ensemble. Each MODEL record is scored alone, and the model's values
	// are the means over the members with equal weights (EnsembleAggregation).
	MolProbityModePerMember MolProbityMode = "per_member"
)

// args are the script's arguments for the mode.
func (mode MolProbityMode) args() ([]string, error) {
	switch mode {
	case MolProbityModeWholeModel:
		return nil, nil
	case MolProbityModePerMember:
		return []string{"--per-member"}, nil
	default:
		return nil, fmt.Errorf("unknown molprobity mode %q", mode)
	}
}

// EnsembleAggregation is how a per-member result says its values were combined, in the run's
// parameters (MolProbityEnsemble.Aggregation).
func EnsembleAggregation(members int) string {
	return fmt.Sprintf("mean over %d members, equal weights", members)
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
	// Counts are the model's; an Ensemble's are its members' summed, with the file's atoms.
	Counts MolProbityCounts `json:"counts"`
	// LigandsWithoutHydrogenRules are residue names Reduce adds no hydrogens to: their clashes are
	// undercounted.
	LigandsWithoutHydrogenRules []string `json:"ligands_without_hydrogen_rules"`
	ModelSHA256                 string   `json:"model_sha256"`
	// Ensemble is set for MolProbityModePerMember only: how the members' values were combined.
	Ensemble *MolProbityEnsemble `json:"ensemble,omitempty"`
}

// MolProbityCounts are what a run counted in a model or member.
type MolProbityCounts struct {
	Atoms int `json:"atoms"`
	// HydrogenAtomsInFile is counted for the whole file only: a member's is 0.
	HydrogenAtomsInFile  int `json:"hydrogen_atoms_in_file"`
	ProbeAtoms           int `json:"probe_atoms"`
	Clashes              int `json:"clashes"`
	RotamerResidues      int `json:"rotamer_residues"`
	RotamerOutliers      int `json:"rotamer_outliers"`
	RamachandranResidues int `json:"ramachandran_residues"`
	RamachandranFavored  int `json:"ramachandran_favored"`
}

// MolProbityEnsemble says how a per-member run combined its members' values.
type MolProbityEnsemble struct {
	Members int `json:"members"`
	// Aggregation is EnsembleAggregation(Members).
	Aggregation string `json:"aggregation"`
	// MemberOccupancy is the rule that scores a member at occupancy 1.
	MemberOccupancy string `json:"member_occupancy"`
	// Spread names the standard deviation in the result's Spread.
	Spread string `json:"spread"`
}

// MolProbityMember is one Ensemble member's run, as scored alone.
type MolProbityMember struct {
	Values      MolProbityValues  `json:"values"`
	Unavailable map[string]string `json:"unavailable"`
	Counts      MolProbityCounts  `json:"counts"`
	// OccupancyInFile is the occupancy the member's atoms had in the file, 0 where a PDB file rounds
	// 1/N below 0.005; it was scored at 1.
	OccupancyInFile float64 `json:"occupancy_in_file"`
	Seconds         float64 `json:"seconds"`
}

// MolProbitySpread is a value's spread over an Ensemble's members.
type MolProbitySpread struct {
	N    int     `json:"n"`
	Mean float64 `json:"mean"`
	// SD is the population standard deviation (MolProbityEnsemble.Spread).
	SD  float64 `json:"sd"`
	Min float64 `json:"min"`
	Max float64 `json:"max"`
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
	// Members (keyed by PDB model number) and Spread are set for an ok MolProbityModePerMember
	// result only.
	Members   map[string]MolProbityMember `json:"members"`
	Spread    map[string]MolProbitySpread `json:"spread"`
	Software  Software                    `json:"software"`
	Script    Script                      `json:"script"`
	Seconds   float64                     `json:"seconds"`
	PeakRSSMB float64                     `json:"peak_rss_mb"`

	// Report is the JSON object as the script printed it.
	Report []byte `json:"-"`
	// Command is the command line that ran, in the run's working directory.
	Command string `json:"-"`
}

// MolProbity scores the model file, a path relative to dir (the run's working directory), with
// hydrogens at positions, in mode. A no_value result is a result; a run that fails is an error
// (ErrTimeout, ErrMemoryLimit, ErrScript).
func (r *Runner) MolProbity(
	ctx context.Context,
	dir string,
	modelFile string,
	positions HydrogenPositions,
	mode MolProbityMode,
) (MolProbityResult, error) {
	if err := positions.validate(); err != nil {
		return MolProbityResult{}, fmt.Errorf("hydrogen positions: %w", err)
	}
	modeArgs, err := mode.args()
	if err != nil {
		return MolProbityResult{}, fmt.Errorf("mode: %w", err)
	}
	args := append([]string{"--model", modelFile, "--hydrogen-positions", string(positions)}, modeArgs...)
	args = append(args, r.memoryLimitArgs()...)
	output, err := r.run(ctx, dir, MolProbityScript, args...)
	if err != nil {
		return MolProbityResult{}, fmt.Errorf("score %s: %w", modelFile, err)
	}
	result, err := decodeMolProbity(output.stdout, r.cfg.CCTBXVersion, positions, mode)
	if err != nil {
		return MolProbityResult{}, fmt.Errorf("%s: %w: %w", output.command, ErrScript, err)
	}
	result.Command = output.command
	return result, nil
}

// decodeMolProbity decodes and checks one molprobity.py result.
func decodeMolProbity(data []byte, pinnedVersion string, positions HydrogenPositions, mode MolProbityMode) (MolProbityResult, error) {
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
		if err := result.checkValues(positions, mode); err != nil {
			return MolProbityResult{}, fmt.Errorf("the result's values: %w", err)
		}
		return result, nil
	case MolProbityStatusNoValue:
		if !slices.Contains(MolProbityNoValueReasons, result.Reason) {
			return MolProbityResult{}, fmt.Errorf("unknown no_value reason %q", result.Reason)
		}
		if result.Values != nil || result.Unavailable != nil || result.Parameters != nil ||
			result.Members != nil || result.Spread != nil {
			return MolProbityResult{}, errors.New("no_value with values, unavailable values, parameters or members")
		}
		return result, nil
	default:
		return MolProbityResult{}, fmt.Errorf("unknown status %q", result.Status)
	}
}

// checkValues checks an ok result: every value is in its range or says why it is missing, the
// tools and settings are recorded, and the values are the mode's. A whole-model score is
// MolProbity's formula of the other three values; an Ensemble's values are its members' means
// (checkMembers).
func (result MolProbityResult) checkValues(positions HydrogenPositions, mode MolProbityMode) error {
	switch {
	case result.Reason != "" || result.Detail != "":
		return errors.New("ok with a no_value reason")
	case result.Values == nil || result.Unavailable == nil || result.Parameters == nil:
		return errors.New("ok without values, unavailable values or parameters")
	}
	if err := checkValueSet(*result.Values, result.Unavailable); err != nil {
		return fmt.Errorf("the run's values: %w", err)
	}
	switch mode {
	case MolProbityModeWholeModel:
		switch {
		case result.Parameters.Ensemble != nil || result.Members != nil || result.Spread != nil:
			return errors.New("a whole-model result with an ensemble, members or spread")
		case slices.Contains(slices.Collect(maps.Values(result.Unavailable)), MolProbityUnavailableMemberValuesMissing):
			return errors.New("a whole-model result says a member's value is missing")
		}
		if err := result.Values.checkScore(); err != nil {
			return fmt.Errorf("the score: %w", err)
		}
	case MolProbityModePerMember:
		if err := result.checkMembers(); err != nil {
			return fmt.Errorf("the members: %w", err)
		}
	default:
		return fmt.Errorf("unknown molprobity mode %q", mode)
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

// checkValueSet checks one set of values (a model's or a member's): each value is in its range, or
// is missing for a known reason, and the score is there exactly when its three components are.
func checkValueSet(values MolProbityValues, unavailable map[string]string) error {
	for key := range unavailable {
		if !slices.Contains(molProbityValueKeys, key) {
			return fmt.Errorf("unavailable names an unknown value %q", key)
		}
	}
	for key, value := range values.byKey() {
		reason, missing := unavailable[key]
		switch {
		case value == nil && !missing:
			return fmt.Errorf("%s is missing without a reason", key)
		case value == nil && !slices.Contains(MolProbityUnavailableReasons, reason):
			return fmt.Errorf("%s is missing for an unknown reason %q", key, reason)
		case value != nil && missing:
			return fmt.Errorf("%s has a value and a reason it is missing", key)
		case value != nil:
			if err := checkRange(key, *value); err != nil {
				return err
			}
		}
	}
	return nil
}

// molProbityAggregateTolerance is how far a model's value, or its spread's mean or SD, may be from
// what its members give: summation order and rounding only.
const molProbityAggregateTolerance = 1e-9

// checkMembers checks a per-member result: the ensemble's settings, each member's number and values
// (in range, the score MolProbity's formula of the other three), and each model value against the
// members: their mean with equal weights when every member has the value, with its spread for
// molProbitySpreadKeys; missing otherwise, for the reason missingReason gives.
func (result MolProbityResult) checkMembers() error {
	ensemble := result.Parameters.Ensemble
	switch {
	case ensemble == nil || result.Members == nil || result.Spread == nil:
		return errors.New("a per-member result without its ensemble, members or spread")
	case len(result.Members) < 2 || ensemble.Members != len(result.Members):
		return fmt.Errorf("%d members stated, %d scored", ensemble.Members, len(result.Members))
	case ensemble.Aggregation != EnsembleAggregation(ensemble.Members):
		return fmt.Errorf("aggregation %q, want %q", ensemble.Aggregation, EnsembleAggregation(ensemble.Members))
	case strings.TrimSpace(ensemble.MemberOccupancy) == "" || strings.TrimSpace(ensemble.Spread) == "":
		return errors.New("no member occupancy or spread rule")
	}
	for number, member := range result.Members {
		if !isModelNumber(number) {
			return fmt.Errorf("member %q is not a PDB model number", number)
		}
		if err := member.check(); err != nil {
			return fmt.Errorf("member %q: %w", number, err)
		}
	}
	for key := range result.Spread {
		if !slices.Contains(molProbitySpreadKeys, key) {
			return fmt.Errorf("spread of an unknown value %q", key)
		}
	}
	for key, value := range result.Values.byKey() {
		values := result.memberValues(key)
		every := len(values) == len(result.Members)
		mean := mean(values)
		switch {
		case every && value == nil:
			return fmt.Errorf("%s is missing though every member has it", key)
		case !every && value != nil:
			return fmt.Errorf("%s has a value though %d of %d members have it", key, len(values), len(result.Members))
		case !every && result.Unavailable[key] != result.missingReason(key, len(values)):
			return fmt.Errorf("%s is missing for %q, want %q", key, result.Unavailable[key],
				result.missingReason(key, len(values)))
		case every && math.Abs(*value-mean) > molProbityAggregateTolerance:
			return fmt.Errorf("%s %v is not the members' mean %v", key, *value, mean)
		}
		spread, hasSpread := result.Spread[key]
		wantsSpread := every && slices.Contains(molProbitySpreadKeys, key)
		switch {
		case hasSpread != wantsSpread:
			return fmt.Errorf("%s has a spread: %t, want %t", key, hasSpread, wantsSpread)
		case !hasSpread:
			continue
		case spread.N != len(values) || math.Abs(spread.Mean-mean) > molProbityAggregateTolerance ||
			math.Abs(spread.SD-populationSD(values, mean)) > molProbityAggregateTolerance ||
			spread.Min != slices.Min(values) || spread.Max != slices.Max(values):
			return fmt.Errorf("%s's spread %+v is not the members'", key, spread)
		}
	}
	return nil
}

// isModelNumber says whether number is a PDB model number as the script keys members: a positive
// integer, without a sign or leading zeros.
func isModelNumber(number string) bool {
	value, err := strconv.Atoi(number)
	return err == nil && value > 0 && strconv.Itoa(value) == number
}

// missingReason is why the model lacks key when present of its members have it, as the script
// decides: the members' one shared reason when none has it, otherwise
// MolProbityUnavailableMemberValuesMissing.
func (result MolProbityResult) missingReason(key string, present int) string {
	reasons := map[string]bool{}
	for _, member := range result.Members {
		if reason, missing := member.Unavailable[key]; missing {
			reasons[reason] = true
		}
	}
	if present == 0 && len(reasons) == 1 {
		return slices.Collect(maps.Keys(reasons))[0]
	}
	return MolProbityUnavailableMemberValuesMissing
}

// memberValues are the members' values for key, of the members that have it.
func (result MolProbityResult) memberValues(key string) []float64 {
	var values []float64
	for _, member := range result.Members {
		if value := member.Values.byKey()[key]; value != nil {
			values = append(values, *value)
		}
	}
	return values
}

// populationSD is the standard deviation of values about their mean, dividing by their count
// (the script's spread rule).
func populationSD(values []float64, mean float64) float64 {
	sum := 0.0
	for _, value := range values {
		sum += (value - mean) * (value - mean)
	}
	return math.Sqrt(sum / float64(len(values)))
}

func mean(values []float64) float64 {
	if len(values) == 0 {
		return math.NaN()
	}
	sum := 0.0
	for _, value := range values {
		sum += value
	}
	return sum / float64(len(values))
}

// check checks one member's values, as checkValues checks a whole model's.
func (member MolProbityMember) check() error {
	switch {
	case member.Unavailable == nil:
		return errors.New("no unavailable values")
	case member.Counts.Atoms <= 0:
		return errors.New("no atoms counted")
	case !(member.OccupancyInFile >= 0 && member.OccupancyInFile <= 1):
		return fmt.Errorf("occupancy in the file %v is out of range", member.OccupancyInFile)
	case slices.Contains(slices.Collect(maps.Values(member.Unavailable)), MolProbityUnavailableMemberValuesMissing):
		return errors.New("a member says a member's value is missing")
	}
	if err := checkValueSet(member.Values, member.Unavailable); err != nil {
		return err
	}
	if err := member.Values.checkScore(); err != nil {
		return fmt.Errorf("the score: %w", err)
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
