import { createHash, randomUUID } from "node:crypto";

import { request, type APIRequestContext, type APIResponse } from "@playwright/test";

import { mintToken, type TestUser } from "./auth";
import { stack } from "./stack";

const jsonApiMediaType = "application/vnd.api+json";

export type RevisionState = "in_review" | "active" | "rejected";

type CreateModelResult = {
  data: { attributes: { entry_id: string; model_id: string; revision_id: string; state: RevisionState } };
};

/** A model the tests create through the API; see BackendClient.createModel. */
/** An entry's crystals as the entry form records them: growth conditions and diffraction datasets. */
export type TestCrystallography = {
  crystals: {
    id: string;
    growth?: { ph?: number };
    diffractions: { id: string; temperature_kelvin?: number }[];
  }[];
};

/** What a test may set on an entry beyond its title. */
export type TestEntryFields = {
  resolution?: number;
  external_refs?: Record<string, string>;
  space_group?: string;
  crystallography?: TestCrystallography;
};

export type TestModel = {
  title: string;
  modelType: "Single Conformer" | "Multiconformer" | "Ensemble" | "Deposited";
  rFree: number;
  /** The model's own PDB ID (external_refs.pdb). */
  pdbId?: string;
  /**
   * An unchanged archive deposition, such as a re-refinement filed under the
   * entry of its experimental data: origin archive, and its model file links
   * the (fake) RCSB coordinate file of pdbId.
   */
  archive?: true;
  /**
   * The model file's bytes, for a test that reads them back (a bulk-download
   * archive): its SHA-256 and size are recorded from them. Without it the file
   * is a record only. Not for archive models, whose file is RCSB's.
   */
  modelFileContent?: string;
  /**
   * A recorded size for a file whose bytes are never read (an archive blocked
   * by the size limit before it is built). Not with modelFileContent.
   */
  modelFileSizeBytes?: number;
  /**
   * An mmCIF model file uploaded to our bucket (under artifacts/<id>/, where an
   * upload puts it), so the API queues it for the coordinate-index job. Its
   * SHA-256 and size are recorded from these bytes, which the test stores. Not
   * with the other model file fields.
   */
  uploadedMmcif?: string;
  /**
   * Records the structure factors without a SHA-256, so a saved selection
   * marks them "not verified against the bytes at save time".
   */
  structureFactorsWithoutSha256?: true;
};

export type CreatedModel = { modelId: string; revisionId: string; modelFile: ModelFileRecord };

/** The model file as createModel recorded it: where it lives and what it should hold. */
export type ModelFileRecord = { artifactId: string; uri: string; sha256: string; sizeBytes: number };

type CreateEntryResult = {
  data: { attributes: { entry_id: string; revision_id: string; state: RevisionState } };
};

type RevisionGroups = {
  data: {
    id: string;
    attributes: {
      entry: { title: string };
      entry_revisions: { id: string; state: RevisionState; parent_revision_id: string | null }[];
      model_revisions: { id: string; model_id: string; state: RevisionState }[];
    };
  }[];
};

/** One entry's revisions that wait for review, as GET /v1/users/{id}/entries/revisions lists them. */
export type InReviewGroup = {
  entryId: string;
  /** The entry's current title: the active one, or the new entry's own. */
  title: string;
  entryRevisions: RevisionGroups["data"][number]["attributes"]["entry_revisions"];
  modelRevisions: RevisionGroups["data"][number]["attributes"]["model_revisions"];
};

/** Where one archive-synced field's value came from (FieldSource in openapi.yaml). */
export type FieldSource = {
  source: "rcsb" | "depositor" | "file";
  accession?: string;
  release?: string;
  retrieved_at?: string;
  /** For file values: the artifact the value was read from, and its checksum. */
  artifact_id?: string;
  sha256?: string;
};

export type EntryRevision = {
  id: string;
  state: RevisionState;
  parent_revision_id: string | null;
  title: string;
  method: string | null;
  details?: string | null;
  resolution: number | null;
  /** Keyed by JSON pointer, such as /title; null for revisions stored before sources. */
  field_sources?: Record<string, FieldSource> | null;
};

export type ModelRevision = {
  id: string;
  state: RevisionState;
  title: string;
  artifacts: { id: string; name: string; type: string; uri: string; sha256: string | null }[];
  metrics: {
    key: string;
    value: number;
    software_name?: string | null;
    software_version?: string | null;
    run_id?: string | null;
  }[];
  /** Where each archive-synced field's value came from, by JSON pointer. */
  field_sources: Record<
    string,
    { source: string; artifact_id?: string; sha256?: string; accession?: string }
  > | null;
};

/**
 * The backend's JSON:API, called directly as one user. Tests use it to set up
 * records and to check what a form saved, never for the flow under test.
 */
export class BackendClient {
  private constructor(
    private readonly context: APIRequestContext,
    readonly user: TestUser,
  ) {}

  static async signedInAs(user: TestUser): Promise<BackendClient> {
    const context = await request.newContext({
      baseURL: stack.backendURL,
      extraHTTPHeaders: {
        Accept: jsonApiMediaType,
        Authorization: `Bearer ${mintToken(user)}`,
      },
    });
    return new BackendClient(context, user);
  }

