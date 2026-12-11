require("./register.cjs");

const assert = require("node:assert/strict");
const test = require("node:test");

const {
  residueLetters,
  rulerTicks,
  sequenceChains,
  sequenceLength,
  sequenceTracks,
} = require("../src/lib/sequence-tracks.ts");
const { polymerEntityViews } = require("../src/lib/polymer-entities.ts");
const { storedBFactorIsWeightedMean } = require("../src/lib/residue-rows.ts");
const { residueDetail } = require("../src/lib/residue-detail.ts");
const { readStructure } = require("../src/lib/structure-tracks.ts");

// Entity 1 in two chains, entity 2 in one.
const CIF = `data_TEST
loop_
_struct_conf.conf_type_id
_struct_conf.beg_label_asym_id
_struct_conf.beg_label_seq_id
_struct_conf.end_label_seq_id
HELX_P A 2 4
TURN_P A 1 1
BEND A 5 5
#
loop_
_atom_site.group_PDB
_atom_site.label_asym_id
_atom_site.auth_asym_id
_atom_site.label_entity_id
_atom_site.label_seq_id
_atom_site.label_alt_id
_atom_site.occupancy
_atom_site.B_iso_or_equiv
ATOM A A 1 1 . 1.0 10.0
ATOM A A 1 2 . 1.0 20.0
ATOM A A 1 4 . 1.0 30.0
ATOM B B 1 1 . 1.0 40.0
ATOM C C 2 1 . 1.0 50.0
#
`;

const ENSEMBLE_CIF = `data_ENSEMBLE
loop_
_atom_site.group_PDB
_atom_site.label_asym_id
_atom_site.auth_asym_id
_atom_site.label_entity_id
_atom_site.label_seq_id
_atom_site.auth_seq_id
_atom_site.label_alt_id
_atom_site.type_symbol
_atom_site.label_atom_id
_atom_site.Cartn_x
_atom_site.Cartn_y
_atom_site.Cartn_z
_atom_site.pdbx_PDB_model_num
ATOM A A 1 1 1 . C CA 0 0 0 1
ATOM A A 1 2 2 A C CA 5 0 0 1
ATOM A A 1 2 2 B C CA 6 0 0 1
ATOM A A 1 1 1 . C CA 1 0 0 2
ATOM A A 1 2 2 A C CA 6 0 0 2
ATOM A A 1 2 2 B C CA 7 0 0 2
#
`;

function views() {
  return polymerEntityViews(
    [
      { id: "e1", label_entity_id: "1", description: "Glucanase" },
      { id: "e2", label_entity_id: "2", description: "Lysozyme" },
    ],
    [
      { header: ">1ABC_1|Chains A, B|Glucanase", sequence: "ACDEF" },
      { header: ">1ABC_2|Chain C|Lysozyme", sequence: "GHIK" },
    ],
  );
}

test("should offer one entry per chain the model's coordinates contain", () => {
  // when
  const chains = sequenceChains(views(), readStructure(CIF));

  // then
  assert.deepEqual(
    chains.map((chain) => `${chain.entityId}${chain.chainId}`),
    ["1A", "1B", "2C"],
  );
  assert.ok(chains.every((chain) => chain.modelled));
});

test("should give each chain of one entity its own coordinate rows", () => {
  // when
  const chains = sequenceChains(views(), readStructure(CIF));
  const rows = (chain) => chain.tracks.map((track) => track.key);

  // then: A holds residues 1, 2 and 4 of five, and carries the helix; B holds
  // only residue 1, and no helix is recorded for it
  assert.ok(rows(chains[0]).includes("secondary"));
  assert.ok(rows(chains[0]).includes("bfactor"));
  assert.deepEqual(
    chains[0].tracks
      .find((track) => track.key === "secondary")
      .features.map(({ start, end, variant }) => ({ start, end, variant })),
    [
      { start: 2, end: 4, variant: "helix" },
      { start: 5, end: 5, variant: "bend" },
      { start: 1, end: 1, variant: "turn" },
    ],
  );
  assert.deepEqual(
    chains[0].tracks
      .find((track) => track.key === "unobserved")
      .features.map(({ start, end }) => ({ start, end })),
    [
      { start: 3, end: 3 },
      { start: 5, end: 5 },
    ],
  );
  assert.ok(!rows(chains[1]).includes("secondary"));
});

test("should draw RMSF calculated from coordinates", () => {
  // given
  const [entity] = polymerEntityViews(
    [{ id: "e1", label_entity_id: "1" }],
    [{ header: ">1ABC_1|Chain A", sequence: "AC" }],
  );

  // when
  const [chain] = sequenceChains([entity], readStructure(ENSEMBLE_CIF));
  const rmsf = chain.tracks.find((track) => track.key === "rmsf");

  // then
  assert.deepEqual(
    rmsf.features.map((feature) => feature.title),
    [
      "RMSF: 0.500 Å | Residue 1 | Chain A",
      "RMSF: 0.500 Å | Residue 2 | Chain A",
    ],
  );
  // and the note on its name says the page worked it out itself
  assert.equal(rmsf.hint.title, "RMSF");
  assert.deepEqual(rmsf.hint.rows.at(-1), ["source", "Computed in this page from the model file."]);
});

