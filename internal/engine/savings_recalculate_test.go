package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func TestNormalizeSavingsRecTypesForAPI(t *testing.T) {
	assert.Equal(t, []string{
		savingsRecTypeContainer, savingsRecTypeNode, savingsRecTypePVC,
		savingsRecTypeQuota, savingsRecTypeClusterQuota,
	}, NormalizeSavingsRecTypesForAPI(nil))
	assert.Equal(t, []string{savingsRecTypeNode}, NormalizeSavingsRecTypesForAPI([]string{"node", "NODE"}))
	assert.Equal(t, []string{savingsRecTypeQuota, savingsRecTypeClusterQuota},
		NormalizeSavingsRecTypesForAPI([]string{"quota", "cluster-quota"}))
}

func TestRecalculateSavingsForOrg_StopsOnContextCancel(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := "org-savings-recalc-cancel"
	seedClustersForRecalcTest(t, pool, orgID,
		"40404040-4040-4040-4040-404040404040",
		"50505050-5050-5050-5050-505050505050",
		"60606060-6060-6060-6060-606060606060",
	)

	block := make(chan struct{})
	restore := SetClusterSavingsRecalcFuncForTest(func(ctx context.Context, p *pgxpool.Pool, oid, clusterUUID string, recTypes []string) error {
		<-block
		return nil
	})
	defer restore()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RecalculateSavingsForOrg(ctx, pool, orgID, "", []string{savingsRecTypeNode})
		close(done)
	}()

	time.Sleep(100 * time.Millisecond)
	cancel()
	close(block)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RecalculateSavingsForOrg did not exit after context cancellation")
	}
}

func TestRecalculateSavingsForOrg_NodeUpdatesSavingsNotClassification(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", "true")
	t.Setenv("ROS_SAVINGS_RECALCULATION_ENABLED", "true")

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-savings-recalc-node"
	clusterUUID := "11111111-1111-1111-1111-111111111111"
	seedClustersForRecalcTest(t, pool, orgID, clusterUUID)

	// #461: money on the wire is integer micro-cents.
	const highNodeRateMicroCents = int64(500_000_000_000) // $5000/month
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{
			"cluster_id": %q,
			"money_scale": "microcents",
			"currency": "USD",
			"configured_rates": {
				"cpu_core_usage_per_hour": {"infrastructure": 0, "supplementary": 1000000},
				"memory_gb_usage_per_hour": {"infrastructure": 0, "supplementary": 2000000},
				"node_cost_per_month": {"infrastructure": %d, "supplementary": 0}
			},
			"namespace_aggregates": {}
		}`, clusterUUID, highNodeRateMicroCents)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("KOKU_MASU_URL", srv.URL)
	config.ResetForTest()
	costdata.ClearCostDataCacheForTest()
	t.Cleanup(costdata.ClearCostDataCacheForTest)

	bucketDate := testutil.BaseDate
	ensureDailyNodeDigestPartitions(t, pool, bucketDate, 1)
	_, err := pool.Exec(ctx, `
		INSERT INTO daily_node_digests (
			bucket_date, org_id, cluster_uuid, node,
			max_cpu_allocatable_mc, max_mem_allocatable_kib, max_cpu_requests_mc, max_mem_requests_kib,
			sample_count
		) VALUES ($1, $2, $3::uuid, 'worker-1', 8000, $4, 4000, $5, 1)
		ON CONFLICT (org_id, cluster_uuid, node, bucket_date, schedule_type) DO NOTHING`,
		bucketDate, orgID, clusterUUID, int64(32*1024*1024), int64(16*1024*1024))
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			recommended_cpu_cores, recommended_memory_gib, node_count_reduction,
			estimated_savings_cents, notification_codes
		) VALUES ($1, $2::uuid, 'worker-1', 'medium', 'cost',
			0.10, 0.25, 0.15, 0.30,
			4.0, 16.0, 1, 0, '{}')`,
		orgID, clusterUUID)
	require.NoError(t, err)

	var savingsBefore int64
	err = pool.QueryRow(ctx, `
		SELECT estimated_savings_cents FROM node_recommendations
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND node = 'worker-1'`,
		orgID, clusterUUID).Scan(&savingsBefore)
	require.NoError(t, err)
	assert.Equal(t, int64(0), savingsBefore)

	var cpuUtilP95 float32
	err = pool.QueryRow(ctx, `
		SELECT cpu_util_p95 FROM node_recommendations
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND node = 'worker-1'`,
		orgID, clusterUUID).Scan(&cpuUtilP95)
	require.NoError(t, err)
	require.InDelta(t, 0.25, float64(cpuUtilP95), 0.001)

	RecalculateSavingsForOrg(ctx, pool, orgID, clusterUUID, []string{savingsRecTypeNode})

	var savingsAfter int64
	err = pool.QueryRow(ctx, `
		SELECT estimated_savings_cents FROM node_recommendations
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND node = 'worker-1'`,
		orgID, clusterUUID).Scan(&savingsAfter)
	require.NoError(t, err)
	require.Greater(t, savingsAfter, int64(0))
	require.Greater(t, money.CentsToUSD(savingsAfter), 300.0,
		"savings should be recomputed from effective rates (was 0 before recalc)")

	err = pool.QueryRow(ctx, `
		SELECT cpu_util_p95 FROM node_recommendations
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND node = 'worker-1'`,
		orgID, clusterUUID).Scan(&cpuUtilP95)
	require.NoError(t, err)
	require.InDelta(t, 0.25, float64(cpuUtilP95), 0.001, "classification fields must be unchanged")
}

