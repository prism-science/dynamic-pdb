"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { useEffect, useId, useRef, useState } from "react";

import { MAX_ARCHIVE_BYTES, scriptPageHref } from "@/lib/download-instructions";
import {
  archivePlace,
  clearedSelection,
  FILE_CHOICES,
  fileChoiceText,
  formatDecimalBytes,
  isEmptySelection,
  removeLeftOut,
  removePicked,
  removeWholeSearch,
  REUSE_LICENSE_URL,
  REUSE_TERMS,
  reusableSelectionId,
  selectionSize,
  selectionSizeText,
  withAddDepositedModels,
  withDownload,
  type ArchivePlace,
  type FileChoice,
  type SelectedModel,
} from "@/lib/download-selection";

import { useDownloadSelection } from "./DownloadSelectionProvider";
import {
  ArchiveCards,
  ArchiveDetails,
  EarlierArchive,
  LoneArchive,
  ProblemNotice,
  SELECTION_REVIEW_ID,
  StartingProgress,
} from "./FollowedArchives";
import SelectionFileChecks from "./SelectionFileChecks";
import styles from "./download-selection.module.css";

/** Models listed before "Show all". */
const MODELS_SHOWN = 50;

/**
 * The drawer of the download panel: what is selected, which files, one click
 * for the archive, and the archive until it can be downloaded. A modal dialog,
 * so focus stays inside and Escape closes it.
 */
export default function SelectionDrawer() {
  const context = useDownloadSelection();
  const dialog = useRef<HTMLDialogElement>(null);
  const headingId = useId();
  const open = context?.drawerOpen ?? false;

  useEffect(() => {
    const element = dialog.current;
    if (element === null) {
      return;
    }
    if (open && !element.open) {
      element.showModal();
      // Opened while an archive is on its way or has ended: show it rather than the top of the selection.
      element.querySelector("[data-archive-progress], [data-archive-outcome]")?.scrollIntoView({ block: "nearest" });
    } else if (!open && element.open) {
      element.close();
    }
  }, [open]);

  if (context === null) {
    return null;
  }
  return (
    <dialog
      ref={dialog}
      className={styles.drawer}
      aria-labelledby={headingId}
      onClose={() => context.setDrawerOpen(false)}
    >
      <div className={styles.drawerHead}>
        <h2 id={headingId} className={styles.drawerTitle}>
          Download selection
        </h2>
        <button
          type="button"
          className={styles.closeButton}
          aria-label="Close"
          onClick={() => context.setDrawerOpen(false)}
        >
          ×
        </button>
      </div>
      {open ? <DrawerBody /> : null}
    </dialog>
  );
}

/**
 * The panel on one screen (design option B): what is selected in one line,
 * with its lists folded behind "Show models"; the Deposited option; the files;
 * and one main action, "Get the archive", whose place the archive then takes
 * (on its way, ready, too large, failed). What it holds, checksums, reuse terms
 * and IDs fold under Details. An archive of an earlier selection, or of other
 * files, keeps a row of its own and never takes the main action.
 */
