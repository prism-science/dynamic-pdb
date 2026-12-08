package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/models"
)

// AddMolProbityDue gives a pending molprobity row to every model that needs a MolProbity value
// from software (molProbityDue). A model that already has a row gets it back as pending when
// molProbityRequeued holds. A row done with the active revision stays done even when a value is
// still missing: the run found the model cannot have it (a model without side chains has no
// MolProbity score), and a rerun gives the same answer. A no_value row stays as it is while the
// model, its entry and its coordinate file are the ones its verdict held for; a failed row about
// the same file stays as it is. A reset ends the row's claim, if it has one. It returns how many
// rows it added or reset.
func (r *ModelComputationsRepository) AddMolProbityDue(
	ctx context.Context,
	software models.ComputationSoftware,
	now time.Time,
) (int64, error) {
	if err := software.Validate(); err != nil {
		return 0, fmt.Errorf("add due molprobity computations: %w", err)
	}
	query := `insert into model_computations (model_id, kind, model_artifact_id, next_attempt_at)
			  select due.model_id, $2, due.model_artifact_id, $3
			  from (` + molProbityDue("$4", "$5") + `) due
			  left join model_computations queued on queued.model_id = due.model_id and queued.kind = $2
			  where queued.model_id is null or ` + molProbityRequeued("$4", "$5") + `
			  on conflict (model_id, kind) do update
			  set ` + requeuedRow + `
			  where ` + requeueGuard
	// The conflict check repeats only what it can see (excluded has no revisions): a row the job
	// finished after this statement's snapshot may go back to pending, and its next run finds the
	// values kept and writes nothing, or records the same no_value verdict.
	result, err := r.queriers.Querier(ctx, r.db).ExecContext(ctx, query,
		models.MolProbityRunName, string(models.ModelComputationKindMolProbity), now,
		software.Name, software.Version)
	if err != nil {
		return 0, fmt.Errorf("add due molprobity computations: %w", err)
	}
	added, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count added molprobity computations: %w", err)
	}
	return added, nil
}

// DueMolProbityCount is how many rows AddMolProbityDue would add or reset now, without writing:
// what a dry run reports.
func (r *ModelComputationsRepository) DueMolProbityCount(ctx context.Context, software models.ComputationSoftware) (int64, error) {
	if err := software.Validate(); err != nil {
		return 0, fmt.Errorf("count due molprobity computations: %w", err)
	}
	query := `select count(*)
			  from (` + molProbityDue("$3", "$4") + `) due
			  left join model_computations queued on queued.model_id = due.model_id and queued.kind = $2
			  where queued.model_id is null or ` + molProbityRequeued("$3", "$4")
	var count int64
	if err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &count, query,
		models.MolProbityRunName, string(models.ModelComputationKindMolProbity),
		software.Name, software.Version); err != nil {
		return 0, fmt.Errorf("count due molprobity computations: %w", err)
	}
	return count, nil
}

// molProbityDue selects (model_id, revision_id, entry_revision_id, model_artifact_id) of every
// model that needs a MolProbity value: an active model of an active entry, of any type (an
// Ensemble is scored per member), whose active revision has a primary (coordinate) file and lacks
// a kept molprobity_score, or lacks a kept clashscore that the calculator writes
// (writesClashscore). entry_revision_id is the entry's active revision, null when it has none. $1
// is models.MolProbityRunName; softwareName and softwareVersion are the placeholders of the job's
// pinned cctbx.
func molProbityDue(softwareName string, softwareVersion string) string {
	return `select models.id as model_id, revision.id as revision_id, entry.id as entry_revision_id,
			         revision.primary_artifact_id as model_artifact_id
			  from models
			  join model_revisions revision on revision.model_id = models.id and revision.state = 'active'
			  join entries on entries.id = models.entry_id and entries.state = 'active'
			  left join entry_revisions entry on entry.entry_id = entries.id and entry.state = 'active'
			  where models.state = 'active'
			    and revision.primary_artifact_id is not null
			    and (not exists (` + keptMolProbityMetric(models.MetricKeyMolProbityScore, softwareName, softwareVersion) + `)
			      or (` + writesClashscore + `
			        and not exists (` + keptMolProbityMetric(models.MetricKeyClashscore, softwareName, softwareVersion) + `)))`
}

