package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"

	"dynamic-pdb/backend/internal/models"
)

// ArchiveImportsRepository is the archive import job's ledger: one row per run in
// archive_import_runs, and the latest decision per PDB ID in archive_import_items.
type ArchiveImportsRepository struct {
	db       *sqlx.DB
	queriers *QuerierProvider
}

func NewArchiveImportsRepository(database *sqlx.DB, queriers *QuerierProvider) *ArchiveImportsRepository {
	return &ArchiveImportsRepository{
		db:       database,
		queriers: queriers,
	}
}

// StartRun stores a new run as running.
func (r *ArchiveImportsRepository) StartRun(ctx context.Context, run models.ArchiveImportRun) error {
	query := `insert into archive_import_runs(id, mode, dry_run, released_from, released_to, status, started_at)
			  values ($1, $2, $3, $4, $5, 'running', $6)`
	if _, err := r.queriers.Querier(ctx, r.db).ExecContext(ctx, query,
		run.ID, string(run.Mode), run.DryRun, run.ReleasedFrom, run.ReleasedTo, run.StartedAt,
	); err != nil {
		return fmt.Errorf("start archive import run: %w", err)
	}
	return nil
}

// FinishRun stores how a run ended and its counts. run.Error is set only for a failed run.
func (r *ArchiveImportsRepository) FinishRun(ctx context.Context, run models.ArchiveImportRun) error {
	if run.Status == models.ArchiveImportRunRunning {
		return errors.New("finish archive import run: status must not be running")
	}
	if run.FinishedAt == nil {
		return errors.New("finish archive import run: finished_at is required")
	}
	query := `update archive_import_runs
			  set status = $2, listed = $3, added = $4, skipped_rule = $5, held_rerefinement = $6,
			      already_held = $7, failed = $8, error = $9, finished_at = $10, previously_decided = $11
			  where id = $1 and status = 'running'`
	result, err := r.queriers.Querier(ctx, r.db).ExecContext(ctx, query,
		run.ID, string(run.Status), run.Listed,
		run.Counts[models.ArchiveImportAdded],
		run.Counts[models.ArchiveImportSkippedRule],
		run.Counts[models.ArchiveImportHeldRerefinement],
		run.Counts[models.ArchiveImportAlreadyHeld],
		run.Counts[models.ArchiveImportFailed],
		run.Error, *run.FinishedAt, run.PreviouslyDecided,
	)
	if err != nil {
		return fmt.Errorf("finish archive import run %s: %w", run.ID, err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count finished archive import runs: %w", err)
	}
	if updated != 1 {
		return fmt.Errorf("finish archive import run %s: no running run with this id", run.ID)
	}
	return nil
}

// LastCompleteWindowEnd returns the end of the release window of the latest complete real run of
// mode, or nil when there is none. Dry runs and partial runs do not count.
func (r *ArchiveImportsRepository) LastCompleteWindowEnd(
	ctx context.Context,
	mode models.ArchiveImportMode,
) (*time.Time, error) {
	var end sql.NullTime
	query := `select max(released_to) from archive_import_runs
			  where mode = $1 and status = 'complete' and not dry_run`
	if err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &end, query, string(mode)); err != nil {
		return nil, fmt.Errorf("get last complete %s archive import window: %w", mode, err)
	}
	if !end.Valid {
		return nil, nil
	}
	return new(end.Time.UTC()), nil
}

