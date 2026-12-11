import { METRIC_FIELDS } from "@/app/components/entry-form/types";
import {
  artifactLevelValues,
  metricKeyValues,
  modelPurposeValues,
  modelSearchSourceValues,
  proteinChainModeValues,
  structureMethodValues,
  structureModelTypeValues,
  type components,
  type operations,
} from "@/lib/api/schema.gen";

/**
 * The model search on /browse: which filters the panel offers and how a search
 * travels between the panel, the page's URL and GET /v1/models.
 *
 * One rule holds it together: the website's filter parameters are the API's,
 * with the same names and the same repeated form, and the page forwards their
 * values exactly as the URL holds them. So /browse?model_type=Ensemble&r_free_max=0.2
 * runs GET /v1/models?model_type=Ensemble&r_free_max=0.2, a shared URL restores
 * the same search, and the API's 400 explains a hand-edited value the API
 * refuses.
 *
 * New filters (chains, residues) are new entries in MODEL_SEARCH_FILTERS; the
 * panel renders them from there.
 */

type Schemas = components["schemas"];
type ModelListQuery = NonNullable<operations["listModelsAcrossEntries"]["parameters"]["query"]>;

/** GET /v1/models parameters that page the list rather than filter it. */
export const MODEL_LIST_PAGING_PARAMETERS = ["limit", "offset", "cursor"] as const;

/**
 * Brings back the entries the PDB removed from its archive (obsolete, withdrawn,
 * removed or transferred), which the entry list and the model search leave out
 * by default. It is a browse option, not a filter: on its own it keeps /browse
 * the entry list, and it travels with the filters to GET /v1/models and to a
 * selected search.
 */
export const INCLUDE_OBSOLETE_PARAMETER = "include_obsolete" as const satisfies keyof ModelListQuery;

/** A filter parameter of GET /v1/models: every query parameter but paging and include_obsolete. */
export type ModelSearchParameter = Exclude<
  keyof ModelListQuery,
  (typeof MODEL_LIST_PAGING_PARAMETERS)[number] | typeof INCLUDE_OBSOLETE_PARAMETER
>;

/**
 * GET /v1/models filters the panel does not offer yet: the related dataset
 * filters, which are on, but whose panel controls are not built yet, and the
 * archive annotation filters, which are off on dev and production until the
 * annotation fill is done there. A filter with a server switch of its own
 * answers 400 until it is on, so it waits here until its switch-on PR adds its
 * controls.
 */
export const MODEL_SEARCH_PARAMETERS_NOT_OFFERED = [
  "has_related_datasets",
  "related_dataset_relation",
  "release_date_min",
  "release_date_max",
  "classification",
  "polymer_entity_types",
  "oligomeric_state",
  "molecular_weight_min",
  "molecular_weight_max",
  "host_organism",
  "taxon_id",
  "pfam",
  "enzyme_class",
] as const satisfies readonly ModelSearchParameter[];

export type FilterGroupId = "entry" | "model" | "scores" | "review";

export const FILTER_GROUPS: readonly { id: FilterGroupId; label: string }[] = [
  { id: "entry", label: "Entry" },
  { id: "model", label: "Model" },
  { id: "scores", label: "Scores" },
  { id: "review", label: "Review" },
];

export type FilterChoice = { value: string; label: string };

/**
 * Filters that work together and show as one block inside their group, under
 * the block's label: the crystal filters, the protein chain filters, the
 * residue filters.
 */
export type FilterBlockId = "crystal" | "protein_chains" | "residues";

export const FILTER_BLOCKS: Readonly<Record<FilterBlockId, { label: string; help: string }>> = {
  crystal: {
    label: "Crystal",
    help:
      "As the entry records its crystals. With several crystals or diffraction datasets, one within both " +
      "ends of a range is enough. An entry without the value never matches.",
  },
  protein_chains: {
    label: "Protein chains",
    help:
      "Chains of the coordinate file's first model; each copy of a chain counts. Lengths are deposited " +
      "sequence lengths, residues without coordinates included. A file not read yet never matches.",
  },
  residues: {
    label: "Residues",
    help:
      "Residues of the coordinate file's first model. A conformer is an alternate position with at least " +
      "0.1 occupancy on a heavy atom; a residue without one has 1. Two residue types at one position count " +
      "separately. Ensembles never match, nor does a file not read yet.",
  },
};

/**
 * Parameters a filter means nothing without: the API answers 400 for it alone.
 * The panel shows the filter only once one of them has a value, and Apply drops
 * its value otherwise.
 */
