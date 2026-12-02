package costdata_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
)

func TestBoundedCostCache_TTLExpiry(t *testing.T) {
	restore := costdata.ResetCostDataCacheForTest(10)
	defer restore()
	ttlRestore := costdata.SetCostDataCacheTTLForTest(50 * time.Millisecond)
	defer ttlRestore()
	costdata.ClearCostDataCacheForTest()

	var fetchCount int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&fetchCount, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"cluster_id":"c1","money_scale":"microcents","currency":"USD","configured_rates":{},"namespace_aggregates":{}}`))
	}))
	t.Cleanup(srv.Close)

	provider := costdata.NewHTTPCostDataProvider(srv.URL, 5*time.Second)
	ctx := context.Background()
	start := time.Now().AddDate(0, 0, -7)
	end := time.Now()

	_, err := provider.GetEffectiveRates(ctx, "org1", "cluster-a", start, end)
	require.NoError(t, err)
	assert.Equal(t, int32(1), atomic.LoadInt32(&fetchCount))

	_, err = provider.GetEffectiveRates(ctx, "org1", "cluster-a", start, end)
	require.NoError(t, err)
	assert.Equal(t, int32(1), atomic.LoadInt32(&fetchCount), "second call should hit cache")

	time.Sleep(60 * time.Millisecond)

	_, err = provider.GetEffectiveRates(ctx, "org1", "cluster-a", start, end)
	require.NoError(t, err)
	assert.Equal(t, int32(2), atomic.LoadInt32(&fetchCount), "expired entry should refetch")
}

func TestBoundedCostCache_LRUEviction(t *testing.T) {
	restore := costdata.ResetCostDataCacheForTest(2)
	defer restore()
	ttlRestore := costdata.SetCostDataCacheTTLForTest(time.Hour)
	defer ttlRestore()
	costdata.ClearCostDataCacheForTest()

	beforeRemovals := counterValue(t, "rosocp_cost_cache_removals_total")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		cluster := r.URL.Query().Get("cluster_id")
		resp := map[string]any{
			"cluster_id":           cluster,
			"money_scale":          "microcents",
			"currency":             "USD",
			"configured_rates":     map[string]any{},
			"namespace_aggregates": map[string]any{},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)

	provider := costdata.NewHTTPCostDataProvider(srv.URL, 5*time.Second)
	ctx := context.Background()
	start := time.Now().AddDate(0, 0, -7)
	end := time.Now()

	_, err := provider.GetEffectiveRates(ctx, "org1", "cluster-a", start, end)
	require.NoError(t, err)
	_, err = provider.GetEffectiveRates(ctx, "org1", "cluster-b", start, end)
	require.NoError(t, err)
	_, err = provider.GetEffectiveRates(ctx, "org1", "cluster-c", start, end)
	require.NoError(t, err)

	afterRemovals := counterValue(t, "rosocp_cost_cache_removals_total")
	assert.GreaterOrEqual(t, afterRemovals, beforeRemovals+1, "adding third entry should evict oldest")

	gauge := gaugeValue(t, "rosocp_cost_cache_size")
	assert.Equal(t, float64(2), gauge)
}

func TestBoundedCostCache_InvalidateByOrg(t *testing.T) {
	restore := costdata.ResetCostDataCacheForTest(10)
	defer restore()
	ttlRestore := costdata.SetCostDataCacheTTLForTest(time.Hour)
	defer ttlRestore()
	costdata.ClearCostDataCacheForTest()

	var fetchCount int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&fetchCount, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"cluster_id":"c1","money_scale":"microcents","currency":"USD","configured_rates":{},"namespace_aggregates":{}}`))
	}))
	t.Cleanup(srv.Close)

	provider := costdata.NewHTTPCostDataProvider(srv.URL, 5*time.Second)
	ctx := context.Background()
	start := time.Now().AddDate(0, 0, -7)
	end := time.Now()

	_, err := provider.GetEffectiveRates(ctx, "org1", "cluster-a", start, end)
	require.NoError(t, err)
	_, err = provider.GetEffectiveRates(ctx, "org2", "cluster-a", start, end)
	require.NoError(t, err)
	assert.Equal(t, int32(2), atomic.LoadInt32(&fetchCount))

	costdata.InvalidateCostDataCache("org1", "")

	_, err = provider.GetEffectiveRates(ctx, "org1", "cluster-a", start, end)
	require.NoError(t, err)
	_, err = provider.GetEffectiveRates(ctx, "org2", "cluster-a", start, end)
	require.NoError(t, err)
	assert.Equal(t, int32(3), atomic.LoadInt32(&fetchCount), "only org1 entry should have been invalidated")
}