// Settled returns which of pdbIDs need no new decision: a real run added them, filed them as a
// re-refinement, found an active entry or model holding them, failed on them maxAttempts times,
// or skipped them by rule (other than not_released, which may change). A holder in review is not
// settled: a reviewer may reject it, and then the PDB ID is judged again. Rows a dry run wrote do
// not count.
func (r *ArchiveImportsRepository) Settled(
	ctx context.Context,
	pdbIDs []string,
	rule string,
	maxAttempts int,
) (map[string]bool, error) {
	if maxAttempts <= 0 {
		return nil, errors.New("max attempts must be positive")
	}
	settled := make(map[string]bool, len(pdbIDs))
	if len(pdbIDs) == 0 {
		return settled, nil
	}
	query := `select pdb_id from archive_import_items
			  where pdb_id = any($1)
			    and not dry_run
			    and (outcome in ('added', 'held_rerefinement')
			         or (outcome = 'already_held' and reason = 'active')
			         or (outcome = 'failed' and attempts >= $3)
			         or (outcome = 'skipped_rule' and reason <> 'not_released' and rule = $2))`
	var rows []string
	if err := r.queriers.Querier(ctx, r.db).SelectContext(ctx, &rows, query,
		pq.Array(pdbIDs), rule, maxAttempts,
	); err != nil {
		return nil, fmt.Errorf("list settled archive import items: %w", err)
	}
	for _, pdbID := range rows {
		settled[pdbID] = true
	}
	return settled, nil
}

// Retryable returns the PDB IDs a real run failed on fewer than maxAttempts times in a row,
// oldest release first. A run tries them again even when they are outside its release window.
func (r *ArchiveImportsRepository) Retryable(ctx context.Context, maxAttempts int) ([]string, error) {
	if maxAttempts <= 0 {
		return nil, errors.New("max attempts must be positive")
	}
	query := `select pdb_id from archive_import_items
			  where not dry_run and outcome = 'failed' and attempts < $1
			  order by released_on nulls last, pdb_id`
	pdbIDs := []string{}
	if err := r.queriers.Querier(ctx, r.db).SelectContext(ctx, &pdbIDs, query, maxAttempts); err != nil {
		return nil, fmt.Errorf("list retryable archive import items: %w", err)
	}
	return pdbIDs, nil
}

// Record stores the decision for one PDB ID. A real run replaces the row; attempts counts the real
// runs in a row that reached the same outcome. A dry run writes or replaces only a row that a dry
// run wrote.
func (r *ArchiveImportsRepository) Record(ctx context.Context, item models.ArchiveImportItem) error {
	var reason *string
	if item.Reason != nil {
		reason = new(string(*item.Reason))
	}
	query := `insert into archive_import_items(
			    pdb_id, run_id, outcome, reason, rule, released_on, entry_id, model_id, original_pdb_id,
			    error, dry_run
			  ) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			  on conflict (pdb_id) do update set
			    run_id = excluded.run_id,
			    outcome = excluded.outcome,
			    reason = excluded.reason,
			    rule = excluded.rule,
			    released_on = excluded.released_on,
			    entry_id = excluded.entry_id,
			    model_id = excluded.model_id,
			    original_pdb_id = excluded.original_pdb_id,
			    error = excluded.error,
			    dry_run = excluded.dry_run,
			    attempts = case when archive_import_items.dry_run or excluded.dry_run
			                         or archive_import_items.outcome <> excluded.outcome then 1
			                    else archive_import_items.attempts + 1 end,
			    updated_at = now()
			  where not excluded.dry_run or archive_import_items.dry_run`
	if _, err := r.queriers.Querier(ctx, r.db).ExecContext(ctx, query,
		item.PDBID, item.RunID, string(item.Outcome), reason, item.Rule, item.ReleasedOn,
		item.EntryID, item.ModelID, item.OriginalPDBID, item.Error, item.DryRun,
	); err != nil {
		return fmt.Errorf("record archive import of %s: %w", item.PDBID, err)
	}
	return nil
}

// GetItem returns the decision stored for pdbID, or nil when there is none.
func (r *ArchiveImportsRepository) GetItem(ctx context.Context, pdbID string) (*models.ArchiveImportItem, error) {
	var row archiveImportItemRow
	query := `select pdb_id, run_id, outcome, reason, rule, released_on, entry_id, model_id,
			         original_pdb_id, error, dry_run, attempts
			  from archive_import_items where pdb_id = $1`
	err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &row, query, pdbID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get archive import of %s: %w", pdbID, err)
	}
	return new(row.model()), nil
}

