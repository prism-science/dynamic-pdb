package jobs

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/cif"
)

// altlocModelTypes are the model types the recompute runs for.
var altlocModelTypes = []models.StructureModelType{models.StructureModelTypeDeposited, models.StructureModelTypeMulticonformer}

// altlocJob makes a recompute job whose writer does not wait between writes.
func (f *revisionFixture) altlocJob(t *testing.T, cfg AltlocRecomputeConfig) *AltlocRecomputeJob {
	t.Helper()
	return f.altlocJobLogging(t, cfg, slog.New(slog.DiscardHandler))
}

func (f *revisionFixture) altlocJobLogging(t *testing.T, cfg AltlocRecomputeConfig, logger *slog.Logger) *AltlocRecomputeJob {
	t.Helper()
	if cfg.Rate == 0 {
		cfg.Rate = 1000
	}
	if cfg.PageSize == 0 {
		cfg.PageSize = 2
	}
	job, err := NewAltlocRecomputeJob(f.database, cfg, logger)
	require.NoError(t, err)
	job.writer.pacer.sleep = func(context.Context, time.Duration) error { return nil }
	return job
}

func (f *revisionFixture) recompute(t *testing.T, cfg AltlocRecomputeConfig) {
	t.Helper()
	require.NoError(t, f.altlocJob(t, cfg).Run(context.Background()))
}

// listed is what the run's listing returns for the fixture's models of modelType.
func (f *revisionFixture) listed(t *testing.T, modelType models.StructureModelType) []db.AltlocRevision {
	t.Helper()
	revisions, err := f.database.AltlocFractions.ActiveAfter(context.Background(), modelType, db.AltlocPageKey{}, time.Now().UTC(), 10)
	require.NoError(t, err)
	return revisions
}

// finishedLog is the "altloc recompute finished" line of a run's JSON logs.
func finishedLog(t *testing.T, logs string) map[string]any {
	t.Helper()
	var finished map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		var record map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &record))
		if record["msg"] == "altloc recompute finished" {
			finished = record
		}
	}
	require.NotNil(t, finished)
	return finished
}

func Test_should_give_a_model_the_index_value_as_a_new_revision_when_its_stored_value_differs(t *testing.T) {
	for _, modelType := range altlocModelTypes {
		t.Run(string(modelType), func(t *testing.T) {
			// given
			fixture := newRevisionFixture(t)
			model := fixture.typedModel(t, modelType, ptr(0.5))
			fixture.counted(t, model.file, 10, 3)
			fixture.indexed(t, model)

			// when
			fixture.recompute(t, AltlocRecomputeConfig{ModelType: modelType, Apply: true})

			// then
			active := fixture.active(t, model)
			assert.NotEqual(t, model.revisionID, active.ID)
			assert.Equal(t, uuid.Version(7), active.ID.Version())
			require.NotNil(t, active.Metadata.AltLocFraction)
			assert.Equal(t, 0.3, *active.Metadata.AltLocFraction)
			require.NotNil(t, active.Metadata.ModelType)
			assert.Equal(t, modelType, *active.Metadata.ModelType)
			assert.Equal(t, []string{"A. Author"}, active.Metadata.Authors)
			require.NotNil(t, active.ParentRevisionID)
			assert.Equal(t, model.revisionID, *active.ParentRevisionID)
			require.NotNil(t, active.RevisionNumber)
			assert.Equal(t, 2, *active.RevisionNumber)
			assert.Equal(t, uuid.MustParse(models.SystemUserID), active.CreatedBy)
			assert.Equal(t, models.FieldSources{models.ModelFieldAuthors: {Source: models.FieldSourceDepositor}}, active.FieldSources)
			require.NotNil(t, active.ChangeSummary)
			assert.Equal(t, "altloc_fraction recomputed from the coordinate index (residues with 2 or more conformers ÷ residues, count version "+
				cif.ResidueCountVersion+"): 0.5 → 0.3", *active.ChangeSummary)
			assert.Equal(t, fixture.links(t, "model_revision_artifacts", "artifact_id", model.revisionID),
				fixture.links(t, "model_revision_artifacts", "artifact_id", active.ID))
			assert.Equal(t, []string{fixture.runID.String()}, fixture.links(t, "model_revision_runs", "run_id", active.ID))
			assert.Equal(t, []string{model.metricID.String()}, fixture.links(t, "model_revision_metrics", "metric_id", active.ID))
			assert.Equal(t, "archived", fixture.revisionState(t, model.revisionID))
			assert.Equal(t, []string{active.ID.String()}, fixture.searchRows(t, model.entryID))
		})
	}
}

