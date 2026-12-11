package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"

	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
)

var ErrResidueValueSetNotFound = errors.New("db: residue value set not found")

// ResidueValueSetsRepository is the residue_value_sets table: the residue rows derived from each
// model file, one row per producer.
type ResidueValueSetsRepository struct {
	db       *sqlx.DB
	queriers *QuerierProvider
}

func NewResidueValueSetsRepository(database *sqlx.DB, queriers *QuerierProvider) *ResidueValueSetsRepository {
	return &ResidueValueSetsRepository{db: database, queriers: queriers}
}

// ResidueValueSetWrite is one producer's rows of a model file, as a read stores them. The run that
// records the producer is named by RunName, SoftwareName, SoftwareVersion and Parameters; Report,
// when set, is a file the read wrote besides the rows, recorded as the run's output.
type ResidueValueSetWrite struct {
	Producer           residuevalues.Producer
	RulesVersion       string
	Rows               []residuevalues.Row
	Residues           int
	ConformerRows      int
	UnnumberedResidues int
	Mapping            *models.FileResidueMapping
	RunName            string
	SoftwareName       string
	SoftwareVersion    string
	Parameters         map[string]any
	Report             *ResidueValueSetReport
}

// ResidueValueSetReport is a file a read wrote with its rows (the coordinate-index job's member
// report), already in our bucket: the artifact to create for it.
type ResidueValueSetReport struct {
	File models.Artifact
}

type residueValueSetRow struct {
	ArtifactID              uuid.UUID      `db:"artifact_id"`
	Producer                string         `db:"producer"`
	RunID                   uuid.UUID      `db:"run_id"`
	RulesVersion            string         `db:"rules_version"`
	ReadAt                  time.Time      `db:"read_at"`
	Residues                int            `db:"residues"`
	ConformerRows           int            `db:"conformer_rows"`
	UnnumberedResidues      int            `db:"unnumbered_residues"`
	ResidueMapping          sql.NullString `db:"residue_mapping"`
	ResidueMappingCheckedAt sql.NullTime   `db:"residue_mapping_checked_at"`
	Data                    []byte         `db:"data"`
	SoftwareName            sql.NullString `db:"software_name"`
	SoftwareVersion         sql.NullString `db:"software_version"`
	Parameters              []byte         `db:"parameters"`
	ArtifactSHA256          sql.NullString `db:"sha256"`
}

// Get returns a producer's rows of a model file with the source of their values, or
// ErrResidueValueSetNotFound when the file has none from that producer.
func (r *ResidueValueSetsRepository) Get(
	ctx context.Context,
	artifactID uuid.UUID,
	producer residuevalues.Producer,
) (*models.ResidueValueSet, error) {
	return r.get(ctx, artifactID, producer, "", nil)
}

// GetForRevision is the file's residue value set from that producer (Get) when the model revision
// links every other file the set's run read (model_revision_artifacts), and
// ErrResidueValueSetNotFound otherwise. A per-residue rscc set read the file and the deposited
// structure factors: when the revision no longer links those data (it removed or replaced them, or
// another model that shares the file has other data), the values are not the revision's.
func (r *ResidueValueSetsRepository) GetForRevision(
	ctx context.Context,
	revisionID uuid.UUID,
	artifactID uuid.UUID,
	producer residuevalues.Producer,
) (*models.ResidueValueSet, error) {
	return r.get(ctx, artifactID, producer, `
			    and not exists (
			      select 1 from run_artifacts input
			      where input.run_id = sets.run_id and input.direction = 'input'
			        and input.artifact_id <> sets.artifact_id
			        and not exists (
			          select 1 from model_revision_artifacts link
			          where link.model_revision_id = $3 and link.artifact_id = input.artifact_id
			        )
			    )`, &revisionID)
}

// get reads the file's set from that producer, with condition (on "sets", whose $3 is revisionID
// when given) added to the lookup.
func (r *ResidueValueSetsRepository) get(
	ctx context.Context,
	artifactID uuid.UUID,
	producer residuevalues.Producer,
	condition string,
	revisionID *uuid.UUID,
) (*models.ResidueValueSet, error) {
	if err := producer.Validate(); err != nil {
		return nil, fmt.Errorf("get residue value set: %w", err)
	}
	query := `select sets.artifact_id, sets.producer, sets.run_id, sets.rules_version, sets.read_at, sets.residues,
			         sets.conformer_rows, sets.unnumbered_residues, sets.residue_mapping, sets.residue_mapping_checked_at,
			         sets.data, runs.software_name, runs.software_version, runs.parameters, artifacts.sha256
			  from residue_value_sets sets
			  join runs on runs.id = sets.run_id
			  join artifacts on artifacts.id = sets.artifact_id
			  where sets.artifact_id = $1 and sets.producer = $2` + condition
	args := []any{artifactID, string(producer)}
	if revisionID != nil {
		args = append(args, *revisionID)
	}
	var row residueValueSetRow
	if err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &row, query, args...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrResidueValueSetNotFound
		}
		return nil, fmt.Errorf("get residue value set of %s: %w", artifactID, err)
	}
	set, err := row.toModel()
	if err != nil {
		return nil, fmt.Errorf("read residue value set of %s: %w", artifactID, err)
	}
	return set, nil
}

