require("./register.cjs");

const assert = require("node:assert/strict");
const test = require("node:test");

const {
  COMPUTED_IN_THIS_PAGE,
  residueValueSourceLabel,
} = require("../src/lib/residue-value-source.ts");

test("should name how Dynamic PDB computed a value when its members are model frames", () => {
  // given: the rmsf source of an Ensemble written as model frames.
  const source = {
    source: "computed",
    software_name: "dynamic-pdb/lib/cif",
    software_version: "1.0.0",
    parameters: { members_from: "model_frames", member_count: 20, superposition: "none" },
  };

  // when
  const label = residueValueSourceLabel(source);

  // then
  assert.equal(
    label,
    "computed by Dynamic PDB from the model file: 20 model frames as members, no superposition",
  );
});

test("should name the letters when the members are alternate locations", () => {
  // given: the rmsf source of an Ensemble written as alternate locations.
  const source = {
    source: "computed",
    parameters: {
      members_from: "altloc_letters",
      member_count: 3,
      member_letters: ["A", "B", "C"],
      superposition: "none",
    },
  };

  // when
  const label = residueValueSourceLabel(source);

  // then
  assert.equal(
    label,
    "computed by Dynamic PDB from the model file: 3 alternate locations (A, B, C) as members, no superposition",
  );
});

test("should label a value by where it came from when it was not computed across members", () => {
  // given: each source the API gives, and none.
  // when / then
  assert.equal(residueValueSourceLabel(undefined), null);
  assert.equal(residueValueSourceLabel({ source: "computed" }), "computed by Dynamic PDB from the model file");
  assert.equal(residueValueSourceLabel({ source: "rcsb", feature: "RSCC" }), "from RCSB (RSCC)");
  assert.equal(residueValueSourceLabel({ source: "rcsb" }), "from RCSB");
  assert.equal(residueValueSourceLabel({ source: "depositor" }), "as the depositor gave it");
  assert.equal(residueValueSourceLabel({ source: "file" }), "read from a file the depositor uploaded");
  assert.equal(COMPUTED_IN_THIS_PAGE, "computed in this page from the model file");
});

test("should fail loudly when the API gives a source or members it does not know", () => {
  // given: a source and a members_from no version of the API has given yet.
  const unknownSource = { source: "predicted" };
  const unknownMembers = {
    source: "computed",
    parameters: { members_from: "chains", member_count: 4 },
  };

  // when / then
  assert.throws(() => residueValueSourceLabel(unknownSource), /unknown residue value source: predicted/);
  assert.throws(() => residueValueSourceLabel(unknownMembers), /unknown members_from: chains/);
});
