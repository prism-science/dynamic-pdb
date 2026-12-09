import "server-only";

import { createHash } from "node:crypto";

import { getServerApiBaseUrl, jsonApiMediaType } from "./baseUrl";
import {
  backendReadTimeoutMs,
  backendWriteTimeoutMs,
  FetchTimeoutError,
  fetchWithTimeout,
} from "./timeout";
import { formatEntryLabel } from "@/lib/entry-label";
import {
  INCLUDE_OBSOLETE_PARAMETER,
  modelSearchQuery,
  type ModelSearchCriteria,
  type SearchFailure,
} from "@/lib/model-search";
import { REVIEW_PAGE_SIZE } from "@/lib/reviewQueue";
import type { components } from "./schema.gen";

type Schemas = components["schemas"];

type JSONRecord = Record<string, unknown>;

export type EntryCrystalGrowth = Schemas["EntryCrystalGrowth"];
export type EntryDiffraction = Schemas["EntryDiffraction"];
export type EntryCrystal = Schemas["EntryCrystal"];
export type EntryCrystallography = Schemas["EntryCrystallography"];
export type RelatedDataset = Schemas["RelatedDataset"];
export type EntryProperties = Schemas["EntryProperties"];

/** Where the values of a revision's archive-synced fields came from, keyed by
 *  JSON pointer such as /title. Null for revisions stored before sources were
 *  recorded, which were imported from the archive. */
export type FieldSources = Schemas["FieldSources"];
export type FieldSource = Schemas["FieldSource"];

export type Entry = Schemas["EntryInfoAttributes"] & {
  /** Only in GET /v1/entries results of a pdb_id or query search: the
   *  models whose own PDB ID matched, the one to open first. */
  matched_models?: Schemas["MatchedModel"][];
  idempotency_key?: string | null;
  protein_sequences?: ProteinSequence[];
  polymer_entities?: PolymerEntity[];
  /** Set when the PDB no longer serves the entry; only the entry page's request returns it. */
  archive_status?: Schemas["EntryArchiveStatus"];
  /** Only the entry's own request returns these two. */
  depositor_polymer_entities?: DepositorPolymerEntity[];
  field_sources?: FieldSources;
};

export type Model = Omit<Schemas["ModelAttributes"], "metadata" | "metrics" | "idempotency_key"> & {
  metadata?: JSONRecord;
  metrics?: Metric[];
};

/** What the server read from a model's stored file: every compound copy outside
 *  the polymer chains, water excepted. Optional on the types because a response
 *  from a backend older than the field has none; read it as unknown. */
export type ModeledCompounds = Schemas["ModeledCompounds"];

/** One piece of information a model's record lacks that a write would now be
 *  rejected for. The backend works it out with the write rules themselves. */
export type MissingInfo = Schemas["MissingInfo"];

/** One open review flag; only reviewers and admins receive these. */
export type ReviewFlag = Schemas["ReviewFlag"];

/** A model as its own request returns it: a list item plus its field sources,
 *  how its residue_data were obtained, the compounds its file models, what its
 *  record lacks and whether it is flagged for review. missing_info is absent
 *  when the backend could not work it out; review_flags is present only for
 *  reviewers and admins. */
export type ModelDetail = Model & {
  field_sources: FieldSources;
  residue_data_sources?: ResidueDataSources;
  modeled_compounds?: ModeledCompounds;
  missing_info?: MissingInfo[];
  flagged_for_review?: boolean;
  review_flags?: ReviewFlag[];
};

export type EntityType = "data" | "metrics" | "model" | "program";
export type EntityLevel = Schemas["ArtifactLevel"];
export type ArtifactType = Schemas["ArtifactType"];
export type StructureMethod = Schemas["StructureMethod"];

export type FastaRecordMetadata = NonNullable<Schemas["ArtifactMetadata"]["records"]>[number];

export type FastaMetadata = {
  records: FastaRecordMetadata[];
};

export type ProteinSequence = Schemas["ProteinSequence"];
export type PolymerEntityOrganism = Schemas["PolymerEntityOrganism"];
export type PolymerEntityUniProtMapping = Schemas["PolymerEntityUniProtMapping"];

/** Where the accession came from: the wwPDB/EBI SIFTS mapping, the depositor's own
 *  struct_ref record, or a sequence alignment. SIFTS and alignment mappings can carry a
 *  UniProt release. */
export type PolymerEntityUniProtSource = PolymerEntityUniProtMapping["source"];

export type ResidueData = Schemas["ResidueData"];

/** How each field of a model's residue_data was obtained, and how it was computed. */
export type ResidueDataSources = Schemas["ResidueDataSources"];
export type ResidueValueSource = Schemas["ResidueValueSource"];

/** One distinct polymer chain of the deposited structure, as RCSB defines it:
 *  chains with the same sequence share an entity. */
export type PolymerEntity = Omit<Schemas["PolymerEntity"], "mutations"> & {
  mutations?: string[];
};

/** Polymer-entity values a depositor types, matched to the extracted
 *  entities by label_entity_id. */
export type DepositorPolymerEntity = Schemas["DepositorPolymerEntity"];

/** One polymer entity of a PDB entry as the archive lookup reads it. */
export type ArchivePolymerEntityProposal = Schemas["ArchivePolymerEntityProposal"];

export type ArchivePdbLookup = Schemas["ArchivePdbAttributes"];

/** The entry values the archive lookup proposes for a PDB ID. */
export type ArchiveEntryProposal = Schemas["ArchiveEntryProposal"];

type EntryDocument = {
  data: EntryData;
  included?: EntryProteinSequenceData[];
};

type EntryData = {
  type: "entries";
  id: string;
  attributes: EntryAttributes;
  relationships: EntryRelationships;
};

type EntryAttributes = Omit<Schemas["EntryAttributes"], "polymer_entities"> & {
  polymer_entities?: PolymerEntity[];
};

type EntryRelationships = Schemas["EntryRelationships"];

type EntryProteinSequenceData = Schemas["EntryProteinSequenceData"];

export type SimilarEntryMatch = Schemas["ProteinSequenceSimilarityMatch"];

export type SimilarEntry = {
  entry: Entry;
  score: number;
  matches: SimilarEntryMatch[];
};

export type DataPayload = {
  file_url: string;
  type?: string;
  authors?: string[];
  size?: number;
  /** Lowercase hex digest of the stored file, as the artifact recorded it. */
  sha256?: string | null;
  metadata?: JSONRecord;
};

export type ModelPayload = {
  file_url: string;
  type?: string;
  authors?: string[];
  size?: number;
  sha256?: string | null;
  metadata?: JSONRecord;
};

export type ModelPurpose = Schemas["ModelPurpose"];
export type StructureModelType = Schemas["StructureModelType"];
export type MetricKey = Schemas["MetricKey"];

export type MetricsPayload = Partial<Record<MetricKey, number>>;

export type ProgramPayload = {
  name: string;
  version: string;
  description: string;
};

export type EntityPayload =
  | DataPayload
  | ModelPayload
  | MetricsPayload
  | ProgramPayload;

export type Entity = {
  id: string;
  entry_id: string;
  model_id: string | null;
  type: EntityType;
  level: EntityLevel | null;
  name: string;
  payload: EntityPayload;
  created_at: string;
  updated_at: string;
};

export type RelationType = "input_to" | "output_of" | "metrics_for";

export type EntityRelation = {
  id: string;
  source_entity_id: string;
  target_entity_id: string;
  relation_type: RelationType;
  created_at: string;
  updated_at: string;
};

type JSONAPIData<T> = {
  type: string;
  id?: string;
  attributes: T;
};

type JSONAPIDataDocument<T> = {
  data: JSONAPIData<T>;
};

type JSONAPIDataCollectionDocument<T> = {
  data: JSONAPIData<T>[];
  meta?: JSONRecord;
};

export type Artifact = Omit<Schemas["ArtifactAttributes"], "metadata"> &
  Required<
    Pick<Schemas["ArtifactAttributes"], "uri" | "sha256" | "format" | "size_bytes">
  > & {
    metadata: JSONRecord;
  };

export type Metric = Schemas["Metric"];

type Run = Omit<
  Schemas["Run"],
  "metadata" | "software_name" | "software_version" | "command"
> &
  Required<Pick<Schemas["Run"], "software_name" | "software_version" | "command">> & {
    metadata: JSONRecord;
  };

type RunArtifact = Schemas["RunArtifact"];

type ModelArtifactListResponse = {
  items: Artifact[];
  runs: Run[];
  relations: RunArtifact[];
};

