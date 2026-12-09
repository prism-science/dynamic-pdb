"use client";

import Link from "next/link";
import type { ReactNode } from "react";

import { ArchiveStateTag } from "@/app/components/ArchiveLabels";
import EntryCardSelect from "@/app/components/download-selection/EntryCardSelect";
import {
  type BrowseItem,
  formatBrowseDate,
  formatResolution,
  methodShortLabel,
} from "@/lib/browse-items";

import styles from "./browse.module.css";

/*
 * The three ways the same list of entries is drawn. Each takes the items in
 * the order the catalogue returned them. Where the page offers bulk download,
 * every entry carries its "Select" menu beside its link, never inside it.
 */

type LayoutProps = {
  items: BrowseItem[];
  /** Each entry offers its models for download; only inside the download panel's provider. */
  selectable: boolean;
};

/* ------------------------------------------------------------- cards -- */

export function EntryCards({ items, selectable }: LayoutProps) {
  return (
    <ul className={styles.cards}>
      {items.map((item) => (
        <li key={item.id} className={styles.cardItem}>
          <Link
            className={styles.card}
            href={item.href}
            data-selectable={selectable ? "true" : undefined}
          >
            <Thumb item={item} className={styles.cardThumb} />
            <span className={styles.cardBody}>
              <span className={styles.cardHead}>
                <span className={styles.cardName}>{item.name ?? item.id}</span>
                <ArchiveStateTag tag={item.archiveTag} />
                {item.name ? (
                  <span className={styles.cardId}>{item.id}</span>
                ) : null}
              </span>
              {item.matchLine ? (
                <span className={styles.cardMatch}>{item.matchLine}</span>
              ) : null}
              <span className={styles.cardTitle}>
                {item.title ?? "No description yet."}
              </span>
              <span className={styles.cardFacts}>
                <Fact>{methodShortLabel(item.method)}</Fact>
                {item.resolution !== null ? (
                  <Fact mono>{formatResolution(item.resolution)}</Fact>
                ) : null}
                {item.spaceGroup ? <Fact mono>{item.spaceGroup}</Fact> : null}
                {item.ligands.length > 0 ? (
                  <Fact mono>{codesLabel(item.ligands)}</Fact>
                ) : null}
                <span className={styles.cardDate}>
                  Updated {formatBrowseDate(item.updatedAt)}
                </span>
              </span>
            </span>
          </Link>
          {selectable ? <Select item={item} /> : null}
        </li>
      ))}
    </ul>
  );
}

/* ------------------------------------------------------------- table -- */

