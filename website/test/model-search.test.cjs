require("./register.cjs");

const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const ts = require("typescript");

const {
  activeFilterCount,
  browseEntriesHref,
  browseSearchHref,
  criteriaFromPanel,
  filterParameters,
  formatModelTotal,
  MAX_FILTER_VALUES,
  INCLUDE_OBSOLETE_PARAMETER,
  MODEL_LIST_PAGING_PARAMETERS,
  MODEL_SEARCH_FILTERS,
  MODEL_SEARCH_PARAMETERS,
  MODEL_SEARCH_PARAMETERS_NOT_OFFERED,
  modelSearchApiUrl,
  optionApplies,
  modelSearchQuery,
  readIncludeObsolete,
  modelTotalLine,
  panelProblems,
  panelValuesFromCriteria,
  readModelSearch,
  searchFailureMessage,
  withDraftValues,
} = require("../src/lib/model-search.ts");

/** The query parameters of GET /v1/models, read from the generated API types. */
function apiModelListParameters() {
  const file = path.join(__dirname, "../src/lib/api/schema.gen.ts");
  const source = ts.createSourceFile(file, fs.readFileSync(file, "utf8"), ts.ScriptTarget.Latest, true);
  const operations = source.statements.find(
    (node) => ts.isInterfaceDeclaration(node) && node.name.text === "operations",
  );
  const member = (members, name) => {
    const found = members.find((item) => item.name && item.name.getText(source) === name);
    assert.ok(found, `schema.gen.ts has no ${name}`);
    return found;
  };
  const operation = member(operations.members, "listModelsAcrossEntries");
  const parameters = member(operation.type.members, "parameters");
  const query = member(parameters.type.members, "query");
  return query.type.members.map((item) => item.name.getText(source));
}

test("should offer every filter parameter of GET /v1/models but the ones not offered yet, and no other", () => {
  // include_obsolete is a browse option, not a filter: the panel offers it apart.
  const apiFilters = apiModelListParameters().filter(
    (name) => !MODEL_LIST_PAGING_PARAMETERS.includes(name) && name !== INCLUDE_OBSOLETE_PARAMETER,
  );
  const accountedFor = [...MODEL_SEARCH_PARAMETERS, ...MODEL_SEARCH_PARAMETERS_NOT_OFFERED];

  assert.deepEqual([...accountedFor].sort(), [...apiFilters].sort());
  assert.equal(new Set(accountedFor).size, accountedFor.length, "a parameter is both offered and not");
});

test("should give every filter a unique id and a group the panel shows", () => {
  const ids = MODEL_SEARCH_FILTERS.map((filter) => filter.id);
  assert.equal(new Set(ids).size, ids.length);
  for (const filter of MODEL_SEARCH_FILTERS) {
    assert.ok(["entry", "model", "scores", "review"].includes(filter.group), filter.id);
    assert.ok(filterParameters(filter).length > 0, filter.id);
  }
});

test("should read the search from a URL verbatim, repeats kept, in the website's order", () => {
  const url = new URLSearchParams(
    "r_free_max=0.20&query=kinase&model_type=Ensemble&utm_source=mail&model_type=Multiconformer&organism=Homo+sapiens&deleted=e1",
  );

  const criteria = readModelSearch(url);

  assert.deepEqual(criteria, [
    ["organism", "Homo sapiens"],
    ["model_type", "Ensemble"],
    ["model_type", "Multiconformer"],
    ["r_free_max", "0.20"],
  ]);
});

test("should read the same search from the record a Next.js page receives", () => {
  const criteria = readModelSearch({
    query: "kinase",
    model_type: ["Ensemble", "Deposited"],
    resolution_max: "2",
    flagged: "true",
    unknown: "x",
  });

  assert.deepEqual(criteria, [
    ["resolution_max", "2"],
    ["model_type", "Ensemble"],
    ["model_type", "Deposited"],
    ["flagged", "true"],
  ]);
});

test("should forward a value the API will refuse unchanged, so the API explains it", () => {
  const criteria = readModelSearch(new URLSearchParams("resolution_max=abc&model_type=Foo&compound="));

  assert.deepEqual(criteria, [
    ["resolution_max", "abc"],
    ["model_type", "Foo"],
    ["compound", ""],
  ]);
});

