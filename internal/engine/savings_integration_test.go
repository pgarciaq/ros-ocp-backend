package engine_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	core "github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

// serveMockEffectiveRates starts an httptest server that returns the given
// ClusterCostData as a JSON response on any request.
func serveMockEffectiveRates(t *testing.T, data *costdata.ClusterCostData) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(data); err != nil {
			t.Errorf("mock server encode error: %v", err)
			http.Error(w, "encode error", http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestSavingsPipeline_Integration exercises the full savings pipeline:
// testcontainers DB → digest seeding → recommendation engine → mock Koku
// effective-rates → savings computation → DB write → DB read verification.
func TestSavingsPipeline_Integration(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	_, err := pool.Exec(ctx,
		`INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`,
		testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx,
		`INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		 VALUES (1, $1, 'savings-test-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`,
		testutil.TestClusterUUID)
	require.NoError(t, err)

	// Seed 7 days of digest data with known request values.
	// CPU requests grow from 200 to 260 mc; memory from 512 MiB to ~518 MiB.
	start := testutil.RecentStart()
	testutil.SeedDigestSeriesFrom(t, pool, start, 7, 200, 10, 524288, 1024)
	end := start.AddDate(0, 0, 6)

	// Generate recommendations
	recs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
	require.NoError(t, err)
	require.NotEmpty(t, recs, "engine should produce at least one recommendation")

	// Capture pre-savings state
	for _, r := range recs {
		require.Nil(t, r.EstimatedSavingsCents, "savings should be nil before ApplySavingsEstimates")
	}

	t.Run("with cost data from mock Koku", func(t *testing.T) {
		// Set up mock effective-rates response with known cost/usage values.
		// Rates: $1/core-hour CPU cost model, $0.5/GiB-hour memory cost model,
		//        $0.5/core-hour infra, $0.3/core-hour distributed (cpu distribution).
		mockData := &costdata.ClusterCostData{
			// #461: the mock declares the scale it emits, exactly as Koku does.
			MoneyScale:       costdata.MoneyScaleMicroCents,
			DistributionType: "cpu",
			Namespaces: map[string]costdata.NamespaceCosts{
				testutil.TestNamespace: {
					CostModelCPUCost: 73_000_000_000,
					CostModelMemCost: 36_500_000_000,
					InfraCost:        36_500_000_000,
					DistributedCost:  21_900_000_000,
					CPURequestHours:  730_000,
					MemRequestHours:  730_000,
				},
			},
		}

		srv := serveMockEffectiveRates(t, mockData)
		provider := costdata.NewHTTPCostDataProvider(srv.URL, 5*1e9) // 5s timeout

		costData, err := provider.GetEffectiveRates(ctx, testutil.TestOrgID, testutil.TestClusterUUID, start, end)
		require.NoError(t, err)
		require.NotNil(t, costData)
		assert.Equal(t, "cpu", costData.DistributionType)

		// Apply savings
		engine.ApplySavingsEstimates(recs, costdata.ClusterCostDataToRateCard(costData), 730)

		// Verify savings were computed (non-zero for at least one rec)
		hasNonZero := false
		for _, r := range recs {
			if r.EstimatedSavingsCents != nil && *r.EstimatedSavingsCents != 0 {
				hasNonZero = true
				break
			}
		}
		assert.True(t, hasNonZero, "at least one recommendation should have non-zero savings")

		// Verify no NotifNoCostData notification since namespace was found
		for _, r := range recs {
			if r.Namespace == testutil.TestNamespace {
				for _, code := range r.NotificationCodes {
					assert.NotEqual(t, engine.NotifNoCostData, code,
						"container %s should not have NotifNoCostData", r.ContainerName)
				}
			}
		}

		// Write to DB and verify persistence
		err = engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs)
		require.NoError(t, err)

		// Read back and verify savings persisted
		var savedSavings int64
		err = pool.QueryRow(ctx,
			`SELECT estimated_savings_cents FROM recommendation_sets
			 WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3 AND container_name = $4
			 LIMIT 1`,
			testutil.TestOrgID, testutil.TestClusterUUID, testutil.TestNamespace, testutil.TestContainer,
		).Scan(&savedSavings)
		require.NoError(t, err)
		assert.NotEqual(t, int64(0), savedSavings, "persisted savings should be non-zero")
	})

	t.Run("without cost data (nil provider)", func(t *testing.T) {
		// Re-generate recommendations (fresh, no savings yet)
		freshRecs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
		require.NoError(t, err)
		require.NotEmpty(t, freshRecs)

		engine.ApplySavingsEstimates(freshRecs, nil, 730)

		for _, r := range freshRecs {
			assert.Nil(t, r.EstimatedSavingsCents,
				"savings should be nil when cost data is nil")
			assert.Contains(t, r.NotificationCodes, engine.NotifNoCostData,
				"should have NotifNoCostData when cost data is nil")
		}
	})

	t.Run("memory distribution type", func(t *testing.T) {
		freshRecs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
		require.NoError(t, err)
		require.NotEmpty(t, freshRecs)

		ns := costdata.NamespaceCosts{
			CostModelCPUCost: 73_000_000_000,
			CostModelMemCost: 36_500_000_000,
			InfraCost:        36_500_000_000,
			DistributedCost:  21_900_000_000,
			CPURequestHours:  730_000,
			MemRequestHours:  730_000,
		}
		card := func(dist string) *core.RateCard {
			return costdata.ClusterCostDataToRateCard(&costdata.ClusterCostData{
				MoneyScale:       costdata.MoneyScaleMicroCents,
				DistributionType: dist,
				Namespaces:       map[string]costdata.NamespaceCosts{testutil.TestNamespace: ns},
			})
		}

		// Same recommendations under both modes: the distribution type is the
		// only difference, so any component delta is the infra routing.
		cpuRecs := append([]engine.ContainerRec(nil), freshRecs...)
		memRecs := append([]engine.ContainerRec(nil), freshRecs...)
		engine.ApplySavingsEstimates(cpuRecs, card("cpu"), 730)
		engine.ApplySavingsEstimates(memRecs, card("memory"), 730)

		infraTotal := ns.InfraCost + ns.DistributedCost
		infraCPURate := core.EffectiveRateFromCPUTotals(infraTotal, ns.CPURequestHours)
		infraMemRate := core.EffectiveRateFromMemTotals(infraTotal, ns.MemRequestHours)
		require.NotZero(t, infraCPURate)
		require.NotZero(t, infraMemRate)

		sawDiff := false
		for i := range freshRecs {
			require.NotNil(t, cpuRecs[i].EstimatedSavingsCents)
			require.NotNil(t, memRecs[i].EstimatedSavingsCents)
			require.NotNil(t, cpuRecs[i].EstimatedCPUSavingsCents)
			require.NotNil(t, cpuRecs[i].EstimatedMemSavingsCents)
			require.NotNil(t, memRecs[i].EstimatedCPUSavingsCents)
			require.NotNil(t, memRecs[i].EstimatedMemSavingsCents)

			cpuDelta := freshRecs[i].CurrentCPURequestMC - freshRecs[i].RecCPURequestMC
			memDelta := freshRecs[i].CurrentMemRequestKiB - freshRecs[i].RecMemRequestKiB
			replicas := core.ReplicaCountForSavingsApply(&freshRecs[i])

			// CPU mode adds infra+distributed to the CPU delta; memory mode
			// adds it to the memory delta. Compute each routed amount from the
			// mock's own totals, so "everything by CPU" cannot satisfy both.
			// ±1 cent absorbs the rounding of two separately rounded sums.
			wantCPUShift := core.MicroCentsToCents(core.CPUSavingsMicroCents(cpuDelta, infraCPURate, 730, replicas))
			wantMemShift := core.MicroCentsToCents(core.MemSavingsMicroCentsFromKiB(memDelta, infraMemRate, 730, replicas))
			gotCPUShift := *cpuRecs[i].EstimatedCPUSavingsCents - *memRecs[i].EstimatedCPUSavingsCents
			gotMemShift := *memRecs[i].EstimatedMemSavingsCents - *cpuRecs[i].EstimatedMemSavingsCents
			assert.InDelta(t, wantCPUShift, gotCPUShift, 1,
				"cpu distribution must route infra to the CPU component (rec %d)", i)
			assert.InDelta(t, wantMemShift, gotMemShift, 1,
				"memory distribution must route infra to the memory component (rec %d)", i)
			if gotCPUShift != 0 || gotMemShift != 0 {
				sawDiff = true
			}
		}
		assert.True(t, sawDiff, "distribution mode must change the savings breakdown")
	})

	t.Run("namespace missing from cost data", func(t *testing.T) {
		freshRecs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
		require.NoError(t, err)
		require.NotEmpty(t, freshRecs)

		mockData := &costdata.ClusterCostData{
			DistributionType: "cpu",
			Namespaces: map[string]costdata.NamespaceCosts{
				"unrelated-namespace": {
					CostModelCPUCost: 10_000_000_000,
					CPURequestHours:  100_000,
					MemRequestHours:  100_000,
				},
			},
		}

		engine.ApplySavingsEstimates(freshRecs, costdata.ClusterCostDataToRateCard(mockData), 730)

		for _, r := range freshRecs {
			assert.Nil(t, r.EstimatedSavingsCents,
				"savings should be nil when namespace not in cost data")
			assert.Contains(t, r.NotificationCodes, engine.NotifNoCostData,
				"should have NotifNoCostData when namespace not found")
		}
	})

	t.Run("zero cost rates produce zero savings", func(t *testing.T) {
		freshRecs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
		require.NoError(t, err)
		require.NotEmpty(t, freshRecs)

		mockData := &costdata.ClusterCostData{
			DistributionType: "cpu",
			Namespaces: map[string]costdata.NamespaceCosts{
				testutil.TestNamespace: {
					CostModelCPUCost: 0,
					CostModelMemCost: 0,
					InfraCost:        0,
					DistributedCost:  0,
					CPURequestHours:  730_000,
					MemRequestHours:  730_000,
				},
			},
		}

		engine.ApplySavingsEstimates(freshRecs, costdata.ClusterCostDataToRateCard(mockData), 730)

		for _, r := range freshRecs {
			require.NotNil(t, r.EstimatedSavingsCents)
			assert.Equal(t, int64(0), *r.EstimatedSavingsCents,
				"savings should be zero when all cost rates are zero")
			for _, code := range r.NotificationCodes {
				assert.NotEqual(t, engine.NotifNoCostData, code,
					"should NOT have NotifNoCostData when namespace exists (even with zero costs)")
			}
		}
	})

	t.Run("HTTPCostDataProvider error handling", func(t *testing.T) {
		costdata.ClearCostDataCacheForTest()
		// Server that returns 500
		errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "internal error", http.StatusInternalServerError)
		}))
		t.Cleanup(errSrv.Close)

		provider := costdata.NewHTTPCostDataProvider(errSrv.URL, 5*1e9)
		_, err := provider.GetEffectiveRates(ctx, testutil.TestOrgID, testutil.TestClusterUUID, start, end)
		assert.Error(t, err, "should return error on 500 response")
		assert.Contains(t, err.Error(), "500")
	})

	t.Run("HTTPCostDataProvider invalid JSON", func(t *testing.T) {
		costdata.ClearCostDataCacheForTest()
		badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("not json"))
		}))
		t.Cleanup(badSrv.Close)

		provider := costdata.NewHTTPCostDataProvider(badSrv.URL, 5*1e9)
		_, err := provider.GetEffectiveRates(ctx, testutil.TestOrgID, testutil.TestClusterUUID, start, end)
		assert.Error(t, err, "should return error on invalid JSON")
	})
}
