import type { Entity, EntryPageData, Model } from "@/lib/api/entries";
import { getEntityFileURL, getFilePayload } from "@/lib/entities";
import { detectStructureKind, type StructureKind } from "@/lib/structureKind";

/**
 * Whether the heterogeneity viewer can draw the selected model.
 *
 * hetstar opens its main view on the model the page hands it, fetching the file
 * from the catalogue in the browser and converting PDB to mmCIF on arrival. Its
 * `pickMainModel` throws when that model has no coordinate file -- several
 * requests deep inside a component we do not edit, and the tab shows an error
 * where a structure should be. The entry's deposited model is fetched with it
 * whenever the catalogue lists a file for it (it is the ghost the entry opens
 * with), and left out when it lists none.
 *
 * This answers the same question the viewer would answer, before it is mounted,
 * from data the page has already fetched: it repeats hetstar's model choice
 * (`lib/dpdb/client.ts` `deriveRole`, `lib/dpdb/types.ts` `pickMainModel` and
 * `depositedModel`) against the entry as this site sees it. Untrue only if
 * hetstar changes its pick -- which is a submodule bump, not a deploy, and the
 * cost of being wrong is the old viewer where the new one would have worked.
 */

/** hetstar's model roles, derived the way it derives them: from the title. */
export type ModelRole =
  | "deposited"
  | "qfit"
  | "rerefined"
  | "ensemble"
  | "other";

/**
 * The role hetstar would give this model.
 *
 * Copied from its `deriveRole`, including the order of the tests and the fall
 * back to `metadata.model_type`, which it consults only because model titles
 * are the more reliable of the two.
 */
export function modelRole(model: Model): ModelRole {
  const title = (model.title ?? "").toLowerCase();
  if (title.includes("deposited")) return "deposited";
  if (title.includes("qfit")) return "qfit";
  if (title.includes("rerefined") || title.includes("re-refined"))
    return "rerefined";
  if (title.includes("ensemble")) return "ensemble";
  const modelType = (
    typeof model.metadata?.model_type === "string" ? model.metadata.model_type : ""
  ).toLowerCase();
  if (modelType === "deposited") return "deposited";
  if (modelType === "ensemble") return "ensemble";
  return "other";
}

/**
 * The coordinate file of one model, chosen as hetstar chooses it: the model's
 * primary artifact when that is one of its coordinate files, and otherwise the
 * first coordinate file listed.
 */
function coordinateEntity(model: Model, entities: Entity[]): Entity | null {
  const own = entities.filter(
    (entity) => entity.type === "model" && entity.model_id === model.id,
  );
  return (
    own.find((entity) => entity.id === model.primary_artifact_id) ??
    own[0] ??
    null
  );
}

/** Whether the model has a coordinate file at all, in any format. */
export function hasCoordinates(model: Model, entities: Entity[]): boolean {
  return coordinateKind(model, entities) !== null;
}

export function coordinateKind(
  model: Model,
  entities: Entity[],
): StructureKind | null {
  const entity = coordinateEntity(model, entities);
  if (!entity) {
    return null;
  }
  const url = getEntityFileURL(entity);
  if (!url) {
    return null;
  }
  // The catalogue's own format string first, the file name only when it has
  // none. hetstar reads the same field: "pdb" it converts, anything else it
  // reads as CIF; we go by what the file actually is, so a model it would have
  // tried and failed on lands on the old viewer instead.
  return detectStructureKind(getFilePayload(entity)?.type ?? url);
}

function isReadable(kind: StructureKind | null): boolean {
  return kind === "mmcif" || kind === "pdb";
}

/**
 * Whether the Structure tab can hand the selected model to the heterogeneity
 * viewer.
 *
 * False when the model is not in the entry or has no coordinate file hetstar
 * reads (mmCIF or PDB). False as well when the entry's deposited model, which
 * hetstar loads beside any other model, lists a file that is neither: the
 * viewer would fetch it and fail. A deposited model with no file at all is
 * fine, the viewer opens without it. The tab then falls back to the plain Mol*
 * viewer on the selected model.
 */
export function hetstarCanRender(data: EntryPageData, modelId: string): boolean {
  const selected = data.models.find((model) => model.id === modelId);
  if (!selected || !isReadable(coordinateKind(selected, data.entities))) {
    return false;
  }
  if (modelRole(selected) === "deposited") {
    return true;
  }
  const deposited = data.models.find((model) => modelRole(model) === "deposited");
  const depositedFile = deposited ? coordinateEntity(deposited, data.entities) : null;
  if (!deposited || !depositedFile || !getEntityFileURL(depositedFile)) {
    return true;
  }
  return isReadable(coordinateKind(deposited, data.entities));
}

/**
 * How many altloc frames the viewer should get for this model, or null when it
 * takes the model's file as it is. Only a model typed Ensemble has them, and a
 * multi-MODEL ensemble has no alternate positions to make frames of. The frames
 * are made from mmCIF only, so a model whose file is in another format
 * (`kind`, its coordinateKind) keeps its file: member_count alone does not say
 * whether the members are altloc letters or MODEL frames.
 */
export function altlocEnsembleMembers(
  metadata: Record<string, unknown>,
  kind: StructureKind | null,
): number | null {
  const members = metadata.member_count;
  const altlocFraction = metadata.altloc_fraction;
  return kind === "mmcif" &&
    metadata.model_type === "Ensemble" &&
    typeof members === "number" &&
    members >= 2 &&
    typeof altlocFraction === "number" &&
    altlocFraction > 0
    ? members
    : null;
}