test("should write one query string for the website's URL and the API's", () => {
  const criteria = readModelSearch(
    new URLSearchParams("ligand_or_cofactor=ADP&model_type=Ensemble&r_free_max=0.2&flagged=false"),
  );

  const query = modelSearchQuery(criteria);

  assert.equal(query, "ligand_or_cofactor=ADP&model_type=Ensemble&r_free_max=0.2&flagged=false");
  assert.equal(browseSearchHref(criteria), `/browse?${query}`);
  assert.equal(
    modelSearchApiUrl("https://dynamicpdb.com/api/", criteria),
    `https://dynamicpdb.com/api/v1/models?${query}`,
  );
  // Reading the written URL back gives the same search: a shared URL restores it.
  assert.deepEqual(readModelSearch(new URLSearchParams(query)), criteria);
});

test("should link to plain /browse and /v1/models for an empty search", () => {
  assert.equal(browseSearchHref([]), "/browse");
  assert.equal(modelSearchApiUrl("https://dynamicpdb.com/api", []), "https://dynamicpdb.com/api/v1/models");
});

test("should count the filters set, per group", () => {
  const criteria = readModelSearch(
    new URLSearchParams("resolution_min=1&resolution_max=2&model_type=Ensemble&model_type=Deposited&rmsf_max=1&flagged=true"),
  );

  assert.equal(activeFilterCount(criteria), 4);
  assert.equal(activeFilterCount(criteria, "entry"), 1);
  assert.equal(activeFilterCount(criteria, "model"), 1);
  assert.equal(activeFilterCount(criteria, "scores"), 1);
  assert.equal(activeFilterCount(criteria, "review"), 1);
});

test("should turn the panel back into the search, empty fields left out", () => {
  const values = panelValuesFromCriteria(
    readModelSearch(new URLSearchParams("model_type=Ensemble&organism=9606&r_free_max=0.2")),
  );
  values.resolution_min = ["  "];
  values.r_work_min = [" 0.1 "];
  values.flagged = [""];

  assert.deepEqual(criteriaFromPanel(values), [
    ["organism", "9606"],
    ["model_type", "Ensemble"],
    ["r_work_min", "0.1"],
    ["r_free_max", "0.2"],
  ]);
});

test("should add text typed but not added to its list when applying", () => {
  const values = { organism: ["Homo sapiens"], compound: ["ADP"] };

  const merged = withDraftValues(values, { organism: " Mus musculus ", compound: "adp", uniprot: "" });

  assert.deepEqual(merged.organism, ["Homo sapiens", "Mus musculus"]);
  assert.deepEqual(merged.compound, ["ADP"]);
  assert.equal(merged.uniprot, undefined);
  assert.deepEqual(values.organism, ["Homo sapiens"]);
});

test("should accept a panel the API would accept", () => {
  assert.deepEqual(
    panelProblems({
      resolution_min: ["1"],
      resolution_max: ["1"],
      r_free_max: ["2.5e-1"],
      clashscore_min: ["-.5"],
      organism: ["9606"],
    }),
    [],
  );
});

test("should name the field of each value the API would refuse", () => {
  const tooMany = Array.from({ length: MAX_FILTER_VALUES + 1 }, (_, index) => `P${index}`);

  const problems = panelProblems({
    resolution_min: ["3"],
    resolution_max: ["2"],
    r_free_max: ["0x10"],
    r_work_min: ["Infinity"],
    uniprot: tooMany,
    compound: ["A".repeat(101)],
    organism: ["000"],
    model_type: Array.from({ length: MAX_FILTER_VALUES + 1 }, () => "Ensemble"),
  });

  assert.deepEqual(problems, [
    { parameter: "resolution_min", message: "The minimum is above the maximum." },
    { parameter: "organism", message: "NCBI taxonomy IDs start at 1." },
    { parameter: "uniprot", message: "At most 20 values." },
    { parameter: "model_type", message: "At most 20 values." },
    { parameter: "compound", message: "A value is longer than 100 characters." },
    { parameter: "r_work_min", message: "Enter a number." },
    { parameter: "r_free_max", message: "Enter a number." },
  ]);
});

test("should say the total as the count line does, with 10,000+ above the cap", () => {
  assert.equal(formatModelTotal({ count: 0, exact: true }), "0 models");
  assert.equal(formatModelTotal({ count: 1, exact: true }), "1 model");
  assert.equal(formatModelTotal({ count: 1234, exact: true }), "1,234 models");
  assert.equal(formatModelTotal({ count: 10000, exact: false }), "10,000+ models");
});

