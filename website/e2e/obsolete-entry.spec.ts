import type { Page } from "@playwright/test";

import { createActiveEntry, createActiveModel } from "./support/api";
import { markEntryObsolete, markEntryRemoved } from "./support/database";
import { freshPdbId } from "./support/fakeRcsb";
import { expect, test } from "./support/fixtures";

// An entry the PDB obsoleted says so, and links what replaced it, above every tab
// of its entry and model pages, not only on Overview. The record stays readable.
// Browse and the model search leave it out until the reader asks for it or
// names it by PDB ID, and then tag it; its models other than Deposited say they
// were built from withdrawn coordinates. The archive sync's label is written to
// the database, as no API sets it.

/** The obsolete notice, on whichever tab the page shows. */
function obsoleteNotice(page: Page) {
  return page.getByRole("note").filter({ hasText: "Obsoleted by the PDB" });
}

/** The page's tab link with this label, marked current when that tab is open. */
function tabLink(page: Page, label: string) {
  return page.getByRole("navigation", { name: "Sections" }).getByRole("link", { name: label, exact: true });
}

test("should show the obsolete notice with its successors on every tab of an obsolete entry and its models", async ({
  page,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given: an obsolete entry with a model, replaced by an entry the registry
  // holds and by one it does not
  const successorPdbId = freshPdbId();
  const unheldSuccessorPdbId = freshPdbId();
  const successorEntryId = await createActiveEntry(submitterApi, reviewerApi, `#244 successor ${runTag}`, {
    external_refs: { pdb: successorPdbId },
  });
  const entryId = await createActiveEntry(submitterApi, reviewerApi, `#244 obsolete ${runTag}`, {
    external_refs: { pdb: freshPdbId() },
  });
  const modelId = await createActiveModel(submitterApi, reviewerApi, entryId, {
    title: `#244 obsolete model ${runTag}`,
    modelType: "Multiconformer",
    rFree: 0.21,
  });
  markEntryObsolete(entryId, "2025-07-16", [successorPdbId, unheldSuccessorPdbId]);
  const pages = [`/entries/${entryId}`, `/entries/${entryId}/models/${modelId}`].flatMap((base) => [
    { path: base, tab: "Overview" },
    { path: `${base}?tab=structure`, tab: "Structure" },
    { path: `${base}?tab=versions`, tab: "Versions" },
  ]);

  for (const { path, tab } of pages) {
    // when
    await page.goto(path);

    // then
    await expect(tabLink(page, tab), path).toHaveAttribute("aria-current", "page");
    const notice = obsoleteNotice(page);
    await expect(notice, path).toHaveText(
      `Obsoleted by the PDB on Jul 16, 2025. Superseded by ${successorPdbId}, ${unheldSuccessorPdbId}.`,
    );
    await expect(notice.getByRole("link", { name: successorPdbId, exact: true }), path).toHaveAttribute(
      "href",
      `/entries/${successorEntryId}`,
    );
    await expect(notice.getByRole("link", { name: unheldSuccessorPdbId, exact: true }), path).toHaveAttribute(
      "href",
      `https://www.rcsb.org/structure/${unheldSuccessorPdbId}`,
    );
  }
});

test("should show no obsolete notice on any tab of an entry the PDB still serves", async ({
  page,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given
  const pdbId = freshPdbId();
  const entryId = await createActiveEntry(submitterApi, reviewerApi, `#244 current ${runTag}`, {
    external_refs: { pdb: pdbId },
  });

  for (const { path, tab } of [
    { path: `/entries/${entryId}`, tab: "Overview" },
    { path: `/entries/${entryId}?tab=versions`, tab: "Versions" },
  ]) {
    // when
    await page.goto(path);

    // then: the page shows this entry, headed by its PDB ID, on the tab asked for
    await expect(page.getByRole("heading", { level: 1 }), path).toHaveText(`PDB ${pdbId}`);
    await expect(tabLink(page, tab), path).toHaveAttribute("aria-current", "page");
    await expect(obsoleteNotice(page), path).toHaveCount(0);
  }
});

/** A resolution, in Å, that no other record in the shared database has, so a search sees only this test's. */
function uniqueResolution(): string {
  return (3 + Math.random() * 0.9).toFixed(6);
}

/** The model IDs of the model search's result rows on the page, in order. */
async function resultModelIds(page: Page): Promise<string[]> {
  return page
    .locator("[data-model-id]")
    .evaluateAll((elements) => elements.map((element) => element.getAttribute("data-model-id") ?? ""));
}

/** The entry's card in the browse list: its link to the entry page. */
function entryCard(page: Page, entryId: string) {
  return page.locator(`a[href="/entries/${entryId}"]`);
}

test("should leave an obsolete entry out of browse and the model search until asked, and tag it when shown", async ({
  page,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given: an obsolete entry and a current one, alike but for the label
  const resolution = uniqueResolution();
  const obsoletePdbId = freshPdbId();
  const obsoleteEntryId = await createActiveEntry(submitterApi, reviewerApi, `#244 browse obsolete ${runTag}`, {
    external_refs: { pdb: obsoletePdbId },
    resolution: Number(resolution),
  });
  const obsoleteDeposited = await createActiveModel(submitterApi, reviewerApi, obsoleteEntryId, {
    title: `#244 obsolete deposited ${runTag}`,
    modelType: "Deposited",
    rFree: 0.22,
    pdbId: obsoletePdbId,
  });
  const obsoleteMulticonformer = await createActiveModel(submitterApi, reviewerApi, obsoleteEntryId, {
    title: `#244 obsolete multiconformer ${runTag}`,
    modelType: "Multiconformer",
    rFree: 0.2,
  });
  const currentEntryId = await createActiveEntry(submitterApi, reviewerApi, `#244 browse current ${runTag}`, {
    external_refs: { pdb: freshPdbId() },
    resolution: Number(resolution),
  });
  const currentMulticonformer = await createActiveModel(submitterApi, reviewerApi, currentEntryId, {
    title: `#244 current multiconformer ${runTag}`,
    modelType: "Multiconformer",
    rFree: 0.2,
  });
  markEntryObsolete(obsoleteEntryId, "2025-07-16", []);
  const search = `/browse?resolution_min=${resolution}&resolution_max=${resolution}`;

  // when: the entry list of a text search, by default
  await page.goto(`/browse?query=${encodeURIComponent(runTag)}`);

  // then
  await expect(entryCard(page, currentEntryId)).toBeVisible();
  await expect(entryCard(page, obsoleteEntryId)).toHaveCount(0);

  // when: the reader ticks "Include obsolete entries" alone and applies
  const panel = page.getByRole("search", { name: "Filter models" });
  await panel.getByRole("checkbox", { name: "Include obsolete entries" }).check();
  await panel.getByRole("button", { name: "Apply filters" }).click();

  // then: the text search stays, and the obsolete entry shows, tagged
  await page.waitForURL(/include_obsolete=true/);
  expect(new URL(page.url()).searchParams.get("query")).toBe(runTag);
  await expect(entryCard(page, obsoleteEntryId).locator("[data-archive-state-tag]")).toHaveText("Obsolete");
  await expect(entryCard(page, currentEntryId).locator("[data-archive-state-tag]")).toHaveCount(0);

  // when: the reader clears the header search
  await page.getByRole("button", { name: "Clear search" }).click();

  // then: the list without a text search still includes obsolete entries
  await page.waitForURL((url) => !url.searchParams.has("query"));
  expect(new URL(page.url()).searchParams.get("include_obsolete")).toBe("true");

  // when: the reader searches again from the header
  const headerSearch = page.getByRole("searchbox", { name: "Search entries" });
  await headerSearch.fill(runTag);
  await headerSearch.press("Enter");

  // then: the new search still includes them
  await page.waitForURL((url) => url.searchParams.get("query") === runTag);
  expect(new URL(page.url()).searchParams.get("include_obsolete")).toBe("true");
  await expect(entryCard(page, obsoleteEntryId).locator("[data-archive-state-tag]")).toHaveText("Obsolete");

  // when: the header search names it by PDB ID
  await page.goto(`/browse?query=${obsoletePdbId.toLowerCase()}`);

  // then
  await expect(page.locator("[data-archive-state-tag]")).toHaveText(["Obsolete"]);

  // when: the model search, by default
  await page.goto(search);

  // then
  await expect.poll(() => resultModelIds(page)).toEqual([currentMulticonformer]);
  await expect(page.locator("[data-withdrawn-coordinates]")).toHaveCount(0);

  // when: the reader ticks "Include obsolete entries" and applies
  await panel.getByRole("checkbox", { name: "Include obsolete entries" }).check();
  await panel.getByRole("button", { name: "Apply filters" }).click();

  // then: the obsolete entry's models come back, tagged, and only the computed one is labelled
  await expect(page).toHaveURL(/include_obsolete=true$/);
  await expect
    .poll(async () => (await resultModelIds(page)).sort())
    .toEqual([obsoleteDeposited, obsoleteMulticonformer, currentMulticonformer].sort());
  const multiconformerRow = page.locator(`[data-model-id="${obsoleteMulticonformer}"]`);
  await expect(multiconformerRow.locator("[data-withdrawn-coordinates]")).toHaveText(
    "Built from withdrawn coordinates",
  );
  await expect(multiconformerRow.locator("[data-archive-state-tag]")).toHaveText("Obsolete");
  await expect(page.locator(`[data-model-id="${obsoleteDeposited}"] [data-withdrawn-coordinates]`)).toHaveCount(0);
  await expect(page.locator(`[data-model-id="${currentMulticonformer}"] [data-archive-state-tag]`)).toHaveCount(0);
  await expect(panel.getByRole("checkbox", { name: "Include obsolete entries" })).toBeChecked();
});

test("should label the computed models of an obsolete entry, not its Deposited one, on the model page and in the models rail", async ({
  page,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given
  const pdbId = freshPdbId();
  const entryId = await createActiveEntry(submitterApi, reviewerApi, `#244 labels ${runTag}`, {
    external_refs: { pdb: pdbId },
  });
  const depositedId = await createActiveModel(submitterApi, reviewerApi, entryId, {
    title: `#244 labels deposited ${runTag}`,
    modelType: "Deposited",
    rFree: 0.22,
    pdbId,
  });
  const multiconformerId = await createActiveModel(submitterApi, reviewerApi, entryId, {
    title: `#244 labels multiconformer ${runTag}`,
    modelType: "Multiconformer",
    rFree: 0.2,
  });
  markEntryObsolete(entryId, "2025-07-16", []);
  const identity = page.locator('[data-tour="identity"] [data-withdrawn-coordinates]');
  const rail = page.getByRole("complementary", { name: "Models" });

  // when
  await page.goto(`/entries/${entryId}/models/${multiconformerId}`);

  // then: the header, the overview and the model's row in the rail say so
  await expect(identity).toHaveText("Built from withdrawn coordinates");
  await expect(page.locator("[data-withdrawn-coordinates]")).toHaveCount(3);
  await expect(rail.locator("[data-withdrawn-coordinates]")).toHaveCount(1);
  await expect(
    rail.locator(`a[href*="/models/${multiconformerId}"] [data-withdrawn-coordinates]`),
  ).toHaveCount(1);

  // when
  await page.goto(`/entries/${entryId}/models/${depositedId}`);

  // then: the Deposited model is not labelled; the rail still labels the other
  await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
  await expect(identity).toHaveCount(0);
  await expect(page.locator("[data-withdrawn-coordinates]")).toHaveCount(1);
  await expect(rail.locator(`a[href*="/models/${depositedId}"] [data-withdrawn-coordinates]`)).toHaveCount(0);
});

test("should name the removal in the banner when the PDB withdrew the entry", async ({
  page,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given
  const entryId = await createActiveEntry(submitterApi, reviewerApi, `#244 withdrawn ${runTag}`, {
    external_refs: { pdb: freshPdbId() },
  });
  markEntryRemoved(entryId, "withdrawn");

  // when
  await page.goto(`/entries/${entryId}`);

  // then
  await expect(page.locator('[role="note"][data-archive-state="withdrawn"]')).toHaveText("Withdrawn by the PDB.");
});
