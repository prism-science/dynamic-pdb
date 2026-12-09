import type { components } from "@/lib/api/schema.gen";
import { entryIdentity } from "@/lib/entry-label";
import { modelTitle } from "@/lib/model-metrics";
import {
  MODEL_SEARCH_FILTERS,
  filterParameters,
  readIncludeObsolete,
  readModelSearch,
  type ModelSearchCriteria,
  type ModelSearchFilter,
} from "@/lib/model-search";

/**
 * The working selection of the bulk download: what a reader has picked on
 * /browse and on entry pages, kept in the browser until it is downloaded
 * (decision 7). It names models three ways, as POST /v1/selections takes them:
 * models picked one by one, whole searches (every result, every page) and
 * models left out. Saving it freezes it on the server; downloads only use
 * saved selections.
 *
 * Everything here is plain data and pure functions, so the rules can be tested
 * without a browser; the panel's components hold the state.
 */

type Schemas = components["schemas"];

export type FileChoice = Schemas["DownloadFileChoice"];
export type DownloadAttributes = Schemas["DownloadAttributes"];
export type DownloadCounts = Schemas["DownloadCounts"];
export type CreateSelectionBody = Schemas["CreateSelectionRequest"];

/** POST /v1/selections limits, as openapi.yaml documents them. */
export const MAX_PICKED_MODELS = 10_000;
export const MAX_WHOLE_SEARCHES = 10;
export const MAX_LEFT_OUT_MODELS = 10_000;

/** Where the browser keeps the working selection. */
export const SELECTION_STORAGE_KEY = "dynamic-pdb.download-selection";
const SELECTION_STORAGE_VERSION = 1;

/** A selection POST /v1/selections saved. */
export type SavedSelection = {
  id: string;
  modelCount: number;
  entryCount: number;
  createdAt: string;
};

/** An archive request as GET /v1/downloads/{id} returns it. */
export type DownloadSnapshot = {
  id: string;
  attributes: DownloadAttributes;
};

export type StartDownloadInput = {
  /** The working selection as POST /v1/selections takes it. */
  selection: CreateSelectionBody;
  /** A selection saved from this same working selection, to download again without saving. */
  savedSelectionId: string | null;
  fileChoice: FileChoice;
};

/**
 * started: the archive request. failed: why, as the panel explains it. Either
 * way, saved is the selection when this call saved one, so the panel keeps it
 * and a retry reuses it instead of saving the same selection again.
 */
export type StartDownloadResult =
  | { status: "started"; saved: SavedSelection | null; download: DownloadSnapshot }
  | { status: "failed"; saved: SavedSelection | null; problem: DownloadProblem };

/** A model of an entry as the Select menu of its card offers it. */
export type EntryModelChoice = {
  id: string;
  title: string;
  /** The entry's Deposited model: the one that holds the PDB's original mmCIF. */
  deposited: boolean;
};

/** An entry's models for its card's Select menu, or why they could not be read. */
export type EntryModelsResult = { status: "done"; models: EntryModelChoice[] } | { status: "failed"; detail: string };

/** saved: the selection, for the script. failed: why, as the panel explains it. */
export type SaveSelectionResult =
  | { status: "saved"; saved: SavedSelection }
  | { status: "failed"; problem: DownloadProblem };

/** The answer to building a planned archive or retrying a ready one's failed files. */
export type ArchiveActionResult =
  | { status: "done"; download: DownloadSnapshot }
  | { status: "failed"; problem: DownloadProblem };

/** A model as the panel lists it: enough to name it without asking the API. */
export type SelectedModel = {
  id: string;
  title: string;
  entryId: string;
  entryLabel: string;
};

/** A search result as the selection lists it. */
export function selectedModelFromResult(result: Schemas["ModelSearchAttributes"]): SelectedModel {
  return {
    id: result.id,
    title: modelTitle(result),
    entryId: result.entry_id,
    entryLabel: result.entry ? selectedEntryLabel(result.entry) : result.entry_id,
  };
}

/** An entry as the selection names it beside each of its models: "PDB 1ABC (dpdb_…)", or its ID alone. */
export function selectedEntryLabel(entry: Parameters<typeof entryIdentity>[0]): string {
  const identity = entryIdentity(entry);
  return identity.name ? `${identity.name} (${identity.id})` : identity.id;
}

/** A model of an entry that its card's Select menu can pick. */
export type EntryCardModel = SelectedModel & { deposited: boolean };

/**
 * What the Select menu of an entry card does with the entry's models: pick all
 * of them, pick only the Deposited model, or take them all out.
 */
export type EntryPick = "all" | "deposited" | "none";

/**
 * The selection with one entry's models picked as the card's menu asks: the
 * entry's other models are taken out, so "only the Deposited model" means only
 * that one. Models are taken out before any is added, so a pick that swaps one
 * model for another fits whenever its result does. A refused pick (over a
 * limit) changes nothing.
 */
export function withEntryPick(selection: WorkingSelection, models: EntryCardModel[], pick: EntryPick): SelectionChange {
  const removals = models.filter((model) => !isPickedBy(pick, model));
  const additions = models.filter((model) => isPickedBy(pick, model));
  let next = selection;
  for (const model of [...removals, ...additions]) {
    const change = setModelChecked(next, model, isPickedBy(pick, model), null);
    if ("limit" in change) {
      return change;
    }
    next = change.selection;
  }
  return { selection: next };
}

function isPickedBy(pick: EntryPick, model: EntryCardModel): boolean {
  switch (pick) {
    case "all":
      return true;
    case "deposited":
      return model.deposited;
    case "none":
      return false;
    default:
      return unknownValue("entry pick", pick);
  }
}

/** Every result of one search, as GET /v1/models runs it. */
export type WholeSearch = {
  /** The search's query string, as modelSearchQuery writes it. */
  query: string;
  /** The filters in words, for the review list. */
  label: string;
  /** The total the search showed when it was picked. */
  count: number;
  /** False when the total was capped ("10,000+"). */
  countExact: boolean;
};