test("should say the count line in agreement with the number", () => {
  assert.equal(modelTotalLine({ count: 0, exact: true }), "No models match these filters.");
  assert.equal(modelTotalLine({ count: 1, exact: true }), "1 model matches these filters");
  assert.equal(modelTotalLine({ count: 2, exact: true }), "2 models match these filters");
  assert.equal(modelTotalLine({ count: 10000, exact: false }), "10,000+ models match these filters");
});

test("should offer the review flags filter to every reader and keep it on Apply", () => {
  const flagged = MODEL_SEARCH_FILTERS.find((filter) => filter.id === "flagged");
  const values = panelValuesFromCriteria(readModelSearch(new URLSearchParams("model_type=Ensemble&flagged=false")));

  assert.equal(flagged.kind, "yes_no");
  assert.equal(flagged.group, "review");
  assert.equal("reviewersOnly" in flagged, false);
  assert.match(flagged.help, /only reviewers and admins see which issues/);
  assert.deepEqual(criteriaFromPanel(values), [
    ["model_type", "Ensemble"],
    ["flagged", "false"],
  ]);
});

test("should explain each failed search with what to do next", () => {
  assert.deepEqual(
    searchFailureMessage({ status: 400, detail: "invalid model search parameter r_free_min: 0.3 is greater than r_free_max 0.2" }),
    {
      title: "This search could not run",
      body: "invalid model search parameter r_free_min: 0.3 is greater than r_free_max 0.2",
    },
  );
  assert.match(searchFailureMessage({ status: 429, retryAfterSeconds: 7 }).body, /Try again in 7 seconds\./);
  assert.match(searchFailureMessage({ status: 429, retryAfterSeconds: 1 }).body, /in 1 second\./);
  assert.match(searchFailureMessage({ status: 429 }).body, /links\.next/);
  const timeout = searchFailureMessage({ status: 504, retryAfterSeconds: 10 });
  assert.equal(timeout.title, "The search took too long");
  assert.match(timeout.body, /for example a model type or a resolution range, then try again in 10 seconds\./);
  assert.match(searchFailureMessage({ status: 504 }).body, /in a few seconds/);
  assert.equal(searchFailureMessage({ status: 500 }).title, "Search failed");
  assert.equal(searchFailureMessage({ status: null }).title, "Search failed");
});

const excludeNeedsReview = MODEL_SEARCH_FILTERS.find((filter) => filter.id === "exclude_compounds_needing_review");

test("should offer the exclude-needs-review option under the compound filter, off unless the URL ticks it", () => {
  const compoundIndex = MODEL_SEARCH_FILTERS.findIndex((filter) => filter.id === "compound");

  assert.equal(excludeNeedsReview.kind, "option");
  assert.equal(excludeNeedsReview.modifies, "compound");
  assert.equal(excludeNeedsReview.group, "model");
  assert.equal(MODEL_SEARCH_FILTERS[compoundIndex + 1], excludeNeedsReview);
  assert.deepEqual(filterParameters(excludeNeedsReview), ["exclude_compounds_needing_review"]);
  assert.deepEqual(readModelSearch(new URLSearchParams("compound=ADP")), [["compound", "ADP"]]);
});

test("should keep the option in the URL with a compound and drop it on Apply without one", () => {
  assert.deepEqual(
    criteriaFromPanel({ compound: ["ADP"], exclude_compounds_needing_review: ["true"] }),
    [
      ["compound", "ADP"],
      ["exclude_compounds_needing_review", "true"],
    ],
  );
  assert.deepEqual(
    criteriaFromPanel({ compound: ["  "], model_type: ["Ensemble"], exclude_compounds_needing_review: ["true"] }),
    [["model_type", "Ensemble"]],
  );
  assert.deepEqual(panelProblems({ exclude_compounds_needing_review: ["true"] }), []);
});

test("should restore a shared URL with the option and a PDB ID, in the website's order", () => {
  const url = new URLSearchParams("exclude_compounds_needing_review=true&compound=ADP&pdb_id=44PS&source=pdb_archive");

  const criteria = readModelSearch(url);

  assert.deepEqual(criteria, [
    ["source", "pdb_archive"],
    ["pdb_id", "44PS"],
    ["compound", "ADP"],
    ["exclude_compounds_needing_review", "true"],
  ]);
  assert.equal(
    browseSearchHref(criteria),
    "/browse?source=pdb_archive&pdb_id=44PS&compound=ADP&exclude_compounds_needing_review=true",
  );
  assert.deepEqual(criteriaFromPanel(panelValuesFromCriteria(criteria)), criteria);
});