export type FilterRequirement = {
  anyOf: readonly ModelSearchParameter[];
  /** Shown in the filter's place while none has a value. */
  hint: string;
};

type FilterBase = {
  /** Unique key of the control; the parameter name for one-parameter filters. */
  id: string;
  group: FilterGroupId;
  label: string;
  /** One line under the label, when the label alone could mislead. */
  help?: string;
  /** The block the filter shows in; consecutive filters of a block show together. */
  block?: FilterBlockId;
  requires?: FilterRequirement;
};

/** Free text values, each its own repeated parameter (organism=A&organism=B). */
export type TextListFilter = FilterBase & {
  kind: "text_list";
  parameter: ModelSearchParameter;
  placeholder: string;
  /** Offered while typing; any other value is allowed too. */
  suggestions?: readonly string[];
  /** Written upper case on Apply, as the IDs read (LYS); for values the API reads ignoring case. */
  upperCase?: true;
};

/** Values from one of the API's vocabularies, as checkboxes. */
export type ChoiceListFilter = FilterBase & {
  kind: "choice_list";
  parameter: ModelSearchParameter;
  choices: readonly FilterChoice[];
};

/** An inclusive numeric range: <name>_min and <name>_max. */
export type RangeFilter = FilterBase & {
  kind: "range";
  minParameter: ModelSearchParameter;
  maxParameter: ModelSearchParameter;
  unit?: string;
  /** Whole numbers from this value up, as the API takes them; any decimal number otherwise. */
  wholeFrom?: number;
};

/** One whole number with no partner: "at least … chains". */
export type NumberFilter = FilterBase & {
  kind: "number";
  parameter: ModelSearchParameter;
  minimum: number;
  maximum?: number;
  placeholder?: string;
};

/**
 * One value from a short list, as radio buttons. The default is the API's own,
 * so it is never written to the URL.
 */
export type OneOfFilter = FilterBase & {
  kind: "one_of";
  parameter: ModelSearchParameter;
  choices: readonly FilterChoice[];
  defaultValue: string;
  /**
   * The search the API runs for the default value given on its own: without any parameter this
   * filter requires, and without this criterion's parameter. The panel reads such a URL as this
   * criterion, since it hides the control there and Apply would drop the value, widening the search.
   */
  defaultAloneMeans?: { parameter: ModelSearchParameter; value: string };
};

/** A boolean parameter that may also be left out: any, true or false. */
export type YesNoFilter = FilterBase & {
  kind: "yes_no";
  parameter: ModelSearchParameter;
  anyLabel: string;
  yesLabel: string;
  noLabel: string;
};

/**
 * A checkbox that changes how another filter matches: ticked sends
 * <parameter>=true, unticked leaves it out. It means nothing without the other
 * filter's values (the API answers 400), so the panel offers it only once that
 * filter has a value and drops it on Apply otherwise.
 */
export type OptionFilter = FilterBase & {
  kind: "option";
  parameter: ModelSearchParameter;
  /** The text-list filter whose matching the option changes. */
  modifies: ModelSearchParameter;
  /** Shown while the modified filter has no value. */
  needsValueHint: string;
};

export type ModelSearchFilter =
  | TextListFilter
  | ChoiceListFilter
  | RangeFilter
  | YesNoFilter
  | OptionFilter
  | NumberFilter
  | OneOfFilter;

/** Most values one list filter takes, and longest value, as GET /v1/models allows. */
export const MAX_FILTER_VALUES = 20;
export const MAX_FILTER_VALUE_LENGTH = 100;

const SOURCE_LABELS: Record<Schemas["ModelSearchSource"], string> = {
  pdb_archive: "PDB archive",
  dynamic_pdb_deposit: "Dynamic PDB deposit",
};

const DATA_LEVEL_LABELS: Record<Schemas["ArtifactLevel"], string> = {
  L0: "L0 raw data",
  L1: "L1 processed data (reflections, maps)",
  L2: "L2 models",
  L3: "L3 evaluations",
};

const CHAIN_MODE_LABELS: Record<Schemas["ProteinChainMode"], string> = {
  at_least: "At least that many in the range (others any length)",
  every: "Every protein chain in the range",
};

// The API answers 400 for a conformer or residue count without a residue type.
const RESIDUE_TYPE_REQUIRED: FilterRequirement = {
  anyOf: ["residue_type"],
  hint: "Add a residue type to count its conformers and residues.",
};

const METRIC_LABELS = new Map<string, string>(
  METRIC_FIELDS.map((field) => [field.key, field.label]),
);

