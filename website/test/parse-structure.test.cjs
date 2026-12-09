require("./register.cjs");

const test = require("node:test");
const assert = require("node:assert/strict");

const {
  parseStructureFacts,
  detectStructureFormat,
} = require("@/lib/parse/structure");
const { parseRunLog, looksLikeRunLog } = require("@/lib/parse/runLog");

// Column positions are the whole game in the PDB format, so the fixture is
// built from field widths rather than typed by eye.
function atomLine({
  record = "ATOM  ",
  serial = 1,
  name = " N  ",
  resName = "MET",
  altLoc = " ",
  chain = "A",
  resSeq = 1,
  element = "N",
}) {
  return (
    record +
    String(serial).padStart(5) +
    " " +
    name.padEnd(4) +
    altLoc +
    resName.padStart(3) +
    " " +
    chain +
    String(resSeq).padStart(4) +
    " " +
    "   " +
    "  20.154" +
    "  29.699" +
    "   5.276" +
    "  1.00" +
    " 49.05" +
    " ".repeat(10) +
    element.padStart(2)
  );
}

const PDB = [
  "HEADER    HYDROLASE                               01-JUN-16   5GY3",
  "EXPDTA    X-RAY DIFFRACTION",
  "SOURCE   2 ORGANISM_SCIENTIFIC: KLEBSIELLA PNEUMONIAE;",
  "AUTHOR    A.ATTIGANI,S.P.LI,",
  "AUTHOR   2 L.F.SUN,J.VAN DER BERG",
  "REMARK 200  RESOLUTION RANGE HIGH      (A) : 1.770",
  "REMARK   3  REFINEMENT.",
  "REMARK   3   PROGRAM     : PHENIX (1.21.2_5108)",
  "REMARK   3   R VALUE            (WORKING SET) : 0.163",
  "REMARK   3   FREE R VALUE                     : 0.195",
  "REMARK   3   BIN R VALUE       (WORKING SET) : 0.234",
  "REMARK   3   BIN FREE R VALUE                : 0.279",
  "REMARK   3   RESOLUTION RANGE HIGH (ANGSTROMS) : 1.77",
  "CRYST1   45.120   67.330   98.410  90.00  90.00  90.00 P 21 21 21    4",
  atomLine({ serial: 1, resSeq: 1, chain: "A", altLoc: "B" }),
  atomLine({
    serial: 2,
    name: " CA ",
    resSeq: 1,
    chain: "A",
    element: "C",
    altLoc: "A",
  }),
  atomLine({ serial: 3, name: " N  ", resSeq: 2, chain: "A" }),
  atomLine({ serial: 4, name: " H  ", resSeq: 2, chain: "A", element: "H" }),
  atomLine({
    record: "HETATM",
    serial: 5,
    name: " C1 ",
    resName: "NAG",
    chain: "A",
    resSeq: 401,
    element: "C",
  }),
  atomLine({
    record: "HETATM",
    serial: 6,
    name: " O  ",
    resName: "HOH",
    chain: "A",
    resSeq: 501,
    element: "O",
  }),
  "END",
].join("\n");

test("pdb header yields program, metrics and composition", () => {
  const facts = parseStructureFacts(PDB, "pdb");

  assert.deepEqual(facts.program, { name: "PHENIX", version: "1.21.2_5108" });
  assert.equal(facts.metrics.r_work, 0.163);
  assert.equal(facts.metrics.r_free, 0.195);
  assert.equal(facts.metadata.resolution, 1.77);
  assert.equal(facts.metadata.space_group, "P 21 21 21");
  // Mapped onto the value the record stores, not the one the header shouts.
  assert.equal(facts.metadata.method, "X-ray crystallography");
  assert.equal(facts.pdbId, "5GY3");
  // Four heavy atoms: hydrogen and water are excluded, the sugar is not.
  assert.equal(facts.metadata.atom_count, 4);
  assert.equal(facts.metadata.modeled_residues, 2);
  assert.equal(facts.metadata.unique_protein_chains, 1);
  assert.equal(facts.metadata.altloc_fraction, 0.5);
  assert.deepEqual(facts.metadata.ligands, ["NAG"]);
  // Shouted `A.ATTIGANI` becomes the `Surname, I.N.` form the pages display,
  // and a continuation line continues the same comma-separated list.
  assert.deepEqual(facts.authors, [
    "Attigani, A.",
    "Li, S.P.",
    "Sun, L.F.",
    "Van Der Berg, J.",
  ]);
});

