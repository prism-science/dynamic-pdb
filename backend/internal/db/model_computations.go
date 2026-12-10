package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
)

// ErrModelComputationClaimSuperseded means the claim no longer holds its row: the row is gone or
// finished, the queue fill reset it for another coordinate file, or another run claimed it again
// after the claim's lease ran out. The newer claim records the row's result.
var ErrModelComputationClaimSuperseded = errors.New("db: model computation claim is superseded")

// ModelComputationsRepository is the model_computations work queue.
type ModelComputationsRepository struct {
	db       *sqlx.DB
	queriers *QuerierProvider
}

func NewModelComputationsRepository(database *sqlx.DB, queriers *QuerierProvider) *ModelComputationsRepository {
	return &ModelComputationsRepository{db: database, queriers: queriers}
}

// lostComputationReason and lostComputationDetail finish a row whose claims never came back: the
// job's run ended (out of memory, over its time limit) before it recorded a result.
const (
	lostComputationReason = "lost"
	lostComputationDetail = "the computation stopped without a result %d times: the job ran out of memory or time"
)

// AddModelRSCCDue gives a pending model_rscc row to every model that needs a whole-model RSCC from
// software or holds a stale one (modelRSCCDue). A model that already has a row gets it back as pending when
// modelRSCCRequeued holds: the row is done (its value has gone or is no longer current), it is
// about another coordinate file, or it is no_value and the model or its entry changed since
// (noValueOutdated). A failed row about the same file stays as it is. A reset ends the row's
// claim, if it has one. It returns how many rows it added or reset.
func (r *ModelComputationsRepository) AddModelRSCCDue(
	ctx context.Context,
	software models.ComputationSoftware,
	now time.Time,
) (int64, error) {
	if err := software.Validate(); err != nil {
		return 0, fmt.Errorf("add due model rscc computations: %w", err)
	}
	query := `insert into model_computations (model_id, kind, model_artifact_id, next_attempt_at)
			  select due.model_id, $2, due.model_artifact_id, $3
			  from (` + modelRSCCDue("$1", "$4", "$5") + `) due
			  left join model_computations queued on queued.model_id = due.model_id and queued.kind = $2
			  where queued.model_id is null or ` + modelRSCCRequeued("queued", "due") + `
			  on conflict (model_id, kind) do update
			  set ` + requeuedRow + `
			  where ` + requeueGuard
	// The conflict check repeats only what it can see (excluded has no revisions); see requeueGuard.
	result, err := r.queriers.Querier(ctx, r.db).ExecContext(ctx, query,
		string(models.StructureMethodXRayCrystallography), string(models.ModelComputationKindRSCC), now,
		software.Name, software.Version)
	if err != nil {
		return 0, fmt.Errorf("add due model rscc computations: %w", err)
	}
	added, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count added model rscc computations: %w", err)
	}
	return added, nil
}

// DueModelRSCCCount is how many rows AddModelRSCCDue would add or reset now, without writing: what
// a dry run reports.
func (r *ModelComputationsRepository) DueModelRSCCCount(ctx context.Context, software models.ComputationSoftware) (int64, error) {
	if err := software.Validate(); err != nil {
		return 0, fmt.Errorf("count due model rscc computations: %w", err)
	}
	query := `select count(*)
			  from (` + modelRSCCDue("$1", "$3", "$4") + `) due
			  left join model_computations queued on queued.model_id = due.model_id and queued.kind = $2
			  where queued.model_id is null or ` + modelRSCCRequeued("queued", "due")
	var count int64
	if err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &count, query,
		string(models.StructureMethodXRayCrystallography), string(models.ModelComputationKindRSCC),
		software.Name, software.Version); err != nil {
		return 0, fmt.Errorf("count due model rscc computations: %w", err)
	}
	return count, nil
}