test("should draw the stored RMSF, named by its source, when the page also worked one out", () => {
  // given -- the same ensemble, with Dynamic PDB's stored value for residue 1
  const [entity] = polymerEntityViews(
    [{ id: "e1", label_entity_id: "1" }],
    [{ header: ">1ABC_1|Chain A", sequence: "AC" }],
    [{ label_asym_id: "A", label_seq_id: 1, rmsf: 0.25 }],
    [],
    {
      rmsf: {
        source: "computed",
        parameters: { members_from: "model_frames", member_count: 2, superposition: "none" },
      },
    },
  );

  // when
  const [chain] = sequenceChains([entity], readStructure(ENSEMBLE_CIF));
  const rows = chain.tracks.filter((track) => track.key === "rmsf");

  // then -- one RMSF row, the stored one, and the panel gets the same sources
  assert.equal(rows.length, 1);
  assert.deepEqual(
    rows[0].features.map((feature) => feature.title),
    ["RMSF: 0.250 Å | Residue 1 | Chain A"],
  );
  assert.deepEqual(rows[0].hint.rows.at(-1), [
    "source",
    "Computed by Dynamic PDB from the model file: 2 model frames as members, no superposition.",
  ]);
  assert.equal(chain.residueDataSources.rmsf.source, "computed");
});

// The residue panel of a chain view at a position.
function detailAt(chain, position) {
  return residueDetail(
    {
      sequence: chain.sequence,
      structure: chain.structure,
      residueData: chain.residueData,
      bFactorFromStoredRows: chain.bFactorFromStoredRows,
      residueDataSources: chain.residueDataSources,
      agreement: chain.agreement,
    },
    position,
  );
}

// Two model frames of one GLY that the file numbers 1 (label) and 6 (author),
// for an entry whose sequence is AAAAAG: the file's label numbering restarts
// where its chain does, as qFit's output for 4GS3 does.
const RENUMBERED_ENSEMBLE_CIF = `data_RENUMBERED
loop_
_atom_site.group_PDB
_atom_site.label_asym_id
_atom_site.auth_asym_id
_atom_site.label_entity_id
_atom_site.label_seq_id
_atom_site.auth_seq_id
_atom_site.label_comp_id
_atom_site.label_alt_id
_atom_site.type_symbol
_atom_site.label_atom_id
_atom_site.Cartn_x
_atom_site.Cartn_y
_atom_site.Cartn_z
_atom_site.pdbx_PDB_model_num
ATOM A A 1 1 6 GLY . C CA 0 0 0 1
ATOM A A 1 1 6 GLY . C CA 1 0 0 2
#
`;

test("should put stored values where the page puts the residue when the file's label numbering is not the entry's", () => {
  // given -- the stored row of that GLY, numbered as its file numbers it
  const [entity] = polymerEntityViews(
    [{ id: "e1", label_entity_id: "1" }],
    [{ header: ">1ABC_1|Chain A", sequence: "AAAAAG" }],
    [{ label_asym_id: "A", label_seq_id: 1, auth_seq_id: 6, label_comp_id: "GLY", residue_key: "label", rmsf: 0.25 }],
    [],
    { rmsf: { source: "computed", parameters: { members_from: "model_frames", member_count: 2 } } },
  );

  // when
  const [chain] = sequenceChains([entity], readStructure(RENUMBERED_ENSEMBLE_CIF));
  const detail = detailAt(chain, 6);

  // then -- the RMSF row draws the stored value at position 6, the G, where
  // the page's own value for that residue sits
  const rmsf = chain.tracks.find((track) => track.key === "rmsf");
  assert.deepEqual(
    rmsf.features.map((feature) => [feature.start, feature.title]),
    [[6, "RMSF: 0.250 Å | GLY 6 [auth 6] | Chain A"]],
  );
  assert.equal(chain.structure.rmsf.get(6), 0.5);
  // and the panel for position 6 gives the stored value
  const fact = detail.groups.flatMap((group) => group.facts).find((item) => item.key === "rmsf");
  assert.equal(fact?.value, "0.25 Å");
});

// One model of chain A for the sequence ACDEFGHIK: residues the file numbers
// 1-5 by label and 2-4, 6-7 by author (its label numbering runs on where the
// author numbering skips residue 5), and two residues with no label numbering.
const GAPPED_LABELS_CIF = `data_GAPPED
loop_
_atom_site.group_PDB
_atom_site.label_asym_id
_atom_site.auth_asym_id
_atom_site.label_entity_id
_atom_site.label_seq_id
_atom_site.auth_seq_id
_atom_site.label_comp_id
_atom_site.label_alt_id
_atom_site.type_symbol
_atom_site.label_atom_id
_atom_site.Cartn_x
_atom_site.Cartn_y
_atom_site.Cartn_z
_atom_site.pdbx_PDB_model_num
ATOM A A 1 1 2 CYS . C CA 0 0 0 1
ATOM A A 1 2 3 ASP . C CA 1 0 0 1
ATOM A A 1 3 4 GLU . C CA 2 0 0 1
ATOM A A 1 4 6 GLY . C CA 3 0 0 1
ATOM A A 1 5 7 HIS . C CA 4 0 0 1
ATOM A A 1 . 8 ILE . C CA 5 0 0 1
ATOM A A 1 . 9 LYS . C CA 6 0 0 1
#
`;

// The stored rows of GAPPED_LABELS_CIF's model: by its label numbering (one
// with a conformer row), mapped onto the Deposited model, and one of RCSB's.
function gappedLabelsEntity() {
  const [entity] = polymerEntityViews(
    [{ id: "e1", label_entity_id: "1" }],
    [{ header: ">1ABC_1|Chain A", sequence: "ACDEFGHIK" }],
    [
      { label_asym_id: "A", label_seq_id: 1, auth_seq_id: 2, label_comp_id: "CYS", residue_key: "label", rmsf: 0.1 },
      { label_asym_id: "A", label_seq_id: 2, auth_seq_id: 3, label_comp_id: "ASP", residue_key: "label", rmsf: 0.2 },
      { label_asym_id: "A", label_seq_id: 2, auth_seq_id: 3, label_comp_id: "ASP", label_alt_id: "A", residue_key: "label", b_iso: 20 },
      { label_asym_id: "A", label_seq_id: 3, auth_seq_id: 4, label_comp_id: "GLU", residue_key: "label", rmsf: 0.3 },
      { label_asym_id: "A", label_seq_id: 4, auth_seq_id: 6, label_comp_id: "GLY", residue_key: "label", rmsf: 0.4 },
      { label_asym_id: "A", label_seq_id: 5, auth_seq_id: 7, label_comp_id: "HIS", residue_key: "label", rmsf: 0.5 },
      { label_asym_id: "A", label_seq_id: 8, auth_seq_id: 8, label_comp_id: "ILE", residue_key: "mapped", rmsf: 0.6 },
      { label_asym_id: "A", label_seq_id: 9, auth_seq_id: 9, label_comp_id: "LYS", residue_key: "mapped", rmsf: 0.7 },
      { label_asym_id: "A", label_seq_id: 1, label_comp_id: "ALA", rscc: 0.9 },
    ],
  );
  return entity;
}