func TestRecalculateSavingsForOrg_OnlyAffectedOrg(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", "true")
	t.Setenv("KOKU_MASU_URL", "")

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	targetOrg := "org-savings-recalc-scope-a"
	otherOrg := "org-savings-recalc-scope-b"
	clusterA := "22222222-2222-2222-2222-222222222222"
	clusterB := "33333333-3333-3333-3333-333333333333"
	seedClustersForRecalcTest(t, pool, targetOrg, clusterA)
	seedClustersForRecalcTest(t, pool, otherOrg, clusterB)

	const targetCents int64 = 4242
	const otherCents int64 = 9999
	_, err := pool.Exec(ctx, `
		INSERT INTO node_recommendations (org_id, cluster_uuid, node, term, engine, estimated_savings_cents, notification_codes)
		VALUES ($1, $2::uuid, 'n1', 'medium', 'cost', $3, '{}'),
		       ($4, $5::uuid, 'n2', 'medium', 'cost', $6, '{}')`,
		targetOrg, clusterA, targetCents, otherOrg, clusterB, otherCents)
	require.NoError(t, err)

	restore := SetClusterSavingsRecalcFuncForTest(func(ctx context.Context, p *pgxpool.Pool, orgID, clusterUUID string, recTypes []string) error {
		recs := []NodeRec{{
			Node:                         "n1",
			Term:                         "medium",
			Engine:                       "cost",
			NodeCountReduction:           1,
			EstimatedMonthlySavingsCents: 1111,
		}}
		return updateNodeSavings(ctx, p, orgID, clusterUUID, recs)
	})
	defer restore()

	RecalculateSavingsForOrg(ctx, pool, targetOrg, "", []string{savingsRecTypeNode})

	var gotTarget, gotOther int64
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT estimated_savings_cents FROM node_recommendations
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`, targetOrg, clusterA).Scan(&gotTarget))
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT estimated_savings_cents FROM node_recommendations
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`, otherOrg, clusterB).Scan(&gotOther))
	assert.Equal(t, int64(1111), gotTarget)
	assert.Equal(t, otherCents, gotOther)
}