test("should let the option be used once the compound filter has a value, added or being typed", () => {
  assert.equal(optionApplies(excludeNeedsReview, {}, {}), false);
  assert.equal(optionApplies(excludeNeedsReview, { compound: [" "] }, { compound: "  " }), false);
  assert.equal(optionApplies(excludeNeedsReview, { compound: ["ADP"] }, {}), true);
  assert.equal(optionApplies(excludeNeedsReview, {}, { compound: "ADP" }), true);
});

test("should offer the PDB ID filter as a list of model PDB IDs with the API's limits", () => {
  const pdbID = MODEL_SEARCH_FILTERS.find((filter) => filter.id === "pdb_id");

  assert.equal(pdbID.kind, "text_list");
  assert.equal(pdbID.group, "model");
  assert.deepEqual(panelProblems({ pdb_id: ["44PS", "7KR0"] }), []);
  assert.deepEqual(
    panelProblems({ pdb_id: Array.from({ length: MAX_FILTER_VALUES + 1 }, (_, index) => `${index}ABC`) }).map(
      (problem) => problem.parameter,
    ),
    ["pdb_id"],
  );
});

// ---------------------------------------------------------------------------
// The protein chain filters (patch 43a, shipped with the chain filters' switch-on).
// ---------------------------------------------------------------------------

const { requirementMet, FILTER_BLOCKS } = require("../src/lib/model-search.ts");
const { wholeSearchLabel } = require("../src/lib/download-selection.ts");

const CHAIN_PARAMETERS = ["protein_chains_min", "protein_chain_length_min", "protein_chain_length_max", "protein_chain_mode"];

test("should offer the four protein chain filters in the Model group's chain block", () => {
  for (const parameter of CHAIN_PARAMETERS) {
    assert.ok(MODEL_SEARCH_PARAMETERS.includes(parameter), parameter);
    assert.ok(!MODEL_SEARCH_PARAMETERS_NOT_OFFERED.includes(parameter), parameter);
  }
  const chainFilters = MODEL_SEARCH_FILTERS.filter((filter) => filter.block === "protein_chains");
  assert.deepEqual(chainFilters.map((filter) => filter.id), ["protein_chains_min", "protein_chain_length", "protein_chain_mode"]);
  assert.ok(chainFilters.every((filter) => filter.group === "model"));
  assert.equal(FILTER_BLOCKS.protein_chains.label, "Protein chains");
});

test("should restore a shared chain search from its URL, as the API runs it", () => {
  // the researchers' example 2's chain part, with the every mode
  const query = "protein_chain_mode=every&protein_chains_min=5&protein_chain_length_min=301";

  const criteria = readModelSearch(new URLSearchParams(query));
  const again = criteriaFromPanel(panelValuesFromCriteria(criteria));

  assert.deepEqual(criteria, [
    ["protein_chains_min", "5"],
    ["protein_chain_length_min", "301"],
    ["protein_chain_mode", "every"],
  ]);
  assert.deepEqual(again, criteria);
  assert.equal(modelSearchQuery(again), "protein_chains_min=5&protein_chain_length_min=301&protein_chain_mode=every");
});

test("should leave the default way of counting out of the URL, and the way alone when no length is set", () => {
  // the default says nothing
  assert.deepEqual(
    criteriaFromPanel({ protein_chains_min: ["5"], protein_chain_length_min: ["301"], protein_chain_mode: ["at_least"] }),
    [
      ["protein_chains_min", "5"],
      ["protein_chain_length_min", "301"],
    ],
  );
  // every needs a length bound (the API answers 400 without one), so Apply drops it
  assert.deepEqual(criteriaFromPanel({ protein_chains_min: ["2"], protein_chain_mode: ["every"] }), [["protein_chains_min", "2"]]);
  assert.deepEqual(criteriaFromPanel({ protein_chain_length_max: ["500"], protein_chain_mode: ["every"] }), [
    ["protein_chain_length_max", "500"],
    ["protein_chain_mode", "every"],
  ]);
  const mode = MODEL_SEARCH_FILTERS.find((filter) => filter.id === "protein_chain_mode");
  assert.equal(requirementMet(mode, {}), false);
  assert.equal(requirementMet(mode, { protein_chain_length_min: ["  "] }), false);
  assert.equal(requirementMet(mode, { protein_chain_length_min: ["301"] }), true);
});

