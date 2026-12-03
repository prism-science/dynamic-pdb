import styles from "./PrismLoader.module.css";

/**
 * The Prism mark as a waiting sign: its two triangles, lit one after the
 * other, the way light crosses the mark from the small one into the large.
 *
 * The triangles are the mark's own (public/prism-mark-ink.png, traced on its
 * 250-unit square): the small one below the split, the large one above it, the
 * two hypotenuses on one diagonal.
 *
 * Wherever something is being fetched or built and there is nothing yet to
 * draw in its place. `label` is what a screen reader announces; pass `caption`
 * to print it under the mark as well.
 */
export default function PrismLoader({
  size = 32,
  label = "Loading",
  caption = false,
}: {
  /** Edge of the mark in pixels. */
  size?: number;
  label?: string;
  caption?: boolean;
}) {
  return (
    <span className={styles.loader} role="status" aria-label={label}>
      <svg
        className={styles.mark}
        width={size}
        height={size}
        viewBox="0 0 250 250"
        aria-hidden="true"
      >
        <polygon className={styles.small} points="24,169 77,169 24,222" />
        <polygon className={styles.large} points="220,30 220,167 83,167" />
      </svg>
      {caption ? <span className={styles.caption}>{label}</span> : null}
    </span>
  );
}