const MMCIF = [
  "data_5GY3",
  "#",
  "_exptl.method            'X-RAY DIFFRACTION'",
  "_symmetry.space_group_name_H-M   'P 21 21 21'",
  "_refine.ls_d_res_high            1.7700",
  "_refine.ls_R_factor_R_work       0.1630",
  "_refine.ls_R_factor_R_free       0.1950",
  "_entity_src_gen.pdbx_gene_src_scientific_name   'Klebsiella pneumoniae'",
  "#",
  "loop_",
  "_audit_author.name",
  "_audit_author.pdbx_ordinal",
  "'Attigani, A.'  1",
  "'Li, S.P.'      2",
  "#",
  "loop_",
  "_software.name",
  "_software.version",
  "_software.classification",
  "XDS        .        'data reduction'",
  "PHENIX     1.21.2   refinement",
  "#",
  "loop_",
  "_atom_site.group_PDB",
  "_atom_site.id",
  "_atom_site.type_symbol",
  "_atom_site.label_comp_id",
  "_atom_site.auth_asym_id",
  "_atom_site.auth_seq_id",
  "_atom_site.label_alt_id",
  "ATOM   1 N MET A 1 B",
  "ATOM   2 C MET A 1 A",
  "ATOM   3 N ALA A 2 .",
  "HETATM 4 C NAG A 401 .",
  "HETATM 5 O HOH A 501 .",
  "#",
].join("\n");

// A polymer written only as HETATM (an all-MSE chain): MSE 1 with letters A and B, MSE 2 without.
const HETATM_POLYMER_PDB = [
  "SEQRES   1 A    2  MSE MSE",
  atomLine({ record: "HETATM", serial: 1, name: " SE ", resName: "MSE", altLoc: "A", resSeq: 1, element: "SE" }),
  atomLine({ record: "HETATM", serial: 2, name: " SE ", resName: "MSE", altLoc: "B", resSeq: 1, element: "SE" }),
  atomLine({ record: "HETATM", serial: 3, name: " SE ", resName: "MSE", resSeq: 2, element: "SE" }),
  "TER       4      MSE A   2",
  "END",
].join("\n");

const HETATM_POLYMER_MMCIF = [
  "data_TEST",
  "loop_",
  "_atom_site.group_PDB",
  "_atom_site.id",
  "_atom_site.type_symbol",
  "_atom_site.label_atom_id",
  "_atom_site.label_alt_id",
  "_atom_site.label_comp_id",
  "_atom_site.label_asym_id",
  "_atom_site.label_entity_id",
  "_atom_site.label_seq_id",
  "_atom_site.pdbx_PDB_ins_code",
  "_atom_site.occupancy",
  "_atom_site.auth_seq_id",
  "_atom_site.auth_asym_id",
  "_atom_site.pdbx_PDB_model_num",
  "HETATM 1 SE SE A MSE A 1 1 ? 0.50 1 A 1",
  "HETATM 2 SE SE B MSE A 1 1 ? 0.50 1 A 1",
  "HETATM 3 SE SE . MSE A 1 2 ? 1.00 2 A 1",
  "#",
].join("\n");

