import { type ArchiveStatus, archiveStateTag } from "@/lib/archive-status";
import { entryIdentity } from "@/lib/entry-label";
import { entryCardHref, selectedModelLine } from "@/lib/entry-search-match";

export const BROWSE_VIEWS = ["cards", "table", "grid"] as const;

export type BrowseView = (typeof BROWSE_VIEWS)[number];

export const BROWSE_VIEW_LABELS: Record<BrowseView, string> = {
  cards: "Cards",
  table: "Table",
  grid: "Grid",
};

/** Remembers the layout between visits; read on the server so the first paint is already in it. */
export const BROWSE_VIEW_COOKIE = "browse_view";

export function parseBrowseView(value: string | null | undefined): BrowseView {
  return BROWSE_VIEWS.find((view) => view === value) ?? "cards";
}

/**
 * The fields of a listed entry the browse page reads.
 *
 * Structural rather than the API's `Entry` so the client components, which
 * may not import the server-only API module, can name it too. `Entry`
 * satisfies it, and so does the JSON /browse/feed returns.
 */
export type BrowseEntry = {
  id: string;
  title?: string | null;
  thumbnail_image_url?: string | null;
  external_refs?: Record<string, string> | null;
  method?: string | null;
  resolution?: number | null;
  space_group?: string | null;
  ligands?: readonly string[] | null;
  cofactors?: readonly string[] | null;
  matched_models?: readonly { model_id: string; pdb_id: string }[] | null;
  /** Present when the PDB removed the entry; lists show it only when asked or named by PDB ID. */
  archive_status?: ArchiveStatus | null;
  updated_at: string;
};

/** One entry as the three layouts draw it. */
export type BrowseItem = {
  id: string;
  /** "PDB 3GSW", or the title when the entry has no code; null with neither. */
  name: string | null;
  title: string | null;
  thumbnailURL: string | null;
  method: string | null;
  resolution: number | null;
  spaceGroup: string | null;
  ligands: string[];
  cofactors: string[];
  updatedAt: string;
  /** The entry's page, or the model's that a PDB ID search selected. */
  href: string;
  /** "Opens model PDB 8SC1" for a PDB ID search that selected a model; null otherwise. */
  matchLine: string | null;
  /** What the download menu names the entry by. */
  externalRefs: Record<string, string> | null;
  /** "Obsolete", "Withdrawn", … when the PDB removed the entry; null while it serves it. */
  archiveTag: string | null;
};

export function toBrowseItem(entry: BrowseEntry): BrowseItem {
  const identity = entryIdentity({
    id: entry.id,
    title: entry.title ?? null,
    external_refs: entry.external_refs ?? null,
  });
  return {
    id: entry.id,
    name: identity.name,
    title: text(entry.title),
    thumbnailURL: text(entry.thumbnail_image_url),
    method: text(entry.method),
    resolution:
      typeof entry.resolution === "number" && Number.isFinite(entry.resolution)
        ? entry.resolution
        : null,
    spaceGroup: text(entry.space_group),
    ligands: codes(entry.ligands),
    cofactors: codes(entry.cofactors),
    updatedAt: entry.updated_at,
    href: entryCardHref(entry),
    matchLine: selectedModelLine(entry),
    externalRefs: entry.external_refs ?? null,
    archiveTag: archiveStateTag(entry.archive_status),
  };
}

/**
 * The method as a reader says it rather than as the archive spells it. The
 * catalogue holds "X-ray crystallography" for nearly everything; the rest is
 * matched loosely because imported entries keep the archive's own text.
 */
export function methodShortLabel(method: string | null): string {
  if (!method) {
    return "Unknown method";
  }
  const lower = method.toLowerCase();
  if (lower.includes("x-ray")) {
    return "X-ray";
  }
  if (lower.includes("electron")) {
    return "Cryo-EM";
  }
  if (lower.includes("nmr")) {
    return "NMR";
  }
  if (lower.includes("neutron")) {
    return "Neutron";
  }
  return method;
}

export function formatResolution(value: number): string {
  return `${value.toFixed(2)} Å`;
}

// UTC so the server render and the client's hydration print the same day.
const dateFormatter = new Intl.DateTimeFormat("en-US", {
  year: "numeric",
  month: "short",
  day: "numeric",
  timeZone: "UTC",
});

export function formatBrowseDate(iso: string | null): string | null {
  if (!iso) {
    return null;
  }
  const parsed = new Date(iso);
  return Number.isNaN(parsed.getTime()) ? null : dateFormatter.format(parsed);
}

function text(value: string | null | undefined): string | null {
  return typeof value === "string" && value.trim() !== "" ? value.trim() : null;
}

function codes(value: readonly string[] | null | undefined): string[] {
  return Array.isArray(value)
    ? value.map((code) => code.trim()).filter(Boolean)
    : [];
}