// modelRSCCDue selects (model_id, revision_id, entry_revision_id, model_artifact_id) of every
// active model of an active entry whose active revision has a primary (coordinate) file and that
// either needs a whole-model RSCC or holds a stale one:
//   - needs one: the entry's structure method is the placeholder method (X-ray), the revision
//     links the entry's deposited structure-factor file and has no current rscc metric
//     (currentRSCCCondition, with the software placeholders), or has one but its coordinate file
//     needs per-residue values (residueRSCCDueCondition): one more run stores them;
//   - holds a stale one (staleRSCCCondition): the calculator's own rscc from other files, for
//     example after a revision that no longer links the deposited structure factors. The
//     calculator gets no value for it and removes the stale one.
func modelRSCCDue(method string, softwareName string, softwareVersion string) string {
	return `select models.id as model_id, revision.id as revision_id, entry.id as entry_revision_id,
				         revision.primary_artifact_id as model_artifact_id
			  from models
			  join model_revisions revision on revision.model_id = models.id and revision.state = 'active'
			  join entries on entries.id = models.entry_id and entries.state = 'active'
			  join entry_revisions entry on entry.entry_id = entries.id and entry.state = 'active'
			  where models.state = 'active'
			    and revision.primary_artifact_id is not null
			    and ((entry.metadata ->> 'method' = ` + method + `
			          and exists (
			            select 1
			            from model_revision_artifacts link
			            join artifacts data on data.id = link.artifact_id
			            where link.model_revision_id = revision.id
			              and ` + depositedStructureFactorsCondition + `
			          )
			          and (not exists (
			            select 1
			            from model_revision_metrics held
			            join metrics on metrics.id = held.metric_id
			            where held.model_revision_id = revision.id
			              and ` + currentRSCCCondition(softwareName, softwareVersion) + `
			          ) or ` + residueRSCCDueCondition(softwareName, softwareVersion) + `))
			      or exists (
			        select 1
			        from model_revision_metrics held
			        join metrics on metrics.id = held.metric_id
			        where held.model_revision_id = revision.id
			          and ` + staleRSCCCondition + `
			      ))`
}

// currentRSCCCondition holds for the metric "metrics" of the model revision "revision" (of the
// active entry revision "entry") when it is a current rscc: from the software the placeholders
// softwareName and softwareVersion name (the job's pinned cctbx), by a run that read the
// revision's files (rsccReadRevisionFiles). Any other rscc is replaced: one from another program
// or version, or without a run, is not the one method the issue asks for, and one from other
// files describes other coordinates or data.
func currentRSCCCondition(softwareName string, softwareVersion string) string {
	return `metrics.key = 'rscc'
			        and metrics.software_name = ` + softwareName + `
			        and metrics.software_version = ` + softwareVersion + `
			        and ` + rsccReadRevisionFiles
}

// rsccReadRevisionFiles holds for the metric "metrics" of the model revision "revision" (of the
// active entry revision "entry") when its run read the revision's coordinate file and the entry's
// deposited structure-factor file the revision links.
var rsccReadRevisionFiles = runReadRevisionFiles("metrics.run_id")

// runReadRevisionFiles holds when the run whose ID is the column runID read the coordinate file of
// the model revision "revision" (of the active entry revision "entry") and the entry's deposited
// structure-factor file the revision links.
func runReadRevisionFiles(runID string) string {
	return `exists (
			          select 1 from run_artifacts input
			          where input.run_id = ` + runID + `
			            and input.direction = 'input'
			            and input.artifact_id = revision.primary_artifact_id
			        )
			        and exists (
			          select 1
			          from run_artifacts input
			          join model_revision_artifacts link
			            on link.artifact_id = input.artifact_id and link.model_revision_id = revision.id
			          join artifacts data on data.id = input.artifact_id
			          where input.run_id = ` + runID + `
			            and input.direction = 'input'
			            and ` + depositedStructureFactorsCondition + `
			        )`
}