for (const [format, text] of [
  ["pdb", HETATM_POLYMER_PDB],
  ["mmcif", HETATM_POLYMER_MMCIF],
]) {
  test(`should_report_altloc_fraction_when_a_${format}_polymer_is_written_only_as_hetatm`, () => {
    // when
    const facts = parseStructureFacts(text, format);

    // then: no ATOM-record residues, but two polymer residues, one with two conformers (as lib/cif).
    assert.equal(facts.metadata.modeled_residues, undefined);
    assert.equal(facts.metadata.altloc_fraction, 0.5);
  });
}

test("should_report_no_altloc_fraction_when_a_file_has_no_polymer_residues", () => {
  // given: a heme and nothing else, in both formats.
  const pdb = [atomLine({ record: "HETATM", serial: 1, name: "FE  ", resName: "HEM", resSeq: 101, element: "FE" }), "END"].join("\n");
  const mmcif = HETATM_POLYMER_MMCIF.split("\n")
    .filter((line) => !line.startsWith("HETATM"))
    .concat(["HETATM 1 FE FE . HEM A 2 . ? 1.00 101 A 1", "#"])
    .join("\n");

  // when
  const pdbFacts = parseStructureFacts(pdb, "pdb");
  const mmcifFacts = parseStructureFacts(mmcif, "mmcif");

  // then
  assert.equal(pdbFacts.metadata.altloc_fraction, undefined);
  assert.equal(mmcifFacts.metadata.altloc_fraction, undefined);
});

test("mmcif picks the refinement software, not the first one listed", () => {
  const facts = parseStructureFacts(MMCIF, "mmcif");

  assert.deepEqual(facts.program, { name: "PHENIX", version: "1.21.2" });
  assert.equal(facts.metrics.r_work, 0.163);
  assert.equal(facts.metrics.r_free, 0.195);
  assert.equal(facts.metadata.resolution, 1.77);
  assert.equal(facts.metadata.space_group, "P 21 21 21");
  assert.equal(facts.metadata.atom_count, 4);
  assert.equal(facts.metadata.modeled_residues, 2);
  assert.equal(facts.metadata.unique_protein_chains, 1);
  assert.equal(facts.metadata.altloc_fraction, 0.5);
  assert.deepEqual(facts.metadata.ligands, ["NAG"]);
  // mmCIF already stores the display form, so it is taken verbatim.
  assert.deepEqual(facts.authors, ["Attigani, A.", "Li, S.P."]);
});

test("the phenix build tag is not mistaken for the version", () => {
  // Real re-refined output: phenix states its release and an unknown build.
  const header = [
    "REMARK   3 REFINEMENT.",
    "REMARK   3   PROGRAM     : PHENIX (2.0_5824: ???)",
    // The developers of phenix, not the depositors. Only a first-column
    // AUTHOR record names those, and these files carry none.
    "REMARK   3   AUTHORS     : Adams,Afonine,Bunkoczi,Burnley,Chen,",
    "REMARK   3               : Sauter,Sobolev,Storoni,Terwilliger,Zwart",
    "REMARK   3   R VALUE            (WORKING SET) : 0.1767",
  ].join("\n");

  const facts = parseStructureFacts(header, "pdb");

  assert.deepEqual(facts.program, { name: "PHENIX", version: "2.0_5824" });
  assert.deepEqual(facts.authors, []);
});

test("format is taken from the extension", () => {
  assert.equal(detectStructureFormat("refine_001.pdb"), "pdb");
  assert.equal(detectStructureFormat("5gy3.cif"), "mmcif");
  assert.equal(detectStructureFormat("data.mtz"), null);
});

const PHENIX_EFF = [
  "phenix.refine 1.21.2",
  "refinement {",
  "  input {",
  "    pdb {",
  '      file_name = "/home/xtal/5gy3/start.pdb"',
  "    }",
  "    xray_data {",
  '      file_name = "/home/xtal/5gy3/5gy3_sf.mtz"',
  "    }",
  "  }",
  "  output {",
  '    prefix = "refine"',
  "    serial = 1",
  "  }",
  "}",
].join("\n");