function metricLabel(key: Schemas["MetricKey"]): string {
  const label = METRIC_LABELS.get(key);
  if (label === undefined) {
    throw new Error(`no label for metric ${key}`);
  }
  return label;
}

function choices<Value extends string>(
  values: readonly Value[],
  label: (value: Value) => string,
): FilterChoice[] {
  return values.map((value) => ({ value, label: label(value) }));
}

function metricRange(key: Schemas["MetricKey"]): RangeFilter {
  const minParameter = `${key}_min` as const satisfies ModelSearchParameter;
  const maxParameter = `${key}_max` as const satisfies ModelSearchParameter;
  return { kind: "range", id: key, group: "scores", label: metricLabel(key), minParameter, maxParameter };
}

/** Archive entries keep the archive's own text for the method. */
const ARCHIVE_METHOD_SUGGESTIONS = ["ELECTRON CRYSTALLOGRAPHY", "NEUTRON DIFFRACTION"];

/**
 * Space groups offered while typing: those of 100 entries or more in the
 * catalogue of November 2026, most frequent first. Any other symbol can be typed.
 */
const SPACE_GROUP_SUGGESTIONS = [
  "P 21 21 21", "P 1 21 1", "C 1 2 1", "C 2 2 21", "P 21 21 2", "P 43 21 2", "P 1", "P 32 2 1",
  "P 41 21 2", "P 31 2 1", "I 2 2 2", "H 3", "P 61 2 2", "P 65 2 2", "P 43", "H 3 2", "P 61", "P 65",
  "P 2 21 21", "P 63", "P 41", "P 31", "I 4 2 2", "I 4", "I 2 3", "P 42 21 2", "I 41 2 2", "P 21 3",
  "P 63 2 2", "I 1 2 1", "P 32", "P 21 2 21", "P 3 2 1", "F 4 3 2", "P 4 21 2", "P 6", "I 41", "I 21 3",
  "P 43 2 2", "C 2 2 2", "P 41 2 2", "P 1 2 1", "P 62", "P 62 2 2", "P 3", "P 64 2 2", "P 64",
];

/**
 * Refinement programs offered while typing: the names on 100 models or more in
 * the same catalogue, as stored. Spellings of one program are separate values
 * to the API, so each is listed.
 */
const REFINEMENT_SOFTWARE_SUGGESTIONS = [
  "REFMAC", "PHENIX", "CNS", "BUSTER", "SHELXL-97", "X-PLOR", "BUSTER-TNT", "TNT", "CNX", "SHELX", "SHELXL",
];

