package snapshot

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

// TestResolveCostPerGiBMonthWithSource pins the provenance the Settings API
// reports (#1092) against the real resolution order: a value the tenant set
// wins over the environment lock, which wins over the cluster's cost model,
// which wins over the compiled default.
func TestResolveCostPerGiBMonthWithSource(t *testing.T) {
	const envRate = 0.2
	cfg := &config.Config{SnapshotCostPerGiBMonth: envRate}
	costData := storageCostData(t, 0.08)

	t.Run("tenant rate wins over env and cost model", func(t *testing.T) {
		t.Setenv("ROS_SNAPSHOT_COST_PER_GIB_MONTH", "0.2")

		rate, source := ResolveCostPerGiBMonthWithSource(cfg, true, 0.4, costData)
		assert.InDelta(t, 0.4, rate, 1e-9)
		assert.Equal(t, CostRateSourceTenant, source,
			"a stored tenant value outranks the env lock in the live resolver")
	})

	t.Run("env rate when the tenant never set one", func(t *testing.T) {
		t.Setenv("ROS_SNAPSHOT_COST_PER_GIB_MONTH", "0.2")

		rate, source := ResolveCostPerGiBMonthWithSource(cfg, false, 0, costData)
		assert.InDelta(t, envRate, rate, 1e-9)
		assert.Equal(t, CostRateSourceEnv, source)
	})

	t.Run("cost-model rate when nothing overrides it", func(t *testing.T) {
		requireSnapshotCostEnvClear(t)

		rate, source := ResolveCostPerGiBMonthWithSource(cfg, false, 0, costData)
		assert.InDelta(t, 0.08, rate, 1e-9)
		assert.Equal(t, CostRateSourceCostModel, source)
	})

	t.Run("compiled default is reported as unset", func(t *testing.T) {
		requireSnapshotCostEnvClear(t)

		rate, source := ResolveCostPerGiBMonthWithSource(cfg, false, 0, nil)
		assert.InDelta(t, SnapshotSettingsDefaults.CostPerGiBMonth, rate, 1e-9)
		assert.Equal(t, CostRateSourceUnset, source,
			"the compiled default is not a rate anyone chose; the API must say unset")
	})
}