test("phenix parameters give inputs and a derived output stem", () => {
  const facts = parseRunLog(PHENIX_EFF);

  assert.ok(facts);
  assert.equal(facts.program.name, "phenix.refine");
  assert.equal(facts.program.version, "1.21.2");
  assert.deepEqual(facts.inputs.sort(), ["5gy3_sf.mtz", "start.pdb"]);
  assert.ok(facts.outputs.includes("refine_001.pdb"));
});

const REFMAC_LOG = [
 " ###  Refmac_5.8.0258  ###",
  " XYZIN  /data/5gy3/start.pdb",
  " HKLIN  /data/5gy3/5gy3_sf.mtz",
  " XYZOUT /data/5gy3/refmac_out.pdb",
  " HKLOUT /data/5gy3/refmac_out.mtz",
].join("\n");

test("refmac logical names become inputs and outputs", () => {
  const facts = parseRunLog(REFMAC_LOG);

  assert.ok(facts);
  assert.equal(facts.program.name, "refmac5");
  assert.equal(facts.program.version, "5.8.0258");
  assert.deepEqual(facts.inputs.sort(), ["5gy3_sf.mtz", "start.pdb"]);
  assert.deepEqual(facts.outputs.sort(), ["refmac_out.mtz", "refmac_out.pdb"]);
});

test("a log naming no files is treated as no log at all", () => {
  assert.equal(parseRunLog("phenix.refine 1.21.2 finished normally"), null);
  assert.equal(parseRunLog("nothing recognisable here"), null);
  assert.equal(looksLikeRunLog("refine_001.log"), true);
  assert.equal(looksLikeRunLog("model.pdb"), false);
});

const { missingExpectedInputs } = require("@/lib/../app/components/entry-form/helpers");
const { buildDraftGraph } = require("@/lib/../app/components/entry-form/draftLineage");

const program = (patch) => ({
  id: "p1",
  name: "phenix.refine",
  version: "1.21.2",
  description: "",
  inputFileIds: [],
  outputFileIds: [],
  expectedInputs: [],
  origin: "manual",
  ...patch,
});

const file = (patch) => ({
  id: "f1",
  source: "upload",
  name: "refine_001.pdb",
  size: 10,
  type: "pdb",
  level: "L2",
  authors: "",
  url: "s3://x",
  progress: 1,
  uploadStatus: "uploaded",
  uploadError: null,
  ...patch,
});

test("declared inputs nobody uploaded are reported once, with their source", () => {
  const missing = missingExpectedInputs([
    program({
      expectedInputs: [
        { id: "e1", name: "5gy3_free.mtz", source: "refine_001.eff" },
      ],
    }),
    program({ id: "p2", name: "qFit" }),
  ]);

  assert.deepEqual(missing, [
    {
      program: "phenix.refine",
      name: "5gy3_free.mtz",
      source: "refine_001.eff",
    },
  ]);
});

test("draft graph places placeholders in the chain and strays in the tray", () => {
  const model = file({ id: "model-1" });
  const map = file({ id: "map-1", name: "map.mtz", type: "mtz", level: "L1" });
  const stray = file({ id: "stray-1", name: "notes.txt", type: "unknown", level: "L0" });

  const graph = buildDraftGraph({
    id: "m",
    name: "",
    description: "",
    thumbFileId: "t",
    thumbFile: null,
    thumbPreview: null,
    thumbUrl: null,
    thumbProgress: 0,
    thumbUploadStatus: "idle",
    thumbUploadError: null,
    files: [model, map, stray],
    metrics: [],
    programs: [
      program({
        inputFileIds: ["map-1"],
        outputFileIds: ["model-1"],
        expectedInputs: [
          { id: "e1", name: "5gy3_free.mtz", source: "refine_001.eff" },
        ],
      }),
    ],
  });

  const kinds = graph.lineage.nodes.map((node) => [node.name, node.kind, node.generation]);
  assert.deepEqual(kinds, [
    ["5gy3_free.mtz", "expected", 0],
    ["map.mtz", "artifact", 0],
    ["phenix.refine", "run", 1],
    ["refine_001.pdb", "artifact", 2],
  ]);
  assert.deepEqual(
    graph.unlinkedFiles.map((f) => f.name),
    ["notes.txt"],
  );
});

