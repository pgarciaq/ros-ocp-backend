package namespace

import (
	"context"
	"testing"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func syntheticDigestRow(day time.Time) types.DigestRow {
	const memKiB = 524288 // all fixtures share one memory shape
	const cpuMC = 200     // all fixtures share one CPU shape
	return types.DigestRow{
		BucketDate:        day,
		CPURequestP50MC:   cpuMC,
		CPURequestP60MC:   cpuMC,
		CPURequestP95MC:   cpuMC + 20,
		CPURequestP98MC:   cpuMC + 25,
		CPURequestP99MC:   cpuMC + 30,
		CPUUsageP50MC:     cpuMC / 4,
		CPUUsageP60MC:     cpuMC / 4,
		CPUUsageP95MC:     cpuMC / 3,
		CPUUsageP98MC:     cpuMC / 3,
		CPUUsageP99MC:     cpuMC / 3,
		CPUUsageMaxMC:     cpuMC / 2,
		MemRequestP50KiB:  memKiB,
		MemRequestP60KiB:  memKiB,
		MemRequestP95KiB:  memKiB + 1024,
		MemRequestP98KiB:  memKiB + 1536,
		MemRequestP99KiB:  memKiB + 2048,
		MemUsageP50KiB:    memKiB / 2,
		MemUsageP60KiB:    memKiB / 2,
		MemUsageP95KiB:    memKiB * 2 / 3,
		MemUsageP98KiB:    memKiB * 2 / 3,
		MemUsageP99KiB:    memKiB * 2 / 3,
		MemUsageMaxKiB:    memKiB,
		CPUUsageMeanMC:    cpuMC / 4,
		MemUsageMeanKiB:   memKiB / 2,
		SampleCount:       96,
		PodCountMin:       1,
		PodCountMax:       1,
		PodCountAvg:       1,
		DesiredReplicas:   1,
		AvailableReplicas: 1,
	}
}

func TestRecommendNamespaces_NoPool(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	rows := make([]types.DigestRow, 14)
	for i := range rows {
		rows[i] = syntheticDigestRow(start.AddDate(0, 0, i))
	}
	grouped := map[NamespaceKey][]types.DigestRow{
		{Namespace: "payments"}: rows,
	}
	now := rows[len(rows)-1].BucketDate
	cfg := DefaultNamespaceEngineConfig("org-1", "cluster-1", now, now)

	recs, err := RecommendNamespaces(context.Background(), grouped, cfg)
	require.NoError(t, err)
	require.Len(t, recs, 6, "1 namespace × 3 terms × 2 engines")
	for _, r := range recs {
		assert.Equal(t, "org-1", r.OrgID)
		assert.Equal(t, "cluster-1", r.ClusterUUID)
		assert.Equal(t, "payments", r.Namespace)
		assert.Equal(t, ScheduleAllHours, r.ScheduleType)
		assert.Greater(t, r.RecCPURequestMC, int64(0))
		assert.Greater(t, r.RecMemRequestKiB, int64(0))
		assert.Nil(t, r.EstimatedSavingsCents, "ApplyNamespaceSavingsEstimates is a separate call")
	}
}

func TestRecommendNamespaces_EmptyAndAllow(t *testing.T) {
	cfg := DefaultNamespaceEngineConfig("org", "cluster", time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC), time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC))
	recs, err := RecommendNamespaces(context.Background(), nil, cfg)
	require.NoError(t, err)
	assert.Empty(t, recs)

	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	row := syntheticDigestRow(start)
	grouped := map[NamespaceKey][]types.DigestRow{
		{Namespace: "skip-me"}: {row},
		{Namespace: "keep-me"}: make([]types.DigestRow, 14),
	}
	for i := range grouped[NamespaceKey{Namespace: "keep-me"}] {
		grouped[NamespaceKey{Namespace: "keep-me"}][i] = syntheticDigestRow(start.AddDate(0, 0, i))
	}
	cfg.Now = start.AddDate(0, 0, 13)
	cfg.End = cfg.Now
	cfg.NamespaceAllow = func(ns string) bool { return ns == "keep-me" }
	recs, err = RecommendNamespaces(context.Background(), grouped, cfg)
	require.NoError(t, err)
	require.NotEmpty(t, recs)
	for _, r := range recs {
		assert.Equal(t, "keep-me", r.Namespace)
	}
}