func (row residueValueSetRow) toModel() (*models.ResidueValueSet, error) {
	producer := residuevalues.Producer(row.Producer)
	if err := producer.Validate(); err != nil {
		return nil, fmt.Errorf("producer: %w", err)
	}
	rows, err := residuevalues.Decode(row.Data)
	if err != nil {
		return nil, fmt.Errorf("decode rows: %w", err)
	}
	parameters := map[string]any{}
	if err := unmarshalJSON(row.Parameters, &parameters); err != nil {
		return nil, fmt.Errorf("decode run parameters: %w", err)
	}
	set := &models.ResidueValueSet{
		ArtifactID:         row.ArtifactID,
		Producer:           producer,
		RunID:              row.RunID,
		RulesVersion:       row.RulesVersion,
		ReadAt:             row.ReadAt,
		Residues:           row.Residues,
		ConformerRows:      row.ConformerRows,
		UnnumberedResidues: row.UnnumberedResidues,
		Rows:               rows,
		SoftwareName:       stringPtrFromSQL(row.SoftwareName),
		SoftwareVersion:    stringPtrFromSQL(row.SoftwareVersion),
		Parameters:         parameters,
		ArtifactSHA256:     stringPtrFromSQL(row.ArtifactSHA256),
	}
	if row.ResidueMapping.Valid {
		outcome := models.ResidueMapping(row.ResidueMapping.String)
		if err := outcome.Validate(); err != nil {
			return nil, fmt.Errorf("read residue mapping: %w", err)
		}
		set.Mapping = &models.FileResidueMapping{Outcome: outcome, CheckedAt: row.ResidueMappingCheckedAt.Time}
	}
	return set, nil
}

// replace stores a producer's rows of a model file, replacing what an earlier read stored, under the
// run of the set: created with the first set, rewritten by every later read (the read replaces what
// the run describes). Run file links are written once, so a run with files is never rewritten: a read
// with a report (write.Report), or after a read that recorded one, gets a new run, and the set moves
// to it. The report becomes an artifact, linked to the run as its output and the model file as its
// input. It must run inside a transaction.
func (r *ResidueValueSetsRepository) replace(
	ctx context.Context,
	runs *RunsRepository,
	artifacts *ArtifactsRepository,
	artifactID uuid.UUID,
	write ResidueValueSetWrite,
	readAt time.Time,
) error {
	if err := write.Producer.Validate(); err != nil {
		return fmt.Errorf("residue value set: %w", err)
	}
	if write.RulesVersion == "" {
		return errors.New("residue value set: no rules version")
	}
	data, err := residuevalues.Encode(write.Rows)
	if err != nil {
		return fmt.Errorf("encode residue rows: %w", err)
	}
	var mapping, mappingCheckedAt any
	if write.Mapping != nil {
		if err := write.Mapping.Outcome.Validate(); err != nil {
			return fmt.Errorf("residue value set: %w", err)
		}
		mapping, mappingCheckedAt = string(write.Mapping.Outcome), write.Mapping.CheckedAt
	}
	parameters, err := marshalJSON(write.Parameters)
	if err != nil {
		return fmt.Errorf("encode run parameters: %w", err)
	}
	querier := r.queriers.Querier(ctx, r.db)
	var runID uuid.UUID
	err = querier.GetContext(ctx, &runID,
		`select run_id from residue_value_sets where artifact_id = $1 and producer = $2 for update`,
		artifactID, string(write.Producer))
	newRun := write.Report != nil
	switch {
	case errors.Is(err, sql.ErrNoRows):
		newRun = true
	case err != nil:
		return fmt.Errorf("lock residue value set: %w", err)
	case !newRun:
		if err := querier.GetContext(ctx, &newRun,
			`select exists(select 1 from run_artifacts where run_id = $1)`, runID); err != nil {
			return fmt.Errorf("look for files of the run of the residue rows: %w", err)
		}
	}
	if newRun {
		run, err := runs.Create(ctx, models.Run{
			ID:              uuid.New(),
			Name:            write.RunName,
			SoftwareName:    &write.SoftwareName,
			SoftwareVersion: &write.SoftwareVersion,
			Parameters:      write.Parameters,
			Metadata:        map[string]any{},
			StartedAt:       &readAt,
			FinishedAt:      &readAt,
			CreatedBy:       uuid.MustParse(models.SystemUserID),
			CreatedAt:       readAt,
			UpdatedAt:       readAt,
		})
		if err != nil {
			return fmt.Errorf("create the run of the residue rows: %w", err)
		}
		runID = run.ID
	} else {
		updated, err := querier.ExecContext(ctx,
			`update runs
			 set name = $2, software_name = $3, software_version = $4, parameters = cast($5 as jsonb),
			     started_at = $6, finished_at = $6, updated_at = $6
			 where id = $1`,
			runID, write.RunName, write.SoftwareName, write.SoftwareVersion, parameters, readAt)
		if err != nil {
			return fmt.Errorf("rewrite the run of the residue rows: %w", err)
		}
		changed, err := updated.RowsAffected()
		if err != nil {
			return fmt.Errorf("count rewritten runs: %w", err)
		}
		if changed != 1 {
			return fmt.Errorf("rewrite the run %s of the residue rows: changed %d rows", runID, changed)
		}
	}
	if write.Report != nil {
		if err := recordRunReport(ctx, runs, artifacts, runID, artifactID, *write.Report, readAt); err != nil {
			return err
		}
	}
	_, err = querier.ExecContext(ctx,
		`insert into residue_value_sets(artifact_id, producer, run_id, rules_version, read_at, residues, conformer_rows,
		                                unnumbered_residues, residue_mapping, residue_mapping_checked_at, data)
		 values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		 on conflict (artifact_id, producer) do update
		 set run_id = excluded.run_id, rules_version = excluded.rules_version, read_at = excluded.read_at,
		     residues = excluded.residues, conformer_rows = excluded.conformer_rows,
		     unnumbered_residues = excluded.unnumbered_residues, residue_mapping = excluded.residue_mapping,
		     residue_mapping_checked_at = excluded.residue_mapping_checked_at, data = excluded.data`,
		artifactID, string(write.Producer), runID, write.RulesVersion, readAt, write.Residues, write.ConformerRows,
		write.UnnumberedResidues, mapping, mappingCheckedAt, data)
	if err != nil {
		return fmt.Errorf("store residue value set: %w", err)
	}
	return nil
}

