"use client";

import { useEffect, useLayoutEffect, useRef, type RefObject } from "react";

import {
  archivePlace,
  isEmptySelection,
  selectionSize,
  selectionSizeText,
  type ArchivePlace,
} from "@/lib/download-selection";

import { useDownloadSelection, type ArchiveState } from "./DownloadSelectionProvider";
import SelectionDrawer from "./SelectionDrawer";
import styles from "./download-selection.module.css";

/** The room the page leaves for the bar, written on <html> while the bar shows. */
const BAR_SPACE = "--selection-bar-space";

// Layout effects do nothing on the server, and React 18 warns about them there.
const useLayoutEffectInBrowser = typeof window === "undefined" ? useEffect : useLayoutEffect;

/**
 * The bar at the bottom of the screen on /browse and entry pages: how much is
 * selected, how the archive is coming along, and the way into the drawer.
 * With nothing selected it is only the way back to a followed archive (or a
 * notice): no count and no "Review and download". Hidden when there is none
 * of these. Fixed to the screen's edge; the page leaves room for it.
 */
export default function SelectionBar() {
  const context = useDownloadSelection();
  const bar = useRef<HTMLDivElement>(null);
  const selection = context?.selection ?? null;
  const empty = selection === null || isEmptySelection(selection);
  const showBar =
    context !== null && context.ready && (!empty || context.selection.download !== null || context.notice !== null);
  useBarSpace(bar, showBar);

  if (context === null || !context.ready || selection === null) {
    return null;
  }
  const archive = context.archives[0]?.state ?? { kind: "none" };
  const place = archivePlace(selection, null);
  const openDrawer = () => context.setDrawerOpen(true);
  if (!showBar && !context.drawerOpen) {
    return null;
  }
  // The drawer stays mounted, in the same place, while it is open: clearing the selection or
  // forgetting the archive there hides the bar but never closes the drawer.
  return (
    <>
      {showBar ? (
        <>
          <div className={styles.barSpace} aria-hidden="true" />
          <div ref={bar} className={styles.bar} role="region" aria-label="Download selection">
            <div className={styles.barInner}>
              {empty ? null : (
                <p className={styles.barCount} aria-live="polite">
                  {`${capitalize(selectionSizeText(selectionSize(selection)))} selected`}
                </p>
              )}
              <ArchiveBadge archive={archive} place={place} onOpen={openDrawer} />
              {context.notice !== null && !context.drawerOpen ? (
                <p className={styles.barNotice} role="alert">
                  {context.notice}{" "}
                  <button type="button" className={styles.linkButton} onClick={context.dismissNotice}>
                    Dismiss
                  </button>
                </p>
              ) : null}
              {empty ? (
                selection.download !== null ? (
                  <button type="button" className={styles.primaryButton} aria-label="Open the archive" onClick={openDrawer}>
                    Open
                  </button>
                ) : null
              ) : (
                <button type="button" className={styles.primaryButton} onClick={openDrawer}>
                  {/* Only this selection's own archive is downloaded from the bar; an earlier one waits in the panel. */}
                  {place === "current" && archive.kind === "view" && archive.view.kind === "ready"
                    ? "Download the archive"
                    : "Review and download"}
                </button>
              )}
            </div>
          </div>
        </>
      ) : null}
      <SelectionDrawer />
    </>
  );
}

/**
 * Writes the bar's height to --selection-bar-space on <html> while it shows,
 * and again whenever it changes (its line wraps on a narrow screen), so the
 * page's end, its sticky panels and its notices stay clear of it.
 */
function useBarSpace(bar: RefObject<HTMLDivElement | null>, shown: boolean) {
  useLayoutEffectInBrowser(() => {
    const root = document.documentElement;
    const element = bar.current;
    if (!shown || element === null) {
      root.style.removeProperty(BAR_SPACE);
      return;
    }
    const write = () => root.style.setProperty(BAR_SPACE, `${Math.ceil(element.getBoundingClientRect().height)}px`);
    write();
    const observer = new ResizeObserver(write);
    observer.observe(element);
    return () => {
      observer.disconnect();
      root.style.removeProperty(BAR_SPACE);
    };
  }, [bar, shown]);
}

/**
 * The archive's state in a few words, with a spinner while it is on its way; a
 * status region, so it is announced while the drawer is closed. Clicking it
 * opens the drawer, which shows the archive.
 */
function ArchiveBadge({
  archive,
  place,
  onOpen,
}: {
  archive: ArchiveState;
  place: ArchivePlace;
  onOpen: () => void;
}) {
  const text = archiveBadgeText(archive, place);
  const onItsWay = archive.kind === "loading" || (archive.kind === "view" && archive.view.kind === "in_progress");
  return (
    <p
      className={text === null ? styles.barArchiveEmpty : styles.barArchive}
      role="status"
      data-archive={archive.kind === "view" ? archive.view.kind : archive.kind}
      data-archive-place={place}
    >
      {text === null ? null : (
        <button type="button" className={styles.barArchiveButton} onClick={onOpen}>
          {onItsWay ? <span className={`${styles.spinner} ${styles.spinnerSmall}`} aria-hidden="true" /> : null}
          {text}
        </button>
      )}
    </p>
  );
}

function archiveBadgeText(archive: ArchiveState, place: ArchivePlace): string | null {
  switch (archive.kind) {
    case "none":
      return null;
    case "loading":
      return "Archive: checking…";
    case "problem":
    case "unknown":
      return "Archive: needs attention";
    case "view":
      switch (archive.view.kind) {
        case "in_progress":
          return `Archive: ${archive.view.step.toLowerCase()}…`;
        case "preview":
          return archive.view.preview.overLimit ? "Archive too large" : "Archive: ready to build";
        case "ready":
          return readyBadgeText(place);
        case "blocked":
          return "Archive too large";
        case "failed":
          return "Archive failed";
        case "expired":
          return "Archive expired";
        default:
          throw new Error(`unknown archive view: ${String((archive.view as { kind: never }).kind)}`);
      }
    default:
      throw new Error(`unknown archive state: ${String((archive as { kind: never }).kind)}`);
  }
}

/** A ready archive: the reader's only one (nothing selected), this selection's, or an earlier selection's. */
function readyBadgeText(place: ArchivePlace): string {
  switch (place) {
    case "lone":
      return "Your archive is ready";
    case "current":
      return "Archive ready";
    case "earlier":
      return "Earlier archive ready";
    case "none":
      throw new Error("a ready archive with no archive followed");
    default:
      throw new Error(`unknown archive place: ${String(place satisfies never)}`);
  }
}

function capitalize(text: string): string {
  return text.charAt(0).toUpperCase() + text.slice(1);
}