type ModelArtifactCollectionDocument = {
  data: JSONAPIData<Artifact>[];
  meta: {
    /** Runs and relations cover the whole model revision and repeat on every page. */
    runs: Run[];
    relations: RunArtifact[];
    next_cursor?: string;
  };
};

type CreateArtifactRequest = Omit<Schemas["CreateArtifactRequest"], "metadata"> & {
  metadata: JSONRecord;
};

export type CreateMetricRequest = Schemas["CreateMetricRequest"];

type CreateRunArtifactRequest = Schemas["CreateRunArtifactRequest"];

// metadata keeps the generated RunMetadata type: the API allows only
// extensions there, so another key fails typecheck instead of getting a 422.
type CreateRunRequest = Omit<Schemas["CreateRunRequest"], "metadata" | "artifacts"> & {
  metadata: Schemas["RunMetadata"];
  artifacts: CreateRunArtifactRequest[];
};

type BackendCreateModelData = Omit<
  Schemas["CreateModelData"],
  "metadata" | "artifacts" | "runs" | "metrics"
> & {
  metadata: JSONRecord;
  artifacts: CreateArtifactRequest[];
  runs: CreateRunRequest[];
  metrics: CreateMetricRequest[];
};

type BackendCreateEntryRequest = {
  entry: Omit<Schemas["CreateEntryData"], "artifacts"> & {
    artifacts: CreateArtifactRequest[];
  };
  model_operations: {
    op: "add";
    data: BackendCreateModelData;
  }[];
};

export type CreateEntryRevisionResult = Schemas["CreateEntryRevisionAttributes"];

export type CreateModelRevisionResult = Schemas["CreateModelRevisionAttributes"];

export type EntryPageData = {
  entry: Entry;
  models: Model[];
  entities: Entity[];
  relations: EntityRelation[];
};

export type ModelPageData = {
  entry: Entry;
  model: ModelDetail;
  entities: Entity[];
  relations: EntityRelation[];
};

export type ApiErrorObject = Schemas["ErrorObject"];

export class ApiRequestError extends Error {
  readonly status: number | null;
  readonly errors: ApiErrorObject[];
  /** The response's Retry-After in seconds (429 and 504 send it); null when absent. */
  readonly retryAfterSeconds: number | null;

  constructor(
    message: string,
    status: number | null = null,
    errors: ApiErrorObject[] = [],
    retryAfterSeconds: number | null = null,
  ) {
    super(message);
    this.name = "ApiRequestError";
    this.status = status;
    this.errors = errors;
    this.retryAfterSeconds = retryAfterSeconds;
  }
}

/** Retry-After as a number of seconds. The HTTP-date form, which the backend
 *  never sends, reads as absent. */
export function retryAfterSeconds(value: string | null | undefined): number | null {
  if (value == null || !/^\d+$/.test(value.trim())) {
    return null;
  }
  return Number.parseInt(value.trim(), 10);
}

/** Reads the JSON:API error document the backend sends with a failed
 *  response; a body that is not one yields a message with the status only. */
async function responseError(response: Response): Promise<ApiRequestError> {
  // Test doubles of Response may come without headers.
  const retryAfter = retryAfterSeconds(response.headers?.get("Retry-After"));
  const errors = await readErrorObjects(response);
  const described = errors
    .map((error) => {
      const text = error.detail ?? error.title ?? error.code;
      if (!text) return null;
      return error.source ? `${text} (${error.source.pointer})` : text;
    })
    .filter((text): text is string => text !== null);
  const message = `Backend responded with ${response.status}`;
  return new ApiRequestError(
    described.length > 0 ? `${message}: ${described.join("; ")}` : message,
    response.status,
    errors,
    retryAfter,
  );
}

async function readErrorObjects(response: Response): Promise<ApiErrorObject[]> {
  let body: unknown;
  try {
    body = await response.json();
  } catch {
    return [];
  }
  const errors = objectRecord(body).errors;
  if (!Array.isArray(errors)) return [];
  return errors.filter(
    (entry): entry is ApiErrorObject =>
      typeof entry === "object" && entry !== null && !Array.isArray(entry),
  );
}

/** A backend that never answered is a gateway timeout to our callers. */
function backendRequestError(error: unknown): ApiRequestError {
  if (error instanceof FetchTimeoutError) {
    return new ApiRequestError(
      `Backend request timed out after ${error.timeoutMs / 1000} s`,
      504,
    );
  }
  return new ApiRequestError(
    error instanceof Error
      ? `Backend request failed: ${error.message}`
      : "Backend request failed",
  );
}

/** One page of a cursor-paged backend list. nextCursor is null on the last page. */
export type ListPage<T> = {
  items: T[];
  nextCursor: string | null;
};

export type ListEntriesOptions = {
  query?: string | null;
  pdbIds?: string[] | null;
  limit?: number | null;
  /** meta.next_cursor of the previous page; omit for the first page. */
  cursor?: string | null;
  /** Also list the entries the PDB removed, which the API leaves out unless a PDB ID names them. */
  includeObsolete?: boolean;
};

export async function listEntries(
  token?: string,
  opts?: ListEntriesOptions,
): Promise<Entry[]> {
  return (await listEntriesPage(token, opts)).items;
}

export async function listEntriesPage(
  token?: string,
  opts?: ListEntriesOptions,
): Promise<ListPage<Entry>> {
  const params = new URLSearchParams();
  const query = opts?.query?.trim();
  if (query) {
    params.set("query", query);
  }
  if (opts?.limit != null) {
    params.set("limit", String(opts.limit));
  }
  if (opts?.cursor) {
    params.set("cursor", opts.cursor);
  }
  for (const pdbId of opts?.pdbIds ?? []) {
    const trimmed = pdbId.trim();
    if (trimmed) {
      params.append("pdb_id", trimmed);
    }
  }
  if (opts?.includeObsolete) {
    params.set(INCLUDE_OBSOLETE_PARAMETER, "true");
  }
  const suffix = params.size > 0 ? `?${params.toString()}` : "";
  const document = await fetchBackend<JSONAPIDataCollectionDocument<Entry>>(
    `/v1/entries${suffix}`,
    token,
  );
  return {
    items: attributesFromCollection(document),
    nextCursor: nextCursorFromCollection(document),
  };
}

export async function listModels(
  token?: string,
  opts?: {
    limit?: number | null;
  },
): Promise<Model[]> {
  const params = new URLSearchParams();
  if (opts?.limit != null) {
    params.set("limit", String(opts.limit));
  }
  const suffix = params.size > 0 ? `?${params.toString()}` : "";
  const document = await fetchBackend<JSONAPIDataCollectionDocument<Model>>(
    `/v1/models${suffix}`,
    token,
  );
  return attributesFromCollection(document);
}

/** One model search result: the model, its entry, its open review flags and,
 *  for a compound search, the matched compounds that need review. */
export type ModelSearchResult = Schemas["ModelSearchAttributes"];
export type ModelSearchTotal = Schemas["ModelSearchTotal"];

/** One page of a model search. total is set on the first page only. */
export type ModelSearchPage = ListPage<ModelSearchResult> & {
  total: ModelSearchTotal | null;
};

/** The page size of the model search on /browse. */
export const MODEL_SEARCH_PAGE_SIZE = 50;

/**
 * Runs a model search: GET /v1/models with the search's own query string, then
 * limit and cursor, as the signed-in reader when a token is given. The models
 * found are the same for everyone; what a reader learns about their review
 * flags is not. Throws ApiRequestError; a 429 or 504 carries
 * retryAfterSeconds.
 */
export async function searchModels(
  criteria: ModelSearchCriteria,
  opts?: { token?: string | null; limit?: number | null; cursor?: string | null; includeObsolete?: boolean },
): Promise<ModelSearchPage> {
  const params = new URLSearchParams(modelSearchQuery(criteria, opts?.includeObsolete));
  params.set("limit", String(opts?.limit ?? MODEL_SEARCH_PAGE_SIZE));
  if (opts?.cursor) {
    params.set("cursor", opts.cursor);
  }
  // Signed in, the API answers as the reader: reviewers and admins get the
  // review flags' issues.
  const document = await fetchBackend<Schemas["ModelSearchCollectionDocument"]>(
    `/v1/models?${params.toString()}`,
    opts?.token ?? undefined,
  );
  return {
    items: document.data.map((item) => item.attributes),
    nextCursor: document.meta?.next_cursor ?? null,
    total: document.meta?.total ?? null,
  };
}

