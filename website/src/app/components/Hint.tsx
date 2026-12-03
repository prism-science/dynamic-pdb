"use client";

import { Fragment, useCallback, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import type { HintNote } from "@/lib/hints";

import styles from "./Hint.module.css";

const GAP = 6;
const EDGE = 8;

/**
 * The small grey asterisk beside a label, and the note it opens.
 *
 * For a figure or a term the Dynamic PDB defines itself -- a data level, a
 * spread between models, a threshold -- where the label alone cannot say what
 * was computed. The note is written in parts (lib/hints.ts HintNote): the
 * term, one sentence on what it is, then labelled rows, so that it is scanned
 * and not read through.
 *
 * The note is drawn on the body, not beside the asterisk: labels sit in rails
 * and tables that clip what overflows them.
 */
export default function Hint({
  note,
  label,
}: {
  note: HintNote;
  /** Read out for the asterisk itself; by default it names the term. */
  label?: string;
}) {
  const mark = useRef<HTMLSpanElement>(null);
  const slip = useRef<HTMLSpanElement>(null);
  const [open, setOpen] = useState(false);
  const [place, setPlace] = useState<{ left: number; top: number } | null>(null);

  const show = useCallback(() => setOpen(true), []);
  const hide = useCallback(() => {
    setOpen(false);
    setPlace(null);
  }, []);

  // Measured once the note is in the document, so it can be kept on screen:
  // under the asterisk where there is room, above it where there is not.
  useLayoutEffect(() => {
    if (!open || !mark.current || !slip.current) {
      return;
    }
    const anchor = mark.current.getBoundingClientRect();
    const box = slip.current.getBoundingClientRect();
    const left = Math.min(
      Math.max(EDGE, anchor.left + anchor.width / 2 - box.width / 2),
      window.innerWidth - box.width - EDGE,
    );
    const below = anchor.bottom + GAP;
    const top =
      below + box.height > window.innerHeight - EDGE
        ? Math.max(EDGE, anchor.top - GAP - box.height)
        : below;
    setPlace({ left, top });
  }, [open]);

  return (
    <span
      ref={mark}
      className={styles.mark}
      tabIndex={0}
      role="note"
      aria-label={label ?? `What ${note.title} is`}
      onPointerEnter={show}
      onPointerLeave={hide}
      onFocus={show}
      onBlur={hide}
      // A label is often inside a link, a button or a summary; the asterisk
      // explains it and must not also activate it.
      onClick={(event) => {
        event.preventDefault();
        event.stopPropagation();
      }}
    >
      *
      {open
        ? createPortal(
            <span
              ref={slip}
              className={styles.note}
              role="tooltip"
              style={
                place
                  ? { left: place.left, top: place.top }
                  : { left: 0, top: 0, visibility: "hidden" }
              }
            >
              <span className={styles.title}>{note.title}</span>
              <span className={styles.is}>{note.is}</span>
              {note.rows && note.rows.length > 0 ? (
                <span className={styles.rows}>
                  {note.rows.map(([key, text]) => (
                    <Fragment key={key}>
                      <span className={styles.key}>{key}</span>
                      <span>{text}</span>
                    </Fragment>
                  ))}
                </span>
              ) : null}
            </span>,
            document.body,
          )
        : null}
    </span>
  );
}