// residueRSCCDueCondition holds when the coordinate file of the model revision "revision" needs
// per-residue RSCC values (issue #241): it has the coordinate read's residue rows, which the values
// are matched to, and no current per-residue rscc set. A set is current when it comes from the
// software the placeholders softwareName and softwareVersion name, its run read that file, and it
// was matched to the file's current read (read_at, RunResidueValueSet.MatchedReadAt) or has a value
// for as many residues as that read has whole-residue rows: a later read that numbers more residues
// (the entry gained the deposited mmCIF that maps them) queues the model once, while a read that
// gives the same rows (a new reader version) costs no mmtbx run. A file without residue rows waits
// for its coordinate read; one stored set, even an empty one, ends the wait.
//
// The structure factors the set's run read are not checked here: the job stores a set with each
// whole-model value, so data the revision no longer links make that value stale and are scored
// again through it, and two models that share a file but not their data would otherwise each
// replace the other's set on every run. The API shows a set only for a revision that links every
// file its run read (ResidueValueSetsRepository.GetForRevision).
func residueRSCCDueCondition(softwareName string, softwareVersion string) string {
	return `exists (
			          select 1 from residue_value_sets coordinates
			          where coordinates.artifact_id = revision.primary_artifact_id
			            and coordinates.producer = '` + string(residuevalues.ProducerCoordinateRead) + `'
			            and not exists (
			              select 1
			              from residue_value_sets residues
			              join runs on runs.id = residues.run_id
			              join run_artifacts input
			                on input.run_id = residues.run_id and input.direction = 'input'
			                   and input.artifact_id = residues.artifact_id
			              where residues.artifact_id = coordinates.artifact_id
			                and residues.producer = '` + string(residuevalues.ProducerRSCC) + `'
			                and runs.software_name = ` + softwareName + `
			                and runs.software_version = ` + softwareVersion + `
			                and (residues.read_at = coordinates.read_at or residues.residues = coordinates.residues)
			            )
			        )`
}

// staleRSCCCondition holds for the metric "metrics" of the model revision "revision" (of the
// active entry revision "entry") when it is an rscc the RSCC calculator made from other files than
// the revision's (rsccReadRevisionFiles): its run is named models.ModelRSCCRunName and the system
// user created it, as the computed revision writer does. An rscc from elsewhere (an upload) is
// never stale: only the calculator's own values are removed.
var staleRSCCCondition = `metrics.key = 'rscc'
			        and exists (
			          select 1 from runs
			          where runs.id = metrics.run_id and runs.name = '` + models.ModelRSCCRunName + `'
			            and runs.created_by = '` + models.SystemUserID + `'::uuid
			        )
			        and not (` + rsccReadRevisionFiles + `)`

// modelRSCCRequeued holds when the existing model_rscc row "queued" goes back to pending for the
// due model "due" (modelRSCCDue): its value has gone or is no longer current (done), it is no_value
// and the model or its entry changed since (noValueOutdated), or it is about another coordinate
// file.
func modelRSCCRequeued(queued string, due string) string {
	return `(` + queued + `.status = 'done'
			    or ` + noValueOutdated(queued, due) + `
			    or ` + queued + `.model_artifact_id <> ` + due + `.model_artifact_id)`
}

// noValueOutdated holds when the existing row "queued" is no_value and the due model "due" has
// another active revision, or its entry another active revision, than the ones the row's verdict
// held for: a correction on the same coordinate file (the model's type, the entry's structure
// method) can change the answer. A no_value row records both revisions (Finish), so a model that
// did not change is not scored again.
func noValueOutdated(queued string, due string) string {
	return `(` + queued + `.status = 'no_value'
			      and (` + queued + `.model_revision_id is distinct from ` + due + `.revision_id
			        or ` + queued + `.entry_revision_id is distinct from ` + due + `.entry_revision_id))`
}