test("should catch at the field what the API refuses for the chain filters", () => {
  const problems = (values) => panelProblems(values).map((problem) => [problem.parameter, problem.message]);

  assert.deepEqual(problems({ protein_chains_min: ["0"] }), [["protein_chains_min", "Enter 1 or more."]]);
  assert.deepEqual(problems({ protein_chains_min: ["2.5"] }), [["protein_chains_min", "Enter a whole number."]]);
  assert.deepEqual(problems({ protein_chain_length_min: ["1e3"] }), [["protein_chain_length_min", "Enter a whole number."]]);
  // past what JavaScript holds exactly: the API would overflow, or two ends would read as equal
  assert.deepEqual(problems({ protein_chains_min: ["999999999999999999999999999999"] }), [
    ["protein_chains_min", "Enter a smaller number."],
  ]);
  assert.deepEqual(problems({ protein_chain_length_min: ["9007199254740993"], protein_chain_length_max: ["9007199254740992"] }), [
    ["protein_chain_length_min", "Enter a smaller number."],
    ["protein_chain_length_max", "Enter a smaller number."],
  ]);
  assert.deepEqual(problems({ protein_chain_length_max: ["9007199254740991"] }), []);
  assert.deepEqual(problems({ protein_chain_length_min: ["400"], protein_chain_length_max: ["300"] }), [
    ["protein_chain_length_min", "The minimum is above the maximum."],
  ]);
  assert.deepEqual(problems({ protein_chain_length_min: ["301"], protein_chain_mode: ["sometimes"] }), [
    ["protein_chain_mode", 'Choose one of the listed ways, not "sometimes".'],
  ]);
  assert.deepEqual(problems({ protein_chains_min: ["5"], protein_chain_length_min: ["301"], protein_chain_mode: ["every"] }), []);
});

test("should keep what a shared URL's chain mode means, and leave out a mode that needs a length", () => {
  const applied = (query) => criteriaFromPanel(panelValuesFromCriteria(readModelSearch(new URLSearchParams(query))));

  // the API reads at_least on its own as at least one protein chain, so the panel shows it that way
  assert.deepEqual(panelValuesFromCriteria(readModelSearch(new URLSearchParams("protein_chain_mode=at_least"))), {
    protein_chains_min: ["1"],
  });
  assert.deepEqual(applied("protein_chain_mode=at_least"), [["protein_chains_min", "1"]]);
  // with a count but no length, both modes count every protein chain: nothing is lost
  assert.deepEqual(applied("protein_chains_min=3&protein_chain_mode=at_least"), [["protein_chains_min", "3"]]);
  assert.deepEqual(applied("protein_chains_min=3&protein_chain_mode=every"), [["protein_chains_min", "3"]]);
  // with a length the mode is shown and kept
  assert.deepEqual(applied("protein_chain_length_min=301&protein_chain_mode=every"), [
    ["protein_chain_length_min", "301"],
    ["protein_chain_mode", "every"],
  ]);
  // a mode the API refuses without a length is hidden, not checked, and dropped on Apply
  const hidden = panelValuesFromCriteria(readModelSearch(new URLSearchParams("protein_chain_mode=sometimes")));
  assert.deepEqual(panelProblems(hidden), []);
  assert.deepEqual(criteriaFromPanel(hidden), []);
});

test("should name a whole search with chain filters in the download panel", () => {
  const label = wholeSearchLabel(
    readModelSearch(new URLSearchParams("protein_chains_min=5&protein_chain_length_min=301&protein_chain_mode=every")),
  );
  assert.equal(label, "At least 5 protein chains · Chain length ≥ 301 residues · Count: Every protein chain in the range");
});

test("should show the chain block, and the way of counting only once a length is set", () => {
  const React = require("react");
  const { renderToStaticMarkup } = require("react-dom/server");
  const FilterPanel = require("../src/app/components/model-search/FilterPanel.tsx").default;
  const render = (query) =>
    renderToStaticMarkup(React.createElement(FilterPanel, { criteria: readModelSearch(new URLSearchParams(query)) }));

  const withoutLength = render("protein_chains_min=5");
  assert.match(withoutLength, /data-filter-block="protein_chains"/);
  assert.match(withoutLength, /<legend[^>]*>Protein chains<\/legend>/);
  assert.match(withoutLength, /At least<\/span><input[^>]*value="5"/);
  assert.match(withoutLength, /data-requires-hint="protein_chain_mode"[^>]*>Add a chain length to choose how chains are counted\./);
  assert.doesNotMatch(withoutLength, /Every protein chain in the range/);

  const withLength = render("protein_chain_length_min=301&protein_chain_mode=every");
  assert.match(withLength, /<input type="radio"[^>]*checked=""[^>]*value="every"/);
  assert.match(render("protein_chain_length_min=301"), /<input type="radio"[^>]*checked=""[^>]*value="at_least"/);
});