/** A selection saved from this working selection, reusable while it is unchanged. */
export type FrozenSelection = {
  id: string;
  /** selectionFingerprint of the working selection it was saved from. */
  fingerprint: string;
  modelCount: number;
  entryCount: number;
  createdAt: string;
};

/** The archive the panel is following, and the retries of its failed files, oldest first. */
export type TrackedDownload = {
  id: string;
  selectionId: string;
  fileChoice: FileChoice;
  retryIds: string[];
};

export type WorkingSelection = {
  picked: SelectedModel[];
  searches: WholeSearch[];
  leftOut: SelectedModel[];
  addDepositedModels: boolean;
  frozen: FrozenSelection | null;
  download: TrackedDownload | null;
};

/** Which of the API's limits a change would break. */
export type SelectionLimit = "picked" | "searches" | "left_out";

export type SelectionChange = { selection: WorkingSelection } | { limit: SelectionLimit };

export function emptySelection(): WorkingSelection {
  return {
    picked: [],
    searches: [],
    leftOut: [],
    addDepositedModels: false,
    frozen: null,
    download: null,
  };
}

/** Nothing picked and no whole search: there is nothing to save. */
export function isEmptySelection(selection: WorkingSelection): boolean {
  return selection.picked.length === 0 && selection.searches.length === 0;
}

export function hasWholeSearch(selection: WorkingSelection, query: string): boolean {
  return selection.searches.some((search) => search.query === query);
}

/**
 * Whether a model's checkbox shows checked. searchQuery is the search the
 * model is listed in, or null outside a search (an entry page). A model of a
 * whole search shows checked on that search's results; elsewhere only a model
 * picked by itself does, since the browser cannot know every search's results.
 */
export function isModelChecked(
  selection: WorkingSelection,
  modelId: string,
  searchQuery: string | null,
): boolean {
  if (selection.leftOut.some((model) => model.id === modelId)) {
    return false;
  }
  if (selection.picked.some((model) => model.id === modelId)) {
    return true;
  }
  return searchQuery !== null && hasWholeSearch(selection, searchQuery);
}

/**
 * Checks or unchecks one model. On the results of a whole search, unchecking
 * leaves the model out (exclude_model_ids) and checking takes it back;
 * elsewhere checking picks it and unchecking removes it.
 */
export function setModelChecked(
  selection: WorkingSelection,
  model: SelectedModel,
  checked: boolean,
  searchQuery: string | null,
): SelectionChange {
  const inWholeSearch = searchQuery !== null && hasWholeSearch(selection, searchQuery);
  const picked = selection.picked.filter((item) => item.id !== model.id);
  const leftOut = selection.leftOut.filter((item) => item.id !== model.id);
  if (checked) {
    if (inWholeSearch) {
      return { selection: { ...selection, leftOut } };
    }
    if (picked.length >= MAX_PICKED_MODELS) {
      return { limit: "picked" };
    }
    return { selection: { ...selection, picked: [...picked, model], leftOut } };
  }
  if (inWholeSearch) {
    if (leftOut.length >= MAX_LEFT_OUT_MODELS) {
      return { limit: "left_out" };
    }
    return { selection: { ...selection, picked, leftOut: [...leftOut, model] } };
  }
  return { selection: { ...selection, picked } };
}

/** Selects every result of a search, however many pages it has. */
export function addWholeSearch(selection: WorkingSelection, search: WholeSearch): SelectionChange {
  if (hasWholeSearch(selection, search.query)) {
    return { selection };
  }
  if (selection.searches.length >= MAX_WHOLE_SEARCHES) {
    return { limit: "searches" };
  }
  return { selection: { ...selection, searches: [...selection.searches, search] } };
}

export function removeWholeSearch(selection: WorkingSelection, query: string): WorkingSelection {
  return { ...selection, searches: selection.searches.filter((search) => search.query !== query) };
}

export function removePicked(selection: WorkingSelection, modelId: string): WorkingSelection {
  return { ...selection, picked: selection.picked.filter((model) => model.id !== modelId) };
}

/** Takes a left-out model back into the selection. */
export function removeLeftOut(selection: WorkingSelection, modelId: string): WorkingSelection {
  return { ...selection, leftOut: selection.leftOut.filter((model) => model.id !== modelId) };
}

export function withAddDepositedModels(
  selection: WorkingSelection,
  addDepositedModels: boolean,
): WorkingSelection {
  return { ...selection, addDepositedModels };
}

export function withFrozen(selection: WorkingSelection, frozen: FrozenSelection): WorkingSelection {
  return { ...selection, frozen };
}

export function withDownload(
  selection: WorkingSelection,
  download: TrackedDownload | null,
): WorkingSelection {
  return { ...selection, download };
}

/** Adds a retry archive to the archive being followed (once, in the order asked). */
export function withRetry(selection: WorkingSelection, retryId: string): WorkingSelection {
  const download = selection.download;
  if (download === null || download.id === retryId || download.retryIds.includes(retryId)) {
    return selection;
  }
  return { ...selection, download: { ...download, retryIds: [...download.retryIds, retryId] } };
}

/** Empties the selection. The archive being followed stays: it is the reader's. */
export function clearedSelection(selection: WorkingSelection): WorkingSelection {
  return { ...emptySelection(), download: selection.download };
}

export function limitMessage(limit: SelectionLimit): string {
  switch (limit) {
    case "picked":
      return `A selection can hold at most ${MAX_PICKED_MODELS.toLocaleString("en-US")} models picked one by one. Select all results of a search instead.`;
    case "searches":
      return `A selection can hold at most ${MAX_WHOLE_SEARCHES} whole searches. Remove one first.`;
    case "left_out":
      return `A selection can leave out at most ${MAX_LEFT_OUT_MODELS.toLocaleString("en-US")} models. Narrow the search instead.`;
    default:
      return unknownValue("selection limit", limit);
  }
}

/** The POST /v1/selections body of a working selection. */
export function selectionRequest(selection: WorkingSelection): CreateSelectionBody {
  return {
    model_ids: selection.picked.map((model) => model.id),
    searches: selection.searches.map((search) => search.query),
    exclude_model_ids: selection.leftOut.map((model) => model.id),
    add_deposited_models: selection.addDepositedModels,
  };
}

