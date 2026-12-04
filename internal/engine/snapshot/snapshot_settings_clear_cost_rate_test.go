package snapshot_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/snapshot"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestClearSnapshotCostRate_UnsetsRateAndKeepsThresholds is the contract for
// the narrow clear (#1092): an org that tuned its thresholds and later wants
// per-cluster cost-model pricing must lose the rate and nothing else. A clear
// implemented as "delete the settings row" would pass a rate-only assertion but
// drop stale_days, so the thresholds are asserted at their non-default values.
func TestClearSnapshotCostRate_UnsetsRateAndKeepsThresholds(t *testing.T) {
	unsetSnapshotCostEnvForTest(t)
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-snapshot-clear-rate"
	config.ResetForTest()

	rate := 0.25
	staleDays := 45
	freshHours := 12
	require.NoError(t, snapshot.UpdateSnapshotSettings(ctx, pool, orgID,
		snapshot.SnapshotSettingsUpdate{
			CostPerGiBMonthUSD:  &rate,
			StaleDays:           &staleDays,
			InventoryFreshHours: &freshHours,
		}))

	before, err := snapshot.GetSnapshotSettingsForAPI(ctx, pool, orgID)
	require.NoError(t, err)
	require.NotNil(t, before.CostPerGiBMonthUSD)
	require.InDelta(t, rate, *before.CostPerGiBMonthUSD, 1e-9)
	require.Equal(t, snapshot.CostRateSourceTenant, before.CostPerGiBMonthUSDSource)

	require.NoError(t, snapshot.ClearSnapshotCostRate(ctx, pool, orgID))

	after, err := snapshot.GetSnapshotSettingsForAPI(ctx, pool, orgID)
	require.NoError(t, err)

	assert.Nil(t, after.CostPerGiBMonthUSD,
		"the cleared rate must be reported as unset, not as the tenant rate %v", rate)
	assert.Equal(t, snapshot.CostRateSourceUnset, after.CostPerGiBMonthUSDSource)
	assert.Equal(t, staleDays, after.StaleDays,
		"clearing the rate must not reset the stale_days threshold the tenant tuned")
	assert.Equal(t, freshHours, after.InventoryFreshHours,
		"clearing the rate must not reset the inventory_fresh_hours threshold the tenant tuned")

	var storedRate float64
	var storedStale, storedFresh *int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cost_per_gib_month_usd, stale_days, inventory_fresh_hours
		FROM snapshot_settings WHERE org_id = $1`, orgID,
	).Scan(&storedRate, &storedStale, &storedFresh))
	assert.Negative(t, storedRate,
		"the clear must write the unset sentinel, not leave the tenant rate in the column")
	require.NotNil(t, storedStale)
	require.NotNil(t, storedFresh)
	assert.Equal(t, staleDays, *storedStale)
	assert.Equal(t, freshHours, *storedFresh)
}

// TestClearSnapshotCostRate_NoRowIsAlreadyUnset pins the no-op case: an org that
// never saved settings has no row to update, and the caller's contract ("the
// rate is unset after this call") already holds. Returning an error would make
// the UI's Auto switch fail for the most common starting state.
func TestClearSnapshotCostRate_NoRowIsAlreadyUnset(t *testing.T) {
	unsetSnapshotCostEnvForTest(t)
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-snapshot-clear-rate-no-row"
	config.ResetForTest()

	require.NoError(t, snapshot.ClearSnapshotCostRate(ctx, pool, orgID))

	resp, err := snapshot.GetSnapshotSettingsForAPI(ctx, pool, orgID)
	require.NoError(t, err)
	assert.Nil(t, resp.CostPerGiBMonthUSD)
	assert.Equal(t, snapshot.CostRateSourceUnset, resp.CostPerGiBMonthUSDSource)

	var rows int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM snapshot_settings WHERE org_id = $1`, orgID).Scan(&rows))
	assert.Zero(t, rows,
		"clearing a rate nobody set must not materialize a settings row")
}