// requeuedRow is the conflict update that puts an existing row back to pending for the due
// model's coordinate file (excluded), ending its claim, if it has one.
const requeuedRow = `status = 'pending', reason = null, detail = null, model_revision_id = null,
			      entry_revision_id = null, attempts = 0, finished_at = null, claim_id = null,
			      rescore = false, next_attempt_at = excluded.next_attempt_at,
			      model_artifact_id = excluded.model_artifact_id`

// requeueGuard is the conflict check of a queue fill: the fill's select chose the rows to take
// back from its snapshot, and the conflict update resets one only while it is still done or
// no_value, or about another coordinate file. It never resets a pending row about the same file,
// which another pod may hold, or a failed one. excluded has no revisions, so a row the job finished
// after the snapshot may go back to pending; its next claim finds the model as it is and records
// the same verdict.
const requeueGuard = `(model_computations.status in ('done', 'no_value')
			    or model_computations.model_artifact_id <> excluded.model_artifact_id)`

// depositedStructureFactorsCondition holds for the artifact "data" when it is the structure-factor
// file the PDB deposited for the active entry revision "entry": files.rcsb.org/download/<PDB ID>-sf.cif.
// A computed value against any other file would not be against the measured data.
const depositedStructureFactorsCondition = `data.type = 'structure_factors'
			        and lower(data.uri) = lower('https://files.rcsb.org/download/'
			            || btrim(entry.metadata -> 'external_refs' ->> 'pdb') || '-sf.cif')`

type modelComputationClaimRow struct {
	ModelID             string          `db:"model_id"`
	ClaimID             uuid.UUID       `db:"claim_id"`
	Attempts            int             `db:"attempts"`
	QueuedArtifactID    uuid.UUID       `db:"queued_artifact_id"`
	EntryID             string          `db:"entry_id"`
	EntryState          string          `db:"entry_state"`
	ModelState          string          `db:"model_state"`
	Method              sql.NullString  `db:"method"`
	PDBID               sql.NullString  `db:"pdb_id"`
	RevisionID          uuid.NullUUID   `db:"revision_id"`
	EntryRevisionID     uuid.NullUUID   `db:"entry_revision_id"`
	ModelArtifactID     uuid.NullUUID   `db:"model_artifact_id"`
	ModelName           sql.NullString  `db:"model_name"`
	ModelFormat         sql.NullString  `db:"model_format"`
	ModelURI            sql.NullString  `db:"model_uri"`
	ModelCopyStatus     sql.NullString  `db:"model_copy_status"`
	ModelStoredURI      sql.NullString  `db:"model_stored_uri"`
	DataArtifactID      uuid.NullUUID   `db:"data_artifact_id"`
	DataName            sql.NullString  `db:"data_name"`
	DataFormat          sql.NullString  `db:"data_format"`
	DataURI             sql.NullString  `db:"data_uri"`
	DataCopyStatus      sql.NullString  `db:"data_copy_status"`
	DataStoredURI       sql.NullString  `db:"data_stored_uri"`
	RSCCMetricID        uuid.NullUUID   `db:"rscc_metric_id"`
	CurrentRSCCMetricID uuid.NullUUID   `db:"current_rscc_metric_id"`
	CurrentRSCCValue    sql.NullFloat64 `db:"current_rscc_value"`
	ResidueRSCCDue      bool            `db:"residue_rscc_due"`
	StaleRSCCMetricID   uuid.NullUUID   `db:"stale_rscc_metric_id"`
	Rescore             bool            `db:"rescore"`
	Kind                string          `db:"kind"`
}

// ClaimDue claims up to limit due pending rows of kind, oldest first: it moves each one's
// next_attempt_at ahead by lease and gives it a new claim_id. A row already claimed maxAttempts
// times is failed (reason "lost") instead of claimed. A model whose row of another kind is claimed
// waits (claimedForAnotherKind). Each claim carries the model as it is now, with its current value
// from software, if it has one.
func (r *ModelComputationsRepository) ClaimDue(
	ctx context.Context,
	kind models.ModelComputationKind,
	software models.ComputationSoftware,
	now time.Time,
	limit int,
	lease time.Duration,
	maxAttempts int,
) ([]models.ModelComputationClaim, error) {
	return r.claimDue(ctx, kind, software, nil, now, limit, lease, maxAttempts)
}

