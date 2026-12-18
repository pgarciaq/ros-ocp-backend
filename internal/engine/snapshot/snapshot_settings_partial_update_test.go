package snapshot

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
)

// snapshotSettingsColumns is every column a settings write can touch.
var snapshotSettingsColumns = []string{
	"orphan_age_days",
	"never_restored_days",
	"stale_days",
	"redundant_threshold",
	"cost_per_gib_month_usd",
	"inventory_fresh_hours",
}

// requireSnapshotCostEnvClear makes the cost-rate assertions deterministic: the
// admin env override outranks the cost-model rate, so a machine that sets it
// would fail these tests for an unrelated reason.
func requireSnapshotCostEnvClear(t *testing.T) {
	t.Helper()
	if _, ok := os.LookupEnv("ROS_SNAPSHOT_COST_PER_GIB_MONTH"); ok {
		t.Fatalf("ROS_SNAPSHOT_COST_PER_GIB_MONTH is set in this environment; unset it to exercise the cost-model fallthrough")
	}
}

// storageCostData builds the effective-rates payload Koku sends for a tenant
// whose cost model prices storage_gb_usage_per_month at usdPerGiBMonth.
func storageCostData(t *testing.T, usdPerGiBMonth float64) *costdata.ClusterCostData {
	t.Helper()
	microCents := usdPerGiBMonth * float64(engine.MicroCentsPerDollar)
	require.InDelta(t, float64(int64(microCents)), microCents, 1e-6,
		"test fixture must convert to whole micro-cents")

	costData := &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			StorageGBUsagePerMonthMetric: {Infrastructure: int64(microCents)},
		},
	}
	rate, ok := StorageGBUsageRateFromCostData(costData)
	require.True(t, ok)
	require.InDelta(t, usdPerGiBMonth, rate, 1e-9,
		"test fixture must configure the storage rate the assertion expects")
	return costData
}

// TestSnapshotSettingsPartialUpdate_KeepsCostModelRate is the regression for
// #1001: PUT {"stale_days": 45} used to resolve the current settings with no
// cost data and write the compiled $0.05 default into
// cost_per_gib_month_usd, which then shadowed the tenant's cost-model rate for
// good. Distinct values (0.10 cost model vs 0.05 compiled default) keep a
// transposed assertion from passing.
func TestSnapshotSettingsPartialUpdate_KeepsCostModelRate(t *testing.T) {
	requireSnapshotCostEnvClear(t)
	config.ResetForTest()
	cfg := config.GetConfig()

	const orgID = "org-snapshot-partial-update-cost"
	const costModelRate = 0.10
	costData := storageCostData(t, costModelRate)

	staleDays := 45
	update := SnapshotSettingsUpdate{StaleDays: &staleDays}

	sql, args := buildSnapshotSettingsUpsert(orgID, update)
	require.Len(t, args, 7, "org_id plus the six insert columns")

	// A fresh org takes the INSERT branch; its cost_per_gib_month_usd is args[5].
	storedColumn, ok := args[5].(float64)
	require.True(t, ok, "cost_per_gib_month_usd argument must be a float64")
	storedRate, storedSet := storedCostPerGiBMonth(storedColumn)

	effective := ResolveCostPerGiBMonth(cfg, storedSet, storedRate, costData)
	assert.InDelta(t, costModelRate, effective, 1e-9, fmt.Sprintf(
		"partial PUT pinned cost_per_gib_month to %v; expected the cost-model rate %v",
		effective, costModelRate))
	assert.False(t, storedSet, fmt.Sprintf(
		"partial PUT stored cost_per_gib_month_usd=%v; a rate the tenant never sent must be stored as unset (%v), not as the compiled default %v",
		storedColumn, snapshotCostUnset, SnapshotSettingsDefaults.CostPerGiBMonth))

	assert.Contains(t, sql, "stale_days = EXCLUDED.stale_days")
	assert.NotContains(t, sql, "cost_per_gib_month_usd = EXCLUDED.cost_per_gib_month_usd",
		"a partial update that omits the rate must not overwrite cost_per_gib_month_usd")
}

