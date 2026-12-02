package snapshot_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/snapshot"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestUpdateSnapshotSettings_PartialUpdateKeepsCostModelRate is the DB-level
// regression for #1001: a partial PUT must leave the tenant's cost-model storage
// rate reachable.
func TestUpdateSnapshotSettings_PartialUpdateKeepsCostModelRate(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-snapshot-partial-update-cost"

	config.ResetForTest()

	costData := &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			snapshot.StorageGBUsagePerMonthMetric: {Infrastructure: 10_000_000},
		},
	}
	rate, ok := snapshot.StorageGBUsageRateFromCostData(costData)
	require.True(t, ok)
	require.InDelta(t, 0.10, rate, 1e-9)

	staleDays := 45
	require.NoError(t, snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
		snapshot.SnapshotSettingsUpdate{StaleDays: &staleDays}))

	settings, err := snapshot.ResolveSnapshotSettings(ctx, pool, orgID, costData)
	require.NoError(t, err)

	assert.Equal(t, 45, settings.StaleDays)
	assert.InDelta(t, 0.10, settings.CostPerGiBMonth, 1e-6,
		"partial PUT must not pin cost_per_gib_month to the compiled $0.05 default")

	var stored float64
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT cost_per_gib_month_usd FROM snapshot_settings WHERE org_id = $1`, orgID).Scan(&stored))
	assert.Negative(t, stored, "a rate the tenant never set is stored as the unset sentinel")
}

// TestUpdateSnapshotSettings_PartialUpdatePreservesExplicitRate proves a second
// partial update leaves a rate the tenant did set untouched.
func TestUpdateSnapshotSettings_PartialUpdatePreservesExplicitRate(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-snapshot-partial-preserve-cost"

	config.ResetForTest()

	explicit := 0.42
	require.NoError(t, snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
		snapshot.SnapshotSettingsUpdate{CostPerGiBMonthUSD: &explicit}))

	staleDays := 45
	require.NoError(t, snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
		snapshot.SnapshotSettingsUpdate{StaleDays: &staleDays}))

	settings, err := snapshot.ResolveSnapshotSettings(ctx, pool, orgID, nil)
	require.NoError(t, err)
	assert.Equal(t, 45, settings.StaleDays)
	assert.InDelta(t, 0.42, settings.CostPerGiBMonth, 1e-6)

	admin := 0.77
	require.NoError(t, snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
		snapshot.SnapshotSettingsUpdate{CostPerGiBMonthUSD: &admin}))
	settings, err = snapshot.ResolveSnapshotSettings(ctx, pool, orgID, nil)
	require.NoError(t, err)
	assert.InDelta(t, 0.77, settings.CostPerGiBMonth, 1e-6,
		"an explicit rate still overwrites the stored rate")
}