const { collapseWideRows, MAX_ROW_NODES } = require("@/lib/lineage");

test("a wide fan-out collapses into one counted node", () => {
  const run = {
    id: "run", kind: "run", name: "qFit", version: "4.0.0", level: null,
    typeLabel: null, entity: null, generation: 0, onPath: true, current: false,
  };
  const outputs = Array.from({ length: 12 }, (_, i) => ({
    id: `out-${i}`, kind: "artifact", name: `member_${i}.pdb`, version: null,
    level: "L2", typeLabel: "model", entity: null, generation: 1,
    // Only the first is the model this deposit is about.
    onPath: i === 0, current: i === 0,
  }));

  const collapsed = collapseWideRows({
    nodes: [run, ...outputs],
    edges: outputs.map((o) => ({ id: `run->${o.id}`, source: "run", target: o.id, onPath: o.onPath })),
    runCount: 1,
  });

  const row = collapsed.nodes.filter((n) => n.generation === 1);
  assert.equal(row.length, MAX_ROW_NODES);
  // The chain's own model survives; the rest become a count.
  assert.ok(row.some((n) => n.current));
  const overflow = row.find((n) => n.kind === "overflow");
  assert.equal(overflow.hiddenCount, 12 - (MAX_ROW_NODES - 1));
  // The run still visibly produces something rather than trailing into nothing.
  assert.ok(collapsed.edges.some((e) => e.target === overflow.id));
  assert.equal(collapsed.edges.length, MAX_ROW_NODES);
});

test("a row that already fits is left alone", () => {
  const lineage = {
    nodes: [
      { id: "a", kind: "artifact", name: "a", version: null, level: "L1", typeLabel: "data", entity: null, generation: 0, onPath: true, current: false },
      { id: "b", kind: "artifact", name: "b", version: null, level: "L1", typeLabel: "data", entity: null, generation: 0, onPath: true, current: false },
    ],
    edges: [],
    runCount: 0,
  };
  assert.equal(collapseWideRows(lineage), lineage);
});

// The review flags as "list:id", without their reasons.
const reviewed = (facts) => facts.needsReview.map((item) => `${item.list}:${item.id}`);

// Rows are taken from archive entry 3CLN (calmodulin, four calcium ions).
const MMCIF_WITH_CALCIUM = (metalcRows) =>
  [
    "data_3CLN",
    "#",
    ...(metalcRows
      ? [
          "loop_",
          "_struct_conn.id",
          "_struct_conn.conn_type_id",
          "_struct_conn.ptnr1_label_comp_id",
          "_struct_conn.ptnr2_label_comp_id",
          "metalc1 metalc ASP CA",
          "metalc2 metalc CA HOH",
          "#",
        ]
      : []),
    "loop_",
    "_atom_site.group_PDB",
    "_atom_site.type_symbol",
    "_atom_site.label_comp_id",
    "_atom_site.auth_asym_id",
    "_atom_site.auth_seq_id",
    "_atom_site.label_alt_id",
    "ATOM   N ASP A 20 .",
    "HETATM CA CA A 149 .",
    "HETATM ZN ZN A 150 .",
    "HETATM S SO4 A 151 .",
    "HETATM O HOH A 501 .",
    "#",
  ].join("\n");