func TestRecommendNamespaces_DoesNotCallTimeNow(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	rows := make([]types.DigestRow, 14)
	for i := range rows {
		rows[i] = syntheticDigestRow(start.AddDate(0, 0, i))
	}
	last := rows[len(rows)-1].BucketDate
	cfg := DefaultNamespaceEngineConfig("org", "cluster", last.Add(72*time.Hour), last)
	cfg.StalenessThreshold = time.Hour
	cfg.ClusterLastReported = time.Time{}
	grouped := map[NamespaceKey][]types.DigestRow{{Namespace: "ns"}: rows}

	recs, err := RecommendNamespaces(context.Background(), grouped, cfg)
	require.NoError(t, err)
	require.NotEmpty(t, recs)
	for _, r := range recs {
		assert.True(t, r.Stale, "stale uses deposited Now vs digest date, not wall clock")
	}
}

// oomTestSizing removes margin/floor/limit effects so the OOM multiplier is
// the only transform between the constant memory fixture and the result.
func oomTestSizing() types.SizingThresholdSettings {
	th := DefaultNamespaceSizingThresholds()
	th.MinMargin = 1.0
	th.MaxMargin = 1.0
	th.LimitMultiplier = 1.0
	th.MemFloorKiB = 0
	return th
}

func oomTestConfig(now time.Time) NamespaceEngineConfig {
	cfg := DefaultNamespaceEngineConfig("org-oom", "cluster-oom", now, now)
	cfg.Terms = []types.TermConfig{{Name: "short", WindowDays: 1, MinDataDays: 1}}
	cfg.Sizing = oomTestSizing()
	cfg.OOMBaseBump = 0.50
	cfg.OOMMaxBump = 2.0
	return cfg
}

func oomTestDigestRow(day time.Time, memKiB, oomCount int64) types.DigestRow {
	row := syntheticDigestRow(day)
	row.MemRequestP50KiB = memKiB
	row.MemRequestP60KiB = memKiB
	row.MemRequestP95KiB = memKiB
	row.MemRequestP98KiB = memKiB
	row.MemRequestP99KiB = memKiB
	row.MemUsageP50KiB = memKiB
	row.MemUsageP60KiB = memKiB
	row.MemUsageP95KiB = memKiB
	row.MemUsageP98KiB = memKiB
	row.MemUsageP99KiB = memKiB
	row.MemUsageMaxKiB = memKiB
	row.MemUsageMeanKiB = memKiB
	row.OOMCountSum = oomCount
	return row
}

func TestRecommendNamespaces_OOMConfiguredBump(t *testing.T) {
	day := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	const memKiB = int64(100000)
	grouped := map[NamespaceKey][]types.DigestRow{
		{Namespace: "payments"}: {oomTestDigestRow(day, memKiB, 1)},
	}
	cfg := oomTestConfig(day)

	recs, err := RecommendNamespaces(context.Background(), grouped, cfg)
	require.NoError(t, err)
	require.Len(t, recs, 2, "one namespace x one term x two engines")

	for _, rec := range recs {
		assert.Equal(t, int64(150000), rec.RecMemRequestKiB,
			"engine=%s: base 0.50 with count 1 must give 1.5x, distinct from compiled 0.15 default (1.15x)", rec.Engine)
		assert.Equal(t, int64(150000), rec.RecMemLimitKiB, "engine=%s", rec.Engine)
		assert.Equal(t, int64(1), rec.Expl.OOMCountSum, "engine=%s", rec.Engine)
		assert.True(t, rec.Expl.OOMBumpApplied, "engine=%s", rec.Engine)
	}
}

func TestRecommendNamespaces_OOMCap(t *testing.T) {
	day := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	const memKiB = int64(100000)

	t.Run("configured ceiling binds", func(t *testing.T) {
		grouped := map[NamespaceKey][]types.DigestRow{
			{Namespace: "payments"}: {oomTestDigestRow(day, memKiB, 7)},
		}
		cfg := oomTestConfig(day)

		recs, err := RecommendNamespaces(context.Background(), grouped, cfg)
		require.NoError(t, err)
		require.Len(t, recs, 2)

		for _, rec := range recs {
			// Uncapped: 1 + 0.5*log2(8) = 2.5. Cap 2.0 must win.
			assert.Equal(t, int64(200000), rec.RecMemRequestKiB, "engine=%s", rec.Engine)
			assert.Equal(t, int64(7), rec.Expl.OOMCountSum, "engine=%s", rec.Engine)
			assert.True(t, rec.Expl.OOMBumpApplied, "engine=%s", rec.Engine)
		}
	})

	t.Run("max below one clamps to one", func(t *testing.T) {
		grouped := map[NamespaceKey][]types.DigestRow{
			{Namespace: "payments"}: {oomTestDigestRow(day, memKiB, 1)},
		}
		cfg := oomTestConfig(day)
		cfg.OOMMaxBump = 0.5 // direct-library caller; the loop must clamp to 1.0

		recs, err := RecommendNamespaces(context.Background(), grouped, cfg)
		require.NoError(t, err)
		require.Len(t, recs, 2)

		for _, rec := range recs {
			assert.Equal(t, memKiB, rec.RecMemRequestKiB,
				"engine=%s: max < 1.0 must clamp to 1.0, not shrink the recommendation", rec.Engine)
			assert.Equal(t, int64(1), rec.Expl.OOMCountSum, "engine=%s", rec.Engine)
			assert.False(t, rec.Expl.OOMBumpApplied,
				"engine=%s: a 1.0 ceiling leaves the value unchanged, so no bump was applied", rec.Engine)
		}
	})
}

