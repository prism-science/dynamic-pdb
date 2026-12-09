"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { useId, useState, useTransition, type FormEvent, type ReactNode } from "react";

import {
  activeFilterCount,
  browseEntriesHref,
  browseSearchHref,
  criteriaFromPanel,
  FILTER_BLOCKS,
  FILTER_GROUPS,
  MODEL_SEARCH_FILTERS,
  optionApplies,
  panelProblems,
  panelValuesFromCriteria,
  requirementMet,
  withDraftValues,
  type ChoiceListFilter,
  type FilterBlockId,
  type ModelSearchCriteria,
  type ModelSearchFilter,
  type ModelSearchParameter,
  type NumberFilter,
  type OneOfFilter,
  type OptionFilter,
  type PanelProblem,
  type PanelValues,
  type RangeFilter,
  type YesNoFilter,
} from "@/lib/model-search";

import SearchHelp from "./SearchHelp";
import ValueListField from "./ValueListField";
import styles from "./model-search.module.css";

/** Groups open before anything in them is set. */
const GROUPS_OPEN_BY_DEFAULT = new Set(["entry", "model"]);

/**
 * The filter panel of /browse. It starts from the search in the URL and, on
 * Apply, navigates to the URL of the search it describes: the URL is the
 * search, so Back returns to the previous one and a copied link restores it.
 * The page remounts the panel when the URL's search changes.
 *
 * Applying drops the text search (`query`): filters search models, the text
 * search finds entries, and the two do not combine.
 *
 * Every reader gets every filter, the review flags one included (researcher
 * answer of 17 Nov, Q4); only the issues of a flag are for reviewers and
 * admins, and the API decides that per request.
 *
 * "Include obsolete entries" is not a filter: it brings back the entries the
 * PDB removed from its archive, which the list and the search leave out by
 * default. Ticked alone, /browse stays the entry list and keeps its text
 * search (textQuery).
 */