test("a metal with a metalc row is kept as a cofactor and nothing is dropped but water", () => {
  const facts = parseStructureFacts(MMCIF_WITH_CALCIUM(true), "mmcif");

  assert.deepEqual(facts.metadata.cofactors, ["CA"]);
  // The zinc has no metalc row in a file that has some: kept, flagged. The
  // sulfate is on the draft solvent list, which is not approved: kept, flagged.
  assert.deepEqual(facts.metadata.ligands, ["SO4", "ZN"]);
  assert.deepEqual(reviewed(facts), ["ligands:SO4", "ligands:ZN"]);
});

// Two depositor flags that both match ATP at B 101; the first in the file decides.
const MMCIF_WITH_TWO_FLAGS = (flags) =>
  [
    "data_X",
    "loop_",
    "_entity.id",
    "_entity.type",
    "1 polymer",
    "2 non-polymer",
    "#",
    "loop_",
    "_pdbx_entity_instance_feature.comp_id",
    "_pdbx_entity_instance_feature.asym_id",
    "_pdbx_entity_instance_feature.auth_seq_num",
    "_pdbx_entity_instance_feature.feature_type",
    ...flags,
    "#",
    "loop_",
    "_atom_site.group_PDB",
    "_atom_site.type_symbol",
    "_atom_site.label_atom_id",
    "_atom_site.label_comp_id",
    "_atom_site.label_asym_id",
    "_atom_site.label_entity_id",
    "_atom_site.auth_seq_id",
    "HETATM P PG ATP B 2 101",
    "HETATM P PB ATP B 2 101",
    "#",
  ].join("\n");

test("should_exclude_ATP_when_the_flag_for_every_ATP_comes_first", () => {
  // given
  const text = MMCIF_WITH_TWO_FLAGS(["ATP ? ? 'NO FUNCTIONAL ROLE'", "ATP B 101 'SUBJECT OF INVESTIGATION'"]);

  // when
  const facts = parseStructureFacts(text, "mmcif");

  // then
  assert.deepEqual(Object.keys(facts.compoundSources.ligands), []);
  assert.equal(facts.compoundSources.excluded.ATP.rule, "depositor_flag");
});

test("should_keep_ATP_when_the_flag_for_that_instance_comes_first", () => {
  // given
  const text = MMCIF_WITH_TWO_FLAGS(["ATP B 101 'SUBJECT OF INVESTIGATION'", "ATP ? ? 'NO FUNCTIONAL ROLE'"]);

  // when
  const facts = parseStructureFacts(text, "mmcif");

  // then
  assert.equal(facts.compoundSources.ligands.ATP.rule, "depositor_flag");
  assert.deepEqual(Object.keys(facts.compoundSources.excluded), []);
});

test("metals are kept and flagged when the file has no metalc rows", () => {
  const facts = parseStructureFacts(MMCIF_WITH_CALCIUM(false), "mmcif");

  assert.deepEqual(facts.metadata.cofactors, ["CA", "ZN"]);
  assert.deepEqual(facts.metadata.ligands, ["SO4"]);
  assert.deepEqual(reviewed(facts), ["ligands:SO4", "cofactors:CA", "cofactors:ZN"]);
});

test("pdb files keep catalytic metals and flag them for review", () => {
  const text = [
    atomLine({ serial: 1, resSeq: 1, chain: "A" }),
    atomLine({ record: "HETATM", serial: 2, name: "ZN  ", resName: " ZN", chain: "A", resSeq: 301, element: "ZN" }),
    atomLine({ record: "HETATM", serial: 3, name: " S  ", resName: "SO4", chain: "A", resSeq: 302, element: "S" }),
    "END",
  ].join("\n");

  const facts = parseStructureFacts(text, "pdb");

  assert.deepEqual(facts.metadata.cofactors, ["ZN"]);
  assert.deepEqual(facts.metadata.ligands, ["SO4"]);
  assert.deepEqual(reviewed(facts), ["ligands:SO4", "cofactors:ZN"]);
});