function DrawerBody() {
  const context = useDownloadSelection();
  // The followed archive's files, when it is this selection's: its place is then the archive's.
  const [fileChoice, setFileChoice] = useState<FileChoice | null>(() =>
    context !== null && context.selection.download !== null && archivePlace(context.selection, null) === "current"
      ? context.selection.download.fileChoice
      : null,
  );
  const [showModels, setShowModels] = useState(false);
  const listId = useId();
  const fileChoiceName = useId();
  if (context === null) {
    return null;
  }
  const { selection, pending, problem } = context;
  const empty = isEmptySelection(selection);
  const place = archivePlace(selection, fileChoice);
  const startProblem =
    problem !== null && (problem.operation === "start" || problem.operation === "save") ? problem.problem : null;
  // "Select fewer" (over the size limit): the lists open, and the summary line above them takes the focus.
  const makeSmaller = () => {
    setShowModels(true);
    const summary = document.getElementById(SELECTION_REVIEW_ID);
    summary?.scrollIntoView({ block: "start" });
    summary?.focus();
  };

  return (
    <div className={styles.drawerBody}>
      {context.notice !== null ? (
        <p className={styles.notice} role="alert">
          {context.notice}{" "}
          <button type="button" className={styles.linkButton} onClick={context.dismissNotice}>
            Dismiss
          </button>
        </p>
      ) : null}
      {empty ? (
        <p className={styles.muted}>
          Nothing selected yet. Use Select on an entry, tick models in a filtered list, or select all results of a
          search.
        </p>
      ) : (
        <>
          <div className={styles.summaryRow}>
            <SelectionSummaryLine />
            <button
              type="button"
              className={styles.linkButton}
              aria-expanded={showModels}
              aria-controls={listId}
              onClick={() => setShowModels((value) => !value)}
            >
              {showModels ? "Hide models" : "Show models"}
            </button>
          </div>
          {showModels ? (
            <div id={listId} className={styles.selectionLists}>
              <SelectionLists />
            </div>
          ) : null}
          <label className={styles.checkLabel}>
            <input
              type="checkbox"
              className={styles.checkbox}
              checked={selection.addDepositedModels}
              onChange={(event) => {
                const add = event.currentTarget.checked;
                context.update((current) => withAddDepositedModels(current, add));
              }}
            />
            <span>
              Also select each entry&rsquo;s Deposited model{" "}
              <span className={styles.muted}>(it holds the PDB&rsquo;s original mmCIF)</span>
            </span>
          </label>
          <FileChoices
            name={fileChoiceName}
            value={fileChoice}
            onChange={setFileChoice}
            addDepositedModels={selection.addDepositedModels}
          />
          {place === "current" ? (
            <ArchiveCards onMakeSmaller={makeSmaller} />
          ) : pending === "start" ? (
            <StartingProgress savingSelection={reusableSelectionId(selection) === null} />
          ) : (
            <GetArchive fileChoice={fileChoice} />
          )}
          {startProblem !== null ? <ProblemNotice problem={startProblem} /> : null}
        </>
      )}
      {place === "lone" ? <LoneArchive /> : null}
      {place === "earlier" ? <EarlierArchive fileChoice={fileChoice} /> : null}
      <PanelDetails place={place} />
    </div>
  );
}

/** What is selected, in one line: the saved count, or the count the panel can tell before saving. */
function SelectionSummaryLine() {
  const context = useDownloadSelection();
  if (context === null) {
    return null;
  }
  const { selection } = context;
  const frozen = reusableSelectionId(selection) !== null ? selection.frozen : null;
  const size = selectionSize(selection);
  return (
    <p className={styles.size} id={SELECTION_REVIEW_ID} tabIndex={-1} data-selection-summary="">
      {frozen !== null
        ? `${countText(frozen.modelCount, "model")} in ${countText(frozen.entryCount, "entry", "entries")}`
        : capitalize(selectionSizeText(size))}
      {frozen === null && (size.approximate || size.atLeast) ? (
        <span className={styles.muted}> · the exact count comes when it is saved</span>
      ) : null}
    </p>
  );
}

/** The three file choices as one row of options, with the help of the chosen one only. */
function FileChoices({
  name,
  value,
  onChange,
  addDepositedModels,
}: {
  name: string;
  value: FileChoice | null;
  onChange: (choice: FileChoice) => void;
  addDepositedModels: boolean;
}) {
  return (
    <fieldset className={styles.fileChoices}>
      <legend className={styles.sectionTitle}>Files</legend>
      <div className={styles.segments}>
        {FILE_CHOICES.map((choice) => (
          <label key={choice} className={styles.segment}>
            <input
              type="radio"
              name={name}
              value={choice}
              checked={value === choice}
              onChange={() => onChange(choice)}
            />
            <span>{fileChoiceText(choice).label}</span>
          </label>
        ))}
      </div>
      <p className={styles.help} data-file-choice-help="">
        {value === null ? "Choose which files the archive holds." : fileChoiceText(value).description}
      </p>
      {value === "original_mmcif" && !addDepositedModels ? (
        <p className={styles.hint} role="note">
          Only Deposited models hold the original mmCIF. Tick &ldquo;Also select each entry&rsquo;s Deposited
          model&rdquo; to get it for computed models too.
        </p>
      ) : null}
    </fieldset>
  );
}