/** What the saved selection depends on, in a fixed order, so equal selections compare equal. */
export function selectionFingerprint(selection: WorkingSelection): string {
  const request = selectionRequest(selection);
  return JSON.stringify([
    [...(request.model_ids ?? [])].sort(),
    [...(request.searches ?? [])].sort(),
    [...(request.exclude_model_ids ?? [])].sort(),
    request.add_deposited_models,
  ]);
}

/** The saved selection to download again, while the working selection is unchanged. */
export function reusableSelectionId(selection: WorkingSelection): string | null {
  if (selection.frozen === null) {
    return null;
  }
  return selection.frozen.fingerprint === selectionFingerprint(selection) ? selection.frozen.id : null;
}

/**
 * How many models the selection holds, as far as the browser can tell. Whole
 * searches count as they did when picked, and searches may overlap each other
 * and the picked models, so with any whole search (or the Deposited option) it
 * is an estimate; saving gives the exact count.
 */
export type SelectionSize = {
  models: number;
  approximate: boolean;
  /** A whole search's total was capped: the selection holds more than models. */
  atLeast: boolean;
};

export function selectionSize(selection: WorkingSelection): SelectionSize {
  const leftOutIds = new Set(selection.leftOut.map((model) => model.id));
  const pickedKept = selection.picked.filter((model) => !leftOutIds.has(model.id)).length;
  if (selection.searches.length === 0) {
    // Only picked models: left-out models count only where they were picked.
    return { models: pickedKept, approximate: selection.addDepositedModels, atLeast: false };
  }
  const capped = selection.searches.filter((search) => !search.countExact);
  if (capped.length > 0) {
    // Searches may overlap, so only the largest capped search is sure: it holds
    // more than its capped count, less any left-out models it may contain.
    const largest = Math.max(...capped.map((search) => search.count));
    return { models: Math.max(0, largest - selection.leftOut.length), approximate: true, atLeast: true };
  }
  const fromSearches = selection.searches.reduce((sum, search) => sum + search.count, 0);
  return {
    models: Math.max(0, pickedKept + fromSearches - selection.leftOut.length),
    approximate: true,
    atLeast: false,
  };
}

/** "1 model", "12 models", "about 1,234 models", "more than 10,000 models". */
export function selectionSizeText(size: SelectionSize): string {
  const count = size.models.toLocaleString("en-US");
  const noun = size.models === 1 ? "model" : "models";
  if (size.atLeast) {
    // A whole search the API did not count.
    return size.models === 0 ? "an uncounted number of models" : `more than ${count} ${noun}`;
  }
  return size.approximate ? `about ${count} ${noun}` : `${count} ${noun}`;
}

/** The filters of a search in words: "Model type: Ensemble · R-free ≤ 0.2". */
export function wholeSearchLabel(criteria: ModelSearchCriteria): string {
  const parts: string[] = [];
  for (const filter of MODEL_SEARCH_FILTERS) {
    const part = filterPhrase(filter, criteria);
    if (part !== null) {
      parts.push(part);
    }
  }
  return parts.length > 0 ? parts.join(" · ") : "Every model";
}

function filterPhrase(filter: ModelSearchFilter, criteria: ModelSearchCriteria): string | null {
  const valuesOf = (parameter: string) =>
    criteria.filter(([name]) => name === parameter).map(([, value]) => value);
  switch (filter.kind) {
    case "text_list": {
      const values = valuesOf(filter.parameter);
      return values.length > 0 ? `${filter.label}: ${values.join(", ")}` : null;
    }
    case "choice_list": {
      const values = valuesOf(filter.parameter).map(
        (value) => filter.choices.find((choice) => choice.value === value)?.label ?? value,
      );
      return values.length > 0 ? `${filter.label}: ${values.join(", ")}` : null;
    }
    case "range": {
      const [minimum] = valuesOf(filter.minParameter);
      const [maximum] = valuesOf(filter.maxParameter);
      const unit = filter.unit ? ` ${filter.unit}` : "";
      if (minimum !== undefined && maximum !== undefined) {
        return `${filter.label} ${minimum}–${maximum}${unit}`;
      }
      if (minimum !== undefined) {
        return `${filter.label} ≥ ${minimum}${unit}`;
      }
      if (maximum !== undefined) {
        return `${filter.label} ≤ ${maximum}${unit}`;
      }
      return null;
    }
    case "yes_no": {
      const [value] = valuesOf(filter.parameter);
      if (value === undefined) {
        return null;
      }
      return value === "true" ? filter.yesLabel : value === "false" ? filter.noLabel : `${filter.label}: ${value}`;
    }
    case "option": {
      const [value] = valuesOf(filter.parameter);
      return value === "true" ? filter.label : null;
    }
    case "number": {
      const [value] = valuesOf(filter.parameter);
      return value === undefined ? null : filter.label.replace("…", value);
    }
    case "one_of": {
      const [value] = valuesOf(filter.parameter);
      if (value === undefined) {
        return null;
      }
      const choice = filter.choices.find((item) => item.value === value);
      return `${filter.label}: ${choice?.label ?? value}`;
    }
    default:
      return unknownValue("model search filter kind", (filter as { kind: never }).kind);
  }
}

/** The whole search of a page's query string, labelled; the label says when it includes obsolete entries. */
export function wholeSearchFromQuery(query: string, count: number, countExact: boolean): WholeSearch {
  const params = new URLSearchParams(query);
  const label = wholeSearchLabel(readModelSearch(params));
  return {
    query,
    label: readIncludeObsolete(params) ? `${label} · obsolete entries included` : label,
    count,
    countExact,
  };
}

/**
 * Reads the stored working selection. Anything unreadable (another version, a
 * hand-edited value, a broken write) is dropped: problem "unreadable" lets the
 * panel say so instead of starting empty without a word.
 */