// TestSnapshotSettingsPartialUpdate_ExplicitDefaultRateStillWins pins the other
// half of the fix: a rate the tenant stored — including exactly the compiled
// $0.05 — must keep winning over the cost-model rate. The fix cannot tell an
// explicit 0.05 from a bug-written one, so it must never override a stored value.
func TestSnapshotSettingsPartialUpdate_ExplicitDefaultRateStillWins(t *testing.T) {
	requireSnapshotCostEnvClear(t)
	config.ResetForTest()
	cfg := config.GetConfig()

	costData := storageCostData(t, 0.10)

	storedRate, storedSet := storedCostPerGiBMonth(SnapshotSettingsDefaults.CostPerGiBMonth)
	require.True(t, storedSet, "a stored 0.05 is a value the tenant set")

	assert.InDelta(t, SnapshotSettingsDefaults.CostPerGiBMonth,
		ResolveCostPerGiBMonth(cfg, storedSet, storedRate, costData), 1e-9,
		"an explicitly stored rate must win over the cost-model rate")
}

// TestSnapshotSettingsPartialUpdate_WritesOnlyProvidedColumns proves the upsert
// is partial: exactly the columns in the request are overwritten.
func TestSnapshotSettingsPartialUpdate_WritesOnlyProvidedColumns(t *testing.T) {
	one, two, three, four := 1, 2, 3, 4
	rate := 0.25
	cases := []struct {
		column string
		update SnapshotSettingsUpdate
	}{
		{"orphan_age_days", SnapshotSettingsUpdate{OrphanAgeDays: &one}},
		{"never_restored_days", SnapshotSettingsUpdate{NeverRestoredDays: &two}},
		{"stale_days", SnapshotSettingsUpdate{StaleDays: &three}},
		{"redundant_threshold", SnapshotSettingsUpdate{RedundantThreshold: &four}},
		{"cost_per_gib_month_usd", SnapshotSettingsUpdate{CostPerGiBMonthUSD: &rate}},
		{"inventory_fresh_hours", SnapshotSettingsUpdate{InventoryFreshHours: &four}},
	}
	require.Len(t, cases, len(snapshotSettingsColumns), "one case per writable column")

	for _, tc := range cases {
		t.Run(tc.column, func(t *testing.T) {
			sql, _ := buildSnapshotSettingsUpsert("org-snapshot-partial-columns", tc.update)
			idx := strings.Index(sql, "DO UPDATE SET ")
			require.GreaterOrEqual(t, idx, 0, "upsert must carry a DO UPDATE SET clause")
			setClause := sql[idx+len("DO UPDATE SET "):]

			assert.Contains(t, setClause, tc.column+" = EXCLUDED."+tc.column)
			for _, other := range snapshotSettingsColumns {
				if other == tc.column {
					continue
				}
				assert.NotContains(t, setClause, other,
					"a partial update must not overwrite "+other)
			}
		})
	}
}

// TestSnapshotSettingsPartialUpdate_LockCheckSeesOnlyProvidedFields proves the
// lock semantics survive the partial write: the same field list is rejected with
// the same wrapped error, and an update that omits a locked field stays allowed.
func TestSnapshotSettingsPartialUpdate_LockCheckSeesOnlyProvidedFields(t *testing.T) {
	t.Setenv("ROS_SNAPSHOT_STALE_DAYS", "120")

	staleDays := 45
	locked := lockedFieldsInUpdate(SnapshotSettingsUpdate{StaleDays: &staleDays}, false)
	assert.Equal(t, []string{"stale_days"}, locked)

	err := fmt.Errorf("%w: %v", engine.ErrFieldsLocked, locked)
	assert.ErrorIs(t, err, engine.ErrFieldsLocked)
	assert.Equal(t, []string{"stale_days"}, engine.LockedFieldsFromError(err))

	rate := 0.2
	assert.Empty(t, lockedFieldsInUpdate(SnapshotSettingsUpdate{CostPerGiBMonthUSD: &rate}, false),
		"a partial update that does not touch the locked field must stay allowed")
}

