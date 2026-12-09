import type { components } from "@/lib/api/schema.gen";

export type ArchiveStatus = components["schemas"]["EntryArchiveStatus"];

/** How the PDB removed an entry: one value per wwPDB status code (OBS, WDRN, RMVD, TRSF). */
export type ArchiveState = ArchiveStatus["state"];

/** One entry that replaced an obsoleted one, linked to the registry's own entry for it when the
 *  registry has one, otherwise to its RCSB page. */
export type Successor = {
  pdbId: string;
  href: string;
  external: boolean;
};

export type RemovalNotice = {
  /** What the PDB did, for example "Obsoleted by the PDB"; the banner adds the date. */
  sentence: string;
  /** When the PDB removed the entry, for example "Jan 17, 2024"; null when it did not say. */
  date: string | null;
  successors: Successor[];
};

/** The label of every model other than Deposited on an entry the PDB removed (researchers'
 *  answer): such a model was computed from the deposited coordinates the PDB no longer serves. */
export const WITHDRAWN_COORDINATES_LABEL = "Built from withdrawn coordinates";

const dateFormatter = new Intl.DateTimeFormat("en-US", {
  year: "numeric",
  month: "short",
  day: "numeric",
  timeZone: "UTC",
});

type StateWords = {
  /** The short tag lists show on the entry, for example "Obsolete". */
  tag: string;
  /** The banner's sentence, for example "Obsoleted by the PDB". */
  sentence: string;
};

/** The words for each state. A state the website does not know yet fails to compile here; at
 *  run time, one a later minor API version adds is logged as an error and shows as its own
 *  text, as the API description asks of readers of an x-extensible-enum list. */
function stateWords(state: ArchiveState): StateWords {
  switch (state) {
    case "obsolete":
      return { tag: "Obsolete", sentence: "Obsoleted by the PDB" };
    case "withdrawn":
      return { tag: "Withdrawn", sentence: "Withdrawn by the PDB" };
    case "removed":
      return { tag: "Removed", sentence: "Removed from the PDB" };
    case "transferred":
      return { tag: "Transferred", sentence: "Transferred out of the PDB" };
    default:
      return unknownStateWords(state);
  }
}

function unknownStateWords(state: never): StateWords {
  const text = String(state);
  console.error(`unknown entry archive state: ${text}`);
  return { tag: text, sentence: `Marked ${text} by the PDB` };
}

/** The tag a list shows on an entry the PDB removed, or null while the PDB serves it. */
export function archiveStateTag(status: ArchiveStatus | null | undefined): string | null {
  return status ? stateWords(status.state).tag : null;
}

/** A model record's model_type when it is text, else null: records read as untyped JSON. */
export function modelTypeOf(metadata: { model_type?: unknown } | null | undefined): string | null {
  return typeof metadata?.model_type === "string" ? metadata.model_type : null;
}

/** Whether a model carries WITHDRAWN_COORDINATES_LABEL: any model whose type says it is not
 *  the Deposited one, on an entry the PDB removed. A model without a type gets no label, since
 *  nothing says it was built rather than deposited. */
export function builtFromWithdrawnCoordinates(
  modelType: string | null | undefined,
  entryStatus: ArchiveStatus | null | undefined,
): boolean {
  return entryStatus != null && modelType != null && modelType !== "Deposited";
}

/** What the entry page says about an entry the PDB removed, or null while the PDB still
 *  serves it. */
export function removalNotice(status: ArchiveStatus | null | undefined): RemovalNotice | null {
  if (!status) {
    return null;
  }
  const removedAt = status.obsoleted_at ? new Date(status.obsoleted_at) : null;
  return {
    sentence: stateWords(status.state).sentence,
    date:
      removedAt && !Number.isNaN(removedAt.getTime())
        ? dateFormatter.format(removedAt)
        : null,
    successors: status.superseded_by.map((successor) =>
      successor.entry_id
        ? {
            pdbId: successor.pdb_id,
            href: `/entries/${encodeURIComponent(successor.entry_id)}`,
            external: false,
          }
        : {
            pdbId: successor.pdb_id,
            href: `https://www.rcsb.org/structure/${encodeURIComponent(successor.pdb_id)}`,
            external: true,
          },
    ),
  };
}