test("water is dropped and counts keep draft-list solvents while the lists are not approved", () => {
  const text = [
    atomLine({ serial: 1, resSeq: 1, chain: "A" }),
    atomLine({ record: "HETATM", serial: 2, name: " S  ", resName: "SO4", chain: "A", resSeq: 302, element: "S" }),
    atomLine({ record: "HETATM", serial: 3, name: " O  ", resName: "HOH", chain: "A", resSeq: 401, element: "O" }),
    "END",
  ].join("\n");

  const facts = parseStructureFacts(text, "pdb");

  assert.deepEqual(facts.metadata.ligands, ["SO4"]);
  assert.equal(facts.metadata.atom_count, 2);
});

/* ---------------------------------------------------------- member_count -- */

// An mmCIF file of `residues` glycines in chain A, one alpha carbon per altloc letter and model.
function memberMmcif({ residues = 2, letters = ["."], models = [1], occupancy = "0.50" }) {
  const header = [
    "data_TEST",
    "loop_",
    "_atom_site.group_PDB",
    "_atom_site.id",
    "_atom_site.type_symbol",
    "_atom_site.label_atom_id",
    "_atom_site.label_alt_id",
    "_atom_site.label_comp_id",
    "_atom_site.label_asym_id",
    "_atom_site.label_entity_id",
    "_atom_site.label_seq_id",
    "_atom_site.pdbx_PDB_ins_code",
    "_atom_site.occupancy",
    "_atom_site.auth_seq_id",
    "_atom_site.auth_asym_id",
    "_atom_site.pdbx_PDB_model_num",
  ];
  const rows = [];
  for (const model of models) {
    for (let residue = 1; residue <= residues; residue += 1) {
      for (const letter of letters) {
        rows.push(`ATOM ${rows.length + 1} C CA ${letter} GLY A 1 ${residue} ? ${occupancy} ${residue} A ${model}`);
      }
    }
  }
  return [...header, ...rows, "#"].join("\n");
}

// A PDB-format file of `models` MODEL blocks, each with one two-residue chain.
function memberPdb(models) {
  const lines = [];
  for (let model = 1; model <= models; model += 1) {
    lines.push(`MODEL     ${String(model).padStart(4)}`);
    lines.push(atomLine({ serial: 1, name: " CA ", resName: "ALA", resSeq: 1, element: "C" }));
    lines.push(atomLine({ serial: 2, name: " CA ", resName: "GLY", resSeq: 2, element: "C" }));
    lines.push("ENDMDL");
  }
  return lines;
}

test("should_count_the_models_when_a_whole_pdb_file_has_several", () => {
  // when
  const facts = parseStructureFacts([...memberPdb(3), "END"].join("\n"), "pdb");

  // then
  assert.equal(facts.metadata.member_count, 3);
});

test("should_leave_out_member_count_when_the_pdb_text_is_only_the_head_of_the_file", () => {
  // given: the head of a larger file holds its first two models whole, as the 4 MiB preview limit
  // cuts a large ensemble.
  const head = [...memberPdb(2), "MODEL        3"].join("\n");

  // when
  const facts = parseStructureFacts(head, "pdb", true);

  // then: the first model's counts are there; how many models follow is not known.
  assert.equal(facts.metadata.atom_count, 2);
  assert.equal(facts.metadata.member_count, undefined);
});

test("should_leave_out_member_count_when_the_mmcif_text_is_only_the_head_of_the_file", () => {
  // when
  const facts = parseStructureFacts(memberMmcif({ models: [1, 2, 3] }), "mmcif", true);

  // then
  assert.equal(facts.metadata.member_count, undefined);
});

test("should_count_altloc_letters_when_each_is_below_the_conformer_occupancy_floor", () => {
  // given: an altloc ensemble of 12 members, each letter at 1/12.
  const letters = [..."ABCDEFGHIJKL"];

  // when
  const facts = parseStructureFacts(memberMmcif({ letters, occupancy: "0.083" }), "mmcif");

  // then
  assert.equal(facts.metadata.member_count, 12);
});

