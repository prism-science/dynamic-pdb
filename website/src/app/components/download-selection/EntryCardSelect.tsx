"use client";

import { useCallback, useId, useRef, useState } from "react";

import {
  selectedEntryLabel,
  withEntryPick,
  type EntryCardModel,
  type EntryModelsResult,
  type EntryPick,
} from "@/lib/download-selection";

import { entryModelsAction } from "./actions";
import { useDownloadSelection } from "./DownloadSelectionProvider";
import styles from "./download-selection.module.css";
import { focusAfterDismiss, useDismiss, type DismissReason } from "./useDismiss";

type CardEntry = { id: string; title: string | null; external_refs?: Record<string, string> | null };

type ModelsState =
  | { kind: "idle" }
  | { kind: "loading" }
  | { kind: "loaded"; models: EntryCardModel[] }
  | { kind: "failed"; detail: string };

/**
 * "Select" on an entry card of the plain entry list, so models can be selected
 * without a filter first: all the entry's models, or only its Deposited model
 * (the one that holds the PDB's original mmCIF), or none. The entry's models
 * are read when the menu first opens. Sits beside the card's link, never
 * inside it: a button inside a link is not a button to assistive technology.
 */
export default function EntryCardSelect({ entry }: { entry: CardEntry }) {
  const context = useDownloadSelection();
  const [open, setOpen] = useState(false);
  const [models, setModels] = useState<ModelsState>({ kind: "idle" });
  const wrapper = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const panelId = useId();
  const close = useCallback((reason: DismissReason) => {
    setOpen(false);
    focusAfterDismiss(reason, trigger.current);
  }, []);
  useDismiss(open, wrapper, close);

  if (context === null) {
    return null;
  }
  const entryLabel = selectedEntryLabel(entry);
  // Outside a search, a model shows selected only when it was picked by itself (isModelChecked).
  const selectedCount = context.selection.picked.filter((model) => model.entryId === entry.id).length;

  const load = async () => {
    setModels({ kind: "loading" });
    let result: EntryModelsResult;
    try {
      result = await entryModelsAction(entry.id);
    } catch {
      setModels({ kind: "failed", detail: "The website could not be reached." });
      return;
    }
    switch (result.status) {
      case "done":
        setModels({
          kind: "loaded",
          models: result.models.map((model) => ({
            id: model.id,
            title: model.title,
            entryId: entry.id,
            entryLabel,
            deposited: model.deposited,
          })),
        });
        return;
      case "failed":
        setModels({ kind: "failed", detail: result.detail });
        return;
      default:
        throw new Error(`unknown entry models result: ${String((result as { status: never }).status)}`);
    }
  };

  const pick = (choice: EntryPick, entryModels: EntryCardModel[]) => {
    context.apply((selection) => withEntryPick(selection, entryModels, choice));
    setOpen(false);
    // The chosen item goes with the menu: focus goes back to the button it opened from.
    trigger.current?.focus();
  };

  return (
    <div className={styles.cardSelect} ref={wrapper} data-entry-select={entry.id}>
      <button
        ref={trigger}
        type="button"
        className={selectedCount > 0 ? `${styles.cardSelectButton} ${styles.cardSelectButtonOn}` : styles.cardSelectButton}
        disabled={!context.ready}
        aria-expanded={open}
        aria-controls={panelId}
        onClick={() => {
          const opening = !open;
          setOpen(opening);
          if (opening && (models.kind === "idle" || models.kind === "failed")) {
            void load();
          }
        }}
      >
        {selectedCount > 0 ? `✓ ${selectedCount} selected` : "Select"}
        <span className={styles.visuallyHidden}> models of {entryLabel}</span>
        <span className={styles.caret} aria-hidden="true" />
      </button>
      {open ? (
        <div className={styles.cardSelectPanel} id={panelId} role="group" aria-label={`Models of ${entryLabel}`}>
          {(() => {
            switch (models.kind) {
              case "idle":
              case "loading":
                return <p className={styles.muted}>Loading the entry&rsquo;s models…</p>;
              case "failed":
                return (
                  <>
                    <p className={styles.problem} role="alert">
                      The entry&rsquo;s models could not be read. {models.detail}
                    </p>
                    <button type="button" className={styles.linkButton} onClick={() => void load()}>
                      Try again
                    </button>
                  </>
                );
              case "loaded":
                return <PickButtons models={models.models} selectedCount={selectedCount} onPick={pick} />;
              default:
                throw new Error(`unknown entry models state: ${String((models as { kind: never }).kind)}`);
            }
          })()}
        </div>
      ) : null}
    </div>
  );
}

function PickButtons({
  models,
  selectedCount,
  onPick,
}: {
  models: EntryCardModel[];
  selectedCount: number;
  onPick: (choice: EntryPick, models: EntryCardModel[]) => void;
}) {
  if (models.length === 0) {
    return <p className={styles.muted}>This entry has no published models.</p>;
  }
  const deposited = models.find((model) => model.deposited) ?? null;
  return (
    <>
      <button type="button" className={styles.cardSelectItem} onClick={() => onPick("all", models)}>
        {models.length === 1 ? "Its one model" : `All ${models.length} models of this entry`}
      </button>
      {deposited !== null && models.length > 1 ? (
        <button type="button" className={styles.cardSelectItem} onClick={() => onPick("deposited", models)}>
          Only the Deposited model
          <span className={styles.muted}>It holds the PDB&rsquo;s original mmCIF.</span>
        </button>
      ) : null}
      {selectedCount > 0 ? (
        <button type="button" className={styles.cardSelectItem} onClick={() => onPick("none", models)}>
          Take them out
        </button>
      ) : null}
    </>
  );
}