export function parseStoredSelection(raw: string | null): {
  selection: WorkingSelection;
  problem: "none" | "unreadable";
} {
  if (raw === null) {
    return { selection: emptySelection(), problem: "none" };
  }
  try {
    const value: unknown = JSON.parse(raw);
    const stored = storedSelection(value);
    if (stored !== null) {
      return { selection: stored, problem: "none" };
    }
  } catch {
    // Falls through to unreadable.
  }
  return { selection: emptySelection(), problem: "unreadable" };
}

export function serializeSelection(selection: WorkingSelection): string {
  return JSON.stringify({ version: SELECTION_STORAGE_VERSION, ...selection });
}

function storedSelection(value: unknown): WorkingSelection | null {
  if (!isRecord(value) || value.version !== SELECTION_STORAGE_VERSION) {
    return null;
  }
  const picked = listOf(value.picked, selectedModel);
  const searches = listOf(value.searches, wholeSearch);
  const leftOut = listOf(value.leftOut, selectedModel);
  const frozen = value.frozen === null ? null : frozenSelection(value.frozen);
  const download = value.download === null ? null : trackedDownload(value.download);
  if (
    picked === null ||
    searches === null ||
    leftOut === null ||
    typeof value.addDepositedModels !== "boolean" ||
    (value.frozen !== null && frozen === null) ||
    (value.download !== null && download === null) ||
    picked.length > MAX_PICKED_MODELS ||
    searches.length > MAX_WHOLE_SEARCHES ||
    leftOut.length > MAX_LEFT_OUT_MODELS
  ) {
    return null;
  }
  return { picked, searches, leftOut, addDepositedModels: value.addDepositedModels, frozen, download };
}

function selectedModel(value: unknown): SelectedModel | null {
  if (
    !isRecord(value) ||
    !isNonEmptyString(value.id) ||
    typeof value.title !== "string" ||
    !isNonEmptyString(value.entryId) ||
    typeof value.entryLabel !== "string"
  ) {
    return null;
  }
  return { id: value.id, title: value.title, entryId: value.entryId, entryLabel: value.entryLabel };
}

function wholeSearch(value: unknown): WholeSearch | null {
  if (
    !isRecord(value) ||
    typeof value.query !== "string" ||
    typeof value.label !== "string" ||
    !isCount(value.count) ||
    typeof value.countExact !== "boolean"
  ) {
    return null;
  }
  return { query: value.query, label: value.label, count: value.count, countExact: value.countExact };
}

function frozenSelection(value: unknown): FrozenSelection | null {
  if (
    !isRecord(value) ||
    !isNonEmptyString(value.id) ||
    typeof value.fingerprint !== "string" ||
    !isCount(value.modelCount) ||
    !isCount(value.entryCount) ||
    typeof value.createdAt !== "string"
  ) {
    return null;
  }
  return {
    id: value.id,
    fingerprint: value.fingerprint,
    modelCount: value.modelCount,
    entryCount: value.entryCount,
    createdAt: value.createdAt,
  };
}

function trackedDownload(value: unknown): TrackedDownload | null {
  if (
    !isRecord(value) ||
    !isNonEmptyString(value.id) ||
    !isNonEmptyString(value.selectionId) ||
    !isFileChoice(value.fileChoice) ||
    // Archives stored before retries were tracked have no list: none yet.
    (value.retryIds !== undefined && (!Array.isArray(value.retryIds) || !value.retryIds.every(isNonEmptyString)))
  ) {
    return null;
  }
  return {
    id: value.id,
    selectionId: value.selectionId,
    fileChoice: value.fileChoice,
    retryIds: Array.isArray(value.retryIds) ? [...value.retryIds] : [],
  };
}