/**
 * The main action and the way for any size: "Get the archive" saves the
 * selection if needed and asks for the archive, built at once; "Use the script"
 * opens the script's instructions for this selection, saving it first if needed.
 */
function GetArchive({ fileChoice }: { fileChoice: FileChoice | null }) {
  const context = useDownloadSelection();
  const router = useRouter();
  // A slow save may answer after the reader closed the panel and moved on: then the save is kept, but
  // nothing takes them to the script.
  const shown = useRef(true);
  useEffect(() => {
    shown.current = true;
    return () => {
      shown.current = false;
    };
  }, []);
  if (context === null) {
    return null;
  }
  const { selection, pending } = context;
  const savedId = reusableSelectionId(selection);
  return (
    <div className={styles.getArchive} data-get-archive="">
      <p className={styles.actions}>
        <button
          type="button"
          className={styles.primaryButton}
          disabled={!context.ready || pending !== null || fileChoice === null}
          onClick={() => {
            if (fileChoice !== null) {
              context.startDownload(fileChoice);
            }
          }}
        >
          Get the archive
        </button>
        {savedId !== null ? (
          <Link className={styles.secondaryButton} href={scriptPageHref(savedId, fileChoice)}>
            Use the script
          </Link>
        ) : (
          <button
            type="button"
            className={styles.secondaryButton}
            disabled={!context.ready || pending !== null}
            onClick={async () => {
              const id = await context.saveSelection();
              if (id !== null && shown.current) {
                router.push(scriptPageHref(id, fileChoice));
              }
            }}
          >
            {pending === "save" ? "Saving the selection…" : "Use the script"}
          </button>
        )}
      </p>
      <p className={styles.help}>
        {fileChoice === null
          ? "Choose the files first."
          : `One zip holds up to ${formatDecimalBytes(MAX_ARCHIVE_BYTES)}; that is checked before any file is read. The script has no size limit.`}
      </p>
    </div>
  );
}

/**
 * Details, folded: what the archive holds, its checksums and manifest, the
 * reuse terms, the saved selection's ID (for the script) with each file's last
 * check, and forgetting the archive. Shown once there is something to detail.
 */
function PanelDetails({ place }: { place: ArchivePlace }) {
  const context = useDownloadSelection();
  if (context === null) {
    return null;
  }
  const { selection } = context;
  const frozen = reusableSelectionId(selection) !== null ? selection.frozen : null;
  const archives = selection.download !== null ? context.archives : [];
  if (frozen === null && archives.length === 0) {
    return null;
  }
  const scriptFileChoice =
    frozen !== null && selection.download !== null && selection.download.selectionId === frozen.id
      ? selection.download.fileChoice
      : null;
  return (
    <details className={styles.details} data-panel-details="">
      <summary className={styles.detailsSummary}>Details: what the archive holds, checksums, reuse terms</summary>
      <div className={styles.detailsBody}>
        {/* The earlier archive keeps its details here too: its row above has only its downloads. */}
        {place === "earlier" && archives.length > 0 ? (
          <p className={styles.sectionTitle} data-earlier-archive-details="">
            Earlier archive
          </p>
        ) : null}
        {archives.map((archive) => (
          <ArchiveDetails key={archive.id} archive={archive} />
        ))}
        <p className={styles.terms} data-reuse-terms="">
          {REUSE_TERMS}{" "}
          <a href={REUSE_LICENSE_URL} target="_blank" rel="noreferrer">
            About CC0 1.0
          </a>
        </p>
        {frozen !== null ? (
          <>
            <p className={styles.help} data-selection-id={frozen.id}>
              Selection ID <code className={styles.selectionId}>{frozen.id}</code> &middot;{" "}
              <Link href={scriptPageHref(frozen.id, scriptFileChoice)}>Use the script</Link> for any size
            </p>
            <SelectionFileChecks key={frozen.id} selectionId={frozen.id} picked={selection.picked} />
          </>
        ) : null}
        {archives.length > 0 && place !== "earlier" ? (
          // An earlier archive's row has its own "Forget it".
          <button
            type="button"
            className={styles.linkButton}
            onClick={() => context.update((current) => withDownload(current, null))}
          >
            Forget this archive
          </button>
        ) : null}
      </div>
    </details>
  );
}