// ---------------------------------------------------------------------------
// Patch 43b: the residue filters (S4), in their own block of the Model group.
// ---------------------------------------------------------------------------

const RESIDUE_PARAMETERS = ["residue_type", "residue_conformers_min", "residues_min"];

test("should offer the three residue filters in the Model group's residue block", () => {
  for (const parameter of RESIDUE_PARAMETERS) {
    assert.ok(MODEL_SEARCH_PARAMETERS.includes(parameter), parameter);
    assert.ok(!MODEL_SEARCH_PARAMETERS_NOT_OFFERED.includes(parameter), parameter);
  }
  const residueFilters = MODEL_SEARCH_FILTERS.filter((filter) => filter.block === "residues");
  assert.deepEqual(residueFilters.map((filter) => filter.id), RESIDUE_PARAMETERS);
  assert.ok(residueFilters.every((filter) => filter.group === "model"));
  assert.equal(FILTER_BLOCKS.residues.label, "Residues");
});

test("should restore a shared residue search from its URL, as the API runs it", () => {
  // the researchers' example: "a lysine with more than three conformations"
  const query = "residue_type=LYS&residue_conformers_min=4&residues_min=2";

  const criteria = readModelSearch(new URLSearchParams(query));
  const again = criteriaFromPanel(panelValuesFromCriteria(criteria));

  assert.deepEqual(criteria, [
    ["residue_type", "LYS"],
    ["residue_conformers_min", "4"],
    ["residues_min", "2"],
  ]);
  assert.deepEqual(again, criteria);
  assert.equal(modelSearchQuery(again), query);
});

test("should write residue types upper case, and drop the counts without a residue type", () => {
  assert.deepEqual(criteriaFromPanel({ residue_type: [" lys ", "Arg"], residue_conformers_min: ["4"] }), [
    ["residue_type", "LYS"],
    ["residue_type", "ARG"],
    ["residue_conformers_min", "4"],
  ]);
  // the API answers 400 for a count without a type, so Apply drops it and checks nothing
  const counts = { residue_conformers_min: ["99"], residues_min: ["0"] };
  assert.deepEqual(criteriaFromPanel(counts), []);
  assert.deepEqual(panelProblems(counts), []);
  // a residue type still being typed counts: Apply adds it
  const typed = withDraftValues({ residue_conformers_min: ["4"] }, { residue_type: "lys" });
  const conformers = MODEL_SEARCH_FILTERS.find((filter) => filter.id === "residue_conformers_min");
  assert.equal(requirementMet(conformers, typed), true);
  assert.deepEqual(criteriaFromPanel(typed), [
    ["residue_type", "LYS"],
    ["residue_conformers_min", "4"],
  ]);
});

test("should catch at the field what the API refuses for the residue filters", () => {
  const problems = (values) => panelProblems(values).map((problem) => [problem.parameter, problem.message]);
  const withType = (counts) => problems({ residue_type: ["LYS"], ...counts });

  assert.deepEqual(withType({ residue_conformers_min: ["0"] }), [["residue_conformers_min", "Enter a number from 1 to 16."]]);
  assert.deepEqual(withType({ residue_conformers_min: ["17"] }), [["residue_conformers_min", "Enter a number from 1 to 16."]]);
  assert.deepEqual(withType({ residues_min: ["0"] }), [["residues_min", "Enter 1 or more."]]);
  assert.deepEqual(withType({ residues_min: ["two"] }), [["residues_min", "Enter a whole number."]]);
  assert.deepEqual(withType({ residue_conformers_min: ["16"], residues_min: ["3"] }), []);
});

test("should name a whole search with residue filters in the download panel", () => {
  const label = wholeSearchLabel(readModelSearch(new URLSearchParams("residue_type=LYS&residue_conformers_min=4&residues_min=2")));
  assert.equal(label, "Residue type: LYS · With at least 4 conformers · At least 2 such residues");
});