// archiveModel holds for the model revision "revision" when it is an archive deposition: the SQL
// form of models.ModelMetadata.IsArchiveModel.
const archiveModel = `(coalesce(revision.metadata ->> 'origin', '') = 'archive'
			        or coalesce(revision.metadata ->> 'model_type', '') = 'Deposited')`

// writesClashscore holds when the MolProbity calculator writes the clashscore of the model revision
// "revision": on every model but an archive model, whose clashscore stays the archive sync's even
// where the archive gives none. The SQL form of models.MolProbityTarget.WritesClashscore; the two
// change together.
const writesClashscore = `not ` + archiveModel

// keptMolProbityMetric selects the metric with key that the model revision "revision" holds and the
// MolProbity calculator keeps (keptByMolProbity).
func keptMolProbityMetric(key models.MetricKey, softwareName string, softwareVersion string) string {
	return `select 1
			      from model_revision_metrics held
			      join metrics on metrics.id = held.metric_id
			      where held.model_revision_id = revision.id
			        and metrics.key = '` + string(key) + `'
			        and ` + keptByMolProbity(softwareName, softwareVersion)
}

// ourMolProbityMetric holds for the metric "metrics" when the MolProbity calculator made it: its
// run is named $1 (models.MolProbityRunName) and the system user created it, as the computed
// revision writer does. A run an upload gives the same name stays the uploader's.
const ourMolProbityMetric = `exists (
			            select 1 from runs
			            where runs.id = metrics.run_id and runs.name = $1
			              and runs.created_by = '` + models.SystemUserID + `'::uuid
			          )`

// keptByMolProbity holds for the metric "metrics" of the model revision "revision" when the
// MolProbity calculator keeps it. One that is not its own came from elsewhere (an archive, a
// depositor, an upload) and is never replaced. Its own is kept while it is current: from the
// software the placeholders softwareName and softwareVersion name (the job's pinned cctbx), by a
// run that read the revision's coordinate file.
func keptByMolProbity(softwareName string, softwareVersion string) string {
	return `(not ` + ourMolProbityMetric + `
			          or (metrics.software_name = ` + softwareName + `
			            and metrics.software_version = ` + softwareVersion + `
			            and ` + molProbityReadRevisionFile + `))`
}

// staleForMolProbity holds for the metric "metrics" of the model revision "revision" when it is the
// MolProbity calculator's own value from another coordinate file than the revision's: a run on the
// revision's file that gives no value for its key removes it.
const staleForMolProbity = `(` + ourMolProbityMetric + ` and not ` + molProbityReadRevisionFile + `)`

// molProbityReadRevisionFile holds for the metric "metrics" of the model revision "revision" when
// its run read the revision's coordinate file.
const molProbityReadRevisionFile = `exists (
			              select 1 from run_artifacts input
			              where input.run_id = metrics.run_id
			                and input.direction = 'input'
			                and input.artifact_id = revision.primary_artifact_id
			            )`

// molProbityRequeued holds when the existing row "queued" goes back to pending for the due model
// "due" (AddMolProbityDue): the row is about another coordinate file, it is no_value and the model
// or its entry changed since (noValueOutdated), or it is done and the model changed since (another
// revision: an archive sync, an approved edit) or holds a due value the calculator made and no
// longer keeps (the job's pinned cctbx changed). softwareName and softwareVersion are the
// placeholders of the job's pinned cctbx.
func molProbityRequeued(softwareName string, softwareVersion string) string {
	return `((queued.status = 'done'
			      and (queued.model_revision_id is distinct from due.revision_id
			        or exists (
			          select 1
			          from model_revisions revision
			          join model_revision_metrics held on held.model_revision_id = revision.id
			          join metrics on metrics.id = held.metric_id
			          where revision.id = due.revision_id
			            and (metrics.key = '` + string(models.MetricKeyMolProbityScore) + `'
			              or (metrics.key = '` + string(models.MetricKeyClashscore) + `' and ` + writesClashscore + `))
			            and ` + ourMolProbityMetric + `
			            and not ` + keptByMolProbity(softwareName, softwareVersion) + `
			        )))
			    or ` + noValueOutdated("queued", "due") + `
			    or queued.model_artifact_id <> due.model_artifact_id)`
}

