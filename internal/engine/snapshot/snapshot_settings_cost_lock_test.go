package snapshot_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/snapshot"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1173 (V21-LEG1-S10-06): ROS_SNAPSHOT_COST_PER_GIB_MONTH was reported as a
// lock for every org, but a stored tenant rate wins over the env var in
// ResolveCostPerGiBMonthWithSource. An org that had ever saved a rate therefore
// saw `cost_per_gib_month_usd` in locked_fields, could not change it through
// PUT, and was not receiving the admin's value either — a locked field with the
// operator's number nowhere in force. The lock now follows the value: it is
// reported only while the env rate is the rate in effect.
func TestUpdateSnapshotSettings_StoredRateBeatsEnvLock(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-snapshot-env-vs-stored"
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM snapshot_settings WHERE org_id = $1`, orgID)
	})

	config.ResetForTest()
	stored := 0.42
	require.NoError(t, snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
		snapshot.SnapshotSettingsUpdate{CostPerGiBMonthUSD: &stored}))

	t.Setenv("ROS_SNAPSHOT_COST_PER_GIB_MONTH", "0.2")
	config.ResetForTest()
	cfg := config.GetConfig()
	require.NotNil(t, cfg)

	// The stored rate is the one in force, so the field is not locked.
	resp, err := snapshot.GetSnapshotSettingsForAPI(ctx, pool, orgID)
	require.NoError(t, err)
	assert.NotContains(t, resp.LockedFields, "cost_per_gib_month_usd",
		"a field whose stored value wins cannot be reported as admin-locked")

	// Which means the tenant can still correct it.
	updated := 0.55
	require.NoError(t, snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
		snapshot.SnapshotSettingsUpdate{CostPerGiBMonthUSD: &updated}),
		"PUT must accept a field the environment does not actually override")

	settings, err := snapshot.ResolveSnapshotSettings(ctx, pool, orgID, nil)
	require.NoError(t, err)
	assert.InDelta(t, 0.55, settings.CostPerGiBMonth, 1e-9)
}

// The other half of the contract: with no stored rate the env value IS in
// force, so the lock stands — and the API must keep refusing to shadow it.
func TestUpdateSnapshotSettings_EnvLockStandsWithoutStoredRate(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-snapshot-env-lock-nostored"
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM snapshot_settings WHERE org_id = $1`, orgID)
	})

	t.Setenv("ROS_SNAPSHOT_COST_PER_GIB_MONTH", "0.2")
	config.ResetForTest()
	require.NotNil(t, config.GetConfig())

	resp, err := snapshot.GetSnapshotSettingsForAPI(ctx, pool, orgID)
	require.NoError(t, err)
	assert.Contains(t, resp.LockedFields, "cost_per_gib_month_usd",
		"the env rate is in force here, so the field is the administrator's")
	assert.Equal(t, snapshot.CostRateSourceEnv, resp.CostPerGiBMonthUSDSource)

	attempt := 0.5
	err = snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
		snapshot.SnapshotSettingsUpdate{CostPerGiBMonthUSD: &attempt})
	require.Error(t, err)
	assert.True(t, errors.Is(err, engine.ErrFieldsLocked),
		"a locked field must still be refused, got %v", err)
}
