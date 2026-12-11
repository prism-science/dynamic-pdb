import { execFile } from "node:child_process";
import path from "node:path";

import type { APIRequestContext, Locator, Page } from "@playwright/test";

import { createActiveEntry, createActiveModel, createActiveModelWithFile, storeFile } from "./support/api";
import { reviewer, signIn } from "./support/auth";
import { openReviewFlag, saveModelFileCompounds } from "./support/database";
import { expect, test } from "./support/fixtures";
import { coordinateIndexJobEnvironment, stack } from "./support/stack";

// The model search on /browse against GET /v1/models (filters are on in
// backend/config/local.yml). Each test makes its own entries with a resolution
// no other record has, so the searches see only them.

type SearchRecords = {
  resolution: string;
  /** Entry A: an Ensemble with R-free 0.30 and a Multiconformer with 0.15. */
  entryA: string;
  ensembleA: string;
  multiconformerA: string;
  /** Entry B: a Multiconformer with R-free 0.12. */
  entryB: string;
  multiconformerB: string;
};

/** A resolution, in Å, that no other record in the shared database has. */
function uniqueResolution(): string {
  return (3 + Math.random() * 0.9).toFixed(6);
}

async function createSearchRecords(
  submitterApi: Parameters<typeof createActiveEntry>[0],
  reviewerApi: Parameters<typeof createActiveEntry>[1],
  runTag: string,
): Promise<SearchRecords> {
  const resolution = uniqueResolution();
  const entryA = await createActiveEntry(submitterApi, reviewerApi, `S5 search A ${runTag}`, {
    resolution: Number(resolution),
  });
  const entryB = await createActiveEntry(submitterApi, reviewerApi, `S5 search B ${runTag}`, {
    resolution: Number(resolution),
  });
  const ensembleA = await createActiveModel(submitterApi, reviewerApi, entryA, {
    title: `S5 ensemble A ${runTag}`,
    modelType: "Ensemble",
    rFree: 0.3,
  });
  const multiconformerA = await createActiveModel(submitterApi, reviewerApi, entryA, {
    title: `S5 multiconformer A ${runTag}`,
    modelType: "Multiconformer",
    rFree: 0.15,
  });
  const multiconformerB = await createActiveModel(submitterApi, reviewerApi, entryB, {
    title: `S5 multiconformer B ${runTag}`,
    modelType: "Multiconformer",
    rFree: 0.12,
  });
  return { resolution, entryA, ensembleA, multiconformerA, entryB, multiconformerB };
}

/** The model IDs of the result rows on the page, in order. */
async function resultModelIds(page: Page): Promise<string[]> {
  const rows = page.locator("[data-model-id]");
  return rows.evaluateAll((elements) => elements.map((element) => element.getAttribute("data-model-id") ?? ""));
}

/** The same search through the API: the model IDs in order and meta.total. */
async function apiSearch(request: APIRequestContext, query: string) {
  const response = await request.get(`${stack.backendURL}/v1/models?${query}`);
  expect(response.status(), await response.text()).toBe(200);
  const body = (await response.json()) as {
    data: { id: string }[];
    meta?: { total?: { count: number; exact: boolean } };
  };
  return { ids: body.data.map((item) => item.id), total: body.meta?.total };
}

/** Opens a folded group of the panel, as a reader clicks its heading. */
async function openGroup(panel: Locator, name: string): Promise<void> {
  await panel.locator("summary", { hasText: name }).click();
}

function searchQuery(page: Page): string {
  return new URL(page.url()).search.replace(/^\?/, "");
}