test("should place each stored row where the page draws its residue when the file's numberings disagree", () => {
  // given -- the page draws that model's residues at 2-4 and 6-9
  const entity = gappedLabelsEntity();

  // when
  const [chain] = sequenceChains([entity], readStructure(GAPPED_LABELS_CIF));

  // then -- the label-numbered rows sit at the page's positions 2-4 and 6-7,
  // the conformer row with its residue; the mapped rows and RCSB's row stay
  assert.deepEqual([...chain.structure.observed].sort((first, second) => first - second), [2, 3, 4, 6, 7, 8, 9]);
  const rmsf = chain.tracks.find((track) => track.key === "rmsf");
  assert.deepEqual(rmsf.features.map((feature) => feature.start), [2, 3, 4, 6, 7, 8, 9]);
  assert.deepEqual(
    chain.residueData.map((row) => [row.label_comp_id, row.label_alt_id ?? "", row.label_seq_id]),
    [
      ["CYS", "", 2], ["ASP", "", 3], ["ASP", "A", 3], ["GLU", "", 4], ["GLY", "", 6],
      ["HIS", "", 7], ["ILE", "", 8], ["LYS", "", 9], ["ALA", "", 1],
    ],
  );
});

test("should keep each stored row's label number without coordinates when the names do not line up", () => {
  // given -- the file's label rows match the sequence by name at only 3 of 5
  // positions at their best shift
  const entity = gappedLabelsEntity();

  // when
  const [chain] = sequenceChains([entity], []);

  // then -- no coordinates to follow and no convincing shift by name for the
  // label rows; mapped rows and RCSB's never move
  assert.deepEqual(chain.residueData.map((row) => row.label_seq_id), [1, 2, 2, 3, 4, 5, 8, 9, 1]);
});

// One model of chain A for the sequence MACDEFG, numbered from 1 by both
// numberings, so the page lines it up one residue on (a shift of 1); its ASP
// has no author number, so the page numbers it by its label.
const SHIFTED_CIF = `data_SHIFTED
loop_
_atom_site.group_PDB
_atom_site.label_asym_id
_atom_site.auth_asym_id
_atom_site.label_entity_id
_atom_site.label_seq_id
_atom_site.auth_seq_id
_atom_site.label_comp_id
_atom_site.label_alt_id
_atom_site.type_symbol
_atom_site.label_atom_id
_atom_site.Cartn_x
_atom_site.Cartn_y
_atom_site.Cartn_z
_atom_site.pdbx_PDB_model_num
ATOM A A 1 1 1 ALA . C CA 0 0 0 1
ATOM A A 1 2 2 CYS . C CA 1 0 0 1
ATOM A A 1 3 ? ASP . C CA 2 0 0 1
ATOM A A 1 4 4 GLU . C CA 3 0 0 1
ATOM A A 1 5 5 PHE . C CA 4 0 0 1
#
`;

function shiftedEntity(rows) {
  const [entity] = polymerEntityViews(
    [{ id: "e1", label_entity_id: "1" }],
    [{ header: ">1ABC_1|Chain A", sequence: "MACDEFG" }],
    rows,
    [],
    { rmsf: { source: "computed", parameters: { members_from: "model_frames", member_count: 2 } } },
  );
  return entity;
}

test("should move the file's own rows by the page's shift and leave rows on the entry's numbering when the shift is not zero", () => {
  // given -- rows by the file's label and author numbering (ASP's with no
  // author number), PHE and GLY mapped onto the entry's numbering (the file
  // numbers its GLY 9), and two of RCSB's
  const entity = shiftedEntity([
    { label_asym_id: "A", label_seq_id: 1, label_comp_id: "MET", rscc: 0.8 },
    { label_asym_id: "A", label_seq_id: 1, auth_seq_id: 1, label_comp_id: "ALA", residue_key: "label", rmsf: 0.1 },
    { label_asym_id: "A", label_seq_id: 2, auth_seq_id: 2, label_comp_id: "CYS", residue_key: "label", rmsf: 0.2 },
    { label_asym_id: "A", label_seq_id: 3, label_comp_id: "ASP", residue_key: "label", rmsf: 0.3 },
    { label_asym_id: "A", label_seq_id: 4, auth_seq_id: 4, label_comp_id: "GLU", residue_key: "author", rmsf: 0.4 },
    { label_asym_id: "A", label_seq_id: 6, auth_seq_id: 5, label_comp_id: "PHE", residue_key: "mapped", rmsf: 0.5 },
    { label_asym_id: "A", label_seq_id: 7, auth_seq_id: 9, label_comp_id: "GLY", residue_key: "mapped", rmsf: 0.6 },
    { label_asym_id: "A", label_seq_id: 7, label_comp_id: "GLY", rscc: 0.9 },
  ]);

  // when
  const [chain] = sequenceChains([entity], readStructure(SHIFTED_CIF));

  // then -- the page draws the file's residues at 2-6, and each RMSF value
  // sits on its residue there; the mapped GLY stays at 7, not 9 + 1
  assert.deepEqual([...chain.structure.observed].sort((first, second) => first - second), [2, 3, 4, 5, 6]);
  const rmsf = chain.tracks.find((track) => track.key === "rmsf");
  assert.deepEqual(
    rmsf.features.map((feature) => feature.start),
    [2, 3, 4, 5, 6, 7],
  );
  assert.deepEqual(
    chain.residueData.map((row) => [row.label_comp_id, row.label_seq_id]),
    [["MET", 1], ["ALA", 2], ["CYS", 3], ["ASP", 4], ["GLU", 5], ["PHE", 6], ["GLY", 7], ["GLY", 7]],
  );
});

