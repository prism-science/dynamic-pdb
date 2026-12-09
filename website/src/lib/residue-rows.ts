import type { ResidueData, ResidueDataSources } from "@/lib/api/entries";

/**
 * Whether the stored whole-residue B-factors follow the rule the board draws
 * B by: Dynamic PDB computed them from this model's file as the
 * occupancy-weighted mean over heavy atoms (weighted_mean), every conformer
 * and, for an ensemble, every member pooled. Then the stored value is drawn
 * rather than worked out again in the browser, so the board, the API and the
 * downloads give one number. The archive's B (RCSB's OWAB) is another rule
 * and is never drawn as the board's B-factor.
 */
export function storedBFactorIsWeightedMean(
  sources: ResidueDataSources | undefined,
): boolean {
  const bIso = sources?.b_iso;
  return (
    bIso?.source === "computed" &&
    bIso.definitions?.whole_residue === "weighted_mean"
  );
}

/**
 * The residue rows that describe whole residues.
 *
 * A model's residue_data gives each residue one whole-residue row (no
 * label_alt_id) and, for a split residue, one conformer row per alternate
 * location. A conformer row holds that conformer's own B-factor and occupancy,
 * so it must never stand in for the residue: a row of the board draws one value
 * per residue, from the residue's whole row.
 *
 * Rows stored before conformer rows existed may give a residue no whole row;
 * its first row stands in then, as it always did. Rows keep their order.
 */
export function wholeResidueRows(rows: ResidueData[]): ResidueData[] {
  const chosen = new Map<string, ResidueData>();
  for (const row of rows) {
    const key = residueIdentity(row);
    const current = chosen.get(key);
    if (current === undefined || (isConformerRow(current) && !isConformerRow(row))) {
      chosen.set(key, row);
    }
  }
  const kept = new Set(chosen.values());
  return rows.filter((row) => kept.has(row));
}

/** The row that describes the whole residue at a label_seq_id, or the first
 *  row there when none does. */
export function wholeResidueRowAt(
  rows: ResidueData[],
  position: number,
): ResidueData | undefined {
  const atPosition = rows.filter((row) => row.label_seq_id === position);
  return atPosition.find((row) => !isConformerRow(row)) ?? atPosition[0];
}

function isConformerRow(row: ResidueData): boolean {
  return row.label_alt_id !== undefined && row.label_alt_id !== "";
}

/** A residue's chain, number, type and author number with its insertion code:
 *  what its whole-residue row and its conformer rows share. The author number
 *  keeps apart two residues the sequence panel draws at one position (52 and
 *  52A, sequence-tracks.ts residueDataOnSequence). */
function residueIdentity(row: ResidueData): string {
  return [
    row.label_asym_id,
    row.label_seq_id,
    row.label_comp_id ?? "",
    row.auth_seq_id ?? "",
    row.pdbx_pdb_ins_code ?? "",
  ].join("\u0000");
}
