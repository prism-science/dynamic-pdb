import { type BrowseEntry, type BrowseItem, toBrowseItem } from "@/lib/browse-items";
import { INCLUDE_OBSOLETE_PARAMETER } from "@/lib/model-search";

const pageSize = 50;

export type FeedPage = {
  items: BrowseItem[];
  nextCursor: string | null;
};

/**
 * Asks /browse/feed for the page of the entry list at `cursor`.
 *
 * Null is a failure, never the end of the list: an error answer, a request
 * that did not reach the server and an answer that cannot be read all leave
 * the cursor good, so the same call can be made again.
 */
export async function loadFeedPage(cursor: string, query: string, includeObsolete: boolean): Promise<FeedPage | null> {
  const params = new URLSearchParams({ limit: String(pageSize), cursor });
  if (query.trim()) {
    params.set("query", query.trim());
  }
  if (includeObsolete) {
    params.set(INCLUDE_OBSOLETE_PARAMETER, "true");
  }
  try {
    const response = await fetch(`/browse/feed?${params.toString()}`, {
      cache: "no-store",
    });
    if (!response.ok) {
      return null;
    }
    const page = (await response.json()) as { items: BrowseEntry[]; nextCursor: string | null };
    return { items: page.items.map(toBrowseItem), nextCursor: page.nextCursor };
  } catch {
    return null;
  }
}