export default function FilterPanel({
  criteria,
  includeObsolete,
  textQuery,
}: {
  criteria: ModelSearchCriteria;
  includeObsolete: boolean;
  textQuery: string;
}) {
  const router = useRouter();
  const bodyId = useId();
  const includeObsoleteHelpId = useId();
  const [values, setValues] = useState<PanelValues>(() => panelValuesFromCriteria(criteria));
  const [includeObsoleteChecked, setIncludeObsoleteChecked] = useState(includeObsolete);
  const [drafts, setDrafts] = useState<Record<string, string>>({});
  const [problems, setProblems] = useState<PanelProblem[]>([]);
  // Narrow screens only: the panel folds away above the results.
  const [expanded, setExpanded] = useState(false);
  const [searching, startSearch] = useTransition();
  const activeCount = activeFilterCount(criteria);
  // A value still being typed counts for what other filters require: Apply adds it.
  const valuesWithDrafts = withDraftValues(values, drafts);

  function setParameter(parameter: ModelSearchParameter, list: string[]) {
    setValues((current) => ({ ...current, [parameter]: list }));
    setProblems((current) => current.filter((problem) => problem.parameter !== parameter));
  }

  function problemFor(parameter: ModelSearchParameter): string | null {
    return problems.find((problem) => problem.parameter === parameter)?.message ?? null;
  }

  function apply(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const merged = withDraftValues(values, drafts);
    setValues(merged);
    setDrafts({});
    const found = panelProblems(merged);
    setProblems(found);
    if (found.length > 0) {
      return;
    }
    const appliedCriteria = criteriaFromPanel(merged);
    const href =
      appliedCriteria.length > 0
        ? browseSearchHref(appliedCriteria, includeObsoleteChecked)
        : browseEntriesHref(textQuery, includeObsoleteChecked);
    startSearch(() => router.push(href));
  }

  function renderFilter(filter: ModelSearchFilter) {
    if (!requirementMet(filter, valuesWithDrafts)) {
      // Shown in the filter's place until what it requires has a value; Apply drops its value meanwhile.
      return (
        <p key={filter.id} className={styles.fieldHelp} data-requires-hint={filter.id}>
          {filter.requires?.hint}
        </p>
      );
    }
    switch (filter.kind) {
      case "text_list":
        return (
          <ValueListField
            key={filter.id}
            filter={filter}
            values={values[filter.parameter] ?? []}
            draft={drafts[filter.id] ?? ""}
            problem={problemFor(filter.parameter)}
            onValuesChange={(list) => setParameter(filter.parameter, list)}
            onDraftChange={(draft) => setDrafts((current) => ({ ...current, [filter.id]: draft }))}
          />
        );
      case "choice_list":
        return (
          <ChoiceListField
            key={filter.id}
            filter={filter}
            values={values[filter.parameter] ?? []}
            problem={problemFor(filter.parameter)}
            onChange={(list) => setParameter(filter.parameter, list)}
          />
        );
      case "range":
        return (
          <RangeField
            key={filter.id}
            filter={filter}
            values={values}
            problemFor={problemFor}
            onChange={(parameter, value) => setParameter(parameter, value === "" ? [] : [value])}
          />
        );
      case "yes_no":
        return (
          <YesNoField
            key={filter.id}
            filter={filter}
            value={values[filter.parameter]?.[0] ?? ""}
            onChange={(value) => setParameter(filter.parameter, value === "" ? [] : [value])}
          />
        );
      case "option":
        return (
          <OptionField
            key={filter.id}
            filter={filter}
            checked={values[filter.parameter]?.[0] === "true"}
            applies={optionApplies(filter, values, drafts)}
            onChange={(checked) => setParameter(filter.parameter, checked ? ["true"] : [])}
          />
        );
      case "number":
        return (
          <NumberField
            key={filter.id}
            filter={filter}
            value={values[filter.parameter]?.[0] ?? ""}
            problem={problemFor(filter.parameter)}
            onChange={(value) => setParameter(filter.parameter, value === "" ? [] : [value])}
          />
        );
      case "one_of":
        return (
          <OneOfField
            key={filter.id}
            filter={filter}
            value={values[filter.parameter]?.[0] ?? ""}
            problem={problemFor(filter.parameter)}
            onChange={(value) => setParameter(filter.parameter, [value])}
          />
        );
      default:
        throw new Error(`unknown model search filter kind: ${(filter as { kind?: unknown }).kind}`);
    }
  }

  /** A group's filters, those of one block together under the block's label. */
  function renderGroupFilters(filters: readonly ModelSearchFilter[]): ReactNode[] {
    const nodes: ReactNode[] = [];
    let index = 0;
    while (index < filters.length) {
      const block = filters[index].block;
      if (block === undefined) {
        nodes.push(renderFilter(filters[index]));
        index += 1;
        continue;
      }
      const members: ModelSearchFilter[] = [];
      while (index < filters.length && filters[index].block === block) {
        members.push(filters[index]);
        index += 1;
      }
      nodes.push(
        <FilterBlock key={`block-${block}`} block={block}>
          {renderBlockMembers(members)}
        </FilterBlock>,
      );
    }
    return nodes;
  }

  /** A block's filters; those waiting on the same requirement show its hint once. */
  function renderBlockMembers(members: readonly ModelSearchFilter[]): ReactNode[] {
    const hintsShown = new Set<string>();
    return members.flatMap((filter) => {
      const hint = requirementMet(filter, valuesWithDrafts) ? undefined : filter.requires?.hint;
      if (hint !== undefined) {
        if (hintsShown.has(hint)) {
          return [];
        }
        hintsShown.add(hint);
      }
      return [renderFilter(filter)];
    });
  }

  return (
    <form
      className={styles.panel}
      role="search"
      aria-label="Filter models"
      onSubmit={apply}
      noValidate
    >
      <div className={styles.panelHead}>
        <h2 className={styles.panelTitle}>Filter models</h2>
        <button
          type="button"
          className={styles.panelToggle}
          aria-expanded={expanded}
          aria-controls={bodyId}
          onClick={() => setExpanded((current) => !current)}
        >
          {activeCount > 0 ? `Filters (${activeCount})` : "Filters"}
        </button>
      </div>
      <div id={bodyId} className={styles.panelBody} data-expanded={expanded ? "true" : undefined}>
        {FILTER_GROUPS.map((group) => {
          const groupCount = activeFilterCount(criteria, group.id);
          return (
            <details
              key={group.id}
              className={styles.group}
              open={GROUPS_OPEN_BY_DEFAULT.has(group.id) || groupCount > 0}
            >
              <summary className={styles.groupSummary}>
                {group.label}
                {groupCount > 0 ? (
                  <span className={styles.groupCount}>
                    {groupCount}
                    <span className={styles.srOnly}> set</span>
                  </span>
                ) : null}
              </summary>
              <div className={styles.groupBody} data-group={group.id}>
                {renderGroupFilters(MODEL_SEARCH_FILTERS.filter((filter) => filter.group === group.id))}
              </div>
            </details>
          );
        })}

        <div className={styles.option} data-include-obsolete="">
          <label className={styles.choice}>
            <input
              type="checkbox"
              checked={includeObsoleteChecked}
              aria-describedby={includeObsoleteHelpId}
              onChange={(event) => setIncludeObsoleteChecked(event.target.checked)}
            />
            <span>Include obsolete entries</span>
          </label>
          <p className={styles.fieldHelp} id={includeObsoleteHelpId}>
            Entries the PDB obsoleted, withdrew, removed or transferred, which the list leaves out
            unless this is ticked. A search by PDB ID finds them anyway.
          </p>
        </div>

        {problems.length > 0 ? (
          <p className={styles.panelProblem} role="alert">
            Fix the marked fields to search.
          </p>
        ) : null}
        <div className={styles.panelActions}>
          <button type="submit" className={styles.applyButton} disabled={searching}>
            {searching ? "Searching…" : "Apply filters"}
          </button>
          {activeCount > 0 || includeObsolete ? (
            <Link className={styles.clearLink} href={browseEntriesHref(textQuery)}>
              Clear filters
            </Link>
          ) : null}
        </div>
        <SearchHelp />
      </div>
    </form>
  );
}

