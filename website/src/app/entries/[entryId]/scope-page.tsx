import Link from "next/link";
import { notFound } from "next/navigation";

import {
  ApiRequestError,
  type Entity,
  type EntryPageData,
  getEntryPageData,
  getModel,
  type ListPage,
  listSimilarEntries,
  type Metric,
  type MissingInfo,
  type Model,
  type ModeledCompounds,
  type ProgramPayload,
  type ResidueData,
  type ResidueDataSources,
  type SimilarEntry,
} from "@/lib/api/entries";
import { getAuthSession } from "@/lib/auth/session";
import { bulkDownloadAvailable } from "@/lib/api/downloads";
import { canDeleteEntries } from "@/lib/auth/permissions";
import {
  getEntityFileURL,
  getFilePayload,
  modelScopedEntities,
} from "@/lib/entities";
import { entryIdentity, formatEntryLabel } from "@/lib/entry-label";
import { crystallographyView } from "@/lib/crystallography";
import { hasExperimentRecord } from "@/lib/experiment";
import { downloadGroups } from "@/lib/download-files";
import {
  buildModelMetrics,
  defaultModel,
  modelTitle,
} from "@/lib/model-metrics";
import { metricScales } from "@/lib/model-comparison";
import { modelOverlays } from "@/lib/model-overlays";
import { polymerEntityViews } from "@/lib/polymer-entities";
import { SIMILAR_ENTRIES_FETCH_LIMIT } from "@/lib/similarity";
import { entryModels } from "@/lib/entry-models";
import { altlocEnsembleDpdbConfig, hetstarDpdbConfig } from "@/lib/hetstar";
import { altlocEnsembleMembers, coordinateKind, hasCoordinates, hetstarCanRender } from "@/lib/hetstar-support";
import { modeledCompoundsView } from "@/lib/modeled-compounds";
import { missingInfoLinesForPage, type MissingInfoRun } from "@/lib/missing-info";
import { NOT_FLAGGED, reviewStatus, type ReviewStatus } from "@/lib/review-flags";
import { detectStructureKind, type StructureKind } from "@/lib/structureKind";
import EntryVersions from "@/app/components/EntryVersions";
import GuidedTour from "@/app/components/GuidedTour";
import {
  CoordinateExperiment,
  CoordinateSequencePanel,
} from "@/app/components/CoordinatePanels";
import DownloadFiles from "@/app/components/DownloadFiles";
import DownloadSelectionProvider from "@/app/components/download-selection/DownloadSelectionProvider";
import EntrySelectMenu, {
  type EntrySelectModel,
} from "@/app/components/download-selection/EntrySelectMenu";
import SelectionBar from "@/app/components/download-selection/SelectionBar";
import EntryOverview, {
  type SummaryModel,
} from "@/app/components/EntryOverview";
import EntryTabs, {
  type EntryTabDescriptor,
  OVERVIEW_TAB,
  resolveTab,
} from "@/app/components/EntryTabs";
import { WithdrawnCoordinatesLabel } from "@/app/components/ArchiveLabels";
import { modelTypeOf } from "@/lib/archive-status";
import ObsoleteBanner from "@/app/components/ObsoleteBanner";
import ScopeRail from "@/app/components/ScopeRail";
import HetstarPanel from "@/app/components/HetstarPanel";
import StructurePanel from "@/app/components/StructurePanel";
import SimilarProteins from "@/app/components/SimilarProteins";
import {
  buildProvenance,
  ImagePlaceholderIcon,
  mergedModelMetrics,
  metricColumns,
  modelDetails,
  modelMetadata,
  modelPreviewURL,
  summaryModelFacts,
} from "./entry-view";

import { CHANGE_SUBMITTED_NOTICE } from "./changeNotice";
import styles from "./entry-page.module.css";

/**
 * The entry, seen through one of its models.
 *
 * There is no model-less view of an entry. Coordinates, metrics and files all
 * belong to some model, so a page with none selected could only show the half
 * of the record that never changes. Both routes render this: `/entries/{id}`
 * picks the model to start on, `/entries/{id}/models/{modelId}` names it, and
 * from then on the rail moves between them while the tab stays put.
 */
