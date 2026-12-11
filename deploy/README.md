# dynamic-pdb deployment

This chart deploys the Dynamic PDB backend, website, Flyway migrations, the S3
proxy that serves CLI release artifacts, the MMseqs similarity job, the
artifact checksum job, the model compounds job, the archive re-derivation job, and the archive
import job.

## Environments and secrets

One Helm chart and one ApplicationSet deploy both environments. Environment
differences are values in the ApplicationSet matrix; there are no copied
templates or values files.

| Environment | Branch | Release | Namespace | Host | Image tag |
| --- | --- | --- | --- | --- | --- |
| production | `main` | `dynamic-pdb` | `dynamicpdb` | `dynamicpdb.com` | `sha-<commit>` |
| dev | `main` | `dev-dynamic-pdb` | `dev-dynamicpdb` | `dev.dynamicpdb.com` | `dev-sha-<commit>` |

`astera-k3s` creates each namespace and three release-derived secrets:

- `<release>`: database connection fields.
- `<release>-s3-data`: credentials and bucket name for environment data.
- `<release>-s3proxy-aws`: read-only credentials for the environment's CLI release bucket.

The app secret `<release>-backend`, containing `jwt-secret` and
`github-client-secret`, is created manually in each namespace. Production keeps
its existing names; dev uses the same convention with the `dev-` prefix.
The GitHub OAuth app behind the configured client ID must list both exact
callback URLs: `https://dynamicpdb.com/auth/github/callback` and
`https://dev.dynamicpdb.com/auth/github/callback`.

Example app secret:

```sh
kubectl -n dynamicpdb create secret generic dynamic-pdb-backend \
  --from-literal=jwt-secret="$(openssl rand -hex 32)" \
  --from-literal=github-client-secret="<github-oauth-client-secret>"

kubectl -n dev-dynamicpdb create secret generic dev-dynamic-pdb-backend \
  --from-literal=jwt-secret="$(openssl rand -hex 32)" \
  --from-literal=github-client-secret="<github-oauth-client-secret>"
```

## ArgoCD

Apply once:

```sh
kubectl apply -f deploy/appset.yaml
```

The GitHub Actions workflow builds backend, migrations, website, CLI, and
MMseqs job images from `main`. Production images use `sha-<commit>` and
`latest`; dev images use `dev-sha-<commit>` and `dev-latest`. Both ApplicationSet
entries resolve the same `main` branch head and deploy environment-specific
tags for that commit, so CI does not commit image-tag changes back to git.

## MMseqs job

The MMseqs job is deployed as a Kubernetes CronJob. It uses the same database
secret as the backend and stores its local similarity index under a persistent
volume mounted at `/app/.tmp/mmseqs`.

The MMseqs job runs once per day:

```yaml
mmseqsJob:
  enabled: true
  schedule: "0 0 * * *"
  timeZone: Etc/UTC
```

The chart creates a PVC for the MMseqs cache. The default values expect an `ebs-gp3`
storage class and request `16Gi`; override `mmseqsJob.cache.storageClassName`
and `mmseqsJob.cache.size` if the cluster uses different storage.

To run it manually:

```sh
kubectl -n dynamicpdb create job --from=cronjob/dynamic-pdb-mmseqs-job dynamic-pdb-mmseqs-job-manual-$(date +%s)
```

For dev, use namespace `dev-dynamicpdb` and CronJob
`dev-dynamic-pdb-mmseqs-job`.

## Infrastructure prerequisites

`astera-k3s` provides the shared `dynamicpdb.com` wildcard edge and isolated
state for both environments:

- Route 53 hosted zone lookup or records for `dynamicpdb.com`.
- ACM certificate and ALB listener coverage for `dynamicpdb.com` and
  `dev.dynamicpdb.com`.
- A route from that ALB to the shared Traefik public NodePort.
- Separate production/dev RDS instances, data buckets, IAM users, Kubernetes
  secrets, and CloudFront distributions (`files.dynamicpdb.com` and
  `dev-files.dynamicpdb.com`).

Each data bucket allows browser multipart uploads from its application origin:

- production origin: `https://dynamicpdb.com`
- dev origin: `https://dev.dynamicpdb.com`
- allowed methods: `GET`, `HEAD`, `PUT`
- allowed headers: `*`
- exposed headers: `ETag`

## CLI releases

Tag pushes matching `v*` run `.github/workflows/release.yml`. The workflow
cross-compiles the CLI, uploads immutable archives and `checksums.txt` under
`releases/<tag>/` in the production and dev release buckets, then updates
`releases/latest.txt`, `install.sh`, and `config/dynamic-pdb.yaml` in both.

The chart routes `/install.sh`, `/releases/*`, and `/config/*` to s3proxy, so
each environment serves the same immutable release artifacts from its own
bucket and read-only credentials. Users can install with:

```sh
curl -fsSL https://dynamicpdb.com/install.sh | bash
```

## Archive re-derivation job

The archive re-derivation job (T1-C2) fills in what the C1 migrations could not for archive
entries. From the first 4 MiB of each entry's RCSB mmCIF, the same bytes the entry sync reads,
it derives the entry's ligands, cofactors, their decision record (`compound_sources`) and the
glycan descriptors, and its polymer entities' mutations in UniProt numbering. It changes the
active revision in place, without a new revision, and logs the old and new values in
`archive_rederivations`, so `backend/migrations/inventory/revert_archive_rederivation.sql` can
put them back. It runs `/app/archive-rederive-job` from the backend image and uses only the
backend's database secret.

Lists a person set are kept: lists without a decision record, or marked `depositor` in
`field_sources`. Mutations a person typed are kept too. An entry with a revision in review is
skipped and tried again on the next run, since a draft made before the change would drop it when
it is activated. A file that cannot be downloaded is tried on three runs, then left `failed`. A
head that ends before the coordinates gives `skipped_incomplete_file` and is not tried again.

Each run takes pages of 200 revisions, downloads 4 files at a time, and writes each entry in its
own transaction. After each page it pauses as long as the page's writes took, so the database is
at most about half busy with this. Runs stop taking pages after 50 minutes and are stopped after
55; `maxEntriesPerRun` caps the revisions one run looks at (`0` means no cap). The job's
statements may run for `statementTimeout` (30 seconds) instead of the backend's 10.

It is on only for a planned run, and off otherwise. Prod's run went through all 73,074 archive
revisions on 2026-11-03, in four hourly runs, and the job is off again. A prod run starts with a
dry run, which logs what would change in rows marked `dry_run` and changes nothing else:

```yaml
archiveRederiveJob:
  enabled: true
  dryRun: true
  maxEntriesPerRun: 1000
```

## altloc_fraction recompute

`/app/altloc-recompute`, from the backend image, gives the active models of one type
(`--model-type Deposited` or `Multiconformer`) the coordinate index's `altloc_fraction`: residues
with 2 or more conformers ÷ residues of the model's primary file (`multi_conformer_residues /
residues` of its counted set), the rule uploads use since lib/cif 1.5.1. Deposited models had no
value; stored Multiconformer values came from older upload rules (any atom with any altloc
letter, hydrogens included). It reads only the database and uses only the backend's database
secret.

It runs two ways:

- **The `altloc-recompute-job` CronJob** (`altlocRecomputeJob`, on for dev and production; see
  "Switching it on" below): daily, with `--apply --model-type Deposited`. It gives new Deposited
  models their value once the coordinate index has counted their file, and gives it back to a model whose file an archive sync replaced:
  that sync's revision drops the old file's value. Each run changes at most `limit` models, but
  reads the metadata of every active Deposited revision to compare (about 0.65 GB on prod).
- **By hand, as a Kubernetes Job,** for the first fill of each type and for `--restore`.

What a run does:

- **What it writes.** A model whose stored value differs gets a new revision, made and activated
  in one transaction as the archive sync makes one: the active revision copied with the new value,
  its artifact, run and metric links and field sources, created by the system user, with a change
  summary that gives the old and new values. The old revision is archived. Frozen selections keep
  the revisions they froze. Under the entry's lock it checks again that the listed revision is
  still active with the listed value, that its file's counts give the same value, and that no
  revision waits for review; otherwise it leaves the model (`changed_meanwhile` or `in_review`)
  for the next run.
- **What it leaves.** A model whose file has no counted set of the current count version (not
  read, failed, read without counts, an ensemble's frames such as a multi-model NMR file), counts
  no residues, or that has a revision waiting for review, is left as it is and logged with the
  reason. A rerun skips the models already at the index's value. Models of other types, and the
  models of deleted entries, are not looked at.
- **Flags.** `--model-type` is required. Without `--apply` it writes nothing and reports what it
  would change (the first 20 changes one by one). `--limit N` changes at most N models (`0`: no
  cap), `--rate` at most that many a second (5), `--page-size` revisions per listing (500). Only
  one run works at a time.
- **Logs.** `altloc recompute started`, one `altloc recompute model changed` per change (`old`,
  `new`), `altloc recompute model left as it is` (`outcome`), and `altloc recompute finished` with
  `model_type`, the count of each outcome, `metadata_bytes` (the stored metadata of the changed
  models: about what their new revisions add to the database) and `change.*`, the changes
  bucketed by new − old. A stopped run (signal, deadline, error) logs its finished line too, with
  `stopped_by=error`.
- **Size and WAL.** A new Deposited revision adds about 11 kB to the database and writes about
  51 kB of WAL; a Multiconformer one about 2 kB and 42 kB. WAL is mostly full-page images of index
  pages (measured on a clone of the prod copy, 5-minute checkpoints): about 75 MB per checkpoint
  at 5 changes a second. `--rate` is the lever.
- **Side effects.** The default model list is ordered by revision creation, so recomputed models
  move to its end, as after an archive sync revision. Entry pages show one more revision per
  model. The coordinate index's requeues look at the new revisions' files and queue none (same
  file, entries and type).
- **Rollback.** `--apply --restore --model-type <type>` gives each model of that type whose
  active revision the recompute made its value from before again (the archived revision's), as a
  new revision. Published revisions cannot be made active again, so a rollback goes forward. A
  stopped run leaves only whole changes: each model is its own transaction. It undoes one layer:
  a model the recompute changed twice (say, by the CronJob after a count-version change) gets the
  value from before the latest change, and a second restore finds nothing more to undo. Switch the
  CronJob off before a restore, or its next run sets the values again.

### Switching it on

The CronJob exists where `altlocRecomputeJob.enabled` is true and the environment
(`backend.configProfile`, set per environment by `deploy/appset.yaml`) is listed in
`altlocRecomputeJob.environments`. Dev and production share `values.yaml`, so the list is what
keeps them apart. Any name other than `dev` or `production` fails the render.

It is on for dev and production (`environments: [dev, production]`), after the first fill of
both types in each environment. Dev came first, in its own PR; its first scheduled run changed
nothing, as expected after the fill. A first run on production should change few models: those whose file
an archive sync replaced, or new Deposited models counted, since the fill.

To run it now instead of waiting for 03:15 UTC (it shares the hand runs' lock, so a hand run must
not be working):

```sh
kubectl -n dynamicpdb create job --from=cronjob/dynamic-pdb-altloc-recompute-job \
  dynamic-pdb-altloc-recompute-job-manual-$(date +%s)
