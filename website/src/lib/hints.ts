/**
 * What the Dynamic PDB's own terms and figures mean, for the asterisk beside
 * their labels (components/Hint.tsx).
 *
 * One place, because each note restates a definition that lives in code or in
 * the schema, and has to be changed when that does. The source of each is
 * named beside it. A standard crystallographic quantity copied from the
 * deposition (resolution, space group, R-free as a number) has no entry here:
 * these are the terms a reader could not look up elsewhere.
 *
 * A note is written in parts, never as a paragraph: the term, one sentence on
 * what it is, then labelled rows (what counts, the unit, the thresholds, the
 * source). The reader finds the row they came for without reading the rest.
 */

export interface HintNote {
  /** The term or figure being explained. */
  title: string;
  /** One sentence: what it is. */
  is: string;
  /** Labelled facts about it, a label and a phrase each. */
  rows?: readonly (readonly [label: string, text: string])[];
}

const LEVEL_IS_A_ROLE = [
  "note",
  "A file's role in the workflow, set when the file is deposited. Not a measure of quality.",
] as const;

/** docs/schema/dynamic-pdb-schema-v0.2.0.md and content/docs/data-organization.md. */
export const LEVEL_HINTS = {
  L0: {
    title: "L0 Source",
    is: "Raw experimental data and source sequence files, before any processing choice that affects interpretation.",
    rows: [LEVEL_IS_A_ROLE],
  },
  L1: {
    title: "L1 Processed",
    is: "Experimental data prepared for modelling.",
    rows: [LEVEL_IS_A_ROLE],
  },
  L2: {
    title: "L2 Modelled",
    is: "Structural models and the files that go with building them.",
    rows: [LEVEL_IS_A_ROLE],
  },
  L3: {
    title: "L3 Evaluated",
    is: "Evaluations of a model against the experimental data or expected geometry.",
    rows: [LEVEL_IS_A_ROLE],
  },
} as const satisfies Record<string, HintNote>;

export const LEVELS_HINT: HintNote = {
  title: "Data levels",
  is: "A file's role in the workflow, set when the file is deposited.",
  rows: [
    ["L0", "Source data."],
    ["L1", "Processed data."],
    ["L2", "Models."],
    ["L3", "Evaluations."],
    ["not", "A measure of quality."],
  ],
};

/** Keyed by the label a model fact is printed under (entries/[entryId]/entry-view.tsx). */
export const MODEL_FACT_HINTS: Record<string, HintNote> = {
  // lib/cif/extract.go countAltlocResidues, minAltlocOccupancy = 0.1.
  "Alternate-location fraction": {
    title: "Alternate-location fraction",
    is: "Residues modelled in two or more alternate locations, divided by all modelled residues.",
    rows: [
      ["counts", "A location with occupancy of at least 0.1."],
      ["unit", "Residues, not atoms."],
      ["left out", "Water, hydrogens and non-polymer compounds."],
    ],
  },
  // lib/archive/model.go: RCSB deposited_unmodeled / deposited polymer monomer count.
  "Unmodeled fraction": {
    title: "Unmodeled fraction",
    is: "Residues of the deposited sequence that have no coordinates, divided by the full deposited sequence length.",
    rows: [
      ["source", "The PDB's own counts for the deposited model."],
      ["others", "Models added here usually carry none."],
    ],
  },
  // openapi.yaml member_count; lib/cif/extract.go wholeModelStates.
  Members: {
    title: "Members",
    is: "How many whole-model states an ensemble holds.",
    rows: [
      ["a state", "A MODEL frame, or an alternate-location letter present on every polymer residue."],
      ["not", "A measure of quality."],
    ],
  },
  // Schema v0.2.0, StructureModelType.
  "Model type": {
    title: "Model type",
    is: "How the coordinates represent the structure.",
    rows: [
      ["values", "Single Conformer, Multiconformer, Ensemble."],
      ["Ensemble", "Holds several whole-model states."],
      ["Deposited", "An unchanged import from the PDB."],
    ],
  },
  // Schema v0.2.0, ModelPurpose.
  Purpose: {
    title: "Purpose",
    is: "What the model was made for.",
    rows: [
      ["values", "Model Building, Refinement or Reference."],
      ["Reference", "An import from the PDB: context to compare against, not a preferred answer."],
    ],
  },
};