test("should show the residue block, and its counts only once a residue type is set", () => {
  const React = require("react");
  const { renderToStaticMarkup } = require("react-dom/server");
  const FilterPanel = require("../src/app/components/model-search/FilterPanel.tsx").default;
  const render = (query) =>
    renderToStaticMarkup(React.createElement(FilterPanel, { criteria: readModelSearch(new URLSearchParams(query)) }));

  const withoutType = render("");
  assert.match(withoutType, /data-filter-block="residues"/);
  assert.match(withoutType, /<legend[^>]*>Residues<\/legend>/);
  // both counts wait on the residue type: one hint, no fields
  assert.equal(withoutType.match(/Add a residue type to count its conformers and residues\./g)?.length, 1);
  assert.doesNotMatch(withoutType, /With at least<\/span>/);

  const withType = render("residue_type=LYS&residue_conformers_min=4");
  assert.doesNotMatch(withType, /Add a residue type to count its conformers and residues\./);
  assert.match(withType, /With at least<\/span><input[^>]*value="4"/);
  assert.match(withType, /At least<\/span><input[^>]*placeholder="1"/);
});

test("should include obsolete entries only when the URL says include_obsolete=true", () => {
  // given: the texts Go's strconv.ParseBool, the API's binder, reads as true, then others
  const inputs = [
    new URLSearchParams("include_obsolete=true&model_type=Ensemble"),
    { include_obsolete: ["false", "true"] },
    new URLSearchParams("include_obsolete=1"),
    new URLSearchParams("include_obsolete=TRUE"),
    new URLSearchParams("include_obsolete=t"),
    new URLSearchParams("include_obsolete=false"),
    new URLSearchParams("include_obsolete=yes"),
    {},
  ];

  // when
  const included = inputs.map((input) => readIncludeObsolete(input));

  // then
  assert.deepEqual(included, [true, true, true, true, true, false, false, false]);
});

test("should keep the text search and include_obsolete in an entry list URL", () => {
  // given
  const searches = [
    ["kinase domain", true],
    ["kinase", false],
    ["", true],
    ["", false],
  ];

  // when
  const hrefs = searches.map(([textQuery, includeObsolete]) => browseEntriesHref(textQuery, includeObsolete));

  // then
  assert.deepEqual(hrefs, [
    "/browse?query=kinase+domain&include_obsolete=true",
    "/browse?query=kinase",
    "/browse?include_obsolete=true",
    "/browse",
  ]);
});

test("should keep include_obsolete out of the filters and put it last in every search URL", () => {
  // given
  const url = new URLSearchParams("include_obsolete=true&model_type=Ensemble");
  const criteria = readModelSearch(url);

  // when
  const query = modelSearchQuery(criteria, true);

  // then
  assert.deepEqual(criteria, [["model_type", "Ensemble"]]);
  assert.equal(query, "model_type=Ensemble&include_obsolete=true");
  assert.equal(browseSearchHref([], true), "/browse?include_obsolete=true");
  assert.equal(browseSearchHref(criteria), "/browse?model_type=Ensemble");
  assert.equal(
    modelSearchApiUrl("https://dynamicpdb.com/api/", criteria, true),
    "https://dynamicpdb.com/api/v1/models?model_type=Ensemble&include_obsolete=true",
  );
});

// ---------------------------------------------------------------------------
// The metadata filters: the Crystal block of the Entry group (space group,
// collection temperature, growth pH), and author, refinement software and
// altloc fraction in the Model group.
// ---------------------------------------------------------------------------

const CRYSTAL_FILTERS = ["space_group", "collection_temperature", "growth_ph"];
const METADATA_PARAMETERS = [
  "space_group",
  "collection_temperature_min",
  "collection_temperature_max",
  "growth_ph_min",
  "growth_ph_max",
  "author",
  "refinement_software",
  "altloc_fraction_min",
  "altloc_fraction_max",
];

test("should offer the metadata filters, the crystal ones in the Entry group's crystal block", () => {
  for (const parameter of METADATA_PARAMETERS) {
    assert.ok(MODEL_SEARCH_PARAMETERS.includes(parameter), parameter);
    assert.ok(!MODEL_SEARCH_PARAMETERS_NOT_OFFERED.includes(parameter), parameter);
  }
  const crystalFilters = MODEL_SEARCH_FILTERS.filter((filter) => filter.block === "crystal");
  assert.deepEqual(crystalFilters.map((filter) => filter.id), CRYSTAL_FILTERS);
  assert.ok(crystalFilters.every((filter) => filter.group === "entry"));
  assert.equal(FILTER_BLOCKS.crystal.label, "Crystal");
  for (const id of ["author", "refinement_software", "altloc_fraction"]) {
    assert.equal(MODEL_SEARCH_FILTERS.find((filter) => filter.id === id).group, "model", id);
  }
});

