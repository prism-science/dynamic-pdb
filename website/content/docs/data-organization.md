The Dynamic PDB organizes records around an **entry**, which connects a source dataset with structural models and the processing records behind them. Multiple models can be associated with one entry, allowing alternative interpretations of the data to be compared.

## Core records

| Record | What it represents |
| --- | --- |
| **Entry** | A source dataset and its associated files, models, and metadata. |
| **Model** | A structural representation, such as a single conformation or an ensemble, with associated files and reported quality scores. |
| **File** | A stored file or a reference to a file held elsewhere. |
| **Run** | A recorded execution of a program, including its software version, inputs, and outputs. |
| **Metric** | A numeric score describing a model's quality or agreement with experimental data. |

## Data levels

Files are assigned a level according to their role in the workflow. An entry may contain only some of these levels.

| Level | Contents | Examples |
| --- | --- | --- |
| **L0: Source** | Raw experimental data and source sequence files | Diffraction images, cryo-EM movies, FASTA sequences |
| **L1: Processed** | Experimental data prepared for modeling | Reflection files, density maps |
| **L2: Modeled** | Structural models and associated modeling files | PDB or mmCIF coordinates, refinement logs |
| **L3: Evaluated** | Evaluation and validation results | Reports assessing model quality or agreement with data |

Numeric scores, such as R-work and R-free, are also stored as metrics associated with a model. A data level describes a file's role, not its quality.

## Provenance and external references

Provenance records describe how inputs, software runs, and outputs are connected. They help users trace a model back to its supporting data and processing steps.

Files may be stored by The Dynamic PDB or referenced at an external location. PDB-linked entries can incorporate metadata and files from RCSB PDB.

> **Models in the same entry do not necessarily use identical processed data.** Before comparing their scores, check the input files and evaluation methods. Matching file checksums establish that the files are identical; they do not establish that the models were evaluated in the same way.

```lineage-examples
```

The Dynamic PDB builds on PDB records by organizing alternative models around shared experimental data and connecting them to their processing histories and evaluations. Files may be stored directly or referenced in external repositories. Direct storage is in development and likely to change.

## Interpreting comparison metrics and evaluations (L3)

Metrics for comparing models of structural variation across experimental techniques are in active development. The Dynamic PDB currently reports established measures of model quality and agreement with experimental data as the best available proxies for evaluating these models.

These measures capture specific aspects of model performance. They do not fully establish how accurately a model represents molecular motion or conformational diversity. Compare scores only when the underlying data and evaluation methods are comparable.

### MolProbity score and clashscore

When The Dynamic PDB computes a MolProbity score or a clashscore itself, it uses the MolProbity tools in cctbx (mmtbx). Each value records its software and version and links to the run that made it.

- **Clashscore:** serious atomic overlaps (0.4 Å or more) per 1,000 atoms, hydrogens included, found by Probe after Reduce rebuilds every hydrogen. Hydrogens sit at electron-cloud positions for X-ray, electron and cryo-EM data, and at nuclear positions for neutron data. A deposited model keeps the clashscore of its wwPDB validation report.
- **MolProbity score:** The Dynamic PDB's definition; the wwPDB validation dictionary has no item for it. It is mmtbx's formula of three values the same run computes: 0.426 · ln(1 + clashscore) + 0.33 · ln(1 + max(0, rotamer outliers % − 1)) + 0.25 · ln(1 + max(0, Ramachandran not-favoured % − 2)) + 0.5. Lower is better. The formula uses the run's own clashscore, on deposited models too.
- **Ensembles:** each member is scored on its own, and the model's clashscore and MolProbity score are the means over its members with equal weights. The run's report file lists every member's values by PDB model number, with their standard deviation, minimum and maximum. Do not rank an Ensemble's mean against a single model's value.

### Whole-model RSCC

The `rscc` metric that The Dynamic PDB computes for an X-ray model is its whole-model real-space correlation coefficient, CC_mask ([Afonine et al. 2018](https://doi.org/10.1107/S2059798318009324)). CC_mask is the correlation between two maps over the grid points inside a mask around the model's atoms:

- **The model's 2mFo-DFc map**, from the model's own Fmodel: its coordinates, the entry's deposited structure factors, bulk solvent and scaling. The phases come from the model itself. Missing reflections are filled with DFc and the map is isotropized, as mmtbx does by default for this map.
- **The model's calculated (Fc) map**, from its atoms at the resolution of the data.

The value covers:

- every non-hydrogen atom, waters and ligands included;
- every alternate conformer (altloc), each atom weighted by its own occupancy;
- every member of an Ensemble. The members are scored together as one model, with one Fmodel and one calculated map from all of them. The value is not an average of per-member values.

Every value comes from one pinned version of cctbx (mmtbx), 2026.10. The metric names the program and its version and links the run that computed it. The run records the command, settings, input files and full report, including the Fmodel R-work and R-free.

> **This is not `_refine.pdbx_density_correlation`.** That PDBx/mmCIF item correlates densities sampled at each atom, within 2.5 Å of its centre, rather than over a mask. The two numbers are not interchangeable. An `rscc` metric that links no run came with the model from its source and may follow another definition.

### Per-residue RSCC

The same run gives each residue of the model an `rscc`, returned in `residue_data` on the residue's whole-residue row (the row without `label_alt_id`). `residue_data_sources.rscc` names the program and its version, the run, and its settings.

- **Maps:** the model's 2mFo-DFc map, the same as for the whole-model value, against the calculated density of the model's atoms at the resolution of the data.
- **Mask:** the grid points within a radius of the residue's non-hydrogen atoms. The radius follows wwPDB's validation rule (EDS) from the data's high-resolution limit d_min: 0.7 Å below 0.6 Å, 0.7 + (d_min − 0.6)/3 up to 3.0 Å, and d_min/2 above.
- **Residue:** one author chain, residue number and insertion code, with every alternate conformer's atoms at their own occupancies. Conformer rows have no `rscc`.
- **Ensembles:** one value per residue over the atoms of every member. The run's report file `residue-member-rscc.csv.gz` lists each member's values, keyed by PDB model number, chain, residue number and residue name as wwPDB validation reports key theirs.

A model with a computed per-residue `rscc` returns it on every residue in place of the RSCC from the wwPDB validation report, deposited models included, so one model never mixes the two. The two come from different map calculations and need not match. Values a depositor sent are kept.
