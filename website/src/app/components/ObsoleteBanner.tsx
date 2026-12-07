import Link from "next/link";

import { type ArchiveStatus, removalNotice } from "@/lib/archive-status";
import styles from "./ObsoleteBanner.module.css";

/** The notice that the PDB removed the entry (obsoleted, withdrew, removed or transferred it),
 *  with links to what replaced it. Nothing while the PDB still serves the entry. The entry and
 *  model pages show it above every tab: the record is still here, but a reader should know the
 *  PDB no longer serves it before reading or downloading any of it. */
export default function ObsoleteBanner({ status }: { status: ArchiveStatus | undefined }) {
  const notice = removalNotice(status);
  if (notice === null) {
    return null;
  }
  return (
    <p className={styles.obsolete} role="note" data-archive-state={status?.state}>
      {notice.sentence}
      {notice.date ? ` on ${notice.date}` : ""}.
      {notice.successors.length > 0 ? (
        <>
          {" "}
          Superseded by{" "}
          {notice.successors.map((successor, index) => (
            <span key={successor.pdbId}>
              {index > 0 ? ", " : null}
              {successor.external ? (
                <a href={successor.href} target="_blank" rel="noreferrer">
                  {successor.pdbId}
                </a>
              ) : (
                <Link href={successor.href}>{successor.pdbId}</Link>
              )}
            </span>
          ))}
          .
        </>
      ) : null}
    </p>
  );
}
