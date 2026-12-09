import {
  type ArchiveStatus,
  archiveStateTag,
  builtFromWithdrawnCoordinates,
  WITHDRAWN_COORDINATES_LABEL,
} from "@/lib/archive-status";
import styles from "./ArchiveLabels.module.css";

/** The tag on an entry the PDB removed ("Obsolete", "Withdrawn", …) wherever lists show the
 *  entry; nothing while the PDB serves it. Lists show such entries only when the reader asks for
 *  them or names one by PDB ID. */
export function ArchiveStateTag({ tag }: { tag: string | null }) {
  if (tag === null) {
    return null;
  }
  return (
    <span className={styles.stateTag} data-archive-state-tag="">
      {tag}
    </span>
  );
}

/** ArchiveStateTag for an archive status as the API returns it. */
export function ArchiveStatusTag({ status }: { status: ArchiveStatus | null | undefined }) {
  return <ArchiveStateTag tag={archiveStateTag(status)} />;
}

/** "Built from withdrawn coordinates" on every model but the Deposited one of an entry the PDB
 *  removed: the model page header, the models rail, model search rows and the entry overview's
 *  model list all show it the same way. */
export function WithdrawnCoordinatesLabel({
  modelType,
  entryStatus,
}: {
  modelType: string | null | undefined;
  entryStatus: ArchiveStatus | null | undefined;
}) {
  if (!builtFromWithdrawnCoordinates(modelType, entryStatus)) {
    return null;
  }
  return (
    <span className={styles.withdrawnCoordinates} data-withdrawn-coordinates="">
      {WITHDRAWN_COORDINATES_LABEL}
    </span>
  );
}
