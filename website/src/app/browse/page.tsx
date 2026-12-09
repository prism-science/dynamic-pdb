import { cookies } from "next/headers";
import Link from "next/link";

import {
  ApiRequestError,
  type Entry,
  listEntriesPage,
  type ListPage,
  type ModelSearchPage,
  searchFailureFromError,
  searchModels,
} from "@/lib/api/entries";
import { getApiBaseUrl } from "@/lib/api/baseUrl";
import { bulkDownloadAvailable } from "@/lib/api/downloads";
import { getAuthSession } from "@/lib/auth/session";
import { canDeleteEntries } from "@/lib/auth/permissions";
import { BROWSE_VIEW_COOKIE, type BrowseView, parseBrowseView, toBrowseItem } from "@/lib/browse-items";
import {
  browseEntriesHref,
  browseSearchHref,
  modelSearchApiUrl,
  modelSearchQuery,
  readIncludeObsolete,
  readModelSearch,
  type ModelSearchCriteria,
  type SearchFailure,
} from "@/lib/model-search";
import DownloadSelectionProvider from "@/app/components/download-selection/DownloadSelectionProvider";
import SelectionBar from "@/app/components/download-selection/SelectionBar";
import SearchTracker, { ModelSearchTracker } from "@/app/components/SearchTracker";
import FilterPanel from "@/app/components/model-search/FilterPanel";
import ModelResults from "@/app/components/model-search/ModelResults";
import SearchErrorNotice from "@/app/components/model-search/SearchErrorNotice";

import styles from "./browse.module.css";
import { ENTRY_DELETED_PARAM, entryDeletedNotice } from "./deletedNotice";
import EntryList from "./EntryList";

export const dynamic = "force-dynamic";

const entriesPageSize = 50;

type SearchParamValue = string | string[] | undefined;

type BrowseProps = {
  searchParams?: Promise<Record<string, SearchParamValue>>;
};

/**
 * Every protein in the registry, and the model search.
 *
 * Without a filter in the URL this is the list of entries, which the header's
 * text search also lands on, in the layout the reader last chose (cards, table
 * or grid). With one, it is the model
 * search: one row per model, labelled with its entry, for exactly the filters
 * in the URL (GET /v1/models with the same query string), so a shared URL
 * restores the search. Anyone may filter by review flags; searches run as the
 * signed-in reader, so reviewers and admins also see which issues a flagged
 * model has.
 *
 * Where the server offers bulk download, model rows have checkboxes, a search
 * can be selected whole, and the selection bar sits at the bottom.
 */
export default async function Browse({ searchParams }: BrowseProps) {
  const session = await getAuthSession();
  const resolvedSearchParams = (await searchParams) ?? {};
  const query = firstQueryValue(resolvedSearchParams.query)?.trim() ?? "";
  // Only someone who can delete has just deleted; for anyone else the
  // parameter is a hand-made link, and the notice would be a false claim.
  const deletedEntryId =
    session !== null && canDeleteEntries(session.permissions)
      ? firstQueryValue(resolvedSearchParams[ENTRY_DELETED_PARAM])
      : undefined;
  const criteria = readModelSearch(resolvedSearchParams);
  // The entries the PDB removed are left out unless the reader asks for them
  // (or names one by PDB ID, which the API handles).
  const includeObsolete = readIncludeObsolete(resolvedSearchParams);
  const view = parseBrowseView((await cookies()).get(BROWSE_VIEW_COOKIE)?.value);
  const bulkDownload = await bulkDownloadAvailable();

  const page = (
    <main className={styles.page} aria-label="dynamic-pdb entries">
      {deletedEntryId ? (
        <p className={styles.deletedNotice} role="status">
          {entryDeletedNotice(deletedEntryId)}
        </p>
      ) : null}
      <div className={styles.layout}>
        <aside className={styles.filters}>
          {/* Remounted per search, so Back and Forward show the URL's filters. */}
          <FilterPanel
            key={modelSearchQuery(criteria, includeObsolete)}
            criteria={criteria}
            includeObsolete={includeObsolete}
            textQuery={query}
          />
        </aside>
        <section className={styles.entriesShell}>
          {criteria.length > 0 ? (
            <ModelSearch
              token={session?.token}
              criteria={criteria}
              includeObsolete={includeObsolete}
              textQuery={query}
              selectable={bulkDownload}
            />
          ) : (
            <>
              {/* Each entry card selects its models; a filter lists models to select many at once. */}
              {bulkDownload ? (
                <p className={styles.downloadHint} data-download-hint="">
                  To download models, use Select on an entry, or pick a filter to select many at once.
                </p>
              ) : null}
              <Entries
                token={session?.token}
                query={query}
                includeObsolete={includeObsolete}
                selectable={bulkDownload}
                view={view}
              />
            </>
          )}
        </section>
      </div>
      {bulkDownload ? <SelectionBar /> : null}
    </main>
  );
  return bulkDownload ? <DownloadSelectionProvider>{page}</DownloadSelectionProvider> : page;
}

