"use client";

import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  useSyncExternalStore,
  type ReactNode,
} from "react";

import { createArchivePoller } from "@/lib/archive-poller";
import {
  downloadInProgress,
  downloadView,
  type DownloadAttributes,
  type DownloadProblem,
  type DownloadSnapshot,
  type DownloadView,
  type FileChoice,
  type SelectionChange,
  type WorkingSelection,
} from "@/lib/download-selection";
import {
  INITIAL_SELECTION_STORE_STATE,
  type AnsweredArchive,
  type OperationProblem,
  type PendingOperation,
} from "@/lib/download-selection-store";

import { loadSelectionStore, selectionStore } from "./selectionStore";

/** Where an archive the panel follows stands. */
export type ArchiveState =
  | { kind: "none" }
  | { kind: "loading" }
  | { kind: "view"; view: DownloadView }
  | { kind: "problem"; problem: DownloadProblem }
  /** The API sent something this website does not know; polling stops. */
  | { kind: "unknown"; message: string };

/** One archive the panel follows: the first, or a retry of failed files. */
export type FollowedArchive = { id: string; isRetry: boolean; state: ArchiveState };

type DownloadSelectionContextValue = {
  /** False until the stored selection is read; checkboxes wait for it. */
  ready: boolean;
  selection: WorkingSelection;
  /** A change the API's limits refused, or a storage problem, until dismissed. */
  notice: string | null;
  dismissNotice: () => void;
  /** Applies a change that may break a limit; a refused change leaves a notice. */
  apply: (change: (selection: WorkingSelection) => SelectionChange) => void;
  /** Applies a change that cannot break a limit. */
  update: (change: (selection: WorkingSelection) => WorkingSelection) => void;
  /** Saves the selection (unless it was saved unchanged) and asks for its archive, built at once. */
  startDownload: (fileChoice: FileChoice) => void;
  /** The saved selection's ID for the script, saving it first if needed; null when that failed. */
  saveSelection: () => Promise<string | null>;
  /** Builds a followed archive that was planned without being built. */
  prepareDownload: (archiveId: string) => void;
  /** Asks for a small archive of one followed archive's retryable failed files. */
  retryFailedFiles: (archiveId: string) => void;
  /** Asks again for an expired or failed archive, with its own saved selection and file choice. */
  renewDownload: (archiveId: string) => void;
  /** The operation waiting for the server; another one waits for it. */
  pending: PendingOperation | null;
  /** Why the last operation failed, until the next one. */
  problem: OperationProblem | null;
  /** The first archive, then its retries, oldest first; empty when none is followed. */
  archives: FollowedArchive[];
  /** Asks for the archives' status again, after a problem or to check a link. */
  recheckArchives: () => void;
  drawerOpen: boolean;
  setDrawerOpen: (open: boolean) => void;
};

const DownloadSelectionContext = createContext<DownloadSelectionContextValue | null>(null);

/** The panel's state, or null where the page offers no bulk download. */
export function useDownloadSelection(): DownloadSelectionContextValue | null {
  return useContext(DownloadSelectionContext);
}

const serverSnapshot = () => INITIAL_SELECTION_STORE_STATE;

/**
 * The panel of one page, over the tab's selection store (selectionStore.ts):
 * the selection and an operation waiting for the server outlive the page, so
 * moving to another page keeps both. Each page follows the archives itself.
 * Mounted only where the server offers bulk download.
 */
export default function DownloadSelectionProvider({ children }: { children: ReactNode }) {
  const state = useSyncExternalStore(selectionStore.subscribe, selectionStore.getSnapshot, serverSnapshot);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const download = state.loaded ? state.selection.download : null;
  const archiveIds = useMemo(
    () => (download === null ? [] : [download.id, ...download.retryIds]),
    [download],
  );
  const followed = useArchiveStatuses(archiveIds, state.startRound, state.answered);

  useEffect(() => {
    loadSelectionStore();
  }, []);

  const startDownload = useCallback((fileChoice: FileChoice) => {
    void selectionStore.startDownload(fileChoice);
  }, []);
  const prepareDownload = useCallback((archiveId: string) => {
    void selectionStore.prepareDownload(archiveId);
  }, []);
  const retryFailedFiles = useCallback((archiveId: string) => {
    void selectionStore.retryFailedFiles(archiveId);
  }, []);
  const renewDownload = useCallback((archiveId: string) => {
    void selectionStore.renewDownload(archiveId);
  }, []);

  const archives = useMemo<FollowedArchive[]>(
    () =>
      archiveIds.map((id, index) => ({
        id,
        isRetry: index > 0,
        state: followed.states[id] ?? { kind: "loading" },
      })),
    [archiveIds, followed.states],
  );

  const value = useMemo<DownloadSelectionContextValue>(
    () => ({
      ready: state.loaded,
      selection: state.selection,
      notice: state.notice,
      dismissNotice: selectionStore.dismissNotice,
      apply: selectionStore.apply,
      update: selectionStore.update,
      startDownload,
      saveSelection: selectionStore.saveSelection,
      prepareDownload,
      retryFailedFiles,
      renewDownload,
      pending: state.pending,
      problem: state.problem,
      archives,
      recheckArchives: followed.recheck,
      drawerOpen,
      setDrawerOpen,
    }),
    [state, startDownload, prepareDownload, retryFailedFiles, renewDownload, archives, followed.recheck, drawerOpen],
  );

  return <DownloadSelectionContext.Provider value={value}>{children}</DownloadSelectionContext.Provider>;
}

