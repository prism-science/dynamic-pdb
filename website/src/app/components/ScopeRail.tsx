"use client";

import { useLayoutEffect, useMemo, useRef, useState } from "react";
import Link from "next/link";

import type { ArchiveStatus } from "@/lib/archive-status";
import type { EntryModel } from "@/lib/entry-models";
import { MODEL_FIGURES_HINT } from "@/lib/hints";
import { WithdrawnCoordinatesLabel } from "./ArchiveLabels";
import DeleteEntryButton from "./DeleteEntryButton";
import Hint from "./Hint";
import {
  bestMetricValues,
  formatMetric,
  isBestMetricValue,
  metricSpec,
  metricSpecs,
  sortModelsByMetric,
  type MetricSpec,
} from "@/lib/model-metrics";

import styles from "./ScopeRail.module.css";

/** Kept in step with the transition the rows are given below. */
const ROW_SLIDE_MS = 320;

const dateFormatter = new Intl.DateTimeFormat("en-US", {
  year: "numeric",
  month: "short",
  day: "numeric",
});

/**
 * The models of one entry, and which one the page is currently about.
 *
 * There is no row for the entry itself. Every tab on this page is a tab of some
 * model -- the coordinates, the metrics, the files are all one model's -- so a
 * scope with no model selected would be a page with nothing to show. Landing on
 * the entry lands on a model.
 *
 * Everything about a model that tells it from the others is on its row, all
 * the time: its name, what made it and when, and the five figures, in columns
 * under heads that order the list by any one of them. The reader compares
 * without leaving the model they are on, and without opening anything.
 */
