import { runArchiveImportBackfill } from "./support/archiveImport";
import { reviewer, signIn } from "./support/auth";
import { archiveTitle, freshPdbId, releasedSummary, setArchiveReleases } from "./support/fakeRcsb";
import { expect, test } from "./support/fixtures";

// The archive import job adds PDB entries released after the initial load that
// meet the inclusion rule, each as an active entry with its Deposited model. A
// re-refinement of an entry Dynamic PDB holds is filed as an in-review model of
// that entry instead, and reviewers cannot approve it until the grouping rules
// pass.

/** Releases pdbId at a resolution the rule takes and runs the import; it adds the entry. */
async function importEntry(pdbId: string): Promise<void> {
  await setArchiveReleases([pdbId], { [pdbId]: releasedSummary(pdbId, 1.5) });
  runArchiveImportBackfill();
}

test("should show the Deposited model when anyone opens an imported entry", async ({ page, reviewerApi }) => {
  // given an entry the import added
  const pdbId = freshPdbId();
  await importEntry(pdbId);
  const entryId = await reviewerApi.entryIdByPdbId(pdbId);

  // when anyone opens its page
  await page.goto(`/entries/${entryId}`);

  // then it shows its Deposited model with the archive entry's title
  await expect(page.getByRole("heading", { level: 1, name: "Deposited model" })).toBeVisible();
  await expect(page.getByText(archiveTitle(pdbId), { exact: true })).toBeVisible();
});

test("should hold the re-refinement in review when a reviewer opens its imported original", async ({
  browser,
  reviewerApi,
}) => {
  // given an imported entry and a re-refinement of it, below the rule's resolution, that the
  // next run files
  const original = freshPdbId();
  const rerefinement = freshPdbId();
  await importEntry(original);
  const entryId = await reviewerApi.entryIdByPdbId(original);
  await setArchiveReleases([rerefinement], {
    [rerefinement]: releasedSummary(rerefinement, 2.6, [
      { db_name: "PDB", db_id: original, content_type: "re-refinement", details: "" },
    ]),
  });
  runArchiveImportBackfill();

  // when a reviewer opens the entry in the review queue
  const context = await browser.newContext();
  try {
    await signIn(context, reviewer);
    const reviewPage = await context.newPage();
    await reviewPage.goto(`/review?sel=${entryId}`);

    // then the re-refinement waits there, and Approve is held back
    const note = reviewPage.getByRole("note").filter({ hasText: `the model's PDB ID is ${rerefinement}` });
    await expect(note).toContainText(`the entry's PDB ID is ${original}`);
    await expect(reviewPage.getByRole("button", { name: "Approve" })).toBeDisabled();
    await expect(reviewPage.getByRole("button", { name: "Reject" })).toBeEnabled();
  } finally {
    await context.close();
  }
});
