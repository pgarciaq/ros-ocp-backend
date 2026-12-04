package snapshot_test

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/snapshot"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestGetSnapshotSettingsForAPI_UnsetRateIsNull is the read-side half of #1001
// (#1092): with no tenant rate and no env lock the API cannot know the
// per-cluster cost-model rate, so it must report the rate as unset with a null
// value instead of presenting the compiled $0.05 as effective.
func TestGetSnapshotSettingsForAPI_UnsetRateIsNull(t *testing.T) {
	unsetSnapshotCostEnvForTest(t)
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-snapshot-api-source-unset"
	config.ResetForTest()

	staleDays := 45
	require.NoError(t, snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
		snapshot.SnapshotSettingsUpdate{StaleDays: &staleDays}))

	resp, err := snapshot.GetSnapshotSettingsForAPI(ctx, pool, orgID)
	require.NoError(t, err)

	assert.Nil(t, resp.CostPerGiBMonthUSD,
		"an unset rate must not be reported as a number the tenant is not using")
	assert.Equal(t, snapshot.CostRateSourceUnset, resp.CostPerGiBMonthUSDSource)
	assert.Equal(t, 45, resp.StaleDays)
}

// TestGetSnapshotSettingsForAPI_TenantRateBeatsEnv pins the source label to the
// live resolution order: the stored value wins over the env lock, so the source
// must be tenant, not env.
func TestGetSnapshotSettingsForAPI_TenantRateBeatsEnv(t *testing.T) {
	unsetSnapshotCostEnvForTest(t)
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-snapshot-api-source-tenant"
	config.ResetForTest()

	// The tenant value has to predate the env lock: the API refuses to write a
	// locked field, but a stored rate keeps winning for orgs that set one before
	// the operator locked the rate.
	explicit := 0.25
	require.NoError(t, snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
		snapshot.SnapshotSettingsUpdate{CostPerGiBMonthUSD: &explicit}))

	t.Setenv("ROS_SNAPSHOT_COST_PER_GIB_MONTH", "0.2")
	config.ResetForTest()

	resp, err := snapshot.GetSnapshotSettingsForAPI(ctx, pool, orgID)
	require.NoError(t, err)

	require.NotNil(t, resp.CostPerGiBMonthUSD)
	assert.InDelta(t, explicit, *resp.CostPerGiBMonthUSD, 1e-9)
	assert.Equal(t, snapshot.CostRateSourceTenant, resp.CostPerGiBMonthUSDSource)
}

// TestGetSnapshotSettingsForAPI_EnvRateWhenTenantUnset covers the other source
// the endpoint can report: an env lock with no stored tenant value.
func TestGetSnapshotSettingsForAPI_EnvRateWhenTenantUnset(t *testing.T) {
	t.Setenv("ROS_SNAPSHOT_COST_PER_GIB_MONTH", "0.33")
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-snapshot-api-source-env"
	config.ResetForTest()

	require.NoError(t, snapshot.DeleteSnapshotSettings(ctx, pool, orgID))

	resp, err := snapshot.GetSnapshotSettingsForAPI(ctx, pool, orgID)
	require.NoError(t, err)

	require.NotNil(t, resp.CostPerGiBMonthUSD)
	assert.InDelta(t, 0.33, *resp.CostPerGiBMonthUSD, 1e-9)
	assert.Equal(t, snapshot.CostRateSourceEnv, resp.CostPerGiBMonthUSDSource)
}

// TestGetSnapshotSettingsForAPI_JSONShapeNullIsExplicit keeps the wire contract
// honest for UI and IQE consumers: the field is present and null, never omitted.
func TestGetSnapshotSettingsForAPI_JSONShapeNullIsExplicit(t *testing.T) {
	unsetSnapshotCostEnvForTest(t)
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-snapshot-api-source-json"
	config.ResetForTest()

	require.NoError(t, snapshot.DeleteSnapshotSettings(ctx, pool, orgID))

	resp, err := snapshot.GetSnapshotSettingsForAPI(ctx, pool, orgID)
	require.NoError(t, err)

	body, err := json.Marshal(resp)
	require.NoError(t, err)

	var decoded map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &decoded))

	rate, ok := decoded["cost_per_gib_month_usd"]
	require.True(t, ok, "cost_per_gib_month_usd must be present even when unset")
	assert.Equal(t, "null", string(rate))
	assert.JSONEq(t, `"unset"`, string(decoded["cost_per_gib_month_usd_source"]))
}

// TestGetSnapshotSettingsForAPI_DBErrorIsReported guards the 503 path: a
// database failure must not be mistaken for "no row" and answered with
// defaults (the settings screen would then show values nobody can save).
func TestGetSnapshotSettingsForAPI_DBErrorIsReported(t *testing.T) {
	unsetSnapshotCostEnvForTest(t)
	config.ResetForTest()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Port 1 on loopback refuses immediately; the pool is unusable, so the
	// query fails with a driver error rather than pgx.ErrNoRows.
	pool, err := pgxpool.New(ctx, "postgres://user:pass@127.0.0.1:1/none?sslmode=disable")
	require.NoError(t, err)
	defer pool.Close()

	_, err = snapshot.GetSnapshotSettingsForAPI(ctx, pool, "org-snapshot-api-source-dberr")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "querying snapshot settings")
}

// unsetSnapshotCostEnvForTest removes ROS_SNAPSHOT_COST_PER_GIB_MONTH and
// restores it afterwards so the unset legs are not decided by the CI env.
func unsetSnapshotCostEnvForTest(t *testing.T) {
	t.Helper()
	const key = "ROS_SNAPSHOT_COST_PER_GIB_MONTH"
	prev, ok := os.LookupEnv(key)
	if !ok {
		return
	}
	require.NoError(t, os.Unsetenv(key))
	t.Cleanup(func() { _ = os.Setenv(key, prev) })
}