/** Every filter of the panel, in the order the panel shows them and the URL lists them. */
export const MODEL_SEARCH_FILTERS: readonly ModelSearchFilter[] = [
  {
    kind: "text_list",
    id: "method",
    parameter: "method",
    group: "entry",
    label: "Method",
    help: "As the entry states it, ignoring case.",
    placeholder: "X-ray crystallography",
    suggestions: [...structureMethodValues, ...ARCHIVE_METHOD_SUGGESTIONS],
  },
  {
    kind: "range",
    id: "resolution",
    minParameter: "resolution_min",
    maxParameter: "resolution_max",
    group: "entry",
    label: "Resolution",
    unit: "Å",
    help: "Entries without a resolution never match.",
  },
  {
    kind: "text_list",
    id: "organism",
    parameter: "organism",
    group: "entry",
    label: "Source organism",
    help: "Scientific name or NCBI taxonomy ID.",
    placeholder: "Homo sapiens or 9606",
  },
  {
    kind: "text_list",
    id: "uniprot",
    parameter: "uniprot",
    group: "entry",
    label: "UniProt accession",
    placeholder: "P69905",
  },
  {
    kind: "text_list",
    id: "ligand_or_cofactor",
    parameter: "ligand_or_cofactor",
    group: "entry",
    label: "In Ligands or Cofactors",
    help: "Chemical component ID in the entry's curated lists. Entries whose lists are unknown never match.",
    placeholder: "ADP",
  },
  {
    kind: "text_list",
    id: "space_group",
    parameter: "space_group",
    group: "entry",
    block: "crystal",
    label: "Space group",
    help: "The whole symbol, ignoring case and spaces.",
    placeholder: "P 21 21 21",
    suggestions: SPACE_GROUP_SUGGESTIONS,
  },
  {
    kind: "range",
    id: "collection_temperature",
    minParameter: "collection_temperature_min",
    maxParameter: "collection_temperature_max",
    group: "entry",
    block: "crystal",
    label: "Collection temperature",
    unit: "K",
  },
  {
    kind: "range",
    id: "growth_ph",
    minParameter: "growth_ph_min",
    maxParameter: "growth_ph_max",
    group: "entry",
    block: "crystal",
    label: "Growth pH",
  },
  {
    kind: "choice_list",
    id: "model_type",
    parameter: "model_type",
    group: "model",
    label: "Model type",
    choices: choices(structureModelTypeValues, (value) => value),
  },
  {
    kind: "choice_list",
    id: "purpose",
    parameter: "purpose",
    group: "model",
    label: "Purpose",
    choices: choices(modelPurposeValues, (value) => value),
  },
  {
    kind: "choice_list",
    id: "source",
    parameter: "source",
    group: "model",
    label: "Source",
    help: "PDB archive: taken unchanged from a PDB deposition, re-refinements included.",
    choices: choices(modelSearchSourceValues, (value) => SOURCE_LABELS[value]),
  },
  {
    kind: "text_list",
    id: "pdb_id",
    parameter: "pdb_id",
    group: "model",
    label: "PDB ID",
    help: "The model's own PDB ID: a deposited model, or a re-refinement filed under its entry. Computed models have none.",
    placeholder: "7KR0",
  },
  {
    kind: "text_list",
    id: "author",
    parameter: "author",
    group: "model",
    label: "Author",
    help: "The whole name as the model lists it, ignoring case. Models that list no authors never match: today only Deposited models list authors, so this finds Deposited models only.",
    placeholder: "Fraser, J.S.",
  },
  {
    kind: "text_list",
    id: "refinement_software",
    parameter: "refinement_software",
    group: "model",
    label: "Refinement software",
    help:
      "The program named on the model's R-work or R-free; the whole name, ignoring case " +
      "(SHELXL does not match SHELXL-97). Models whose R-factors name none never match.",
    placeholder: "PHENIX",
    suggestions: REFINEMENT_SOFTWARE_SUGGESTIONS,
  },
  {
    kind: "choice_list",
    id: "data_level",
    parameter: "data_level",
    group: "model",
    label: "Data level",
    help: "Models with at least one attached file of the level.",
    choices: choices(artifactLevelValues, (value) => DATA_LEVEL_LABELS[value]),
  },
  {
    kind: "text_list",
    id: "compound",
    parameter: "compound",
    group: "model",
    label: "Compound in the coordinate file",
    help: "Chemical component ID read from the model's file.",
    placeholder: "ADP",
  },
  {
    kind: "option",
    id: "exclude_compounds_needing_review",
    parameter: "exclude_compounds_needing_review",
    modifies: "compound",
    group: "model",
    label: "Leave out compounds marked “needs review”",
    help: "Only copies the file reader is sure of count. Off by default.",
    needsValueHint: "Add a compound first.",
  },
  {
    kind: "range",
    id: "altloc_fraction",
    minParameter: "altloc_fraction_min",
    maxParameter: "altloc_fraction_max",
    group: "model",
    label: "Altloc fraction",
    help:
      "Share of the first model's polymer residues with two or more conformers, from 0 to 1. " +
      "Models without the value never match.",
  },
  {
    kind: "number",
    id: "protein_chains_min",
    parameter: "protein_chains_min",
    group: "model",
    block: "protein_chains",
    label: "At least … protein chains",
    minimum: 1,
    placeholder: "5",
  },
  {
    kind: "range",
    id: "protein_chain_length",
    minParameter: "protein_chain_length_min",
    maxParameter: "protein_chain_length_max",
    group: "model",
    block: "protein_chains",
    label: "Chain length",
    unit: "residues",
    wholeFrom: 1,
    help: "A chain whose length is unknown never satisfies a bound.",
  },
  {
    kind: "one_of",
    id: "protein_chain_mode",
    parameter: "protein_chain_mode",
    group: "model",
    block: "protein_chains",
    label: "Count",
    choices: choices(proteinChainModeValues, (value) => CHAIN_MODE_LABELS[value]),
    defaultValue: "at_least",
    // The API reads protein_chain_mode=at_least on its own as at least one protein chain.
    defaultAloneMeans: { parameter: "protein_chains_min", value: "1" },
    requires: {
      anyOf: ["protein_chain_length_min", "protein_chain_length_max"],
      hint: "Add a chain length to choose how chains are counted.",
    },
  },
  {
    kind: "text_list",
    id: "residue_type",
    parameter: "residue_type",
    group: "model",
    block: "residues",
    label: "Residue type",
    help: "Chemical component ID; with several, a residue of any of them counts.",
    placeholder: "LYS",
    upperCase: true,
  },
  {
    kind: "number",
    id: "residue_conformers_min",
    parameter: "residue_conformers_min",
    group: "model",
    block: "residues",
    label: "With at least … conformers",
    help: "From 1 to 16. Empty: any residue of the type.",
    minimum: 1,
    maximum: 16,
    placeholder: "4",
    requires: RESIDUE_TYPE_REQUIRED,
  },
  {
    kind: "number",
    id: "residues_min",
    parameter: "residues_min",
    group: "model",
    block: "residues",
    label: "At least … such residues",
    help: "In the same model. Empty: one.",
    minimum: 1,
    placeholder: "1",
    requires: RESIDUE_TYPE_REQUIRED,
  },
  ...metricKeyValues.map(metricRange),
  {
    kind: "choice_list",
    id: "metric_missing",
    parameter: "metric_missing",
    group: "scores",
    label: "No value for",
    help: "Models missing at least one of these scores. A range never matches a missing score.",
    choices: choices(metricKeyValues, metricLabel),
  },
  {
    kind: "yes_no",
    id: "flagged",
    parameter: "flagged",
    group: "review",
    label: "Review flags",
    help: "Anyone can filter by flags; only reviewers and admins see which issues.",
    anyLabel: "Any",
    yesLabel: "Only flagged records",
    noLabel: "Only records without flags",
  },
];