test("should show one stored value at a position when two residues land on it", () => {
  // given -- PHE 5 and GLY 5A: the page draws both at 5, shifted to 6
  const entity = shiftedEntity([
    { label_asym_id: "A", label_seq_id: 5, auth_seq_id: 5, label_comp_id: "PHE", residue_key: "label", rmsf: 0.5 },
    { label_asym_id: "A", label_seq_id: 6, auth_seq_id: 5, pdbx_pdb_ins_code: "A", label_comp_id: "GLY", residue_key: "label", rmsf: 0.9 },
  ]);

  // when
  const [chain] = sequenceChains([entity], readStructure(SHIFTED_CIF));
  const detail = detailAt(chain, 6);

  // then -- the RMSF row and the panel both give the first row's value there
  const rmsf = chain.tracks.find((track) => track.key === "rmsf");
  assert.deepEqual(
    rmsf.features.map((feature) => [feature.start, feature.title]),
    [[6, "RMSF: 0.500 Å | PHE 6 [auth 5] | Chain A"]],
  );
  const fact = detail.groups.flatMap((group) => group.facts).find((item) => item.key === "rmsf");
  assert.equal(fact?.value, "0.50 Å");
});

for (const compound of ["GLY", "PHE"]) {
  test(`should show the first stored value at a position when the first residue there has none and the second is ${compound}`, () => {
    // given -- PHE 5 with no RMSF and 5A with one, both drawn at 6
    const entity = shiftedEntity([
      { label_asym_id: "A", label_seq_id: 5, auth_seq_id: 5, label_comp_id: "PHE", residue_key: "label", b_iso: 30 },
      { label_asym_id: "A", label_seq_id: 6, auth_seq_id: 5, pdbx_pdb_ins_code: "A", label_comp_id: compound, residue_key: "label", rmsf: 0.9 },
    ]);

    // when
    const [chain] = sequenceChains([entity], readStructure(SHIFTED_CIF));
    const detail = detailAt(chain, 6);

    // then -- the RMSF row and the panel give 5A's value
    const rmsf = chain.tracks.find((track) => track.key === "rmsf");
    assert.deepEqual(
      rmsf.features.map((feature) => [feature.start, feature.title]),
      [[6, `RMSF: 0.900 Å | ${compound} 6 [auth 5A] | Chain A`]],
    );
    const fact = detail.groups.flatMap((group) => group.facts).find((item) => item.key === "rmsf");
    assert.equal(fact?.value, "0.90 Å");
  });
}

test("should fall back to the chains the entry names when a model has none", () => {
  // when
  const chains = sequenceChains(views(), []);

  // then
  assert.deepEqual(
    chains.map((chain) => chain.chainId),
    ["A", "B", "C"],
  );
  assert.ok(chains.every((chain) => chain.modelled === false));
  assert.ok(
    chains.every((chain) =>
      chain.tracks.every((track) => track.key !== "bfactor"),
    ),
  );
});

test("should carry the residue letters of the chain's own entity", () => {
  // when
  const chains = sequenceChains(views(), readStructure(CIF));

  // then
  assert.equal(chains[0].sequence, "ACDEF");
  assert.equal(chains[0].length, 5);
  assert.equal(chains[2].sequence, "GHIK");
  assert.equal(chains[2].moleculeName, "Lysozyme");
});

test("should leave an entity with no sequence and no residue count out", () => {
  // given
  const [entity] = polymerEntityViews(
    [{ id: "e1", label_entity_id: "1", description: "Unknown" }],
    [],
  );

  // when / then
  assert.equal(sequenceLength(entity), 0);
  assert.deepEqual(sequenceChains([entity], []), []);
});

test("should read the stored sequence without the file's line wrapping", () => {
  // given
  const [entity] = polymerEntityViews(
    [{ id: "e1", label_entity_id: "1" }],
    [{ header: ">1ABC_1|Chain A", sequence: "ACD\nEF\n" }],
  );

  // when / then
  assert.equal(residueLetters(entity), "ACDEF");
  assert.equal(sequenceLength(entity), 5);
});

test("should keep the ruler within the number of labels it has room for", () => {
  // when
  const fitted = rulerTicks(310);
  const zoomed = rulerTicks(310, 74);

  // then
  assert.deepEqual(fitted, [50, 100, 150, 200, 250]);
  assert.equal(zoomed[0], 5);
  assert.ok(zoomed.length > fitted.length);
  assert.ok(zoomed.every((tick) => tick < 310));
});

test("should draw no chain row: the chain is chosen above the viewer", () => {
  // given
  const [entity] = views();

  // when
  const keys = sequenceTracks(entity, null).map((track) => track.key);

  // then
  assert.ok(!keys.includes("chain"));
});

test("should draw no UniProt row: the mapping records an accession, not a range", () => {
  // given: a construct line with two numbers and a dash in it, which the row
  // used to read as the mapped range
  const [entity] = polymerEntityViews(
    [
      {
        id: "e1",
        label_entity_id: "1",
        construct: "UNP residues 24-333, C-terminal His6 tag",
        uniprot_mappings: [{ accession: "P00698", source: "sifts" }],
      },
    ],
    [{ header: ">1ABC_1|Chain A", sequence: "ACDEFGHIK" }],
  );

  // when
  const keys = sequenceTracks(entity, null).map((track) => track.key);

  // then
  assert.ok(!keys.some((key) => key.startsWith("uniprot")));
});