// ClaimModelDue is ClaimDue for the row of kind of one model: it claims the row when it is due and
// pending, fails it when it was already claimed maxAttempts times, and claims nothing otherwise. A
// job that computes several kinds claims a model's rows together, so it writes their values in one
// revision.
func (r *ModelComputationsRepository) ClaimModelDue(
	ctx context.Context,
	kind models.ModelComputationKind,
	software models.ComputationSoftware,
	modelID string,
	now time.Time,
	lease time.Duration,
	maxAttempts int,
) ([]models.ModelComputationClaim, error) {
	if strings.TrimSpace(modelID) == "" {
		return nil, errors.New("claim a model's computation: no model id")
	}
	return r.claimDue(ctx, kind, software, &modelID, now, 1, lease, maxAttempts)
}

// claimedForAnotherKind holds while another kind's row of the model is claimed (pending, with a
// claim whose lease has not ended): ClaimDue leaves that model to the pod that holds it, which
// claims the model's other rows itself (ClaimModelDue) and writes their values in one revision.
// Two claims that run at the same instant can still both take a model; the second write then finds
// the base revision changed, and that row waits for the next run.
const claimedForAnotherKind = `select 1
			        from model_computations other
			        where other.model_id = model_computations.model_id and other.kind <> $1
			          and other.status = 'pending' and other.claim_id is not null and other.next_attempt_at > $2`

