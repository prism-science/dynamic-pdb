import {
  chainAgreement,
  chainCounterpart,
  type ChainAgreement,
  type OtherChain,
} from "@/lib/model-agreement";
import type { PolymerEntityView } from "@/lib/polymer-entities";
import type { ResidueData, ResidueDataSources } from "@/lib/api/entries";
import { SEQUENCE_TRACK_HINTS, type HintNote } from "@/lib/hints";
import { wholeResidueRows } from "@/lib/residue-rows";
import {
  COMPUTED_IN_THIS_PAGE,
  residueValueSourceLabel,
} from "@/lib/residue-value-source";
import {
  chainsOfEntity,
  sequenceShift,
  shiftResidues,
  type StructureResidues,
  unobservedSpans,
} from "@/lib/structure-tracks";

/**
 * One row of the feature viewer: a name on the left and coloured spans along
 * the sequence on the right.
 *
 * Positions are 1-based residue numbers in the entity's own sequence, which is
 * the coordinate every row is drawn in -- the same convention RCSB's viewer
 * uses, so a range read here means the same thing as a range read there.
 */
export type SequenceTrack = {
  key: string;
  /** The whole of the row's name on one line: "Secondary structure". Counts
   *  and ranges are not part of it -- they are in the features' own
   *  tooltips. */
  label: string;
  kind: "span" | "point" | "level";
  /**
   * What a full-height feature stands for, on a row that draws a quantity.
   *
   * Present only on the rows that need an axis, and the row is drawn tall when
   * it is there: a profile in angstroms is unreadable without the number its
   * height is a share of, and there is no room for that number in a 12px lane.
   */
  scale?: { max: number; unit: string };
  /**
   * How the row was arrived at, for the tooltip on its name.
   *
   * On the tooltip rather than on the page: a row drawn from a superposition
   * of several files needs that said somewhere, and a line of prose over the
   * board is a line every reader pays for so that the few who ask the question
   * can have an answer.
   */
  hint?: HintNote;
  features: SequenceFeature[];
};

export type SequenceFeature = {
  key: string;
  start: number;
  end: number;
  title: string;
  /** 0..1, for rows that draw a value rather than a presence. */
  level?: number;
  /** Tells apart features that share a row, e.g. a helix from a strand. */
  variant?: string;
};

/**
 * The rows we can fill, in the order they are read.
 *
 * The first comes from the entry and never changes: the depositor's
 * substitutions. The rest are read out of the selected model's coordinates and
 * therefore *do* change with the rail -- which is the point of the whole page.
 * Two models of one crystal share a sequence and differ in exactly these
 * rows.
 *
 * Rows are only drawn when the selected model revision carries their values.
 * RCSB validation metrics therefore sit on the same ruler as the rows read
 * from the coordinate file.
 */
export function sequenceTracks(
  entity: PolymerEntityView,
  structure?: StructureResidues | null,
  agreement?: ChainAgreement | null,
): SequenceTrack[] {
  const length = sequenceLength(entity);
  if (length === 0) {
    return [];
  }

  // No chain row: the chain is chosen above the viewer and its own row is the
  // sequence, which the panel draws from the residue letters.
  const tracks: SequenceTrack[] = [];

  // No UniProt row: a reference records an accession and where it came from,
  // and nothing about extent -- no unp_begin/unp_end, no seq_begin/seq_end, on
  // either side of the API. The row used to draw a coverage bar by pulling the
  // first "24-333" out of the depositor's free-text construct line, which
  // borrowed a length from UniProt numbering and anchored it at residue 1. The
  // accession is on the entity's line in Macromolecules, where it needs no
  // position; here it would only be a bar across the whole sequence, saying
  // nothing. It comes back when the record carries the spans.

  const mutations = mutationPositions(entity.mutations, length);
  if (mutations.length > 0) {
    tracks.push({
      key: "mutations",
      label: "Mutations",
      kind: "point",
      features: mutations,
    });
  }

  // A stored B-factor is drawn only when it follows the board's own rule (the
  // archive's OWAB does not). With coordinates it goes into the coordinates'
  // B-factor row, residue by residue; without them it is the row.
  const wholeRows = wholeResidueRows(entity.residueData);
  const storedBFactors = entity.bFactorFromStoredRows
    ? storedBFactorsBySequence(wholeRows)
    : new Map<number, number>();
  const residueTracks = residueMetricTracks(
    wholeRows,
    length,
    (key) => storedSourceHint(key, entity.residueDataSources),
  ).filter(
    (track) =>
      track.key !== "bfactor" || (entity.bFactorFromStoredRows && !structure),
  );
  return structure
    ? [
        ...tracks,
        ...coordinateTracks(
          structure,
          length,
          agreement ?? null,
          residueTracks,
          storedBFactors,
        ),
      ]
    : [...tracks, ...residueTracks];
}