func Test_should_give_a_deposited_model_without_a_stored_value_the_index_value_when_its_file_is_counted(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeDeposited, nil)
	fixture.counted(t, model.file, 4, 1)

	// when
	fixture.recompute(t, AltlocRecomputeConfig{ModelType: models.StructureModelTypeDeposited, Apply: true})

	// then
	active := fixture.active(t, model)
	require.NotNil(t, active.Metadata.AltLocFraction)
	assert.Equal(t, 0.25, *active.Metadata.AltLocFraction)
	require.NotNil(t, active.ChangeSummary)
	assert.True(t, strings.HasSuffix(*active.ChangeSummary, ": none → 0.25"), *active.ChangeSummary)
}

func Test_should_leave_models_as_they_are_when_the_index_gives_no_new_value_or_the_model_is_of_another_type(t *testing.T) {
	for _, modelType := range altlocModelTypes {
		t.Run(string(modelType), func(t *testing.T) {
			// given
			fixture := newRevisionFixture(t)
			var left []fixtureModel
			noSet := fixture.typedModel(t, modelType, ptr(0.5))
			left = append(left, noSet)
			pending := fixture.typedModel(t, modelType, ptr(0.5))
			fixture.exec(t, `insert into coordinate_index_sets (artifact_id) values ($1)`, pending.file)
			left = append(left, pending)
			failed := fixture.typedModel(t, modelType, ptr(0.5))
			fixture.exec(t, `insert into coordinate_index_sets (artifact_id, status, last_error) values ($1, 'failed', 'unreadable')`, failed.file)
			left = append(left, failed)
			readWithoutCounts := fixture.typedModel(t, modelType, ptr(0.5))
			fixture.exec(t, `insert into coordinate_index_sets (artifact_id, status, reader_version, read_at) values ($1, 'done', '1.1.0', now())`,
				readWithoutCounts.file)
			left = append(left, readWithoutCounts)
			// A file of several models (an NMR deposition, say) is read as an ensemble's frames and
			// gets no counts.
			frames := fixture.typedModel(t, modelType, ptr(0.5))
			fixture.exec(t, `insert into coordinate_index_sets (artifact_id, status, reader_version, read_at, residues_version,
			                     conformers, read_as_ensemble_type)
			                 values ($1, 'done', '1.1.0', now(), $2, 'ensemble_model_frames', false)`, frames.file, cif.ResidueCountVersion)
			left = append(left, frames)
			olderCounts := fixture.typedModel(t, modelType, ptr(0.5))
			fixture.exec(t, `insert into coordinate_index_sets (artifact_id, status, reader_version, read_at, residues_version,
			                     conformers, residue_key, residues, multi_conformer_residues, read_as_ensemble_type)
			                 values ($1, 'done', '1.1.0', now(), '1.0.0', 'counted', 'label', 10, 3, false)`, olderCounts.file)
			left = append(left, olderCounts)
			noResidues := fixture.typedModel(t, modelType, ptr(0.5))
			fixture.counted(t, noResidues.file, 0, 0)
			left = append(left, noResidues)
			sameValue := fixture.typedModel(t, modelType, ptr(0.3))
			fixture.counted(t, sameValue.file, 10, 3)
			left = append(left, sameValue)
			inReview := fixture.typedModel(t, modelType, ptr(0.5))
			fixture.counted(t, inReview.file, 10, 3)
			fixture.inReview(t, inReview)
			left = append(left, inReview)
			for _, otherType := range models.StructureModelTypes {
				if otherType == modelType {
					continue
				}
				other := fixture.typedModel(t, otherType, ptr(0.5))
				fixture.counted(t, other.file, 10, 3)
				left = append(left, other)
			}
			before := map[string]int{}
			for _, model := range left {
				before[model.id] = fixture.revisionCount(t, model)
			}

			// when
			fixture.recompute(t, AltlocRecomputeConfig{ModelType: modelType, Apply: true})

			// then
			for _, model := range left {
				assert.Equal(t, model.revisionID, fixture.active(t, model).ID, model.id)
				assert.Equal(t, before[model.id], fixture.revisionCount(t, model), model.id)
			}
		})
	}
}

