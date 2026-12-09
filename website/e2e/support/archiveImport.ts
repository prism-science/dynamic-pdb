import { spawnSync } from "node:child_process";
import path from "node:path";

import { backendEnvironment, stack } from "./stack";

// Runs the archive import job (backend/cmd/archive-import-job), which
// `make browser-stack` builds with the backend, against the browser stack: its
// database, the S3 stand-in and the fake RCSB. The backfill runs over the window
// the fake's summaries are released in.

const backendDirectory = path.join(__dirname, "../../../backend");

/**
 * Runs one backfill of the archive import. It throws with what the job logged
 * when the job fails or any entry of the run failed.
 */
export function runArchiveImportBackfill(): void {
  const result = spawnSync(path.join(backendDirectory, "bin/archive-import-job"), ["-mode", "backfill"], {
    cwd: backendDirectory,
    env: {
      ...process.env,
      ...backendEnvironment(),
      DYNAMIC_PDB_RCSB_SEARCH_URL: `${stack.rcsbURL}/__import/search`,
      DYNAMIC_PDB_RCSB_GRAPHQL_URL: `${stack.rcsbURL}/__import/graphql`,
      DYNAMIC_PDB_ARCHIVE_IMPORT_BACKFILL_ENABLED: "true",
      DYNAMIC_PDB_ARCHIVE_IMPORT_BACKFILL_RELEASED_FROM: "2026-11-01",
      DYNAMIC_PDB_ARCHIVE_IMPORT_BACKFILL_RELEASED_TO: "2026-11-30",
    },
    encoding: "utf8",
    stdio: ["ignore", "ignore", "pipe"],
    timeout: 120_000,
  });
  if (result.error) {
    throw result.error;
  }
  const report = result.stderr.split("\n").find((line) => line.includes("archive import finished")) ?? "";
  if (result.status !== 0 || !/ failed=0( |$)/.test(report)) {
    throw new Error(`the archive import backfill failed (exit ${result.status}):\n${result.stderr}`);
  }
}