```

On dev, use namespace `dev-dynamicpdb` and the `dev-dynamic-pdb-` names. Its
`altloc recompute finished` line gives the count of each outcome. To stop it at once, before a
chart change reaches the cluster:

```sh
kubectl -n dynamicpdb patch cronjob dynamic-pdb-altloc-recompute-job -p '{"spec":{"suspend":true}}'
```

The lasting stop is a PR that removes the environment from the list; the CronJob is then pruned.

## Coordinate file refresh

`/app/coordinate-refresh`, from the backend image, gives each Deposited model whose RCSB coordinate
file failed its checksum the file RCSB serves now. Those files were described at the archive load
(sha256 and size of the bytes then), RCSB reissued them before the checksum job copied them, and
the checksum job keeps no copy of a mismatch, so these models have no stored file: no coordinate
index set, no conformer counts, no `altloc_fraction`, no model RSCC. It is a one-off, run by hand
as a Kubernetes Job with the backend's database secret, like the altloc recompute's hand runs. It
reads RCSB (`data.rcsb.org` for the entry, `files.rcsb.org` for the file) and writes only the
database.

What a run does:

- **What it lists.** Active Deposited models of active entries whose primary file is a model file
  with checksum `mismatch`, in model ID order. A refreshed model links a new file, which is not a
  mismatch, so a rerun no longer lists it.
- **What it reads.** Per model: the RCSB entry (its revision history, groups and categories) and
  the whole coordinate file, streamed once for its sha256 and size; its head gives the file's own
  latest version (`_pdbx_audit_revision_history`).
- **What it writes.** One new revision per model, made and activated in one transaction as the
  archive sync makes one, created by the system user: the active revision copied with a new
  artifact in the old file's place (same name, URL, format and metadata, plus `archive_version`,
  and the sha256 and size of the bytes the run read) as its primary file, and its other links, run
  and metric links, values and field sources kept. `altloc_fraction` is dropped, as after a sync
  file swap. The change summary starts `Coordinate file refreshed from RCSB version …` and names
  the revision groups since the copy and the old sha256. The previous revision keeps the old
  artifact and its mismatch. Under the entry's lock it checks again that the listed revision is
  still active and that no revision waits for review.
- **What follows.** The checksum job verifies and copies the new file (within about an hour);
  the coordinate index reads the copy; the daily altloc recompute gives the model its value; the
  model RSCC queue takes it again (another coordinate file). The archive sync recognizes the refreshed
  file: when RCSB's last "Atomic model" change is at or before the file's `archive_version`, it
  applies the version's values without replacing the file again.
- **What it leaves.** A model whose file and entry name other latest versions
  (`version_disagrees`: RCSB is mid-update), whose file matches its declared sha256 again
  (`matches_again`), that RCSB no longer serves (`rcsb_not_found`), whose file is not RCSB's
  coordinate file (`not_rcsb_file`), that has a revision waiting for review (`in_review`), or
  that changed while the run read RCSB (`changed_meanwhile`). A model whose coordinates RCSB changed
  since the copy (an "Atomic model" group or an `atom_site` category, of the structure model, on
  or after the day of the copy) is held (`atom_site_changed`) unless `--include-atom-site-changed`.
  RCSB errors other than 404 are `failed`, logged with the error; the run goes on.
- **Flags.** Without `--apply` it writes nothing and reports what it would do. `--limit N`
  refreshes at most N models (`0`: no cap), `--rate` examines at most that many models a second
  (2; each costs two RCSB requests), `--page-size` models per listing (200), `--pdb-ids` limits the
  run to a comma-separated list (a pilot). Only one run works at a time.
- **Logs.** `coordinate refresh started`, one `coordinate refresh model` per model (`outcome`,
  `pdb_id`, `declared_sha256`, `file_sha256`, `rcsb_version`, `versions_since_copy`,
  `groups_since_copy`, `categories_since_copy`, `atom_site_changed`, `sync_version_behind`),
  one `coordinate refresh split` per combination of revision groups since the copy (models,
  `atom_site_changed`, `would_refresh` or `refreshed`), and `coordinate refresh finished` with the
  count of each outcome. `sync_version_behind` counts the models whose data-sync job applied an
  older version: the sync catches them up on its next visit.
- **Size and time.** Measured on a clone of the prod copy: a refresh adds about 12 kB to the
  database and writes up to about 230 kB of WAL (56 refreshes right after a checkpoint, so mostly
  full-page images). A dry run over 3,280 models took 41 minutes, reading about 2.2 GB from RCSB
  (median file 0.5 MB); RCSB's speed, not `--rate`, set the pace.
- **Stop and rollback.** Delete the Job; each model is its own transaction. There is no restore:
  the previous file is one RCSB no longer serves and we never copied, so it stays in the history
  on the previous revision.

## Archive import job

The archive import job adds PDB entries released after the initial load. Each run lists the
entries RCSB released in a window (RCSB Search, all methods), reads their method, structure-factor
flag, resolution, status and related entries (RCSB GraphQL, 100 at a time), and judges each
against the inclusion rule in `backend/config/<env>.yml` (`archive_import.rule`; by default X-ray
diffraction, structure factors deposited, resolution below 2.0 Å). It runs
`/app/archive-import-job -mode weekly|backfill` from the backend image with the database secret
and the S3 secret (each new entry's thumbnail is copied into the bucket).

- An entry that qualifies and is not held is created as an **active entry with its active
  Deposited model**, as the system user, from the same builders the 7–14 day sync uses, so its
  values are what a sync would give. Its FASTA file, polymer entities, residue data, metrics and
  search rows are written in one transaction with its ledger row, and the entry and its model are
  scheduled for the sync with the RCSB version they were built from. The checksum, coordinate
  index, model compounds and mmseqs jobs pick the new files up on their own.
- A re-refinement of an entry we hold (`_pdbx_database_related` content type `re-refinement`) is
  filed as an **in-review Deposited model of that entry**, whatever the rule says. It shows in
  `/review`; approving it is refused until the grouping rules ship, rejecting it works. When the
  same run adds the original, the re-refinement is decided after it (an original listed later is
  moved into the re-refinement's page of 100 IDs, along a chain of re-refinements too), and filed
  under it. While the original's import fails and is tried again, the re-refinement is `failed`
  too and is tried again with it.
- An entry an active or in-review entry or model already names is never written
  (`already_held`), so values a depositor typed are never changed. One held only by a revision in
  review is judged again by the next run that lists it, since a reviewer may reject that revision.
- An entry RCSB no longer serves as released is `skipped_rule` with reason `not_released`.

Every decision is a row in `archive_import_items` (one per PDB ID, the latest decision), and every
run a row in `archive_import_runs`, plus one `archive import finished` log line with the same
counts. A PDB ID is decided once: added, filed, held by an active entry or model, or skipped by
the same rule. A failure is tried on the next runs, three times in all, even when the run's window
no longer lists it (so `listed` and `previously_decided` leave those out). A changed rule judges
again the skipped entries a run lists. The weekly run lists only its own window, so after a rule
change, entries released before it are judged again by a backfill over their release window
(capped per night, like any backfill).

Two modes, each its own CronJob in `values.yaml` (`archiveImportJob`) and its own switch in
`backend/config/<env>.yml`:

- **weekly**: Wednesdays 02:15 UTC, after the PDB's release. Its window runs from 14 days before
  the end of the last complete weekly window to today, never before `first_release_date` (the
  switch-on date), so it never backfills. It has no entry cap; a run takes no new page after
  `run_for` (110 minutes) and the next run goes on.
- **backfill**: nightly 23:15 UTC over `released_from`..`released_to`, oldest first, at most
  `max_entries_per_run` (1,000) new entries a run. On for the planned backfill only.

The two modes share one database lock, so they never run at once. Both are off in every
environment. A CronJob that is rendered while its mode is off in the env config logs
`archive import disabled` and exits. Switch-on order: dev weekly, then production weekly, then the
backfill, each in its own PR. A first run on an environment is a dry run (`dry_run: true`), which
writes ledger rows marked `dry_run` and nothing else. It decides as the real run would: a
re-refinement of an entry it would add is `held_rerefinement`, with no `entry_id` yet:

```yaml
archive_import:
  weekly:
    enabled: true
    dry_run: true
    first_release_date: "YYYY-MM-DD"