/** A failed model search as the page and the scroll explain it. */
export function searchFailureFromError(error: ApiRequestError): SearchFailure {
  const detail = error.errors
    .map((item) => item.detail ?? item.title)
    .filter((text): text is string => Boolean(text?.trim()))
    .join("; ");
  return {
    status: error.status,
    detail: detail || null,
    retryAfterSeconds: error.retryAfterSeconds,
  };
}

// Entries whose protein sequences a similarity run matched against this
// entry's, best overall score first. Scoring and ordering belong to the
// backend; the frontend only presents them.
export async function listSimilarEntries(
  token: string | undefined,
  entryId: string,
  opts?: {
    limit?: number | null;
    /** meta.next_cursor of the previous page; omit for the first page. */
    cursor?: string | null;
  },
): Promise<ListPage<SimilarEntry>> {
  const params = new URLSearchParams();
  if (opts?.limit != null) {
    params.set("limit", String(opts.limit));
  }
  if (opts?.cursor) {
    params.set("cursor", opts.cursor);
  }

  const suffix = params.size > 0 ? `?${params.toString()}` : "";
  const document = await fetchBackend<JSONAPIDataCollectionDocument<SimilarEntry>>(
    `/v1/entries/${encodeURIComponent(entryId)}/similar-entries${suffix}`,
    token,
  );
  return {
    items: attributesFromCollection(document),
    nextCursor: nextCursorFromCollection(document),
  };
}

export type CreateEntityInput = {
  id: string;
  type: EntityType;
  artifact_type?: ArtifactType;
  level?: EntityLevel | null;
  name: string;
  payload: JSONRecord;
};

export type CreateEntityRelationInput = {
  source_entity_id: string;
  target_entity_id: string;
  relation_type: string;
};

export type CreateModelInput = {
  title: string;
  thumbnail_image_url?: string | null;
  idempotency_key?: string | null;
  entities?: CreateEntityInput[];
  relations?: CreateEntityRelationInput[];
  /** Judgements a file cannot state about itself: what the run was for and
   *  what kind of model came out. Composition is read from the coordinates. */
  metadata?: JSONRecord;
  /** The model file each value was read from, by field pointer
   *  (ValueSources in openapi.yaml). */
  value_sources?: Schemas["ValueSources"];
};

export type CreateEntryInput = EntryProperties & {
  title: string;
  method: string;
  thumbnail_image_url?: string | null;
  entities?: CreateEntityInput[];
  models?: CreateModelInput[];
  polymer_entities?: DepositorPolymerEntity[];
  /** The uploaded file each value was read from, by field pointer. */
  value_sources?: Schemas["ValueSources"];
};

/** Creates a model and immediately places its initial revision in review. */
export async function createModel(
  token: string,
  entryId: string,
  input: CreateModelInput,
): Promise<CreateModelRevisionResult> {
  const document = await sendJSON<JSONAPIDataDocument<CreateModelRevisionResult>>(
    "POST",
    `/v1/entries/${encodeURIComponent(entryId)}/models`,
    token,
    createModelRequestBody(input),
  );
  return attributesFromDocument(document);
}

export type ArtifactExtraction = Schemas["ArtifactExtractionAttributes"];
export type ExtractedValue = Schemas["ExtractedValue"];

/**
 * Reads an uploaded mmCIF on the server before it is saved as an artifact
 * (POST /v1/files/extract). Throws ApiRequestError: 404 when the server has
 * the endpoint turned off, 422 when the object is not an mmCIF of that
 * artifact, 429 or 503 when the server is busy.
 */
export async function extractUploadedFile(
  token: string,
  request: Schemas["ExtractUploadedFileRequest"],
): Promise<ArtifactExtraction> {
  const document = await sendJSON<JSONAPIDataDocument<ArtifactExtraction>>(
    "POST",
    "/v1/files/extract",
    token,
    request,
  );
  return attributesFromDocument(document);
}

/** The body createModel sends. API error pointers address this document. */
export function createModelRequestBody(input: CreateModelInput): {
  model: BackendCreateModelData;
} {
  return { model: createModelData(input) };
}

/** Creates an entry, its initial revision, and independent model revisions. */
export async function createEntry(
  token: string,
  input: CreateEntryInput,
): Promise<CreateEntryRevisionResult> {
  const document = await sendJSON<JSONAPIDataDocument<CreateEntryRevisionResult>>(
    "POST",
    "/v1/entries",
    token,
    createEntryRequestBody(input),
  );
  return attributesFromDocument(document);
}

/** The body createEntry sends. API error pointers address this document. */
export function createEntryRequestBody(
  input: CreateEntryInput,
): BackendCreateEntryRequest {
  return createEntryRequest(input);
}

/** Reads a PDB entry from the archive without storing anything: the values
 *  Dynamic PDB would store for it, each with its RCSB source. */
export async function getArchivePdb(
  token: string,
  pdbId: string,
): Promise<ArchivePdbLookup> {
  const document = await fetchBackend<JSONAPIDataDocument<ArchivePdbLookup>>(
    `/v1/archive/pdb/${encodeURIComponent(pdbId)}`,
    token,
  );
  return attributesFromDocument(document);
}

// --- Revisions of published entries and models -----------------------------

/** A change to an entry's active revision. A key left out keeps the active
 *  value; a key sent as null clears it. */
export type EntryRevisionChange = {
  [Key in keyof Schemas["EntryRevisionChange"]]?:
    | Schemas["EntryRevisionChange"][Key]
    | null;
};

/** A change to a model's active revision. metadata replaces the whole
 *  metadata object, apart from residue_data, which the backend keeps. */
export type ModelRevisionChange = Schemas["ModelRevisionChange"];

/** Proposes a change to a published entry: a new revision in review. */
export async function createEntryRevision(
  token: string,
  entryId: string,
  change: EntryRevisionChange,
): Promise<CreateEntryRevisionResult> {
  const document = await sendJSON<JSONAPIDataDocument<CreateEntryRevisionResult>>(
    "POST",
    `/v1/entries/${encodeURIComponent(entryId)}/revisions`,
    token,
    createEntryRevisionRequestBody(change),
  );
  return attributesFromDocument(document);
}

/** The body createEntryRevision sends. API error pointers address this document. */
export function createEntryRevisionRequestBody(change: EntryRevisionChange): {
  entry: EntryRevisionChange;
} {
  return { entry: change };
}

/** Proposes a change to a published model: a new revision in review. */
export async function createModelRevision(
  token: string,
  entryId: string,
  modelId: string,
  change: ModelRevisionChange,
): Promise<CreateModelRevisionResult> {
  const document = await sendJSON<JSONAPIDataDocument<CreateModelRevisionResult>>(
    "POST",
    `/v1/entries/${encodeURIComponent(entryId)}/models/${encodeURIComponent(
      modelId,
    )}/revisions`,
    token,
    createModelRevisionRequestBody(change),
  );
  return attributesFromDocument(document);
}

/** The body createModelRevision sends. API error pointers address this document. */
export function createModelRevisionRequestBody(change: ModelRevisionChange): {
  model: ModelRevisionChange;
} {
  return { model: change };
}

// --- Review workflow -------------------------------------------------------

export type RevisionState = Schemas["RevisionState"];

export type EntryRevisionSummary = Schemas["EntryRevisionSummaryAttributes"];

export type ModelRevisionSummary = Schemas["ModelRevisionSummaryAttributes"];

export type EntryRevisionGroup = {
  entry: Entry;
  entry_revisions: EntryRevisionSummary[];
  model_revisions: ModelRevisionSummary[];
};

export type RevisionTarget =
  | {
      kind: "entry";
      entry_id: string;
      revision_id: string;
    }
  | {
      kind: "model";
      entry_id: string;
      model_id: string;
      revision_id: string;
    };

/** One row of the queue: always an entry. Everything waiting under it — its own
 *  revision and each of its model revisions — is decided from that row's card,
 *  each on its own. The summaries ride along so opening a row costs only the
 *  revisions it actually shows, not a second pass over the whole queue. */
export type ReviewQueueItem = {
  entry_id: string;
  title: string;
  submitted_at: string;
  entry_revisions: EntryRevisionSummary[];
  model_revisions: ModelRevisionSummary[];
};

/** One page of the review queue or of an author's submissions; nextCursor is
 *  null on the last page. */
export type ReviewQueuePage = ListPage<ReviewQueueItem>;

/** Pages a queue list: `cursor` is the previous page's nextCursor, omitted for
 *  the first page. */
export type ReviewQueuePageOptions = {
  limit?: number;
  cursor?: string | null;
};



export type EntryRevision = EntryRevisionSummary & EntryProperties & {
  thumbnail_image_url: string | null;
  protein_sequences: ProteinSequence[];
  artifacts: Artifact[];
};