func Test_should_write_nothing_when_the_run_is_a_dry_run(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeDeposited, ptr(0.5))
	fixture.counted(t, model.file, 10, 3)

	// when
	fixture.recompute(t, AltlocRecomputeConfig{ModelType: models.StructureModelTypeDeposited})

	// then
	assert.Equal(t, model.revisionID, fixture.active(t, model).ID)
	assert.Equal(t, 1, fixture.revisionCount(t, model))
}

func Test_should_change_nothing_when_a_rerun_finds_every_model_at_the_index_value(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeDeposited, ptr(0.5))
	fixture.counted(t, model.file, 10, 3)
	fixture.recompute(t, AltlocRecomputeConfig{ModelType: models.StructureModelTypeDeposited, Apply: true})
	changed := fixture.active(t, model)

	// when
	fixture.recompute(t, AltlocRecomputeConfig{ModelType: models.StructureModelTypeDeposited, Apply: true})

	// then
	assert.Equal(t, changed.ID, fixture.active(t, model).ID)
	assert.Equal(t, 2, fixture.revisionCount(t, model))
}

func Test_should_change_at_most_limit_models_when_a_run_has_a_limit(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	var all []fixtureModel
	for range 3 {
		model := fixture.typedModel(t, models.StructureModelTypeDeposited, ptr(0.5))
		fixture.counted(t, model.file, 10, 3)
		all = append(all, model)
	}
	changedModels := func() int {
		changed := 0
		for _, model := range all {
			if fixture.active(t, model).ID != model.revisionID {
				changed++
			}
		}
		return changed
	}
	cfg := AltlocRecomputeConfig{ModelType: models.StructureModelTypeDeposited, Apply: true, Limit: 2}

	// when
	fixture.recompute(t, cfg)

	// then
	assert.Equal(t, 2, changedModels())

	// when
	fixture.recompute(t, cfg)

	// then
	assert.Equal(t, 3, changedModels())
}

func Test_should_give_recomputed_models_their_old_value_back_when_the_run_restores(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	deposited := models.StructureModelTypeDeposited
	withValue := fixture.typedModel(t, deposited, ptr(0.5))
	fixture.counted(t, withValue.file, 10, 3)
	withoutValue := fixture.typedModel(t, deposited, nil)
	fixture.counted(t, withoutValue.file, 4, 1)
	untouched := fixture.typedModel(t, deposited, ptr(0.3))
	fixture.counted(t, untouched.file, 10, 3)
	otherType := fixture.typedModel(t, models.StructureModelTypeMulticonformer, ptr(0.5))
	fixture.counted(t, otherType.file, 10, 3)
	fixture.recompute(t, AltlocRecomputeConfig{ModelType: deposited, Apply: true})
	fixture.recompute(t, AltlocRecomputeConfig{ModelType: models.StructureModelTypeMulticonformer, Apply: true})
	recomputedOtherType := fixture.active(t, otherType)

	// when
	fixture.recompute(t, AltlocRecomputeConfig{ModelType: deposited, Apply: true, Restore: true})

	// then
	restored := fixture.active(t, withValue)
	require.NotNil(t, restored.Metadata.AltLocFraction)
	assert.Equal(t, 0.5, *restored.Metadata.AltLocFraction)
	require.NotNil(t, restored.ChangeSummary)
	assert.Equal(t, "altloc_fraction restored to its value before the coordinate index recompute: 0.3 → 0.5", *restored.ChangeSummary)
	assert.Equal(t, 3, fixture.revisionCount(t, withValue))
	assert.Nil(t, fixture.active(t, withoutValue).Metadata.AltLocFraction)
	assert.Equal(t, 3, fixture.revisionCount(t, withoutValue))
	assert.Equal(t, untouched.revisionID, fixture.active(t, untouched).ID)
	assert.Equal(t, recomputedOtherType.ID, fixture.active(t, otherType).ID)

	// when
	fixture.recompute(t, AltlocRecomputeConfig{ModelType: deposited, Apply: true, Restore: true})

	// then
	assert.Equal(t, restored.ID, fixture.active(t, withValue).ID)
}