```

Read the runs and the decisions:

```sql
select mode, dry_run, released_from, released_to, status, listed, previously_decided,
       added, skipped_rule, held_rerefinement, already_held, failed, error, started_at, finished_at
from archive_import_runs order by started_at desc limit 10;

select outcome, reason, count(*) from archive_import_items
where not dry_run group by outcome, reason order by outcome, reason;

select pdb_id, attempts, error from archive_import_items where outcome = 'failed' order by pdb_id;
```

Stop a run's mode when any of these happens while it runs; the storage alarm fires at 5 GB free:

- RDS `FreeStorageSpace` falls below 5.5 GB, or `TransactionLogsDiskUsage` passes 1.5 GB;
- the API's p95 latency or its 5xx rate goes up;
- the job log shows RCSB answering 429.

The production backfill waits for the larger database disk. To stop a mode at once, before the
config change reaches the cluster: suspend its CronJob (`weekly` or `backfill`) so no new run
starts, delete the running Job (the one with `0/1` completions), then set the mode's
`enabled: false`. A run reads its config only when it starts, so the config change alone does not
stop it. The deleted Job's run stops on SIGTERM: the entry it was writing rolls back, and the run
is recorded `failed`.

```sh
kubectl -n dynamicpdb patch cronjob dynamic-pdb-archive-import-backfill -p '{"spec":{"suspend":true}}'
kubectl -n dynamicpdb get jobs | grep archive-import-backfill
kubectl -n dynamicpdb delete job <the running job's name>
```

Rollback: `enabled: false` for the mode in `backend/config/<env>.yml`. Entries the job added stay;
they are archive entries like the others and the sync keeps them current. `archive_import_items`
names each one (`outcome = 'added'`, `entry_id`, `model_id`). The two tables are new and nothing
references them, so they can stay when the code is rolled back.

## Checksum job

The checksum job computes the sha256 and size of every artifact's bytes and records the
result in `artifact_checksums`: `verified`, `mismatch` or `failed`. It keeps a copy of each
verified external file (such as an RCSB file) up to `copyLimitBytes` in the data bucket. It runs
`/app/checksum-job` from the backend image, so it needs no image of its own, and it uses the
backend's database and `-s3-data` secrets.

Each verified or mismatch row also records its copy status, which the API returns as
`checksum.copy_status`. Pending and failed rows have none.

When an external file can't be read, the job sends its server one HEAD request (same per-host
limit) and keeps the reported `Content-Length` in `source_size_bytes`, with
`source_size_checked_at`. That way archives can list the size of a file they link (researchers'
Q9: sizes are never estimated). The job skips it for a landing page, an HTML answer, or no usable
length, and a later try without an answer keeps the earlier size. A verified or mismatch row has
its size from the bytes, and B1b's trigger keeps it.

| Copy status | Meaning |
|---|---|
| `copied` | Our copy of the external file is at `stored_uri`. |
| `own_storage` | The file is in our bucket already, so it needs no copy. |
| `over_limit` | The external file is larger than `copyLimitBytes`. It is still hashed; only its link is kept. |
| `mismatch` | The bytes differ from the declared sha256 or size, so the copy was discarded. |
| `copy_failed` | The copy could not be started or stored. The reason is in the job's log; the row is not checked again. |
| `copy_off` | Copying external files is turned off (`checksum::copy_external: false`). |

A URL that answers with an HTML page, such as the landing page a DOI resolves to, is `failed`
at once with "landing page, not a file". The job takes a response as a page when its
Content-Type is `text/html` or `application/xhtml+xml`, or when its body starts with
`<!doctype html` or `<html`. The real files send other types: `chemical/x-cif` from
`files.rcsb.org/download`, `text/x-fasta` from `www.rcsb.org/fasta`. Files in our own bucket
are read from S3, not over HTTP.

The copy limit is `checksumJob.copyLimitBytes`, 1 GiB (`1073741824`), the same as the upload
limit. The researchers asked for 2 GB on 2026-10-29 and have not yet said whether they mean it
(question A). Their answer changes only this value: 1 GB is `1000000000`, 2 GB is `2000000000`
and 2 GiB is `2147483648`. A new limit applies to files checked from then on; files already
recorded as `over_limit` keep that status.

The migration that added the copy status (2026-10-29) filled it in for the rows already checked.
Verified external files without a copy, whose reason was never stored (a few hundred on prod),
went back to pending, so the next run reads them again and records why.

Each run first adds a pending row for every artifact that has none, 2000 artifacts per
statement, and after each statement pauses as long as it took, so the database is at most
about half busy with this. The first run does this for all of prod's ~568,000 artifacts. As
one statement it ran over 5 minutes on prod and slowed the API, so it must stay in pages.
The job's statements may run for `statementTimeout` (30 seconds) instead of the backend's 10.

On 2026-10-27 at 22:04 UTC prod's database stalled on WAL writes, and the job was paused. The
RDS metrics showed why: the instance, then a db.t4g.micro, had used up its EBS burst balance
(`EBSByteBalance%` and `EBSIOBalance%` fell from about 65% to 0 during that evening's fills).
Prod has run on a db.t4g.small since 22:58 UTC that day, with both balances at 100%, and the
first fill is done, so later runs only read `artifacts` to find missing rows.

Each hourly run stops claiming files after 50 minutes and is stopped after 55;
`maxFilesPerRun` caps the files one run checks (`0` means no cap). The job came back on
2026-10-30 with a cap of 5000. That first run took 9.5 minutes (about 530 files a minute),
found nothing missing in 7 seconds and raised the API's p95 from about 29 to 37 ms, so the cap
is now 15000: about 28 minutes a run, and the ~290,000 files left take about 20 runs. If
either EBS balance falls below 50% during a run, or the API slows down, lower the cap again:

```yaml
checksumJob:
  enabled: true
  maxFilesPerRun: 5000
```

To stop it at once, before a chart change reaches the cluster:

```sh
kubectl -n dynamicpdb patch cronjob dynamic-pdb-checksum-job -p '{"spec":{"suspend":true}}'
```

To run it manually:

```sh
kubectl -n dynamicpdb create job --from=cronjob/dynamic-pdb-checksum-job dynamic-pdb-checksum-job-manual-$(date +%s)
```

## Model compounds job

The model compounds job reads every model file uploaded to our bucket and stores the compounds
it models (every copy outside the polymer chains, water excepted) in
`modeled_compound_records`, one set per artifact in `modeled_compound_sets`
(`lib/cif` `ReadModeledCompounds`, T3-M). It runs `/app/model-compounds-job` from the backend
image every 5 minutes and reads one file at a time, so a large file never takes CPU from the
API pods. A new upload gets a pending set when its artifact is created; each run also gives
one to any model file of the last 48 hours that has none (an upload an older backend stored
during a deploy). Archive models, whose files are on files.rcsb.org, get none until the archive
switches below are on; then the job reads the checksum job's copy of each file.

Model files stored before the job existed (on prod about 152,000 qFit and ensemble-refinement
models, 1.6 TB, from the August 2026 bulk import) get their sets only when
`modelCompoundsJob.historicalFill` is on. It only queues them: each run pages through every
artifact, 2,000 per statement, pausing as long as each page took, as the checksum job does, and
it repeats that scan on every run while it is on. It ran on 2026-11-02: the first run with it
(10:35 UTC) queued all 152,442 files in about 40 seconds, and it was turned off again. Runs
read 100 files each at first, in 26 to 31 seconds with no failures; on 2026-11-02 the cap went
to 500 files a run, about 6,000 an hour, so the ~145,000 files still queued take about a day.
On 2026-11-03, with about 20,000 left, the cap was removed (`maxFilesPerRun: 0`): a run then
read for all 4 claim minutes, about 880 files, and the queue was empty at 16:01 UTC. The cap is
back at 500. A run stops claiming files after 4 minutes, so a run of large files reads
fewer. To queue files
again, for example after another bulk import:

```yaml
modelCompoundsJob:
  historicalFill: true
```

A run's `model compounds job started` line shows `historical_sets_added`. Turn
`historicalFill` off as soon as a run shows 0; reading goes on from the queue. A run's log is gone once the next
run finishes (`successfulJobsHistoryLimit: 1`), so read it within 5 minutes or in Loki. Follow
the reading with:

```sql
select status, count(*) from modeled_compound_sets group by 1;
```

Prod's RDS has 20 GB of storage and does not grow by itself. If either RDS EBS balance falls
below 50% or free storage below 5 GB, stop the job with `modelCompoundsJob.enabled: false`,
and until that deploys:

```sh
kubectl -n dynamicpdb patch cronjob dynamic-pdb-model-compounds-job -p '{"spec":{"suspend":true}}'
```

A file is retried after 10 and 20 minutes, then marked `failed` with the reason in
`last_error`; so is a file whose read ended the job three times (out of memory or time). Job alerts are muted for this namespace, so check failures with:

```sql
select artifact_id, attempts, last_error from modeled_compound_sets where status = 'failed';
```

To read a file again (for example after a parser change), set its set back to pending:

```sql
update modeled_compound_sets set status = 'pending', attempts = 0, next_attempt_at = now()
where artifact_id = '<artifact id>';
```

To run it manually:

```sh
kubectl -n dynamicpdb create job --from=cronjob/dynamic-pdb-model-compounds-job dynamic-pdb-model-compounds-job-manual-$(date +%s)
```

### Archive model files

Archive models keep their file's URI on files.rcsb.org, but the checksum job copies each file
into our bucket. Two switches let the job read those copies, with the same reader as uploads
(T3-M2). They are in `backend/config/<env>.yml`, not in `values.yaml`, so dev can go first:
dev and prod share this chart's values.
Both went on for dev and prod on 2026-11-03. `archive_fill` is off again since its fill finished;
`archive_files` stays on.

```yaml
compounds:
  archive_files: true  # each run's 48-hour window also takes archive files once they are copied
  archive_fill: false  # when on, each run tops the queue up to maxFilesPerRun with older copies