function listOf<T>(value: unknown, item: (value: unknown) => T | null): T[] | null {
  if (!Array.isArray(value)) {
    return null;
  }
  const items: T[] = [];
  for (const entry of value) {
    const parsed = item(entry);
    if (parsed === null) {
      return null;
    }
    items.push(parsed);
  }
  return items;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isNonEmptyString(value: unknown): value is string {
  return typeof value === "string" && value.trim() !== "";
}

function isCount(value: unknown): value is number {
  return typeof value === "number" && Number.isInteger(value) && value >= 0;
}

/** The file choices of POST /v1/downloads, in the order the panel offers them. */
export const FILE_CHOICES: readonly FileChoice[] = [
  "original_mmcif",
  "modified_coordinates",
  "all_files",
];

export function isFileChoice(value: unknown): value is FileChoice {
  return typeof value === "string" && (FILE_CHOICES as readonly string[]).includes(value);
}

/** A file choice in words: the label and what the archive then holds. */
export function fileChoiceText(choice: FileChoice): { label: string; description: string } {
  switch (choice) {
    case "original_mmcif":
      return {
        label: "Original mmCIF",
        description:
          "The PDB's coordinate file, byte for byte, of each selected model that holds it: usually the Deposited models. Computed models (for example qFit or ensembles) do not hold it.",
      };
    case "modified_coordinates":
      return {
        label: "Modified coordinate files",
        description: "The coordinate files of the selected Dynamic PDB models.",
      };
    case "all_files":
      return {
        label: "All available files",
        description:
          "Every file of the selected models and their entries: coordinates, structure factors, logs, sequences and other files.",
      };
    default:
      return unknownValue("file choice", choice);
  }
}

/**
 * The reuse terms, word for word as the archive's README and manifest say
 * them (researchers' Q7, 17 Nov): CC0 for PDB archive files and Prism's own
 * models only; other people's earlier deposits until they confirm; another
 * repository's files under its terms. The acknowledgement is a request, not a
 * condition (item 10).
 */
export const REUSE_CC0_STATEMENT =
  "PDB archive files and Prism's own models are dedicated to the public domain under CC0 1.0.";
export const REUSE_NOT_CONFIRMED = "Reuse terms not yet confirmed by the depositor";
export const REUSE_REPOSITORY = "See the repository's terms";
export const REUSE_ACKNOWLEDGEMENT =
  "We ask that you acknowledge Dynamic PDB and cite the depositors of the entries you use.";
/** The terms in one paragraph, as the panel and the /download page say them. */
export const REUSE_TERMS = `${REUSE_CC0_STATEMENT} Files deposited by others: ${REUSE_NOT_CONFIRMED}. ${REUSE_ACKNOWLEDGEMENT}`;
export const REUSE_LICENSE_URL = "https://creativecommons.org/publicdomain/zero/1.0/";
/** A file the archive cannot vouch for as it was when the selection was saved (researchers' Q10). */
export const NOT_VERIFIED_AT_SAVE = "not verified against the bytes at save time";

/**
 * Where an archive on its way stands. checking: the worker adds its files up
 * for the preview, before the reader asked for the zip. waiting: the zip is
 * asked for and waits for the worker. writing: the worker writes the zip.
 */
export type ArchiveStage = "checking" | "waiting" | "writing";

/** Where an archive stands, as the panel shows it. */
export type DownloadView =
  | { kind: "in_progress"; stage: ArchiveStage; step: string; preview: PreviewSummary | null }
  /** Planned and waiting for the reader: the preview, then "Build the archive". */
  | { kind: "preview"; preview: PreviewSummary }
  | {
      kind: "ready";
      archiveUrl: string;
      manifestUrl: string | null;
      archiveBytes: number | null;
      archiveSha256: string | null;
      expiresAt: string | null;
      counts: DownloadCounts | null;
      /** Failed files a retry may fetch again (read_failed). */
      retryableFiles: number;
      /** Set on a retry: the archive whose failed files it fetches again. */
      retryOf: string | null;
      /** What it holds, as the worker planned it; the panel's Details show it. */
      preview: PreviewSummary | null;
    }
  /** Over the size limit, so never built; the preview says what it would hold. */
  | { kind: "blocked"; message: string; preview: PreviewSummary | null; maxArchiveBytes: number }
  /** retryOf: set on a retry, whose parent can be asked to retry its failed files again. */
  | { kind: "failed"; message: string; retryOf: string | null }
  | { kind: "expired"; message: string; retryOf: string | null };

/** Whether the panel keeps asking for news of an archive. */
export function downloadInProgress(view: DownloadView): boolean {
  return view.kind === "in_progress";
}

/**
 * The panel's view of an archive request. Throws for a status this website
 * does not know, so an API change can never read as a finished download.
 */
export function downloadView(attributes: DownloadAttributes): DownloadView {
  const preview = attributes.preview ? previewSummary(attributes.preview, attributes.max_archive_bytes) : null;
  switch (attributes.status) {
    case "queued":
      return { kind: "in_progress", stage: askedStage(attributes), step: "Waiting for its turn", preview };
    case "planning":
      return { kind: "in_progress", stage: askedStage(attributes), step: "Adding up the files", preview };
    case "planned":
      if (attributes.prepare_requested) {
        return { kind: "in_progress", stage: "waiting", step: "Waiting to be built", preview };
      }
      if (preview === null) {
        throw new Error("a planned archive came without its preview");
      }
      return { kind: "preview", preview };
    case "preparing":
      return { kind: "in_progress", stage: "writing", step: "Writing the zip", preview };
    case "ready":
      if (!attributes.archive_url) {
        throw new Error("a ready archive came without archive_url");
      }
      return {
        kind: "ready",
        archiveUrl: attributes.archive_url,
        manifestUrl: attributes.manifest_url ?? null,
        archiveBytes: attributes.archive_bytes ?? null,
        archiveSha256: attributes.archive_sha256 ?? null,
        expiresAt: attributes.expires_at ?? null,
        counts: attributes.counts ?? null,
        retryableFiles: attributes.retryable_files ?? 0,
        retryOf: attributes.retry_of ?? null,
        preview,
      };
    case "blocked":
      return {
        kind: "blocked",
        message:
          attributes.message ??
          `The files add up to more than ${formatDecimalBytes(attributes.max_archive_bytes)}, the most one archive may hold.`,
        preview,
        maxArchiveBytes: attributes.max_archive_bytes,
      };
    case "failed":
      return {
        kind: "failed",
        message: attributes.message ?? "The archive could not be built.",
        retryOf: attributes.retry_of ?? null,
      };
    case "expired":
      return {
        kind: "expired",
        message: attributes.message ?? "The archive was offered for 7 days and has expired.",
        retryOf: attributes.retry_of ?? null,
      };
    default:
      return unknownValue("download status", attributes.status);
  }
}

export const ARCHIVE_OF_EARLIER_EMPTY = "Nothing is selected now. This archive is of a selection you made earlier.";
export const ARCHIVE_OF_EARLIER_CHANGED = "Made from your earlier selection, not the one above.";

/** The note on an archive of this selection made with other files than the ones chosen now. */
export function archiveOfOtherFilesNote(fileChoice: FileChoice): string {
  return `Made with ${fileChoiceText(fileChoice).label}, not the files chosen above.`;
}

/**
 * Where the panel shows the followed archive, given the selection it shows and
 * the files chosen there (null: none chosen yet, so any files):
 * - none: no archive is followed;
 * - lone: nothing is selected, so the archive is all the panel shows;
 * - current: this selection's archive of these files, in the place of "Get the archive";
 * - earlier: of an earlier selection or of other files, in a row of its own that
 *   never takes the main action.
 */
export type ArchivePlace = "none" | "lone" | "current" | "earlier";

export function archivePlace(selection: WorkingSelection, fileChoice: FileChoice | null): ArchivePlace {
  const download = selection.download;
  if (download === null) {
    return "none";
  }
  if (isEmptySelection(selection)) {
    return "lone";
  }
  if (reusableSelectionId(selection) !== download.selectionId) {
    return "earlier";
  }
  return fileChoice === null || fileChoice === download.fileChoice ? "current" : "earlier";
}

/**
 * Why the followed archive is not the one the panel's selection and files ask
 * for, or null when it is (or no archive is followed).
 */
export function archiveSelectionNote(selection: WorkingSelection, fileChoice: FileChoice | null): string | null {
  const download = selection.download;
  if (download === null) {
    return null;
  }
  const place = archivePlace(selection, fileChoice);
  switch (place) {
    case "none":
    case "current":
      return null;
    case "lone":
      return ARCHIVE_OF_EARLIER_EMPTY;
    case "earlier":
      return reusableSelectionId(selection) === download.selectionId
        ? archiveOfOtherFilesNote(download.fileChoice)
        : ARCHIVE_OF_EARLIER_CHANGED;
    default:
      return unknownValue("archive place", place);
  }
}

/**
 * What an archive in the earlier row still offers, besides downloading it once
 * ready, so moving it out of the main place takes none of its actions away:
 * - retry: ready, with failed files a retry may fetch;
 * - build: planned without being built (asked for before one click built it);
 * - script: over the size limit, so only the script gets its files;
 * - renew: the first archive failed or expired, so it can be asked for again;
 * - retry_again: a retry failed or expired, so the archive it retries is asked again;
 * - none: on its way, or ready with nothing to retry.
 */
export type EarlierArchiveAction =
  | { kind: "none" }
  | { kind: "retry"; files: number }
  | { kind: "build" }
  | { kind: "script" }
  | { kind: "renew" }
  | { kind: "retry_again"; retryOf: string };

export function earlierArchiveAction(view: DownloadView): EarlierArchiveAction {
  switch (view.kind) {
    case "in_progress":
      return { kind: "none" };
    case "ready":
      return view.retryableFiles > 0 ? { kind: "retry", files: view.retryableFiles } : { kind: "none" };
    case "preview":
      return view.preview.overLimit ? { kind: "script" } : { kind: "build" };
    case "blocked":
      return { kind: "script" };
    case "failed":
    case "expired":
      return view.retryOf !== null ? { kind: "retry_again", retryOf: view.retryOf } : { kind: "renew" };
    default:
      throw new Error(`unknown archive view: ${String((view as { kind: never }).kind)}`);
  }
}

/** Before the zip is written: waiting when it is asked for, checking while only its preview is. */
function askedStage(attributes: DownloadAttributes): ArchiveStage {
  return attributes.prepare_requested ? "waiting" : "checking";
}

/**
 * What the panel says about an archive on its way, in the place of the button
 * that started it: a title, the step it is at, and, once the zip is asked
 * for, the three steps of the build.
 */
export type ArchiveProgress = {
  title: string;
  /** The step in words, without its trailing ellipsis. */
  step: string;
  /** The build's steps; null while the archive is only checked. */
  track: ArchiveTrackStep[] | null;
};

export type ArchiveTrackStep = { label: string; state: "done" | "current" | "next" };

/** The steps of a build, as the panel's track names them. */
export const BUILD_STEPS = ["Waiting its turn", "Writing the zip", "Ready to download"] as const;

/** Where to find the archive after closing the panel (the bar of search and entry pages). */
export const FOLLOW_ARCHIVE_HELP =
  "You can close this panel and keep browsing: the bar at the bottom of the screen follows the archive.";

/**
 * While the website asks the API for the archive, before its answer: saving
 * the selection first when it is not saved yet.
 */
export function askingProgress(savingSelection: boolean): ArchiveProgress {
  return {
    title: "Building the archive",
    step: savingSelection ? "Saving the selection" : "Asking for the archive",
    track: buildTrack(0),
  };
}

export function archiveProgress(view: Extract<DownloadView, { kind: "in_progress" }>): ArchiveProgress {
  switch (view.stage) {
    case "checking":
      return { title: "Checking the archive", step: view.step, track: null };
    case "waiting":
      return { title: "Building the archive", step: view.step, track: buildTrack(0) };
    case "writing":
      return { title: "Building the archive", step: view.step, track: buildTrack(1) };
    default:
      return unknownValue("archive stage", view.stage);
  }
}

function buildTrack(current: number): ArchiveTrackStep[] {
  return BUILD_STEPS.map((label, index) => ({
    label,
    state: index < current ? "done" : index === current ? "current" : "next",
  }));
}

export type DownloadPreview = Schemas["DownloadPreview"];
export type DownloadSize = Schemas["DownloadSize"];
export type DownloadReasonCode = Schemas["DownloadReasonCode"];
export type DownloadFileAvailability = Schemas["DownloadFileAvailability"];
export type ArtifactType = Schemas["ArtifactType"];

/** L1's preview in words, for the drawer. */
export type PreviewSummary = {
  /** "12 models in 4 entries · 37 files". */
  headline: string;
  modelsWithoutFiles: number;
  byType: { type: ArtifactType; label: string; files: number; size: string }[];
  /** What the 10 GB limit measures: the files the zip takes, before compression. */
  included: string;
  /** Files the zip lists but does not hold; never estimated. */
  linked: string;
  /** The files by the terms they may be reused under, in one line. */
  reuseTerms: string;
  /** Files not verified against the bytes at save time; null when there are none. */
  notVerifiedAtSave: string | null;
  leftOut: { code: DownloadReasonCode; status: DownloadFileAvailability; files: number; text: string }[];
  verification: { verified: number; mismatch: number; notVerified: number };
  relatedDatasets: string | null;
  overLimit: boolean;
  /** The size the limit is checked against, when it is known. */
  includedBytes: number | null;
  maxArchiveBytes: number;
};

export function previewSummary(preview: DownloadPreview, maxArchiveBytes: number): PreviewSummary {
  const records = preview.records;
  const related = preview.related_datasets;
  return {
    headline: [
      `${countWords(records.models, "model")} in ${countWords(records.entries, "entry", "entries")}`,
      countWords(preview.files.total, "file"),
    ].join(" · "),
    modelsWithoutFiles: records.models_without_matching_files,
    byType: preview.files.by_type.map((item) => ({
      type: item.type,
      label: artifactTypeLabel(item.type),
      files: item.files,
      size: sizeText(item.size),
    })),
    included: sizeText(preview.sizes.included),
    linked: sizeText(preview.sizes.linked),
    reuseTerms: reuseTermsLine(preview.reuse_terms),
    notVerifiedAtSave:
      preview.files.not_verified_at_save === 0
        ? null
        : `${countWords(preview.files.not_verified_at_save, "file")} ${NOT_VERIFIED_AT_SAVE}: the SHA-256 was recorded after the selection was saved, or is not recorded`,
    leftOut: preview.files.not_included.map((item) => ({
      code: item.code,
      status: item.status,
      files: item.files,
      text: reasonCodeText(item.code),
    })),
    verification: {
      verified: preview.files.verification.verified,
      mismatch: preview.files.verification.mismatch,
      notVerified: preview.files.verification.not_verified,
    },
    relatedDatasets:
      related.total === 0
        ? null
        : `${countWords(related.total, "related dataset")}, linked in manifest.tsv, never in the zip`,
    overLimit: preview.over_limit,
    includedBytes: preview.sizes.included.kind === "exact" ? (preview.sizes.included.bytes ?? null) : null,
    maxArchiveBytes,
  };
}

/**
 * A size in words, never estimated (researchers' Q9): exact, or the known part
 * plus how many files have no known size, or unknown.
 */
export function sizeText(size: DownloadSize): string {
  switch (size.kind) {
    case "exact":
      return formatDecimalBytes(size.bytes ?? 0);
    case "partial":
      return `${formatDecimalBytes(size.bytes ?? 0)}, plus ${countWords(size.files_size_unknown ?? 0, "file")} of unknown size`;
    case "unknown":
      return "unknown: no file's size is known";
    default:
      return unknownValue("size kind", size.kind);
  }
}

/** The preview's files by reuse terms, in one line. */
export function reuseTermsLine(terms: DownloadPreview["reuse_terms"]): string {
  return [
    `${countWords(terms.cc0, "file")} CC0 1.0`,
    `${countWords(terms.not_confirmed, "file")}: ${REUSE_NOT_CONFIRMED.charAt(0).toLowerCase()}${REUSE_NOT_CONFIRMED.slice(1)}`,
    `${countWords(terms.repository, "file")} held by other repositories (${REUSE_REPOSITORY.charAt(0).toLowerCase()}${REUSE_REPOSITORY.slice(1)})`,
  ].join(" · ");
}

export function artifactTypeLabel(type: ArtifactType): string {
  switch (type) {
    case "model":
      return "Coordinate files";
    case "structure_factors":
      return "Structure factors";
    case "fasta":
      return "Sequences";
    case "other":
      return "Other files";
    default:
      return unknownValue("file type", type);
  }
}

/** Why the archive leaves a file out, in plain words. */
export function reasonCodeText(code: DownloadReasonCode): string {
  switch (code) {
    case "over_copy_limit":
      return "Over 1 GiB: linked, not copied";
    case "copy_failed":
      return "Linked: copying it into Dynamic PDB's storage failed";
    case "copy_off":
      return "Linked: Dynamic PDB keeps no copy of it";
    case "not_checked_yet":
      return "Linked: its checksum is not checked yet";
    case "copied_after_planning":
      return "Linked: copied after this archive was planned; ask again to include it";
    case "stored_file_differs":
      return "Unavailable: the stored file differs from its record";
    case "original_bytes_unavailable":
      return "Unavailable: original bytes unavailable: the source now serves other bytes, and no copy was kept";
    case "source_unreadable":
      return "Unavailable: the source could not be read";
    case "copy_not_in_storage":
      return "Unavailable: no copy in Dynamic PDB's storage";
    case "copy_missing":
      return "Unavailable: Dynamic PDB's copy is missing";
    case "copy_differs":
      return "Unavailable: Dynamic PDB's copy differs from the record";
    case "read_failed":
      return "Unavailable: Dynamic PDB's copy could not be read; a retry may fetch it";
    default:
      return unknownValue("reason code", code);
  }
}

/** A manifest availability in words. */
export function availabilityText(status: DownloadFileAvailability): string {
  switch (status) {
    case "included":
      return "included";
    case "linked":
      return "linked";
    case "unavailable":
      return "unavailable";
    default:
      return unknownValue("file availability", status);
  }
}

export type SelectionModelFiles = Schemas["SelectionModelAttributes"];
type SelectionFileRecord = Schemas["SelectionFile"];

/** One file of a saved selection with its last check, as the drawer lists it (researchers' Q10). */
export type SelectionFileCheck = {
  fileId: string;
  name: string;
  /** The checksum job's last check, in words. */
  check: string;
  /** True when the file is not verified against the bytes at save time. */
  notVerifiedAtSave: boolean;
  /** Its reuse terms, in words. */
  terms: string;
};

/** A saved selection's model with each file's last check. */
export type SelectionModelFileChecks = {
  modelId: string;
  entryId: string;
  files: SelectionFileCheck[];
};

/** The models of one page of GET /v1/selections/{id}/models, with each file's last check. */
export function selectionFileChecks(models: SelectionModelFiles[]): SelectionModelFileChecks[] {
  return models.map((model) => ({
    modelId: model.model_id,
    entryId: model.entry_id,
    files: model.files.map((file) => ({
      fileId: file.id,
      name: file.name,
      check: checksumText(file.checksum),
      notVerifiedAtSave: isNotVerifiedAtSave(file),
      terms: reuseTermsText(file.reuse_terms),
    })),
  }));
}

/**
 * The checksum job's last check of a file, in words, with its time in UTC. A
 * check compares the bytes with the recorded SHA-256 and size together, so a
 * mismatch may be either.
 */
export function checksumText(checksum: SelectionFileRecord["checksum"]): string {
  const when = checksum.checked_at ? `checked ${utcMinute(checksum.checked_at)}` : "checked";
  switch (checksum.status) {
    case "verified":
      return `${capitalizeFirst(when)}: the bytes match the record`;
    case "mismatch":
      return `${capitalizeFirst(when)}: the bytes differ from the record (SHA-256 or size)`;
    case "failed":
      return `${capitalizeFirst(when)}: could not be read`;
    case "pending":
      return "Not checked yet";
    default:
      return unknownValue("checksum status", checksum.status);
  }
}

/**
 * Whether a file is not verified against the bytes at save time: its SHA-256
 * was recorded after the selection was saved, or is not recorded (Q10).
 */
export function isNotVerifiedAtSave(file: SelectionFileRecord): boolean {
  switch (file.recorded_sha256_source) {
    case "declared":
    case "computed":
      return file.recorded_after_save;
    case "not_recorded":
      return true;
    default:
      return unknownValue("sha256 source", file.recorded_sha256_source);
  }
}

/** A file's reuse terms in words, as the archive's manifest says them. */
export function reuseTermsText(terms: SelectionFileRecord["reuse_terms"]): string {
  switch (terms) {
    case "cc0":
      return "CC0 1.0";
    case "not_confirmed":
      return REUSE_NOT_CONFIRMED;
    case "repository":
      return REUSE_REPOSITORY;
    default:
      return unknownValue("reuse terms", terms);
  }
}

/** "2026-11-15 09:30 UTC". */
function utcMinute(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) {
    throw new Error(`unreadable time: ${value}`);
  }
  return `${date.toISOString().slice(0, 16).replace("T", " ")} UTC`;
}