/** The parameters a filter sets, in URL order. */
export function filterParameters(filter: ModelSearchFilter): ModelSearchParameter[] {
  switch (filter.kind) {
    case "text_list":
    case "choice_list":
    case "yes_no":
    case "option":
    case "number":
    case "one_of":
      return [filter.parameter];
    case "range":
      return [filter.minParameter, filter.maxParameter];
    default:
      return unknownFilterKind(filter);
  }
}

function unknownFilterKind(filter: never): never {
  throw new Error(`unknown model search filter kind: ${(filter as { kind?: unknown }).kind}`);
}

/** Every filter parameter, in the one order the website writes them. */
export const MODEL_SEARCH_PARAMETERS: readonly ModelSearchParameter[] =
  MODEL_SEARCH_FILTERS.flatMap(filterParameters);

const KNOWN_PARAMETERS = new Set<string>(MODEL_SEARCH_PARAMETERS);

/** One filter value as the URL holds it: [parameter, value]. */
export type ModelSearchCriterion = readonly [ModelSearchParameter, string];

/** A search: its filter values, in the website's parameter order. */
export type ModelSearchCriteria = readonly ModelSearchCriterion[];

type SearchParamValue = string | string[] | undefined;

/** URLSearchParams, or the record a Next.js page receives as searchParams. */
export type SearchParamsInput = URLSearchParams | Record<string, SearchParamValue>;

function valuesOf(input: SearchParamsInput, parameter: string): string[] {
  if (input instanceof URLSearchParams) {
    return input.getAll(parameter);
  }
  const value = input[parameter];
  if (value === undefined) {
    return [];
  }
  return Array.isArray(value) ? value : [value];
}

/**
 * The search a URL asks for. Values are kept exactly as given, repeats
 * included, so the API sees what the URL says; parameters the website does not
 * know (query, utm_source, typos) are left out.
 */
export function readModelSearch(input: SearchParamsInput): ModelSearchCriteria {
  return MODEL_SEARCH_PARAMETERS.flatMap((parameter) =>
    valuesOf(input, parameter).map((value): ModelSearchCriterion => [parameter, value]),
  );
}

export function isModelSearchParameter(name: string): name is ModelSearchParameter {
  return KNOWN_PARAMETERS.has(name);
}

/** The texts the API reads as true in a boolean parameter: those of Go's strconv.ParseBool, which
 *  its parameter binder uses. */
const API_TRUE_VALUES: ReadonlySet<string> = new Set(["1", "t", "T", "TRUE", "true", "True"]);

/** Whether a URL asks to include the entries the PDB removed, read as the API reads include_obsolete. */
export function readIncludeObsolete(input: SearchParamsInput): boolean {
  return valuesOf(input, INCLUDE_OBSOLETE_PARAMETER).some((value) => API_TRUE_VALUES.has(value));
}

/**
 * The query string of a search, without "?": the same for the website's URL
 * and the API's, in the website's parameter order, include_obsolete=true last
 * when asked.
 */