export type ModelRevision = ModelRevisionSummary & {
  thumbnail_image_url: string | null;
  primary_artifact_id: string | null;
  metadata: JSONRecord;
  residue_data: ResidueData[];
  metrics: Metric[];
  artifacts: Artifact[];
  modeled_compounds?: ModeledCompounds;
  /** Set on an in-review revision the API will not approve yet: it files a
   *  PDB deposition under another entry (researcher answer of 17 Nov, Q11). */
  grouping_not_approved?: Schemas["GroupingNotApproved"];
};

export type ReviewEntry = EntryRevision;
export type ReviewModel = ModelRevision;

/** One reviewable thing: the revision waiting for a decision, the published one
 *  it replaces (null when there is none), and the address to decide it at. */
export type ReviewPair<T> = {
  target: RevisionTarget;
  active: T | null;
  proposed: T;
};

export type EntryReview = {
  entry_id: string;
  title: string;
  entry: ReviewPair<ReviewEntry> | null;
  models: (ReviewPair<ReviewModel> & { model_id: string })[];
};

/** Soft-deletes an entry, so it leaves the site, search and the API. The
 *  backend allows it only for reviewers, and only where entry deletion is
 *  turned on; it answers 204 with no body. */
export async function deleteEntry(token: string, entryId: string): Promise<void> {
  const baseUrl = getServerApiBaseUrl().replace(/\/+$/, "");
  let response: Response;
  try {
    response = await fetchWithTimeout(
      `${baseUrl}/v1/entries/${encodeURIComponent(entryId)}`,
      {
        method: "DELETE",
        cache: "no-store",
        headers: {
          Accept: jsonApiMediaType,
          Authorization: `Bearer ${token}`,
        },
      },
      backendWriteTimeoutMs,
    );
  } catch (error) {
    throw backendRequestError(error);
  }
  if (!response.ok) {
    throw await responseError(response);
  }
}

export type RevisionDecision = "active" | "rejected";

export async function submitModelRevision(
  token: string,
  userId: string,
  entryId: string,
  modelId: string,
  revisionId: string,
): Promise<void> {
  await sendJSON(
    "PATCH",
    `/v1/users/${encodeURIComponent(userId)}/entries/${encodeURIComponent(
      entryId,
    )}/models/${encodeURIComponent(modelId)}/revisions/${encodeURIComponent(
      revisionId,
    )}`,
    token,
    { state: "in_review" },
  );
}

export async function listReviews(
  token: string,
  opts?: ReviewQueuePageOptions,
): Promise<ReviewQueuePage> {
  const params = queuePageParams("in_review", opts);
  const document = await fetchBackend<JSONAPIDataCollectionDocument<EntryRevisionGroup>>(
    `/v1/entries/revisions?${params.toString()}`,
    token,
  );
  return queuePageFromDocument(document);
}

export async function getEntryReview(
  token: string,
  item: ReviewQueueItem,
): Promise<EntryReview> {
  return buildEntryReview(reviewerReaders(token), item);
}

/** Finds one entry's row without knowing which page it is on. Only the preview
 *  pages need this: they are opened by URL, with no queue in hand. */
export async function findReviewItem(
  token: string,
  entryId: string,
): Promise<ReviewQueueItem | null> {
  return findQueueItem(entryId, (cursor) =>
    listReviews(token, { limit: REVIEW_PAGE_SIZE, cursor }),
  );
}

type RevisionReaders = {
  entry: (entryId: string, revisionId: string) => Promise<EntryRevision>;
  model: (
    entryId: string,
    modelId: string,
    revisionId: string,
  ) => Promise<ModelRevision>;
};

function reviewerReaders(token: string): RevisionReaders {
  return {
    entry: (entryId, revisionId) => getEntryRevision(token, entryId, revisionId),
    model: (entryId, modelId, revisionId) =>
      getModelRevision(token, entryId, modelId, revisionId),
  };
}

/** An author reads their own revisions through the user-scoped routes; the
 *  reviewer ones are refused to anyone without review access. */
function authorReaders(token: string, userId: string): RevisionReaders {
  return {
    entry: async (entryId, revisionId) =>
      attributesFromDocument(
        await fetchBackend<JSONAPIDataDocument<EntryRevision>>(
        `/v1/users/${encodeURIComponent(userId)}/entries/${encodeURIComponent(
          entryId,
        )}/revisions/${encodeURIComponent(revisionId)}`,
        token,
      ),
      ),
    model: async (entryId, modelId, revisionId) =>
      attributesFromDocument(
        await fetchBackend<JSONAPIDataDocument<ModelRevision>>(
        `/v1/users/${encodeURIComponent(userId)}/entries/${encodeURIComponent(
          entryId,
        )}/models/${encodeURIComponent(modelId)}/revisions/${encodeURIComponent(
          revisionId,
        )}`,
        token,
      ),
      ),
  };
}

/** An author's own revision, read through the user-scoped route. The reviewer
 *  routes refuse everyone without review access, so a preview opened by the
 *  person who submitted it has to come through here. */
export async function getUserEntryRevision(
  token: string,
  userId: string,
  entryId: string,
  revisionId: string,
): Promise<EntryRevision> {
  return authorReaders(token, userId).entry(entryId, revisionId);
}

export async function getUserModelRevision(
  token: string,
  userId: string,
  entryId: string,
  modelId: string,
  revisionId: string,
): Promise<ModelRevision> {
  return authorReaders(token, userId).model(entryId, modelId, revisionId);
}

async function buildEntryReview(
  readers: RevisionReaders,
  item: ReviewQueueItem,
): Promise<EntryReview> {
  const [entry, models] = await Promise.all([
    item.entry_revisions.length > 0
      ? entryPair(readers, item.entry_id, item.entry_revisions[0])
      : null,
    Promise.all(
      item.model_revisions.map((revision) => modelPair(readers, revision)),
    ),
  ]);
  return { entry_id: item.entry_id, title: item.title, entry, models };
}

async function entryPair(
  readers: RevisionReaders,
  entryId: string,
  summary: EntryRevisionSummary,
): Promise<ReviewPair<EntryRevision>> {
  const proposed = await readers.entry(entryId, summary.id);
  const active = proposed.parent_revision_id
    ? await readers.entry(entryId, proposed.parent_revision_id)
    : null;
  return {
    target: { kind: "entry", entry_id: entryId, revision_id: summary.id },
    active,
    proposed,
  };
}

async function modelPair(
  readers: RevisionReaders,
  summary: ModelRevisionSummary,
): Promise<ReviewPair<ModelRevision> & { model_id: string }> {
  const proposed = await readers.model(
    summary.entry_id,
    summary.model_id,
    summary.id,
  );
  const active = proposed.parent_revision_id
    ? await readers.model(
        summary.entry_id,
        summary.model_id,
        proposed.parent_revision_id,
      )
    : null;
  return {
    model_id: summary.model_id,
    target: {
      kind: "model",
      entry_id: summary.entry_id,
      model_id: summary.model_id,
      revision_id: summary.id,
    },
    active,
    proposed,
  };
}

/** The author's own submissions in one state, grouped by entry exactly like the
 *  admin queue so both screens can render from the same shape. */
export async function listUserSubmissions(
  token: string,
  userId: string,
  state: RevisionState,
  opts?: ReviewQueuePageOptions,
): Promise<ReviewQueuePage> {
  const params = queuePageParams(state, opts);
  const document = await fetchBackend<JSONAPIDataCollectionDocument<EntryRevisionGroup>>(
    `/v1/users/${encodeURIComponent(userId)}/entries/revisions?${params.toString()}`,
    token,
  );
  return queuePageFromDocument(document);
}

export async function getUserSubmission(
  token: string,
  userId: string,
  item: ReviewQueueItem,
): Promise<EntryReview> {
  return buildEntryReview(authorReaders(token, userId), item);
}

export async function findUserSubmissionItem(
  token: string,
  userId: string,
  state: RevisionState,
  entryId: string,
): Promise<ReviewQueueItem | null> {
  return findQueueItem(entryId, (cursor) =>
    listUserSubmissions(token, userId, state, { limit: REVIEW_PAGE_SIZE, cursor }),
  );
}

function queuePageParams(
  state: RevisionState,
  opts: ReviewQueuePageOptions | undefined,
): URLSearchParams {
  const params = new URLSearchParams({
    state,
    limit: String(opts?.limit ?? REVIEW_PAGE_SIZE),
  });
  if (opts?.cursor) {
    params.set("cursor", opts.cursor);
  }
  return params;
}