func Test_should_leave_a_model_when_something_it_was_listed_with_changed_before_the_write(t *testing.T) {
	deposited := models.StructureModelTypeDeposited
	for name, testCase := range map[string]struct {
		change  func(t *testing.T, fixture *revisionFixture, model fixtureModel)
		outcome altlocOutcome
	}{
		"active revision": {
			change: func(t *testing.T, fixture *revisionFixture, _ fixtureModel) {
				fixture.recompute(t, AltlocRecomputeConfig{ModelType: deposited, Apply: true})
			},
			outcome: altlocChangedMeanwhile,
		},
		"entry deleted": {
			change: func(t *testing.T, fixture *revisionFixture, model fixtureModel) {
				fixture.exec(t, `update entries set state = 'deleted' where id = $1`, model.entryID)
			},
			outcome: altlocChangedMeanwhile,
		},
		"file counts": {
			change: func(t *testing.T, fixture *revisionFixture, model fixtureModel) {
				fixture.exec(t, `update coordinate_index_sets set multi_conformer_residues = 4 where artifact_id = $1`, model.file)
			},
			outcome: altlocChangedMeanwhile,
		},
		"file queued again": {
			change: func(t *testing.T, fixture *revisionFixture, model fixtureModel) {
				fixture.exec(t, `update coordinate_index_sets set status = 'pending' where artifact_id = $1`, model.file)
			},
			outcome: altlocChangedMeanwhile,
		},
		"revision sent for review": {
			change: func(t *testing.T, fixture *revisionFixture, model fixtureModel) {
				fixture.inReview(t, model)
			},
			outcome: altlocInReview,
		},
	} {
		t.Run(name, func(t *testing.T) {
			// given
			fixture := newRevisionFixture(t)
			model := fixture.typedModel(t, deposited, ptr(0.5))
			fixture.counted(t, model.file, 10, 3)
			revisions := fixture.listed(t, deposited)
			require.Len(t, revisions, 1)
			job := fixture.altlocJob(t, AltlocRecomputeConfig{ModelType: deposited, Apply: true})
			target, err := job.target(revisions[0])
			require.NoError(t, err)
			require.Equal(t, altlocChanged, target.outcome)
			testCase.change(t, fixture, model)
			revisionsBefore := fixture.revisionCount(t, model)

			// when
			outcome, err := job.write(context.Background(), revisions[0], target)

			// then
			require.NoError(t, err)
			assert.Equal(t, testCase.outcome, outcome.outcome)
			assert.Equal(t, revisionsBefore, fixture.revisionCount(t, model))
		})
	}
}

func Test_should_derive_the_value_from_the_counted_residues_and_say_why_when_there_is_none(t *testing.T) {
	done := new(models.CoordinateIndexStatusDone)
	counted := func(version string, residues int, multi int) db.ResidueTotals {
		return db.ResidueTotals{Status: done, Conformers: new(models.ConformerScopeCounted), ResiduesVersion: new(version),
			Residues: new(residues), MultiConformerResidues: new(multi)}
	}
	for name, test := range map[string]struct {
		totals  db.ResidueTotals
		value   float64
		outcome altlocOutcome
	}{
		"counted":             {totals: counted(cif.ResidueCountVersion, 7, 3), value: 3.0 / 7.0},
		"every residue":       {totals: counted(cif.ResidueCountVersion, 5, 5), value: 1},
		"no multi":            {totals: counted(cif.ResidueCountVersion, 5, 0), value: 0},
		"no set":              {totals: db.ResidueTotals{}, outcome: altlocNoSet},
		"pending":             {totals: db.ResidueTotals{Status: new(models.CoordinateIndexStatusPending)}, outcome: altlocNotRead},
		"failed":              {totals: db.ResidueTotals{Status: new(models.CoordinateIndexStatusFailed)}, outcome: altlocReadFailed},
		"read without counts": {totals: db.ResidueTotals{Status: done}, outcome: altlocNotCounted},
		"ensemble frames":     {totals: db.ResidueTotals{Status: done, Conformers: new(models.ConformerScopeEnsembleModelFrames)}, outcome: altlocEnsemble},
		"ensemble type":       {totals: db.ResidueTotals{Status: done, Conformers: new(models.ConformerScopeEnsembleModelType)}, outcome: altlocEnsemble},
		"older count version": {totals: counted("1.0.0", 7, 3), outcome: altlocStaleCounts},
		"no residues":         {totals: counted(cif.ResidueCountVersion, 0, 0), outcome: altlocNoResidues},
	} {
		t.Run(name, func(t *testing.T) {
			// when
			value, outcome, err := altlocFractionOfTotals(test.totals)

			// then
			require.NoError(t, err)
			assert.Equal(t, test.outcome, outcome)
			assert.Equal(t, test.value, value)
		})
	}
}

