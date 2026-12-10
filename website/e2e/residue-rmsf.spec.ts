import { createActiveEntry, createActiveModelWithFile, storeFile } from "./support/api";
import { giveEntryPolymerEntity, setModelResidueData } from "./support/database";
import { expect, test } from "./support/fixtures";

// An Ensemble's residue RMSF can reach the page two ways: stored by Dynamic PDB
// (the API names its source) or worked out by this page from the model file it
// loads. The viewer draws a third, its own "Ensemble RMSF". So each value the
// sequence panel shows says where it came from: the page's own value says so on
// the RMSF row's name and on the residue panel, and a stored value is drawn
// over it.

// Two model frames of chain A, residues 1-3 (LYS VAL PHE), one alpha carbon
// each; every atom moves 1 Å along x between the frames, so each residue's RMSF
// is 0.5 Å.
const TWO_FRAMES = [
  "data_RMSF",
  "loop_",
  "_entity_poly.entity_id",
  "_entity_poly.type",
  "1 'polypeptide(L)'",
  "#",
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
  "_atom_site.Cartn_x",
  "_atom_site.Cartn_y",
  "_atom_site.Cartn_z",
  "_atom_site.occupancy",
  "_atom_site.B_iso_or_equiv",
  "_atom_site.auth_seq_id",
  "_atom_site.auth_asym_id",
  "_atom_site.pdbx_PDB_model_num",
  "ATOM 1 C CA . LYS A 1 1 0.000 0.000 0.000 1.00 10.00 1 A 1",
  "ATOM 2 C CA . VAL A 1 2 3.800 0.000 0.000 1.00 10.00 2 A 1",
  "ATOM 3 C CA . PHE A 1 3 7.600 0.000 0.000 1.00 10.00 3 A 1",
  "ATOM 4 C CA . LYS A 1 1 1.000 0.000 0.000 1.00 10.00 1 A 2",
  "ATOM 5 C CA . VAL A 1 2 4.800 0.000 0.000 1.00 10.00 2 A 2",
  "ATOM 6 C CA . PHE A 1 3 8.600 0.000 0.000 1.00 10.00 3 A 2",
  "#",
  "",
].join("\n");

const COMPUTED_HERE = "across the members of this ensemble; computed in this page from the model file";

async function ensembleWithItsFile(
  submitterApi: Parameters<typeof createActiveEntry>[0],
  reviewerApi: Parameters<typeof createActiveEntry>[1],
  runTag: string,
): Promise<{ entryId: string; modelId: string }> {
  const entryId = await createActiveEntry(submitterApi, reviewerApi, `residue rmsf ${runTag}`);
  const { modelId, modelFile } = await createActiveModelWithFile(submitterApi, reviewerApi, entryId, {
    title: `residue rmsf ${runTag}`,
    modelType: "Ensemble",
    rFree: 0.2,
    uploadedMmcif: TWO_FRAMES,
  });
  await storeFile(modelFile.uri, TWO_FRAMES);
  giveEntryPolymerEntity(entryId, {
    entityId: "1",
    chain: "A",
    sequence: "KVF",
    description: `Residue RMSF protein ${runTag}`,
  });
  return { entryId, modelId };
}

test("should label the RMSF the page works out from an Ensemble's file as computed in the page", async ({
  page,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given an Ensemble of two model frames with no stored RMSF
  const { entryId, modelId } = await ensembleWithItsFile(submitterApi, reviewerApi, runTag);

  // when
  await page.goto(`/entries/${entryId}/models/${modelId}?tab=sequence`);

  // then the RMSF row draws the page's value for each residue (the page reads
  // positions, not residue names, from the file), and the note on the row's
  // name says where the value came from
  const bars = page.locator('[data-track="rmsf"]');
  await expect(bars).toHaveCount(3);
  const firstResidue = page.locator('[data-track="rmsf"][title*="| Residue 1 |"]');
  await expect(firstResidue).toHaveAttribute("title", "RMSF: 0.500 Å | Residue 1 | Chain A");
  const rmsfNote = page.getByRole("note", { name: "How RMSF is worked out" });
  await rmsfNote.focus();
  await expect(page.getByRole("tooltip")).toContainText("Computed in this page from the model file.");
  await rmsfNote.blur();

  // when the reader holds residue 1
  await firstResidue.click();

  // then the panel gives the value with the same source on its tooltip
  const panel = page.getByRole("region", { name: "Selected residue" });
  await expect(panel.getByTitle(COMPUTED_HERE, { exact: true })).toContainText("0.50 Å");
});

test("should draw a stored RMSF over the one the page works out", async ({
  page,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given the same Ensemble, whose revision holds an RMSF for residue 1
  const { entryId, modelId } = await ensembleWithItsFile(submitterApi, reviewerApi, runTag);
  setModelResidueData(modelId, [{ label_asym_id: "A", label_seq_id: 1, label_comp_id: "LYS", rmsf: 0.25 }]);

  // when
  await page.goto(`/entries/${entryId}/models/${modelId}?tab=sequence`);

  // then one RMSF row, the stored one: residue 1 only, and the note on its
  // name no longer says it is the page's
  const bars = page.locator('[data-track="rmsf"]');
  await expect(bars).toHaveCount(1);
  await expect(bars).toHaveAttribute("title", "RMSF: 0.250 Å | LYS 1 | Chain A");
  const rmsfNote = page.getByRole("note", { name: "How RMSF is worked out" });
  await rmsfNote.focus();
  await expect(page.getByRole("tooltip")).toContainText("Root-mean-square fluctuation");
  await expect(page.getByRole("tooltip")).not.toContainText("Computed in this page");
  await rmsfNote.blur();

  // and the panel shows the stored value, not labelled as the page's
  await bars.click();
  const panel = page.getByRole("region", { name: "Selected residue" });
  await expect(panel).toContainText("0.25 Å");
  await expect(panel.getByTitle(COMPUTED_HERE, { exact: true })).toHaveCount(0);
});