// The backend orders groups by their newest revision first and pages in that
// order, so the rows are left exactly as they arrive: re-sorting here would
// tear page boundaries apart.
function queuePageFromDocument(
  document: JSONAPIDataCollectionDocument<EntryRevisionGroup>,
): ReviewQueuePage {
  return {
    items: attributesFromCollection(document).map(queueItemFromGroup),
    nextCursor: nextCursorFromCollection(document),
  };
}

/** Walks a queue's pages in order until the entry's row or the last page turns up. */
async function findQueueItem(
  entryId: string,
  listPage: (cursor: string | null) => Promise<ReviewQueuePage>,
): Promise<ReviewQueueItem | null> {
  let cursor: string | null = null;
  do {
    const page: ReviewQueuePage = await listPage(cursor);
    const found = page.items.find((item) => item.entry_id === entryId);
    if (found) {
      return found;
    }
    cursor = page.nextCursor;
  } while (cursor !== null);
  return null;
}

function queueItemFromGroup(group: EntryRevisionGroup): ReviewQueueItem {
  return {
    entry_id: group.entry.id,
    title: formatEntryLabel(group.entry),
    submitted_at: earliest([
      ...group.entry_revisions.map((revision) => revision.updated_at),
      ...group.model_revisions.map((revision) => revision.updated_at),
    ]),
    entry_revisions: group.entry_revisions,
    model_revisions: group.model_revisions,
  };
}

function earliest(values: string[]): string {
  return values.reduce(
    (soonest, value) => (value < soonest ? value : soonest),
    values[0] ?? "",
  );
}

export async function decideEntryReview(
  token: string,
  target: RevisionTarget,
  state: RevisionDecision,
): Promise<void> {
  const path =
    target.kind === "entry"
      ? `/v1/entries/${encodeURIComponent(
          target.entry_id,
        )}/revisions/${encodeURIComponent(target.revision_id)}`
      : `/v1/entries/${encodeURIComponent(
          target.entry_id,
        )}/models/${encodeURIComponent(
          target.model_id,
        )}/revisions/${encodeURIComponent(target.revision_id)}`;
  await sendJSON(
    "PATCH",
    path,
    token,
    { state },
  );
}

export async function listUserEntryRevisionGroups(
  token: string,
  userId: string,
  state: RevisionState,
): Promise<EntryRevisionGroup[]> {
  const document = await fetchBackend<JSONAPIDataCollectionDocument<EntryRevisionGroup>>(
    `/v1/users/${encodeURIComponent(
      userId,
    )}/entries/revisions?state=${encodeURIComponent(state)}`,
    token,
  );
  return attributesFromCollection(document);
}

export async function getEntryRevision(
  token: string,
  entryId: string,
  revisionId: string,
): Promise<EntryRevision> {
  const document = await fetchBackend<JSONAPIDataDocument<EntryRevision>>(
    `/v1/entries/${encodeURIComponent(entryId)}/revisions/${encodeURIComponent(revisionId)}`,
    token,
  );
  return attributesFromDocument(document);
}

export async function getModelRevision(
  token: string,
  entryId: string,
  modelId: string,
  revisionId: string,
): Promise<ModelRevision> {
  const document = await fetchBackend<JSONAPIDataDocument<ModelRevision>>(
    `/v1/entries/${encodeURIComponent(entryId)}/models/${encodeURIComponent(
      modelId,
    )}/revisions/${encodeURIComponent(revisionId)}`,
    token,
  );
  return attributesFromDocument(document);
}


/**
 * POSTs a JSON:API body to a backend path, as the signed-in reader when a token
 * is given, and returns the response document. Throws ApiRequestError.
 */
export function postBackendJSON<T>(path: string, input: unknown, token?: string): Promise<T> {
  return sendJSON<T>("POST", path, token, input);
}

/** GETs a backend path, as the signed-in reader when a token is given. Throws ApiRequestError. */
export function getBackendJSON<T>(path: string, token?: string): Promise<T> {
  return fetchBackend<T>(path, token);
}

async function sendJSON<T>(
  method: string,
  path: string,
  token: string | undefined,
  input: unknown,
): Promise<T> {
  const baseUrl = getServerApiBaseUrl().replace(/\/+$/, "");
  const headers: Record<string, string> = {
    Accept: jsonApiMediaType,
    "Content-Type": jsonApiMediaType,
  };
  if (token) {
    headers.Authorization = `Bearer ${token}`;
  }
  let response: Response;
  try {
    response = await fetchWithTimeout(
      `${baseUrl}${path}`,
      {
        method,
        cache: "no-store",
        headers,
        body: JSON.stringify(input),
      },
      backendWriteTimeoutMs,
    );
  } catch (error) {
    throw backendRequestError(error);
  }
  if (!response.ok) {
    throw await responseError(response);
  }
  return (await response.json()) as T;
}

/** Fetches a single entry without its models or artifacts. Cheap enough to
 *  call per row when a list only needs entry titles. */
export async function getEntry(
  token: string | undefined,
  entryId: string,
): Promise<Entry> {
  const document = await fetchBackend<EntryDocument>(
    `/v1/entries/${encodeURIComponent(entryId)}`,
    token,
  );
  return entryFromDocument(document);
}

/** An entry's models, from their active revisions, every page. */
export async function listEntryModels(entryId: string, token?: string): Promise<Model[]> {
  const pages = await fetchAllPages<JSONAPIDataCollectionDocument<Model>>(
    `/v1/entries/${encodeURIComponent(entryId)}/models`,
    token,
  );
  return pages.flatMap((page) => attributesFromCollection(page));
}

export async function getEntryPageData(
  token: string | undefined,
  entryId: string,
): Promise<EntryPageData> {
  const encodedEntryId = encodeURIComponent(entryId);
  const [entry, modelPages, entryArtifactPages] = await Promise.all([
    getEntry(token, entryId),
    fetchAllPages<JSONAPIDataCollectionDocument<Model>>(
      `/v1/entries/${encodedEntryId}/models`,
      token,
    ),
    fetchAllPages<JSONAPIDataCollectionDocument<Artifact>>(
      `/v1/entries/${encodedEntryId}/artifacts`,
      token,
    ),
  ]);
  const models = modelPages.flatMap((page) => attributesFromCollection(page));
  const entryArtifacts = entryArtifactPages.flatMap((page) =>
    attributesFromCollection(page),
  );
  const modelGraphs = await mapWithConcurrency(
    models,
    MODEL_GRAPH_FETCH_CONCURRENCY,
    (model) => fetchModelGraph(token, entry.id, model),
  );

  return {
    entry,
    models,
    entities: [
      ...entryArtifacts.map((artifact) =>
        entityFromArtifact(entry.id, null, artifact),
      ),
      ...modelGraphs.flatMap((graph) => graph.entities),
    ],
    relations: modelGraphs.flatMap((graph) => graph.relations),
  };
}

export async function getModel(
  token: string | undefined,
  entryId: string,
  modelId: string,
): Promise<ModelDetail> {
  const document = await fetchBackend<JSONAPIDataDocument<ModelDetail>>(
    `/v1/entries/${encodeURIComponent(entryId)}/models/${encodeURIComponent(modelId)}`,
    token,
  );
  return attributesFromDocument(document);
}

export async function getModelPageData(
  token: string | undefined,
  entryId: string,
  modelId: string,
): Promise<ModelPageData> {
  const [entry, model] = await Promise.all([
    getEntry(token, entryId),
    getModel(token, entryId, modelId),
  ]);
  const graph = await fetchModelGraph(token, entry.id, model);

  return {
    entry,
    model,
    entities: graph.entities,
    relations: graph.relations,
  };
}

export type EntryGraph = {
  entities: Entity[];
  relations: EntityRelation[];
};

export async function getEntryGraph(
  token: string | undefined,
  entryId: string,
): Promise<EntryGraph> {
  const data = await getEntryPageData(token, entryId);
  return { entities: data.entities, relations: data.relations };
}

function attributesFromDocument<T>(document: JSONAPIDataDocument<T>): T {
  return document.data.attributes;
}

function attributesFromCollection<T>(
  document: JSONAPIDataCollectionDocument<T>,
): T[] {
  return document.data.map((item) => item.attributes);
}

function nextCursorFromCollection<T>(
  document: JSONAPIDataCollectionDocument<T>,
): string | null {
  const nextCursor = document.meta?.next_cursor;
  return typeof nextCursor === "string" && nextCursor !== "" ? nextCursor : null;
}