function capitalizeFirst(text: string): string {
  return text.charAt(0).toUpperCase() + text.slice(1);
}

function countWords(count: number, singular: string, plural = `${singular}s`): string {
  return `${count.toLocaleString("en-US")} ${count === 1 ? singular : plural}`;
}

/** Each manifest status in words, for the counts of a ready archive. */
export function countLines(counts: DownloadCounts): { key: keyof DownloadCounts; count: number; text: string }[] {
  const keys: (keyof DownloadCounts)[] = ["included", "linked", "unavailable"];
  return keys.map((key) => ({ key, count: counts[key], text: countText(key) }));
}

function countText(key: keyof DownloadCounts): string {
  switch (key) {
    case "included":
      return "in the zip, each checked against its recorded SHA-256";
    case "linked":
      return "linked: no copy here (for example over 1 GiB); manifest.tsv gives the source and the recorded SHA-256";
    case "unavailable":
      return "unavailable: cannot be read in their recorded form, including those whose original bytes are gone";
    default:
      return unknownValue("download count", key);
  }
}

/** Bytes in decimal units, as the 10 GB limit is (10 GB = 10,000,000,000 bytes). */
export function formatDecimalBytes(bytes: number): string {
  const units = ["bytes", "kB", "MB", "GB", "TB"];
  let value = bytes;
  let unit = 0;
  while (value >= 1000 && unit < units.length - 1) {
    value /= 1000;
    unit += 1;
  }
  if (unit === 0) {
    return bytes === 1 ? "1 byte" : `${bytes} bytes`;
  }
  const rounded = value >= 100 ? Math.round(value) : Math.round(value * 10) / 10;
  return `${rounded} ${units[unit]}`;
}