async function Entries({
  token,
  query,
  includeObsolete,
  selectable,
  view,
}: {
  token?: string;
  query: string;
  includeObsolete: boolean;
  selectable: boolean;
  view: BrowseView;
}) {
  const firstPage = await loadEntries(token, query, includeObsolete);
  return (
    <>
      {/* Only the fields the layouts draw travel to the browser, not the whole entry. */}
      <EntryList
        items={firstPage.items.map(toBrowseItem)}
        nextCursor={firstPage.nextCursor}
        query={query}
        includeObsolete={includeObsolete}
        selectable={selectable}
        initialView={view}
      />
      <SearchTracker query={query} results={firstPage.items.length} />
    </>
  );
}

async function ModelSearch({
  token,
  criteria,
  includeObsolete,
  textQuery,
  selectable,
}: {
  token?: string;
  criteria: ModelSearchCriteria;
  includeObsolete: boolean;
  textQuery: string;
  selectable: boolean;
}) {
  // The search as the API, the scroll and a selected search read it, include_obsolete included.
  const searchQuery = modelSearchQuery(criteria, includeObsolete);
  const outcome = await runModelSearch(criteria, includeObsolete, token);

  return (
    <>
      {textQuery ? (
        // Only a hand-made URL holds both: Apply drops the text, the header
        // search drops the filters.
        <p className={styles.textQueryNote} role="note">
          The text search &ldquo;{textQuery}&rdquo; is not applied here: filters search models, the
          text search finds entries.{" "}
          <Link href={browseEntriesHref(textQuery, includeObsolete)}>
            Search &ldquo;{textQuery}&rdquo; alone
          </Link>
        </p>
      ) : null}
      {"failure" in outcome ? (
        <SearchErrorNotice failure={outcome.failure}>
          <FailureActions failure={outcome.failure} criteria={criteria} includeObsolete={includeObsolete} />
        </SearchErrorNotice>
      ) : (
        <>
          <ModelResults
            page={outcome.page}
            searchQuery={searchQuery}
            apiUrl={modelSearchApiUrl(getApiBaseUrl(), criteria, includeObsolete)}
            selectable={selectable}
          />
          <ModelSearchTracker
            filters={[...new Set(criteria.map(([parameter]) => parameter))].join(",")}
            results={outcome.page.total?.count ?? outcome.page.items.length}
            capped={outcome.page.total?.exact === false}
          />
        </>
      )}
    </>
  );
}

/**
 * What a reader can do about a failed search. A 400 or 403 fails the same way
 * again, so only the others offer Try again.
 */
function FailureActions({
  failure,
  criteria,
  includeObsolete,
}: {
  failure: SearchFailure;
  criteria: ModelSearchCriteria;
  includeObsolete: boolean;
}) {
  const retryHelps = failure.status !== 400 && failure.status !== 403;
  return (
    <>
      {retryHelps ? (
        // A full reload: the search runs again on the server.
        <a href={browseSearchHref(criteria, includeObsolete)}>Try again</a>
      ) : null}
      <Link href="/browse">Clear filters</Link>
    </>
  );
}

async function runModelSearch(
  criteria: ModelSearchCriteria,
  includeObsolete: boolean,
  token?: string,
): Promise<{ page: ModelSearchPage } | { failure: SearchFailure }> {
  try {
    return { page: await searchModels(criteria, { token, includeObsolete }) };
  } catch (error) {
    if (error instanceof ApiRequestError) {
      return { failure: searchFailureFromError(error) };
    }
    throw error;
  }
}

// The entries list is public. A missing/invalid session just yields whatever
// the backend returns for an anonymous request (empty on 401), never a gate.
async function loadEntries(
  token: string | undefined,
  query: string,
  includeObsolete: boolean,
): Promise<ListPage<Entry>> {
  try {
    return await listEntriesPage(token, { query, limit: entriesPageSize, includeObsolete });
  } catch (error) {
    if (error instanceof ApiRequestError) {
      return { items: [], nextCursor: null };
    }
    throw error;
  }
}

function firstQueryValue(value: SearchParamValue): string | undefined {
  return Array.isArray(value) ? value[0] : value;
}