// TestEffectiveRatesCache_KeyedByWindow pins #1000: the effective-rates cache
// key must carry the date window, because the window is an input to the answer.
// Two callers ask for different windows — the reship resolver for now..now (it
// uses effective_rates only as a cluster→provider directory) and the processor
// for now-MaxLookbackDays..now — while Koku resolves price lists by date
// (price_list_effective_on=start_date) and binds namespace_aggregates to
// [cluster_id, start_date, end_date]. One key for both windows lets whichever
// caller populates first decide the rate set for five minutes, and a savings
// recalculation in that window persists recommendations priced with the wrong
// (or empty) rates.
//
// The server answers per request from the dates the provider actually sent and
// the two windows carry different values, so a wrong-window hit shows up as a
// wrong value — never as an incidental property of the fixture.
func TestEffectiveRatesCache_KeyedByWindow(t *testing.T) {
	restore := costdata.ResetCostDataCacheForTest(16)
	defer restore()
	ttlRestore := costdata.SetCostDataCacheTTLForTest(time.Hour)
	defer ttlRestore()
	costdata.ClearCostDataCacheForTest()

	const (
		lookbackStartDate = "2026-11-01"
		lookbackEndDate   = "2026-12-02"
		nowDate           = "2026-12-02"
	)
	// Distinct rate sets per window: the processor's 31-day lookback and the
	// resolver's single-day now..now.
	rates := map[string]int64{
		lookbackStartDate + "|" + lookbackEndDate: 700000,  // 0.007 USD/core-hour
		nowDate + "|" + nowDate:                   1200000, // 0.012 USD/core-hour
	}

	var fetchCount int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&fetchCount, 1)
		q := r.URL.Query()
		window := q.Get("start_date") + "|" + q.Get("end_date")
		rate, ok := rates[window]
		if !ok {
			http.Error(w, "unexpected window "+window, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"cluster_id":  q.Get("cluster_id"),
			"money_scale": costdata.MoneyScaleMicroCents,
			"currency":    "USD",
			"configured_rates": map[string]any{
				"cpu_core_usage_per_hour": map[string]any{
					"infrastructure": 0,
					"supplementary":  rate,
				},
			},
			"namespace_aggregates": map[string]any{},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)

	provider := costdata.NewHTTPCostDataProvider(srv.URL, 5*time.Second)
	ctx := context.Background()
	org, cluster := "org-1000-window", "cluster-1000-window"

	lookbackStart := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	lookbackEnd := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)

	rateFor := func(start, end time.Time) int64 {
		t.Helper()
		data, err := provider.GetEffectiveRates(ctx, org, cluster, start, end)
		require.NoError(t, err)
		require.NotNil(t, data)
		rate, ok := data.ConfiguredRates["cpu_core_usage_per_hour"]
		require.True(t, ok, "cpu_core_usage_per_hour should be present")
		return rate.Supplementary
	}

	// Processor first: the lookback window populates the cache.
	assert.Equal(t, int64(700000), rateFor(lookbackStart, lookbackEnd))

	// Resolver second: it must receive ITS window's rates, not the first
	// window's cached entry (#1000's call-order defect).
	assert.Equal(t, int64(1200000), rateFor(now, now),
		"a second window must not be served the first window's cached rate set (#1000)")

	// Neither window overwrites the other: the first window still has its own
	// entry after the second fetch.
	assert.Equal(t, int64(700000), rateFor(lookbackStart, lookbackEnd),
		"the first window's rates must survive the second window's fetch (#1000)")
	assert.Equal(t, int32(2), atomic.LoadInt32(&fetchCount),
		"each distinct window is fetched exactly once")

	// Key normalisation: the same window spelled with another time of day and
	// zone (09:30+02:00 == 07:30Z on the same UTC date) is the SAME request the
	// provider sends, so it must hit the same entry. Without this, every
	// now-based call would miss and the cache would be dead.
	lookbackStartOtherSpelling := time.Date(2026, 11, 1, 9, 30, 0, 0, time.FixedZone("UTC+2", 2*3600))
	lookbackEndOtherSpelling := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	assert.Equal(t, int64(700000), rateFor(lookbackStartOtherSpelling, lookbackEndOtherSpelling))
	assert.Equal(t, int32(2), atomic.LoadInt32(&fetchCount),
		"another spelling of the same window must share the entry (#1000)")

	// A cost-model change invalidates the pair: every window must go, not just
	// one, or stale rates survive an invalidation and #1000 returns as a
	// stale-price bug.
	costdata.InvalidateCostDataCache(org, cluster)
	assert.Equal(t, int64(700000), rateFor(lookbackStart, lookbackEnd))
	assert.Equal(t, int64(1200000), rateFor(now, now))
	assert.Equal(t, int32(4), atomic.LoadInt32(&fetchCount),
		"invalidation must evict every cached window for the pair (#1000)")
}

func counterValue(t *testing.T, name string) float64 {
	t.Helper()
	mfs, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.GetMetric() {
			return m.GetCounter().GetValue()
		}
	}
	return 0
}

func gaugeValue(t *testing.T, name string) float64 {
	t.Helper()
	mfs, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.GetMetric() {
			return m.GetGauge().GetValue()
		}
	}
	return 0
}