```

- `archive_files` stays on. New archive files (a new entry, a weekly sync, a T3-C coordinate
  file) are queued by the first run after the hourly checksum job has copied them.
- `archive_fill` catches up on files copied before `archive_files` was on (about 73,000 on prod).
  It needs `archive_files` and a `maxFilesPerRun`. Each run tops the queue up to
  `maxFilesPerRun`, never more, so an upload saved during the fill waits about one run. Like the
  historical fill, each run pages through every artifact from the start, 2,000 per statement,
  pausing as long as each page took. At 500 files a run the fill takes about 12 to 13 hours;
  at `maxFilesPerRun: 1500` a run reads as many as its 4 claim minutes allow (about 1,150
  archive files), about 5 hours for prod's ~73,000.
  Turn it off, and `maxFilesPerRun` back to 500, once a run's `started` line shows
  `archive_sets_added=0` and nothing is pending.
- A file the checksum job kept no copy of (`over_limit`, `mismatch`, `copy_failed`,
  `copy_off`) gets no set: the API reports `not_stored`, as before.
- A run's `model file read` lines say `read_from=checksum_copy` for archive files.
- The job never changes a model revision. The page shows the file's compounds once a set is
  done, and keeps RCSB's `nonpolymer_bound_components` (the model's `ligands`) until then.

The stop rules above apply. Switching `archive_files` and `archive_fill` off stops new archive
sets; the few already queued are still read. To take the archive sets out again (the API answers
`not_stored` at once; search keeps the file's compound IDs until each entry is indexed again):

```sql
begin;
create temp table archive_sets on commit drop as
  select sets.artifact_id
  from modeled_compound_sets sets
  join artifacts on artifacts.id = sets.artifact_id
  where artifacts.uri like 'https://files.rcsb.org/%';
delete from modeled_compound_records where artifact_id in (select artifact_id from archive_sets);
delete from modeled_compound_sets where artifact_id in (select artifact_id from archive_sets);
commit;
```

One transaction is enough: 1,000 sets took 0.05 s on the prod copy, so all ~73,000 take seconds.
The parser runs (`runs` named `modeled compound read`) stay. Nothing points at them once their
sets are gone, and deleting them is slow: `metrics.run_id` and `model_revision_runs.run_id` have
no index, so each deleted run scans both tables (1,000 runs took 49 s on the prod copy).

## Model RSCC job

The model RSCC job gives every X-ray model a whole-model RSCC (`metrics.rscc`, CC_mask): the
correlation, over the grid points inside the model's mask, of the model's 2mFo-DFc map (from its
own Fmodel against the measured data, missing reflections filled, map isotropized) and its Fc
map. It runs `/app/model-rscc-job` from the mmtbx job image (`backend/mmtbx/Dockerfile`: the
pinned `cctbx-base` from `backend/mmtbx/environment.yml`, the scripts in `backend/mmtbx/scripts`)
every hour, on `modelRsccJob.parallelism` pods that share one queue. Each pod scores one model at
a time with `backend/mmtbx/scripts/model_rscc.py`, in a subprocess with a time limit and a memory
cap (`modelTimeout`, `modelMemoryLimitMB`), so one huge or stuck model fails alone. A pod refuses
to start when the image's cctbx is not the pinned version.

A model is scored when it is active, its entry is active with structure method `X-ray
crystallography`, and its active revision has a coordinate file and links the entry's deposited
structure factors (`https://files.rcsb.org/download/<PDB ID>-sf.cif`, read from the checksum job's
copy). Each value is stored in a new revision of the model, written like the data sync writes
one, with change summary `Added whole-model RSCC (CC_mask) computed with cctbx <version>`:

- one run `model RSCC (CC_mask)`, software `cctbx` and its version, the exact command, and the
  parameters the script recorded (map type, mask rule and radii, mask point count, resolution
  range, reflections, data block and labels, atoms included (with the protein, water and ligand
  counts), Ensemble members, script SHA-256);
- the run's inputs: the coordinate file and the structure-factor file;
- the run's output: the script's JSON report, `model_rscc.json` next to the model's files in our
  bucket (an L3 `other` artifact), since the provenance rules ask every run for an output; for an
  Ensemble also the per-member residue values (see "Per-residue RSCC");
- one `rscc` metric with the run's software and run id. The revision keeps every other link;
- the per-residue RSCC of the model file, under the same run (see "Per-residue RSCC").

A model's `rscc` is current when it has the pinned software (`software_name` `cctbx`,
`software_version` the pinned version) and its run read both the active revision's coordinate file
and the deposited structure-factor file the revision links. Any other `rscc` is scored again and the
new value replaces it (`Recomputed whole-model RSCC (CC_mask) with cctbx <version>`): one from an
older coordinate file, another program or cctbx version, or without a run. When the current files
give no value (the row ends `no_value`, or `failed` with `timeout`, `memory_limit` or
`script_error`), the job removes the calculator's own `rscc` that its run made from other files
(run `model RSCC (CC_mask)` by the system user, which did not read both current files) in a new
revision of the model, with no run: `Removed whole-model RSCC (CC_mask) computed from earlier files
(no value from the current ones: <reason>)`. A model whose active revision holds such an `rscc`
is queued for it even when it is no longer scored, for example when the revision no longer links
the deposited structure factors the run read; its row then ends `no_value` with that reason. An
`rscc` from elsewhere stays. A row that ends `failed` after three attempts (`download_failed`,
`upload_failed`, `write_failed`, `changed_while_scored`, `input_not_linked`, `lost`) keeps the old
value: the failure is often the write itself.

To count the active models by why they are scored or not (read-only; `scored` are the ones the job
queues once their value is not current):

```sql
select case
         when entry.metadata ->> 'method' is distinct from 'X-ray crystallography' then 'not_xray'
         when revision.primary_artifact_id is null then 'no_model_file'
         when not exists (
           select 1
           from model_revision_artifacts link
           join artifacts data on data.id = link.artifact_id
           where link.model_revision_id = revision.id
             and data.type = 'structure_factors'
             and lower(data.uri) = lower('https://files.rcsb.org/download/'
                 || btrim(entry.metadata -> 'external_refs' ->> 'pdb') || '-sf.cif')
         ) then 'no_deposited_structure_factors'
         else 'scored'
       end as reason,
       count(*)
from models
join model_revisions revision on revision.model_id = models.id and revision.state = 'active'
join entries on entries.id = models.entry_id and entries.state = 'active'
join entry_revisions entry on entry.entry_id = entries.id and entry.state = 'active'
where models.state = 'active'
group by 1 order by 1;
```

The queue is `model_computations` (`kind = 'model_rscc'`). Each run queues the models that need a
value, then its pods claim them one at a time. A row ends `done`, `no_value` (the files cannot
give a value: `model_file_not_stored`, `data_file_not_stored`,
`model_file_not_a_structure`, the script's own reasons such as `no_usable_data`, or, for a model
that changed after it was queued, `entry_not_active`, `model_not_active`, `not_xray`,
`no_model_file` and `no_deposited_structure_factors`) or `failed`
(`timeout`, `memory_limit`, `script_error`, or `download_failed`, `upload_failed`,
`write_failed`, `changed_while_scored`, `input_not_linked` after three attempts, `lost` after three
claims that never came back). A model waits without spending an attempt while a revision of it is
in review (6 hours) or while the checksum job has not read one of its files (1 hour). A model that
got a current value while its row waited (an approved edit brought one) ends `done` with no new
revision; the run's outcomes count it as `already_current`. Each claim carries a `claim_id`, and a
pod records its result only while the row still has it: a pod whose row was reset (the coordinate
file changed) or claimed again (its lease ran out) drops its result, counted as `superseded`, and
the newer claim records the row. Count with:

```sql
select status, reason, count(*) from model_computations where kind = 'model_rscc' group by 1, 2 order by 1, 2;
```

A `no_value` row records the model's and the entry's active revisions its verdict held for
(`model_revision_id`, `entry_revision_id`; when the job wrote a revision for the model, that one).
It goes back to pending when either is no longer active, so a corrected model type or structure
method is scored again, and stays as it is while both are. A `failed` row stays as it is until the
model's coordinate file changes. To score a model again, even when its value is current (for
example after a script change), set its row to `rescore`; the job then replaces the value, and the
finished row clears the flag:

```sql
update model_computations set status = 'pending', reason = null, detail = null, finished_at = null,
  model_revision_id = null, entry_revision_id = null, attempts = 0, next_attempt_at = now(),
  claim_id = null, rescore = true
where kind = 'model_rscc' and model_id = '<model id>';
```

### Per-residue RSCC

The same script run gives each residue of the model an RSCC (#241): the whole-model value's
2mFo-DFc map against the Fc density of the model's atoms at the data's d_min, on the same grid,
over the grid points within wwPDB's (EDS) radius of the residue's non-hydrogen atoms (0.7 Å below
0.6 Å d_min, 0.7 + (d_min - 0.6)/3 up to 3.0 Å, d_min/2 above). A residue is one author chain,
residue number and insertion code, with every altloc conformer's atoms at their own occupancies;
an Ensemble's value pools every member's atoms. The run's parameters record all of it under
`per_residue`.

- The values are stored in `residue_value_sets` with producer `rscc`, under the run and keyed by the
  coordinate file: one row per whole-residue row of the file's own residue rows (producer
  `coordinate_read`, written by the coordinate-index job with `coordinate_index.residue_rows`),
  matched on author chain, residue number, insertion code and residue name. A residue the rows do
  not have (water, a ligand, or a residue no numbering maps) is counted in the set's
  `unnumbered_residues`, and the row's `detail` says how many. Conformer rows get no value.
