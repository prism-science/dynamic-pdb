import Link from "next/link";

import type { Entity, Entry } from "@/lib/api/entries";
import { obsoleteNotice, type ObsoleteNotice } from "@/lib/archive-status";
import { dataTableEntities } from "@/lib/entities";
import { COMPOUND_TAGS_HINT, EVALUATIONS_HINT } from "@/lib/hints";
import type { MetricScale } from "@/lib/model-comparison";
import type { ModeledCompoundsView } from "@/lib/modeled-compounds";
import type { PolymerEntityView } from "@/lib/polymer-entities";
import type { ReviewStatus } from "@/lib/review-flags";
import {
  ImagePlaceholderIcon,
  InfoGrid,
  type MetadataFact,
  type MetricColumn,
  MetricTiles,
} from "@/app/entries/[entryId]/entry-view";
import DataTable from "./DataTable";
import Hint from "./Hint";
import MetricScales from "./MetricScales";
import MissingInfoNotice from "./MissingInfoNotice";
import ModeledCompoundList from "./ModeledCompoundList";
import PolymerEntities from "./PolymerEntities";
import RelatedDatasets from "./RelatedDatasets";
import ReviewFlagNotice from "./ReviewFlagNotice";

import styles from "./EntryOverview.module.css";

/** The selected model, flattened for display. */
export type SummaryModel = {
  title: string;
  previewURL: string | null;
  /** The depositor's description of it; null on a model without one. */
  details: string | null;
  /** Program, model type, counts -- as ordinary labelled fields. */
  facts: MetadataFact[];
  metrics: MetricColumn[];
  /** What the server read from the model's file; "typed" when it holds none. */
  compounds: ModeledCompoundsView;
  /** What its record lacks that a write would now ask for, one line each. */
  missingInfo: string[];
  /** Whether it is flagged for review, and the issues if this viewer may see them. */
  review: ReviewStatus;
};

/**
 * The Overview tab: what this model is, how it stands against the entry's
 * other models, and the record both belong to.
 *
 * Three bands, narrowing outwards. The model itself comes first -- its
 * picture and its fields. Then where each of its figures stands on the scale
 * that figure is judged on, with the entry's other models on the same scale.
 * Then the record: the macromolecules, which are the same in every model, and
 * the files.
 *
 * The figures are tracks rather than tiles because "0.171" on its own says
 * nothing about whether 0.171 is any good. A block of deltas against each
 * other model used to sit under them and has gone: it re-stated in arithmetic
 * what the tracks already draw, and the other models' own values are on the
 * track under the pointer.
 *
 * The crystal is deliberately absent: pH and temperatures have their own tab,
 * and a fact printed in two places is a fact that will disagree with itself.
 */