test("should_leave_out_member_count_when_a_residue_has_more_letters_than_are_kept", () => {
  // given: 17 letters, one more than lib/cif keeps a residue.
  const letters = [..."ABCDEFGHIJKLMNOPQ"];

  // when
  const facts = parseStructureFacts(memberMmcif({ letters, occupancy: "0.05" }), "mmcif");

  // then
  assert.equal(facts.metadata.member_count, undefined);
});

// PDB-format alpha carbons of chain A, one per residue and altloc letter.
function memberPdbAltlocAtoms(residues, letters) {
  const lines = [];
  for (let resSeq = 1; resSeq <= residues; resSeq += 1) {
    for (const altLoc of letters) {
      lines.push(atomLine({ serial: lines.length + 1, name: " CA ", resName: "GLY", altLoc, resSeq, element: "C" }));
    }
  }
  return lines;
}

test("should_count_the_altloc_letters_when_a_single_pdb_model_block_is_followed_by_waters", () => {
  // given: one MODEL block whose residues carry letters A, B and C, and a water after its ENDMDL.
  const water = atomLine({ record: "HETATM", serial: 7, name: " O  ", resName: "HOH", chain: "W", element: "O" });
  const text = ["MODEL        1", ...memberPdbAltlocAtoms(2, ["A", "B", "C"]), "ENDMDL", water, "END"].join("\n");

  // when
  const facts = parseStructureFacts(text, "pdb");

  // then: the water outside the block opens no second frame.
  assert.equal(facts.metadata.member_count, 3);
});

test("should_count_only_the_model_blocks_when_pdb_coordinates_come_before_the_first_model", () => {
  // given
  const before = atomLine({ serial: 1, name: " CA ", resName: "ALA", resSeq: 1, element: "C" });
  const text = [before, ...memberPdb(2), "END"].join("\n");

  // when
  const facts = parseStructureFacts(text, "pdb");

  // then
  assert.equal(facts.metadata.member_count, 2);
});

test("should_leave_out_member_count_when_the_reader_drops_a_polymer_row_of_the_only_frame", () => {
  // given: every residue carries letters A, B and C, and one more row has no chain (mmCIF) or no
  // residue number (PDB), so the reader leaves it out unread.
  const mmcif = memberMmcif({ letters: ["A", "B", "C"] }).replace(/\n#$/, "\nATOM 99 C CA A GLY . 1 3 ? 0.50 3 . 1\n#");
  const noResidue = atomLine({ serial: 99, name: " CA ", resName: "GLY", altLoc: "A", resSeq: "", element: "C" });
  const pdb = [...memberPdbAltlocAtoms(2, ["A", "B", "C"]), noResidue, "END"].join("\n");

  // when
  const fromMmcif = parseStructureFacts(mmcif, "mmcif");
  const fromPdb = parseStructureFacts(pdb, "pdb");

  // then
  assert.equal(fromMmcif.metadata.member_count, undefined);
  assert.equal(fromPdb.metadata.member_count, undefined);
});

test("should_count_the_altloc_letters_when_a_residue_gives_some_rows_without_label_numbering", () => {
  // given: each residue's A rows have a label_seq_id and its B rows none, as some refinement
  // programs write the conformers they add.
  const rows = [];
  for (let residue = 1; residue <= 2; residue += 1) {
    rows.push(`ATOM ${rows.length + 1} C CA A GLY A 1 ${residue} ? 0.50 ${residue} A 1`);
    rows.push(`ATOM ${rows.length + 1} C CA B GLY A 1 . ? 0.50 ${residue} A 1`);
  }
  const text = memberMmcif({ residues: 0 }).replace(/\n#$/, `\n${rows.join("\n")}\n#`);

  // when
  const facts = parseStructureFacts(text, "mmcif");

  // then: the two parts of each residue are one residue with letters A and B.
  assert.equal(facts.metadata.member_count, 2);
});
