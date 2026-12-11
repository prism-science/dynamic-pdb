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
	// PerResidue is set for ok: one value per residue, from the same maps as Value.
	PerResidue *RSCCPerResidue `json:"per_residue"`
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
	PerResidue *RSCCPerResidueParameters `json:"per_residue"`
}

// RSCCPerResidueMethod is the mmtbx call that gives each per-residue value.
const RSCCPerResidueMethod = "mmtbx.maps.correlation.from_map_map_atoms"

// RSCCPerResidueParameters record how the per-residue values were computed: the method, the
// maps, what a residue is, the mask, how an Ensemble's members are pooled, and for an Ensemble
// how each member's own values are computed.
type RSCCPerResidueParameters struct {
	Method       string `json:"method"`
	Map          string `json:"map"`
	ModelDensity string `json:"model_density"`
	Residue      string `json:"residue"`
	Mask         struct {
		Rule           string  `json:"rule"`
		RadiusAngstrom float64 `json:"radius_angstrom"`
	} `json:"mask"`
	Pooling struct {
		Members int    `json:"members"`
		Rule    string `json:"rule"`
	} `json:"pooling"`
	// PerMember is set for an Ensemble only.
	PerMember *RSCCPerMemberParameters `json:"per_member"`
	// Residues is how many residues have a value.
	Residues int `json:"residues"`
}

// RSCCPerMemberParameters record how an Ensemble member's own values are computed.
type RSCCPerMemberParameters struct {
	OccupancyRule string `json:"occupancy_rule"`
	ModelDensity  string `json:"model_density"`
	Mask          string `json:"mask"`
}

// RSCCPerResidue are the per-residue values: one per residue (an Ensemble's members pooled), and
// for an Ensemble each member's own.
type RSCCPerResidue struct {
	Residues []RSCCResidue `json:"residues"`
	// PerMember is set for an Ensemble only. A member with no occupied atom has no rows.
	PerMember []RSCCMember `json:"per_member"`
}

// RSCCMember is one Ensemble member's own per-residue values.
type RSCCMember struct {
	// Model is the member's model number (pdbx_PDB_model_num).
	Model    int           `json:"model"`
	Residues []RSCCResidue `json:"residues"`
}

// RSCCResidue is one residue's value, keyed by author chain, residue number and insertion code.
// ResNames has more than one name where conformers are different residues; AltLocs lists the
// conformers scored together.
type RSCCResidue struct {
	Chain    string   `json:"chain"`
	ResSeq   int      `json:"resseq"`
	ICode    string   `json:"icode"`
	ResNames []string `json:"resnames"`
	AltLocs  []string `json:"altlocs"`
	RSCC     float64  `json:"rscc"`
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
	if err := result.checkPerResidue(); err != nil {
		return fmt.Errorf("per-residue values: %w", err)
	}
	return nil
}

// checkPerResidue checks an ok result's per-residue values against the method its parameters
// record: every method field set, one value per residue, and for an Ensemble (only) each member's
// own values.
func (result RSCCResult) checkPerResidue() error {
	method := result.Parameters.PerResidue
	values := result.PerResidue
	switch {
	case method == nil || values == nil:
		return errors.New("missing")
	case method.Method != RSCCPerResidueMethod:
		return fmt.Errorf("method %q, not %s", method.Method, RSCCPerResidueMethod)
	case isBlank(method.Map, method.ModelDensity, method.Residue, method.Mask.Rule, method.Pooling.Rule):
		return errors.New("a method field is blank")
	case !(method.Mask.RadiusAngstrom > 0):
		return errors.New("no mask radius")
	case method.Pooling.Members != result.Parameters.Ensemble.Members:
		return fmt.Errorf("%d members pooled, the model has %d", method.Pooling.Members, result.Parameters.Ensemble.Members)
	case len(values.Residues) == 0 || method.Residues != len(values.Residues):
		return fmt.Errorf("%d residues recorded, %d rows", method.Residues, len(values.Residues))
	}
	if err := checkResidues(values.Residues); err != nil {
		return err
	}
	if method.Pooling.Members == 1 {
		if method.PerMember != nil || values.PerMember != nil {
			return errors.New("per-member values for a model with one member")
		}
		return nil
	}
	return checkMembers(method, values.PerMember)
}

// checkMembers checks an Ensemble's per-member values: the method recorded, and one entry per
// member, each numbered once, with valid rows (none for a member with no occupied atom).
func checkMembers(method *RSCCPerResidueParameters, members []RSCCMember) error {
	switch {
	case method.PerMember == nil:
		return errors.New("an Ensemble without its per-member method")
	case isBlank(method.PerMember.OccupancyRule, method.PerMember.ModelDensity, method.PerMember.Mask):
		return errors.New("a per-member method field is blank")
	case len(members) != method.Pooling.Members:
		return fmt.Errorf("%d members' values, %d members", len(members), method.Pooling.Members)
	}
	numbers := make(map[int]bool, len(members))
	for _, member := range members {
		if numbers[member.Model] {
			return fmt.Errorf("member %d listed twice", member.Model)
		}
		numbers[member.Model] = true
		if err := checkResidues(member.Residues); err != nil {
			return fmt.Errorf("member %d: %w", member.Model, err)
		}
	}
	return nil
}

// checkResidues checks rows of per-residue values: each residue once, named, with a correlation
// between -1 and 1.
func checkResidues(residues []RSCCResidue) error {
	type key struct {
		chain  string
		resSeq int
		iCode  string
	}
	seen := make(map[key]bool, len(residues))
	for _, residue := range residues {
		k := key{chain: residue.Chain, resSeq: residue.ResSeq, iCode: residue.ICode}
		switch {
		case seen[k]:
			return fmt.Errorf("residue %s %d%s listed twice", residue.Chain, residue.ResSeq, residue.ICode)
		case len(residue.ResNames) == 0:
			return fmt.Errorf("residue %s %d%s has no name", residue.Chain, residue.ResSeq, residue.ICode)
		case math.IsNaN(residue.RSCC) || residue.RSCC < -1 || residue.RSCC > 1:
			return fmt.Errorf("residue %s %d%s: rscc %v is not between -1 and 1", residue.Chain, residue.ResSeq, residue.ICode, residue.RSCC)
		}
		seen[k] = true
	}
	return nil
}

func isBlank(fields ...string) bool {
	for _, field := range fields {
		if strings.TrimSpace(field) == "" {
			return true
		}
	}
	return false
}

func isNoValueReason(reason string) bool {
	for _, known := range RSCCNoValueReasons {
		if reason == known {
			return true
		}
	}
	return false
}
