package mmtbx

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
)

// RSCCScript is the whole-model RSCC (CC_mask) script.
const RSCCScript = "model_rscc.py"

// RSCCStatus is what a model_rscc.py run says happened.
type RSCCStatus string

const (
	// RSCCStatusOK: the run gave a value.
	RSCCStatusOK RSCCStatus = "ok"
	// RSCCStatusNoValue: the files cannot give a value; a rerun on them gives the same answer.
	RSCCStatusNoValue RSCCStatus = "no_value"
)

// RSCCNoValueReasons are the reasons model_rscc.py gives with no_value.
var RSCCNoValueReasons = []string{
	"no_atoms",
	"no_crystal_symmetry",
	"symmetry_mismatch",
	"no_data_block",
	"no_usable_data",
	"unknown_scattering_type",
	"model_file_unreadable",
	"data_file_unreadable",
}

// RSCCResult is one model_rscc.py run: the decoded JSON object, the JSON itself (kept as the run's
// report file), and the command line that ran.
type RSCCResult struct {
	Status RSCCStatus `json:"status"`
	// Value is set for ok.
	Value *float64 `json:"value"`
	// Reason and Detail are set for no_value.
	Reason     string          `json:"reason"`
	Detail     string          `json:"detail"`
	Software   Software        `json:"software"`
	Script     Script          `json:"script"`
	Parameters *RSCCParameters `json:"parameters"`
	Seconds    float64         `json:"seconds"`
	PeakRSSMB  float64         `json:"peak_rss_mb"`

	// Report is the JSON object as the script printed it.
	Report []byte `json:"-"`
	// Command is the command line that ran, in the run's working directory.
	Command string `json:"-"`
}

// RSCCParameters are the settings and counts model_rscc.py records with a value. The run keeps
// them as its parameters.
type RSCCParameters struct {
	Metric          string `json:"metric"`
	MapType         string `json:"map_type"`
	Phases          string `json:"phases"`
	ModelMap        string `json:"model_map"`
	MapCoefficients struct {
		FillMissing bool `json:"fill_missing"`
		Isotropize  bool `json:"isotropize"`
		Count       int  `json:"count"`
	} `json:"map_coefficients"`
	Grid struct {
		ResolutionFactor float64 `json:"resolution_factor"`
		NReal            []int   `json:"n_real"`
	} `json:"grid"`
	Mask struct {
		Rule                           string  `json:"rule"`
		SolventRadiusAngstrom          float64 `json:"solvent_radius_angstrom"`
		ShrinkTruncationRadiusAngstrom float64 `json:"shrink_truncation_radius_angstrom"`
		PointCount                     int64   `json:"point_count"`
	} `json:"mask"`
	Resolution struct {
		DMin float64 `json:"d_min"`
		DMax float64 `json:"d_max"`
	} `json:"resolution"`
	Reflections struct {
		Used            int     `json:"used"`
		FreeFlags       bool    `json:"free_flags"`
		FreeFlagsLabels *string `json:"free_flags_labels"`
		FreeCount       int     `json:"free_count"`
	} `json:"reflections"`
	Data struct {
		Block               string `json:"block"`
		BlocksInFile        int    `json:"blocks_in_file"`
		Labels              string `json:"labels"`
		Kind                string `json:"kind"`
		FrenchWilson        bool   `json:"french_wilson"`
		CrystalSymmetryFrom string `json:"crystal_symmetry_from"`
		SpaceGroup          string `json:"space_group"`
	} `json:"data"`
	Fmodel struct {
		BulkSolvent        bool     `json:"bulk_solvent"`
		AnisotropicScaling bool     `json:"anisotropic_scaling"`
		TwinLaw            *string  `json:"twin_law"`
		RWork              float64  `json:"r_work"`
		RFree              *float64 `json:"r_free"`
	} `json:"fmodel"`
	ScatteringTable string `json:"scattering_table"`
	Atoms           struct {
		// Rule says which atoms the value covers and how altloc conformers count.
		Rule             string `json:"rule"`
		Included         int    `json:"included"`
		HydrogensRemoved int    `json:"hydrogens_removed"`
		WithAltloc       int    `json:"with_altloc"`
		Waters           int    `json:"waters"`
		Protein          int    `json:"protein"`
		Ligands          int    `json:"ligands"`
		ModelsInFile     int    `json:"models_in_file"`
	} `json:"atoms"`
	Ensemble struct {
		Members int     `json:"members"`
		Mode    *string `json:"mode"`
	} `json:"ensemble"`
}