// RunResidueValueSet is a producer's rows of a model file stored under a run another write creates:
// the model RSCC job's per-residue RSCC, under the run that computed it with the whole-model value.
// Its rows are whole-residue rows, each with the producer's value; the residues of the producer
// that matched no row of the file are counted, not stored.
type RunResidueValueSet struct {
	Producer          residuevalues.Producer
	RulesVersion      string
	Rows              []residuevalues.Row
	UnmatchedResidues int
	// MatchedReadAt is the read_at of the coordinate read whose rows the set's rows were matched
	// to. It is stored as the set's read_at, so a later read of the file, which may number residues
	// the set has no value for, shows (residueRSCCDueCondition).
	MatchedReadAt time.Time
}

// check refuses a set a run does not store: a producer whose rows a read stores with a run of its
// own (replace), a row that is not a whole residue or lacks the producer's value.
func (set RunResidueValueSet) check() error {
	switch set.Producer {
	case residuevalues.ProducerRSCC:
	case residuevalues.ProducerCoordinateRead:
		return fmt.Errorf("residue value set: producer %s is stored by the coordinate read", set.Producer)
	default:
		if err := set.Producer.Validate(); err != nil {
			return fmt.Errorf("residue value set: %w", err)
		}
		return fmt.Errorf("residue value set: producer %s has no rule for a run's rows", set.Producer)
	}
	switch {
	case set.MatchedReadAt.IsZero():
		return errors.New("residue value set: no coordinate read the rows were matched to")
	case set.RulesVersion == "":
		return errors.New("residue value set: no rules version")
	case set.UnmatchedResidues < 0:
		return fmt.Errorf("residue value set: %d unmatched residues", set.UnmatchedResidues)
	}
	for index, row := range set.Rows {
		if !row.IsWholeResidue() {
			return fmt.Errorf("residue value set: row %d (%s %d) is a conformer row", index, row.LabelAsymID, row.LabelSeqID)
		}
		if row.RSCC == nil {
			return fmt.Errorf("residue value set: row %d (%s %d) has no rscc", index, row.LabelAsymID, row.LabelSeqID)
		}
	}
	return nil
}