/** lib/model-metrics.ts metricSpecs, lib/model-comparison.ts. */
export const EVALUATIONS_HINT: HintNote = {
  title: "Evaluation scales",
  is: "Each track is a fixed scale, the same on every entry, poor on the left and good on the right.",
  rows: [
    ["purple mark", "This model."],
    ["grey marks", "The entry's other models."],
    ["R-work, R-free", "Good below 0.25, poor from 0.30."],
    ["RSCC", "Good from 0.90, poor below 0.80."],
    ["Clashscore", "Good below 10, poor from 20."],
    ["MolProbity", "Good below 2, poor from 3."],
    ["source", "Stored as the model's source reported them. Where the source gave none, an RSCC, clashscore or MolProbity score may be computed with cctbx; the model's runs record which."],
  ],
};

/** lib/model-metrics.ts metricSpecs; components/ScopeRail.tsx. */
export const MODEL_FIGURES_HINT: HintNote = {
  title: "Model figures",
  is: "Each model's validation figures as the catalogue stores them: as the model's source reported them, or computed here with cctbx where the source gave none.",
  rows: [
    ["amber, red", "A value past the two fixed thresholds below."],
    ["R-work, R-free", "0.25 and 0.30."],
    ["RSCC", "0.90 and 0.80."],
    ["Clashscore", "10 and 20."],
    ["MolProbity", "2 and 3."],
    ["purple square", "The best value among this entry's models, which is not the same as a good one. An Ensemble's clashscore and MolProbity score, means over its members, are not compared."],
    ["column head", "Orders the list by that figure."],
  ],
};

/** lib/modeled-compounds.ts compoundTags; openapi.yaml modeled_compounds.needs_review. */
export const COMPOUND_TAGS_HINT: HintNote = {
  title: "Compound tags",
  is: "How each modelled compound is classed.",
  rows: [
    ["Ligand, Cofactor", "On this entry's Ligands or Cofactors list."],
    ["Buffer", "On neither list, and a known solvent or buffer component."],
    [
      "Needs review",
      "The file cannot tell whether the residue is a compound at all: for example a file with no SEQRES or _entity, where it could be a chain residue.",
    ],
  ],
};

/** Keyed by the track's key (lib/sequence-tracks.ts). */
export const SEQUENCE_TRACK_HINTS: Record<string, HintNote> = {
  // lib/model-agreement.ts chainAgreement, DISAGREEMENT_FLOOR = 0.5, MIN_REGION = 3;
  // lib/superpose.ts superposeCore; CoordinatePanels.tsx MAX_COMPARED_MODELS = 4.
  disagreement: {
    title: "Model disagreement",
    is: "Widest C-alpha to C-alpha distance between any two of the compared models, at each residue.",
    rows: [
      ["unit", "Å."],
      ["fit", "Every other model is first superposed on this one by its C-alpha atoms, with outlying pairs left out of the fit."],
      ["compared", "Up to four other models, one C-alpha per residue (alternate location A, first MODEL)."],
      ["region", "A run of three or more residues at 0.5 Å or more."],
    ],
  },
  // lib/structure-tracks.ts: sum(occupancy x B_iso_or_equiv) / sum(occupancy) over the residue's
  // heavy ATOM rows, the stored residue rows' weighted_mean (lib/cif valueSums). The stored value
  // is drawn first when it is that rule (residue-rows.ts storedBFactorIsWeightedMean).
  bfactor: {
    title: "B-factor",
    is: "Occupancy-weighted mean B-factor over the residue's heavy atoms in this model's file.",
    rows: [
      ["unit", "Å²."],
      ["over", "Every alternate location and ensemble member; hydrogens are left out."],
      ["source", "The catalogue's value where it computed this one from the file; otherwise computed on this page by the same rule."],
      ["bars", "From the chain's lowest value to its highest, so heights do not compare between chains or models."],
    ],
  },
  // openapi.yaml ResidueData.occupancy on the whole-residue row; schema v0.4.0: archive rows keep
  // RCSB's AVERAGE_OCCUPANCY; rows computed from a model file give a residue without alternate
  // locations its mean heavy-atom occupancy, a split residue its occupancy per conformer only, and
  // an ensemble none.
  occupancy: {
    title: "Occupancy",
    is: "Occupancy as the catalogue stores it for the residue.",
    rows: [
      ["range", "0 to 1."],
      ["archive", "RCSB's average occupancy over the residue's atoms."],
      ["computed", "From the model file: the mean occupancy of the residue's heavy atoms. A residue with alternate locations has it per location only, and an ensemble has none, so neither has a value here."],
    ],
  },
  // openapi.yaml ResidueData.rscc; residue_data_sources.rscc says which of the two a model has, and
  // a model never mixes them (#241: the computed value replaces RCSB's, from model_rscc.py).
  rscc: {
    title: "RSCC",
    is: "Real-space correlation coefficient of the residue: how well the model's density agrees with the experimental map around it.",
    rows: [
      ["range", "0 to 1."],
      ["archive", "RCSB's value from the wwPDB validation report."],
      ["computed", "Computed with mmtbx (cctbx) from the entry's deposited structure factors: the model's 2mFo-DFc map against its Fc density, within wwPDB's resolution-dependent radius of the residue's atoms. An ensemble pools every member's atoms."],
      ["source", "As the catalogue stores it for this model. Not computed on this page."],
    ],
  },
  // lib/structure-tracks.ts: per-atom positional spread across MODEL frames, no superposition; the
  // stored value (lib/cif rmsf.go) also takes an ensemble of altloc letters.
  rmsf: {
    title: "RMSF",
    is: "Root-mean-square fluctuation across the members of the ensemble.",
    rows: [
      ["unit", "Å."],
      ["what", "The spread of each heavy atom's position over the ensemble's members, averaged over the residue."],
      ["members", "Computed on this page: the MODEL frames. Stored by the catalogue: the MODEL frames, or the alternate locations every residue carries."],
      ["frames", "Used as written, without superposing them."],
      ["stored", "Where the catalogue has values for the chain, they are shown, and a residue it has none for shows none."],
    ],
  },
  // lib/structure-tracks.ts unobservedSpans.
  unobserved: {
    title: "Unobserved",
    is: "Positions of the entry's sequence with no atom in this chain of the model, in any alternate location or frame.",
  },
};

