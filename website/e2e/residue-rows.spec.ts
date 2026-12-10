import { createActiveEntry, createActiveModel } from "./support/api";
import { giveEntryPolymerEntity, setModelResidueData } from "./support/database";
import { expect, test } from "./support/fixtures";

// A model's residue rows give a split residue one whole-residue row and one row
// per conformer, each with its own values (schema v0.4.0). The board draws one
// value per residue, from the whole-residue row, and the residue panel reads
// that row too. The board draws B-factors from the coordinate file unless the
// stored ones were computed from it by the same rule, which these rows (the
// model's own) are not, so its stored row is occupancy; the panel shows both
// stored values while the file is not read.
test("should draw and show a split residue's whole-residue values when its model also has conformer rows", async ({
  page,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given an entry whose one chain is three residues long, and a qFit model
  // whose own rows (as a depositor or the archive sync writes them, with an
  // occupancy on the whole-residue row too) split residue 2, its conformer
  // rows listed before its whole row
  const entryId = await createActiveEntry(submitterApi, reviewerApi, `residue rows ${runTag}`);
  const modelId = await createActiveModel(submitterApi, reviewerApi, entryId, {
    title: `residue rows ${runTag}`,
    modelType: "Multiconformer",
    rFree: 0.2,
  });
  giveEntryPolymerEntity(entryId, {
    entityId: "1",
    chain: "A",
    sequence: "KVF",
    description: `Residue rows protein ${runTag}`,
  });
  setModelResidueData(modelId, [
    { label_asym_id: "A", label_seq_id: 1, label_comp_id: "LYS", b_iso: 12, occupancy: 1, conformer_count: 1 },
    { label_asym_id: "A", label_seq_id: 2, label_comp_id: "VAL", label_alt_id: "A", b_iso: 30, occupancy: 0.6 },
    { label_asym_id: "A", label_seq_id: 2, label_comp_id: "VAL", label_alt_id: "B", b_iso: 40, occupancy: 0.4 },
    { label_asym_id: "A", label_seq_id: 2, label_comp_id: "VAL", b_iso: 34, occupancy: 0.5, conformer_count: 2 },
    { label_asym_id: "A", label_seq_id: 3, label_comp_id: "PHE", b_iso: 20, occupancy: 1, conformer_count: 1 },
  ]);

  // when
  await page.goto(`/entries/${entryId}/models/${modelId}?tab=sequence`);

  // then the occupancy row draws one bar per residue, residue 2's from its
  // whole-residue row
  const occupancies = page.locator('[data-track="occupancy"]');
  await expect(occupancies).toHaveCount(3);
  const splitResidue = page.locator('[data-track="occupancy"][title*="| VAL 2 |"]');
  await expect(splitResidue).toHaveCount(1);
  await expect(splitResidue).toHaveAttribute("title", "Average occupancy: 0.500 | VAL 2 | Chain A");

  // when the reader holds residue 2
  await splitResidue.click();

  // then the panel reads the whole residue's values, not a conformer's
  const panel = page.getByRole("region", { name: "Selected residue" });
  await expect(panel).toContainText("34.0 Å²");
  await expect(panel).toContainText("0.50");
  await expect(panel).not.toContainText("30.0 Å²");
  await expect(panel).not.toContainText("0.60");
});

// Rows Dynamic PDB computes from a model file state a split residue's occupancy
// per conformer only: its whole-residue row has none, while a residue without
// alternate locations has its own. The board must not draw a conformer's
// occupancy for the split residue, and the panel must not show one as the
// residue's.
test("should draw no occupancy for a split residue from its conformer rows when its whole-residue row states none", async ({
  page,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given an entry whose one chain is three residues long, and a qFit model
  // whose rows give split residue 2's occupancy on its conformer rows only
  const entryId = await createActiveEntry(submitterApi, reviewerApi, `computed residue rows ${runTag}`);
  const modelId = await createActiveModel(submitterApi, reviewerApi, entryId, {
    title: `computed residue rows ${runTag}`,
    modelType: "Multiconformer",
    rFree: 0.2,
  });
  giveEntryPolymerEntity(entryId, {
    entityId: "1",
    chain: "A",
    sequence: "KVF",
    description: `Computed residue rows protein ${runTag}`,
  });
  setModelResidueData(modelId, [
    { label_asym_id: "A", label_seq_id: 1, label_comp_id: "LYS", b_iso: 12, occupancy: 1, rscc: 0.912, conformer_count: 1 },
    { label_asym_id: "A", label_seq_id: 2, label_comp_id: "VAL", b_iso: 34, rscc: 0.855, conformer_count: 2 },
    { label_asym_id: "A", label_seq_id: 2, label_comp_id: "VAL", label_alt_id: "A", b_iso: 30, occupancy: 0.6 },
    { label_asym_id: "A", label_seq_id: 2, label_comp_id: "VAL", label_alt_id: "B", b_iso: 40, occupancy: 0.4 },
    { label_asym_id: "A", label_seq_id: 3, label_comp_id: "PHE", b_iso: 20, occupancy: 0.8, rscc: 0.934, conformer_count: 1 },
  ]);

  // when
  await page.goto(`/entries/${entryId}/models/${modelId}?tab=sequence`);

  // then the board draws the whole-residue rows' RSCC, and occupancy for the
  // two residues without alternate locations only
  const splitResidue = page.locator('[data-track="rscc"][title*="| VAL 2 |"]');
  await expect(splitResidue).toHaveCount(1);
  await expect(splitResidue).toHaveAttribute("title", "RSCC: 0.855 | VAL 2 | Chain A");
  await expect(page.locator('[data-track="occupancy"]')).toHaveCount(2);
  await expect(page.locator('[data-track="occupancy"][title*="| VAL 2 |"]')).toHaveCount(0);
  await expect(page.locator('[data-track="occupancy"][title*="| PHE 3 |"]')).toHaveAttribute(
    "title",
    "Average occupancy: 0.800 | PHE 3 | Chain A",
  );

  // when the reader holds residue 2
  await splitResidue.click();

  // then the panel reads the whole residue's B-factor and no conformer's
  // occupancy as the residue's
  const panel = page.getByRole("region", { name: "Selected residue" });
  await expect(panel).toContainText("34.0 Å²");
  await expect(panel).not.toContainText("0.60");
  await expect(panel).not.toContainText("0.40");
});