// claimDue claims due pending rows of kind (ClaimDue), only modelID's when it is set.
func (r *ModelComputationsRepository) claimDue(
	ctx context.Context,
	kind models.ModelComputationKind,
	software models.ComputationSoftware,
	modelID *string,
	now time.Time,
	limit int,
	lease time.Duration,
	maxAttempts int,
) ([]models.ModelComputationClaim, error) {
	if err := kind.Validate(); err != nil {
		return nil, fmt.Errorf("claim model computations: %w", err)
	}
	if err := software.Validate(); err != nil {
		return nil, fmt.Errorf("claim model computations: %w", err)
	}
	switch {
	case limit <= 0:
		return nil, errors.New("claim limit must be positive")
	case lease <= 0:
		return nil, errors.New("claim lease must be positive")
	case maxAttempts <= 0:
		return nil, errors.New("claim attempts must be positive")
	}
	query := `with lost as (
			    update model_computations
			    set status = 'failed', reason = $6, detail = $7, finished_at = $2, claim_id = null
			    where kind = $1 and status = 'pending' and next_attempt_at <= $2 and attempts >= $5
			      and ($11::text is null or model_id = $11)
			  ), picked as (
			    select model_id
			    from model_computations
			    where kind = $1 and status = 'pending' and next_attempt_at <= $2 and attempts < $5
			      and ($11::text is null or model_id = $11)
			      and ($11::text is not null or not exists (` + claimedForAnotherKind + `))
			    order by next_attempt_at, model_id
			    limit $3
			    for update skip locked
			  ), claimed as (
			    update model_computations computation
			    set next_attempt_at = $4, attempts = computation.attempts + 1, claim_id = $8
			    from picked
			    where computation.kind = $1 and computation.model_id = picked.model_id
			    returning computation.model_id, computation.kind, computation.claim_id, computation.attempts,
			              computation.model_artifact_id, computation.rescore
			  )
			  select claimed.model_id, claimed.kind, claimed.claim_id, claimed.attempts, claimed.rescore,
			         claimed.model_artifact_id as queued_artifact_id,
			         models.entry_id, entries.state as entry_state, models.state as model_state,
			         entry.metadata ->> 'method' as method,
			         nullif(btrim(entry.metadata -> 'external_refs' ->> 'pdb'), '') as pdb_id,
			         revision.id as revision_id, entry.id as entry_revision_id,
			         model_file.id as model_artifact_id, model_file.name as model_name,
			         model_file.format as model_format, model_file.uri as model_uri,
			         model_check.copy_status as model_copy_status, model_check.stored_uri as model_stored_uri,
			         data.id as data_artifact_id, data.name as data_name, data.format as data_format,
			         data.uri as data_uri, data.copy_status as data_copy_status, data.stored_uri as data_stored_uri,
			         rscc.id as rscc_metric_id, current_rscc.id as current_rscc_metric_id,
			         current_rscc.value as current_rscc_value, stale_rscc.id as stale_rscc_metric_id,
			         ` + residueRSCCDueCondition("$9", "$10") + ` as residue_rscc_due
			  from claimed
			  join models on models.id = claimed.model_id
			  join entries on entries.id = models.entry_id
			  left join entry_revisions entry on entry.entry_id = entries.id and entry.state = 'active'
			  left join model_revisions revision on revision.model_id = models.id and revision.state = 'active'
			  left join artifacts model_file on model_file.id = revision.primary_artifact_id
			  left join artifact_checksums model_check on model_check.artifact_id = model_file.id
			  left join lateral (
			    select data.id, data.name, data.format, data.uri, data_check.copy_status, data_check.stored_uri
			    from model_revision_artifacts link
			    join artifacts data on data.id = link.artifact_id
			    left join artifact_checksums data_check on data_check.artifact_id = data.id
			    where link.model_revision_id = revision.id
			      and ` + depositedStructureFactorsCondition + `
			    order by data.id
			    limit 1
			  ) data on true
			  left join lateral (
			    select metrics.id
			    from model_revision_metrics held
			    join metrics on metrics.id = held.metric_id
			    where held.model_revision_id = revision.id and metrics.key = 'rscc'
			    order by metrics.id
			    limit 1
			  ) rscc on true
			  left join lateral (
			    select metrics.id, metrics.value
			    from model_revision_metrics held
			    join metrics on metrics.id = held.metric_id
			    where held.model_revision_id = revision.id
			      and ` + currentRSCCCondition("$9", "$10") + `
			    order by metrics.id
			    limit 1
			  ) current_rscc on true
			  left join lateral (
			    select metrics.id
			    from model_revision_metrics held
			    join metrics on metrics.id = held.metric_id
			    where held.model_revision_id = revision.id
			      and ` + staleRSCCCondition + `
			    order by metrics.id
			    limit 1
			  ) stale_rscc on true
			  order by claimed.model_id`
	rows := make([]modelComputationClaimRow, 0)
	if err := r.queriers.Querier(ctx, r.db).SelectContext(ctx, &rows, query,
		string(kind), now, limit, now.Add(lease), maxAttempts,
		lostComputationReason, fmt.Sprintf(lostComputationDetail, maxAttempts), uuid.New(),
		software.Name, software.Version, modelID,
	); err != nil {
		return nil, fmt.Errorf("claim due model computations: %w", err)
	}
	claims := make([]models.ModelComputationClaim, 0, len(rows))
	for _, row := range rows {
		claim, err := row.toModel()
		if err != nil {
			return nil, fmt.Errorf("claim of model %s: %w", row.ModelID, err)
		}
		claims = append(claims, claim)
	}
	return claims, nil
}

