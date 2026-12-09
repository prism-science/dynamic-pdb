# Residue RMSF fixtures

- `rmsf_reference.py` is an independent implementation of the residue RMSF rule (`lib/cif/rmsf.go`),
  written from the rule with the Python standard library only. It computes every atom's value twice
  (deviation from the mean, and from all pairwise distances) and fails if the two disagree.
- `rmsf-golden.json` is its output for the files below. `rmsf_test.go` checks that the Go read gives
  the same value for every residue, within 1e-6 Å, and no value for a residue the script gives none.
- `ensemble_194l_trimmed.pdb` is models 1-5, chain A residues 1-10, of the 194L Ensemble model
  (phenix.ensemble_refinement) as Dynamic PDB stores it (model dpdb_lnu7kngq_m_003).

Regenerate from `lib/cif/testdata`:

```bash
python3 -I rmsf/rmsf_reference.py conformers/ensemble_5ai3.pdb conformers/altloc_ensemble_44PS.cif rmsf/ensemble_194l_trimmed.pdb conformers/qfit_4hxp.cif conformers/single_conformer_5RGD.cif parity/two_models.cif > rmsf/rmsf-golden.json
```