export default async function ScopePage({
  entryId,
  modelId,
  requestedTab,
  requestedSort,
  requestedDirection,
  changeSubmitted = false,
}: {
  entryId: string;
  /** null on the entry route, which then starts on the deposited model. */
  modelId: string | null;
  requestedTab: string | undefined;
  /** The rail's ordering, kept in the URL so it survives the move between
   *  models and can be sent to someone else. */
  requestedSort: string | undefined;
  requestedDirection: string | undefined;
  /** Set when an edit form has just sent a change for review. */
  changeSubmitted?: boolean;
}) {
  const session = await getAuthSession();
  const [data, similarEntries, bulkDownload] = await Promise.all([
    loadEntry(session?.token, entryId),
    loadSimilarEntries(session?.token, entryId),
    bulkDownloadAvailable(),
  ]);

  const model =
    modelId !== null
      ? (data.models.find((item) => item.id === modelId) ?? null)
      : defaultModel(
          data.models,
          buildModelMetrics(data.entities, data.relations),
          (item) => hasCoordinates(item, data.entities),
        );
  if (modelId !== null && model === null) {
    notFound();
  }

  const entryLabel = formatEntryLabel(data.entry);
  const identity = entryIdentity(data.entry);
  // The page is the entry seen through one model, so the model is what names
  // it; the entry's own identity goes underneath, where a reader looks for a
  // code to quote rather than for the name of the thing on screen. An entry
  // with no models at all has nothing else to be headed by.
  const heading =
    model !== null ? modelTitle(model) : (identity.name ?? identity.id);
  const canAddModel = session !== null;
  const provenance = buildProvenance(data.entities, data.relations);

  const modelEntity =
    model !== null
      ? (data.entities.find(
          (entity) => entity.type === "model" && entity.model_id === model.id,
        ) ?? null)
      : null;
  const metadata = modelMetadata(modelEntity, model?.metadata);
  const previewURL = modelPreviewURL(
    modelEntity,
    model?.thumbnail_image_url,
    data.entry.thumbnail_image_url,
  );

  const { residueData, residueDataSources, modeledCompounds, missingInfo, detailMetrics, review } = await loadModelDetail(
    session?.token,
    entryId,
    model,
  );
  // The file's compounds, tagged from the entry's own lists. Until the file is
  // read, and for a model without a file of ours, the typed lists stay among
  // its facts.
  const compounds = modeledCompoundsView(modeledCompounds, {
    ligands: data.entry.ligands ?? [],
    cofactors: data.entry.cofactors ?? [],
  });
  const entities = polymerEntityViews(
    data.entry.polymer_entities ?? [],
    data.entry.protein_sequences ?? [],
    residueData,
    data.entry.depositor_polymer_entities ?? [],
    residueDataSources,
  );
  const crystallography = crystallographyView(data.entry.crystallography);
  const artifacts = new Map(data.entities.map((entity) => [entity.id, entity]));
  // Scoped to the selected model, like the download menu: the artifacts this
  // model was made from and produced, plus the entry's own. The whole graph is
  // still what provenance and the metrics are read from -- a model's input is
  // often another model's output -- but the Data section is a list of files,
  // and a reader on one model has no use for another model's.
  const modelEntities = modelScopedEntities(data.entities, model?.id ?? null);
  const structure = viewableStructure(modelEntity);
  // The entry's other models, for the Sequence tab to read alongside this one,
  // and for the fallback viewer on the Structure tab. Built from the whole
  // record rather than from the model-scoped slice: the point of the comparison
  // is exactly the models this page is not about. (The heterogeneity viewer
  // takes none of them -- it sets the selected model against the deposited one.)
  const overlays = modelOverlays(data, model?.id ?? null);
  // Resolved per request: whether the viewer can call the catalogue directly
  // depends on the origin this page is being served from.
  const dpdb = await hetstarDpdbConfig();
  // Which viewer the Structure tab opens in. The heterogeneity viewer draws the
  // model selected on the rail, mmCIF or PDB alike, with the deposited one
  // behind it when that has a file. The tab falls back to the plain Mol* viewer
  // -- the one the file preview opens -- only when the selected model has no
  // coordinates it can read, or the deposited model's file is not coordinates.
  const useHetstar = model !== null && hetstarCanRender(data, model.id);
  const altlocMembers =
    useHetstar && model !== null ? altlocEnsembleMembers(metadata, coordinateKind(model, data.entities)) : null;

  // The comparison the page is built around. All of it is derived from the
  // entry's own metrics, so an entry recording different figures -- or none --
  // simply gets different rows rather than a page full of dashes.
  const scales = metricScales(data, model?.id ?? null);

  // Everything the Summary tab needs about the selected model, flattened here
  // so the component stays a renderer and the page keeps the joining.
  const summaryModel: SummaryModel | null =
    model === null
      ? null
      : {
          title: modelTitle(model),
          previewURL,
          details: modelDetails(metadata),
          facts: summaryModelFacts(
            metadata,
            modelEntity ? provenance.programOf(modelEntity.id) : null,
            { typedCompounds: compounds.state !== "read", entryPdbId: data.entry.external_refs?.pdb },
          ),
          compounds,
          metrics: modelEntity
            ? metricColumns(mergedModelMetrics(modelEntity, provenance))
            : [],
          missingInfo: missingInfoLinesForPage(missingInfo, {
            metrics: detailMetrics,
            runs: modelRuns(data.entities, model.id),
          }),
          review,
          modelType: modelTypeOf(model.metadata),
        };

  // Both routes render the same page, so the tab links have to hang off the
  // URL the reader is actually on -- otherwise switching a tab would silently
  // move them onto a different model.
  const base =
    modelId !== null
      ? `/entries/${encodeURIComponent(data.entry.id)}/models/${encodeURIComponent(modelId)}`
      : `/entries/${encodeURIComponent(data.entry.id)}`;

  // "Overview" rather than "Summary": the tab is no longer a summary of one
  // model, it is that model set against the entry's others.
  const tabs: EntryTabDescriptor[] = [{ id: OVERVIEW_TAB, label: "Overview" }];
  if (structure) {
    tabs.push({ id: "structure", label: "Structure" });
  }
  // Offered on what the record holds plus the presence of a file to read:
  // the strip is built on every render, and the file is not.
  if (hasExperimentRecord(data.entry) || crystallography || structure) {
    tabs.push({ id: "experiment", label: "Experiment" });
  }
  // One tab for everything about the sequence: the residues themselves, and
  // the entries that share them. Present as soon as either exists.
  const hasSequences = entities.some((entity) => entity.sequence);
  if (hasSequences || similarEntries.items.length > 0) {
    tabs.push({ id: "sequence", label: "Sequence" });
  }
  // Always offered: every entry has a history, even if all we can say about it
  // so far is that it was synced once.
  tabs.push({ id: "versions", label: "Versions" });
  const active = resolveTab(tabs, requestedTab);

  const hrefFor = (id: string) =>
    tabs.some((item) => item.id === id) ? `${base}?tab=${id}` : null;
  // Both pictures of the model open its structure, when there is one to open.
  const structureHref = hrefFor("structure");
  const identityImage = data.entry.thumbnail_image_url ? (
    // eslint-disable-next-line @next/next/no-img-element
    <img src={data.entry.thumbnail_image_url} alt="" />
  ) : (
    <ImagePlaceholderIcon size={26} />
  );

  const entryBase = `/entries/${encodeURIComponent(data.entry.id)}`;

  const page = (
    <main
      className={`${styles.page} ${styles.scopePage}`}
      aria-label={`${entryLabel} entry`}
    >
      {changeSubmitted ? (
        <p className={styles.changeNotice} role="status">
          {CHANGE_SUBMITTED_NOTICE}
        </p>
      ) : null}
      <div className={styles.scope}>
        {/* The name spans both columns; the tabs belong to the right one,
            because that is the only column they change. Both stay put while
            the record scrolls under them. */}
        <div className={styles.scopeHead}>
          <div className={styles.identityBar}>
            {structureHref ? (
              <Link
                href={structureHref}
                className={styles.identityThumb}
                data-empty={data.entry.thumbnail_image_url ? undefined : "true"}
                aria-label="Open the structure"
                title="Open the structure"
              >
                {identityImage}
              </Link>
            ) : (
              <div
                className={styles.identityThumb}
                data-empty={data.entry.thumbnail_image_url ? undefined : "true"}
              >
                {identityImage}
              </div>
            )}
            <div className={styles.identityNames} data-tour="identity">
              {/* Kept to one line, with the whole of it in the tooltip: the
                  head is sticky and a fixed height, and the rail truncates
                  the same titles the same way. */}
              <h1 className={styles.identityName} title={heading}>
                {heading}
              </h1>
              <p className={styles.identityRef}>
                {model !== null && identity.name !== null ? (
                  <>
                    <span className={styles.identityRefName}>
                      {identity.name}
                    </span>
                    <span className={styles.identityRefSep}>|</span>
                  </>
                ) : null}
                {identity.id}
                {model !== null ? (
                  <>
                    {" "}
                    <WithdrawnCoordinatesLabel
                      modelType={modelTypeOf(model.metadata)}
                      entryStatus={data.entry.archive_status}
                    />
                  </>
                ) : null}
              </p>
            </div>
            <GuidedTour
              base={base}
              tabs={tabs.map((tab) => tab.id)}
              hetstar={useHetstar}
            />
            {bulkDownload ? (
              <EntrySelectMenu models={entrySelectModels(data, identity)} />
            ) : null}
            <DownloadFiles
              groups={downloadGroups(data.entities, model?.id ?? null)}
            />
          </div>
        </div>

        <div className={styles.scopeGrid}>
          <ScopeRail
            entryId={data.entry.id}
            models={entryModels(data)}
            activeModelId={model?.id ?? null}
            tab={active === OVERVIEW_TAB ? null : active}
            sort={requestedSort ?? null}
            direction={requestedDirection ?? null}
            editEntryHref={canAddModel ? `${entryBase}/edit` : null}
            editModelHref={
              canAddModel && model !== null
                ? `${entryBase}/models/${encodeURIComponent(model.id)}/edit`
                : null
            }
            addModelHref={
              canAddModel
                ? `${entryBase}/models/new`
                : null
            }
            canDeleteEntry={
              session !== null && canDeleteEntries(session.permissions)
            }
            entryArchiveStatus={data.entry.archive_status}
          />

          <div className={styles.scopeBody}>
            {/* Above the tabs, so no tab shows the record of an entry the PDB
                replaced without saying so. */}
            <ObsoleteBanner status={data.entry.archive_status} />
            <div className={styles.scopeTabs}>
              <EntryTabs base={base} tabs={tabs} active={active} />
            </div>

          {active === OVERVIEW_TAB ? (
            <EntryOverview
              entry={data.entry}
              entities={entities}
              artifacts={artifacts}
              dataEntities={modelEntities}
              model={summaryModel}
              scales={scales}
              structureHref={structureHref}
            />
          ) : null}

          {active === "structure" && structure ? (
            <section aria-label="Structure" data-tour="structure">
              {useHetstar ? (
                <>
                  {altlocMembers !== null ? (
                    <p className={styles.altlocEnsembleNote}>
                      Shown as {altlocMembers} frames, one per altloc letter. The deposited file is
                      one MODEL.
                    </p>
                  ) : null}
                  <HetstarPanel
                    entryId={data.entry.id}
                    modelId={model?.id ?? null}
                    dpdb={
                      altlocMembers !== null && model
                        ? altlocEnsembleDpdbConfig(dpdb, data.entry.id, model.id)
                        : dpdb
                    }
                  />
                </>
              ) : (
                <StructurePanel
                  url={structure.url}
                  kind={structure.kind}
                  overlays={overlays.others}
                  overlaysSkipped={overlays.skipped}
                  baseColor={overlays.baseColor}
                  square
                />
              )}
            </section>
          ) : null}

          {active === "experiment" ? (
            <section aria-label="Experiment" data-tour="experiment">
              <CoordinateExperiment
                entry={{
                  method: data.entry.method,
                  resolution: data.entry.resolution,
                  space_group: data.entry.space_group,
                }}
                crystallography={crystallography}
                url={structure?.url ?? null}
              />
            </section>
          ) : null}

          {active === "sequence" ? (
            <section aria-label="Sequence" data-tour="sequence">
              <CoordinateSequencePanel
                entities={entities}
                url={structure?.url ?? null}
                kind={structure?.kind ?? null}
                others={overlays.others}
              />
              {/* The table is the width of the tab and spaces itself off the
                  viewer, so it needs no wrapper to place it. */}
              <SimilarProteins
                entryId={data.entry.id}
                sequences={data.entry.protein_sequences ?? []}
                items={similarEntries.items}
                nextCursor={similarEntries.nextCursor}
              />
            </section>
          ) : null}

          {active === "versions" ? (
            <section aria-label="Versions">
              <EntryVersions />
            </section>
          ) : null}
          </div>
        </div>
      </div>
      {bulkDownload ? <SelectionBar /> : null}
    </main>
  );
  return bulkDownload ? <DownloadSelectionProvider>{page}</DownloadSelectionProvider> : page;
}