- A file whose residue rows are not stored yet gets its whole-model value and no set; the row's
  `detail` says `per-residue rscc not stored: the file has no residue rows yet`.
- An Ensemble's per-member values go to a second run output, `residue-member-rscc.csv.gz` (an L3
  `other` artifact, gzip CSV): `PDB_model_num, label_asym_id, label_seq_id, label_comp_id,
  label_alt_id, rscc`, keyed as wwPDB keys its validation rows (`_pdbx_vrpt_model_instance`). The
  stored JSON report names it in `per_residue.per_member_report` and leaves the values out. A run
  without that file (no residue rows yet, or no member row matched one) stores the JSON report as
  the script wrote it, with the members' values in `per_residue.per_member` keyed by author
  numbering.
- A model is queued again, even when its whole-model value is current, while its file has residue
  rows and no current `rscc` set: one from a run with the pinned software that read that file,
  matched to the file's current coordinate read (the set's `read_at` is that read's) or with a value
  for as many residues as that read has rows. So a read that numbers more residues (the entry
  gained the deposited mmCIF that maps them) queues the model once, and a new reader version that
  gives the same rows does not. When that run gives the same whole-model value, the job stores the
  run, its outputs and the set without a new revision of the model (the run is linked to no
  revision); otherwise the value is replaced as above, and the set stored with it. Other structure
  factors make the whole-model value stale, so that rescore rewrites the set too.
- With `residue_data.sources_enabled`, the API returns the values in `residue_data` on the
  whole-residue rows, with `residue_data_sources.rscc` source `computed` (software, run, the
  `per_residue` parameters with the data array, resolution and script), for a revision that links
  every file the set's run read. They replace RCSB's `rscc` on every row of that model, Deposited
  ones included, so a model never returns both; when no row matches a value of the set, the rows
  keep RCSB's. Rows a person sent with their own `rscc` keep it.

To count the files that have residue rows and per-residue RSCC (read-only):

```sql
select producer, count(*) from residue_value_sets group by 1 order by 1;
```

### Switching it on

The job was merged off (`modelRsccJob.enabled: false`), and `backend/config/dev.yml` and
`backend/config/production.yml` keep it in dry runs (`model_rscc.dry_run: true`): a dry run logs
`model rscc dry run` with how many models it would queue and the queue's counts, and writes
nothing.

1. Re-apply `deploy/appset.yaml` (`kubectl apply -f deploy/appset.yaml`), so each environment
   deploys the commit's `dynamic-pdb-mmtbx-job` tag instead of `latest`.
2. Job-on PR: `modelRsccJob.enabled: true`. Both environments run dry.
3. Dev PR: `model_rscc.dry_run: false` in `backend/config/dev.yml`. Check the counts above, a few
   values against the pilot report, and the run's parameters through the API.
4. Production PR, by daytime with deploy watching, once the database has room: each new revision
   takes about 4–5 kB (9.3 kB more for a Deposited model), about 1.7 GB for every X-ray model.
   Run it after the residue-rows fill (see "Residue rows"): each model scored before its file has
   residue rows is scored once more when they arrive, to store its per-residue values.

Stop it with `modelRsccJob.enabled: false`, and until that deploys:

```sh
kubectl -n dynamicpdb patch cronjob dynamic-pdb-model-rscc-job -p '{"spec":{"suspend":true}}'
```

A run's log ends with `model rscc job finished` and its outcomes by status and reason. To run it
manually:

```sh
kubectl -n dynamicpdb create job --from=cronjob/dynamic-pdb-model-rscc-job dynamic-pdb-model-rscc-job-manual-$(date +%s)
```

### MolProbity calculator

With `molprobity.enabled: true` in `backend/config/<env>.yml`, the model RSCC job's pods also give
every model a MolProbity score (`metrics.molprobity_score`), and a clashscore
(`metrics.clashscore`) to every model that has none and is not an archive model (model type
`Deposited`, or origin `archive`): an archive model's clashscore is the archive sync's to write,
from RCSB. An Ensemble is scored per member, the researchers' rule: each MODEL record alone, at
occupancy 1 (Ensemble refinement writes members at 1/N, which a PDB file writes as 0.00 above 200
members), and the model's values are the means over
the members with equal weights. The run's parameters say so (`ensemble.aggregation`), and its
report file holds each member's values by PDB model number with their spread. An Ensemble whose
members are not MODEL records (`ensemble_without_model_records`), or with a member of mixed
occupancies (`member_occupancy_mixed`), gets no value. In the pilot, 67-member Ensembles took 76 to
94 s on one CPU, inside the same caps.
The values come from `backend/mmtbx/scripts/molprobity.py` with the pinned cctbx, Reduce and Probe
(built into the same image), with the RSCC's time and memory caps. Reduce puts hydrogens at
nuclear positions for `NEUTRON DIFFRACTION` entries and at electron-cloud positions for X-ray,
cryo-EM and electron crystallography entries and for entries that state no method; any other
method gets no value (`unsupported_method`).