test("should restore a shared metadata search from its URL, as the API runs it", () => {
  const query =
    "space_group=P+21+21+21&space_group=C+1+2+1&collection_temperature_min=270&collection_temperature_max=310" +
    "&growth_ph_max=6.5&author=Fraser%2C+J.S.&refinement_software=PHENIX&altloc_fraction_min=0.1";

  const criteria = readModelSearch(new URLSearchParams(query));
  const again = criteriaFromPanel(panelValuesFromCriteria(criteria));

  assert.deepEqual(criteria, [
    ["space_group", "P 21 21 21"],
    ["space_group", "C 1 2 1"],
    ["collection_temperature_min", "270"],
    ["collection_temperature_max", "310"],
    ["growth_ph_max", "6.5"],
    ["author", "Fraser, J.S."],
    ["refinement_software", "PHENIX"],
    ["altloc_fraction_min", "0.1"],
  ]);
  assert.deepEqual(again, criteria);
  assert.equal(modelSearchQuery(again), query);
  assert.equal(activeFilterCount(criteria, "entry"), 3);
  assert.equal(activeFilterCount(criteria, "model"), 3);
});

test("should keep a name with a comma as one value, and add a name still being typed", () => {
  const typed = withDraftValues({ author: ["Fraser, J.S."] }, { author: " van den Bedem, H. " });

  assert.deepEqual(criteriaFromPanel(typed), [
    ["author", "Fraser, J.S."],
    ["author", "van den Bedem, H."],
  ]);
});

test("should catch at the field what the API refuses for the metadata ranges", () => {
  const problems = (values) => panelProblems(values).map((problem) => [problem.parameter, problem.message]);

  assert.deepEqual(problems({ collection_temperature_min: ["cold"] }), [["collection_temperature_min", "Enter a number."]]);
  assert.deepEqual(problems({ growth_ph_min: ["8"], growth_ph_max: ["6.5"] }), [
    ["growth_ph_min", "The minimum is above the maximum."],
  ]);
  assert.deepEqual(problems({ altloc_fraction_max: ["Infinity"] }), [["altloc_fraction_max", "Enter a number."]]);
  assert.deepEqual(problems({ collection_temperature_min: ["100"], collection_temperature_max: ["100"], altloc_fraction_min: ["0"] }), []);
});

test("should name a whole search with metadata filters in the download panel", () => {
  const label = wholeSearchLabel(
    readModelSearch(
      new URLSearchParams(
        "space_group=P+21+21+21&collection_temperature_min=270&collection_temperature_max=310&growth_ph_max=6.5" +
          "&author=Fraser%2C+J.S.&refinement_software=PHENIX&altloc_fraction_min=0.1",
      ),
    ),
  );
  assert.equal(
    label,
    "Space group: P 21 21 21 · Collection temperature 270–310 K · Growth pH ≤ 6.5 · " +
      "Author: Fraser, J.S. · Refinement software: PHENIX · Altloc fraction ≥ 0.1",
  );
});

test("should show the crystal block with its three filters, and a shared search's values in them", () => {
  const React = require("react");
  const { renderToStaticMarkup } = require("react-dom/server");
  const FilterPanel = require("../src/app/components/model-search/FilterPanel.tsx").default;
  const render = (query) =>
    renderToStaticMarkup(React.createElement(FilterPanel, { criteria: readModelSearch(new URLSearchParams(query)) }));

  const empty = render("");
  assert.match(empty, /data-filter-block="crystal"/);
  assert.match(empty, /<legend[^>]*>Crystal<\/legend>/);
  assert.match(empty, /<legend[^>]*>Collection temperature \(K\)<\/legend>/);
  assert.match(empty, /<legend[^>]*>Growth pH<\/legend>/);
  assert.match(empty, /<option value="P 21 21 21"/);
  assert.match(empty, /<option value="SHELXL-97"/);

  const shared = render("space_group=C+1+2+1&collection_temperature_max=120&altloc_fraction_min=0.1");
  assert.match(shared, /aria-label="Space group values"[^>]*>.*<span>C 1 2 1<\/span>/);
  assert.match(shared, /aria-label="Collection temperature maximum"[^>]*value="120"/);
  assert.match(shared, /aria-label="Altloc fraction minimum"[^>]*value="0.1"/);
});