function ChoiceListField({
  filter,
  values,
  problem,
  onChange,
}: {
  filter: ChoiceListFilter;
  values: string[];
  problem: string | null;
  onChange: (values: string[]) => void;
}) {
  const helpId = useId();
  // A value the API's vocabulary lacks (a hand-edited URL) still shows, so it
  // can be unticked rather than kept invisibly.
  const unknown = values.filter((value) => !filter.choices.some((choice) => choice.value === value));
  const shown = [...filter.choices, ...unknown.map((value) => ({ value, label: value }))];
  return (
    <fieldset className={styles.field} aria-describedby={filter.help ? helpId : undefined}>
      <legend className={styles.fieldLabel}>{filter.label}</legend>
      {filter.help ? (
        <p className={styles.fieldHelp} id={helpId}>
          {filter.help}
        </p>
      ) : null}
      <div className={styles.choices}>
        {shown.map((choice) => {
          const checked = values.includes(choice.value);
          return (
            <label key={choice.value} className={styles.choice}>
              <input
                type="checkbox"
                checked={checked}
                onChange={() =>
                  onChange(
                    checked
                      ? values.filter((value) => value !== choice.value)
                      : [...values, choice.value],
                  )
                }
              />
              <span>{choice.label}</span>
            </label>
          );
        })}
      </div>
      {problem ? (
        <p className={styles.fieldProblem} role="alert">
          {problem}
        </p>
      ) : null}
    </fieldset>
  );
}

function RangeField({
  filter,
  values,
  problemFor,
  onChange,
}: {
  filter: RangeFilter;
  values: PanelValues;
  problemFor: (parameter: ModelSearchParameter) => string | null;
  onChange: (parameter: ModelSearchParameter, value: string) => void;
}) {
  const helpId = useId();
  const label = filter.unit ? `${filter.label} (${filter.unit})` : filter.label;
  const ends = [
    { parameter: filter.minParameter, name: "minimum", placeholder: "min" },
    { parameter: filter.maxParameter, name: "maximum", placeholder: "max" },
  ];
  const messages = [...new Set(ends.map((end) => problemFor(end.parameter)).filter(Boolean))];
  return (
    <fieldset className={styles.range} aria-describedby={filter.help ? helpId : undefined}>
      <legend className={styles.rangeLabel}>{label}</legend>
      <div className={styles.rangeInputs}>
        {ends.map((end, index) => (
          <span key={end.parameter} className={styles.rangeEnd}>
            {index > 0 ? (
              <span className={styles.rangeDash} aria-hidden="true">
                –
              </span>
            ) : null}
            <input
              className={styles.input}
              type="text"
              inputMode={filter.wholeFrom !== undefined ? "numeric" : "decimal"}
              autoComplete="off"
              aria-label={`${filter.label} ${end.name}`}
              placeholder={end.placeholder}
              value={values[end.parameter]?.[0] ?? ""}
              aria-invalid={problemFor(end.parameter) ? true : undefined}
              onChange={(event) => onChange(end.parameter, event.target.value)}
            />
          </span>
        ))}
      </div>
      {filter.help ? (
        <p className={styles.fieldHelp} id={helpId}>
          {filter.help}
        </p>
      ) : null}
      {messages.map((message) => (
        <p key={message} className={styles.fieldProblem} role="alert">
          {message}
        </p>
      ))}
    </fieldset>
  );
}