// ModelRSCC scores the model file against the structure-factor file. Both paths are relative to
// dir, the run's working directory, so the recorded command names the files and nothing else.
// A no_value result is a result; a run that fails is an error (ErrTimeout, ErrMemoryLimit,
// ErrScript).
func (r *Runner) ModelRSCC(ctx context.Context, dir string, modelFile string, dataFile string) (RSCCResult, error) {
	args := append([]string{"--model", modelFile, "--data", dataFile}, r.memoryLimitArgs()...)
	output, err := r.run(ctx, dir, RSCCScript, args...)
	if err != nil {
		return RSCCResult{}, fmt.Errorf("score %s: %w", modelFile, err)
	}
	result, err := decodeRSCC(output.stdout, r.cfg.CCTBXVersion)
	if err != nil {
		return RSCCResult{}, fmt.Errorf("%s: %w: %w", output.command, ErrScript, err)
	}
	result.Command = output.command
	return result, nil
}

// decodeRSCC decodes and checks one model_rscc.py result.
func decodeRSCC(data []byte, pinnedVersion string) (RSCCResult, error) {
	var result RSCCResult
	if err := decodeStrict(data, &result); err != nil {
		return RSCCResult{}, fmt.Errorf("decode the result: %w", err)
	}
	result.Report = data
	identity := Identity{Software: result.Software, Script: result.Script}
	if err := identity.checkPinned(pinnedVersion); err != nil {
		return RSCCResult{}, fmt.Errorf("the result's identity: %w", err)
	}
	switch result.Status {
	case RSCCStatusOK:
		return result, result.checkValue()
	case RSCCStatusNoValue:
		if !isNoValueReason(result.Reason) {
			return RSCCResult{}, fmt.Errorf("unknown no_value reason %q", result.Reason)
		}
		if result.Value != nil || result.Parameters != nil {
			return RSCCResult{}, errors.New("no_value with a value or parameters")
		}
		return result, nil
	default:
		return RSCCResult{}, fmt.Errorf("unknown status %q", result.Status)
	}
}

// checkValue checks an ok result: a correlation, and the settings and counts the issue asks every
// value to record.
func (result RSCCResult) checkValue() error {
	switch {
	case result.Value == nil || math.IsNaN(*result.Value) || *result.Value < -1 || *result.Value > 1:
		return errors.New("ok without a correlation between -1 and 1")
	case result.Reason != "" || result.Detail != "":
		return errors.New("ok with a no_value reason")
	case result.Parameters == nil:
		return errors.New("ok without parameters")
	}
	parameters := result.Parameters
	switch {
	case parameters.Metric != "CC_mask" || parameters.MapType != "2mFo-DFc":
		return fmt.Errorf("metric %q on map %q, not CC_mask on 2mFo-DFc", parameters.Metric, parameters.MapType)
	case parameters.Mask.PointCount <= 0 || strings.TrimSpace(parameters.Mask.Rule) == "":
		return errors.New("no mask rule or mask points")
	case !(parameters.Resolution.DMin > 0) || parameters.Resolution.DMax < parameters.Resolution.DMin:
		return errors.New("no resolution range")
	case parameters.Reflections.Used <= 0:
		return errors.New("no reflections used")
	case parameters.Atoms.Included <= 0:
		return errors.New("no atoms included")
	case parameters.Ensemble.Members <= 0:
		return errors.New("no ensemble member count")
	}
	return nil
}

func isNoValueReason(reason string) bool {
	for _, known := range RSCCNoValueReasons {
		if reason == known {
			return true
		}
	}
	return false
}