/** The selection's lists, folded behind "Show models": whole searches, models, left out. */
function SelectionLists() {
  const context = useDownloadSelection();
  const [showAll, setShowAll] = useState(false);
  if (context === null) {
    return null;
  }
  const { selection } = context;
  const shownModels = showAll ? selection.picked : selection.picked.slice(0, MODELS_SHOWN);

  return (
    <>
      {selection.searches.length > 0 ? (
        <section className={styles.section}>
          <h3 className={styles.sectionTitle}>Whole searches ({selection.searches.length})</h3>
          <ul className={styles.reviewList}>
            {selection.searches.map((search) => (
              <li key={search.query} className={styles.reviewItem}>
                <span className={styles.reviewText}>
                  <span>{search.label}</span>
                  <span className={styles.muted}>
                    {search.countExact
                      ? `${countText(search.count, "result")} when selected`
                      : `more than ${search.count.toLocaleString("en-US")} results when selected`}
                  </span>
                </span>
                <Link className={styles.linkButton} href={search.query ? `/browse?${search.query}` : "/browse"}>
                  Open
                </Link>
                <button
                  type="button"
                  className={styles.linkButton}
                  onClick={() => context.update((current) => removeWholeSearch(current, search.query))}
                >
                  Remove
                </button>
              </li>
            ))}
          </ul>
        </section>
      ) : null}

      {selection.picked.length > 0 ? (
        <section className={styles.section}>
          <h3 className={styles.sectionTitle}>Models ({selection.picked.length})</h3>
          <ModelList
            models={shownModels}
            actionLabel="Remove"
            onAction={(model) => context.update((current) => removePicked(current, model.id))}
          />
          {selection.picked.length > MODELS_SHOWN ? (
            <button type="button" className={styles.linkButton} onClick={() => setShowAll((value) => !value)}>
              {showAll ? "Show fewer" : `Show all ${selection.picked.length.toLocaleString("en-US")}`}
            </button>
          ) : null}
        </section>
      ) : null}

      {selection.leftOut.length > 0 ? (
        <section className={styles.section}>
          <h3 className={styles.sectionTitle}>Left out ({selection.leftOut.length})</h3>
          <p className={styles.help}>These models stay out of the whole selection, whichever part would add them.</p>
          <ModelList
            models={selection.leftOut}
            actionLabel="Take back"
            onAction={(model) => context.update((current) => removeLeftOut(current, model.id))}
          />
        </section>
      ) : null}

      <button
        type="button"
        className={styles.linkButton}
        onClick={() => context.update((current) => clearedSelection(current))}
      >
        Clear selection
      </button>
    </>
  );
}

function ModelList({
  models,
  actionLabel,
  onAction,
}: {
  models: SelectedModel[];
  actionLabel: string;
  onAction: (model: SelectedModel) => void;
}) {
  return (
    <ul className={styles.reviewList}>
      {models.map((model) => (
        <li key={model.id} className={styles.reviewItem} data-review-model={model.id}>
          <span className={styles.reviewText}>
            <Link href={`/entries/${encodeURIComponent(model.entryId)}/models/${encodeURIComponent(model.id)}`}>
              {model.title}
            </Link>
            <span className={styles.muted}>{model.entryLabel}</span>
          </span>
          <button
            type="button"
            className={styles.linkButton}
            aria-label={`${actionLabel} ${model.title}`}
            onClick={() => onAction(model)}
          >
            {actionLabel}
          </button>
        </li>
      ))}
    </ul>
  );
}

function countText(count: number, singular: string, plural = `${singular}s`): string {
  return `${count.toLocaleString("en-US")} ${count === 1 ? singular : plural}`;
}

function capitalize(text: string): string {
  return text.charAt(0).toUpperCase() + text.slice(1);
}