/**
 * Follows each archive through the website's route, one poller each (see
 * createArchivePoller), until it is ready, blocked, failed or expired. A new
 * operation (startRound) or a recheck follows them all afresh: from the render
 * that begins it, never with what the last round left (a "Build the archive"
 * button already pressed). The archive the operation answered with starts from
 * that answer, so it never blinks back to "Checking" before the first poll.
 */
function useArchiveStatuses(
  archiveIds: string[],
  startRound: number,
  answered: AnsweredArchive | null,
): { states: Record<string, ArchiveState>; recheck: () => void } {
  const [attempt, setAttempt] = useState(0);
  // A recheck asks for news newer than the operation's answer, so it starts from "Checking".
  const [recheckedRound, setRecheckedRound] = useState<number | null>(null);
  const key = archiveIds.join(",");
  const seed = answered !== null && answered.round === startRound && recheckedRound !== startRound ? answered.download : null;
  const round = `${startRound}/${attempt}/${key}`;
  const [tracked, setTracked] = useState<{ round: string; states: Record<string, ArchiveState> }>({
    round: "",
    states: {},
  });
  const states = tracked.round === round ? tracked.states : startingStates(key, seed);

  useEffect(() => {
    const ids = key === "" ? [] : key.split(",");
    setTracked({ round, states: startingStates(key, seed) });
    const pollers = ids.map((id) =>
      createArchivePoller<ArchiveState>({
        read: (signal) => readArchiveStatus(id, signal),
        keepPolling: (outcome) => outcome.kind === "view" && downloadInProgress(outcome.view),
        onOutcome: (outcome) =>
          setTracked((current) =>
            current.round === round ? { round, states: { ...current.states, [id]: outcome } } : current,
          ),
        isHidden: () => document.hidden,
        setTimer: (callback, ms) => setTimeout(callback, ms),
        clearTimer: (timer) => clearTimeout(timer as ReturnType<typeof setTimeout>),
      }),
    );
    const onVisibility = () => {
      for (const poller of pollers) {
        poller.visibilityChanged();
      }
    };
    document.addEventListener("visibilitychange", onVisibility);
    for (const poller of pollers) {
      poller.start();
    }
    return () => {
      for (const poller of pollers) {
        poller.stop();
      }
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [round, key, seed]);

  const recheck = useCallback(() => {
    setRecheckedRound(startRound);
    setAttempt((value) => value + 1);
  }, [startRound]);
  return { states, recheck };
}

type ArchiveRouteBody =
  | { download: { id: string; attributes: DownloadAttributes } }
  | { problem: DownloadProblem };

async function readArchiveStatus(downloadId: string, signal: AbortSignal): Promise<ArchiveState> {
  let body: ArchiveRouteBody | null;
  try {
    const response = await fetch(`/download/archives/${encodeURIComponent(downloadId)}`, {
      cache: "no-store",
      signal,
    });
    body = (await response.json().catch(() => null)) as ArchiveRouteBody | null;
  } catch {
    return { kind: "problem", problem: { code: "unreachable", detail: null, retryAfterSeconds: null } };
  }
  if (body === null) {
    return { kind: "problem", problem: { code: "failed", detail: null, retryAfterSeconds: null } };
  }
  if ("problem" in body) {
    return { kind: "problem", problem: body.problem };
  }
  return archiveState(body.download.attributes);
}

/** How a round of following begins: from the operation's answer for its archive, "loading" for the others. */
function startingStates(key: string, seed: DownloadSnapshot | null): Record<string, ArchiveState> {
  const ids = key === "" ? [] : key.split(",");
  return Object.fromEntries(
    ids.map((id): [string, ArchiveState] => [
      id,
      seed !== null && seed.id === id ? archiveState(seed.attributes) : { kind: "loading" },
    ]),
  );
}

function archiveState(attributes: DownloadAttributes): ArchiveState {
  try {
    return { kind: "view", view: downloadView(attributes) };
  } catch (error) {
    return { kind: "unknown", message: error instanceof Error ? error.message : String(error) };
  }
}