export default function EntryOverview({
  entry,
  entities,
  artifacts,
  dataEntities,
  model,
  scales,
  structureHref = null,
}: {
  entry: Entry;
  entities: PolymerEntityView[];
  artifacts: Map<string, Entity>;
  /** The selected model's artifacts and the entry's own, for the Data
   *  section: the levels, and the files at each. */
  dataEntities: Entity[];
  /** Null on an entry that has no models yet. */
  model: SummaryModel | null;
  /** One track per figure. Empty when no model of the entry carries any. */
  scales: MetricScale[];
  /** Where the model's picture leads: its Structure tab, or null when the
   *  entry has nothing to show there, in which case it is only a picture. */
  structureHref?: string | null;
}) {
  const title = entry.title?.trim() ?? null;
  const details = entry.details?.trim() ?? null;
  const heading = model?.title ?? title;
  const obsolete = obsoleteNotice(entry.archive_status);
  const hasFiles = dataTableEntities(dataEntities).length > 0;
  const relatedDatasets = entry.related_datasets ?? [];

  return (
    <div className={styles.overview}>
      {/* Above everything: the record is still here, but the PDB has replaced it, and a reader
          should know that before reading any of it. */}
      {obsolete ? <ObsoleteBanner notice={obsolete} /> : null}

      <div className={styles.head} data-solo={model ? undefined : "true"}>
        {model ? (
          structureHref ? (
            <Link
              href={structureHref}
              className={styles.shot}
              data-empty={model.previewURL ? undefined : "true"}
              aria-label="Open the structure"
              title="Open the structure"
            >
              {shot(model)}
            </Link>
          ) : (
            <div
              className={styles.shot}
              data-empty={model.previewURL ? undefined : "true"}
            >
              {shot(model)}
            </div>
          )
        ) : null}

        <div className={styles.about}>
          {heading ? <h2 className={styles.title}>{heading}</h2> : null}
          {/* Which structure this model is of. Dropped when the heading is
              already the structure's own name, so it is never printed twice. */}
          {model && title ? <p className={styles.subtitle}>{title}</p> : null}
          {/* Two descriptions, in the order they narrow: the structure first,
              then the model of it. Both are prose from a depositor, so both are
              paragraphs. */}
          {details ? <p className={styles.details}>{details}</p> : null}
          {model?.details ? (
            <p className={styles.details}>{model.details}</p>
          ) : null}

          {/* Split down the middle rather than handed to InfoGrid whole: the
              two halves have to line up with the column measure of this page,
              not with InfoGrid's own narrower one. */}
          {model && model.facts.length > 0 ? (
            <div className={styles.facts}>
              <InfoGrid facts={firstHalf(model.facts)} columns={1} />
              <InfoGrid facts={secondHalf(model.facts)} columns={1} />
            </div>
          ) : null}
          {model ? <ReviewFlagNotice status={model.review} /> : null}
          {model ? <MissingInfoNotice lines={model.missingInfo} /> : null}
        </div>
      </div>

      {/* A section of its own, the full width of the page. The tracks are
          rulers: squeezed into the right-hand column they had a third of the
          room and every model on them landed on top of the next. */}
      {model && scales.length > 0 ? (
        <section className={styles.section} data-tour="evaluations">
          <h2 className={styles.heading}>
            Evaluations
            <Hint label="How to read the scales" note={EVALUATIONS_HINT} />
          </h2>
          <MetricScales scales={scales} />
        </section>
      ) : model && model.metrics.length > 0 ? (
        <section className={styles.section} data-tour="evaluations">
          <h2 className={styles.heading}>Evaluations</h2>
          <MetricTiles metrics={model.metrics} />
        </section>
      ) : null}

      {/* Every compound the model's file holds, buffers included: a record of
          the coordinates. The tags are where the entry's own judgments come in.
          A model without a file of ours shows its typed lists among its facts. */}
      {model && model.compounds.state !== "typed" ? (
        <section className={styles.section}>
          <h2 className={styles.heading}>
            Compounds in this file
            <Hint label="What the tags mean" note={COMPOUND_TAGS_HINT} />
          </h2>
          <p className={styles.sectionHint}>
            Every compound the model file holds outside its polymer chains, except water. Tags
            come from this entry&apos;s Ligands and Cofactors lists.
          </p>
          <ModeledCompoundList view={model.compounds} />
        </section>
      ) : null}

      {entities.length > 0 ? (
        <section className={styles.section}>
          <h2 className={styles.heading}>Macromolecules</h2>
          {/* Said out loud because the page is otherwise entirely about one
              model, and this table is the one thing on it that is not. */}
          <p className={styles.sectionHint}>
            The same in every model of this entry.
          </p>
          <PolymerEntities views={entities} artifacts={artifacts} />
        </section>
      ) : null}

      {/* What this model was made from and what came out of it, by level. It
          had a tab of its own, which cost a click to answer "what files are
          here" -- a question a summary should already answer. Datasets kept
          elsewhere come first: they are links out, not files we hold. */}
      {hasFiles || relatedDatasets.length > 0 ? (
        <section className={styles.section}>
          <h2 className={styles.heading}>Data</h2>
          {relatedDatasets.length > 0 ? (
            <RelatedDatasets datasets={relatedDatasets} />
          ) : null}
          {hasFiles ? <DataTable entities={dataEntities} /> : null}
        </section>
      ) : null}
    </div>
  );
}

function ObsoleteBanner({ notice }: { notice: ObsoleteNotice }) {
  return (
    <p className={styles.obsolete} role="note">
      Obsoleted by the PDB{notice.date ? ` on ${notice.date}` : ""}.
      {notice.successors.length > 0 ? (
        <>
          {" "}
          Superseded by{" "}
          {notice.successors.map((successor, index) => (
            <span key={successor.pdbId}>
              {index > 0 ? ", " : null}
              {successor.external ? (
                <a href={successor.href} target="_blank" rel="noreferrer">
                  {successor.pdbId}
                </a>
              ) : (
                <Link href={successor.href}>{successor.pdbId}</Link>
              )}
            </span>
          ))}
          .
        </>
      ) : null}
    </p>
  );
}

function firstHalf(facts: MetadataFact[]): MetadataFact[] {
  return facts.slice(0, Math.ceil(facts.length / 2));
}

function secondHalf(facts: MetadataFact[]): MetadataFact[] {
  return facts.slice(Math.ceil(facts.length / 2));
}

function shot(model: SummaryModel) {
  return model.previewURL ? (
    // eslint-disable-next-line @next/next/no-img-element
    <img src={model.previewURL} alt="" />
  ) : (
    <ImagePlaceholderIcon size={40} />
  );
}