/** The stored whole-residue B-factors by label_seq_id, finite values only: the
 *  first row with one at each position, as firstAtEachPosition (residues 52
 *  and 52A are drawn at one position). */
function storedBFactorsBySequence(rows: ResidueData[]): Map<number, number> {
  const values = new Map<number, number>();
  for (const row of rows) {
    if (
      row.b_iso !== undefined &&
      Number.isFinite(row.b_iso) &&
      !values.has(row.label_seq_id)
    ) {
      values.set(row.label_seq_id, row.b_iso);
    }
  }
  return values;
}

/** The rows read out of this model's coordinate file, and the other models'.
 *  storedBFactors are the B-factors stored by the board's own rule, drawn
 *  before the ones computed here (none when the stored ones follow another
 *  rule). */
function coordinateTracks(
  structure: StructureResidues,
  length: number,
  agreement: ChainAgreement | null,
  residueTracks: SequenceTrack[],
  storedBFactors: Map<number, number>,
): SequenceTrack[] {
  const tracks: SequenceTrack[] = [];

  if (
    structure.helices.length > 0 ||
    structure.strands.length > 0 ||
    structure.turns.length > 0 ||
    structure.bends.length > 0
  ) {
    tracks.push({
      key: "secondary",
      label: "Secondary structure",
      kind: "span",
      features: [
        ...structure.helices.map((span, index) => ({
          key: `h${index}`,
          start: span.start,
          end: span.end,
          title: `Helix ${span.start}-${span.end}`,
          variant: "helix",
        })),
        ...structure.bends.map((span, index) => ({
          key: `b${index}`,
          start: span.start,
          end: span.end,
          title: `Bend ${span.start}-${span.end}`,
          variant: "bend",
        })),
        ...structure.turns.map((span, index) => ({
          key: `t${index}`,
          start: span.start,
          end: span.end,
          title: `Turn ${span.start}-${span.end}`,
          variant: "turn",
        })),
        ...structure.strands.map((span, index) => ({
          key: `e${index}`,
          start: span.start,
          end: span.end,
          title: `Strand ${span.start}-${span.end}`,
          variant: "strand",
        })),
      ],
    });
  }

  // Only worth a row when something is actually missing: a full-length "all
  // observed" bar says nothing that the chain row did not already say.
  const missing = unobservedSpans(structure.observed, length);
  if (missing.length > 0) {
    tracks.push({
      key: "unobserved",
      label: "Unobserved",
      kind: "span",
      hint: SEQUENCE_TRACK_HINTS.unobserved,
      features: missing.map((span, index) => ({
        key: `u${index}`,
        start: span.start,
        end: span.end,
        title: `No atoms modelled for residues ${span.start}-${span.end}`,
      })),
    });
  }

  const coordinateResidueTracks = residueMetricTracks(
    residueDataFromCoordinates(structure, storedBFactors),
    length,
    pageSourceHint,
  );
  const preferredResidueTrack = (key: ResidueMetric["key"]) =>
    residueTracks.find((track) => track.key === key) ??
    coordinateResidueTracks.find((track) => track.key === key);

  for (const key of [
    "bfactor",
    "occupancy",
    "rscc",
    "rmsf",
  ] as const) {
    const track = preferredResidueTrack(key);
    if (track) {
      tracks.push(track);
    }
  }

  // Last, and the tall one. It is the only row here that is about more than
  // one model, and it is read against the rows above it -- a peak over a run
  // the chain marks unobserved is a different finding from an isolated peak --
  // so it belongs on the same ruler as them rather than in a chart of its own
  // above the board.
  if (agreement !== null) {
    const row = disagreementTrack(agreement, length);
    if (row !== null) {
      tracks.push(row);
    }
  }

  return tracks;
}