// The backend repeats a model's runs and relations on every page, so they are
// read from the first page only.
function modelArtifactListFromPages(
  pages: ModelArtifactCollectionDocument[],
): ModelArtifactListResponse {
  const [firstPage] = pages;
  return {
    items: pages.flatMap((page) => attributesFromCollection(page)),
    runs: firstPage?.meta.runs ?? [],
    relations: firstPage?.meta.relations ?? [],
  };
}

function entryFromDocument(document: EntryDocument): Entry {
  const data = document.data;
  const attributes = data.attributes;
  const sequencesById = new Map(
    (document.included ?? [])
      .filter((included) => included.type === "protein_sequences")
      .map((included) => [included.id, included]),
  );
  const proteinSequences = data.relationships.protein_sequences.data
    .map((identifier) => sequencesById.get(identifier.id))
    .filter((sequence): sequence is EntryProteinSequenceData => sequence != null)
    .map((sequence) => ({
      id: sequence.id,
      source_artifact_id: sequence.relationships.source_artifact.data.id,
      record_index: sequence.attributes.record_index,
      header: sequence.attributes.header,
      sequence: sequence.attributes.sequence,
      created_at: sequence.attributes.created_at,
    }));

  return {
    id: data.id,
    created_by: data.relationships.created_by.data.id,
    title: attributes.title,
    thumbnail_image_url: attributes.thumbnail_image_url,
    ...definedEntryProperties(attributes),
    protein_sequences: proteinSequences,
    polymer_entities: attributes.polymer_entities ?? [],
    depositor_polymer_entities: attributes.depositor_polymer_entities ?? [],
    field_sources: attributes.field_sources ?? null,
    ...(attributes.archive_status ? { archive_status: attributes.archive_status } : {}),
    published_at: attributes.published_at,
    created_at: attributes.created_at,
    updated_at: attributes.updated_at,
  };
}

function definedEntryProperties(properties: EntryProperties): EntryProperties {
  return {
    ...(properties.external_refs !== undefined
      ? { external_refs: properties.external_refs }
      : {}),
    ...(properties.details !== undefined ? { details: properties.details } : {}),
    ...(properties.resolution !== undefined
      ? { resolution: properties.resolution }
      : {}),
    ...(properties.method !== undefined ? { method: properties.method } : {}),
    ...(properties.space_group !== undefined
      ? { space_group: properties.space_group }
      : {}),
    ...(properties.crystallography !== undefined
      ? { crystallography: properties.crystallography }
      : {}),
    ...(properties.ligands !== undefined ? { ligands: properties.ligands } : {}),
    ...(properties.cofactors !== undefined
      ? { cofactors: properties.cofactors }
      : {}),
    ...(properties.related_datasets !== undefined
      ? { related_datasets: properties.related_datasets }
      : {}),
  };
}

async function fetchModelGraph(
  token: string | undefined,
  entryId: string,
  model: Model,
): Promise<EntryGraph> {
  const pages = await fetchAllPages<ModelArtifactCollectionDocument>(
    `/v1/entries/${encodeURIComponent(entryId)}/models/${encodeURIComponent(
      model.id,
    )}/artifacts`,
    token,
  );
  return modelGraphFromBackend(entryId, model, modelArtifactListFromPages(pages));
}

function createEntryRequest(input: CreateEntryInput): BackendCreateEntryRequest {
  const entities = input.entities ?? [];
  return {
    entry: {
      title: input.title,
      thumbnail_image_url: input.thumbnail_image_url,
      external_refs: input.external_refs,
      details: input.details,
      resolution: input.resolution,
      method: input.method,
      space_group: input.space_group,
      crystallography: input.crystallography,
      ligands: input.ligands,
      cofactors: input.cofactors,
      related_datasets: input.related_datasets,
      polymer_entities: input.polymer_entities,
      artifacts: entities.filter(isArtifactEntity).map(createArtifactRequest),
      value_sources: input.value_sources,
    },
    model_operations: (input.models ?? []).map((model) => ({
      op: "add" as const,
      data: createModelData(model),
    })),
  };
}

function createModelData(input: CreateModelInput): BackendCreateModelData {
  const entities = input.entities ?? [];
  const relations = input.relations ?? [];
  const artifacts = entities.filter(isArtifactEntity).map(createArtifactRequest);
  const primaryModelEntity =
    entities.find((entity) => entity.type === "model") ?? null;
  const metadata = mergeModelMetadata(
    modelMetadataFromEntity(primaryModelEntity),
    input.metadata ?? {},
  );
  // A file's altloc letters or models only make members of an ensemble, which
  // the depositor says it is.
  if (metadata.model_type !== "Ensemble") {
    delete metadata.member_count;
  }

  return {
    title: input.title,
    thumbnail_image_url: input.thumbnail_image_url,
    idempotency_key:
      stringOrNull(input.idempotency_key) ??
      modelRevisionIdempotencyKey(artifacts, primaryModelEntity?.id ?? null),
    metadata,
    primary_artifact_id: primaryModelEntity?.id ?? null,
    artifacts,
    runs: entities
      .filter((entity) => entity.type === "program")
      .map((entity) => createRunRequest(entity, relations)),
    metrics: entities
      .filter((entity) => entity.type === "metrics")
      .flatMap(createMetricRequests),
    value_sources: input.value_sources,
  };
}

function createArtifactRequest(entity: CreateEntityInput): CreateArtifactRequest {
  const payload = objectRecord(entity.payload);
  const metadata = objectRecord(payload.metadata);
  return {
    id: entity.id,
    name: entity.name,
    level: entity.level ?? "L0",
    type: artifactTypeFromEntity(entity),
    uri: stringOrNull(payload.file_url),
    // The API takes a checksum and a format only in lowercase. A browser
    // checksum already is; one copied from Ext may not be.
    sha256: stringOrNull(payload.sha256)?.toLowerCase() ?? null,
    format: artifactFormat(entity),
    size_bytes: numberOrNull(payload.size),
    metadata: artifactMetadataRequest(metadata),
  };
}

// The backend accepts only these top-level artifact metadata keys
// (ArtifactMetadata in backend/api/openapi.yaml) and rejects any other.
const declaredArtifactMetadataKeys = new Set([
  "records",
  "_dynamic_pdb_source",
  "extensions",
]);

// Counts and fractions read out of a coordinate file that describe the model.
const modelCompositionKeys = [
  "atom_count",
  "modeled_residues",
  "unique_protein_chains",
  "altloc_fraction",
  "member_count",
  "unmodeled_fraction",
] as const;

// Facts the form reads out of a coordinate file and parks on its artifact.
// The model facts are sent on the model's metadata (modelMetadataFromEntity)
// and the entry facts have entry fields of their own, so the artifact does
// not carry either.
const parsedStructureFactKeys = new Set<string>([
  "details",
  ...modelCompositionKeys,
  "ligands",
  "cofactors",
  "method",
  "resolution",
  "space_group",
]);

// The backend reserves keys starting with "__" at every depth of metadata.
const reservedMetadataKeyPrefix = "__";

// artifactMetadataRequest fits artifact metadata to the keys the backend
// declares. An Ext file's own metadata is kept under extensions.ext_metadata.
// For other files the parsed structure facts are dropped and any other key
// moves under extensions. Artifacts already stored with the old flat keys
// come back through the same path when a revision re-sends them.
function artifactMetadataRequest(metadata: JSONRecord): JSONRecord {
  const fromExt = metadata._dynamic_pdb_source !== undefined;
  const request: JSONRecord = {};
  const undeclared: JSONRecord = {};
  for (const [key, value] of Object.entries(metadata)) {
    if (declaredArtifactMetadataKeys.has(key)) {
      request[key] = value;
    } else if (!fromExt && parsedStructureFactKeys.has(key)) {
      continue;
    } else if (!key.startsWith(reservedMetadataKeyPrefix)) {
      undeclared[key] = withoutReservedKeys(value);
    }
  }
  if (Object.keys(undeclared).length === 0) {
    return request;
  }
  const extensions = objectRecord(request.extensions);
  request.extensions = fromExt
    ? { ...extensions, ext_metadata: undeclared }
    : { ...undeclared, ...extensions };
  return request;
}

function withoutReservedKeys(value: unknown): unknown {
  if (Array.isArray(value)) {
    return value.map(withoutReservedKeys);
  }
  if (typeof value !== "object" || value === null) {
    return value;
  }
  return Object.fromEntries(
    Object.entries(value)
      .filter(([key]) => !key.startsWith(reservedMetadataKeyPrefix))
      .map(([key, item]) => [key, withoutReservedKeys(item)]),
  );
}