/** The entry's models as the "Select for download" menu lists them. */
function entrySelectModels(
  data: EntryPageData,
  identity: { name: string | null; id: string },
): EntrySelectModel[] {
  const entryLabel = identity.name ? `${identity.name} (${identity.id})` : identity.id;
  return data.models.map((item) => ({
    id: item.id,
    title: modelTitle(item),
    entryId: data.entry.id,
    entryLabel,
    deposited: item.metadata?.model_type === "Deposited",
  }));
}

/**
 * The coordinates the Structure tab would draw.
 *
 * Null when this model has no coordinate file the viewer recognises -- and then
 * the tab is not offered at all, rather than opening on an empty canvas.
 */
function viewableStructure(
  modelEntity: Entity | null,
): { url: string; kind: StructureKind } | null {
  if (!modelEntity) {
    return null;
  }
  const url = getEntityFileURL(modelEntity);
  if (!url) {
    return null;
  }
  const kind = detectStructureKind(getFilePayload(modelEntity)?.type ?? url);
  return kind ? { url, kind } : null;
}

async function loadEntry(
  token: string | undefined,
  entryId: string,
): Promise<EntryPageData> {
  try {
    return await getEntryPageData(token, entryId);
  } catch (error) {
    if (error instanceof ApiRequestError && error.status === 404) {
      notFound();
    }
    throw error;
  }
}