  async dispose(): Promise<void> {
    await this.context.dispose();
  }

  /** POSTs a JSON:API body. The backend answers 415 to any other content type. */
  post(path: string, body: unknown): Promise<APIResponse> {
    return this.context.post(path, {
      data: body,
      headers: { "Content-Type": jsonApiMediaType },
    });
  }

  async createEntry(entry: { title: string; method: string; details?: string } & TestEntryFields) {
    const response = await this.post("/v1/entries", {
      entry: { ...entry, artifacts: [] },
      model_operations: [],
    });
    const body = await expectStatus<CreateEntryResult>(response, 201, "create entry");
    return {
      entryId: body.data.attributes.entry_id,
      revisionId: body.data.attributes.revision_id,
    };
  }

  /** Publishes another user's revision. The backend refuses a reviewer's own (SELF_REVIEW). */
  async approveEntryRevision(entryId: string, revisionId: string): Promise<void> {
    const response = await this.context.patch(
      `/v1/entries/${entryId}/revisions/${revisionId}`,
      { data: { state: "active" }, headers: { "Content-Type": jsonApiMediaType } },
    );
    await expectStatus(response, 200, "approve entry revision");
  }

  /**
   * Adds a model to an entry through the API, with what enforce mode requires:
   * a coordinate file, the run that made it and a score that run computed.
   * The files are only records here: nothing reads their bytes.
   */
  async createModel(entryId: string, model: TestModel): Promise<CreatedModel> {
    const modelArtifactId = randomUUID();
    const inputArtifactId = randomUUID();
    const runId = randomUUID();
    const fileBase = `${stack.s3URL}/${stack.s3Bucket}/browser-tests/${modelArtifactId}`;
    if (model.archive && !model.pdbId) {
      throw new Error("an archive test model needs its PDB ID");
    }
    if (model.archive && (model.modelFileContent !== undefined || model.modelFileSizeBytes !== undefined)) {
      throw new Error("an archive test model's file is RCSB's; it takes no content or size");
    }
    if (model.modelFileContent !== undefined && model.modelFileSizeBytes !== undefined) {
      throw new Error("a test model's file has content or a recorded size, not both");
    }
    if (
      model.uploadedMmcif !== undefined &&
      (model.archive || model.modelFileContent !== undefined || model.modelFileSizeBytes !== undefined)
    ) {
      throw new Error("an uploaded mmCIF test model takes no archive file, other content or recorded size");
    }
    const location = modelFileLocation(model, modelArtifactId, fileBase);
    const content = model.modelFileContent ?? model.uploadedMmcif;
    const modelFile: ModelFileRecord = {
      artifactId: modelArtifactId,
      uri: location.uri,
      sha256: content === undefined ? "a".repeat(64) : createHash("sha256").update(content).digest("hex"),
      sizeBytes: content !== undefined ? Buffer.byteLength(content) : (model.modelFileSizeBytes ?? 100),
    };
    const response = await this.post(`/v1/entries/${entryId}/models`, {
      model: {
        title: model.title,
        primary_artifact_id: modelArtifactId,
        metadata: {
          model_type: model.modelType,
          purpose: "Refinement",
          ...(model.pdbId ? { external_refs: { pdb: model.pdbId } } : {}),
          ...(model.archive ? { origin: "archive" } : {}),
        },
        artifacts: [
          {
            id: modelArtifactId,
            name: location.name,
            level: "L2",
            type: "model",
            format: location.format,
            uri: modelFile.uri,
            sha256: modelFile.sha256,
            size_bytes: modelFile.sizeBytes,
            metadata: {},
          },
          {
            id: inputArtifactId,
            name: "data.mtz",
            level: "L1",
            type: "structure_factors",
            format: "mtz",
            uri: `${fileBase}/data.mtz`,
            ...(model.structureFactorsWithoutSha256 ? {} : { sha256: "b".repeat(64) }),
            size_bytes: 100,
            metadata: {},
          },
        ],
        metrics: [{ id: randomUUID(), key: "r_free", value: model.rFree, run_id: runId }],
        runs: [
          {
            id: runId,
            name: "refinement",
            software_name: "phenix.refine",
            software_version: "1.21",
            command: "phenix.refine",
            artifacts: [
              { artifact_id: inputArtifactId, direction: "input" },
              { artifact_id: modelArtifactId, direction: "output" },
            ],
          },
        ],
      },
    });
    const body = await expectStatus<CreateModelResult>(response, 201, "create model");
    return {
      modelId: body.data.attributes.model_id,
      revisionId: body.data.attributes.revision_id,
      modelFile,
    };
  }

  /** Publishes another user's model revision. */
  async approveModelRevision(entryId: string, modelId: string, revisionId: string): Promise<void> {
    const response = await this.context.patch(
      `/v1/entries/${entryId}/models/${modelId}/revisions/${revisionId}`,
      { data: { state: "active" }, headers: { "Content-Type": jsonApiMediaType } },
    );
    await expectStatus(response, 200, "approve model revision");
  }