func (row modelComputationClaimRow) toModel() (models.ModelComputationClaim, error) {
	kind := models.ModelComputationKind(row.Kind)
	if err := kind.Validate(); err != nil {
		return models.ModelComputationClaim{}, fmt.Errorf("kind: %w", err)
	}
	modelFile, err := computationFile(row.ModelArtifactID, row.ModelName, row.ModelFormat, row.ModelURI,
		row.ModelCopyStatus, row.ModelStoredURI)
	if err != nil {
		return models.ModelComputationClaim{}, fmt.Errorf("model file: %w", err)
	}
	dataFile, err := computationFile(row.DataArtifactID, row.DataName, row.DataFormat, row.DataURI,
		row.DataCopyStatus, row.DataStoredURI)
	if err != nil {
		return models.ModelComputationClaim{}, fmt.Errorf("structure-factor file: %w", err)
	}
	return models.ModelComputationClaim{
		ModelID:             row.ModelID,
		Kind:                kind,
		ClaimID:             row.ClaimID,
		Attempts:            row.Attempts,
		QueuedFileID:        row.QueuedArtifactID,
		EntryID:             row.EntryID,
		EntryActive:         row.EntryState == string(models.EntryStateActive),
		ModelActive:         row.ModelState == string(models.ModelStateActive),
		Method:              stringPtrFromSQL(row.Method),
		PDBID:               stringPtrFromSQL(row.PDBID),
		RevisionID:          uuidPtrFromSQL(row.RevisionID),
		EntryRevisionID:     uuidPtrFromSQL(row.EntryRevisionID),
		ModelFile:           modelFile,
		DataFile:            dataFile,
		RSCCMetricID:        uuidPtrFromSQL(row.RSCCMetricID),
		CurrentRSCCMetricID: uuidPtrFromSQL(row.CurrentRSCCMetricID),
		CurrentRSCCValue:    floatPointer(row.CurrentRSCCValue),
		ResidueRSCCDue:      row.ResidueRSCCDue,
		StaleRSCCMetricID:   uuidPtrFromSQL(row.StaleRSCCMetricID),
		Rescore:             row.Rescore,
	}, nil
}

func computationFile(
	id uuid.NullUUID,
	name, format, uri, copyStatus, storedURI sql.NullString,
) (*models.ComputationFile, error) {
	if !id.Valid {
		return nil, nil //nolint:nilnil // no file is a valid answer: the job says which file is missing
	}
	file := &models.ComputationFile{
		ArtifactID: id.UUID,
		Name:       name.String,
		Format:     stringPtrFromSQL(format),
		URI:        stringPtrFromSQL(uri),
		StoredURI:  stringPtrFromSQL(storedURI),
	}
	if copyStatus.Valid {
		status := models.CopyStatus(copyStatus.String)
		if err := status.Validate(); err != nil {
			return nil, fmt.Errorf("copy status: %w", err)
		}
		file.CopyStatus = &status
	}
	return file, nil
}

// Finish records the result of the claim claimID of the model's row and ends the claim. The claim
// must still hold the row (ErrModelComputationClaimSuperseded).
func (r *ModelComputationsRepository) Finish(
	ctx context.Context,
	kind models.ModelComputationKind,
	modelID string,
	claimID uuid.UUID,
	result models.ModelComputationResult,
) error {
	if err := kind.Validate(); err != nil {
		return fmt.Errorf("finish model computation: %w", err)
	}
	if err := result.Validate(); err != nil {
		return fmt.Errorf("finish model computation of model %s: %w", modelID, err)
	}
	query := `update model_computations
			  set status = $4, reason = nullif($5, ''), detail = nullif($6, ''), model_artifact_id = $7,
			      model_revision_id = $8, entry_revision_id = $10, finished_at = $9, claim_id = null,
			      rescore = false
			  where ` + heldByClaim
	outcome, err := r.queriers.Querier(ctx, r.db).ExecContext(ctx, query,
		string(kind), modelID, claimID, string(result.Status), result.Reason, result.Detail,
		result.ModelArtifactID, result.ModelRevisionID, result.FinishedAt, result.EntryRevisionID)
	if err != nil {
		return fmt.Errorf("finish model computation of model %s: %w", modelID, err)
	}
	return requireHeldRow(outcome, modelID)
}