function disagreementTrack(
  agreement: ChainAgreement,
  length: number,
): SequenceTrack | null {
  if (agreement.worst === null || agreement.disagreement.size === 0) {
    return null;
  }

  const flagged = new Set<number>();
  for (const region of agreement.regions) {
    for (let seq = region.start; seq <= region.end; seq += 1) {
      flagged.add(seq);
    }
  }

  const max = niceCeiling(agreement.worst.value);
  const features: SequenceFeature[] = [];
  for (const [seq, value] of [...agreement.disagreement.entries()].sort(
    (a, b) => a[0] - b[0],
  )) {
    if (seq < 1 || seq > length) {
      continue;
    }
    features.push({
      key: `g${seq}`,
      start: seq,
      end: seq,
      level: value / max,
      variant: flagged.has(seq) ? "flagged" : undefined,
      title:
        `Residue ${seq}: the models place it ${value.toFixed(2)} Å apart` +
        (agreement.alternates.has(seq)
          ? ", and at least one of them modelled it in more than one conformation"
          : ""),
    });
  }

  return {
    key: "disagreement",
    // A noun, like every other row's name, and one that says what is measured:
    // backbone, not side chains. The bracket says between what, which is the
    // one thing a reader cannot get from the row itself -- it does not fit on
    // one line of the label column, and this is the row tall enough to take
    // two. The space inside the bracket is non-breaking so the wrap lands
    // between the name and the bracket rather than inside it.
    label: "Backbone spread (between models)",
    kind: "level",
    scale: { max, unit: "Å" },
    hint: SEQUENCE_TRACK_HINTS.disagreement,
    features,
  };
}

// A round number for the axis, so the height of a bar can be read off it
// rather than guessed from the tallest one.
function niceCeiling(value: number): number {
  const steps = [0.5, 1, 2, 3, 5, 10, 20, 50];
  return steps.find((step) => value <= step) ?? Math.ceil(value);
}

type ResidueMetric = {
  key: "bfactor" | "occupancy" | "rscc" | "rmsf";
  label: string;
  value: (residue: ResidueData) => number | undefined;
  format: (value: number) => string;
  level: (value: number, values: number[]) => number;
};

const RESIDUE_METRICS: ResidueMetric[] = [
  {
    key: "bfactor",
    label: "B-factor",
    value: (residue) => residue.b_iso,
    format: (value) => `${value.toFixed(2)} Å²`,
    level: rangedLevel,
  },
  {
    key: "occupancy",
    label: "Average occupancy",
    value: (residue) => residue.occupancy,
    format: (value) => value.toFixed(3),
    level: boundedLevel,
  },
  {
    key: "rscc",
    label: "RSCC",
    value: (residue) => residue.rscc,
    format: (value) => value.toFixed(3),
    level: boundedLevel,
  },
  {
    key: "rmsf",
    label: "RMSF",
    value: (residue) => residue.rmsf,
    format: (value) => `${value.toFixed(3)} Å`,
    level: zeroBasedLevel,
  },
];

/**
 * Where a row's values came from, for the note on its name (metricHint).
 *
 * Only RMSF says so for now: it is the one value the page may show twice --
 * stored by Dynamic PDB, and worked out here from the model file -- and the
 * viewer draws a third, its own "Ensemble RMSF". Stored values win (see
 * coordinateTracks), so the row says which one it is drawing.
 */
type SourceHint = (key: ResidueMetric["key"]) => string | undefined;