function modelRevisionIdempotencyKey(
  artifacts: CreateArtifactRequest[],
  primaryArtifactId: string | null,
): string | null {
  const primary = artifacts.find((artifact) => artifact.id === primaryArtifactId);
  return (
    idempotencyKeyFromSHA256(primary?.sha256) ??
    idempotencyKeyFromSHA256(
      artifacts.find((artifact) => stringOrNull(artifact.sha256))?.sha256,
    )
  );
}

function idempotencyKeyFromSHA256(sha256: string | null | undefined): string | null {
  const trimmed = stringOrNull(sha256)?.toLowerCase();
  return trimmed ?? null;
}

function createRunRequest(
  entity: CreateEntityInput,
  relations: CreateEntityRelationInput[],
): CreateRunRequest {
  const payload = objectRecord(entity.payload);
  const name = stringOrNull(payload.name) ?? entity.name;
  const description = stringOrNull(payload.description);
  // The schema (v0.3.0) gives a run no description field, so the form's text goes
  // under extensions; runDescription reads it back.
  const metadata: Schemas["RunMetadata"] = description
    ? { extensions: { description } }
    : {};
  const artifacts: CreateRunArtifactRequest[] = [];
  for (const relation of relations) {
    if (relation.target_entity_id !== entity.id) {
      continue;
    }
    if (relation.relation_type === "input_to") {
      artifacts.push({
        artifact_id: relation.source_entity_id,
        direction: "input",
        position: null,
      });
    }
    if (relation.relation_type === "output_of") {
      artifacts.push({
        artifact_id: relation.source_entity_id,
        direction: "output",
        position: null,
      });
    }
  }

  return {
    id: entity.id,
    name,
    software_name: name,
    software_version: stringOrNull(payload.version),
    command: stringOrNull(payload.command),
    parameters: objectRecord(payload.parameters),
    metadata,
    started_at: null,
    finished_at: null,
    artifacts,
  };
}

const metricKeys: Record<MetricKey, true> = {
  r_work: true,
  r_free: true,
  cc: true,
  rscc: true,
  clashscore: true,
  ramachandran_outliers: true,
  side_chain_outliers: true,
  molprobity_score: true,
  wilson_b: true,
  rmsf: true,
};

function isMetricKey(key: string): key is MetricKey {
  return Object.hasOwn(metricKeys, key);
}

/** One request per score. The set's software and run, when named, go on every
 *  score: one program computed the whole set. Unnamed ones are left out, not sent as null. */
function createMetricRequests(entity: CreateEntityInput): CreateMetricRequest[] {
  const { software_name, software_version, run_id, ...scores } = entity.payload;
  const softwareName = stringOrNull(software_name);
  const softwareVersion = stringOrNull(software_version);
  const runId = stringOrNull(run_id);
  const software = {
    ...(softwareName !== null ? { software_name: softwareName } : {}),
    ...(softwareVersion !== null ? { software_version: softwareVersion } : {}),
    ...(runId !== null ? { run_id: runId } : {}),
  };
  return Object.entries(scores).flatMap(([key, value]) => {
    if (typeof value !== "number" || !Number.isFinite(value)) {
      return [];
    }
    if (!isMetricKey(key)) {
      throw new Error(`unknown metric key: ${key}`);
    }
    return [{ id: stableUUID(`${entity.id}:${key}`), key, value, ...software }];
  });
}

/** A model revision as the same entity graph the published model page walks, so
 *  a preview gets the real Data levels and Evaluations tiles instead of a
 *  hand-rolled stand-in. A revision carries no runs, so program nodes and their
 *  edges are absent — nothing that needs levels or metrics depends on them. */
export function modelRevisionGraph(revision: ModelRevision): EntryGraph {
  const model = modelFromRevision(revision);
  const entities = revision.artifacts.map((artifact) =>
    entityFromArtifact(revision.entry_id, revision.model_id, artifact, model),
  );
  const relations: EntityRelation[] = [];

  const metricsEntity = entityFromMetrics(revision.entry_id, model);
  if (metricsEntity) {
    entities.push(metricsEntity);
    if (model.primary_artifact_id) {
      relations.push({
        id: stableUUID(
          `${metricsEntity.id}:${model.primary_artifact_id}:metrics_for`,
        ),
        source_entity_id: metricsEntity.id,
        target_entity_id: model.primary_artifact_id,
        relation_type: "metrics_for",
        created_at: model.created_at,
        updated_at: model.updated_at,
      });
    }
  }

  return { entities, relations };
}

/** The published-model shape of a revision: same content, addressed by model id
 *  rather than revision id, which is what the view helpers expect. */
export function modelFromRevision(revision: ModelRevision): Model {
  return {
    id: revision.model_id,
    entry_id: revision.entry_id,
    created_by: revision.created_by,
    title: revision.title,
    thumbnail_image_url: revision.thumbnail_image_url,
    metadata: revision.metadata,
    residue_data: revision.residue_data,
    primary_artifact_id: revision.primary_artifact_id,
    metrics: revision.metrics,
    published_at: revision.published_at,
    created_at: revision.created_at,
    updated_at: revision.updated_at,
  };
}

function modelGraphFromBackend(
  entryId: string,
  model: Model,
  response: ModelArtifactListResponse,
): EntryGraph {
  const entities = [
    ...response.items.map((artifact) =>
      entityFromArtifact(entryId, model.id, artifact, model),
    ),
    ...response.runs.map((run) => entityFromRun(entryId, model.id, run)),
  ];
  const relations = response.relations.map((relation) =>
    entityRelationFromRunArtifact(relation, model),
  );

  const metricsEntity = entityFromMetrics(entryId, model);
  if (metricsEntity) {
    entities.push(metricsEntity);
    if (model.primary_artifact_id) {
      relations.push({
        id: stableUUID(
          `${metricsEntity.id}:${model.primary_artifact_id}:metrics_for`,
        ),
        source_entity_id: metricsEntity.id,
        target_entity_id: model.primary_artifact_id,
        relation_type: "metrics_for",
        created_at: model.created_at,
        updated_at: model.updated_at,
      });
    }
  }

  return { entities, relations };
}

function entityFromArtifact(
  entryId: string,
  modelId: string | null,
  artifact: Artifact,
  model?: Model,
): Entity {
  const entityType = artifactEntityType(artifact, model);
  // Level, format, size and checksum are all facts of the artifact, and the
  // file table prints each of them in its own column. Format used to be copied
  // for data artifacts only, so a model arrived without one, and the checksum
  // was dropped here entirely — stored by the backend, never shown.
  const payload: JSONRecord = {
    ...(artifact.uri ? { file_url: artifact.uri } : {}),
    ...(artifact.size_bytes != null ? { size: artifact.size_bytes } : {}),
    ...(artifact.format ? { type: artifact.format } : {}),
    ...(artifact.sha256 ? { sha256: artifact.sha256 } : {}),
    ...(Object.keys(artifact.metadata ?? {}).length > 0
      ? { metadata: artifact.metadata }
      : {}),
  };
  if (entityType === "model") {
    const metadata = objectRecord(model?.metadata);
    const authors = stringArray(metadata.authors);
    if (authors.length > 0) {
      payload.authors = authors;
    }
  }

  return {
    id: artifact.id,
    entry_id: entryId,
    model_id: modelId,
    type: entityType,
    level: artifact.level,
    name: artifact.name,
    payload: payload as EntityPayload,
    created_at: artifact.created_at,
    updated_at: artifact.created_at,
  };
}

function entityFromRun(entryId: string, modelId: string, run: Run): Entity {
  const description = runDescription(run.metadata);
  return {
    id: run.id,
    entry_id: entryId,
    model_id: modelId,
    type: "program",
    level: null,
    name: run.name,
    payload: {
      name: run.software_name ?? run.name,
      version: run.software_version ?? "",
      description,
    },
    created_at: run.created_at,
    updated_at: run.updated_at,
  };
}

function entityFromMetrics(entryId: string, model: Model): Entity | null {
  const metrics = model.metrics ?? [];
  if (metrics.length === 0) {
    return null;
  }
  const payload: MetricsPayload = {};
  for (const metric of metrics) {
    if (typeof metric.value === "number" && Number.isFinite(metric.value)) {
      payload[metric.key] = metric.value;
    }
  }
  if (Object.keys(payload).length === 0) {
    return null;
  }
  return {
    id: stableUUID(`${model.id}:metrics`),
    entry_id: entryId,
    model_id: model.id,
    type: "metrics",
    level: "L3",
    name: "Metrics",
    payload,
    created_at: metrics[0]?.created_at ?? model.created_at,
    updated_at: metrics.at(-1)?.created_at ?? model.updated_at,
  };
}