// TestSnapshotSettingsInsertRow_CostRateUnset pins the insert branch: absent
// thresholds stay NULL ("never set", so the resolver keeps choosing the compiled
// default, #1093) and an absent rate is stored unset (#1001).
func TestSnapshotSettingsInsertRow_CostRateUnset(t *testing.T) {
	row := SnapshotSettingsUpdate{}.insertRow()

	assert.Equal(t, snapshotCostUnset, row.CostPerGiBMonthUSD)
	assert.NotEqual(t, SnapshotSettingsDefaults.CostPerGiBMonth, row.CostPerGiBMonthUSD,
		"an absent rate must not be stored as the compiled default")
	assert.Nil(t, row.OrphanAgeDays, "an absent threshold must be stored unset")
	assert.Nil(t, row.NeverRestoredDays, "an absent threshold must be stored unset")
	assert.Nil(t, row.StaleDays, "an absent threshold must be stored unset")
	assert.Nil(t, row.RedundantThreshold, "an absent threshold must be stored unset")
	assert.Nil(t, row.InventoryFreshHours, "an absent threshold must be stored unset")

	staleDays := 45
	row = SnapshotSettingsUpdate{StaleDays: &staleDays}.insertRow()
	require.NotNil(t, row.StaleDays)
	assert.Equal(t, 45, *row.StaleDays)
	assert.Nil(t, row.OrphanAgeDays, "the fields the tenant did not send stay unset")
	assert.Equal(t, snapshotCostUnset, row.CostPerGiBMonthUSD,
		"the insert branch must keep the rate unset for a partial update")

	explicit := SnapshotSettingsDefaults.CostPerGiBMonth
	assert.Equal(t, explicit,
		SnapshotSettingsUpdate{CostPerGiBMonthUSD: &explicit}.insertRow().CostPerGiBMonthUSD,
		"a rate the tenant sent is stored as given")
}

// TestSnapshotCostUnset_CannotBeSetThroughAPI is why the sentinel cannot be
// confused with a tenant choice: the validated range for the field is [0, 1000],
// so -1 is rejected as input and only ever written by the partial upsert.
func TestSnapshotCostUnset_CannotBeSetThroughAPI(t *testing.T) {
	sentinel := snapshotCostUnset
	err := ValidateSnapshotSettingsUpdate(SnapshotSettingsUpdate{CostPerGiBMonthUSD: &sentinel})
	require.Error(t, err)
	var valErr *engine.ThresholdValidationError
	require.ErrorAs(t, err, &valErr)
	assert.Contains(t, valErr.Errors[0], "cost_per_gib_month_usd")
}

// TestResolveCostPerGiBMonth_UnsetSentinelFallsThrough covers the resolver leg:
// "unset" continues to env → cost data → compiled default, and the meaning of
// the compiled default is unchanged.
func TestResolveCostPerGiBMonth_UnsetSentinelFallsThrough(t *testing.T) {
	requireSnapshotCostEnvClear(t)
	config.ResetForTest()
	cfg := config.GetConfig()

	costData := storageCostData(t, 0.10)
	storedRate, storedSet := storedCostPerGiBMonth(snapshotCostUnset)
	require.False(t, storedSet)

	assert.InDelta(t, 0.10, ResolveCostPerGiBMonth(cfg, storedSet, storedRate, costData), 1e-9,
		"an unset stored rate must fall through to the cost-model rate")
	assert.InDelta(t, SnapshotSettingsDefaults.CostPerGiBMonth, ResolveCostPerGiBMonth(cfg, false, 0, nil), 1e-9,
		"without cost data the compiled default still applies")
}

// TestApplyStoredSnapshotThresholds_NullKeepsCallerValue proves the second half
// of #1093: a NULL column means "never set", so whatever the caller seeded —
// the compiled default, or a changed one — survives the overlay. Seeding with
// values that differ from today's defaults is the point: a row written by a
// partial PUT cannot pin a default at write time, so a later default change
// still reaches the org.
func TestApplyStoredSnapshotThresholds_NullKeepsCallerValue(t *testing.T) {
	dest := SnapshotSettings{
		OrphanAgeDays:       11,
		NeverRestoredDays:   22,
		StaleDays:           33,
		RedundantThreshold:  44,
		InventoryFreshHours: 55,
	}
	applyStoredSnapshotThresholds(&dest, SnapshotSettingsRow{})

	assert.Equal(t, 11, dest.OrphanAgeDays)
	assert.Equal(t, 22, dest.NeverRestoredDays)
	assert.Equal(t, 33, dest.StaleDays)
	assert.Equal(t, 44, dest.RedundantThreshold)
	assert.Equal(t, 55, dest.InventoryFreshHours)

	orphan, stale := 7, 90
	applyStoredSnapshotThresholds(&dest, SnapshotSettingsRow{
		OrphanAgeDays: &orphan,
		StaleDays:     &stale,
	})
	assert.Equal(t, 7, dest.OrphanAgeDays, "a stored value overlays the caller's value")
	assert.Equal(t, 90, dest.StaleDays)
	assert.Equal(t, 22, dest.NeverRestoredDays, "a NULL column leaves the caller's value alone")
	assert.Equal(t, 44, dest.RedundantThreshold)
	assert.Equal(t, 55, dest.InventoryFreshHours)
}