export function modelSearchQuery(criteria: ModelSearchCriteria, includeObsolete = false): string {
  const params = new URLSearchParams();
  for (const [parameter, value] of criteria) {
    params.append(parameter, value);
  }
  if (includeObsolete) {
    params.append(INCLUDE_OBSOLETE_PARAMETER, "true");
  }
  return params.toString();
}

/** /browse with the search, or plain /browse for none. */
export function browseSearchHref(criteria: ModelSearchCriteria, includeObsolete = false): string {
  const query = modelSearchQuery(criteria, includeObsolete);
  return query ? `/browse?${query}` : "/browse";
}

/** The browse URL of the entry list for a text search (none when empty), keeping the choice to
 *  include obsolete entries: the header search, and the way back from a model search to it. */
export function browseEntriesHref(textQuery: string, includeObsolete = false): string {
  const params = new URLSearchParams();
  if (textQuery) {
    params.set("query", textQuery);
  }
  if (includeObsolete) {
    params.set(INCLUDE_OBSOLETE_PARAMETER, "true");
  }
  const query = params.toString();
  return query ? `/browse?${query}` : "/browse";
}

/** The same search as a GET /v1/models URL, for scripts. */
export function modelSearchApiUrl(
  apiBaseUrl: string,
  criteria: ModelSearchCriteria,
  includeObsolete = false,
): string {
  const query = modelSearchQuery(criteria, includeObsolete);
  return `${apiBaseUrl.replace(/\/+$/, "")}/v1/models${query ? `?${query}` : ""}`;
}

/** How many filters each group has set, for the panel's group headings. */
export function activeFilterCount(criteria: ModelSearchCriteria, group?: FilterGroupId): number {
  const set = new Set(criteria.map(([parameter]) => parameter));
  return MODEL_SEARCH_FILTERS.filter(
    (filter) =>
      (group === undefined || filter.group === group) &&
      filterParameters(filter).some((parameter) => set.has(parameter)),
  ).length;
}

/**
 * What the panel holds: each parameter's values. Lists hold one string per
 * value; a range end and a yes/no hold one string, empty when unset.
 */
export type PanelValues = Partial<Record<ModelSearchParameter, string[]>>;

export function panelValuesFromCriteria(criteria: ModelSearchCriteria): PanelValues {
  const values: PanelValues = {};
  for (const [parameter, value] of criteria) {
    (values[parameter] ??= []).push(value);
  }
  for (const filter of MODEL_SEARCH_FILTERS) {
    if (filter.kind === "one_of" && filter.defaultAloneMeans !== undefined) {
      readDefaultAlone(filter, filter.defaultAloneMeans, values);
    }
  }
  return values;
}

/** Replaces a one_of default given on its own with the criterion the API reads it as. */
function readDefaultAlone(
  filter: OneOfFilter,
  meaning: NonNullable<OneOfFilter["defaultAloneMeans"]>,
  values: PanelValues,
): void {
  const given = (values[filter.parameter] ?? []).map((value) => value.trim());
  const meaningGiven = (values[meaning.parameter] ?? []).some((value) => value.trim() !== "");
  if (given.length !== 1 || given[0] !== filter.defaultValue || requirementMet(filter, values) || meaningGiven) {
    return;
  }
  values[meaning.parameter] = [meaning.value];
  delete values[filter.parameter];
}

/**
 * The search the panel describes, empty values left out. Only the given
 * filters' parameters count.
 */
export function criteriaFromPanel(
  values: PanelValues,
  filters: readonly ModelSearchFilter[] = MODEL_SEARCH_FILTERS,
): ModelSearchCriteria {
  const defaults = new Map(
    filters
      .filter((filter): filter is OneOfFilter => filter.kind === "one_of")
      .map((filter) => [filter.parameter, filter.defaultValue]),
  );
  const upperCased = new Set(
    filters
      .filter((filter): filter is TextListFilter => filter.kind === "text_list" && filter.upperCase === true)
      .map((filter) => filter.parameter),
  );
  const criteria = filters.flatMap(filterParameters).flatMap((parameter) =>
    (values[parameter] ?? [])
      .map((value) => (upperCased.has(parameter) ? value.trim().toUpperCase() : value.trim()))
      // The API's own default says nothing, so the URL leaves it out.
      .filter((value) => value !== "" && value !== defaults.get(parameter))
      .map((value): ModelSearchCriterion => [parameter, value]),
  );
  // An option without the filter it modifies, or a filter without the ones it
  // requires, would only get the API's 400.
  const set = new Set(criteria.map(([parameter]) => parameter));
  const idle = new Set(
    filters
      .filter(
        (filter) =>
          (filter.kind === "option" && !set.has(filter.modifies)) ||
          (filter.requires !== undefined && !filter.requires.anyOf.some((parameter) => set.has(parameter))),
      )
      .flatMap(filterParameters),
  );
  return criteria.filter(([parameter]) => !idle.has(parameter));
}