type ModelDetailBlocks = {
  residueData: ResidueData[];
  /** How residueData were obtained; decides whether the stored B-factor is
   *  drawn before the browser's. */
  residueDataSources: ResidueDataSources | undefined;
  modeledCompounds: ModeledCompounds | undefined;
  missingInfo: MissingInfo[] | undefined;
  /** The metrics the missing info names, from the same response. */
  detailMetrics: Metric[];
  /** Whether the model is flagged for review, with the issues where the API
   *  shows them to this caller. */
  review: ReviewStatus;
};

const NO_MODEL_DETAIL: ModelDetailBlocks = {
  residueData: [],
  residueDataSources: undefined,
  modeledCompounds: undefined,
  missingInfo: undefined,
  detailMetrics: [],
  review: NOT_FLAGGED,
};

// What only the model detail endpoint returns: the per-residue data, the
// compounds the server read from the model's file, what the record lacks and
// its review flags. All are bonus blocks: if the request fails the page still
// renders, without them.
async function loadModelDetail(
  token: string | undefined,
  entryId: string,
  model: Model | null,
): Promise<ModelDetailBlocks> {
  if (model === null) {
    return NO_MODEL_DETAIL;
  }
  try {
    const detail = await getModel(token, entryId, model.id);
    return {
      residueData: detail.residue_data ?? [],
      residueDataSources: detail.residue_data_sources,
      modeledCompounds: detail.modeled_compounds,
      missingInfo: detail.missing_info,
      detailMetrics: detail.metrics ?? [],
      review: reviewStatus(detail),
    };
  } catch (error) {
    console.error("get model detail failed", error);
    return NO_MODEL_DETAIL;
  }
}

// The model's runs by ID, for the missing-info lines. The graph puts a run's
// software name in its payload, or the run's own name when it has none.
function modelRuns(entities: Entity[], modelId: string): Map<string, MissingInfoRun> {
  const runs = new Map<string, MissingInfoRun>();
  for (const entity of entities) {
    if (entity.type !== "program" || entity.model_id !== modelId) {
      continue;
    }
    const software = (entity.payload as ProgramPayload).name;
    runs.set(entity.id, { name: entity.name, software: software !== entity.name ? software : null });
  }
  return runs;
}

// Similarity is a bonus block on the page: if listing it fails the record still
// renders, just without the tab.
async function loadSimilarEntries(
  token: string | undefined,
  entryId: string,
): Promise<ListPage<SimilarEntry>> {
  try {
    return await listSimilarEntries(token, entryId, {
      limit: SIMILAR_ENTRIES_FETCH_LIMIT,
    });
  } catch (error) {
    console.error("list similar entries failed", error);
    return { items: [], nextCursor: null };
  }
}
