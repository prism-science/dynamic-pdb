import type { ResidueValueSource } from "@/lib/api/entries";

/**
 * Where a residue value came from, in words, for the tooltip next to it.
 *
 * The site can show the same quantity twice: RMSF is stored by Dynamic PDB
 * for an Ensemble model, and also worked out in the browser from the model
 * file this page loaded (and by the viewer, on its own track). Each value
 * shown carries one of these labels, so a reader can tell them apart.
 */

/** The label of a value this page worked out itself, from the model file it
 *  loaded, rather than one the API returned. */
export const COMPUTED_IN_THIS_PAGE = "computed in this page from the model file";

/**
 * The label of a value the API returned, from its residue_data_sources entry,
 * or null when the API gave no source for the field.
 *
 * A computed value names how it was computed when its parameters say, for
 * instance "computed by Dynamic PDB from the model file: 20 model frames as
 * members, no superposition".
 */
export function residueValueSourceLabel(
  source: ResidueValueSource | undefined,
): string | null {
  if (source === undefined) {
    return null;
  }
  switch (source.source) {
    case "rcsb":
      return source.feature ? `from RCSB (${source.feature})` : "from RCSB";
    case "depositor":
      return "as the depositor gave it";
    case "file":
      return "read from a file the depositor uploaded";
    case "computed": {
      const method = computedMethodDescription(source.parameters ?? {});
      return method
        ? `computed by Dynamic PDB from the model file: ${method}`
        : "computed by Dynamic PDB from the model file";
    }
    default: {
      const unknown: never = source.source;
      throw new Error(`unknown residue value source: ${String(unknown)}`);
    }
  }
}

function computedMethodDescription(parameters: Record<string, unknown>): string | null {
  const parts: string[] = [];
  const members = membersOf(parameters);
  if (members !== null) {
    parts.push(members);
  }
  if (parameters.superposition === "none") {
    parts.push("no superposition");
  }
  return parts.length > 0 ? parts.join(", ") : null;
}

/** The members a value was computed across, for values that have members
 *  (rmsf). */
function membersOf(parameters: Record<string, unknown>): string | null {
  const count = parameters.member_count;
  const from = parameters.members_from;
  if (typeof count !== "number" || typeof from !== "string") {
    return null;
  }
  switch (from) {
    case "model_frames":
      return `${count} model frames as members`;
    case "altloc_letters": {
      const letters = Array.isArray(parameters.member_letters)
        ? parameters.member_letters.filter((letter) => typeof letter === "string")
        : [];
      return letters.length > 0
        ? `${count} alternate locations (${letters.join(", ")}) as members`
        : `${count} alternate locations as members`;
    }
    default:
      throw new Error(`unknown members_from: ${from}`);
  }
}