// GetRun returns the run with id.
func (r *ArchiveImportsRepository) GetRun(ctx context.Context, id uuid.UUID) (*models.ArchiveImportRun, error) {
	var row archiveImportRunRow
	query := `select id, mode, dry_run, released_from, released_to, status, listed, previously_decided, added, skipped_rule,
			         held_rerefinement, already_held, failed, error, started_at, finished_at
			  from archive_import_runs where id = $1`
	if err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &row, query, id); err != nil {
		return nil, fmt.Errorf("get archive import run %s: %w", id, err)
	}
	return new(row.model()), nil
}

type archiveImportItemRow struct {
	PDBID         string         `db:"pdb_id"`
	RunID         uuid.UUID      `db:"run_id"`
	Outcome       string         `db:"outcome"`
	Reason        sql.NullString `db:"reason"`
	Rule          sql.NullString `db:"rule"`
	ReleasedOn    sql.NullTime   `db:"released_on"`
	EntryID       sql.NullString `db:"entry_id"`
	ModelID       sql.NullString `db:"model_id"`
	OriginalPDBID sql.NullString `db:"original_pdb_id"`
	Error         sql.NullString `db:"error"`
	DryRun        bool           `db:"dry_run"`
	Attempts      int            `db:"attempts"`
}

func (row archiveImportItemRow) model() models.ArchiveImportItem {
	item := models.ArchiveImportItem{
		PDBID:         row.PDBID,
		RunID:         row.RunID,
		Outcome:       models.ArchiveImportOutcome(row.Outcome),
		Rule:          stringPtrFromSQL(row.Rule),
		EntryID:       stringPtrFromSQL(row.EntryID),
		ModelID:       stringPtrFromSQL(row.ModelID),
		OriginalPDBID: stringPtrFromSQL(row.OriginalPDBID),
		Error:         stringPtrFromSQL(row.Error),
		DryRun:        row.DryRun,
		Attempts:      row.Attempts,
	}
	if row.Reason.Valid {
		item.Reason = new(models.ArchiveImportReason(row.Reason.String))
	}
	if row.ReleasedOn.Valid {
		item.ReleasedOn = new(row.ReleasedOn.Time.UTC())
	}
	return item
}

type archiveImportRunRow struct {
	ID                uuid.UUID      `db:"id"`
	Mode              string         `db:"mode"`
	DryRun            bool           `db:"dry_run"`
	ReleasedFrom      time.Time      `db:"released_from"`
	ReleasedTo        time.Time      `db:"released_to"`
	Status            string         `db:"status"`
	Listed            int            `db:"listed"`
	PreviouslyDecided int            `db:"previously_decided"`
	Added             int            `db:"added"`
	SkippedRule       int            `db:"skipped_rule"`
	HeldRerefinement  int            `db:"held_rerefinement"`
	AlreadyHeld       int            `db:"already_held"`
	Failed            int            `db:"failed"`
	Error             sql.NullString `db:"error"`
	StartedAt         time.Time      `db:"started_at"`
	FinishedAt        sql.NullTime   `db:"finished_at"`
}

func (row archiveImportRunRow) model() models.ArchiveImportRun {
	run := models.ArchiveImportRun{
		ID:                row.ID,
		Mode:              models.ArchiveImportMode(row.Mode),
		DryRun:            row.DryRun,
		ReleasedFrom:      row.ReleasedFrom.UTC(),
		ReleasedTo:        row.ReleasedTo.UTC(),
		Status:            models.ArchiveImportRunStatus(row.Status),
		Listed:            row.Listed,
		PreviouslyDecided: row.PreviouslyDecided,
		Counts: map[models.ArchiveImportOutcome]int{
			models.ArchiveImportAdded:            row.Added,
			models.ArchiveImportSkippedRule:      row.SkippedRule,
			models.ArchiveImportHeldRerefinement: row.HeldRerefinement,
			models.ArchiveImportAlreadyHeld:      row.AlreadyHeld,
			models.ArchiveImportFailed:           row.Failed,
		},
		Error:     stringPtrFromSQL(row.Error),
		StartedAt: row.StartedAt.UTC(),
	}
	if row.FinishedAt.Valid {
		run.FinishedAt = new(row.FinishedAt.Time.UTC())
	}
	return run
}
