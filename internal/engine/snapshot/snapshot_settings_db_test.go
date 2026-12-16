package snapshot_test

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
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

// requireSnapshotThresholdEnvClear keeps the #1093 resolution assertions
// deterministic: an admin env override outranks the stored/default threshold,
// so a machine that sets one would fail these tests for an unrelated reason.
func requireSnapshotThresholdEnvClear(t *testing.T) {
	t.Helper()
	for _, env := range []string{
		"ROS_SNAPSHOT_ORPHAN_AGE_DAYS",
		"ROS_SNAPSHOT_NEVER_RESTORED_DAYS",
		"ROS_SNAPSHOT_STALE_DAYS",
		"ROS_SNAPSHOT_REDUNDANT_THRESHOLD",
		"ROS_SNAPSHOT_INVENTORY_FRESH_HOURS",
	} {
		if _, ok := os.LookupEnv(env); ok {
			t.Fatalf("%s is set in this environment; unset it to exercise the stored/default path", env)
		}
	}
}

// TestUpdateSnapshotSettings_PartialUpdateLeavesUnsentThresholdsUnset is the
// DB-level regression for #1093: a partial PUT must not freeze the compiled
// defaults into the tenant row. Before the fix the insert branch wrote all five
// thresholds, so an org that sent only stale_days looked fully configured and a
// later compiled-default change could never reach it.
func TestUpdateSnapshotSettings_PartialUpdateLeavesUnsentThresholdsUnset(t *testing.T) {
	requireSnapshotThresholdEnvClear(t)
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-snapshot-partial-unset-" + uuid.New().String()[:8]

	config.ResetForTest()

	staleDays := 45
	require.NoError(t, snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
		snapshot.SnapshotSettingsUpdate{StaleDays: &staleDays}))

	// The row records only the field the tenant sent; the rest are NULL.
	var (
		storedStale     *int
		storedOrphan    *int
		storedNever     *int
		storedRedundant *int
		storedFresh     *int
	)
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT stale_days, orphan_age_days, never_restored_days,
			redundant_threshold, inventory_fresh_hours
		FROM snapshot_settings WHERE org_id = $1`, orgID,
	).Scan(&storedStale, &storedOrphan, &storedNever, &storedRedundant, &storedFresh))

	require.NotNil(t, storedStale)
	assert.Equal(t, 45, *storedStale)
	assert.Nil(t, storedOrphan, "the unsent orphan threshold must stay unset, not the compiled default")
	assert.Nil(t, storedNever, "the unsent never-restored threshold must stay unset")
	assert.Nil(t, storedRedundant, "the unsent redundant threshold must stay unset")
	assert.Nil(t, storedFresh, "the unsent inventory freshness must stay unset")

	// Resolution still answers with the compiled defaults for those fields.
	settings, err := snapshot.ResolveSnapshotSettings(ctx, pool, orgID, nil)
	require.NoError(t, err)
	assert.Equal(t, 45, settings.StaleDays)
	assert.Equal(t, snapshot.SnapshotSettingsDefaults.OrphanAgeDays, settings.OrphanAgeDays)
	assert.Equal(t, snapshot.SnapshotSettingsDefaults.NeverRestoredDays, settings.NeverRestoredDays)
	assert.Equal(t, snapshot.SnapshotSettingsDefaults.RedundantThreshold, settings.RedundantThreshold)
	assert.Equal(t, snapshot.SnapshotSettingsDefaults.InventoryFreshHours, settings.InventoryFreshHours)

	// A later explicit value still wins, and it does not materialize its siblings.
	orphan := 14
	require.NoError(t, snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
		snapshot.SnapshotSettingsUpdate{OrphanAgeDays: &orphan}))

	settings, err = snapshot.ResolveSnapshotSettings(ctx, pool, orgID, nil)
	require.NoError(t, err)
	assert.Equal(t, 14, settings.OrphanAgeDays)
	assert.Equal(t, 45, settings.StaleDays, "a partial update must not clear a field the tenant set earlier")
	assert.Equal(t, snapshot.SnapshotSettingsDefaults.NeverRestoredDays, settings.NeverRestoredDays,
		"a field the tenant never sent still resolves to the compiled default")

	var storedRedundantAfter *int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT redundant_threshold FROM snapshot_settings WHERE org_id = $1`, orgID,
	).Scan(&storedRedundantAfter))
	assert.Nil(t, storedRedundantAfter,
		"updating one field must not materialize the thresholds the tenant never sent")
}

// TestResolveSnapshotSettings_CostRateIsExact is the engine half of #1216: the
// value the savings math consumes is the decimal the tenant stored, not a
// float32 widening of it.
func TestResolveSnapshotSettings_CostRateIsExact(t *testing.T) {
	unsetSnapshotCostEnvForTest(t)
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-snapshot-cost-rate-exact-" + uuid.New().String()[:8]
	config.ResetForTest()

	for _, rate := range []float64{0.07, 0.123456, 0.05} {
		r := rate
		require.NoError(t, snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
			snapshot.SnapshotSettingsUpdate{CostPerGiBMonthUSD: &r}))

		settings, err := snapshot.ResolveSnapshotSettings(ctx, pool, orgID, nil)
		require.NoError(t, err)
		assert.Equal(t, r, settings.CostPerGiBMonth,
			"the resolved rate must be exactly what the tenant stored")
	}
}