func TestRecalculateSavingsForOrg_DoesNotInvokeThresholdEngine(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", "true")

	pool := testutil.SetupTestDB(t)
	orgID := "org-savings-recalc-no-engine"
	clusterUUID := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	seedClustersForRecalcTest(t, pool, orgID, clusterUUID)

	var thresholdEngineCalled bool
	restore := SetClusterRecalcFuncForTest(func(ctx context.Context, p *pgxpool.Pool, oid, clusterUUID, recType string) error {
		thresholdEngineCalled = true
		return nil
	})
	defer restore()

	RecalculateSavingsForOrg(context.Background(), pool, orgID, clusterUUID, []string{savingsRecTypeNode})
	assert.False(t, thresholdEngineCalled, "threshold recalculation engine must not run during savings-only recalc")
}

func TestTriggerSavingsRecalculationAsync_RespectsKillSwitch(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SAVINGS_RECALCULATION_ENABLED", "false")

	pool := testutil.SetupTestDB(t)
	triggered := false
	SetSavingsRecalcHookForTest(func(orgID string, recTypes []string) {
		triggered = true
	})
	defer ClearSavingsRecalcHookForTest()

	TriggerSavingsRecalculationAsync(pool, "org-x", "", nil)
	time.Sleep(50 * time.Millisecond)
	assert.False(t, triggered)
}

func TestApplyNodeSavings_RateChangeRecomputesValue(t *testing.T) {
	recs := []NodeRec{{
		CurrentCPUMC:       8000,
		RecommendedCPUMC:   4000,
		CurrentMemKiB:      32 * 1024 * 1024,
		RecommendedMemKiB:  16 * 1024 * 1024,
		NodeCountReduction: 1,
	}}
	lowRates := &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			"node_cost_per_month": {Infrastructure: 10_000_000_000, Supplementary: 0},
		},
	}
	highRates := &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			"node_cost_per_month": {Infrastructure: 500_000_000_000, Supplementary: 0},
		},
	}
	ApplyNodeSavings(recs, lowRates, 730)
	lowCents := recs[0].EstimatedMonthlySavingsCents
	ApplyNodeSavings(recs, highRates, 730)
	highCents := recs[0].EstimatedMonthlySavingsCents
	require.Greater(t, highCents, lowCents)
}

