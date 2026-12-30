package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// seedGPUTimeslicingBackfillOrg inserts an rh_accounts row and one clusters
// row per UUID. The clusters.org_id trigger (migration 000191) fills org_id
// from the tenant, so ListClustersForOrg discovers them.
func seedGPUTimeslicingBackfillOrg(t *testing.T, pool *pgxpool.Pool, orgID string, clusterUUIDs []string) {
	t.Helper()
	ctx := context.Background()

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (org_id) VALUES ($1) ON CONFLICT (org_id) DO NOTHING`, orgID)
	require.NoError(t, err)
	var tenantID int
	require.NoError(t, pool.QueryRow(ctx, `SELECT id FROM rh_accounts WHERE org_id = $1`, orgID).Scan(&tenantID))
	for _, cu := range clusterUUIDs {
		_, err := pool.Exec(ctx, `
			INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
			VALUES ($1, $2, 'backfill-cluster', 'src-bf', now()) ON CONFLICT DO NOTHING`, tenantID, cu)
		require.NoError(t, err)
	}
}

func gpuBackfillClusterCounter(t *testing.T, outcome string) float64 {
	t.Helper()
	return promtest.ToFloat64(metrics.GPUTimeslicingBackfillClustersTotal.WithLabelValues(outcome))
}

func TestBackfillNodeGPUTimeslicingRecs_ProcessesCluster(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	orgID := "org-gpu-ts-backfill"
	clusterUUID := testutil.TestClusterUUID
	nodeName := "backfill-gpu-node"
	start := testutil.RecentStart()

	seedGPUTimeslicingBackfillOrg(t, pool, orgID, []string{clusterUUID})

	for i := 0; i < 7; i++ {
		for _, c := range []string{"a", "b", "c"} {
			testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
				OrgID:         orgID,
				IntervalStart: start.AddDate(0, 0, i), ClusterUUID: clusterUUID,
				Namespace: "ml", Workload: "wl-" + c, WorkloadType: "deployment",
				ContainerName: c, GPUModelName: "NVIDIA T4", NodeName: nodeName,
				SMActiveAvg: 0.10, DRAMActiveAvg: 0.05, FBUsageMaxMiB: 2000, FBUsageAvgMiB: 1000,
			})
		}
	}

	beforeSucceeded := gpuBackfillClusterCounter(t, "succeeded")
	beforeFailed := gpuBackfillClusterCounter(t, "failed")

	result, err := BackfillNodeGPUTimeslicingRecs(ctx, pool, orgID, clusterUUID)
	require.NoError(t, err)
	assert.Equal(t, 1, result.OrgsProcessed)
	assert.Equal(t, 1, result.ClustersAttempted)
	assert.Equal(t, 1, result.ClustersProcessed)
	require.NotNil(t, result.FailedClusters)
	assert.Empty(t, result.FailedClusters)

	assert.InDelta(t, 1, gpuBackfillClusterCounter(t, "succeeded")-beforeSucceeded, 0)
	assert.InDelta(t, 0, gpuBackfillClusterCounter(t, "failed")-beforeFailed, 0)

	var count int
	err = pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM node_gpu_timeslicing_recommendations
		WHERE org_id = $1 AND cluster_uuid = $2`, orgID, clusterUUID).Scan(&count)
	require.NoError(t, err)
	assert.Greater(t, count, 0)
}

