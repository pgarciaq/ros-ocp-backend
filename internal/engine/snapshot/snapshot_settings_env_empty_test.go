package snapshot_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/snapshot"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1173 (V21-LEG5-SVC-B-06): an empty snapshot env var passed startup but was
// still treated as a pin. Viper resolves the registered default for it, so the
// resolver overwrote the org's saved threshold with that default and the API
// reported the field as admin-locked — the tenant could neither keep its value
// nor change it.
func TestResolveSnapshotSettings_EmptyEnvIsUnset(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-snapshot-env-empty"
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM snapshot_settings WHERE org_id = $1`, orgID)
	})

	config.ResetForTest()
	stale := 45
	rate := 0.25
	require.NoError(t, snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
		snapshot.SnapshotSettingsUpdate{StaleDays: &stale, CostPerGiBMonthUSD: &rate}))

	t.Setenv("ROS_SNAPSHOT_STALE_DAYS", "")
	t.Setenv("ROS_SNAPSHOT_COST_PER_GIB_MONTH", "")
	config.ResetForTest()
	require.NotNil(t, config.GetConfig())

	settings, err := snapshot.ResolveSnapshotSettings(ctx, pool, orgID, nil)
	require.NoError(t, err)
	assert.Equal(t, 45, settings.StaleDays,
		"an empty env value must not replace the stored threshold with the platform default")
	assert.InDelta(t, 0.25, settings.CostPerGiBMonth, 1e-9)

	resp, err := snapshot.GetSnapshotSettingsForAPI(ctx, pool, orgID)
	require.NoError(t, err)
	assert.Equal(t, snapshot.CostRateSourceTenant, resp.CostPerGiBMonthUSDSource)

	assert.NotContains(t, snapshot.GetLockedFields(true), "stale_days")
	assert.NotContains(t, snapshot.GetLockedFields(true), "cost_per_gib_month_usd")
	assert.False(t, snapshot.IsFieldLocked("stale_days", false))

	// The write side follows the same predicate: with nothing pinned, the
	// tenant can still change the value.
	updated := 50
	require.NoError(t, snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
		snapshot.SnapshotSettingsUpdate{StaleDays: &updated}))
}

// An empty ROS_SNAPSHOT_COST_PER_GIB_MONTH must also not claim the env as the
// rate's source: Viper returns the compiled default for it, which is exactly
// what the cost-model/default chain would report anyway.
func TestResolveCostPerGiBMonthWithSource_EmptyEnvIsUnset(t *testing.T) {
	t.Setenv("ROS_SNAPSHOT_COST_PER_GIB_MONTH", "")
	config.ResetForTest()

	rate, source := snapshot.ResolveCostPerGiBMonthWithSource(config.GetConfig(), false, 0, nil)
	assert.Equal(t, snapshot.SnapshotSettingsDefaults.CostPerGiBMonth, rate)
	assert.Equal(t, snapshot.CostRateSourceUnset, source,
		"an empty value is not a source the operator chose")
}

// The lock still stands when the environment holds a real value.
func TestResolveSnapshotSettings_EnvValueStillLocks(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-snapshot-env-pinned"
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM snapshot_settings WHERE org_id = $1`, orgID)
	})

	t.Setenv("ROS_SNAPSHOT_STALE_DAYS", "90")
	config.ResetForTest()
	require.NotNil(t, config.GetConfig())

	assert.Contains(t, snapshot.GetLockedFields(false), "stale_days")
	assert.True(t, snapshot.IsFieldLocked("stale_days", false))
	attempt := 120
	err := snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
		snapshot.SnapshotSettingsUpdate{StaleDays: &attempt})
	require.Error(t, err)
	assert.ErrorIs(t, err, engine.ErrFieldsLocked)

	settings, err := snapshot.ResolveSnapshotSettings(ctx, pool, orgID, nil)
	require.NoError(t, err)
	assert.Equal(t, 90, settings.StaleDays)
}