test("should search with the panel, and restore the same search from a shared URL as the API runs it", async ({
  page,
  browser,
  request,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given
  const records = await createSearchRecords(submitterApi, reviewerApi, runTag);
  await page.goto("/browse");
  const panel = page.getByRole("search", { name: "Filter models" });

  // when
  await panel.getByLabel("Resolution minimum").fill(records.resolution);
  await panel.getByLabel("Resolution maximum").fill(records.resolution);
  await panel.getByRole("checkbox", { name: "Multiconformer", exact: true }).check();
  await panel.getByRole("button", { name: "Apply filters" }).click();

  // then the URL holds the search, in the API's own parameters
  await expect(page).toHaveURL(
    `/browse?resolution_min=${records.resolution}&resolution_max=${records.resolution}&model_type=Multiconformer`,
  );
  await expect(page.getByText("2 models match these filters", { exact: true })).toBeVisible();
  const ids = await resultModelIds(page);
  expect(ids.sort()).toEqual([records.multiconformerA, records.multiconformerB].sort());
  // and each row is labelled with its entry
  const rowA = page.locator(`[data-model-id="${records.multiconformerA}"]`);
  await expect(rowA.getByRole("link", { name: `S5 multiconformer A ${runTag}` })).toHaveAttribute(
    "href",
    `/entries/${records.entryA}/models/${records.multiconformerA}`,
  );
  await expect(rowA.getByRole("link", { name: records.entryA })).toHaveAttribute("href", `/entries/${records.entryA}`);
  await expect(rowA.getByText(`S5 search A ${runTag}`, { exact: true })).toBeVisible();
  await expect(rowA.getByText("R-free 0.150", { exact: true })).toBeVisible();

  // and the API, given the page's query string, returns the same models and count
  const query = searchQuery(page);
  const api = await apiSearch(request, query);
  expect(await resultModelIds(page)).toEqual(api.ids);
  expect(api.total).toEqual({ count: 2, exact: true });
  await expect(page.getByRole("link", { name: `GET ${stack.backendURL}/v1/models?${query}` })).toBeVisible();

  // and a new visitor with the same URL sees the same search
  const shared = await browser.newPage();
  try {
    await shared.goto(`/browse?${query}`);
    const sharedPanel = shared.getByRole("search", { name: "Filter models" });
    await expect(sharedPanel.getByLabel("Resolution minimum")).toHaveValue(records.resolution);
    await expect(sharedPanel.getByLabel("Resolution maximum")).toHaveValue(records.resolution);
    await expect(sharedPanel.getByRole("checkbox", { name: "Multiconformer", exact: true })).toBeChecked();
    await expect(sharedPanel.getByRole("checkbox", { name: "Ensemble", exact: true })).not.toBeChecked();
    await expect(shared.getByText("2 models match these filters", { exact: true })).toBeVisible();
    expect(await resultModelIds(shared)).toEqual(api.ids);
  } finally {
    await shared.close();
  }
});

test("should match score filters on the same model, never on another model of the entry", async ({
  page,
  request,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given entry A has an Ensemble at R-free 0.30 and a Multiconformer at 0.15
  const records = await createSearchRecords(submitterApi, reviewerApi, runTag);
  await page.goto(`/browse?resolution_min=${records.resolution}&resolution_max=${records.resolution}`);
  const panel = page.getByRole("search", { name: "Filter models" });
  await expect(page.getByText("3 models match these filters", { exact: true })).toBeVisible();

  // when
  await panel.getByRole("checkbox", { name: "Ensemble", exact: true }).check();
  await openGroup(panel, "Scores");
  await panel.getByLabel("R-free maximum").fill("0.2");
  await panel.getByRole("button", { name: "Apply filters" }).click();

  // then
  await expect(page).toHaveURL(/model_type=Ensemble&r_free_max=0\.2$/);
  await expect(page.getByText("No models match these filters.", { exact: true })).toBeVisible();
  expect(await resultModelIds(page)).toEqual([]);
  // and the search help, open on an empty result, explains missing values
  const results = page.getByRole("region", { name: "Model search results" });
  await expect(results.getByText("Missing values never match.", { exact: true })).toBeVisible();
  const api = await apiSearch(request, searchQuery(page));
  expect(api).toEqual({ ids: [], total: { count: 0, exact: true } });
});

test("should stop a range whose minimum is above its maximum, and show the API's reason for a URL it refuses", async ({
  page,
}) => {
  // given
  await page.goto("/browse");
  const panel = page.getByRole("search", { name: "Filter models" });

  // when
  await openGroup(panel, "Scores");
  await panel.getByLabel("R-free minimum").fill("0.3");
  await panel.getByLabel("R-free maximum").fill("0.2");
  await panel.getByRole("button", { name: "Apply filters" }).click();

  // then the panel says so and does not search
  await expect(panel.getByText("The minimum is above the maximum.", { exact: true })).toBeVisible();
  await expect(page).toHaveURL("/browse");

  // when a hand-edited URL holds a value the API refuses
  await page.goto("/browse?model_type=Ensemble&resolution_max=abc");

  // then the page shows the API's reason, which names the parameter
  const notice = page.getByRole("alert").filter({ hasText: "This search could not run" });
  await expect(notice).toContainText("resolution_max");
  await expect(notice.getByRole("link", { name: "Clear filters" })).toHaveAttribute("href", "/browse");
});

// Researcher answer of 17 Nov, Q4: anyone may filter by review flags; only
// reviewers and admins see which issues a flag names.
test("should let every reader filter by review flags, and show the issues to reviewers only", async ({
  page,
  browser,
  request,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given three models, one of them flagged
  const records = await createSearchRecords(submitterApi, reviewerApi, runTag);
  openReviewFlag("model", records.ensembleA, "sync_validation_failed");
  const resolutionQuery = `resolution_min=${records.resolution}&resolution_max=${records.resolution}`;

  // when an anonymous visitor filters by flags in the panel
  await page.goto(`/browse?${resolutionQuery}`);
  const panel = page.getByRole("search", { name: "Filter models" });
  await openGroup(panel, "Review");
  await panel.getByRole("radio", { name: "Only flagged records" }).check();
  await panel.getByRole("button", { name: "Apply filters" }).click();

  // then the flagged model is found, with the badge and without the issue
  await expect(page).toHaveURL(`/browse?${resolutionQuery}&flagged=true`);
  await expect(page.getByText("1 model matches these filters", { exact: true })).toBeVisible();
  expect(await resultModelIds(page)).toEqual([records.ensembleA]);
  const row = page.locator(`[data-model-id="${records.ensembleA}"]`);
  await expect(row.getByText("Flagged for review", { exact: true })).toBeVisible();
  await expect(row.getByText("The latest PDB update failed validation")).toHaveCount(0);
  expect(await resultModelIds(page)).toEqual((await apiSearch(request, searchQuery(page))).ids);

  // and "only records without flags" leaves it out
  await page.goto(`/browse?${resolutionQuery}&flagged=false`);
  await expect(page.getByText("2 models match these filters", { exact: true })).toBeVisible();
  expect((await resultModelIds(page)).sort()).toEqual([records.multiconformerA, records.multiconformerB].sort());

  // when a reviewer opens the flagged search
  const reviewerContext = await browser.newContext();
  try {
    await signIn(reviewerContext, { ...reviewer, permissions: [...reviewer.permissions, "review_flags.read"] });
    const reviewerPage = await reviewerContext.newPage();
    await reviewerPage.goto(`/browse?${resolutionQuery}&flagged=true`);

    // then the same model is found, and the reviewer sees the issue
    await expect(reviewerPage.getByText("1 model matches these filters", { exact: true })).toBeVisible();
    const reviewerRow = reviewerPage.locator(`[data-model-id="${records.ensembleA}"]`);
    await expect(reviewerRow.getByText(/The latest PDB update failed validation/)).toBeVisible();
    const reviewerPanel = reviewerPage.getByRole("search", { name: "Filter models" });
    await expect(reviewerPanel.getByRole("radio", { name: "Only flagged records" })).toBeChecked();
  } finally {
    await reviewerContext.close();
  }
});

/** A chemical component ID no other record has: Z and four random letters. */
function unusedCompoundId(): string {
  const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZ";
  let id = "Z";
  for (let index = 0; index < 4; index++) {
    id += letters[Math.floor(Math.random() * letters.length)];
  }
  return id;
}

/** The ID of a model's coordinate file (its primary file). */
async function modelFileId(request: APIRequestContext, entryId: string, modelId: string): Promise<string> {
  const response = await request.get(`${stack.backendURL}/v1/entries/${entryId}/models/${modelId}`);
  expect(response.status(), await response.text()).toBe(200);
  const body = (await response.json()) as { data: { attributes: { primary_artifact_id: string | null } } };
  const fileId = body.data.attributes.primary_artifact_id;
  if (!fileId) {
    throw new Error(`model ${modelId} has no coordinate file`);
  }
  return fileId;
}

const EXCLUDE_NEEDS_REVIEW = "Leave out compounds marked “needs review”";
const REVIEW_REASON = "could be a chain residue";

test("should leave out models whose compound copies all need review only when the reader ticks it, as the API does", async ({
  page,
  browser,
  request,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given: three models whose files the model-compounds job has read: a confirmed
  // copy, only copies that need review, and both
  const compound = unusedCompoundId();
  const entryId = await createActiveEntry(submitterApi, reviewerApi, `S8 compound review ${runTag}`);
  const confirmed = await createActiveModel(submitterApi, reviewerApi, entryId, {
    title: `S8 confirmed ${runTag}`,
    modelType: "Deposited",
    rFree: 0.2,
  });
  const needsReviewOnly = await createActiveModel(submitterApi, reviewerApi, entryId, {
    title: `S8 needs review ${runTag}`,
    modelType: "Multiconformer",
    rFree: 0.2,
  });
  const both = await createActiveModel(submitterApi, reviewerApi, entryId, {
    title: `S8 both ${runTag}`,
    modelType: "Ensemble",
    rFree: 0.2,
  });
  saveModelFileCompounds(await modelFileId(request, entryId, confirmed), [{ ccdId: compound }]);
  saveModelFileCompounds(await modelFileId(request, entryId, needsReviewOnly), [
    { ccdId: compound, reviewReason: REVIEW_REASON },
  ]);
  saveModelFileCompounds(await modelFileId(request, entryId, both), [
    { ccdId: compound },
    { ccdId: compound, reviewReason: REVIEW_REASON },
  ]);

  // when the reader searches the compound
  await page.goto("/browse");
  const panel = page.getByRole("search", { name: "Filter models" });
  const option = panel.getByRole("checkbox", { name: EXCLUDE_NEEDS_REVIEW });

  // then the option is off by default and waits for a compound
  await expect(option).not.toBeChecked();
  await expect(option).toBeDisabled();
  await expect(panel.getByText("Add a compound first.", { exact: true })).toBeVisible();
  await panel.getByLabel("Compound in the coordinate file", { exact: true }).fill(compound);
  await panel.getByRole("button", { name: "Apply filters" }).click();

  // and by default copies that need review match too, and are named
  await expect(page).toHaveURL(`/browse?compound=${compound}`);
  await expect(page.getByText("3 models match these filters", { exact: true })).toBeVisible();
  expect((await resultModelIds(page)).sort()).toEqual([confirmed, needsReviewOnly, both].sort());
  await expect(
    page.locator(`[data-model-id="${needsReviewOnly}"]`).getByText(`needs review: ${REVIEW_REASON}`),
  ).toBeVisible();
  expect(await resultModelIds(page)).toEqual((await apiSearch(request, searchQuery(page))).ids);

  // when the reader ticks the option
  await expect(option).toBeEnabled();
  await option.check();
  await panel.getByRole("button", { name: "Apply filters" }).click();

  // then only models with a copy that needs no review remain, and none is marked
  await expect(page).toHaveURL(`/browse?compound=${compound}&exclude_compounds_needing_review=true`);
  await expect(page.getByText("2 models match these filters", { exact: true })).toBeVisible();
  expect((await resultModelIds(page)).sort()).toEqual([confirmed, both].sort());
  await expect(page.getByText(`needs review: ${REVIEW_REASON}`)).toHaveCount(0);
  const api = await apiSearch(request, searchQuery(page));
  expect(await resultModelIds(page)).toEqual(api.ids);
  expect(api.total).toEqual({ count: 2, exact: true });

  // and a new visitor with the same URL gets the same search, the option ticked
  const shared = await browser.newPage();
  try {
    await shared.goto(`/browse?${searchQuery(page)}`);
    const sharedPanel = shared.getByRole("search", { name: "Filter models" });
    await expect(sharedPanel.getByRole("checkbox", { name: EXCLUDE_NEEDS_REVIEW })).toBeChecked();
    expect(await resultModelIds(shared)).toEqual(api.ids);

    // when the compound is removed, Apply drops the option the API would refuse alone
    await sharedPanel.getByRole("button", { name: `Remove ${compound} from Compound in the coordinate file` }).click();
    await expect(sharedPanel.getByRole("checkbox", { name: EXCLUDE_NEEDS_REVIEW })).toBeDisabled();
    await sharedPanel.getByRole("button", { name: "Apply filters" }).click();
    await expect(shared).toHaveURL("/browse");
  } finally {
    await shared.close();
  }
});

/**
 * Runs the coordinate-index job once: it reads every model file waiting for
 * its chains, stores them, then exits.
 */
function runCoordinateIndexJob(): Promise<void> {
  const backendDirectory = path.join(__dirname, "../../backend");
  return new Promise((resolve, reject) => {
    execFile(
      path.join(backendDirectory, "bin/coordinate-index-job"),
      [],
      { cwd: backendDirectory, env: { ...process.env, ...coordinateIndexJobEnvironment() }, timeout: 120_000 },
      (error, _stdout, stderr) =>
        error ? reject(new Error(`coordinate-index job: ${error.message}\n${stderr}`)) : resolve(),
    );
  });
}

/**
 * An mmCIF file of protein chains named A, B, C… in the order given. Each
 * entity is polypeptide(L) with `length` positions in _entity_poly_seq, the
 * deposited sequence; each chain models only its first three residues, since a
 * chain's length counts the residues without coordinates too.
 */
function mmcifWithChains(entities: { chains: number; length: number }[]): string {
  const lines = ["data_TEST", "loop_", "_entity_poly.entity_id", "_entity_poly.type"];
  entities.forEach((_, index) => lines.push(`${index + 1} 'polypeptide(L)'`));
  lines.push("#", "loop_", "_entity_poly_seq.entity_id", "_entity_poly_seq.num", "_entity_poly_seq.mon_id");
  entities.forEach((entity, index) => {
    for (let position = 1; position <= entity.length; position++) {
      lines.push(`${index + 1} ${position} ALA`);
    }
  });
  lines.push(
    "#",
    "loop_",
    "_atom_site.group_PDB",
    "_atom_site.label_comp_id",
    "_atom_site.label_asym_id",
    "_atom_site.label_entity_id",
    "_atom_site.label_seq_id",
    "_atom_site.auth_seq_id",
    "_atom_site.auth_asym_id",
  );
  let chainIndex = 0;
  entities.forEach((entity, index) => {
    for (let copy = 0; copy < entity.chains; copy++) {
      const chain = String.fromCharCode("A".charCodeAt(0) + chainIndex++);
      for (let residue = 1; residue <= 3; residue++) {
        lines.push(`ATOM ALA ${chain} ${index + 1} ${residue} ${residue} ${chain}`);
      }
    }
  });
  lines.push("#", "");
  return lines.join("\n");
}

// Researchers' example 2: "more than four protein chains, each longer than 300
// residues" is protein_chains_min=5&protein_chain_length_min=301.
test("should find models by their protein chains with the panel, and count chains the two ways the API does", async ({
  page,
  browser,
  request,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given one entry with three models, whose mmCIF files the coordinate-index job has read
  const resolution = uniqueResolution();
  const entryId = await createActiveEntry(submitterApi, reviewerApi, `43a chains ${runTag}`, {
    resolution: Number(resolution),
  });
  const files = {
    fiveLong: mmcifWithChains([{ chains: 5, length: 400 }]),
    fiveLongOneShort: mmcifWithChains([
      { chains: 5, length: 400 },
      { chains: 1, length: 120 },
    ]),
    fourLong: mmcifWithChains([{ chains: 4, length: 400 }]),
  };
  const models: Record<keyof typeof files, string> = { fiveLong: "", fiveLongOneShort: "", fourLong: "" };
  for (const [name, content] of Object.entries(files) as [keyof typeof files, string][]) {
    const created = await createActiveModelWithFile(submitterApi, reviewerApi, entryId, {
      title: `43a ${name} ${runTag}`,
      modelType: "Multiconformer",
      rFree: 0.2,
      uploadedMmcif: content,
    });
    await storeFile(created.modelFile.uri, content);
    models[name] = created.modelId;
  }
  await runCoordinateIndexJob();
  const resolutionQuery = `resolution_min=${resolution}&resolution_max=${resolution}`;
  await page.goto(`/browse?${resolutionQuery}`);
  await expect(page.getByText("3 models match these filters", { exact: true })).toBeVisible();
  const panel = page.getByRole("search", { name: "Filter models" });
  // The Model group, which holds the block, is open from the start.
  const chains = panel.getByRole("group", { name: "Protein chains" });

  // when the reader asks for at least five chains, before any length
  await chains.getByRole("textbox", { name: /^At least/ }).fill("5");

  // then how chains are counted waits for a length
  await expect(chains.getByText("Add a chain length to choose how chains are counted.", { exact: true })).toBeVisible();
  await expect(chains.getByRole("radio")).toHaveCount(0);

  // when the length is added and the search applied
  await chains.getByLabel("Chain length minimum").fill("301");
  await expect(chains.getByRole("radio", { name: "At least that many in the range (others any length)" })).toBeChecked();
  await panel.getByRole("button", { name: "Apply filters" }).click();

  // then the URL holds the API's parameters, without the default count, and
  // both files with five long chains match, the one with a short sixth chain too
  await expect(page).toHaveURL(`/browse?${resolutionQuery}&protein_chains_min=5&protein_chain_length_min=301`);
  await expect(page.getByText("2 models match these filters", { exact: true })).toBeVisible();
  expect((await resultModelIds(page)).sort()).toEqual([models.fiveLong, models.fiveLongOneShort].sort());
  const atLeast = await apiSearch(request, searchQuery(page));
  expect(await resultModelIds(page)).toEqual(atLeast.ids);
  expect(atLeast.total).toEqual({ count: 2, exact: true });

  // when every chain must be in the range, and four chains are enough
  await chains.getByRole("textbox", { name: /^At least/ }).fill("4");
  await chains.getByRole("radio", { name: "Every protein chain in the range" }).check();
  await panel.getByRole("button", { name: "Apply filters" }).click();

  // then the file with a short chain drops out and the four-chain file matches
  await expect(page).toHaveURL(
    `/browse?${resolutionQuery}&protein_chains_min=4&protein_chain_length_min=301&protein_chain_mode=every`,
  );
  await expect(page.getByText("2 models match these filters", { exact: true })).toBeVisible();
  expect((await resultModelIds(page)).sort()).toEqual([models.fiveLong, models.fourLong].sort());
  const query = searchQuery(page);
  const every = await apiSearch(request, query);
  expect(await resultModelIds(page)).toEqual(every.ids);
  expect(every.total).toEqual({ count: 2, exact: true });

  // and a new visitor with the same URL sees the same search
  const shared = await browser.newPage();
  try {
    await shared.goto(`/browse?${query}`);
    const sharedPanel = shared.getByRole("search", { name: "Filter models" });
    const sharedChains = sharedPanel.getByRole("group", { name: "Protein chains" });
    await expect(sharedChains.getByRole("textbox", { name: /^At least/ })).toHaveValue("4");
    await expect(sharedChains.getByLabel("Chain length minimum")).toHaveValue("301");
    await expect(sharedChains.getByRole("radio", { name: "Every protein chain in the range" })).toBeChecked();
    await expect(shared.getByText("2 models match these filters", { exact: true })).toBeVisible();
    expect(await resultModelIds(shared)).toEqual(every.ids);
  } finally {
    await shared.close();
  }
});

/**
 * An mmCIF file of one protein chain A: an alanine, `lysines` lysines, an
 * alanine. Each lysine has `conformers` alternate positions (A, B, …) of equal
 * occupancy on its CA, so each counts as that many conformers.
 */
function mmcifWithLysines(lysines: number, conformers: number): string {
  const sequence = ["ALA", ...Array<string>(lysines).fill("LYS"), "ALA"];
  const lines = ["data_TEST", "_entity_poly.entity_id 1", "_entity_poly.type 'polypeptide(L)'", "#"];
  lines.push("loop_", "_entity_poly_seq.entity_id", "_entity_poly_seq.num", "_entity_poly_seq.mon_id");
  sequence.forEach((compound, index) => lines.push(`1 ${index + 1} ${compound}`));
  lines.push(
    "#",
    "loop_",
    "_atom_site.group_PDB",
    "_atom_site.type_symbol",
    "_atom_site.label_atom_id",
    "_atom_site.label_alt_id",
    "_atom_site.label_comp_id",
    "_atom_site.label_asym_id",
    "_atom_site.label_entity_id",
    "_atom_site.label_seq_id",
    "_atom_site.auth_seq_id",
    "_atom_site.auth_asym_id",
    "_atom_site.occupancy",
    "_atom_site.pdbx_PDB_model_num",
  );
  const occupancy = (1 / conformers).toFixed(2);
  sequence.forEach((compound, index) => {
    const position = index + 1;
    lines.push(`ATOM N N . ${compound} A 1 ${position} ${position} A 1.00 1`);
    if (compound !== "LYS" || conformers === 1) {
      lines.push(`ATOM C CA . ${compound} A 1 ${position} ${position} A 1.00 1`);
      return;
    }
    for (let letter = 0; letter < conformers; letter++) {
      const altId = String.fromCharCode("A".charCodeAt(0) + letter);
      lines.push(`ATOM C CA ${altId} ${compound} A 1 ${position} ${position} A ${occupancy} 1`);
    }
  });
  lines.push("#", "");
  return lines.join("\n");
}

// The researchers' example: "a lysine with more than three conformations" is
// residue_type=LYS&residue_conformers_min=4.
test("should find models by their residues' conformers with the panel, never an ensemble, as the API does", async ({
  page,
  browser,
  request,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given one entry with three models, whose mmCIF files the coordinate-index job has read
  const resolution = uniqueResolution();
  const entryId = await createActiveEntry(submitterApi, reviewerApi, `43b residues ${runTag}`, {
    resolution: Number(resolution),
  });
  const seeds = {
    fourConformerLysine: { modelType: "Multiconformer", file: mmcifWithLysines(1, 4) },
    twoTwoConformerLysines: { modelType: "Multiconformer", file: mmcifWithLysines(2, 2) },
    ensemble: { modelType: "Ensemble", file: mmcifWithLysines(1, 4) },
  } as const;
  const models: Record<keyof typeof seeds, string> = { fourConformerLysine: "", twoTwoConformerLysines: "", ensemble: "" };
  for (const [name, seed] of Object.entries(seeds) as [keyof typeof seeds, (typeof seeds)[keyof typeof seeds]][]) {
    const created = await createActiveModelWithFile(submitterApi, reviewerApi, entryId, {
      title: `43b ${name} ${runTag}`,
      modelType: seed.modelType,
      rFree: 0.2,
      uploadedMmcif: seed.file,
    });
    await storeFile(created.modelFile.uri, seed.file);
    models[name] = created.modelId;
  }
  await runCoordinateIndexJob();
  const resolutionQuery = `resolution_min=${resolution}&resolution_max=${resolution}`;
  // (the job read all three files, the ensemble's too: each has its protein chain)
  const read = await apiSearch(request, `${resolutionQuery}&protein_chains_min=1`);
  expect(read.ids.sort()).toEqual(Object.values(models).sort());
  await page.goto(`/browse?${resolutionQuery}`);
  await expect(page.getByText("3 models match these filters", { exact: true })).toBeVisible();
  const panel = page.getByRole("search", { name: "Filter models" });
  // The Model group, which holds the block, is open from the start.
  const residues = panel.getByRole("group", { name: "Residues" });
  const conformersAtLeast = residues.getByRole("textbox", { name: /^With at least/ });
  const residuesAtLeast = residues.getByRole("textbox", { name: /^At least/ });

  // then before a residue type, the counts wait for one
  await expect(residues.getByText("Add a residue type to count its conformers and residues.", { exact: true })).toBeVisible();
  await expect(conformersAtLeast).toHaveCount(0);

  // when the reader types a residue type, lower case and not yet added, and asks for four conformers
  await residues.getByRole("textbox", { name: "Residue type" }).fill("lys");
  await conformersAtLeast.fill("4");
  await panel.getByRole("button", { name: "Apply filters" }).click();

  // then the URL holds the API's parameters, the type upper case, and only the
  // multiconformer model's lysine matches: the ensemble's never does
  await expect(page).toHaveURL(`/browse?${resolutionQuery}&residue_type=LYS&residue_conformers_min=4`);
  await expect(page.getByText("1 model matches these filters", { exact: true })).toBeVisible();
  expect(await resultModelIds(page)).toEqual([models.fourConformerLysine]);
  const four = await apiSearch(request, searchQuery(page));
  expect(four).toEqual({ ids: [models.fourConformerLysine], total: { count: 1, exact: true } });

  // when two lysines with two conformers or more are asked for
  await conformersAtLeast.fill("2");
  await residuesAtLeast.fill("2");
  await panel.getByRole("button", { name: "Apply filters" }).click();

  // then only the model with two such lysines matches
  await expect(page).toHaveURL(`/browse?${resolutionQuery}&residue_type=LYS&residue_conformers_min=2&residues_min=2`);
  await expect(page.getByText("1 model matches these filters", { exact: true })).toBeVisible();
  expect(await resultModelIds(page)).toEqual([models.twoTwoConformerLysines]);
  const query = searchQuery(page);
  const two = await apiSearch(request, query);
  expect(two).toEqual({ ids: [models.twoTwoConformerLysines], total: { count: 1, exact: true } });

  // and a new visitor with the same URL sees the same search
  const shared = await browser.newPage();
  try {
    await shared.goto(`/browse?${query}`);
    const sharedResidues = shared.getByRole("search", { name: "Filter models" }).getByRole("group", { name: "Residues" });
    await expect(sharedResidues.getByText("LYS", { exact: true })).toBeVisible();
    await expect(sharedResidues.getByRole("textbox", { name: /^With at least/ })).toHaveValue("2");
    await expect(sharedResidues.getByRole("textbox", { name: /^At least/ })).toHaveValue("2");
    await expect(shared.getByText("1 model matches these filters", { exact: true })).toBeVisible();
    expect(await resultModelIds(shared)).toEqual(two.ids);
  } finally {
    await shared.close();
  }
});

test("should find models by their entry's crystal with the panel, and restore a shared crystal search as the API runs it", async ({
  page,
  browser,
  request,
  submitterApi,
  reviewerApi,
  runTag,
}) => {
  // given two entries of one resolution: one collected cold, one at room temperature
  const resolution = uniqueResolution();
  const cryoEntry = await createActiveEntry(submitterApi, reviewerApi, `Crystal cryo ${runTag}`, {
    resolution: Number(resolution),
    space_group: "P 21 21 21",
    crystallography: {
      crystals: [{ id: "1", growth: { ph: 6.5 }, diffractions: [{ id: "1", temperature_kelvin: 100 }] }],
    },
  });
  const roomTemperatureEntry = await createActiveEntry(submitterApi, reviewerApi, `Crystal room temperature ${runTag}`, {
    resolution: Number(resolution),
    space_group: "C 1 2 1",
    crystallography: {
      crystals: [{ id: "1", growth: { ph: 8 }, diffractions: [{ id: "1", temperature_kelvin: 293 }] }],
    },
  });
  const cryoModel = await createActiveModel(submitterApi, reviewerApi, cryoEntry, {
    title: `Crystal cryo model ${runTag}`,
    modelType: "Multiconformer",
    rFree: 0.2,
  });
  const roomTemperatureModel = await createActiveModel(submitterApi, reviewerApi, roomTemperatureEntry, {
    title: `Crystal room temperature model ${runTag}`,
    modelType: "Multiconformer",
    rFree: 0.2,
  });
  const resolutionQuery = `resolution_min=${resolution}&resolution_max=${resolution}`;
  await page.goto("/browse");
  const panel = page.getByRole("search", { name: "Filter models" });

  // when the space group is typed without its spaces and applied without Add
  await panel.getByLabel("Resolution minimum").fill(resolution);
  await panel.getByLabel("Resolution maximum").fill(resolution);
  await panel.getByLabel("Space group", { exact: true }).fill("p212121");
  await panel.getByRole("button", { name: "Apply filters" }).click();

  // then the URL holds the value as typed, and the API reads it ignoring case and spaces
  await expect(page).toHaveURL(`/browse?${resolutionQuery}&space_group=p212121`);
  await expect(page.getByText("1 model matches these filters", { exact: true })).toBeVisible();
  expect(await resultModelIds(page)).toEqual([cryoModel]);
  const bySpaceGroup = await apiSearch(request, searchQuery(page));
  expect(bySpaceGroup.ids).toEqual([cryoModel]);

  // when the search is narrowed to a collection temperature and a growth pH instead
  await panel.getByRole("button", { name: "Remove p212121 from Space group" }).click();
  await panel.getByLabel("Collection temperature minimum").fill("270");
  await panel.getByLabel("Collection temperature maximum").fill("310");
  await panel.getByLabel("Growth pH minimum").fill("7");
  await panel.getByRole("button", { name: "Apply filters" }).click();

  // then only the room temperature entry's model matches
  const crystalQuery = `${resolutionQuery}&collection_temperature_min=270&collection_temperature_max=310&growth_ph_min=7`;
  await expect(page).toHaveURL(`/browse?${crystalQuery}`);
  await expect(page.getByText("1 model matches these filters", { exact: true })).toBeVisible();
  expect(await resultModelIds(page)).toEqual([roomTemperatureModel]);
  expect((await apiSearch(request, crystalQuery)).ids).toEqual([roomTemperatureModel]);

  // and a new visitor with the same URL sees the same search in the panel
  const shared = await browser.newPage();
  try {
    await shared.goto(`/browse?${crystalQuery}`);
    const sharedPanel = shared.getByRole("search", { name: "Filter models" });
    await expect(sharedPanel.getByLabel("Collection temperature minimum")).toHaveValue("270");
    await expect(sharedPanel.getByLabel("Collection temperature maximum")).toHaveValue("310");
    await expect(sharedPanel.getByLabel("Growth pH minimum")).toHaveValue("7");
    expect(await resultModelIds(shared)).toEqual([roomTemperatureModel]);
  } finally {
    await shared.close();
  }
});