func Test_should_fail_when_the_index_holds_a_status_or_scope_it_does_not_know(t *testing.T) {
	for name, totals := range map[string]db.ResidueTotals{
		"status": {Status: new(models.CoordinateIndexStatus("queued"))},
		"scope":  {Status: new(models.CoordinateIndexStatusDone), Conformers: new(models.ConformerScope("partial"))},
	} {
		t.Run(name, func(t *testing.T) {
			// when
			_, _, err := altlocFractionOfTotals(totals)

			// then
			require.Error(t, err)
		})
	}
}

func Test_should_change_a_model_only_when_its_value_differs_and_no_revision_waits_for_review(t *testing.T) {
	totals := db.ResidueTotals{Status: new(models.CoordinateIndexStatusDone), Conformers: new(models.ConformerScopeCounted),
		ResiduesVersion: new(cif.ResidueCountVersion), Residues: new(10), MultiConformerResidues: new(3)}
	for name, test := range map[string]struct {
		stored   *float64
		inReview bool
		outcome  altlocOutcome
	}{
		"differs":            {stored: ptr(0.5), outcome: altlocChanged},
		"none stored":        {stored: nil, outcome: altlocChanged},
		"same":               {stored: ptr(0.3), outcome: altlocUnchanged},
		"differs, in review": {stored: ptr(0.5), inReview: true, outcome: altlocInReview},
		"same, in review":    {stored: ptr(0.3), inReview: true, outcome: altlocUnchanged},
	} {
		t.Run(name, func(t *testing.T) {
			// when
			target, err := recomputeTarget(test.stored, totals, test.inReview)

			// then
			require.NoError(t, err)
			assert.Equal(t, test.outcome, target.outcome)
		})
	}
}

func Test_should_refuse_a_config_when_a_setting_is_missing_or_out_of_range(t *testing.T) {
	deposited := models.StructureModelTypeDeposited
	for name, testCase := range map[string]struct {
		cfg     AltlocRecomputeConfig
		message string
	}{
		"no model type":     {cfg: AltlocRecomputeConfig{Rate: 5, PageSize: 500}, message: "model type is required"},
		"ensembles":         {cfg: AltlocRecomputeConfig{ModelType: models.StructureModelTypeEnsemble, Rate: 5, PageSize: 500}, message: "unknown model type"},
		"single conformers": {cfg: AltlocRecomputeConfig{ModelType: models.StructureModelTypeSingleConformer, Rate: 5, PageSize: 500}, message: "unknown model type"},
		"negative limit":    {cfg: AltlocRecomputeConfig{ModelType: deposited, Limit: -1, Rate: 5, PageSize: 500}, message: "limit"},
		"no rate":           {cfg: AltlocRecomputeConfig{ModelType: deposited, PageSize: 500}, message: "rate"},
		"no page size":      {cfg: AltlocRecomputeConfig{ModelType: deposited, Rate: 5}, message: "page size"},
	} {
		t.Run(name, func(t *testing.T) {
			// when
			_, err := NewAltlocRecomputeJob(&db.DB{}, testCase.cfg, nil)

			// then
			require.ErrorContains(t, err, testCase.message)
		})
	}
}