// Retry ends the claim claimID of the model's row and keeps the row pending until retryAt, with
// detail saying why. The claim must still hold the row (ErrModelComputationClaimSuperseded).
func (r *ModelComputationsRepository) Retry(
	ctx context.Context,
	kind models.ModelComputationKind,
	modelID string,
	claimID uuid.UUID,
	retryAt time.Time,
	detail string,
) error {
	if err := kind.Validate(); err != nil {
		return fmt.Errorf("retry model computation: %w", err)
	}
	query := `update model_computations
			  set next_attempt_at = $4, detail = nullif($5, ''), claim_id = null
			  where ` + heldByClaim
	outcome, err := r.queriers.Querier(ctx, r.db).ExecContext(ctx, query, string(kind), modelID, claimID, retryAt, detail)
	if err != nil {
		return fmt.Errorf("retry model computation of model %s: %w", modelID, err)
	}
	return requireHeldRow(outcome, modelID)
}

// Defer ends the claim claimID of the model's row, keeps the row pending until retryAt, with
// detail saying why, and gives back the attempt the claim took: the computation waits for
// something else (an edit under review, the checksum job), so the wait must not fail the row as
// lost. The claim must still hold the row (ErrModelComputationClaimSuperseded).
func (r *ModelComputationsRepository) Defer(
	ctx context.Context,
	kind models.ModelComputationKind,
	modelID string,
	claimID uuid.UUID,
	retryAt time.Time,
	detail string,
) error {
	if err := kind.Validate(); err != nil {
		return fmt.Errorf("defer model computation: %w", err)
	}
	query := `update model_computations
			  set next_attempt_at = $4, detail = nullif($5, ''), attempts = greatest(attempts - 1, 0),
			      claim_id = null
			  where ` + heldByClaim
	outcome, err := r.queriers.Querier(ctx, r.db).ExecContext(ctx, query, string(kind), modelID, claimID, retryAt, detail)
	if err != nil {
		return fmt.Errorf("defer model computation of model %s: %w", modelID, err)
	}
	return requireHeldRow(outcome, modelID)
}

// Counts are how many rows of kind have each status and reason, for the job's summary and the
// rollout report.
func (r *ModelComputationsRepository) Counts(
	ctx context.Context,
	kind models.ModelComputationKind,
) ([]models.ModelComputationCount, error) {
	if err := kind.Validate(); err != nil {
		return nil, fmt.Errorf("count model computations: %w", err)
	}
	var rows []struct {
		Status string `db:"status"`
		Reason string `db:"reason"`
		Count  int64  `db:"count"`
	}
	query := `select status, coalesce(reason, '') as reason, count(*) as count
			  from model_computations
			  where kind = $1
			  group by status, reason
			  order by status, reason`
	if err := r.queriers.Querier(ctx, r.db).SelectContext(ctx, &rows, query, string(kind)); err != nil {
		return nil, fmt.Errorf("count model computations: %w", err)
	}
	counts := make([]models.ModelComputationCount, 0, len(rows))
	for _, row := range rows {
		status := models.ModelComputationStatus(row.Status)
		if err := status.Validate(); err != nil {
			return nil, fmt.Errorf("count model computations: %w", err)
		}
		counts = append(counts, models.ModelComputationCount{Status: status, Reason: row.Reason, Count: row.Count})
	}
	return counts, nil
}

// heldByClaim holds for the row of kind $1 and model $2 while the claim $3 holds it. Finish,
// Retry and Defer put their own values after these three.
const heldByClaim = `kind = $1 and model_id = $2 and status = 'pending' and claim_id = $3`

func requireHeldRow(result sql.Result, modelID string) error {
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count changed rows: %w", err)
	}
	if changed != 1 {
		return fmt.Errorf("model %s: %w", modelID, ErrModelComputationClaimSuperseded)
	}
	return nil
}
