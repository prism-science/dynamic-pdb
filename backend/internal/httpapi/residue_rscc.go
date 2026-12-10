package httpapi

import (
	"errors"
	"maps"
	"slices"

	domainmodels "dynamic-pdb/backend/internal/models"
)

// rsccSourceParameters are the run parameters a computed rscc's source returns: the per-residue
// rule (per_residue: map, model density, mask, residue, pooling of an Ensemble's members, and how
// residues matched the file's rows), with the data array, resolution and script it ran on.
var rsccSourceParameters = []string{"data", "resolution", "script"}

// withComputedRSCC returns data with the per-residue RSCC the model RSCC job stored for the
// revision's model file (set, residue_value_sets producer rscc; nil when there is none), issue
// #241. When a row matches a value of the set, every row's rscc comes from the set, matched by
// author residue (authorResidue) on whole-residue rows: a row without a value gets none, so RCSB's
// rscc is never returned beside a computed one (one source per field). An author residue the set
// gives two rows is left without a value. Rows with an rscc a person sent (depositor or file) keep
// it, and so do rows no value of the set matches: the set replaces only RCSB's values, and only
// where it has some for the rows.
func withComputedRSCC(data revisionResidueData, set *domainmodels.ResidueValueSet) (revisionResidueData, error) {
	if set == nil {
		return data, nil
	}
	if data.sources != nil && data.sources.Rscc != nil && data.sources.Rscc.Source != ResidueValueSourceSourceRcsb {
		return data, nil
	}
	values := map[authorResidue]float64{}
	shared := map[authorResidue]bool{}
	for _, row := range set.Rows {
		compID := row.LabelCompID
		insCode := row.InsCode
		key, ok := authorResidueOf(&row.AuthAsymID, row.AuthSeqID, &insCode, &compID)
		if !ok || row.RSCC == nil || !row.IsWholeResidue() {
			continue
		}
		if _, seen := values[key]; seen {
			shared[key] = true
		}
		values[key] = *row.RSCC
	}
	for key := range shared {
		delete(values, key)
	}
	if len(values) == 0 {
		return data, nil
	}
	parameters, err := computedRSCCParameters(set.Parameters)
	if err != nil {
		return revisionResidueData{}, err
	}

	rows := slices.Clone(data.rows)
	matched := false
	for index := range rows {
		row := &rows[index]
		row.Rscc = nil
		if row.LabelAltId != nil && *row.LabelAltId != "" {
			continue
		}
		key, ok := authorResidueOf(row.AuthAsymId, row.AuthSeqId, row.PdbxPdbInsCode, row.LabelCompId)
		if !ok {
			continue
		}
		if value, found := values[key]; found {
			row.Rscc = ptr(value)
			matched = true
		}
	}
	if !matched {
		return data, nil
	}
	var sources ResidueDataSources
	if data.sources != nil {
		sources = *data.sources
	}
	sources.Rscc = &ResidueValueSource{
		Source:          ResidueValueSourceSourceComputed,
		SoftwareName:    set.SoftwareName,
		SoftwareVersion: set.SoftwareVersion,
		RunId:           ptr(set.RunID),
		Parameters:      &parameters,
		ArtifactId:      ptr(set.ArtifactID),
		Sha256:          set.ArtifactSHA256,
	}
	return revisionResidueData{rows: rows, sources: &sources}, nil
}

// computedRSCCParameters is a computed rscc's source parameters (rsccSourceParameters) from its
// run's parameters. The job records per_residue on every run that stores a set, so a run without it
// is an error.
func computedRSCCParameters(run map[string]any) (map[string]any, error) {
	perResidue, ok := run["per_residue"].(map[string]any)
	if !ok {
		return nil, errors.New("the run of the per-residue rscc records no per_residue parameters")
	}
	parameters := maps.Clone(perResidue)
	for _, key := range rsccSourceParameters {
		if value, ok := run[key]; ok {
			parameters[key] = value
		}
	}
	return parameters, nil
}