function storedSourceHint(
  key: ResidueMetric["key"],
  sources: ResidueDataSources,
): string | undefined {
  switch (key) {
    case "rmsf": {
      const label = residueValueSourceLabel(sources.rmsf);
      return label === null ? undefined : asSentence(label);
    }
    case "bfactor":
    case "occupancy":
    case "rscc":
      return undefined;
    default: {
      const unknown: never = key;
      throw new Error(`unknown residue metric ${String(unknown)}`);
    }
  }
}

function pageSourceHint(key: ResidueMetric["key"]): string | undefined {
  switch (key) {
    case "rmsf":
      return asSentence(COMPUTED_IN_THIS_PAGE);
    case "bfactor":
    case "occupancy":
    case "rscc":
      return undefined;
    default: {
      const unknown: never = key;
      throw new Error(`unknown residue metric ${String(unknown)}`);
    }
  }
}

function asSentence(text: string): string {
  return `${text.charAt(0).toUpperCase()}${text.slice(1)}.`;
}

/**
 * The note behind the asterisk on a metric row's name: what the metric is
 * (lib/hints.ts SEQUENCE_TRACK_HINTS) and, when the row says where its values
 * came from, that source as the note's last "source" row, in place of any
 * general one.
 */
function metricHint(key: ResidueMetric["key"], source: string | undefined): HintNote {
  const note = SEQUENCE_TRACK_HINTS[key];
  if (source === undefined) {
    return note;
  }
  const sourceRow: readonly [string, string] = ["source", source];
  const otherRows = (note.rows ?? []).filter(([label]) => label !== "source");
  return { ...note, rows: [...otherRows, sourceRow] };
}

function residueMetricTracks(
  residues: ResidueData[],
  length: number,
  sourceHint: SourceHint,
): SequenceTrack[] {
  return RESIDUE_METRICS.flatMap((metric) => {
    const measured = firstAtEachPosition(
      residues
        .map((residue) => ({ residue, value: metric.value(residue) }))
        .filter(
          (item): item is { residue: ResidueData; value: number } =>
            item.value !== undefined &&
            Number.isFinite(item.value) &&
            item.residue.label_seq_id >= 1 &&
            item.residue.label_seq_id <= length,
        ),
    );
    if (measured.length === 0) {
      return [];
    }

    const values = measured.map((item) => item.value);
    const hint = metricHint(metric.key, sourceHint(metric.key));
    return [
      {
        key: metric.key,
        label: metric.label,
        kind: "level" as const,
        hint,
        features: measured.map(({ residue, value }) => ({
          key: `${metric.key}${residue.label_seq_id}`,
          start: residue.label_seq_id,
          end: residue.label_seq_id,
          level: metric.level(value, values),
          title: residueMetricTitle(residue, metric.label, metric.format(value)),
        })),
      },
    ];
  });
}

/**
 * The first row with a value at each position. The page draws residues 52 and
 * 52A at one position; the track shows one value there, as the residue panel
 * does for RMSF (residue-detail.ts rmsfFact).
 */
function firstAtEachPosition<Item extends { residue: ResidueData }>(items: Item[]): Item[] {
  const positions = new Set<number>();
  return items.filter(({ residue }) => {
    if (positions.has(residue.label_seq_id)) {
      return false;
    }
    positions.add(residue.label_seq_id);
    return true;
  });
}

/** The coordinates' values per residue; a residue's B-factor is its stored
 *  one where storedBFactors has it (stored first), as in the residue panel. */
function residueDataFromCoordinates(
  structure: StructureResidues,
  storedBFactors: Map<number, number>,
): ResidueData[] {
  const sequenceIDs = new Set([
    ...structure.bFactor.keys(),
    ...structure.rmsf.keys(),
    ...storedBFactors.keys(),
  ]);
  return [...sequenceIDs]
    .sort((first, second) => first - second)
    .map((sequenceID) => ({
      label_asym_id: structure.chainId,
      label_seq_id: sequenceID,
      b_iso: storedBFactors.get(sequenceID) ?? structure.bFactor.get(sequenceID),
      rmsf: structure.rmsf.get(sequenceID),
    }));
}

