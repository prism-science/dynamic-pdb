"use client";

import Link from "next/link";
import { useCallback, useEffect, useRef, useState } from "react";

import { formatEntryLabel } from "@/lib/entry-label";
import { entryCardHref, selectedModelLine } from "@/lib/entry-search-match";

import EntryCardSelect from "./download-selection/EntryCardSelect";
import styles from "./EntriesBrowser.module.css";

const pageSize = 50;

type Entry = {
  id: string;
  created_by: string;
  title: string | null;
  external_refs?: Record<string, string> | null;
  thumbnail_image_url: string | null;
  metadata?: Record<string, unknown>;
  created_at: string;
  updated_at: string;
};

type EntriesPage = {
  items: Entry[];
  nextCursor: string | null;
};

const dateFormatter = new Intl.DateTimeFormat("en-US", {
  year: "numeric",
  month: "short",
  day: "numeric",
});

export default function EntriesInfiniteScroll({
  query,
  initialCursor,
  selectable = false,
}: {
  query: string;
  /** Cursor of the page after the server-rendered one; null when there is none. */
  initialCursor: string | null;
  /** Each card offers its models for download, as on the server-rendered page. */
  selectable?: boolean;
}) {
  const [entries, setEntries] = useState<Entry[]>([]);
  const [cursor, setCursor] = useState(initialCursor);
  const [loading, setLoading] = useState(false);
  const sentinelRef = useRef<HTMLDivElement | null>(null);
  const hasMore = cursor !== null;

  useEffect(() => {
    setEntries([]);
    setCursor(initialCursor);
    setLoading(false);
  }, [initialCursor, query]);

  const loadMore = useCallback(async () => {
    if (loading || cursor === null) {
      return;
    }
    setLoading(true);
    try {
      const params = new URLSearchParams({
        limit: String(pageSize),
        cursor,
      });
      if (query.trim()) {
        params.set("query", query.trim());
      }
      // /browse/feed, not /entries/feed: the latter pages the signed-in
      // author's own submissions and needs a `state` parameter this scroll has
      // no business knowing about.
      const response = await fetch(`/browse/feed?${params.toString()}`, {
        cache: "no-store",
      });
      if (!response.ok) {
        setCursor(null);
        return;
      }
      const page = (await response.json()) as EntriesPage;
      setEntries((current) => [...current, ...page.items]);
      setCursor(page.nextCursor);
    } finally {
      setLoading(false);
    }
  }, [cursor, loading, query]);

  useEffect(() => {
    const sentinel = sentinelRef.current;
    if (sentinel == null || !hasMore) {
      return;
    }
    const observer = new IntersectionObserver(
      ([entry]) => {
        if (entry?.isIntersecting) {
          void loadMore();
        }
      },
      { rootMargin: "600px 0px" },
    );
    observer.observe(sentinel);
    return () => observer.disconnect();
  }, [hasMore, loadMore]);

  return (
    <>
      {entries.length > 0 ? (
        <ul className={styles.grid}>
          {entries.map((entry) => (
            <EntryCard key={entry.id} entry={entry} selectable={selectable} />
          ))}
        </ul>
      ) : null}
      {hasMore ? (
        <div
          ref={sentinelRef}
          className={styles.loadSentinel}
          aria-hidden="true"
        />
      ) : null}
    </>
  );
}

function EntryCard({
  entry,
  selectable,
}: {
  entry: Entry;
  selectable: boolean;
}) {
  const updated = formatDate(entry.updated_at);
  const matchLine = selectedModelLine(entry);

  return (
    <li className={styles.cardItem}>
      <Link className={styles.card} href={entryCardHref(entry)}>
        <span
          className={styles.thumb}
          data-empty={entry.thumbnail_image_url ? undefined : "true"}
        >
          {entry.thumbnail_image_url ? (
            // eslint-disable-next-line @next/next/no-img-element
            <img src={entry.thumbnail_image_url} alt="" loading="lazy" />
          ) : (
            <MoleculeIcon />
          )}
        </span>
        <span className={styles.cardBody}>
          <span className={styles.cardName}>{formatEntryLabel(entry)}</span>
          {matchLine ? <span className={styles.cardMatch}>{matchLine}</span> : null}
          <span className={styles.cardDesc}>
            {entry.title?.trim() ? entry.title : "No description yet."}
          </span>
          {updated ? (
            <span className={styles.cardMeta}>
              <span className={styles.cardDate}>Updated {updated}</span>
            </span>
          ) : null}
        </span>
      </Link>
      {selectable ? <EntryCardSelect entry={entry} /> : null}
    </li>
  );
}

function formatDate(value: string): string | null {
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? null : dateFormatter.format(parsed);
}

function MoleculeIcon() {
  return (
    <svg width="38" height="38" viewBox="0 0 24 24" fill="none" aria-hidden="true">
      <circle cx="12" cy="12" r="2.4" fill="currentColor" />
      <ellipse cx="12" cy="12" rx="10" ry="4.4" stroke="currentColor" strokeWidth="1.3" />
      <ellipse cx="12" cy="12" rx="10" ry="4.4" stroke="currentColor" strokeWidth="1.3" transform="rotate(60 12 12)" />
      <ellipse cx="12" cy="12" rx="10" ry="4.4" stroke="currentColor" strokeWidth="1.3" transform="rotate(120 12 12)" />
    </svg>
  );
}