func Test_should_bucket_a_change_by_its_size_and_direction_when_a_run_reports_it(t *testing.T) {
	for _, test := range []struct {
		old    *float64
		value  *float64
		bucket string
	}{
		{old: nil, value: ptr(0.3), bucket: "no_old_value"},
		{old: ptr(0.3), value: nil, bucket: "no_new_value"},
		{old: ptr(0.5), value: ptr(0.2), bucket: "below_-0.2"},
		{old: ptr(0.5), value: ptr(0.4), bucket: "-0.2_to_-0.05"},
		{old: ptr(0.5), value: ptr(0.495), bucket: "-0.01_to_0"},
		{old: ptr(0.5), value: ptr(0.505), bucket: "0_to_0.01"},
		{old: ptr(0.3), value: ptr(0.4), bucket: "0.05_to_0.2"},
		{old: ptr(0.1), value: ptr(0.5), bucket: "0.2_and_above"},
	} {
		// given
		old, value := test.old, test.value

		// when
		bucket := altlocChangeBucket(old, value)

		// then
		assert.Equal(t, test.bucket, bucket)
	}
}

func Test_should_report_each_outcome_the_change_sizes_and_the_metadata_size_when_a_dry_run_finishes(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	deposited := models.StructureModelTypeDeposited
	changed := fixture.typedModel(t, deposited, ptr(0.5))
	fixture.counted(t, changed.file, 10, 3)
	unchanged := fixture.typedModel(t, deposited, ptr(0.3))
	fixture.counted(t, unchanged.file, 10, 3)
	fixture.typedModel(t, deposited, ptr(0.5))
	var logs strings.Builder
	job := fixture.altlocJobLogging(t, AltlocRecomputeConfig{ModelType: deposited}, slog.New(slog.NewJSONHandler(&logs, nil)))

	// when
	require.NoError(t, job.Run(context.Background()))

	// then
	finished := finishedLog(t, logs.String())
	assert.Equal(t, "Deposited", finished["model_type"])
	assert.Equal(t, false, finished["apply"])
	assert.InDelta(t, 3, finished["examined"], 0)
	assert.InDelta(t, 1, finished["changed"], 0)
	assert.InDelta(t, 1, finished["unchanged"], 0)
	assert.InDelta(t, 1, finished["no_set"], 0)
	metadataBytes, ok := finished["metadata_bytes"].(float64)
	require.True(t, ok)
	assert.Greater(t, metadataBytes, 0.0)
	change, ok := finished["change"].(map[string]any)
	require.True(t, ok)
	assert.InDelta(t, 1, change["-0.2_to_-0.05"], 0)
	assert.InDelta(t, 0, change["no_old_value"], 0)
}

func Test_should_leave_the_models_of_a_deleted_entry_when_a_run_applies(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	model := fixture.typedModel(t, models.StructureModelTypeDeposited, ptr(0.5))
	fixture.counted(t, model.file, 10, 3)
	fixture.exec(t, `update entries set state = 'deleted' where id = $1`, model.entryID)

	// when
	fixture.recompute(t, AltlocRecomputeConfig{ModelType: models.StructureModelTypeDeposited, Apply: true})

	// then
	assert.Equal(t, model.revisionID, fixture.active(t, model).ID)
	assert.Equal(t, 1, fixture.revisionCount(t, model))
}

func Test_should_log_what_it_did_when_a_run_is_stopped_part_way(t *testing.T) {
	// given
	fixture := newRevisionFixture(t)
	deposited := models.StructureModelTypeDeposited
	for range 2 {
		model := fixture.typedModel(t, deposited, ptr(0.5))
		fixture.counted(t, model.file, 10, 3)
	}
	var logs strings.Builder
	job := fixture.altlocJobLogging(t, AltlocRecomputeConfig{ModelType: deposited, Apply: true},
		slog.New(slog.NewJSONHandler(&logs, nil)))
	waits := 0
	job.writer.pacer.sleep = func(context.Context, time.Duration) error {
		waits++
		if waits > 1 {
			return context.Canceled
		}
		return nil
	}

	// when
	err := job.Run(context.Background())

	// then
	require.ErrorIs(t, err, context.Canceled)
	finished := finishedLog(t, logs.String())
	assert.Equal(t, "error", finished["stopped_by"])
	assert.InDelta(t, 1, finished["changed"], 0)
}