function residueMetricTitle(
  residue: ResidueData,
  label: string,
  value: string,
): string {
  const component = residue.label_comp_id
    ? `${residue.label_comp_id} `
    : "Residue ";
  const authorPosition = residue.auth_seq_id
    ? ` [auth ${residue.auth_seq_id}${residue.pdbx_pdb_ins_code ?? ""}]`
    : "";
  const chain = residue.auth_asym_id ?? residue.label_asym_id;
  return `${label}: ${value} | ${component}${residue.label_seq_id}${authorPosition} | Chain ${chain}`;
}

function boundedLevel(value: number): number {
  return Math.max(0, Math.min(1, value));
}

function zeroBasedLevel(value: number, values: number[]): number {
  const high = Math.max(...values);
  return high <= 0 ? 0 : Math.max(0, value) / high;
}

function rangedLevel(value: number, values: number[]): number {
  const low = Math.min(...values);
  const high = Math.max(...values);
  return (value - low) / (high - low || 1);
}


export function sequenceLength(entity: PolymerEntityView): number {
  const residues = residueLetters(entity);
  if (residues !== null) {
    return residues.length;
  }
  return entity.residues ?? 0;
}

/** The stored sequence as one-letter codes with the file's wrapping removed,
 *  which is what the viewer draws a residue at a time. */
export function residueLetters(entity: PolymerEntityView): string | null {
  const letters = entity.sequence?.replace(/\s+/g, "");
  return letters ? letters : null;
}

// "A123G" -- the position is the digits in the middle. A substitution outside
// the sequence is dropped rather than clamped to its edge, where it would
// claim a residue it does not describe.
function mutationPositions(
  mutations: string[] | null,
  length: number,
): SequenceFeature[] {
  if (!mutations) {
    return [];
  }
  return mutations.flatMap((token) => {
    const match = /^([A-Za-z]{1,3})(\d+)([A-Za-z]{1,3})$/.exec(token);
    if (!match) {
      return [];
    }
    const position = Number(match[2]);
    if (position < 1 || position > length) {
      return [];
    }
    return [{ key: token, start: position, end: position, title: token }];
  });
}

/**
 * Ruler ticks: round numbers along the sequence, ending at its length.
 *
 * The step is chosen so the ruler never carries more labels than it has room
 * for -- a ruler crowded with numbers is read as a texture, not a scale. How
 * many that is depends on how wide the viewer is drawn, which is why the
 * caller passes it: fitted to the column it is about a dozen, zoomed in to
 * one letter per residue it is far more.
 */
export function rulerTicks(length: number, maxLabels = 12): number[] {
  if (length <= 0) {
    return [];
  }
  const steps = [1, 2, 5, 10, 20, 25, 50, 100, 200, 250, 500, 1000];
  const step =
    steps.find((value) => length / value <= Math.max(maxLabels, 2)) ?? 2000;
  // The last label is always the length itself, so a tick that would land
  // under it is dropped rather than printed on top of it.
  const ticks: number[] = [];
  for (let position = step; position < length - step / 2; position += step) {
    ticks.push(position);
  }
  return ticks;
}


/**
 * One selectable chain of the viewer: an entity's sequence, seen through one
 * of the chains that carries it.
 *
 * Two chains of one entity hold the same residues and differ in their
 * coordinates, so each gets its own entry with its own rows -- which is what
 * the chain picker moves between.
 */
export type SequenceChain = {
  key: string;
  /** Author chain id, e.g. "A". Null when nothing names a chain. */
  chainId: string | null;
  entityId: string | null;
  moleculeName: string;
  organism: string | null;
  length: number;
  /** One-letter residue codes, when the entry stores the sequence. */
  sequence: string | null;
  /** Whether this chain's rows were read from the model's coordinates, as
   *  opposed to only from what the entry records. */
  modelled: boolean;
  /** What the comparison with the entry's other models came to, for the line
   *  that says how the disagreement rows were measured. Null when there was
   *  nothing to compare with. */
  agreement: ChainAgreement | null;
  /** This model's coordinates for the chain, already moved onto the entry's
   *  sequence. Kept beside the rows because the panel that opens on one
   *  residue reads fields no row draws -- its name, its author numbering, the
   *  alternate conformations and what each one holds. */
  structure: StructureResidues | null;
  /** The entry's stored per-residue records for this chain, for the same
   *  panel: the metric rows draw only the values they can plot. */
  residueData: ResidueData[];
  /** Whether the stored whole-residue B-factor is shown before the one
   *  computed from the coordinates (PolymerEntityView.bFactorFromStoredRows). */
  bFactorFromStoredRows: boolean;
  /** How the model's stored per-residue values were obtained, for the same
   *  panel's labels. */
  residueDataSources: ResidueDataSources;
  tracks: SequenceTrack[];
};