export default function ScopeRail({
  entryId,
  models,
  activeModelId,
  tab,
  sort,
  direction,
  addModelHref,
  editEntryHref,
  editModelHref,
  canDeleteEntry = false,
  entryArchiveStatus = null,
}: {
  entryId: string;
  models: EntryModel[];
  activeModelId: string | null;
  /** The tab the reader is on, carried across the switch. */
  tab: string | null;
  /** The metric the list is ordered by, from the URL; null keeps deposit order. */
  sort: string | null;
  /** "asc" or "desc" from the URL; anything else means the metric's own. */
  direction: string | null;
  /** Omitted for signed-out visitors, who cannot add one. */
  addModelHref?: string | null;
  /** Omitted for signed-out visitors, who cannot edit. */
  editEntryHref?: string | null;
  /** The model on screen; omitted when there is none or the visitor cannot edit. */
  editModelHref?: string | null;
  /** True only for sessions holding entries.delete (reviewers, on dev). */
  canDeleteEntry?: boolean;
  /** The entry's archive status: when the PDB removed the entry, its computed models are labelled. */
  entryArchiveStatus?: ArchiveStatus | null;
}) {
  const [order, setOrder] = useState<{ spec: MetricSpec | null; ascending: boolean }>(
    () => {
      const spec = metricSpec(sort);
      return {
        spec,
        // Each metric knows which way is better, so the URL only has to carry a
        // direction when the reader turned it around.
        ascending:
          direction === "desc"
            ? false
            : direction === "asc"
              ? true
              : (spec?.lowerIsBetter ?? true),
      };
    },
  );

  const base = `/entries/${encodeURIComponent(entryId)}`;

  const query = (spec: MetricSpec | null, asc: boolean) => {
    const params = new URLSearchParams();
    if (tab) {
      params.set("tab", tab);
    }
    if (spec) {
      params.set("sort", String(spec.key));
      if (asc !== spec.lowerIsBetter) {
        params.set("dir", asc ? "asc" : "desc");
      }
    }
    const search = params.toString();
    return search ? `?${search}` : "";
  };

  const sorted = useMemo(
    () =>
      order.spec === null
        ? models
        : sortModelsByMetric(models, order.spec, order.ascending),
    [models, order],
  );
  const best = useMemo(() => bestMetricValues(models), [models]);

  // Slide the rows from where they were to where the new order puts them, so
  // the reorder is something the reader watches rather than a list that blinks
  // into a different arrangement.
  //
  // The "where they were" is taken in the click handler, in the same frame as
  // the click, and thrown away once it has been used.
  const rowRefs = useRef<Map<string, HTMLAnchorElement>>(new Map());
  const topsBeforeSort = useRef<Map<string, number> | null>(null);
  const listRef = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    const before = topsBeforeSort.current;
    topsBeforeSort.current = null;
    if (before === null) {
      return;
    }

    let moved = false;
    rowRefs.current.forEach((node, id) => {
      const previous = before.get(id);
      if (previous === undefined) {
        return;
      }
      const delta = previous - node.getBoundingClientRect().top;
      if (delta === 0) {
        return;
      }
      moved = true;
      node.style.transition = "none";
      node.style.transform = `translateY(${delta}px)`;
      requestAnimationFrame(() => {
        node.style.transition = "transform 300ms cubic-bezier(0.2, 0.7, 0.3, 1)";
        node.style.transform = "";
      });
    });

    // A row in flight is not where it looks like it is, so a click during the
    // slide would open the model the reader was not pointing at. The list stops
    // taking clicks until everything has landed.
    const list = listRef.current;
    if (!moved || list === null) {
      return;
    }
    list.style.pointerEvents = "none";
    const settled = window.setTimeout(() => {
      list.style.pointerEvents = "";
    }, ROW_SLIDE_MS);
    return () => {
      window.clearTimeout(settled);
      list.style.pointerEvents = "";
    };
  }, [sorted]);

  const pick = (spec: MetricSpec) => {
    if (!window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
      const tops = new Map<string, number>();
      rowRefs.current.forEach((node, id) => {
        tops.set(id, node.getBoundingClientRect().top);
      });
      topsBeforeSort.current = tops;
    }
    const next =
      order.spec?.key === spec.key
        ? { spec, ascending: !order.ascending }
        : { spec, ascending: spec.lowerIsBetter };
    setOrder(next);
    // The order belongs in the URL: it survives the move to another model, it
    // comes back on reload, and it can be sent to someone else. Written
    // straight to history rather than pushed through the router, because
    // nothing the server renders depends on it.
    if (typeof window !== "undefined") {
      window.history.replaceState(
        null,
        "",
        `${window.location.pathname}${query(next.spec, next.ascending)}`,
      );
    }
  };

  return (
    <div className={styles.column}>
      <aside className={styles.rail} aria-label="Models" data-tour="rail">
        <p className={styles.heading}>
          Models
          <span className={styles.count}>{models.length}</span>
          <Hint label="About these figures" note={MODEL_FIGURES_HINT} />
        </p>

        {/* The column heads of the figures, and the way to order by one. */}
        <div className={styles.heads} role="group" aria-label="Sort models">
          {metricSpecs.map((spec) => {
            const active = order.spec?.key === spec.key;
            return (
              <button
                key={String(spec.key)}
                type="button"
                className={styles.head}
                data-active={active ? "true" : undefined}
                aria-pressed={active}
                title={`Order by ${spec.label}`}
                onClick={() => pick(spec)}
              >
                {spec.short}
                {active ? (
                  <span aria-hidden="true">{order.ascending ? " ↑" : " ↓"}</span>
                ) : null}
              </button>
            );
          })}
        </div>

        <nav className={styles.list} ref={listRef}>
          {sorted.map((model) => (
            <Link
              key={model.id}
              ref={(node) => {
                if (node) {
                  rowRefs.current.set(model.id, node);
                } else {
                  rowRefs.current.delete(model.id);
                }
              }}
              className={styles.row}
              data-current={activeModelId === model.id ? "true" : undefined}
              aria-current={activeModelId === model.id ? "page" : undefined}
              href={`${base}/models/${encodeURIComponent(model.id)}${query(
                order.spec,
                order.ascending,
              )}`}
              prefetch={false}
              scroll={false}
            >
              <span className={styles.rowTop}>
                <span
                  className={styles.thumb}
                  data-empty={model.thumbnailImageURL ? undefined : "true"}
                >
                  {model.thumbnailImageURL ? (
                    // eslint-disable-next-line @next/next/no-img-element
                    <img src={model.thumbnailImageURL} alt="" />
                  ) : null}
                </span>
                <span className={styles.rowText}>
                  <span className={styles.name} title={model.title}>
                    {model.title}
                  </span>
                  <span className={styles.meta}>
                    {[model.software, formatDate(model.createdAt)]
                      .filter(Boolean)
                      .join(" · ")}
                  </span>
                  <WithdrawnCoordinatesLabel modelType={model.modelType} entryStatus={entryArchiveStatus} />
                </span>
              </span>

              <span className={styles.strip}>
                {metricSpecs.map((spec) => {
                  const value = model.metrics[spec.key];
                  const has = typeof value === "number";
                  return (
                    <span
                      key={String(spec.key)}
                      className={styles.stripCell}
                      data-status={has ? spec.status(value) : "none"}
                      data-sorted={order.spec?.key === spec.key ? "true" : undefined}
                      data-best={isBestMetricValue(model, spec.key, best) ? "true" : undefined}
                      title={
                        has
                          ? `${spec.label} ${formatMetric(spec, value)}`
                          : `${spec.label} not recorded for this model`
                      }
                    >
                      {has ? formatMetric(spec, value) : "—"}
                    </span>
                  );
                })}
              </span>
            </Link>
          ))}
        </nav>

        {addModelHref ? (
          <Link className={styles.add} href={addModelHref}>
            + Add model
          </Link>
        ) : null}
        {editModelHref ? (
          <Link className={styles.add} href={editModelHref}>
            Edit model
          </Link>
        ) : null}
        {editEntryHref ? (
          <Link className={styles.add} href={editEntryHref}>
            Edit entry
          </Link>
        ) : null}
        {canDeleteEntry ? <DeleteEntryButton entryId={entryId} /> : null}
      </aside>
    </div>
  );
}

function formatDate(value: string): string {
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? "" : dateFormatter.format(date);
}
