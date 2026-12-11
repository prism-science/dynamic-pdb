require("./register.cjs");

const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");

const { altlocEnsembleFile } = require("../src/lib/altloc-ensemble.ts");
const { readStructure } = require("../src/lib/structure-tracks.ts");

const testdata = path.resolve(__dirname, "..", "..", "lib", "cif", "testdata");
// The residue RMSF of lib/cif, as an independent script computes it (lib/cif/testdata/rmsf): what
// Dynamic PDB stores for each Ensemble model's file.
const golden = JSON.parse(fs.readFileSync(path.join(testdata, "rmsf", "rmsf-golden.json"), "utf8"));

// The page's RMSF of a file, keyed "chain|number|residue" as the page numbers residues (author
// numbering where the file gives it).
function pageRMSF(text, kind) {
  const values = {};
  for (const chain of readStructure(text, kind)) {
    for (const [seq, value] of chain.rmsf) {
      values[`${chain.chainId}|${seq}|${chain.names.get(seq)}`] = value;
    }
  }
  return values;
}

// The stored values keyed as the page keys them. The fixtures below number residues alike in label
// and author numbering, apart from 44PS, whose label numbers run 4 ahead of its author numbers.
function storedRMSF(name, labelShift = 0) {
  const values = {};
  for (const [key, value] of Object.entries(golden[name])) {
    const parts = key.split("|");
    switch (parts[0]) {
      case "author":
        values[`${parts[1]}|${parts[2]}|${parts[4]}`] = value;
        break;
      case "label":
        values[`${parts[1]}|${Number(parts[2]) - labelShift}|${parts[3]}`] = value;
        break;
      default:
        throw new Error(`unknown residue key kind ${parts[0]} in ${key}`);
    }
  }
  return values;
}

function assertSameValues(page, stored) {
  assert.deepEqual(Object.keys(page).sort(), Object.keys(stored).sort());
  for (const [residue, value] of Object.entries(stored)) {
    assert.ok(Math.abs(page[residue] - value) < 1e-6, `${residue}: page ${page[residue]}, stored ${value}`);
  }
}

for (const [name, file] of [
  ["ensemble_5ai3.pdb", "conformers/ensemble_5ai3.pdb"],
  ["ensemble_194l_trimmed.pdb", "rmsf/ensemble_194l_trimmed.pdb"],
]) {
  test(`should match the stored RMSF when the page computes it for ${name}`, () => {
    // given: an ensemble of MODEL frames.
    const text = fs.readFileSync(path.join(testdata, file), "utf8");

    // when
    const page = pageRMSF(text, "pdb");

    // then: one rule on both sides, so the values match residue for residue.
    assertSameValues(page, storedRMSF(name));
  });
}

test("should match the stored RMSF through the viewer's frames when the ensemble is written as alternate locations", () => {
  // given: one model whose residues all carry letters A-F, each letter one member.
  const text = fs.readFileSync(path.join(testdata, "conformers", "altloc_ensemble_44PS.cif"), "utf8");

  // when
  const asDeposited = pageRMSF(text, "mmcif");
  const frames = altlocEnsembleFile(text);

  // then: the sequence panel reads the file as it is (one model), so only the stored value can show
  // there; the frames the viewer builds for hetstar give the stored values.
  assert.deepEqual(asDeposited, {});
  assert.equal(frames.kind, "converted");
  assertSameValues(pageRMSF(frames.text, "mmcif"), storedRMSF("altloc_ensemble_44PS.cif", 4));
});