func TestBackfillNodeGPUTimeslicingRecs_ReportsFailedClusterAndContinues(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	orgID := "org-gpu-ts-backfill-partial"
	failedUUID := "55555555-5555-5555-5555-555555555552"
	clusters := []string{
		"55555555-5555-5555-5555-555555555551",
		failedUUID,
		"55555555-5555-5555-5555-555555555553",
	}
	seedGPUTimeslicingBackfillOrg(t, pool, orgID, clusters)

	var calls []OrgCluster
	runner := func(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error {
		calls = append(calls, OrgCluster{OrgID: orgID, ClusterUUID: clusterUUID})
		if clusterUUID == failedUUID {
			return fmt.Errorf("injected failure")
		}
		return nil
	}

	beforeSucceeded := gpuBackfillClusterCounter(t, "succeeded")
	beforeFailed := gpuBackfillClusterCounter(t, "failed")

	result, err := backfillNodeGPUTimeslicingRecsWithRun(ctx, pool, orgID, "", runner)
	require.NoError(t, err)

	assert.Equal(t, 1, result.OrgsProcessed)
	assert.Equal(t, 3, result.ClustersAttempted)
	assert.Equal(t, 2, result.ClustersProcessed)
	require.Len(t, result.FailedClusters, 1)
	assert.Equal(t, OrgCluster{OrgID: orgID, ClusterUUID: failedUUID}, result.FailedClusters[0])

	// Processing continued past the failure: every cluster was attempted.
	require.Len(t, calls, 3)
	assert.ElementsMatch(t, []OrgCluster{
		{OrgID: orgID, ClusterUUID: clusters[0]},
		{OrgID: orgID, ClusterUUID: clusters[1]},
		{OrgID: orgID, ClusterUUID: clusters[2]},
	}, calls)

	assert.InDelta(t, 2, gpuBackfillClusterCounter(t, "succeeded")-beforeSucceeded, 0)
	assert.InDelta(t, 1, gpuBackfillClusterCounter(t, "failed")-beforeFailed, 0)
}

func TestBackfillNodeGPUTimeslicingRecs_AllClustersFail(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	orgID := "org-gpu-ts-backfill-allfail"
	clusters := []string{
		"66666666-6666-6666-6666-666666666661",
		"66666666-6666-6666-6666-666666666662",
		"66666666-6666-6666-6666-666666666663",
	}
	seedGPUTimeslicingBackfillOrg(t, pool, orgID, clusters)

	runner := func(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error {
		return fmt.Errorf("injected failure")
	}

	beforeSucceeded := gpuBackfillClusterCounter(t, "succeeded")
	beforeFailed := gpuBackfillClusterCounter(t, "failed")

	result, err := backfillNodeGPUTimeslicingRecsWithRun(ctx, pool, orgID, "", runner)
	require.NoError(t, err)

	assert.Equal(t, 1, result.OrgsProcessed)
	assert.Equal(t, 3, result.ClustersAttempted)
	assert.Equal(t, 0, result.ClustersProcessed)
	assert.ElementsMatch(t, []OrgCluster{
		{OrgID: orgID, ClusterUUID: clusters[0]},
		{OrgID: orgID, ClusterUUID: clusters[1]},
		{OrgID: orgID, ClusterUUID: clusters[2]},
	}, result.FailedClusters)

	assert.InDelta(t, 0, gpuBackfillClusterCounter(t, "succeeded")-beforeSucceeded, 0)
	assert.InDelta(t, 3, gpuBackfillClusterCounter(t, "failed")-beforeFailed, 0)
}

func TestBackfillNodeGPUTimeslicingRecs_ZeroMatchingClusters(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	orgID := "org-gpu-ts-backfill-empty"
	seedGPUTimeslicingBackfillOrg(t, pool, orgID, nil)

	result, err := BackfillNodeGPUTimeslicingRecs(ctx, pool, orgID, "")
	require.NoError(t, err)
	assert.Equal(t, 0, result.OrgsProcessed)
	assert.Equal(t, 0, result.ClustersAttempted)
	assert.Equal(t, 0, result.ClustersProcessed)
	// The status string is the handler's concern (#1242 Task 2); the engine
	// contract here is zero counts with a non-nil empty pair list.
	require.NotNil(t, result.FailedClusters)
	assert.Empty(t, result.FailedClusters)
}

func TestBackfillNodeGPUTimeslicingRecs_DiscoveryErrorReturnedUnchanged(t *testing.T) {
	pool := testutil.SetupTestDB(t)

	orgID := "org-gpu-ts-backfill-discerr"
	seedGPUTimeslicingBackfillOrg(t, pool, orgID, []string{testutil.TestClusterUUID})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	runnerCalled := false
	runner := func(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error {
		runnerCalled = true
		return nil
	}

	beforeFailed := gpuBackfillClusterCounter(t, "failed")

	result, err := backfillNodeGPUTimeslicingRecsWithRun(ctx, pool, orgID, "", runner)
	require.Error(t, err)
	assert.True(t, errors.Is(err, context.Canceled),
		"discovery error must surface unchanged, got: %v", err)
	assert.False(t, runnerCalled, "no cluster may run after a discovery failure")
	assert.Equal(t, 0, result.ClustersAttempted)
	assert.Equal(t, 0, result.ClustersProcessed)
	assert.Empty(t, result.FailedClusters)
	assert.InDelta(t, 0, gpuBackfillClusterCounter(t, "failed")-beforeFailed, 0)
}
