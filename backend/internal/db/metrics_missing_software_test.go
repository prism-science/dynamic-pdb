package db_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
)

func Test_should_fill_software_only_when_the_metric_still_holds_the_proven_value_and_names_no_software(t *testing.T) {
	// given
	ctx := context.Background()
	now := time.Now().UTC()
	entryRevision := createDBTestEntryRevision(t, "metric value fill entry revision", now)
	modelRevision := createDBTestModelRevision(t, entryRevision.EntryID, "metric value fill model revision", now)
	metric := createDBTestMetric(t, modelRevision.ID, models.MetricKeyRFree, 0.1803, now)

	// when: a fill proven for another value, then the right one, then a second fill.
	otherValue, otherErr := testDB.Metrics.FillMissingSoftwareOfValue(ctx, metric.ID, 0.18, "PHENIX", nil)
	filled, fillErr := testDB.Metrics.FillMissingSoftwareOfValue(ctx, metric.ID, 0.1803, "PHENIX", new("2.0_5824"))
	refilled, refillErr := testDB.Metrics.FillMissingSoftwareOfValue(ctx, metric.ID, 0.1803, "REFMAC", nil)

	// then
	require.NoError(t, otherErr)
	require.NoError(t, fillErr)
	require.NoError(t, refillErr)
	assert.False(t, otherValue)
	assert.True(t, filled)
	assert.False(t, refilled)
	got, err := testDB.Metrics.List(ctx, db.MetricFilters{ID: &metric.ID})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, new("PHENIX"), got[0].SoftwareName)
	assert.Equal(t, new("2.0_5824"), got[0].SoftwareVersion)
}

func Test_should_list_only_metrics_naming_neither_software_nor_run_when_metrics_missing_software_are_listed(t *testing.T) {
	// given
	ctx := context.Background()
	now := time.Now().UTC()
	entryRevision := createDBTestEntryRevision(t, "metrics missing software entry revision", now)
	modelRevision := createDBTestModelRevision(t, entryRevision.EntryID, "metrics missing software model revision", now)
	missing := createDBTestMetric(t, modelRevision.ID, models.MetricKeyRWork, 0.1578, now)
	named := createDBTestMetric(t, modelRevision.ID, models.MetricKeyRFree, 0.1803, now)
	_, err := testDB.Metrics.FillMissingSoftware(ctx, named.ID, "PHENIX", nil)
	require.NoError(t, err)

	// when
	listed, err := testDB.Metrics.MissingSoftwareMetrics(ctx, []uuid.UUID{modelRevision.ID})

	// then
	require.NoError(t, err)
	require.Len(t, listed[modelRevision.ID], 1)
	assert.Equal(t, missing.ID, listed[modelRevision.ID][0].ID)
}
