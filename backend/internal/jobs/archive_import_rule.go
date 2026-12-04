package jobs

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/archive"
	"dynamic-pdb/lib/rcsb"
)

// rcsbStatusReleased is the status code RCSB gives a released entry.
const rcsbStatusReleased = "REL"

// relatedDatabasePDB is the _pdbx_database_related.db_name of a related PDB entry.
const relatedDatabasePDB = "PDB"

// ArchiveImportRule decides which released PDB entries the archive import adds. Its default, set
// in the job's config, is the rule recovered from the entries Dynamic PDB holds: X-ray diffraction,
// structure factors deposited, resolution better than 2.0 Å.
type ArchiveImportRule struct {
	// Methods are the experimental methods the rule takes, as RCSB spells them; an entry
	// qualifies when one of its methods is listed.
	Methods []string `mapstructure:"methods"`
	// RequireStructureFactors takes only entries whose experimental data is released.
	RequireStructureFactors bool `mapstructure:"require_structure_factors"`
	// ResolutionBelow takes only entries whose resolution, in Å, is below it.
	ResolutionBelow float64 `mapstructure:"resolution_below"`
}

func (rule ArchiveImportRule) validate() error {
	switch {
	case len(rule.Methods) == 0:
		return errors.New("rule methods must not be empty")
	case slices.ContainsFunc(rule.Methods, func(method string) bool { return strings.TrimSpace(method) == "" }):
		return errors.New("rule methods must not be blank")
	case rule.ResolutionBelow <= 0:
		return errors.New("rule resolution_below must be positive")
	}
	return nil
}

// fingerprint names the rule in the ledger, so an entry skipped by an older rule is judged again.
func (rule ArchiveImportRule) fingerprint() string {
	methods := make([]string, 0, len(rule.Methods))
	for _, method := range rule.Methods {
		methods = append(methods, strings.ToUpper(strings.TrimSpace(method)))
	}
	slices.Sort(methods)
	structureFactors := "any"
	if rule.RequireStructureFactors {
		structureFactors = "required"
	}
	return fmt.Sprintf("methods=%s;structure_factors=%s;resolution_below=%s",
		strings.Join(methods, ","), structureFactors, strconv.FormatFloat(rule.ResolutionBelow, 'g', -1, 64))
}

// judge returns why the rule leaves the entry out, or nil when the entry qualifies. summary is nil
// when RCSB serves no released entry for the PDB ID. Checks run in a fixed order, so an entry
// failing several reports the first.
func (rule ArchiveImportRule) judge(summary *rcsb.EntrySummary) *models.ArchiveImportReason {
	switch {
	case summary == nil || summary.StatusCode != rcsbStatusReleased:
		return new(models.ArchiveImportReasonNotReleased)
	case !rule.takesMethodOf(*summary):
		return new(models.ArchiveImportReasonMethod)
	case rule.RequireStructureFactors && !summary.HasExperimentalData:
		return new(models.ArchiveImportReasonNoStructureFactors)
	case summary.Resolution == nil || *summary.Resolution >= rule.ResolutionBelow:
		return new(models.ArchiveImportReasonResolution)
	}
	return nil
}

func (rule ArchiveImportRule) takesMethodOf(summary rcsb.EntrySummary) bool {
	for _, method := range summary.Methods {
		for _, taken := range rule.Methods {
			if strings.EqualFold(strings.TrimSpace(method), strings.TrimSpace(taken)) {
				return true
			}
		}
	}
	return false
}

// rerefinedPDBIDs returns the PDB entries the entry re-refines (_pdbx_database_related rows of
// content type re-refinement in the PDB), in the archive's order, without repeats.
func rerefinedPDBIDs(summary rcsb.EntrySummary) []string {
	var originals []string
	for _, related := range summary.Related {
		if strings.TrimSpace(related.DBName) != relatedDatabasePDB ||
			strings.TrimSpace(related.ContentType) != archive.ContentTypeReRefinement {
			continue
		}
		original := strings.ToUpper(strings.TrimSpace(related.DBID))
		if original == "" || original == summary.PDBID || slices.Contains(originals, original) {
			continue
		}
		originals = append(originals, original)
	}
	return originals
}