type molProbityTargetRow struct {
	ModelType       sql.NullString `db:"model_type"`
	Origin          sql.NullString `db:"origin"`
	ScoreID         uuid.NullUUID  `db:"score_id"`
	ScoreOurs       sql.NullBool   `db:"score_ours"`
	ScoreKept       sql.NullBool   `db:"score_kept"`
	ClashscoreID    uuid.NullUUID  `db:"clashscore_id"`
	ClashscoreOurs  sql.NullBool   `db:"clashscore_ours"`
	ClashscoreKept  sql.NullBool   `db:"clashscore_kept"`
	ScoreStale      sql.NullBool   `db:"score_stale"`
	ClashscoreStale sql.NullBool   `db:"clashscore_stale"`
}

// MolProbityTarget reads the model revision's type and origin, and the molprobity_score and
// clashscore it holds, each with whether the MolProbity calculator made it, keeps it (for the
// job's pinned software) and made it from another coordinate file (stale). The writer checks the metrics again under the entry's lock.
func (r *ModelComputationsRepository) MolProbityTarget(
	ctx context.Context,
	software models.ComputationSoftware,
	revisionID uuid.UUID,
) (models.MolProbityTarget, error) {
	if err := software.Validate(); err != nil {
		return models.MolProbityTarget{}, fmt.Errorf("molprobity target: %w", err)
	}
	held := func(key models.MetricKey) string {
		return `left join lateral (
				    select metrics.id, ` + ourMolProbityMetric + ` as ours,
				           ` + keptByMolProbity("$3", "$4") + ` as kept,
			           ` + staleForMolProbity + ` as stale
				    from model_revision_metrics held
				    join metrics on metrics.id = held.metric_id
				    where held.model_revision_id = revision.id and metrics.key = '` + string(key) + `'
				    order by metrics.id
				    limit 1
				  ) ` + string(key) + ` on true`
	}
	query := `select revision.metadata ->> 'model_type' as model_type,
			         revision.metadata ->> 'origin' as origin,
			         molprobity_score.id as score_id, molprobity_score.ours as score_ours,
			         molprobity_score.kept as score_kept, molprobity_score.stale as score_stale,
			         clashscore.id as clashscore_id, clashscore.ours as clashscore_ours,
			         clashscore.kept as clashscore_kept, clashscore.stale as clashscore_stale
			  from model_revisions revision
			  ` + held(models.MetricKeyMolProbityScore) + `
			  ` + held(models.MetricKeyClashscore) + `
			  where revision.id = $2`
	var row molProbityTargetRow
	err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &row, query,
		models.MolProbityRunName, revisionID, software.Name, software.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return models.MolProbityTarget{}, fmt.Errorf("molprobity target: model revision %s does not exist", revisionID)
	}
	if err != nil {
		return models.MolProbityTarget{}, fmt.Errorf("molprobity target of model revision %s: %w", revisionID, err)
	}
	return models.MolProbityTarget{
		ModelType:       stringPtrFromSQL(row.ModelType),
		Origin:          stringPtrFromSQL(row.Origin),
		MolProbityScore: heldMetric(row.ScoreID, row.ScoreOurs, row.ScoreKept, row.ScoreStale),
		Clashscore:      heldMetric(row.ClashscoreID, row.ClashscoreOurs, row.ClashscoreKept, row.ClashscoreStale),
	}, nil
}

func heldMetric(id uuid.NullUUID, ours sql.NullBool, kept sql.NullBool, stale sql.NullBool) *models.HeldMetric {
	if !id.Valid {
		return nil
	}
	return &models.HeldMetric{
		ID:    id.UUID,
		Ours:  ours.Valid && ours.Bool,
		Kept:  kept.Valid && kept.Bool,
		Stale: stale.Valid && stale.Bool,
	}
}