/** Whether the parameters a filter requires have a value in the panel; true for a filter that requires none. */
export function requirementMet(filter: ModelSearchFilter, values: PanelValues): boolean {
  if (filter.requires === undefined) {
    return true;
  }
  return filter.requires.anyOf.some((parameter) => (values[parameter] ?? []).some((value) => value.trim() !== ""));
}

/**
 * Whether an option filter can be used: the filter it modifies has a value,
 * added or still being typed (Apply adds a typed value).
 */
export function optionApplies(
  option: OptionFilter,
  values: PanelValues,
  drafts: Readonly<Record<string, string>>,
): boolean {
  if ((values[option.modifies] ?? []).some((value) => value.trim() !== "")) {
    return true;
  }
  const modified = MODEL_SEARCH_FILTERS.find(
    (filter) => filter.kind === "text_list" && filter.parameter === option.modifies,
  );
  return modified !== undefined && (drafts[modified.id] ?? "").trim() !== "";
}

/** Something in the panel the API would refuse, on the parameter to show it at. */
export type PanelProblem = { parameter: ModelSearchParameter; message: string };

// A decimal number as both JavaScript and Go's strconv.ParseFloat read it:
// no hex, no "Infinity", no digit separators.
const DECIMAL_NUMBER = /^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$/;
const DIGITS_ONLY = /^\d+$/;

/**
 * The panel's own checks, the ones GET /v1/models answers 400 for, so most
 * mistakes are shown at the field instead of after a round trip.
 */
export function panelProblems(values: PanelValues): PanelProblem[] {
  const problems: PanelProblem[] = [];
  for (const filter of MODEL_SEARCH_FILTERS) {
    // Hidden until what it requires has a value, and dropped on Apply meanwhile: nothing to correct.
    if (requirementMet(filter, values)) {
      problems.push(...filterProblems(filter, values));
    }
  }
  return problems;
}

function filterProblems(filter: ModelSearchFilter, values: PanelValues): PanelProblem[] {
  switch (filter.kind) {
    case "text_list":
      return textListProblems(filter, values[filter.parameter] ?? []);
    case "choice_list":
      return listLengthProblems(filter.parameter, values[filter.parameter] ?? []);
    case "range":
      return rangeProblems(filter, values);
    case "number":
      return numberProblems(filter, values[filter.parameter]?.[0] ?? "");
    case "one_of":
      return oneOfProblems(filter, values[filter.parameter]?.[0] ?? "");
    case "yes_no":
    case "option":
      return [];
    default:
      return unknownFilterKind(filter);
  }
}

/**
 * A whole number from minimum (to maximum, when there is one), as the API takes it. Numbers past
 * Number.MAX_SAFE_INTEGER are refused: the API's integers stop at 2^63 − 1, and above 2^53 two
 * different numbers can read as the same one, so a range could look ordered when it is not.
 */
function wholeNumberProblem(text: string, minimum: number, maximum?: number): string | null {
  if (!DIGITS_ONLY.test(text)) {
    return "Enter a whole number.";
  }
  const value = Number(text);
  if (!Number.isSafeInteger(value)) {
    return "Enter a smaller number.";
  }
  if (value < minimum || (maximum !== undefined && value > maximum)) {
    return maximum === undefined ? `Enter ${minimum} or more.` : `Enter a number from ${minimum} to ${maximum}.`;
  }
  return null;
}

function numberProblems(filter: NumberFilter, raw: string): PanelProblem[] {
  const text = raw.trim();
  if (text === "") {
    return [];
  }
  const message = wholeNumberProblem(text, filter.minimum, filter.maximum);
  return message === null ? [] : [{ parameter: filter.parameter, message }];
}

function oneOfProblems(filter: OneOfFilter, raw: string): PanelProblem[] {
  const text = raw.trim();
  if (text === "" || filter.choices.some((choice) => choice.value === text)) {
    return [];
  }
  return [{ parameter: filter.parameter, message: `Choose one of the listed ways, not "${text}".` }];
}

function listLengthProblems(parameter: ModelSearchParameter, list: string[]): PanelProblem[] {
  return list.length > MAX_FILTER_VALUES
    ? [{ parameter, message: `At most ${MAX_FILTER_VALUES} values.` }]
    : [];
}