/** One other model of the entry, already read. */
export type OtherModelCoordinates = {
  modelId: string;
  title: string;
  /** Every chain of that model, as its own file gives them. */
  chains: StructureResidues[];
};

/**
 * The chains the picker offers, in the order it lists them.
 *
 * The chains of the selected model come first choice: they are the ones this
 * model actually contains, and they are the only ones with coordinate rows to
 * show. An entity the coordinates say nothing about -- an unreadable file, or
 * a chain this model leaves out -- falls back to the chains the entry names,
 * which still carry the sequence and the entry's own rows.
 */
export function sequenceChains(
  entities: PolymerEntityView[],
  coordinates: StructureResidues[],
  others: OtherModelCoordinates[] = [],
): SequenceChain[] {
  const chains: SequenceChain[] = [];

  for (const entity of entities) {
    const length = sequenceLength(entity);
    if (length === 0) {
      continue;
    }

    const modelled = chainsOfEntity(
      coordinates,
      entity.entityId,
      entity.chains,
    );
    if (modelled.length > 0) {
      for (const residues of modelled) {
        chains.push(
          chainView(entity, residues.chainId || null, residues, length, others),
        );
      }
      continue;
    }

    if (entity.chains.length > 0) {
      for (const chainId of entity.chains) {
        chains.push(chainView(entity, chainId, null, length, others));
      }
      continue;
    }

    chains.push(chainView(entity, null, null, length, others));
  }

  return chains;
}

function chainView(
  entity: PolymerEntityView,
  chainId: string | null,
  residues: StructureResidues | null,
  length: number,
  others: OtherModelCoordinates[],
): SequenceChain {
  // Every file is moved onto the entry's sequence before anything is drawn or
  // compared. Each of them is numbered however its own program saw fit, and
  // this is the one coordinate they all have in common -- the same one the
  // ruler above the rows is drawn in.
  const sequence = residueLetters(entity);
  const coordinateShift =
    residues === null ? null : sequenceShift(residues, sequence);
  const aligned =
    residues === null || coordinateShift === null
      ? null
      : shiftResidues(residues, coordinateShift);
  // Only a chain we actually read coordinates for can be compared: the rows
  // are differences between two sets of atoms, and a chain we know only from
  // the entry's sequence has none.
  const agreement =
    aligned === null
      ? null
      : chainAgreement(aligned, counterparts(aligned, others, sequence));
  const chainEntity = {
    ...entity,
    residueData: rowsOnSequence(
      residueDataForChain(entity.residueData, chainId),
      sequence,
      coordinateShift,
    ),
  };
  return {
    key: `${entity.key}:${chainId ?? ""}`,
    chainId,
    entityId: entity.entityId,
    moleculeName: entity.name,
    organism: entity.organisms[0]?.scientific_name ?? null,
    length,
    sequence,
    modelled: residues !== null,
    agreement,
    structure: aligned,
    residueData: chainEntity.residueData,
    bFactorFromStoredRows: entity.bFactorFromStoredRows,
    residueDataSources: entity.residueDataSources,
    tracks: sequenceTracks(chainEntity, aligned, agreement),
  };
}