test("should draw stored residue metrics on the shared sequence ruler", () => {
  // given
  const [entity] = polymerEntityViews(
    [
      {
        id: "e1",
        label_entity_id: "1",
      },
    ],
    [{ header: ">1ABC_1|Chain X", sequence: "ACDE" }],
    [
      {
        label_asym_id: "A",
        label_seq_id: 2,
        label_comp_id: "CYS",
        auth_asym_id: "X",
        auth_seq_id: 12,
        rscc: 0.924,
        b_iso: 18.5,
        occupancy: 0.86,
        conformer_count: 2,
        rmsf: 0.41,
      },
      {
        label_asym_id: "A",
        auth_asym_id: "X",
        label_seq_id: 3,
        b_iso: 24.5,
        occupancy: 1,
        rscc: 0.98,
        conformer_count: 1,
        rmsf: 0.82,
      },
    ],
  );

  // when
  const tracks = sequenceTracks(entity, null);

  // then
  assert.deepEqual(
    tracks.map((track) => track.key),
    ["occupancy", "rscc", "rmsf"],
  );
  assert.equal(tracks[0].features[0].level, 0.86);
  assert.equal(tracks[1].features[0].title, "RSCC: 0.924 | CYS 2 [auth 12] | Chain X");
  assert.equal(tracks[2].features[0].level, 0.5);
});

test("should draw only the whole-residue row when a residue is split into conformer rows", () => {
  // given: residue 2 has a whole-residue row and two conformer rows, each with
  // its own occupancy; residue 3 has only a conformer row (rows stored before
  // whole-residue rows existed).
  const [entity] = polymerEntityViews(
    [{ id: "e1", label_entity_id: "1" }],
    [{ header: ">1ABC_1|Chain A", sequence: "ACDE" }],
    [
      { label_asym_id: "A", label_seq_id: 2, label_comp_id: "CYS", occupancy: 0.9, conformer_count: 2 },
      { label_asym_id: "A", label_seq_id: 2, label_comp_id: "CYS", label_alt_id: "A", occupancy: 0.6 },
      { label_asym_id: "A", label_seq_id: 2, label_comp_id: "CYS", label_alt_id: "B", occupancy: 0.3 },
      { label_asym_id: "A", label_seq_id: 3, label_comp_id: "ASP", label_alt_id: "A", occupancy: 0.5 },
    ],
  );

  // when
  const tracks = sequenceTracks(entity, null);

  // then: one feature per residue, from the whole-residue row where there is one.
  const occupancy = tracks.find((track) => track.key === "occupancy");
  assert.ok(occupancy);
  assert.deepEqual(
    occupancy.features.map((feature) => [feature.key, feature.level]),
    [
      ["occupancy2", 0.9],
      ["occupancy3", 0.5],
    ],
  );
});

test("should prefer calculated B-factor values over stored metrics", () => {
  // given
  const [entity] = polymerEntityViews(
    [
      {
        id: "e1",
        label_entity_id: "1",
      },
    ],
    [{ header: ">1ABC_1|Chain A", sequence: "ACDEF" }],
    [
      { label_asym_id: "A", label_seq_id: 1, b_iso: 70 },
      { label_asym_id: "A", label_seq_id: 2, b_iso: 90 },
    ],
  );

  // when
  const tracks = sequenceTracks(entity, readStructure(CIF)[0]);
  const bFactors = tracks.filter((track) => track.key === "bfactor");

  // then
  assert.equal(bFactors.length, 1);
  assert.equal(bFactors[0].features[0].title, "B-factor: 10.00 Å² | Residue 1 | Chain A");
});

test("should not show a stored B-factor without coordinates", () => {
  // given
  const entities = polymerEntityViews(
    [{ id: "e1", label_entity_id: "1" }],
    [{ header: ">1ABC_1|Chains A, C", sequence: "AC" }],
    [
      { label_asym_id: "A", label_seq_id: 1, b_iso: 20 },
      { label_asym_id: "C", label_seq_id: 1, b_iso: 40 },
    ],
  );

  // when
  const chains = sequenceChains(entities, []);

  // then
  assert.deepEqual(chains[0].tracks, []);
  assert.deepEqual(chains[1].tracks, []);
});

// The stored whole-residue B-factor as Dynamic PDB computes it from a model
// file, and as the archive gives it.
const COMPUTED_B = {
  b_iso: { source: "computed", definitions: { whole_residue: "weighted_mean" } },
};
const ARCHIVE_B = {
  b_iso: { source: "rcsb", definitions: { whole_residue: "owab" } },
};

function storedBEntities(sources) {
  return polymerEntityViews(
    [{ id: "e1", label_entity_id: "1" }],
    [{ header: ">1ABC_1|Chain A", sequence: "ACDEF" }],
    [
      { label_asym_id: "A", label_seq_id: 1, b_iso: 70 },
      { label_asym_id: "A", label_seq_id: 2, b_iso: 90 },
    ],
    [],
    sources,
  );
}