A value from elsewhere (an archive, a depositor, an upload: any metric not made by the
calculator's run) is never replaced. The calculator's own value is current while it has the
pinned software and its run read the active revision's coordinate file; any other is scored again
and replaced (`Recomputed …`). As for the RSCC, when the current file gives no value for a key
(a `no_value` row, a `failed` row with `timeout`, `memory_limit` or `script_error`, or a `done` row
whose `detail` names the missing value), the job removes the calculator's own value of that key
made from another file in the model's new revision: `Removed MolProbity score and clashscore
computed from earlier files (no value from the current ones: <reason>)`, naming only the values
removed. Its own value from the same file with an older cctbx stays, as do values from elsewhere;
on archive models it removes only the MolProbity score. Each value is stored like the RSCC, in a
new revision of the model:

- one run `MolProbity validation (mmtbx)`, software `cctbx` and its version, the exact command,
  and the parameters the script recorded (hydrogen positions, how existing hydrogens, altlocs and
  occupancies were handled, the Reduce, Probe and reference-data commits, atom, clash, rotamer
  and Ramachandran counts, ligands Reduce has no hydrogen rules for, the model file's and the
  script's SHA-256);
- the run's input: the coordinate file; its output: the script's JSON report, `molprobity.json`
  next to the model's files in our bucket (also holding rotamer outliers and Ramachandran
  favoured, which are not stored as metrics);
- the `molprobity_score` and `clashscore` metrics it wrote, with the run's software and run id.

The change summary is `Added MolProbity score and clashscore with cctbx <version> (Reduce and
Probe, <positions> hydrogen positions)`, naming only the values written. A model the run claims
for both the RSCC and MolProbity gets one revision with both runs (`Added whole-model RSCC
(CC_mask) computed with cctbx <version>; added MolProbity score …`); each run claims a model's
rows of both kinds together, and its lease covers both. A pod does not claim a model while another
pod's lease holds its row of the other kind: the model waits for that pod.

The queue is `model_computations` with `kind = 'molprobity'`, with the RSCC's statuses and common
reasons, and also `ensemble`, `unknown_model_type`, `unsupported_method` and the script's own
(`model_file_unreadable`, `no_atoms`, `multiple_models`). A model that cannot have one of the values
(no side chains Probe or rotalyze can score) gets the other, and its `done` row's `detail` says
which is missing and why (`molprobity_score: no_rotamer_residues`). A `done` row goes back to
pending when the model gets another active revision, another coordinate file, or the job another
cctbx; a `no_value` row as for the RSCC, when the model's or the entry's active revision is not the
one it records; a `failed` row only with another coordinate file. Count with:

```sql
select status, reason, count(*) from model_computations where kind = 'molprobity' group by 1, 2 order by 1, 2;
```

To score a model again, use the `rescore` update above with `kind = 'molprobity'`: it replaces the
calculator's own values, never values from elsewhere.

Switch it on in its own PR per environment, dev first, after the RSCC is on there: the run's log
then has `molprobity job started`, `molprobity dry run` while `model_rscc.dry_run` is true, and
`molprobity job finished` with its outcomes. A model scored only for MolProbity gets a revision of
its own, so check the database's room first, as for the RSCC. Stop it with
`molprobity.enabled: false`; until that deploys, suspending the CronJob (above) stops the RSCC
too.

## Coordinate index job

The coordinate index job reads every model file in our bucket, and the checksum job's copy of
each archive model file, and stores one row per author chain of the file's first model in
`coordinate_index_chains`, one set per artifact in `coordinate_index_sets` (`lib/cif`
`ReadCoordinateIndex`, S2): the chain's entity, its deposited sequence length and where that
came from (`length_source`), its modeled residues, and whether it is a protein chain, with the
test that decided (`protein_source`: the file's `_entity_poly.type`, else the residue majority).
The model search's protein chain filters (`protein_chains_min`, `protein_chain_length_min`,
`protein_chain_length_max`, `protein_chain_mode` on `GET /v1/models`) read them. It runs `/app/coordinate-index-job`
from the backend image every 5 minutes, one file at a time, like the model compounds job.

It was merged off (`coordinateIndexJob.enabled: false`) and is switched on in steps (Rollout
below). A new upload still gets a pending set when its artifact is created, so nothing is missed
until it runs; each run also gives one to any model file of the last 48 hours that has none, and
to archive files whose copy the checksum job recorded in that window, however old their artifact
(`coordinate_index.archive_files` in `backend/config/<env>.yml`, on for dev and prod).

A chain whose length the file does not state (`_entity_poly_seq` in archive mmCIF, `SEQRES` in
PDB format) takes it from the entry's FASTA record that names it (`Chains A, B[auth C]`) as
author chain, else as label chain. The job reads those records in the transaction that saves
the chains. When an activation changes the entry's FASTA records (adds or removes some), the API
queues the entry's model files again, ahead of the fill, in the same transaction. Each set records
the entries its read used (`fasta_entry_ids`); each run queues a done file again when the entries
of the models using it are no longer these (a file read before its model existed, a new model of
another entry, a model revision that switched to the file), looking at model revisions of the last
48 hours.

### Rollout

1. Job-on PR: `coordinateIndexJob.enabled: true`, `fill` still false. Runs read only the files
   queued since the job's tables exist (uploads) and those of the recent window. They prove the
   CronJob on both environments before the fill (it starts, reaches the database and finishes
   within its memory limit); on prod they read no file at first, so the fill's first runs are the
   first reads at scale. Conformer counts stay off (`coordinate_index.residue_counts: false`,
   `coordinateIndexJob.residueFill: false`; see "Conformer counts"), so each read stores chains
   only.
2. Fill-on PR, after at least an hour of clean runs on both environments (`failed=0`, no
   `OOMKilled` pod, RDS EBS balances near 100%): `coordinateIndexJob.fill: true`, with no cap
   (`maxFilesPerRun: 0`). The first run queues every existing model file as a fill row (about
   225,500 on prod, in pages of 2,000 artifacts, about 40 seconds). Later runs add nothing while
   fill rows are pending (`fill_waiting_for_pending=true` in the `started` line). Uploads are
   always read before fill rows. A run reads for its 4 claim minutes, about 880 files (the model
   compounds job uncapped on 2026-11-03), so the fill takes about 22 hours; at 500 files a run it
   would take about 1.6 days (451 runs).
3. Fill-off PR: `fill: false` once a run logs `fill_sets_added=0` and no fill row is pending:

   ```sql
   select fill, status, count(*) from coordinate_index_sets group by 1, 2 order by 1, 2;
   ```

4. Chain filters PR: `model_search.chain_filters_enabled: true` in `backend/config/<env>.yml`.
   Until then a chain parameter answers 400, so a search never silently misses a file that is
   not read yet.

The chain table holds about 2 rows per file: about 409,000 rows and 81 MB with indexes on prod,
plus 33 MB of sets, about 120 MB in all. Watch RDS free storage and the EBS balances as for the
model compounds job, on both environments (dev's RDS is a db.t4g.micro). Stop the job when free
storage falls below 5 GB or an EBS balance below 50%: `coordinateIndexJob.enabled: false`, and
until that deploys:

```sh
kubectl -n dynamicpdb patch cronjob dynamic-pdb-coordinate-index-job -p '{"spec":{"suspend":true}}'
kubectl -n dev-dynamicpdb patch cronjob dev-dynamic-pdb-coordinate-index-job -p '{"spec":{"suspend":true}}'
```

A few minutes later, check that `.spec.suspend` still reads `true` (ArgoCD self-heals the
application).

### Conformer counts

Each read can also store the file's conformer counts (`ReadCoordinateIndex`, S3), for the
residue filter of researcher example search 1 ("a lysine with more than three conformations"):
one row per residue type and conformer count in `coordinate_index_residue_counts`, with the
file's totals on its set (`residues`, `multi_conformer_residues`).

- A residue is label chain + label residue number + residue type. Where the file has no label
  numbering (PDB format), the job maps author chain + number + insertion code + type to label
  numbering through the entry's deposited mmCIF (`_pdbx_poly_seq_scheme`, read from our copy of
  the entry's active Deposited model's file, once per run); residues no mapping covers stay keyed
  by author numbering, with a warning on the set saying why (`residue_key`: `label`, `mapped`,
  `author`, `mixed`). Two residue types at one position stay two residues. Mapping renames
  residues. A mapped residue merges with the file's own label rows only when those rows give the
  same author numbering (at most 16 letters together; more are left out with a warning); where the
  deposited numbering names a different residue of the file, it keeps its author key, with a
  warning.
- The set records how that went (`residue_mapping`): `mapped`, `no_deposited_model`,
  `deposited_unavailable` (the deposited file could not be located, opened or read to the end, as
  before the checksum job copies an archive file) or `deposited_unusable` (not mmCIF, no scheme, or
  over the read limit). While
  counts are on, each run reads a `no_deposited_model` or `deposited_unavailable` file again once
  its entry gains a Deposited model revision or that model's file is copied after the read looked
  for it (`residue_mapping_checked_at`, with a minute's margin for other processes' clocks;
  `deposited_file_sets_requeued` on the `coordinate index job started` line). A run does not keep
  a `deposited_unavailable` result for its other files. Files counted before `residue_mapping`
  existed (author or mixed key, no outcome) are read again on such an event too. A Deposited
  revision that becomes active by a review decision alone, without a new revision, is not seen.
- The model's `altloc_fraction` (upload extraction, API and CLI, and the website preview) uses
  the same residues and rule: residues with 2 or more conformers ÷ residues. A polymer written only
  as `HETATM` (an all-MSE chain) has one too.
- Its conformer count is the number of its altloc letters whose highest heavy-atom occupancy in
  the residue is at least 0.1, minimum 1. Letters only on hydrogens never count.
- Ensembles get no counts (`conformers`): a file with more than one model frame
  (`ensemble_model_frames`), or one whose model's latest revision using it is an Ensemble or has
  `member_count` (`ensemble_model_type`). While counts are on, each run reads a file again when a
  new revision changes that, and re-checks every file stored as `ensemble_model_type`, so a
  rejected Ensemble revision never leaves its file without counts. A counted file that a model starts using as an
  Ensemble keeps its counts until its next read; the residue filter leaves out Ensemble models by
  their type.

They are on in every environment: `coordinate_index.residue_counts: true` in
`backend/config/<env>.yml`. Their fill is done, and `coordinateIndexJob.residueFill` is off again.
Off, a read stores chains only and keeps any counts an earlier read stored. Residue rows need
them: turn `residue_rows` off first, with every switch that needs it, or the job refuses its
config (see "Residue rows").

Rollout, once the job runs (`coordinateIndexJob.enabled`) and its own fill is done:

1. Switch-on PR: `residue_counts: true` in `backend/config/dev.yml` and `production.yml`, and
   `coordinateIndexJob.residueFill: true`. The first run sends every done set without current
   counts back to pending as a fill row (222,236 on prod, 8 on dev, pages of 2,000), and reads
   them after uploads. Failed sets are left as they are. A set queued again keeps its chains, so
   the chain filter never loses a model meanwhile. Uncapped (`maxFilesPerRun: 0`), a run reads
   about 960 files: about 20 to 24 hours. From 30 Nov runs overlapped while it lasted
   (`concurrencyPolicy: Allow`, `claimFor: 8m`, `activeDeadlineSeconds: 1140`; the fill-off PR put
   `Forbid`, `4m` and `900` back): about twice as fast. Two runs never take the same file (`ClaimDue` is `for update skip locked` and moves the
   file's `next_attempt_at` past its lease). To stop at once, suspend the CronJob (as in
   "Coordinate index job"); a set already queued stays pending until it is read or put back.
2. Fill-off PR (done): `residueFill: false` once a run logs `residue_fill_sets_requeued=0` and
   none are pending. Left on, each run pages through every set for nothing (112 pages on prod):

   ```sql
   select conformers, residues_version, status, count(*) from coordinate_index_sets group by 1, 2, 3 order by 1, 2, 3;
   ```

3. Residue filters PR (S4): `model_search.residue_filters_enabled: true` in `backend/config/<env>.yml`,
   with the website's residue controls. Until then `residue_type`, `residue_conformers_min` and
   `residues_min` on `GET /v1/models` (and in saved selections) answer 400, so a search never
   silently misses a file that is not counted yet.

The counts take about 866 MB with their index for all models (5.75 million rows, S3 spike), and
the fill writes about 70 rows a second: watch RDS free storage, WAL and the EBS balances. The
residue-level altloc fraction of a file is `multi_conformer_residues / residues`.

### Member counts

An Ensemble's `member_count` (schema v0.3.0, "Counts") is how many whole-model states its
coordinates hold. Uploads read at most the first 4 MiB of a file, and most Ensemble files are
larger, so only this job, which reads every file whole, can give it (issue #237).

- **The rule** (`cif.Members`, reader 1.2.0, the same in upload extraction and the website
  preview): a file with 2 or more model frames that hold a coordinate row has one member per
  frame; in a PDB-format file with MODEL records only the MODEL blocks are frames, and records
  outside them (waters after the last ENDMDL) open none. A file with one frame has one member
  per alternate location letter found on a heavy atom of every polymer residue, at any
  occupancy. A residue with more than 16 letters, a polymer row the reader could not read, or a
  read cut off by a limit gives no count, never a low one. Fewer than 2 gives none. Each read
  stores the count on the file's set (`member_count`, null or 2 or more).
- **What it writes.** With `coordinate_index.member_counts: true`, each run first gives up to
  `member_counts_per_run` (500) active Ensemble revisions without `member_count`, whose primary
  file's set has one, a new revision with it, at most `member_counts_rate` (5) a second, then reads
  files. The writes spend the run's `claim_for` window, at most `member_counts_per_run` /
  `member_counts_rate` seconds of it (100 s of 4 minutes at the defaults). It uses the shared
  writer of the altloc_fraction recompute (`backend/internal/jobs/computed_revision.go`): the
  active revision copied with the new value, its links and field sources, created by the system
  user, change summary `member_count from the coordinate index (reader 1.2.0): none → 67`, the
  old revision archived.
  Under the entry's lock it checks again that the listed revision is still active without
  `member_count`, that no revision waits for review, and that the file's set still holds the
  listed count; otherwise it leaves the model for a later run. It never changes a stored
  `member_count`. New Ensemble uploads get theirs within a run or two of their file's first read.
- **What it leaves.** Revisions of models with a revision waiting for review, of deleted entries,
  and of models whose file has no count (not read since 1.2.0, pending, failed, or one frame
  without shared letters) are not listed.
- **The fill.** With `coordinate_index.member_count_fill: true`, each run sends back to pending,
  as fill rows, the done sets read before 1.2.0 without a count whose file is the primary file of
  such a revision; only Ensemble files are read again. It waits while fill rows are pending, as
  the other fills do. Both switches are in `backend/config/<env>.yml`, so each environment is
  switched on and off by its own PR (the Helm values are the same for dev and prod).
- **Logs.** `member_count_fill_sets_requeued` and `member_count_fill_waiting_for_pending` on the
  `coordinate index job started` line; `member counts written` with `listed`, `written`,
  `in_review`, `entry_not_active`, `model_deleted`, `changed_meanwhile`, `per_run` and `duration`;
  `member count left for a later run` per model left (`outcome`); `member counts stopped` (ERROR)
  when the database fails: the run still reads its files, then ends with that error.
- **Side effects.** As for the altloc_fraction recompute: the models move to the end of the
  default model list, entry pages show one more revision, and the coordinate index's requeues
  queue none of the new revisions' files (same file, entries and type). The archive sync keeps
  `member_count`.

`member_counts` is on for dev (S9) and production (S10); both fills ended and `member_count_fill`
is off again there (S11). Both are off locally. Rollout, dev first, each step its own PR, daytime,
with watch-deploy:

1. Before: read the baseline (RDS `FreeStorageSpace`, `TransactionLogsDiskUsage`) and the counts:

   ```sql
   select (r.metadata ? 'member_count') as has_member_count, s.status, s.reader_version, s.member_count is not null as set_has_count, count(*)
   from model_revisions r
   join models m on m.id = r.model_id
   join entries e on e.id = m.entry_id and e.state = 'active'
   left join coordinate_index_sets s on s.artifact_id = r.primary_artifact_id
   where r.state = 'active' and r.model_state = 'active' and r.metadata ->> 'model_type' = 'Ensemble'
   group by 1, 2, 3, 4 order by 1, 2, 3, 4;
   ```

2. Switch-on PR: `member_counts: true` and `member_count_fill: true` in
   `backend/config/<env>.yml`. The first run queues the Ensemble files (43,310 on prod, 1.66 TB
   from S3, 94% of all model bytes); each run then writes up to 500 revisions for the files read
   so far. Reads and writes share each run's 4 claim minutes: an Ensemble file takes about 0.5
   to 0.9 s to read (the chain fill read prod's 222,236 files at 0.22 s each on average) and its
   revision 0.2 s, so the fill takes about 11 to 18 hours (2,400 to 4,000 files an hour; `files`
   on the first hour's `finished` lines tells). About 2.5 kB of disk and 42 kB of WAL per
   revision (about 110 MB and 1.8 GB for all of prod, 100 to 160 MB of WAL an hour): a revision
   copies the active one's metadata, and Ensembles carry no `residue_data` (the archive sync's
   residue-data fill gives it to archive models only).
3. Stop rule: `TransactionLogsDiskUsage` over 1.5 GB, `FreeStorageSpace` under 5.5 GB, CPU over
   80 % for 5 minutes, API p95 or 5xx up, or an ERROR line: suspend the CronJob at once (as in
   "Coordinate index job"), then `member_counts: false` and `member_count_fill: false`. Written
   revisions stay; a set already queued stays pending until it is read.
4. Fill-off PR: `member_count_fill: false` once a run logs `member_count_fill_sets_requeued=0` and
   none are pending. `member_counts` stays on, so new uploads get their count. Do it soon after:
   from then on, until it deploys, each run walks every set again (pages of `fill_batch_size`,
   each followed by an equal pause) and queues none.
5. Done check: the counts above show no active Ensemble without `member_count` whose set has one.
   The rest, by reason (a failed set with its error; a read without a count with the set warning
   that explains it):

   ```sql
   select case
            when r.primary_artifact_id is null then 'no primary file'
            when s.artifact_id is null then 'file has no set'
            when s.status = 'failed' then 'set failed: ' || coalesce(left(s.last_error, 100), 'no error recorded')
            when s.status <> 'done' then 'set ' || s.status
            when s.reader_version is distinct from '1.2.0' then 'read before 1.2.0'
            when s.member_count is null and s.warnings::text like '%alternate location letters were left out%'
              then 'no count: a residue has more than 16 letters'
            when s.member_count is null and s.warnings::text like '%coordinate rows were%'
              then 'no count: rows the reader could not read'
            when s.member_count is null then 'no count: one frame, fewer than 2 shared letters'
            when exists (select 1 from model_revisions p where p.model_id = r.model_id and p.state = 'in_review') then 'revision in review'
            else 'waiting for the writer'
          end as reason, count(*)
   from model_revisions r
   join models m on m.id = r.model_id
   join entries e on e.id = m.entry_id and e.state = 'active'
   left join coordinate_index_sets s on s.artifact_id = r.primary_artifact_id
   where r.state = 'active' and r.model_state = 'active' and r.metadata ->> 'model_type' = 'Ensemble'
     and jsonb_typeof(r.metadata -> 'member_count') is distinct from 'number'
   group by 1 order by 2 desc;
   ```

   And a stored value the index disagrees with (never changed by the job):

   ```sql
   select r.model_id, r.metadata -> 'member_count' as stored, s.member_count as index
   from model_revisions r
   join coordinate_index_sets s on s.artifact_id = r.primary_artifact_id and s.status = 'done'
   where r.state = 'active' and r.metadata ->> 'model_type' = 'Ensemble'
     and jsonb_typeof(r.metadata -> 'member_count') = 'number'
     and s.member_count is not null and (r.metadata ->> 'member_count')::int <> s.member_count;
   ```

A rollback goes forward: published revisions cannot be made active again. Switching off stops new
writes; a wrong count is corrected by a curator's revision.
### Residue rows

Each read of a file in our bucket can also store the file's residue rows (`ReadCoordinateIndex`,
`ResidueRows`; schema v0.4.0, "Residue rows"): per residue a whole-residue row, and for a split
residue one row per alternate location letter on its heavy atoms, with `b_iso`, `occupancy` and,
on whole-residue rows, `conformer_count` and `rmsf`. They are what `GET` of a model revision returns as
`residue_data` when the revision has no rows of its own, with `residue_data_sources` saying how
each field was obtained.

- One set per file in `residue_value_sets` (producer `coordinate_read`), its rows in one compact
  `bytea` (`backend/internal/residuevalues`), with a run in `runs` naming the reader, its rule
  version (`cif.ResidueRowsVersion`), its rules per field and each field's `definitions` per row
  kind. A later read of the file rewrites both, except that a read writing a member report, or a
  read after one, gets a new run: a run's file links cannot change.
- Files in our bucket (uploads) get every row. The checksum job's copies of archive files get rows
  only with `coordinate_index.residue_rows_archive_copies` (#236): their models have RCSB's rows,
  so the set holds whole-residue rows with `conformer_count` and no other value, and its run
  records no `members`, `pooling` or member report. A copy with several model frames stores an
  empty set.
- Residues are numbered as for the conformer counts (label numbering, or author numbering mapped
  through the entry's deposited mmCIF). A residue no mapping numbers gets no row; the set counts
  them (`unnumbered_residues`) and the read's warnings say so. A set with no rows is still stored,
  so the fill does not queue the file again.
- `b_iso` is the occupancy-weighted mean B over heavy atoms; `occupancy` is their mean occupancy, on the
  whole-residue row of a residue without alternate locations and on the conformer rows of a split one.
- A file with several model frames (an ensemble) gets one whole-residue row per residue of its first
  member, pooled over every member, no conformer rows, no `occupancy` and no `conformer_count`; the
  run records `members` (the file's member count, the number `member_count` stores) and `pooling`.
  The API also leaves out conformer rows, `occupancy` and `conformer_count` for a model typed
  Ensemble or with `member_count`, and `conformer_count` wherever the file's last read stored no
  conformer counts (`coordinate_index_sets.conformers` is not `counted`), as the residue search
  does.
- `conformer_count` in a response is always the file's: rows a revision holds itself (RCSB's or a
  person's) get it from the file's set, matched on label chain, number and type, and on author
  numbering where both state it. A count stored on those rows is not returned. The set must come
  from the read whose counts the search has (its `read_at` equals `coordinate_index_sets.read_at`),
  else the response has none: a file read again while residue rows were off keeps rows from the
  earlier read.
- A file with two or more ensemble members (model frames, or the altloc letters on every polymer
  residue) gets `rmsf` on its whole-residue rows (`docs/cif-extraction.md`, "Residue RMSF"), the
  rule and the members in the run's `fields.rmsf`. The API returns it only for an Ensemble (typed
  Ensemble or with `member_count`) of an entry whose method is X-ray crystallography. A file whose
  first member has more than 400,000 heavy atoms gets none, with a warning.
- Member reports (`coordinate_index.residue_member_reports`, needs `residue_rows`): each read of a
  file with several model frames also writes each member's `OWAB` and `average_occupancy` per
  residue, computed as wwPDB's validation report computes them, as a gzip CSV (`docs/cif-extraction.md`, "Member report") at
  `<entry>/models/<model>/artifacts/<id>/residue-member-report.csv.gz`, an L3 artifact linked to
  the run as output, with the model file as input. The upload comes first: if it fails the file is
  read again later; if the save then fails, the uploaded object stays unreferenced. A file whose
  model is not found gets no report, with a warning; past 2,000,000 residue and frame pairs the
  report is left out, with a warning. Size: about 6 bytes per row gzipped (a 20-member,
  150-residue file is about 18 KB); one artifact row and two run links per report. Runs and
  their reports are kept: each later read of the file (a rule version bump, a manual re-read)
  adds one more run, report artifact and object, so plan re-reads of ensembles with that in mind.
- `uniprot_position` is not stored: the API joins it from the entry's oldest active Deposited
  model's rows by author numbering when the revision is returned.

They are on for dev only, since its switch-on PR (S12): `coordinate_index.residue_rows`,
`residue_rows_fill` and `residue_rows_archive_copies` are `true` in `backend/config/dev.yml`, and
so is `residue_data.sources_enabled` for the API; `residue_member_reports` stays `false`. All five
are `false` in `backend/config/production.yml` and `local.yml`. All five are in
`backend/config/<env>.yml`, so each environment is switched on and off by its own PR (the Helm
values are the same for dev and prod). Off, a read stores no rows and keeps any an earlier read
stored; the API returns a revision's own rows only, without `residue_data_sources`. The job
refuses to start with the fill, member reports or archive copies on and the rows off, and with the
rows on and `residue_counts` off: a row's `conformer_count` must come from the read that stored
the search's counts. Member reports are their own switch-on PR, after the rows' fill and a way to
download them through the API.

Rollout, dev first, each step its own PR. Dev took steps 2 and 4 in one PR (S12), with archive
copies, as it has few files; production keeps the steps apart. To roll dev back:
`residue_data.sources_enabled: false` stops the API returning the stored rows; `residue_rows`,
`residue_rows_fill` and `residue_rows_archive_copies` all `false` stop the writes (suspend the
CronJob to stop at once). Stored sets, runs and rows stay; a later switch-on keeps them, and the
fill reads again only files whose rows are missing or out of date.

1. Before the fill: check RDS free storage. The rows of the ~152,000 Multiconformer and Ensemble
   files on prod are estimated at about 1 GB, and their runs at about 40 MB; stop the fill if free
   storage falls under 5 GB or the EBS balances under half.
2. Switch-on PR: `residue_rows: true` and `residue_rows_fill: true` in
   `backend/config/<env>.yml`. Each run sends done sets of files in our bucket (found there by
   the checksum job, `own_storage`, or not checked yet with the URI in the artifact's own folder,
   `.../artifacts/<id>/...`) whose rows are missing, from another rule version, or older than the
   file's last read (kept while residue rows were off) back to pending as fill rows, pages of
   `fill_batch_size`, and logs `residue_rows_fill_sets_requeued`. It waits while fill rows are pending. Not in the same window
   as another fill. To stop at once, suspend the CronJob (as in "Coordinate index job").
   For conformer counts on Deposited models, `residue_rows_archive_copies: true` in the same PR or
   a later one (with `residue_rows_fill` on again): the fill then also sends done sets of archive
   copies (`copy_status = 'copied'`) whose last read counted conformers (`conformers = 'counted'`;
   not ensembles) back to pending. Their sets hold conformer counts only; check free storage again
   first.
3. Fill-off PR: `residue_rows_fill: false` once a run logs `residue_rows_fill_sets_requeued=0`
   and none are pending. `residue_rows` stays on, so new uploads get their rows:

   ```sql
   select rules_version, count(*), sum(residues), sum(conformer_rows), sum(unnumbered_residues)
   from residue_value_sets group by 1 order by 1;
   ```

4. API PR: `residue_data.sources_enabled: true`. Model responses then carry the stored rows and
   `residue_data_sources`; the website already draws whole-residue rows only, and its B-factor
   track and residue panel draw a stored `computed` `weighted_mean` B before the one they compute.

### Failures and reading again

A file is retried after 10 and 20 minutes, then marked `failed` with the reason in
`last_error`; so is a file whose read ended the job three times, and at once a file that is not
a structure file or is over a reader limit. Job alerts are muted for this namespace, so check:

```sql
select artifact_id, attempts, last_error from coordinate_index_sets where status = 'failed';
```

A file queued again keeps the chains of its last read until the new read replaces them, so the
search never loses it in between. To read a file again (for example after a reader change that
bumps `cif.CoordinateIndexVersion`):

```sql
update coordinate_index_sets set status = 'pending', attempts = 0, next_attempt_at = now()
where artifact_id = '<artifact id>';
```

To run it manually:

```sh
kubectl -n dynamicpdb create job --from=cronjob/dynamic-pdb-coordinate-index-job dynamic-pdb-coordinate-index-job-manual-$(date +%s)
```

## Archive worker

The archive worker builds bulk-download archives (B2) and their previews (L1). `POST /v1/downloads`
adds a queued row to `download_jobs`; the worker (`/app/archive-worker` from the backend image,
Deployment `<release>-archive-worker`) runs two lanes, each one job at a time, so a long build
never holds up a preview:

1. **Planning lane.** It pages through the frozen selection's pinned models and files (100 models
   per read), lists them as the manifest will, and records the preview: record and file counts
   by type, availability and reason, checksum status, sizes (exact, estimate or unknown) and
   related datasets. It adds up the bytes of the files the zip can include: only files whose
   checksum result is `verified` with copy status `own_storage` or `copied`, whose bytes we hold
   and match the record. Over `downloads::max_archive_bytes` (10 GB) the job is `blocked`, with
   its preview, before any file is read and with nothing written to S3. Otherwise it is
   `planned`: a request with `prepare: false` (the website) waits there until
   `POST /v1/downloads/{id}/prepare`; one with `prepare: true` (the default) goes on.
2. **Building lane.** It plans the job again (a file copied since the preview replaces the
   preview, so the job always reports what its archive holds), then writes it: streams one zip
   into the data bucket by multipart upload, at
   `downloads/<job id>/<attempt>/dynamic-pdb-<selection id>-<file choice>.zip` (a folder per
   attempt, so an attempt that lost its lease never overwrites a later one's objects). Each
   included file is first
   copied to the scratch disk while its SHA-256 is computed; only a file that matches its
   recorded SHA-256 and size goes into the zip, and one that does not is listed as unavailable
   and logged as an ERROR. A file still unreadable after `archive_worker::file_read_attempts` (3)
   is listed as unavailable with reason `read_failed` and the archive goes on; only when
   `archive_worker::max_consecutive_read_failures` (5) files fail in a row is the bucket taken for
   down and the whole attempt tried again. `README.txt` comes first and `manifest.tsv` last (its
   `reason_code` column says why a file is not included); the manifest is also stored on its own
   at `downloads/<job id>/<attempt>/manifest.tsv`.
3. **Finish.** The building lane marks it `ready` with the archive's size, SHA-256, URLs and
   counts, offered for `downloads::archive_ttl` (7 days), and, in the same transaction, writes a
   `download_failures` row for each file it listed as unavailable or changed-at-source (L2).
   `GET /v1/downloads/{id}/failures` lists them; `POST /v1/downloads/{id}/retry` builds a second,
   small archive of the `read_failed` ones only (a job whose `retry_of` names the first; its
   README says so). Its top folder is `dynamic-pdb-<selection id>-retry-<its id>`, so unpacking it
   next to the first replaces nothing there. A write error on the worker's scratch disk (full, for
   example) is not a `read_failed` file: it fails the attempt, which is tried again.

The worker reads only our bucket; files we hold no matching copy of (over 1 GiB, changed at the
source, not copied) are listed in the manifest with their source URL, never fetched from RCSB.

**Leases.** A claim holds a job for `archive_worker::lease` (10 minutes) and a heartbeat extends
it every minute. A pod that dies frees its job when the lease runs out; a pod that is stopped (a
deploy) aborts its upload and puts the job back in its lane's queue at once (`queued` or
`planned`). A failed attempt, or a lease that ran out, is tried again, up to
`archive_worker::max_attempts` (3) in each lane (`failed_attempts` starts again at 0 once a job is
planned), then the job is `failed`. One read of one file may take
`archive_worker::file_timeout` (20 minutes) before it is tried again, and one attempt
`archive_worker::job_timeout` (4 hours), so a stalled read never holds the queue while the heartbeat
keeps the lease.

**Reuse terms** (researchers' Q7). Each manifest row's `license` is:
- `CC0 1.0` for PDB archive files, and for files that the PDB sync's system account or one of
  Prism's accounts added (`downloads::cc0_depositors` in `backend/config/<env>.yml`: production
  lists Prism's three accounts, dev none yet);
- "Reuse terms not yet confirmed by the depositor" for files other accounts added;
- "See the repository's terms" for files another repository holds.

A new Prism account is a one-line config PR. Until a depositor confirms the CC0 notice (next
sprint: the notice version per submission), their files keep the second line.

**Storage.** The worker uses the backend's `-s3-data` secret: its IAM user can already write and
abort multipart uploads. The `expire-downloads` lifecycle rule in astera-k3s deletes objects under
`downloads/` after 8 days (S3 rounds to midnight, so every archive lives its full 7 days); the
existing `abort-incomplete-multipart` rule removes uploads a crashed pod left. Nothing else in
the bucket is touched.

**Switch-on.** Downloads are on for dev and production (`downloads::enabled: true` in
`backend/config/<env>.yml`). Each environment needs the `expire-downloads` rule on its bucket and
selections on. `archiveWorker.enabled: true` here runs the worker in both namespaces, because dev
and production share this file.

**Stopping it.** The chart sets the Deployment's `replicas` and ArgoCD self-heals the application,
so a manual `kubectl scale --replicas=0` is put back at the next self-heal. To stop the worker,
merge `archiveWorker.enabled: false`, with `downloads::enabled: false` for the environment so the
API stops queueing jobs. Queued jobs wait in `download_jobs`; archives already built stay in the
bucket until the lifecycle rule removes them.

To read a job (read-only, through the tunnel):

```sql
select id, status, prepare_requested, retry_of, file_choice, attempts, failed_attempts,
       planned_bytes, archive_bytes, files_included, files_linked, files_unavailable,
       files_changed_at_source, files_retryable, blocked_reason, error, created_at, finished_at,
       expires_at
from download_jobs order by created_at desc limit 20;

select reason_code, retryable, count(*) from download_failures
where job_id = '<job id>' group by 1, 2 order by 1;
```