function textListProblems(filter: TextListFilter, list: string[]): PanelProblem[] {
  const problems = listLengthProblems(filter.parameter, list);
  const values = list.map((value) => value.trim());
  if (values.some((value) => value.length > MAX_FILTER_VALUE_LENGTH)) {
    problems.push({
      parameter: filter.parameter,
      message: `A value is longer than ${MAX_FILTER_VALUE_LENGTH} characters.`,
    });
  }
  if (filter.parameter === "organism" && values.some((value) => DIGITS_ONLY.test(value) && Number(value) === 0)) {
    problems.push({ parameter: filter.parameter, message: "NCBI taxonomy IDs start at 1." });
  }
  return problems;
}

function rangeProblems(filter: RangeFilter, values: PanelValues): PanelProblem[] {
  const problems: PanelProblem[] = [];
  const ends = [filter.minParameter, filter.maxParameter].map((parameter) => {
    const text = (values[parameter]?.[0] ?? "").trim();
    if (text === "") {
      return null;
    }
    if (filter.wholeFrom !== undefined) {
      const message = wholeNumberProblem(text, filter.wholeFrom);
      if (message !== null) {
        problems.push({ parameter, message });
        return null;
      }
      return Number(text);
    }
    if (!DECIMAL_NUMBER.test(text)) {
      problems.push({ parameter, message: "Enter a number." });
      return null;
    }
    return Number(text);
  });
  const [minimum, maximum] = ends;
  if (minimum !== null && maximum !== null && minimum > maximum) {
    problems.push({ parameter: filter.minParameter, message: "The minimum is above the maximum." });
  }
  return problems;
}

/** The total of a search as the count line says it: "1 model", "1,234 models", "10,000+ models". */
export function formatModelTotal(total: Schemas["ModelSearchTotal"]): string {
  const count = total.count.toLocaleString("en-US");
  if (!total.exact) {
    return `${count}+ models`;
  }
  return total.count === 1 ? "1 model" : `${count} models`;
}

/** The count line above the results: "No models match these filters.", "1 model matches these filters". */
export function modelTotalLine(total: Schemas["ModelSearchTotal"]): string {
  if (total.count === 0) {
    return "No models match these filters.";
  }
  const verb = total.exact && total.count === 1 ? "matches" : "match";
  return `${formatModelTotal(total)} ${verb} these filters`;
}

/** What a failed search tells the reader: a heading and what to do. */
export type SearchFailure = {
  status: number | null;
  /** The API's own explanation, for a 400 or a 403. */
  detail?: string | null;
  retryAfterSeconds?: number | null;
};

export type SearchFailureMessage = { title: string; body: string };

function waitPhrase(seconds: number | null | undefined): string {
  if (seconds == null || seconds <= 0) {
    return "in a few seconds";
  }
  return seconds === 1 ? "in 1 second" : `in ${seconds} seconds`;
}

export function searchFailureMessage(failure: SearchFailure): SearchFailureMessage {
  if (failure.status === 400) {
    return {
      title: "This search could not run",
      body: failure.detail?.trim() || "The API refused one of the filters.",
    };
  }
  if (failure.status === 429) {
    // The website searches as one caller for every visitor, so this is the
    // site's shared budget, not something this reader did.
    return {
      title: "Too many searches right now",
      body:
        `Too many searches are running on Dynamic PDB at the moment. Try again ${waitPhrase(failure.retryAfterSeconds)}. ` +
        "To read many results from a script, use the API link and follow links.next.",
    };
  }
  if (failure.status === 504) {
    return {
      title: "The search took too long",
      body:
        "Add filters that narrow it, for example a model type or a resolution range, " +
        `then try again ${waitPhrase(failure.retryAfterSeconds)}.`,
    };
  }
  return { title: "Search failed", body: "Something went wrong on our side. Try again." };
}

/**
 * The panel's values with the text still being typed into each list added as
 * one more value, as if its Add button had been pressed. Apply uses it, so a
 * value typed but not added is not lost.
 */
export function withDraftValues(
  values: PanelValues,
  drafts: Readonly<Record<string, string>>,
): PanelValues {
  const merged: PanelValues = { ...values };
  for (const filter of MODEL_SEARCH_FILTERS) {
    if (filter.kind !== "text_list") {
      continue;
    }
    const draft = (drafts[filter.id] ?? "").trim();
    if (draft === "") {
      continue;
    }
    const list = merged[filter.parameter] ?? [];
    const known = list.some((value) => value.toLowerCase() === draft.toLowerCase());
    merged[filter.parameter] = known ? list : [...list, draft];
  }
  return merged;
}