test("should draw the stored B-factor before the calculated one when the catalogue computed it by the same rule", () => {
  // given -- an ensemble's stored rows, pooled over its members by the
  // occupancy-weighted rule the browser also computes by
  const [entity] = storedBEntities(COMPUTED_B);

  // when
  const tracks = sequenceTracks(entity, readStructure(CIF)[0]);
  const bFactors = tracks.filter((track) => track.key === "bfactor");

  // then -- one B-factor row, where the metric rows start: the stored values
  // where there are some, the coordinates' (residue 4's 30) elsewhere
  assert.equal(bFactors.length, 1);
  assert.deepEqual(
    bFactors[0].features.map((feature) => feature.title),
    [
      "B-factor: 70.00 Å² | Residue 1 | Chain A",
      "B-factor: 90.00 Å² | Residue 2 | Chain A",
      "B-factor: 30.00 Å² | Residue 4 | Chain A",
    ],
  );
  assert.deepEqual(
    tracks.map((track) => track.key),
    ["secondary", "unobserved", "bfactor"],
  );
});

test("should draw the stored B-factor without coordinates when the catalogue computed it by the same rule", () => {
  // given
  const [entity] = storedBEntities(COMPUTED_B);

  // when
  const tracks = sequenceTracks(entity, null);

  // then
  assert.deepEqual(
    tracks.map((track) => track.key),
    ["bfactor"],
  );
});

test("should keep the calculated B-factor when the stored one is the archive's", () => {
  // given -- RCSB's OWAB is another rule than the board's
  const [entity] = storedBEntities(ARCHIVE_B);

  // when
  const tracks = sequenceTracks(entity, readStructure(CIF)[0]);
  const bFactors = tracks.filter((track) => track.key === "bfactor");

  // then
  assert.equal(entity.bFactorFromStoredRows, false);
  assert.equal(bFactors.length, 1);
  assert.equal(bFactors[0].features[0].title, "B-factor: 10.00 Å² | Residue 1 | Chain A");
  assert.deepEqual(sequenceTracks(entity, null), []);
});

test("should take the stored B-factor first only when it is computed as the weighted mean", () => {
  // given
  const cases = [
    { sources: undefined, want: false },
    { sources: {}, want: false },
    { sources: COMPUTED_B, want: true },
    { sources: ARCHIVE_B, want: false },
    {
      sources: { b_iso: { source: "computed", definitions: { conformer: "weighted_mean" } } },
      want: false,
    },
    {
      sources: { b_iso: { source: "depositor", definitions: { whole_residue: "weighted_mean" } } },
      want: false,
    },
  ];

  for (const { sources, want } of cases) {
    // when
    const got = storedBFactorIsWeightedMean(sources);

    // then
    assert.equal(got, want, JSON.stringify(sources));
  }
});

test("should carry the stored-first choice onto each chain", () => {
  // given
  const entities = storedBEntities(COMPUTED_B);

  // when
  const chains = sequenceChains(entities, readStructure(CIF));

  // then
  assert.ok(chains.length > 0);
  for (const chain of chains) {
    assert.equal(chain.bFactorFromStoredRows, true);
  }
});

// One chain of eight residues, written twice: this model, and another that
// puts residue 4 well off, splits residue 2 into two conformers, and leaves
// residue 8 out altogether. A zig-zag rather than a straight run, so the
// superposition is properly determined and cannot absorb the difference.
function chainCif(rows) {
  return `data_CMP
loop_
_atom_site.group_PDB
_atom_site.label_asym_id
_atom_site.auth_asym_id
_atom_site.label_entity_id
_atom_site.label_seq_id
_atom_site.auth_seq_id
_atom_site.label_comp_id
_atom_site.label_atom_id
_atom_site.label_alt_id
_atom_site.Cartn_x
_atom_site.Cartn_y
_atom_site.Cartn_z
${rows}
#
`;
}

const NAMES = ["ALA", "CYS", "ASP", "GLU", "PHE", "GLY", "HIS", "ILE"];
const SPOTS = [
  [0, 0, 0],
  [3.8, 1.4, 0.5],
  [7.6, 0, 1.1],
  [11.4, 1.4, 0.2],
  [15.2, 0, 0.9],
  [19, 1.4, 0],
  [22.8, 0, 0.7],
  [26.6, 1.4, 0.3],
];

function atom(index, [x, y, z], alt = ".") {
  return `ATOM A A 1 ${index + 1} ${index + 1} ${NAMES[index]} CA ${alt} ${x} ${y} ${z}`;
}

const MINE = chainCif(SPOTS.map((spot, index) => atom(index, spot)).join("\n"));

const THEIRS = chainCif(
  [
    ...SPOTS.slice(0, 7).map((spot, index) =>
      atom(index, index === 3 ? [spot[0], spot[1], spot[2] + 1.5] : spot),
    ),
    // Residue 2 again, in a second conformation a tenth of an angstrom away.
    atom(1, [SPOTS[1][0] + 0.1, SPOTS[1][1], SPOTS[1][2]], "B"),
  ].join("\n"),
);

function oneEntity() {
  return polymerEntityViews(
    [{ id: "e1", label_entity_id: "1", description: "Thing" }],
    [{ header: ">1XYZ_1|Chain A|Thing", sequence: "ACDEFGHI" }],
  );
}

for (const [which, when, first, expected] of [
  ["first", "", { b_iso: 30 }, "30.0"],
  ["second", " and the first has none", { rmsf: 0.4 }, "50.0"],
]) {
  test(`should show the ${which} residue's stored B-factor at a position when two residues land on it${when}`, () => {
    // given -- PHE 5 and GLY 5A, both drawn at 6, with B-factors the catalogue
    // computed by the page's rule
    const [entity] = polymerEntityViews(
      [{ id: "e1", label_entity_id: "1" }],
      [{ header: ">1ABC_1|Chain A", sequence: "MACDEFG" }],
      [
        { label_asym_id: "A", label_seq_id: 5, auth_seq_id: 5, label_comp_id: "PHE", residue_key: "label", ...first },
        { label_asym_id: "A", label_seq_id: 6, auth_seq_id: 5, pdbx_pdb_ins_code: "A", label_comp_id: "GLY", residue_key: "label", b_iso: 50 },
      ],
      [],
      COMPUTED_B,
    );

    // when
    const [chain] = sequenceChains([entity], readStructure(SHIFTED_CIF));
    const detail = detailAt(chain, 6);

    // then -- the B-factor row and the panel give the same row's value there
    const bFactor = chain.tracks.find((track) => track.key === "bfactor");
    const atSix = bFactor.features.filter((feature) => feature.start === 6);
    assert.equal(atSix.length, 1);
    assert.match(atSix[0].title, new RegExp(`^B-factor: ${expected}0 Å²`));
    const fact = detail.groups.flatMap((group) => group.facts).find((item) => item.key === "b_iso");
    assert.equal(fact?.value, `${expected} Å²`);
  });
}