func TestRecommendNamespaces_OOMSummedPerTermWindow(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	const memKiB = int64(100000)
	rows := make([]types.DigestRow, 10)
	for i := range rows {
		rows[i] = oomTestDigestRow(start.AddDate(0, 0, i), memKiB, 1)
	}
	grouped := map[NamespaceKey][]types.DigestRow{{Namespace: "payments"}: rows}

	cfg := oomTestConfig(rows[len(rows)-1].BucketDate)
	cfg.Terms = []types.TermConfig{
		{Name: "one-day", WindowDays: 1, MinDataDays: 1},
		{Name: "three-day", WindowDays: 3, MinDataDays: 1},
	}

	recs, err := RecommendNamespaces(context.Background(), grouped, cfg)
	require.NoError(t, err)
	require.Len(t, recs, 4, "one namespace x two terms x two engines")

	want := map[string]struct {
		memKiB   int64
		oomCount int64
	}{
		"one-day":   {memKiB: 150000, oomCount: 1}, // 1 + 0.5*log2(2) = 1.5
		"three-day": {memKiB: 200000, oomCount: 3}, // 1 + 0.5*log2(4) = 2.0
	}
	for _, rec := range recs {
		expected := want[rec.Term]
		assert.Equal(t, expected.memKiB, rec.RecMemRequestKiB, "term=%s engine=%s", rec.Term, rec.Engine)
		assert.Equal(t, expected.oomCount, rec.Expl.OOMCountSum, "term=%s engine=%s", rec.Term, rec.Engine)
		assert.True(t, rec.Expl.OOMBumpApplied, "term=%s engine=%s", rec.Term, rec.Engine)
	}
}

func TestRecommendNamespaces_NoOOMUnchanged(t *testing.T) {
	day := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	const memKiB = int64(100000)
	grouped := map[NamespaceKey][]types.DigestRow{
		{Namespace: "payments"}: {oomTestDigestRow(day, memKiB, 0)},
	}
	cfg := oomTestConfig(day)

	recs, err := RecommendNamespaces(context.Background(), grouped, cfg)
	require.NoError(t, err)
	require.Len(t, recs, 2)

	// Baseline uses zero OOM parameters (compiled defaults inside
	// MemoryConfigFromSizing). Zero OOM evidence must make the two runs
	// indistinguishable, including every explanation field.
	baselineCfg := oomTestConfig(day)
	baselineCfg.OOMBaseBump = 0
	baselineCfg.OOMMaxBump = 0
	baseline, err := RecommendNamespaces(context.Background(), grouped, baselineCfg)
	require.NoError(t, err)
	require.Len(t, baseline, len(recs))

	for i, rec := range recs {
		assert.Equal(t, memKiB, rec.RecMemRequestKiB, "engine=%s", rec.Engine)
		assert.Equal(t, memKiB, rec.RecMemLimitKiB, "engine=%s", rec.Engine)
		assert.Equal(t, baseline[i].RecCPURequestMC, rec.RecCPURequestMC, "engine=%s", rec.Engine)
		assert.Equal(t, baseline[i].RecCPULimitMC, rec.RecCPULimitMC, "engine=%s", rec.Engine)
		assert.Equal(t, baseline[i].RecMemRequestKiB, rec.RecMemRequestKiB, "engine=%s", rec.Engine)
		assert.Equal(t, baseline[i].RecMemLimitKiB, rec.RecMemLimitKiB, "engine=%s", rec.Engine)
		assert.Equal(t, baseline[i].Expl, rec.Expl, "engine=%s", rec.Engine)
		assert.Zero(t, rec.Expl.OOMCountSum, "engine=%s", rec.Engine)
		assert.False(t, rec.Expl.OOMBumpApplied, "engine=%s", rec.Engine)
	}
}