function YesNoField({
  filter,
  value,
  onChange,
}: {
  filter: YesNoFilter;
  value: string;
  onChange: (value: string) => void;
}) {
  const name = useId();
  const helpId = useId();
  const options = [
    { value: "", label: filter.anyLabel },
    { value: "true", label: filter.yesLabel },
    { value: "false", label: filter.noLabel },
  ];
  return (
    <fieldset className={styles.field} aria-describedby={filter.help ? helpId : undefined}>
      <legend className={styles.fieldLabel}>{filter.label}</legend>
      {filter.help ? (
        <p className={styles.fieldHelp} id={helpId}>
          {filter.help}
        </p>
      ) : null}
      <div className={styles.choices}>
        {options.map((option) => (
          <label key={option.value || "any"} className={styles.choice}>
            <input
              type="radio"
              name={name}
              value={option.value}
              checked={value === option.value}
              onChange={() => onChange(option.value)}
            />
            <span>{option.label}</span>
          </label>
        ))}
      </div>
    </fieldset>
  );
}

/**
 * A checkbox that changes how another filter matches. It stays visible but
 * disabled while that filter is empty, saying why; Apply drops it then.
 */
function OptionField({
  filter,
  checked,
  applies,
  onChange,
}: {
  filter: OptionFilter;
  checked: boolean;
  applies: boolean;
  onChange: (checked: boolean) => void;
}) {
  const helpId = useId();
  return (
    <div className={styles.option}>
      <label className={styles.choice} data-disabled={applies ? undefined : "true"}>
        <input
          type="checkbox"
          checked={checked && applies}
          disabled={!applies}
          aria-describedby={helpId}
          onChange={(event) => onChange(event.target.checked)}
        />
        <span>{filter.label}</span>
      </label>
      <p className={styles.fieldHelp} id={helpId}>
        {applies ? filter.help : filter.needsValueHint}
      </p>
    </div>
  );
}

/** Filters that work together, under one label and one line of help. */
function FilterBlock({ block, children }: { block: FilterBlockId; children: ReactNode }) {
  const helpId = useId();
  const text = FILTER_BLOCKS[block];
  return (
    <fieldset className={styles.block} aria-describedby={helpId} data-filter-block={block}>
      <legend className={styles.blockLabel}>{text.label}</legend>
      <p className={styles.fieldHelp} id={helpId}>
        {text.help}
      </p>
      {children}
    </fieldset>
  );
}

/** One whole number, its label read around the box: "At least [5] protein chains". */
function NumberField({
  filter,
  value,
  problem,
  onChange,
}: {
  filter: NumberFilter;
  value: string;
  problem: string | null;
  onChange: (value: string) => void;
}) {
  const inputId = useId();
  const helpId = useId();
  const [before, after = ""] = filter.label.split("…");
  return (
    <div className={styles.field}>
      <label className={styles.numberLabel} htmlFor={inputId}>
        <span>{before.trim()}</span>
        <input
          id={inputId}
          className={[styles.input, styles.numberInput].filter(Boolean).join(" ")}
          type="text"
          inputMode="numeric"
          autoComplete="off"
          placeholder={filter.placeholder}
          value={value}
          aria-invalid={problem ? true : undefined}
          aria-describedby={filter.help ? helpId : undefined}
          onChange={(event) => onChange(event.target.value)}
        />
        <span>{after.trim()}</span>
      </label>
      {filter.help ? (
        <p className={styles.fieldHelp} id={helpId}>
          {filter.help}
        </p>
      ) : null}
      {problem ? (
        <p className={styles.fieldProblem} role="alert">
          {problem}
        </p>
      ) : null}
    </div>
  );
}

/** One value from a short list; the API's default is ticked when the URL says nothing. */
function OneOfField({
  filter,
  value,
  problem,
  onChange,
}: {
  filter: OneOfFilter;
  value: string;
  problem: string | null;
  onChange: (value: string) => void;
}) {
  const name = useId();
  const helpId = useId();
  const current = value === "" ? filter.defaultValue : value;
  return (
    <fieldset className={styles.field} aria-describedby={filter.help ? helpId : undefined}>
      <legend className={styles.fieldLabel}>{filter.label}</legend>
      {filter.help ? (
        <p className={styles.fieldHelp} id={helpId}>
          {filter.help}
        </p>
      ) : null}
      <div className={styles.choices}>
        {filter.choices.map((choice) => (
          <label key={choice.value} className={styles.choice}>
            <input
              type="radio"
              name={name}
              value={choice.value}
              checked={current === choice.value}
              onChange={() => onChange(choice.value)}
            />
            <span>{choice.label}</span>
          </label>
        ))}
      </div>
      {problem ? (
        <p className={styles.fieldProblem} role="alert">
          {problem}
        </p>
      ) : null}
    </fieldset>
  );
}