test("should draw the comparison rows from the other models' own coordinates", () => {
  // when
  const [chain] = sequenceChains(oneEntity(), readStructure(MINE), [
    { modelId: "m2", title: "qFit model", chains: readStructure(THEIRS) },
  ]);
  const track = (key) => chain.tracks.find((row) => row.key === key);

  // then -- one fit, on the alpha carbons the two agree about
  assert.equal(chain.agreement.fitted.length, 1);
  assert.ok(chain.agreement.fitted[0].matched >= 3);

  // the residue the other model moves is the worst on the chain, and the
  // chart -- not a row in the viewer -- is where that is drawn
  assert.equal(chain.agreement.worst.seq, 4);
  assert.ok(chain.agreement.worst.value > 1);
  assert.equal(track("departure"), undefined);
  assert.equal(track("spread"), undefined);

  // alternate conformations do not get separate rows in the sequence view
  assert.equal(track("alternates"), undefined);
  assert.deepEqual(
    chain.tracks.filter((row) => row.key.startsWith("alt:")),
    [],
  );
});

test("should draw no comparison rows when there is nothing to compare with", () => {
  // when
  const [chain] = sequenceChains(oneEntity(), readStructure(MINE));

  // then
  assert.equal(chain.agreement, null);
  assert.equal(
    chain.tracks.find((row) => row.key === "departure"),
    undefined,
  );
});

test("should keep alternate conformations off the board", () => {
  // given -- residue 3 of a six-residue chain, written as conformers A and B
  const { shiftResidues } = require("../src/lib/structure-tracks.ts");
  const cif = `data_SPLIT
loop_
_atom_site.group_PDB
_atom_site.label_asym_id
_atom_site.auth_asym_id
_atom_site.label_entity_id
_atom_site.label_seq_id
_atom_site.auth_seq_id
_atom_site.label_comp_id
_atom_site.label_alt_id
_atom_site.occupancy
ATOM A A 1 1 7 MET . 1.00
ATOM A A 1 3 9 ILE A 0.60
ATOM A A 1 3 9 ILE B 0.40
ATOM A A 1 6 12 VAL . 1.00
#
`;
  const entity = {
    key: "e1",
    entityId: "1",
    name: "Test",
    chains: ["A"],
    residues: 6,
    sequence: "MKIGLV",
    sequenceArtifactId: null,
    organisms: [],
    construct: null,
    mutations: null,
    mutationsText: null,
    uniprotMappings: [],
    residueData: [],
  };
  const structure = shiftResidues(readStructure(cif)[0], -6);

  // when
  const tracks = sequenceTracks(entity, structure);

  // then -- a row of its own was tried and dropped: RCSB's own annotations
  // viewer has no such track either, and one dot per split residue says less
  // than the inspector does with the conformers and their occupancies
  assert.equal(
    tracks.some((track) => track.key === "conformations"),
    false,
  );
  // but the coordinates are still read for them, which is what the inspector
  // draws on
  assert.equal(structure.conformerCount.get(3), 2);
});

// A model file that writes out only the part of the chain it modelled and
// numbers it from 1, as qFit's output for 4GS3 does: its residues 1 to 8 are
// the entry's 3 to 10. Rows read from such a file keep the file's numbering.
const PART_SEQUENCE = "GSACDEFGHI";

function partCif() {
  const rows = NAMES.map(
    (name, index) =>
      `ATOM A A 1 ${index + 1} ${index + 3} ${name} CA . 1.0 ${10 + index}.0 ${SPOTS[index].join(" ")}`,
  );
  return `data_PART
loop_
_atom_site.group_PDB
_atom_site.label_asym_id
_atom_site.auth_asym_id
_atom_site.label_entity_id
_atom_site.label_seq_id
_atom_site.auth_seq_id
_atom_site.label_comp_id
_atom_site.label_atom_id
_atom_site.label_alt_id
_atom_site.occupancy
_atom_site.B_iso_or_equiv
_atom_site.Cartn_x
_atom_site.Cartn_y
_atom_site.Cartn_z
${rows.join("\n")}
#
`;
}

/** Stored rows for the file's residues 1 to 7 (none for its 8th), numbered
 *  from `first` in the numbering `residueKey` names (the file's own label
 *  numbering unless given), with the file's author numbers (3 to 9) as the
 *  API gives them, and the B-factor computed by the board's own rule. */
function partEntities(first, residueKey = "label") {
  return polymerEntityViews(
    [{ id: "e1", label_entity_id: "1" }],
    [{ header: ">4GS3_1|Chain A", sequence: PART_SEQUENCE }],
    NAMES.slice(0, 7).map((name, index) => ({
      label_asym_id: "A",
      label_seq_id: first + index,
      label_comp_id: name,
      auth_seq_id: index + 3,
      residue_key: residueKey,
      b_iso: 70 + index,
    })),
    [],
    COMPUTED_B,
  );
}