function unknownValue(what: string, value: never): never {
  throw new Error(`unknown ${what}: ${String(value)}`);
}

/** Why saving the selection, asking for its archive or reading the archive did not work. */
export type DownloadProblemCode =
  | "off"
  | "empty"
  | "too_large"
  | "forbidden"
  | "invalid"
  | "not_found"
  | "rate_limited"
  | "selection_busy"
  | "busy"
  | "full"
  | "timeout"
  | "unreachable"
  | "not_preparable"
  | "nothing_to_retry"
  | "not_retryable"
  | "failed";

export type DownloadProblem = {
  code: DownloadProblemCode;
  /** The API's own words, when it sent any. */
  detail: string | null;
  retryAfterSeconds: number | null;
};

/** A problem as the panel says it: a heading and what to do. */
export function problemMessage(problem: DownloadProblem): { title: string; body: string } {
  const wait = waitPhrase(problem.retryAfterSeconds);
  switch (problem.code) {
    case "off":
      return { title: "Bulk download is turned off", body: "This server does not offer bulk download right now." };
    case "empty":
      return {
        title: "Nothing to download",
        body: "No published model matches the selection any more. Change the selection and try again.",
      };
    case "too_large":
      return {
        title: "The selection is too large",
        body: problem.detail ?? "More models matched than one selection may hold. Narrow the searches.",
      };
    case "forbidden":
      return {
        title: "A search uses a filter only reviewers may use",
        body: problem.detail ?? "Remove that search, or sign in as a reviewer.",
      };
    case "invalid":
      return { title: "The selection could not be saved", body: problem.detail ?? "The API refused the request." };
    case "not_found":
      return { title: "The archive is gone", body: "No archive request has this ID any more. Start the download again." };
    case "rate_limited":
      return { title: "Too many requests", body: `Try again ${wait}.` };
    case "selection_busy":
      return {
        title: "Archives of this selection are still being built",
        body: `Wait for one to finish, then try again ${wait}.`,
      };
    case "busy":
      return { title: "The server is busy", body: `It is building as many archives as it takes. Try again ${wait}.` };
    case "full":
      return {
        title: "No space for new selections",
        body: "The space for saved selections is used up. Try again later.",
      };
    case "timeout":
      return {
        title: "Saving took too long",
        body: `Narrow the searches, for example with a model type or a resolution range, and try again ${wait}.`,
      };
    case "unreachable":
      return { title: "The server could not be reached", body: "Check your connection and try again." };
    case "not_preparable":
      return {
        title: "This archive can no longer be built",
        body: problem.detail ?? "It is blocked, failed or expired. Get the archive again for a new one.",
      };
    case "nothing_to_retry":
      return {
        title: "No failed file can be fetched again",
        body: "A retry fetches only files whose stored copy could not be read; the others are listed with their reason.",
      };
    case "not_retryable":
      return {
        title: "This archive cannot be retried",
        body: problem.detail ?? "Only a ready archive that has not expired can be retried.",
      };
    case "failed":
      return { title: "Something went wrong", body: problem.detail ?? "Try again in a moment." };
    default:
      return unknownValue("download problem", problem.code);
  }
}

function waitPhrase(seconds: number | null): string {
  if (seconds === null || seconds <= 0) {
    return "in a few seconds";
  }
  return seconds === 1 ? "in 1 second" : `in ${seconds} seconds`;
}
