"use client";

import { useCallback, useEffect, useRef, useState } from "react";

import PrismLoader from "@/app/components/PrismLoader";
import { INCLUDE_OBSOLETE_PARAMETER } from "@/lib/model-search";
import {
  BROWSE_VIEW_COOKIE,
  BROWSE_VIEW_LABELS,
  BROWSE_VIEWS,
  type BrowseEntry,
  type BrowseItem,
  type BrowseView,
  toBrowseItem,
} from "@/lib/browse-items";

import { EntryCards, EntryTable, EntryTiles } from "./EntryLayouts";
import styles from "./browse.module.css";

const pageSize = 50;
const oneYearSeconds = 60 * 60 * 24 * 365;

type FeedPage = {
  items: BrowseEntry[];
  nextCursor: string | null;
};

/**
 * The plain entry list of /browse: every entry, or those a text search found,
 * in the catalogue's own order and in one of three layouts.
 *
 * The first page is rendered on the server; the scroll asks /browse/feed for
 * each page after it. The layout is the reader's own choice, kept in a cookie
 * rather than the URL: the URL of this page is the search, and the filter
 * panel and the header's search both rewrite it.
 */
export default function EntryList({
  items,
  nextCursor,
  query,
  includeObsolete,
  selectable,
  initialView,
}: {
  /** The server-rendered first page. */
  items: BrowseItem[];
  /** Cursor of the page after `items`; null when they are the whole list. */
  nextCursor: string | null;
  query: string;
  /** The list holds the entries the PDB removed too, so every page asks for them. */
  includeObsolete: boolean;
  /** Each entry offers its models for download; only inside the download panel's provider. */
  selectable: boolean;
  initialView: BrowseView;
}) {
  const [view, setView] = useState(initialView);
  const [more, setMore] = useState<BrowseItem[]>([]);
  const [cursor, setCursor] = useState(nextCursor);
  const [loading, setLoading] = useState(false);
  const sentinelRef = useRef<HTMLDivElement | null>(null);
  const hasMore = cursor !== null;

  useEffect(() => {
    setMore([]);
    setCursor(nextCursor);
    setLoading(false);
  }, [nextCursor, query, includeObsolete]);

  const chooseView = useCallback((next: BrowseView) => {
    setView(next);
    document.cookie = `${BROWSE_VIEW_COOKIE}=${next}; path=/; max-age=${oneYearSeconds}; samesite=lax`;
  }, []);

  const loadMore = useCallback(async () => {
    if (loading || cursor === null) {
      return;
    }
    setLoading(true);
    try {
      const params = new URLSearchParams({ limit: String(pageSize), cursor });
      if (query.trim()) {
        params.set("query", query.trim());
      }
      if (includeObsolete) {
        params.set(INCLUDE_OBSOLETE_PARAMETER, "true");
      }
      const response = await fetch(`/browse/feed?${params.toString()}`, {
        cache: "no-store",
      });
      // An error the scroll cannot act on reads as the end of the list.
      if (!response.ok) {
        setCursor(null);
        return;
      }
      const page = (await response.json()) as FeedPage;
      setMore((current) => [...current, ...page.items.map(toBrowseItem)]);
      setCursor(page.nextCursor);
    } finally {
      setLoading(false);
    }
  }, [cursor, includeObsolete, loading, query]);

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

  const shown = more.length > 0 ? [...items, ...more] : items;

  return (
    <div className={styles.sheet}>
      <div className={styles.toolbar}>
        <p className={styles.listTitle}>
          Entries
          {query ? <span className={styles.listQuery}> matching &ldquo;{query}&rdquo;</span> : null}
        </p>
        <div className={styles.views} role="group" aria-label="Layout">
          {BROWSE_VIEWS.map((option) => (
            <button
              key={option}
              type="button"
              className={styles.viewButton}
              data-active={view === option ? "true" : undefined}
              aria-pressed={view === option}
              title={BROWSE_VIEW_LABELS[option]}
              onClick={() => chooseView(option)}
            >
              <ViewIcon view={option} />
              <span className={styles.viewLabel}>{BROWSE_VIEW_LABELS[option]}</span>
            </button>
          ))}
        </div>
      </div>

      {shown.length > 0 ? (
        view === "table" ? (
          <EntryTable items={shown} selectable={selectable} />
        ) : view === "grid" ? (
          <EntryTiles items={shown} selectable={selectable} />
        ) : (
          <EntryCards items={shown} selectable={selectable} />
        )
      ) : (
        <p className={styles.empty}>
          {query ? `No entries match "${query}".` : "No entries found."}
        </p>
      )}

      {hasMore ? (
        <div ref={sentinelRef} className={styles.loadSentinel}>
          {loading ? <PrismLoader size={20} label="Loading more entries" /> : null}
        </div>
      ) : null}
    </div>
  );
}

function ViewIcon({ view }: { view: BrowseView }) {
  const common = {
    width: 14,
    height: 14,
    viewBox: "0 0 16 16",
    fill: "none",
    stroke: "currentColor",
    strokeWidth: 1.5,
    strokeLinecap: "round" as const,
    strokeLinejoin: "round" as const,
    "aria-hidden": true,
  };
  switch (view) {
    case "cards":
      return (
        <svg {...common}>
          <rect x="1.5" y="2" width="13" height="5" rx="1" />
          <rect x="1.5" y="9" width="13" height="5" rx="1" />
        </svg>
      );
    case "table":
      return (
        <svg {...common}>
          <path d="M1.5 4h13M1.5 8h13M1.5 12h13" />
        </svg>
      );
    case "grid":
      return (
        <svg {...common}>
          <rect x="1.5" y="1.5" width="5.5" height="5.5" rx="1" />
          <rect x="9" y="1.5" width="5.5" height="5.5" rx="1" />
          <rect x="1.5" y="9" width="5.5" height="5.5" rx="1" />
          <rect x="9" y="9" width="5.5" height="5.5" rx="1" />
        </svg>
      );
  }
}