test("should draw a file's stored B-factors at the entry's residues when the file numbers only the part it modelled", () => {
  // given -- rows in the file's numbering, 1 to 7
  const entities = partEntities(1);

  // when
  const [chain] = sequenceChains(entities, readStructure(partCif()));
  const bFactors = chain.tracks.filter((track) => track.key === "bfactor");

  // then -- the file's residue 1 is the entry's 3, for the coordinates and the
  // stored rows alike; the file's 8th residue has no stored row, so the
  // coordinates' 17 stands at the entry's 10
  assert.equal(bFactors.length, 1);
  assert.deepEqual(
    bFactors[0].features.map((feature) => feature.title),
    [
      "B-factor: 70.00 Å² | Residue 3 | Chain A",
      "B-factor: 71.00 Å² | Residue 4 | Chain A",
      "B-factor: 72.00 Å² | Residue 5 | Chain A",
      "B-factor: 73.00 Å² | Residue 6 | Chain A",
      "B-factor: 74.00 Å² | Residue 7 | Chain A",
      "B-factor: 75.00 Å² | Residue 8 | Chain A",
      "B-factor: 76.00 Å² | Residue 9 | Chain A",
      "B-factor: 17.00 Å² | Residue 10 | Chain A",
    ],
  );
  // and the residue panel reads the same rows at the same residues
  assert.deepEqual(
    chain.residueData.map((row) => [row.label_seq_id, row.label_comp_id]),
    [[3, "ALA"], [4, "CYS"], [5, "ASP"], [6, "GLU"], [7, "PHE"], [8, "GLY"], [9, "HIS"]],
  );
});

test("should draw a file's stored B-factors at the entry's residues without coordinates", () => {
  // given
  const entities = partEntities(1);

  // when
  const [chain] = sequenceChains(entities, []);
  const bFactors = chain.tracks.filter((track) => track.key === "bfactor");

  // then -- each title also gives the file's author number
  assert.equal(bFactors.length, 1);
  assert.deepEqual(
    bFactors[0].features.map((feature) => feature.title),
    [
      "B-factor: 70.00 Å² | ALA 3 [auth 3] | Chain A",
      "B-factor: 71.00 Å² | CYS 4 [auth 4] | Chain A",
      "B-factor: 72.00 Å² | ASP 5 [auth 5] | Chain A",
      "B-factor: 73.00 Å² | GLU 6 [auth 6] | Chain A",
      "B-factor: 74.00 Å² | PHE 7 [auth 7] | Chain A",
      "B-factor: 75.00 Å² | GLY 8 [auth 8] | Chain A",
      "B-factor: 76.00 Å² | HIS 9 [auth 9] | Chain A",
    ],
  );
});

test("should leave stored rows in the entry's numbering where they are", () => {
  // given -- the same rows, already numbered as the entry numbers them
  const entities = partEntities(3);

  // when
  const [chain] = sequenceChains(entities, []);

  // then
  assert.deepEqual(
    chain.residueData.map((row) => row.label_seq_id),
    [3, 4, 5, 6, 7, 8, 9],
  );
});

test("should leave rows mapped through the deposited mmCIF where they are", () => {
  // given -- the mapping numbered them as the entry does, whatever their
  // names would line up with
  const entities = partEntities(1, "mapped");

  // when
  const [chain] = sequenceChains(entities, []);

  // then
  assert.deepEqual(
    chain.residueData.map((row) => row.label_seq_id),
    [1, 2, 3, 4, 5, 6, 7],
  );
});

test("should leave a revision's own row where it is when its name fits one other residue of the sequence", () => {
  // given -- one row the revision holds itself (no residue_key): a variant
  // TRP at 5, where the entry's sequence has ALA, and the sequence's only TRP
  // at 21. By its name alone, the row would line up at 21, 1 of 1.
  const [entity] = polymerEntityViews(
    [{ id: "e1", label_entity_id: "1" }],
    [{ header: ">1VAR_1|Chain A", sequence: "ACDEAGHIKLMNPQRSTVYAWF" }],
    [{ label_asym_id: "A", label_seq_id: 5, label_comp_id: "TRP", b_iso: 42 }],
  );

  // when
  const [chain] = sequenceChains([entity], []);

  // then
  assert.deepEqual(
    chain.residueData.map((row) => [row.label_seq_id, row.label_comp_id]),
    [[5, "TRP"]],
  );
});

test("should refuse a row numbering it does not know", () => {
  // given
  const entities = partEntities(1, "sequence");

  // when / then
  assert.throws(() => sequenceChains(entities, []), /unknown residue_key: sequence/);
});

test("should move a file's own-numbered rows by their names and leave its mapped rows without coordinates", () => {
  // given -- one file's rows: three mapped onto the entry (3 to 5) and four in
  // the file's own numbering (4 to 7, the entry's 6 to 9)
  const [entity] = polymerEntityViews(
    [{ id: "e1", label_entity_id: "1" }],
    [{ header: ">4GS3_1|Chain A", sequence: PART_SEQUENCE }],
    [
      ...NAMES.slice(0, 3).map((name, index) => ({
        label_asym_id: "A",
        label_seq_id: 3 + index,
        label_comp_id: name,
        residue_key: "mapped",
        b_iso: 70 + index,
      })),
      ...NAMES.slice(3, 7).map((name, index) => ({
        label_asym_id: "A",
        label_seq_id: 4 + index,
        label_comp_id: name,
        residue_key: "label",
        b_iso: 73 + index,
      })),
    ],
    [],
    COMPUTED_B,
  );

  // when
  const [chain] = sequenceChains([entity], []);

  // then -- the mapped rows stay; the others move by the shift their own names
  // give, so every row sits at its residue
  assert.deepEqual(
    chain.residueData.map((row) => [row.label_seq_id, row.label_comp_id]),
    [[3, "ALA"], [4, "CYS"], [5, "ASP"], [6, "GLU"], [7, "PHE"], [8, "GLY"], [9, "HIS"]],
  );
});