  /** This user's revisions that wait for review, grouped by entry. */
  async inReviewGroups(): Promise<InReviewGroup[]> {
    const response = await this.context.get(
      `/v1/users/${this.user.id}/entries/revisions?state=in_review`,
    );
    const body = await expectStatus<RevisionGroups>(response, 200, "list in-review revisions");
    return body.data.map((group) => ({
      entryId: group.id,
      title: group.attributes.entry.title,
      entryRevisions: group.attributes.entry_revisions,
      modelRevisions: group.attributes.model_revisions,
    }));
  }

  /** The in-review group of one entry; fails when the entry has nothing in review. */
  async inReviewGroup(match: { entryId: string } | { title: string }): Promise<InReviewGroup> {
    const groups = await this.inReviewGroups();
    const group = groups.find((item) =>
      "entryId" in match ? item.entryId === match.entryId : item.title === match.title,
    );
    if (!group) {
      throw new Error(`no in-review revisions for ${JSON.stringify(match)}`);
    }
    return group;
  }

  /** The ID of the one active entry that holds pdbId; fails when none or several do. */
  async entryIdByPdbId(pdbId: string): Promise<string> {
    const response = await this.context.get(`/v1/entries?pdb_id=${pdbId}`);
    const body = await expectStatus<{ data: { id: string }[] }>(response, 200, "find entry by PDB ID");
    if (body.data.length !== 1) {
      throw new Error(`${body.data.length} entries hold PDB ID ${pdbId}`);
    }
    return body.data[0].id;
  }

  async entryRevision(entryId: string, revisionId: string): Promise<EntryRevision> {
    const response = await this.context.get(
      `/v1/users/${this.user.id}/entries/${entryId}/revisions/${revisionId}`,
    );
    const body = await expectStatus<{ data: { attributes: EntryRevision } }>(
      response,
      200,
      "get entry revision",
    );
    return body.data.attributes;
  }

  async modelRevision(entryId: string, modelId: string, revisionId: string): Promise<ModelRevision> {
    const response = await this.context.get(
      `/v1/users/${this.user.id}/entries/${entryId}/models/${modelId}/revisions/${revisionId}`,
    );
    const body = await expectStatus<{ data: { attributes: ModelRevision } }>(
      response,
      200,
      "get model revision",
    );
    return body.data.attributes;
  }
}

/**
 * An entry the submitter deposited and the reviewer approved, which is what the
 * edit and add-model pages need: they show active entries only.
 */
export async function createActiveEntry(
  submitter: BackendClient,
  reviewer: BackendClient,
  title: string,
  fields: TestEntryFields = {},
): Promise<string> {
  const { entryId, revisionId } = await submitter.createEntry({
    title,
    method: "X-ray crystallography",
    details: "Created by the browser tests.",
    ...fields,
  });
  await reviewer.approveEntryRevision(entryId, revisionId);
  return entryId;
}

/** A model the submitter added and the reviewer published, so searches find it. */
export async function createActiveModel(
  submitter: BackendClient,
  reviewer: BackendClient,
  entryId: string,
  model: TestModel,
): Promise<string> {
  return (await createActiveModelWithFile(submitter, reviewer, entryId, model)).modelId;
}

/** createActiveModel, also returning the model file as it was recorded. */
export async function createActiveModelWithFile(
  submitter: BackendClient,
  reviewer: BackendClient,
  entryId: string,
  model: TestModel,
): Promise<{ modelId: string; modelFile: ModelFileRecord }> {
  const { modelId, revisionId, modelFile } = await submitter.createModel(entryId, model);
  await reviewer.approveModelRevision(entryId, modelId, revisionId);
  return { modelId, modelFile };
}

/**
 * Where a test model's file lives, and under which name and format. fileBase
 * is the test's own folder in the S3 stand-in, for files only recorded.
 */
function modelFileLocation(
  model: TestModel,
  artifactId: string,
  fileBase: string,
): { uri: string; name: string; format: "mmcif" | "pdb" } {
  if (model.archive) {
    return { uri: `${stack.rcsbURL}/download/${model.pdbId}.cif`, name: `${model.pdbId}.cif`, format: "mmcif" };
  }
  if (model.uploadedMmcif !== undefined) {
    return {
      uri: `${stack.s3URL}/${stack.s3Bucket}/uploads/artifacts/${artifactId}/model.cif`,
      name: "model.cif",
      format: "mmcif",
    };
  }
  return { uri: `${fileBase}/model.pdb`, name: "model.pdb", format: "pdb" };
}

/** Stores a file's bytes in the S3 stand-in, where an upload would have put them. */
export async function storeFile(uri: string, content: string): Promise<void> {
  const response = await fetch(uri, { method: "PUT", body: content });
  if (!response.ok) {
    throw new Error(`store ${uri}: HTTP ${response.status}`);
  }
}

export async function expectStatus<Body = unknown>(
  response: APIResponse,
  status: number,
  what: string,
): Promise<Body> {
  if (response.status() !== status) {
    throw new Error(
      `${what}: expected HTTP ${status}, got ${response.status()}: ${await response.text()}`,
    );
  }
  return (await response.json()) as Body;
}