func TestRecalculateSavingsForOrg_QuotaUpdatesSavingsNotClassification(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", "true")
	t.Setenv("ROS_SAVINGS_RECALCULATION_ENABLED", "true")

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-savings-recalc-quota"
	clusterUUID := "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	namespace := "quota-recalc-ns"
	seedClustersForRecalcTest(t, pool, orgID, clusterUUID)

	// #461: money on the wire is integer micro-cents.
	const highCPURateMicroCents = int64(100_000_000) // $1/core-hour
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{
			"cluster_id": %q,
			"money_scale": "microcents",
			"currency": "USD",
			"configured_rates": {
				"cpu_core_usage_per_hour": {"infrastructure": 0, "supplementary": %d},
				"memory_gb_usage_per_hour": {"infrastructure": 0, "supplementary": 2000000},
				"storage_gb_usage_per_month": {"infrastructure": 0, "supplementary": 1000000}
			},
			"namespace_aggregates": {}
		}`, clusterUUID, highCPURateMicroCents)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("KOKU_MASU_URL", srv.URL)
	config.ResetForTest()
	costdata.ClearCostDataCacheForTest()
	t.Cleanup(costdata.ClearCostDataCacheForTest)

	const cpuFreedMC int64 = 64000
	_, err := pool.Exec(ctx, `
		INSERT INTO quota_recommendation_sets (
			org_id, cluster_uuid, namespace, quota_name,
			cpu_request_hard_millicores, cpu_request_used_millicores,
			cpu_request_recommended_millicores,
			cpu_freed_millicores, recommendation_type, risk_level,
			estimated_savings_cents, last_observed_at, capacity_complete
		) VALUES ($1, $2::uuid, $3, 'team-budget', 100000, 25000, 36000,
			$4, 'tighten', 'low', 0, NOW(), TRUE)`,
		orgID, clusterUUID, namespace, cpuFreedMC)
	require.NoError(t, err)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

	var savingsBefore int64
	err = pool.QueryRow(ctx, `
		SELECT estimated_savings_cents FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3`,
		orgID, clusterUUID, namespace).Scan(&savingsBefore)
	require.NoError(t, err)
	assert.Equal(t, int64(0), savingsBefore)

	var recType string
	err = pool.QueryRow(ctx, `
		SELECT recommendation_type FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3`,
		orgID, clusterUUID, namespace).Scan(&recType)
	require.NoError(t, err)
	require.Equal(t, QuotaRecTypeTighten, recType)

	RecalculateSavingsForOrg(ctx, pool, orgID, clusterUUID, []string{savingsRecTypeQuota})

	var savingsAfter int64
	err = pool.QueryRow(ctx, `
		SELECT estimated_savings_cents FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3`,
		orgID, clusterUUID, namespace).Scan(&savingsAfter)
	require.NoError(t, err)
	require.Greater(t, savingsAfter, int64(0))
	require.Greater(t, money.CentsToUSD(savingsAfter), 400.0,
		"savings should be recomputed from effective rates (was 0 before recalc)")

	err = pool.QueryRow(ctx, `
		SELECT recommendation_type FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3`,
		orgID, clusterUUID, namespace).Scan(&recType)
	require.NoError(t, err)
	require.Equal(t, QuotaRecTypeTighten, recType, "classification fields must be unchanged")
}

func TestRecalculateQuotaSavings_Unit(t *testing.T) {
	recs := []QuotaRec{{
		OrgID:                 "org1",
		ClusterUUID:           "cluster1",
		Namespace:             "ns1",
		QuotaName:             "q1",
		RecommendationType:    QuotaRecTypeTighten,
		CapacityComplete:      true,
		CapacityFreed:         QuotaCapacityFreed{CPUMillicores: 10000},
		EstimatedSavingsCents: 100,
	}}
	cd := &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			"cpu_core_usage_per_hour": {Infrastructure: 0, Supplementary: 50_000_000},
		},
	}
	ApplyQuotaSavings(recs, cd, 730)
	require.Greater(t, recs[0].EstimatedSavingsCents, int64(100))
}

func TestRecalculateClusterQuotaSavings_Unit(t *testing.T) {
	recs := []ClusterQuotaRec{{
		OrgID:                 "org1",
		ClusterUUID:           "cluster1",
		ClusterQuotaName:      "crq1",
		RecommendationType:    QuotaRecTypeTighten,
		CapacityComplete:      true,
		CapacityFreed:         QuotaCapacityFreed{CPUMillicores: 2000},
		EstimatedSavingsCents: 100,
	}}
	cd := &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			"cpu_core_usage_per_hour": {Infrastructure: 0, Supplementary: 100_000_000},
		},
	}
	ApplyClusterQuotaSavings(recs, cd, 730)
	require.Greater(t, recs[0].EstimatedSavingsCents, int64(100))
}

func TestUpdateContainerSavings_BatchUpdate(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-savings-batch-container"
	clusterUUID := "cccccccc-cccc-cccc-cccc-cccccccccccc"
	seedClustersForRecalcTest(t, pool, orgID, clusterUUID)

	for i, cn := range []string{"app", "sidecar", "worker"} {
		_, err := pool.Exec(ctx, `
			INSERT INTO recommendation_sets (
				org_id, cluster_uuid, namespace, workload, workload_type, container_name,
				term, engine, estimated_savings_cents, notification_codes, updated_at
			) VALUES ($1, $2::uuid, 'batch-ns', 'batch-wl', 'Deployment', $3,
				'medium', 'cost', 0, '{}', now())`,
			orgID, clusterUUID, cn)
		require.NoError(t, err, "seed container %d", i)
	}

	recs := []ContainerRec{
		{OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "batch-ns", Workload: "batch-wl", WorkloadType: "Deployment", ContainerName: "app", Term: "medium", Engine: "cost", EstimatedSavingsCents: int64Ptr(100), NotificationCodes: []int16{1}},
		{OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "batch-ns", Workload: "batch-wl", WorkloadType: "Deployment", ContainerName: "sidecar", Term: "medium", Engine: "cost", EstimatedSavingsCents: int64Ptr(200), NotificationCodes: []int16{2}},
		{OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "batch-ns", Workload: "batch-wl", WorkloadType: "Deployment", ContainerName: "worker", Term: "medium", Engine: "cost", EstimatedSavingsCents: int64Ptr(300), NotificationCodes: []int16{3}},
	}
	require.NoError(t, updateContainerSavings(ctx, pool, recs))

	for _, want := range recs {
		var got int64
		err := pool.QueryRow(ctx, `
			SELECT estimated_savings_cents FROM recommendation_sets
			WHERE org_id = $1 AND cluster_uuid = $2::uuid AND container_name = $3`,
			orgID, clusterUUID, want.ContainerName).Scan(&got)
		require.NoError(t, err)
		assert.Equal(t, *want.EstimatedSavingsCents, got)
	}
}

func TestUpdatePVCSavings_BatchUpdate(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-savings-batch-pvc"
	clusterUUID := "dddddddd-dddd-dddd-dddd-dddddddddddd"
	seedClustersForRecalcTest(t, pool, orgID, clusterUUID)

	for _, pvc := range []string{"data-a", "data-b"} {
		_, err := pool.Exec(ctx, `
			INSERT INTO pvc_recommendation_sets (
				org_id, cluster_uuid, namespace, persistentvolumeclaim, term,
				estimated_savings_cents, notification_codes
			) VALUES ($1, $2::uuid, 'pvc-ns', $3, 'medium', 0, '{}')`,
			orgID, clusterUUID, pvc)
		require.NoError(t, err)
	}

	recs := []PVCRec{
		{OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "pvc-ns", PVC: "data-a", Term: "medium", EstimatedMonthlySavingsCents: 111, NotificationCodes: []int16{}},
		{OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "pvc-ns", PVC: "data-b", Term: "medium", EstimatedMonthlySavingsCents: 222, NotificationCodes: []int16{}},
	}
	require.NoError(t, updatePVCSavings(ctx, pool, recs))

	for _, want := range recs {
		var got int64
		err := pool.QueryRow(ctx, `
			SELECT estimated_savings_cents FROM pvc_recommendation_sets
			WHERE org_id = $1 AND cluster_uuid = $2::uuid AND persistentvolumeclaim = $3`,
			orgID, clusterUUID, want.PVC).Scan(&got)
		require.NoError(t, err)
		assert.Equal(t, want.EstimatedMonthlySavingsCents, got)
	}
}

// TestRecalculateSavingsForOrg_ClearsStaleNoCostData (#881): NotifNoCostData
// was append-only — the documented remedy (recalculate-savings) recomputed
// savings but wrote the stored code straight back. A row seeded with the
// stale code whose cluster is now priced must lose it on recalc.
func TestRecalculateSavingsForOrg_ClearsStaleNoCostData(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", "true")
	t.Setenv("ROS_SAVINGS_RECALCULATION_ENABLED", "true")

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-savings-recalc-clear25"
	clusterUUID := "22222222-2222-2222-2222-222222222222"
	seedClustersForRecalcTest(t, pool, orgID, clusterUUID)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{
			"cluster_id": %q,
			"money_scale": "microcents",
			"currency": "USD",
			"configured_rates": {
				"cpu_core_usage_per_hour": {"infrastructure": 0, "supplementary": 1000000},
				"memory_gb_usage_per_hour": {"infrastructure": 0, "supplementary": 2000000},
				"node_cost_per_month": {"infrastructure": 500000000000, "supplementary": 0}
			},
			"namespace_aggregates": {}
		}`, clusterUUID)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("KOKU_MASU_URL", srv.URL)
	config.ResetForTest()
	costdata.ClearCostDataCacheForTest()
	t.Cleanup(costdata.ClearCostDataCacheForTest)

	bucketDate := testutil.BaseDate
	ensureDailyNodeDigestPartitions(t, pool, bucketDate, 1)
	_, err := pool.Exec(ctx, `
		INSERT INTO daily_node_digests (
			bucket_date, org_id, cluster_uuid, node,
			max_cpu_allocatable_mc, max_mem_allocatable_kib, max_cpu_requests_mc, max_mem_requests_kib,
			sample_count
		) VALUES ($1, $2, $3::uuid, 'worker-1', 8000, $4, 4000, $5, 1)
		ON CONFLICT (org_id, cluster_uuid, node, bucket_date, schedule_type) DO NOTHING`,
		bucketDate, orgID, clusterUUID, int64(32*1024*1024), int64(16*1024*1024))
	require.NoError(t, err)

	// The row carries the STALE code from a run when cost data was missing.
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			recommended_cpu_cores, recommended_memory_gib, node_count_reduction,
			estimated_savings_cents, notification_codes
		) VALUES ($1, $2::uuid, 'worker-1', 'medium', 'cost',
			0.10, 0.25, 0.15, 0.30,
			4.0, 16.0, 1, 0, '{25}')`,
		orgID, clusterUUID)
	require.NoError(t, err)

	RecalculateSavingsForOrg(ctx, pool, orgID, clusterUUID, []string{savingsRecTypeNode})

	var savingsAfter int64
	var codes []int16
	err = pool.QueryRow(ctx, `
		SELECT estimated_savings_cents, notification_codes FROM node_recommendations
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND node = 'worker-1'`,
		orgID, clusterUUID).Scan(&savingsAfter, &codes)
	require.NoError(t, err)
	require.Greater(t, savingsAfter, int64(0), "recalc computes savings on the priced cluster")
	assert.NotContains(t, codes, int16(25),
		"the stale no-cost-data code must clear on a successful recalc (#881)")
}

// #1096: the stored column holds millicores, so a recalc must price exactly the
// capacity the in-cycle path priced. Pre-fix it read whole cores and rebuilt
// millicores from them, so 1500 mC was repriced as 1000 and 900 mC as nothing.
func TestRecalculateClusterQuotaSavings_PricesStoredMillicores(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", "true")
	t.Setenv("ROS_SAVINGS_RECALCULATION_ENABLED", "true")

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-savings-recalc-crq"
	clusterUUID := "dddddddd-dddd-dddd-dddd-dddddddddddd"
	seedClustersForRecalcTest(t, pool, orgID, clusterUUID)

	// #461: money on the wire is integer micro-cents.
	const cpuRateMicroCents = int64(100_000_000) // $1/core-hour
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{
			"cluster_id": %q,
			"money_scale": "microcents",
			"currency": "USD",
			"configured_rates": {
				"cpu_core_usage_per_hour": {"infrastructure": 0, "supplementary": %d},
				"memory_gb_usage_per_hour": {"infrastructure": 0, "supplementary": 2000000},
				"storage_gb_usage_per_month": {"infrastructure": 0, "supplementary": 1000000}
			},
			"namespace_aggregates": {}
		}`, clusterUUID, cpuRateMicroCents)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("KOKU_MASU_URL", srv.URL)
	config.ResetForTest()
	costdata.ClearCostDataCacheForTest()
	t.Cleanup(costdata.ClearCostDataCacheForTest)

	const storedMC int64 = 1500
	_, err := pool.Exec(ctx, `
		INSERT INTO cluster_quota_recommendation_sets (
			org_id, cluster_uuid, cluster_quota_name,
			recommendation_type, risk_level,
			savings_cpu_millicores_freed, estimated_savings_cents, capacity_complete
		) VALUES ($1, $2::uuid, 'team-crq', 'tighten', 'low', $3, 0, TRUE)`,
		orgID, clusterUUID, storedMC)
	require.NoError(t, err)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

	// The in-cycle price for the same capacity, from the same rates.
	cd := &costdata.ClusterCostData{ConfiguredRates: map[string]costdata.RatePair{
		"cpu_core_usage_per_hour":    {Infrastructure: 0, Supplementary: cpuRateMicroCents},
		"memory_gb_usage_per_hour":   {Infrastructure: 0, Supplementary: 2000000},
		"storage_gb_usage_per_month": {Infrastructure: 0, Supplementary: 1000000},
	}}
	now := time.Now().UTC()
	hoursPerMonth := HoursInMonth(now.Year(), now.Month())
	exact := []ClusterQuotaRec{{
		RecommendationType: QuotaRecTypeTighten,
		CapacityComplete:   true,
		CapacityFreed:      QuotaCapacityFreed{CPUMillicores: storedMC},
	}}
	truncated := []ClusterQuotaRec{{
		RecommendationType: QuotaRecTypeTighten,
		CapacityComplete:   true,
		CapacityFreed:      QuotaCapacityFreed{CPUMillicores: 1000},
	}}
	ApplyClusterQuotaSavings(exact, cd, hoursPerMonth)
	ApplyClusterQuotaSavings(truncated, cd, hoursPerMonth)
	require.Greater(t, exact[0].EstimatedSavingsCents, truncated[0].EstimatedSavingsCents,
		"fixture must distinguish 1500 mC from the 1000 mC a whole-core reconstruction prices")

	RecalculateSavingsForOrg(ctx, pool, orgID, clusterUUID, []string{savingsRecTypeClusterQuota})

	var savingsAfter, capacityAfter int64
	err = pool.QueryRow(ctx, `
		SELECT estimated_savings_cents, savings_cpu_millicores_freed
		FROM cluster_quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND cluster_quota_name = 'team-crq'`,
		orgID, clusterUUID).Scan(&savingsAfter, &capacityAfter)
	require.NoError(t, err)
	assert.Equal(t, exact[0].EstimatedSavingsCents, savingsAfter,
		"recalc must price the stored millicores, not a whole-core reconstruction")
	assert.Equal(t, storedMC, capacityAfter, "recalc must not rewrite the stored capacity")
}

func TestApplyQuotaSavingsSkipsIncompleteCapacity(t *testing.T) {
	cd := &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			"cpu_core_usage_per_hour": {Infrastructure: 0, Supplementary: 50_000_000},
		},
	}
	namespaceRecs := []QuotaRec{{
		RecommendationType:    QuotaRecTypeTighten,
		CapacityComplete:      false,
		CapacityFreed:         QuotaCapacityFreed{CPUMillicores: 10000},
		EstimatedSavingsCents: 0,
	}}
	ApplyQuotaSavings(namespaceRecs, cd, 730)
	assert.Zero(t, namespaceRecs[0].EstimatedSavingsCents,
		"incomplete capacity must not be priced even when the type is tighten")

	clusterRecs := []ClusterQuotaRec{{
		RecommendationType:    QuotaRecTypeTighten,
		CapacityComplete:      false,
		CapacityFreed:         QuotaCapacityFreed{CPUMillicores: 10000},
		EstimatedSavingsCents: 0,
	}}
	ApplyClusterQuotaSavings(clusterRecs, cd, 730)
	assert.Zero(t, clusterRecs[0].EstimatedSavingsCents,
		"incomplete cluster capacity must not be priced even when the type is tighten")
}