/** backend/cmd/mmseqs-job: easy-search --min-seq-id 0.3 -e 0.1 -c 0.5 --cov-mode 0. */
export const SIMILARITY_HINTS = {
  identity: {
    title: "Identity",
    is: "Fraction of identical residues over the aligned positions, for the best-matching pair of chains.",
    rows: [
      ["from", "MMseqs2."],
      ["kept", "Matches of at least 30%."],
      ["order", "Rows are ordered by identity multiplied by the smaller of the two chains' coverage."],
    ],
  },
  coverage: {
    title: "Coverage",
    is: "Fraction of this entry's chain that the alignment covers.",
    rows: [
      ["from", "MMseqs2."],
      ["kept", "Matches that cover at least half of both chains."],
    ],
  },
  evalue: {
    title: "E-value",
    is: "Number of matches this good expected by chance in the search.",
    rows: [
      ["from", "MMseqs2."],
      ["kept", "Matches up to 0.1."],
    ],
  },
} as const satisfies Record<string, HintNote>;

/** The browse filters whose label alone does not say what is matched (browse/FacetPanel.tsx). */
export const FACET_HINTS = {
  temperature: {
    title: "Temperature",
    is: "Temperature of the crystal during data collection, per diffraction dataset.",
    rows: [
      ["cryogenic", "Near 100 K."],
      ["room", "Near 290 K."],
      ["match", "An entry with several datasets matches when any one of them is in range."],
    ],
  },
  modelTypes: {
    title: "Model type",
    is: "Which of an entry's models the figures below are read from.",
    rows: [
      ["none chosen", "The deposited model."],
      ["chosen", "An entry is listed when it has such a model and a single one of them meets every range below at once."],
    ],
  },
  // lib/cif/extract.go countAltlocResidues, minAltlocOccupancy = 0.1.
  altloc: {
    title: "Alternate-location fraction",
    is: "Residues modelled in two or more alternate locations, divided by all modelled residues.",
    rows: [
      ["counts", "A location with occupancy of at least 0.1."],
      ["unit", "Residues, not atoms."],
      [
        "no model chosen",
        "The deposited model carries no such figure in the catalogue, so this reads the highest fraction among the entry's models.",
      ],
    ],
  },
  refinement: {
    title: "Refinement program",
    is: "The program the deposited model was refined with, as the PDB records it.",
    rows: [["families", "Versions are folded together: PHENIX 1.4 and 2.0 are both PHENIX."]],
  },
} as const satisfies Record<string, HintNote>;
