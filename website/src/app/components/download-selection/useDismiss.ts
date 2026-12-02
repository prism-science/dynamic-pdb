"use client";

import { useEffect, type RefObject } from "react";

/** Why an open popup closes: Escape (focus goes back to its button) or a press outside it (focus stays there). */
export type DismissReason = "escape" | "outside";

/**
 * Closes an open popup when the reader presses Escape or presses the pointer
 * outside it (wrapper holds the popup and the button that opens it).
 */
export function useDismiss(
  open: boolean,
  wrapper: RefObject<HTMLElement | null>,
  close: (reason: DismissReason) => void,
): void {
  useEffect(() => {
    if (!open) {
      return;
    }
    function onPointerDown(event: MouseEvent) {
      if (!wrapper.current?.contains(event.target as Node)) {
        close("outside");
      }
    }
    function onKeyDown(event: KeyboardEvent) {
      if (event.key === "Escape") {
        close("escape");
      }
    }
    document.addEventListener("mousedown", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("mousedown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [open, wrapper, close]);
}

/**
 * Where focus goes when a popup closes: back to its button after Escape, so a
 * keyboard reader keeps their place; left where the reader pressed otherwise.
 */
export function focusAfterDismiss(reason: DismissReason, trigger: HTMLElement | null): void {
  switch (reason) {
    case "escape":
      trigger?.focus();
      return;
    case "outside":
      return;
    default:
      throw new Error(`unknown dismiss reason: ${String(reason satisfies never)}`);
  }
}
