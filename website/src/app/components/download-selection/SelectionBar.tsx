"use client";

import { isEmptySelection, selectionSize, selectionSizeText } from "@/lib/download-selection";

import { useDownloadSelection, type ArchiveState } from "./DownloadSelectionProvider";
import SelectionDrawer from "./SelectionDrawer";
import styles from "./download-selection.module.css";

/**
 * The bar at the bottom of /browse and entry pages: how much is selected, how
 * the archive is coming along, and the way into the drawer. With nothing
 * selected it is only the way back to a followed archive (or a notice): no
 * count and no "Review and download". Hidden when there is none of these.
 */
export default function SelectionBar() {
  const context = useDownloadSelection();
  if (context === null || !context.ready) {
    return null;
  }
  const { selection } = context;
  const empty = isEmptySelection(selection);
  const archive = context.archives[0]?.state ?? { kind: "none" };
  const openDrawer = () => context.setDrawerOpen(true);
  const showBar = !empty || selection.download !== null || context.notice !== null;
  if (!showBar && !context.drawerOpen) {
    return null;
  }
  // The drawer stays mounted, in the same place, while it is open: clearing the selection or
  // forgetting the archive there hides the bar but never closes the drawer.
  return (
    <>
      {showBar ? (
        <div className={styles.bar} role="region" aria-label="Download selection">
          {empty ? null : (
            <p className={styles.barCount} aria-live="polite">
              {`${capitalize(selectionSizeText(selectionSize(selection)))} selected`}
            </p>
          )}
          <ArchiveBadge archive={archive} lone={empty} onOpen={openDrawer} />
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
              {archive.kind === "view" && archive.view.kind === "ready"
                ? "Download the archive"
                : "Review and download"}
            </button>
          )}
        </div>
      ) : null}
      <SelectionDrawer />
    </>
  );
}

/**
 * The archive's state in a few words, with a spinner while it is on its way; a
 * status region, so it is announced while the drawer is closed. Clicking it
 * opens the drawer, which shows the archive. lone: nothing is selected, so the
 * archive is all the bar shows.
 */
function ArchiveBadge({ archive, lone, onOpen }: { archive: ArchiveState; lone: boolean; onOpen: () => void }) {
  const text = archiveBadgeText(archive, lone);
  const onItsWay = archive.kind === "loading" || (archive.kind === "view" && archive.view.kind === "in_progress");
  return (
    <p
      className={text === null ? styles.barArchiveEmpty : styles.barArchive}
      role="status"
      data-archive={archive.kind === "view" ? archive.view.kind : archive.kind}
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

function archiveBadgeText(archive: ArchiveState, lone: boolean): string | null {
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
          return archive.view.preview.overLimit ? "Archive too large" : "Archive preview ready";
        case "ready":
          return lone ? "Your archive is ready" : "Archive ready";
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

function capitalize(text: string): string {
  return text.charAt(0).toUpperCase() + text.slice(1);
}
