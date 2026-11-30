package jobs

import (
	"fmt"

	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/cif"
)

// fileConformers turns a read's conformer counts into what is stored for the file. Ensembles get
// no counts: a file with more than one model frame, or one a model uses as an Ensemble
// (ensembleType, as the save transaction sees it). The model-frame rule wins when both hold.
func fileConformers(counts cif.ConformerCounts, ensembleType bool) (models.FileConformers, error) {
	conformers := models.FileConformers{
		Version:            cif.ResidueCountVersion,
		ReadAsEnsembleType: ensembleType,
		Counts:             []models.ResidueConformerCount{},
	}
	switch {
	case counts.MultipleModelFrames:
		conformers.Scope = models.ConformerScopeEnsembleModelFrames
		return conformers, nil
	case ensembleType:
		conformers.Scope = models.ConformerScopeEnsembleModelType
		return conformers, nil
	default:
		conformers.Scope = models.ConformerScopeCounted
	}
	residues, multiConformer := counts.Residues, counts.MultiConformerResidues
	conformers.Residues = &residues
	conformers.MultiConformerResidues = &multiConformer
	if counts.Key != "" {
		key, err := residueKey(counts.Key)
		if err != nil {
			return models.FileConformers{}, err
		}
		conformers.Key = &key
	}
	for _, row := range counts.Rows {
		conformers.Counts = append(conformers.Counts, models.ResidueConformerCount{
			ResidueType:    row.ResidueType,
			ConformerCount: row.ConformerCount,
			Residues:       row.Residues,
		})
	}
	return conformers, nil
}

// storedConformers is what a save with conformer counts stores: the read's counts (fileConformers)
// and, for a file whose counts are kept, how its residue numbering was mapped. An ensemble keeps no
// counts, so its mapping does not apply.
func storedConformers(counts cif.ConformerCounts, mapping *models.FileResidueMapping, ensembleType bool) (models.FileConformers, error) {
	conformers, err := fileConformers(counts, ensembleType)
	if err != nil {
		return models.FileConformers{}, err
	}
	if conformers.Scope == models.ConformerScopeCounted {
		conformers.Mapping = mapping
	}
	return conformers, nil
}

func residueKey(key cif.ResidueKey) (models.ResidueKey, error) {
	switch key {
	case cif.ResidueKeyLabel:
		return models.ResidueKeyLabel, nil
	case cif.ResidueKeyMapped:
		return models.ResidueKeyMapped, nil
	case cif.ResidueKeyAuthor:
		return models.ResidueKeyAuthor, nil
	case cif.ResidueKeyMixed:
		return models.ResidueKeyMixed, nil
	default:
		return "", fmt.Errorf("unknown residue key %q", key)
	}
}