export function EntryTable({ items, selectable }: LayoutProps) {
  return (
    <div className={styles.tableWrap}>
      <table className={styles.table}>
        <colgroup>
          <col className={styles.colThumb} />
          <col className={styles.colEntry} />
          <col />
          <col className={styles.colMethod} />
          <col className={styles.colResolution} />
          <col className={styles.colSpaceGroup} />
          <col className={styles.colLigands} />
          <col className={styles.colDate} />
          {selectable ? <col className={styles.colSelect} /> : null}
        </colgroup>
        <thead>
          <tr>
            <th scope="col" className={styles.colThumb} />
            <th scope="col">Entry</th>
            <th scope="col">Title</th>
            <th scope="col">Method</th>
            <th scope="col" className={styles.colNumber}>
              Resolution, Å
            </th>
            <th scope="col">Space group</th>
            <th scope="col">Ligands</th>
            <th scope="col">Updated</th>
            {selectable ? <th scope="col">Download</th> : null}
          </tr>
        </thead>
        <tbody>
          {items.map((item) => (
            <tr key={item.id} className={styles.tableRow}>
              <td className={styles.colThumb}>
                <Thumb item={item} className={styles.tableThumb} />
              </td>
              <td className={styles.mono}>
                {/* The one link in the row, stretched over it in CSS. */}
                <Link
                  className={styles.rowLink}
                  href={item.href}
                  title={item.matchLine ?? (item.name ? `${item.name} · ${item.id}` : item.id)}
                >
                  {item.name?.replace(/^PDB /, "") ?? item.id}
                </Link>{" "}
                <ArchiveStateTag tag={item.archiveTag} />
              </td>
              <td className={styles.tableTitle} title={item.title ?? undefined}>
                {item.title ?? "No description yet."}
              </td>
              <td>{methodShortLabel(item.method)}</td>
              <td className={`${styles.mono} ${styles.colNumber}`}>
                {item.resolution !== null ? item.resolution.toFixed(2) : "—"}
              </td>
              <td className={styles.mono}>{item.spaceGroup ?? "—"}</td>
              <td className={styles.mono} title={item.ligands.join(" ") || undefined}>
                {item.ligands.length > 0 ? codesLabel(item.ligands) : "—"}
              </td>
              <td className={styles.colDate}>{formatBrowseDate(item.updatedAt)}</td>
              {selectable ? (
                <td className={styles.colSelect}>
                  <Select item={item} />
                </td>
              ) : null}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

/* ------------------------------------------------------------- tiles -- */

export function EntryTiles({ items, selectable }: LayoutProps) {
  return (
    <ul className={styles.tiles}>
      {items.map((item) => (
        <li key={item.id} className={styles.tileItem}>
          <Link
            className={styles.tile}
            href={item.href}
            data-selectable={selectable ? "true" : undefined}
          >
            <Thumb item={item} className={styles.tileThumb} />
            <span className={styles.tileBody}>
              <span className={styles.tileName}>
                {item.name ?? item.id} <ArchiveStateTag tag={item.archiveTag} />
              </span>
              {item.matchLine ? (
                <span className={styles.cardMatch}>{item.matchLine}</span>
              ) : null}
              <span className={styles.tileTitle}>
                {item.title ?? "No description yet."}
              </span>
              <span className={styles.tileFacts}>
                <Fact>{methodShortLabel(item.method)}</Fact>
                {item.resolution !== null ? (
                  <Fact mono>{formatResolution(item.resolution)}</Fact>
                ) : null}
              </span>
            </span>
          </Link>
          {selectable ? <Select item={item} /> : null}
        </li>
      ))}
    </ul>
  );
}

/* ------------------------------------------------------------ shared -- */

function Select({ item }: { item: BrowseItem }) {
  // Only what the menu names the entry by.
  return (
    <EntryCardSelect
      entry={{ id: item.id, title: item.title, external_refs: item.externalRefs }}
    />
  );
}

function Thumb({ item, className }: { item: BrowseItem; className: string }) {
  return (
    <span className={className} data-empty={item.thumbnailURL ? undefined : "true"}>
      {item.thumbnailURL ? (
        // eslint-disable-next-line @next/next/no-img-element
        <img src={item.thumbnailURL} alt="" loading="lazy" />
      ) : (
        <MoleculeIcon />
      )}
    </span>
  );
}

function Fact({
  children,
  mono = false,
}: {
  children: ReactNode;
  mono?: boolean;
}) {
  return (
    <span className={styles.fact} data-mono={mono ? "true" : undefined}>
      {children}
    </span>
  );
}

// Three codes at most; past that the chip says how many more there are.
function codesLabel(codes: string[]): string {
  const shown = codes.slice(0, 3).join(" ");
  return codes.length > 3 ? `${shown} +${codes.length - 3}` : shown;
}

function MoleculeIcon() {
  return (
    <svg width="32" height="32" viewBox="0 0 24 24" fill="none" aria-hidden="true">
      <circle cx="12" cy="12" r="2.4" fill="currentColor" />
      <ellipse cx="12" cy="12" rx="10" ry="4.4" stroke="currentColor" strokeWidth="1.3" />
      <ellipse cx="12" cy="12" rx="10" ry="4.4" stroke="currentColor" strokeWidth="1.3" transform="rotate(60 12 12)" />
      <ellipse cx="12" cy="12" rx="10" ry="4.4" stroke="currentColor" strokeWidth="1.3" transform="rotate(120 12 12)" />
    </svg>
  );
}