/** A run's description: under metadata.extensions since the forms met Schema
 *  v0.2.0, directly under metadata on runs stored before that. */
function runDescription(metadata: JSONRecord | undefined): string {
  return (
    stringOrNull(objectRecord(metadata?.extensions).description) ??
    stringOrNull(metadata?.description) ??
    ""
  );
}

function entityRelationFromRunArtifact(
  link: RunArtifact,
  model: Model,
): EntityRelation {
  const relationType = link.direction === "output" ? "output_of" : "input_to";
  return {
    id: stableUUID(`${link.artifact_id}:${link.run_id}:${relationType}`),
    source_entity_id: link.artifact_id,
    target_entity_id: link.run_id,
    relation_type: relationType,
    created_at: model.created_at,
    updated_at: model.updated_at,
  };
}

function artifactEntityType(artifact: Artifact, model?: Model): EntityType {
  if (model?.primary_artifact_id === artifact.id || artifact.type === "model") {
    return "model";
  }
  return "data";
}

function isArtifactEntity(entity: CreateEntityInput): boolean {
  return entity.type === "data" || entity.type === "model";
}

function artifactFormat(entity: CreateEntityInput): string | null {
  const payload = objectRecord(entity.payload);
  const explicit = stringOrNull(payload.type);
  if (explicit) {
    return explicit.toLowerCase();
  }
  return formatFromNameOrURL(entity.name, stringOrNull(payload.file_url));
}

function artifactTypeFromEntity(entity: CreateEntityInput): ArtifactType {
  if (entity.artifact_type) {
    return entity.artifact_type;
  }
  if (entity.type === "model") {
    return "model";
  }
  return artifactFormat(entity) === "fasta" ? "fasta" : "other";
}

// mergeModelMetadata lets the model's own metadata win over what was read from
// the file, except for `extensions`, an open object: its keys are merged so the
// compound review flags read from the coordinates survive next to extensions the
// form sets.
// A key the form sets to undefined overrides the file's value with "not
// known", and is then left out of the request like any undefined value.
function mergeModelMetadata(fromFile: JSONRecord, own: JSONRecord): JSONRecord {
  const merged: JSONRecord = { ...fromFile, ...own };
  const extensions = Object.fromEntries(
    Object.entries({
      ...objectRecord(fromFile.extensions),
      ...objectRecord(own.extensions),
    }).filter(([, value]) => value !== undefined),
  );
  if (Object.keys(extensions).length > 0) {
    merged.extensions = extensions;
  } else {
    delete merged.extensions;
  }
  return merged;
}

function modelMetadataFromEntity(entity: CreateEntityInput | null): JSONRecord {
  if (!entity) {
    return {};
  }
  const payload = objectRecord(entity.payload);
  const metadata: JSONRecord = {};
  const authors = stringArray(payload.authors);
  if (authors.length > 0) {
    metadata.authors = authors;
  }

  // Composition was read out of the coordinates and parked on the artifact.
  // The pages show it as a property of the model, so it is copied across
  // rather than left where only a file preview would find it.
  const parsed = objectRecord(payload.metadata);
  const details = stringOrNull(parsed.details);
  if (details) {
    metadata.details = details;
  }
  for (const key of modelCompositionKeys) {
    const value = numberOrNull(parsed[key]);
    if (value !== null) {
      metadata[key] = value;
    }
  }
  const ligands = stringArray(parsed.ligands);
  if (ligands.length > 0) {
    metadata.ligands = ligands;
  }
  const cofactors = stringArray(parsed.cofactors);
  if (cofactors.length > 0) {
    metadata.cofactors = cofactors;
  }
  // Compounds the preview kept but is unsure about travel on the model's open
  // `extensions` object, where the CLI puts them: the model schema has no field
  // for them.
  const compoundReview = compoundReviewItems(objectRecord(parsed.extensions).compound_review);
  if (compoundReview.length > 0) {
    metadata.extensions = { compound_review: compoundReview };
  }

  return metadata;
}

function compoundReviewItems(value: unknown): JSONRecord[] {
  if (!Array.isArray(value)) {
    return [];
  }
  return value.flatMap((item) => {
    const record = objectRecord(item);
    const list = stringOrNull(record.list);
    const id = stringOrNull(record.id);
    const reason = stringOrNull(record.reason);
    return list && id && reason ? [{ list, id, reason }] : [];
  });
}

function objectRecord(value: unknown): JSONRecord {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as JSONRecord)
    : {};
}

function stringOrNull(value: unknown): string | null {
  return typeof value === "string" && value.trim() !== ""
    ? value.trim()
    : null;
}

function numberOrNull(value: unknown): number | null {
  return typeof value === "number" && Number.isFinite(value) ? value : null;
}

function stringArray(value: unknown): string[] {
  return Array.isArray(value)
    ? value
        .filter((item): item is string => typeof item === "string")
        .map((item) => item.trim())
        .filter(Boolean)
    : [];
}

function formatFromNameOrURL(name: string, url: string | null): string | null {
  const value = (url ?? name).split("?")[0]?.toLowerCase() ?? "";
  if (value.endsWith(".pdb")) {
    return "pdb";
  }
  if (value.endsWith(".cif") || value.endsWith(".mmcif")) {
    return "mmcif";
  }
  if (value.endsWith(".mtz")) {
    return "mtz";
  }
  if (value.endsWith(".ccp4") || value.endsWith(".map")) {
    return "ccp4";
  }
  if (
    value.endsWith(".fasta") ||
    value.endsWith(".fa") ||
    value.endsWith(".faa")
  ) {
    return "fasta";
  }
  return null;
}

function stableUUID(value: string): string {
  const bytes = Buffer.from(createHash("sha1").update(value).digest("hex"), "hex");
  bytes[6] = (bytes[6] & 0x0f) | 0x50;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;
  const hex = bytes.subarray(0, 16).toString("hex");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(
    12,
    16,
  )}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

/** The backend's largest page; reads of a whole collection use it to keep
 *  round trips few. */
const FULL_COLLECTION_PAGE_LIMIT = 100;
/** Bounds a whole-collection read whose backend keeps handing out cursors:
 *  10,000 rows. */
const MAX_FULL_COLLECTION_PAGES = 100;
/** How many models' file lists an entry page fetches at once. Unbounded, a
 *  large entry would send one request per model in the same instant. */
const MODEL_GRAPH_FETCH_CONCURRENCY = 6;

/** Fetches every page of the cursor-paged collection at `path` (which carries
 *  no query string), following meta.next_cursor, and returns the pages in
 *  order. */
async function fetchAllPages<D extends JSONAPIDataCollectionDocument<unknown>>(
  path: string,
  token: string | undefined,
): Promise<D[]> {
  const pages: D[] = [];
  let cursor: string | null = null;
  for (let pageNumber = 0; pageNumber < MAX_FULL_COLLECTION_PAGES; pageNumber += 1) {
    const params = new URLSearchParams({ limit: String(FULL_COLLECTION_PAGE_LIMIT) });
    if (cursor !== null) {
      params.set("cursor", cursor);
    }
    const page: D = await fetchBackend<D>(`${path}?${params.toString()}`, token);
    pages.push(page);
    cursor = nextCursorFromCollection(page);
    if (cursor === null) {
      return pages;
    }
  }
  throw new ApiRequestError(
    `${path} has more than ${MAX_FULL_COLLECTION_PAGES} pages`,
  );
}

/** Maps items with at most `limit` calls in flight, keeping results in item
 *  order. */
async function mapWithConcurrency<T, R>(
  items: T[],
  limit: number,
  map: (item: T) => Promise<R>,
): Promise<R[]> {
  const results: R[] = new Array(items.length);
  let nextIndex = 0;
  const worker = async () => {
    while (nextIndex < items.length) {
      const index = nextIndex;
      nextIndex += 1;
      results[index] = await map(items[index]);
    }
  };
  const workerCount = Math.min(limit, items.length);
  await Promise.all(Array.from({ length: workerCount }, worker));
  return results;
}

async function fetchBackend<T>(path: string, token?: string): Promise<T> {
  const baseUrl = getServerApiBaseUrl().replace(/\/+$/, "");

  const headers: Record<string, string> = { Accept: jsonApiMediaType };
  if (token) {
    headers.Authorization = `Bearer ${token}`;
  }

  let response: Response;
  try {
    response = await fetchWithTimeout(
      `${baseUrl}${path}`,
      { cache: "no-store", headers },
      backendReadTimeoutMs,
    );
  } catch (error) {
    throw backendRequestError(error);
  }

  if (!response.ok) {
    throw await responseError(response);
  }

  return (await response.json()) as T;
}