function residueDataForChain(
  residues: ResidueData[],
  chainId: string | null,
): ResidueData[] {
  if (chainId === null) {
    return residues;
  }
  const match = /^(.*?)\s*\[\s*auth\s+(.+?)\s*\]$/i.exec(chainId);
  const chainIds = match
    ? new Set([match[1].trim(), match[2].trim()])
    : new Set([chainId]);
  return residues.filter(
    (residue) =>
      chainIds.has(residue.label_asym_id) ||
      (residue.auth_asym_id !== undefined && chainIds.has(residue.auth_asym_id)),
  );
}

function onSequence(
  residues: StructureResidues,
  sequence: string | null,
): StructureResidues {
  return shiftResidues(residues, sequenceShift(residues, sequence));
}

/**
 * The stored rows moved onto the entry's sequence, so each row is drawn,
 * merged with the coordinates and opened at the residue it describes. Only
 * rows in a model file's own numbering can be off it: a program that writes out
 * only the part it modelled starts its numbering there (qFit's 4GS3 numbers the
 * deposit's residue 10 as 1). Those rows move by the rule that moves the
 * coordinates (sequenceShift). On a chain whose coordinates the page drew, they
 * go where the page put their residue: its author number, else its label
 * number, moved by the coordinates' own shift (coordinateShift). Label numbers
 * alone would not do there: a file's label numbering can run on where its
 * author numbering skips residues (see StructureResidues). Without
 * coordinates, each numbering moves by its own rows' names. Every other row is
 * in the entry's numbering already and stays where it is, however its names
 * line up: rows mapped through the deposited mmCIF, and the rows a revision
 * holds itself, the archive's among them.
 */
function rowsOnSequence(
  rows: ResidueData[],
  sequence: string | null,
  coordinateShift: number | null,
): ResidueData[] {
  if (coordinateShift !== null) {
    return rows.map((row) =>
      inFileOwnNumbering(row.residue_key)
        ? {
            ...row,
            label_seq_id: (row.auth_seq_id ?? row.label_seq_id) + coordinateShift,
          }
        : row,
    );
  }
  const shifts = new Map<ResidueData["residue_key"], number>();
  for (const key of new Set(rows.map((row) => row.residue_key))) {
    if (inFileOwnNumbering(key)) {
      shifts.set(
        key,
        shiftByNames(
          rows.filter((row) => row.residue_key === key),
          sequence,
        ),
      );
    }
  }
  return rows.map((row) => {
    const shift = shifts.get(row.residue_key) ?? 0;
    return shift === 0 ? row : { ...row, label_seq_id: row.label_seq_id + shift };
  });
}

/** The number to add to the rows' label_seq_id to put them on the sequence,
 *  worked out from their residue names by the rule that moves the coordinates
 *  (sequenceShift); 0 when they do not line up convincingly. The rows must
 *  share one numbering. */
function shiftByNames(rows: ResidueData[], sequence: string | null): number {
  const names = new Map<number, string>();
  for (const row of rows) {
    if (row.label_comp_id) {
      names.set(row.label_seq_id, row.label_comp_id);
    }
  }
  return sequenceShift({ names }, sequence);
}

/** Whether a row's numbering (ResidueData.residue_key) is a model file's own,
 *  which need not be the entry's: label is the file's label numbering and
 *  author its author numbering; mapped rows were numbered through the entry's
 *  deposited mmCIF, and a row without a key is one the revision holds itself,
 *  in the entry's numbering. */
function inFileOwnNumbering(key: ResidueData["residue_key"]): boolean {
  switch (key) {
    case "label":
    case "author":
      return true;
    case "mapped":
    case undefined:
      return false;
    default:
      throw new Error(`unknown residue_key: ${String(key)}`);
  }
}

// A model that does not contain this chain at all is left out rather than
// counted as disagreeing with it.
function counterparts(
  residues: StructureResidues,
  others: OtherModelCoordinates[],
  sequence: string | null,
): OtherChain[] {
  return others.flatMap((other) => {
    const match = chainCounterpart(
      other.chains,
      residues.entityId,
      residues.chainId,
    );
    return match
      ? [
          {
            modelId: other.modelId,
            title: other.title,
            residues: onSequence(match, sequence),
          },
        ]
      : [];
  });
}