// StoreForRun stores a producer's rows of a model file under runID, which the caller created,
// replacing what the file held from that producer: the rows then belong to the latest run, and
// the earlier run keeps its own files and links. The set has no residue mapping: its rows carry the
// numbering of the coordinate read they were matched to, whose read_at is the set's
// (MatchedReadAt). It must run inside a transaction.
func (r *ResidueValueSetsRepository) StoreForRun(
	ctx context.Context,
	artifactID uuid.UUID,
	set RunResidueValueSet,
	runID uuid.UUID,
) error {
	if err := set.check(); err != nil {
		return err
	}
	data, err := residuevalues.Encode(set.Rows)
	if err != nil {
		return fmt.Errorf("encode residue rows: %w", err)
	}
	_, err = r.queriers.Querier(ctx, r.db).ExecContext(ctx,
		`insert into residue_value_sets(artifact_id, producer, run_id, rules_version, read_at, residues, conformer_rows,
		                                unnumbered_residues, residue_mapping, residue_mapping_checked_at, data)
		 values ($1, $2, $3, $4, $5, $6, 0, $7, null, null, $8)
		 on conflict (artifact_id, producer) do update
		 set run_id = excluded.run_id, rules_version = excluded.rules_version, read_at = excluded.read_at,
		     residues = excluded.residues, conformer_rows = excluded.conformer_rows,
		     unnumbered_residues = excluded.unnumbered_residues, residue_mapping = null,
		     residue_mapping_checked_at = null, data = excluded.data`,
		artifactID, string(set.Producer), runID, set.RulesVersion, set.MatchedReadAt, len(set.Rows), set.UnmatchedResidues, data)
	if err != nil {
		return fmt.Errorf("store %s residue value set: %w", set.Producer, err)
	}
	return nil
}

// recordRunReport creates the artifact of a report a read wrote and links it to the read's run as its
// output, with the model file the read took as its input.
func recordRunReport(
	ctx context.Context,
	runs *RunsRepository,
	artifacts *ArtifactsRepository,
	runID uuid.UUID,
	modelFileID uuid.UUID,
	report ResidueValueSetReport,
	readAt time.Time,
) error {
	file := report.File
	file.CreatedAt = readAt
	if _, err := artifacts.Create(ctx, file); err != nil {
		return fmt.Errorf("record the report file: %w", err)
	}
	if err := runs.AttachArtifact(ctx, runID, file.ID, models.RunArtifactDirectionOutput); err != nil {
		return fmt.Errorf("link the report file to its run: %w", err)
	}
	if err := runs.AttachArtifact(ctx, runID, modelFileID, models.RunArtifactDirectionInput); err != nil {
		return fmt.Errorf("link the model file to the report's run: %w", err)
	}
	return nil
}

type depositedResidueRowsRow struct {
	ModelRevisionID uuid.UUID `db:"id"`
	ResidueData     []byte    `db:"residue_data"`
	Source          []byte    `db:"source"`
}

// DepositedRowsOfEntry returns the residue data of an entry's active Deposited model revision, with
// its recorded source, or nil when the entry has no active Deposited model. With several Deposited
// models (re-refinements), the oldest active revision with a primary file's, as DepositedFileOf
// picks the deposited mmCIF that maps the residues of the entry's files: a revision without a file
// mapped nothing, so its rows are never joined to rows the mapping numbered.
func (r *ResidueValueSetsRepository) DepositedRowsOfEntry(ctx context.Context, entryID string) (*models.DepositedResidueRows, error) {
	// A JSON null counts as no value, as a missing key does.
	query := `select deposited.id,
			         coalesce(nullif(deposited.metadata -> 'residue_data', 'null'::jsonb), '[]'::jsonb) as residue_data,
			         nullif(deposited.field_sources -> '/metadata/residue_data', 'null'::jsonb) as source
			  from models
			  join model_revisions deposited on deposited.model_id = models.id and deposited.state = 'active'
			  where models.entry_id = $1 and deposited.metadata ->> 'model_type' = 'Deposited'
			    and deposited.primary_artifact_id is not null
			  order by deposited.created_at, deposited.id
			  limit 1`
	var row depositedResidueRowsRow
	if err := r.queriers.Querier(ctx, r.db).GetContext(ctx, &row, query, entryID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("get the deposited residue data of entry %s: %w", entryID, err)
	}
	deposited := &models.DepositedResidueRows{ModelRevisionID: row.ModelRevisionID}
	if err := unmarshalJSON(row.ResidueData, &deposited.Rows); err != nil {
		return nil, fmt.Errorf("decode the deposited residue data of entry %s: %w", entryID, err)
	}
	if len(row.Source) > 0 {
		var source models.FieldSource
		if err := unmarshalJSON(row.Source, &source); err != nil {
			return nil, fmt.Errorf("decode the deposited residue data source of entry %s: %w", entryID, err)
		}
		if err := source.Source.Validate(); err != nil {
			return nil, fmt.Errorf("deposited residue data source of entry %s: %w", entryID, err)
		}
		deposited.Source = &source
	}
	return deposited, nil
}
