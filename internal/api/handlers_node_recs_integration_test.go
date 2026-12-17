package api_test

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	ros_middleware "github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// seedGPUNodesForTimeslicing seeds multiple containers on the same node with
// underutilized GPU metrics — the baseline scenario for time-slicing recommendations.
func seedGPUNodesForTimeslicing(t *testing.T, pool *pgxpool.Pool, start time.Time, nodeName string) {
	const days = 7 // all fixtures share one window
	t.Helper()
	seedGPUNodesForTimeslicingForOrg(t, pool, testutil.TestOrgID, start, days, nodeName)
}

// seedGPUNodesForTimeslicingForOrg is seedGPUNodesForTimeslicing for an
// explicit org. Digest reads are org-scoped (#512), so tests querying as a
// non-default org must seed under their own org (#541).
func seedGPUNodesForTimeslicingForOrg(t *testing.T, pool *pgxpool.Pool, orgID string, start time.Time, days int, nodeName string) {
	t.Helper()
	containers := []struct {
		ns, wl, cn string
		smAvg      float64
	}{
		{"ml-team", "training-a", "gpu-worker", 0.12},
		{"ml-team", "training-b", "gpu-worker", 0.08},
		{"ml-team", "inference", "gpu-worker", 0.15},
	}
	for _, c := range containers {
		for i := 0; i < days; i++ {
			testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
				OrgID:               orgID,
				IntervalStart:       start.AddDate(0, 0, i),
				ClusterUUID:         testutil.TestClusterUUID,
				Namespace:           c.ns,
				Workload:            c.wl,
				WorkloadType:        "deployment",
				ContainerName:       c.cn,
				GPUModelName:        "NVIDIA T4",
				NodeName:            nodeName,
				FBUsageMinMiB:       500,
				FBUsageMaxMiB:       2000,
				FBUsageAvgMiB:       1200,
				TensorPipeActiveMin: 0.01,
				TensorPipeActiveMax: 0.10,
				TensorPipeActiveAvg: 0.05,
				DRAMActiveMin:       0.02,
				DRAMActiveMax:       0.08,
				DRAMActiveAvg:       0.05,
				SMActiveMin:         c.smAvg - 0.03,
				SMActiveMax:         c.smAvg + 0.05,
				SMActiveAvg:         c.smAvg,
			})
		}
	}
}

func setupNodeRecsEcho() *echo.Echo {
	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.GET("/recommendations/openshift/gpu/timeslicing", api.GetNodeRecommendations)
	v1.GET("/recommendations/openshift/gpu/timeslicing/:node", api.GetNodeGPUTimeslicingDetail)
	return app
}

// --- TS-02: Integration test for node_name persistence ---

func TestUpsertGPUDigests_StoresNodeName(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	start := testutil.RecentStart()

	testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
		OrgID:         testutil.TestOrgID,
		IntervalStart: start,
		ClusterUUID:   testutil.TestClusterUUID,
		Namespace:     "test-ns",
		Workload:      "test-deploy",
		WorkloadType:  "deployment",
		ContainerName: "gpu-container",
		GPUModelName:  "NVIDIA T4",
		NodeName:      "gpu-worker-42",
		FBUsageMinMiB: 100,
		FBUsageMaxMiB: 500,
		FBUsageAvgMiB: 300,
		SMActiveMin:   0.05,
		SMActiveMax:   0.15,
		SMActiveAvg:   0.10,
		DRAMActiveMin: 0.02,
		DRAMActiveMax: 0.08,
		DRAMActiveAvg: 0.05,
	})

	var nodeName string
	err := pool.QueryRow(ctx,
		`SELECT COALESCE(node_name, '') FROM gpu_container_digests
		 WHERE cluster_uuid = $1 AND namespace = 'test-ns' AND container_name = 'gpu-container'`,
		testutil.TestClusterUUID,
	).Scan(&nodeName)
	require.NoError(t, err)
	assert.Equal(t, "gpu-worker-42", nodeName)
}

func TestUpsertGPUDigests_NodeNameEmptyWhenNotProvided(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	start := testutil.RecentStart()

	testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
		OrgID:         testutil.TestOrgID,
		IntervalStart: start,
		ClusterUUID:   testutil.TestClusterUUID,
		Namespace:     "test-ns",
		Workload:      "test-deploy",
		WorkloadType:  "deployment",
		ContainerName: "no-node",
		GPUModelName:  "NVIDIA T4",
		SMActiveAvg:   0.10,
	})

	var nodeName string
	err := pool.QueryRow(ctx,
		`SELECT COALESCE(node_name, '') FROM gpu_container_digests
		 WHERE cluster_uuid = $1 AND container_name = 'no-node'`,
		testutil.TestClusterUUID,
	).Scan(&nodeName)
	require.NoError(t, err)
	assert.Equal(t, "", nodeName)
}

// --- TS-17: Integration test for QueryGPURecommendations node map ---

func TestQueryGPURecommendations_ReturnsNodeMap(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	start := testutil.RecentStart()
	end := start.AddDate(0, 0, 6)

	for i := 0; i < 7; i++ {
		testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
			OrgID:         testutil.TestOrgID,
			IntervalStart: start.AddDate(0, 0, i),
			ClusterUUID:   testutil.TestClusterUUID,
			Namespace:     "ml-ns",
			Workload:      "train",
			WorkloadType:  "deployment",
			ContainerName: "gpu-main",
			GPUModelName:  "NVIDIA T4",
			NodeName:      "gpu-node-7",
			FBUsageMinMiB: 100,
			FBUsageMaxMiB: 500,
			FBUsageAvgMiB: 300,
			SMActiveMin:   0.05,
			SMActiveMax:   0.15,
			SMActiveAvg:   0.10,
			DRAMActiveMin: 0.02,
			DRAMActiveMax: 0.08,
			DRAMActiveAvg: 0.05,
		})
	}

	ctx := context.Background()
	terms := engine.DefaultTerms()
	recs, nodeMap, nodeLastSeen, err := engine.QueryGPURecommendations(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, terms, nil)
	require.NoError(t, err)
	require.NotNil(t, recs)
	require.NotNil(t, nodeMap)
	require.NotNil(t, nodeLastSeen)

	assert.Equal(t, "gpu-node-7", nodeMap[engine.GPUContainerKey{Namespace: "ml-ns", Workload: "train", ContainerName: "gpu-main"}])

	ls, ok := nodeLastSeen["gpu-node-7"]
	assert.True(t, ok, "nodeLastSeen should contain the node")
	assert.False(t, ls.IsZero())
	expectedLast := start.AddDate(0, 0, 6)
	assert.True(t, ls.Equal(expectedLast) || ls.After(expectedLast.AddDate(0, 0, -1)),
		"nodeLastSeen should be around the last seeded date")
}

func TestQueryGPURecommendations_NodeLastSeenTracksMax(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	start := testutil.RecentStart()
	end := start.AddDate(0, 0, 6)

	// Two containers on the same node with different last-seen dates
	for i := 0; i < 3; i++ {
		testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
			OrgID:         testutil.TestOrgID,
			IntervalStart: start.AddDate(0, 0, i),
			ClusterUUID:   testutil.TestClusterUUID,
			Namespace:     "ns", Workload: "wl1", WorkloadType: "deployment",
			ContainerName: "c1", GPUModelName: "T4", NodeName: "shared-node",
			SMActiveAvg: 0.10, DRAMActiveAvg: 0.05,
		})
	}
	for i := 0; i < 7; i++ {
		testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
			OrgID:         testutil.TestOrgID,
			IntervalStart: start.AddDate(0, 0, i),
			ClusterUUID:   testutil.TestClusterUUID,
			Namespace:     "ns", Workload: "wl2", WorkloadType: "deployment",
			ContainerName: "c2", GPUModelName: "T4", NodeName: "shared-node",
			SMActiveAvg: 0.10, DRAMActiveAvg: 0.05,
		})
	}

	ctx := context.Background()
	terms := engine.DefaultTerms()
	_, _, nodeLastSeen, err := engine.QueryGPURecommendations(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, terms, nil)
	require.NoError(t, err)

	ls := nodeLastSeen["shared-node"]
	latestDate := start.AddDate(0, 0, 6)
	assert.True(t, ls.Equal(latestDate) || ls.After(latestDate.AddDate(0, 0, -1)),
		"nodeLastSeen should track the max across all containers on that node")
}

// --- TS-19: Integration test for empty node recommendations ---

func TestGetNodeRecommendations_Empty(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'empty-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNodeRecsEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var response model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	assert.Equal(t, 0, response.Meta.Count)
	assert.Empty(t, response.Data)
}

func TestGetNodeRecommendations_Unauthorized(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	app := setupNodeRecsEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing", nil)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

// --- TS-20: Integration test with seeded GPU data ---

func TestGetNodeRecommendations_WithData(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'gpu-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	seedGPUNodesForTimeslicing(t, pool, start, "gpu-t4-worker-1")

	app := setupNodeRecsEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var response model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.NotEmpty(t, response.Data, "expected node recommendations in response data")
	require.Greater(t, response.Meta.Count, 0, "should have at least one node recommendation")

	nodeRec := response.Data[0]
	assert.Equal(t, "gpu-t4-worker-1", nodeRec.NodeName)
	assert.Equal(t, "gpu_time_slicing", nodeRec.RecommendationType)
	assert.Contains(t, nodeRec.GPUModel, "T4")
	assert.GreaterOrEqual(t, nodeRec.RecommendedReplicas, 2)
	assert.LessOrEqual(t, nodeRec.RecommendedReplicas, 8)
	assert.Greater(t, nodeRec.Confidence, float32(0))
	assert.NotEmpty(t, nodeRec.CandidateContainers)
	assert.Contains(t, nodeRec.NotificationCodes, engine.NotifGPUTimeSharingCandidate)
}

func TestGetNodeRecommendations_FormatCSV(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'gpu-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	seedGPUNodesForTimeslicing(t, pool, start, "gpu-t4-worker-csv")

	app := setupNodeRecsEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?format=csv&limit=100", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Header().Get("Content-Type"), "text/csv")

	reader := csv.NewReader(strings.NewReader(rec.Body.String()))
	rows, err := reader.ReadAll()
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(rows), 2)
	header := rows[0]
	assert.Contains(t, header, "cluster_uuid")
	assert.Contains(t, header, "node_name")
}

func TestGetNodeRecommendations_OrgIsolation(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	orgA := "orgAAAA1111"
	orgB := "orgBBBB2222"
	clusterA := "aaaa1111-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	clusterB := "bbbb2222-bbbb-bbbb-bbbb-bbbbbbbbbbbb"

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (100, $1), (200, $2) ON CONFLICT DO NOTHING`, orgA, orgB)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (100, $1, 'cluster-a', 'src-a', now()), (200, $2, 'cluster-b', 'src-b', now()) ON CONFLICT DO NOTHING`, clusterA, clusterB)
	require.NoError(t, err)

	start := testutil.RecentStart()
	// Seed GPU data for cluster A
	for i := 0; i < 7; i++ {
		for _, c := range []string{"c1", "c2", "c3"} {
			testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
				OrgID:         orgA,
				IntervalStart: start.AddDate(0, 0, i), ClusterUUID: clusterA,
				Namespace: "ns-a", Workload: "wl-" + c, WorkloadType: "deployment",
				ContainerName: c, GPUModelName: "T4", NodeName: "node-a",
				SMActiveAvg: 0.10, DRAMActiveAvg: 0.05,
				FBUsageMaxMiB: 2000, FBUsageAvgMiB: 1000,
			})
		}
	}

	app := setupNodeRecsEcho()

	t.Run("orgA sees its cluster data", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing", nil)
		req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgA))
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)

		var resp model.NodeRecommendationListResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Greater(t, resp.Meta.Count, 0)
		for _, r := range resp.Data {
			assert.Equal(t, clusterA, r.ClusterUUID)
		}
	})

	t.Run("orgB sees nothing", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing", nil)
		req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgB))
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)

		var resp model.NodeRecommendationListResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		assert.Equal(t, 0, resp.Meta.Count)
	})
}

// --- TS-21: Integration test for API filters ---

func TestGetNodeRecommendations_FilterByNodeName(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'filter-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	seedGPUNodesForTimeslicing(t, pool, start, "target-node")

	// Seed a second node's containers on the same cluster
	for i := 0; i < 7; i++ {
		for _, c := range []string{"cx", "cy", "cz"} {
			testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
				OrgID:         testutil.TestOrgID,
				IntervalStart: start.AddDate(0, 0, i), ClusterUUID: testutil.TestClusterUUID,
				Namespace: "other-ns", Workload: "wl-" + c, WorkloadType: "deployment",
				ContainerName: c, GPUModelName: "NVIDIA T4", NodeName: "other-node",
				SMActiveAvg: 0.10, DRAMActiveAvg: 0.05,
				FBUsageMaxMiB: 2000, FBUsageAvgMiB: 1000,
			})
		}
	}

	app := setupNodeRecsEcho()

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?filter%5Bnode%5D=target-node", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var response model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Greater(t, response.Meta.Count, 0)
	for _, r := range response.Data {
		assert.Equal(t, "target-node", r.NodeName)
	}
}

func TestGetNodeRecommendations_FilterByGPUModel(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'model-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	// Seed T4 containers
	seedGPUNodesForTimeslicing(t, pool, start, "multi-gpu-node")

	// Seed L4 containers on same node (different GPU model)
	for i := 0; i < 7; i++ {
		for _, c := range []string{"la", "lb", "lc"} {
			testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
				OrgID:         testutil.TestOrgID,
				IntervalStart: start.AddDate(0, 0, i), ClusterUUID: testutil.TestClusterUUID,
				Namespace: "l4-ns", Workload: "wl-" + c, WorkloadType: "deployment",
				ContainerName: c, GPUModelName: "NVIDIA L4", NodeName: "multi-gpu-node",
				SMActiveAvg: 0.10, DRAMActiveAvg: 0.05,
				FBUsageMaxMiB: 2000, FBUsageAvgMiB: 1000,
			})
		}
	}

	app := setupNodeRecsEcho()

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?filter%5Bgpu_model%5D=L4", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var response model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Greater(t, response.Meta.Count, 0)
	for _, r := range response.Data {
		assert.Contains(t, r.GPUModel, "L4")
	}
}

func TestGetNodeRecommendations_FilterByCluster(t *testing.T) {
	pool := testutil.SetupTestDB(t)

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	cluster1, cluster2 := seedTwoClustersWithGPUData(t, pool)
	app := setupNodeRecsEcho()

	reqAll := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing", nil)
	reqAll.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	recAll := httptest.NewRecorder()
	app.ServeHTTP(recAll, reqAll)
	require.Equal(t, http.StatusOK, recAll.Code)

	var allResp model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(recAll.Body.Bytes(), &allResp))
	require.Greater(t, allResp.Meta.Count, 0, "expected time-slicing recs across seeded clusters")

	clustersSeen := map[string]bool{}
	for _, r := range allResp.Data {
		clustersSeen[r.ClusterUUID] = true
	}
	require.True(t, clustersSeen[cluster1] || clustersSeen[cluster2],
		"unfiltered response should include seeded cluster data")

	reqFiltered := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?filter%5Bcluster%5D="+cluster1, nil)
	reqFiltered.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	recFiltered := httptest.NewRecorder()
	app.ServeHTTP(recFiltered, reqFiltered)
	require.Equal(t, http.StatusOK, recFiltered.Code)

	var filteredResp model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(recFiltered.Body.Bytes(), &filteredResp))
	require.Greater(t, filteredResp.Meta.Count, 0)
	for _, r := range filteredResp.Data {
		assert.Equal(t, cluster1, r.ClusterUUID)
	}

	reqUnknown := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?cluster_uuid=00000000-0000-0000-0000-000000000099", nil)
	reqUnknown.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	recUnknown := httptest.NewRecorder()
	app.ServeHTTP(recUnknown, reqUnknown)
	require.Equal(t, http.StatusOK, recUnknown.Code)

	var unknownResp model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(recUnknown.Body.Bytes(), &unknownResp))
	assert.Equal(t, 0, unknownResp.Meta.Count)
	assert.Empty(t, unknownResp.Data)
}

// --- RBAC integration tests for GPU time-slicing (/gpu/timeslicing) endpoint ---

// setupNodeRecsEchoWithRBAC creates an Echo app with the Identity middleware
// and a custom middleware that injects the given RBAC permissions. RBAC is
// enabled for the duration of the test.
func setupNodeRecsEchoWithRBAC(t *testing.T, perms map[string][]string) *echo.Echo {
	t.Helper()
	cfg := config.GetConfig()
	orig := cfg.RBACEnabled
	cfg.RBACEnabled = true
	t.Cleanup(func() { cfg.RBACEnabled = orig })

	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("user.permissions", perms)
			return next(c)
		}
	})
	v1.GET("/recommendations/openshift/gpu/timeslicing", api.GetNodeRecommendations)
	v1.GET("/recommendations/openshift/gpu/timeslicing/:node", api.GetNodeGPUTimeslicingDetail)
	return app
}

// seedTwoClustersWithGPUData creates two clusters in the same org, each with
// GPU containers on a distinct node, and returns both cluster UUIDs.
func seedTwoClustersWithGPUData(t *testing.T, pool *pgxpool.Pool) (cluster1, cluster2 string) {
	t.Helper()
	ctx := context.Background()
	cluster1 = "c1111111-1111-1111-1111-111111111111"
	cluster2 = "c2222222-2222-2222-2222-222222222222"

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx,
		`INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		 VALUES (1, $1, 'rbac-gpu-cluster-1', 'src-r1', now()),
		        (1, $2, 'rbac-gpu-cluster-2', 'src-r2', now())
		 ON CONFLICT DO NOTHING`, cluster1, cluster2)
	require.NoError(t, err)

	start := testutil.RecentStart()
	for _, cl := range []struct {
		uuid, node string
	}{
		{cluster1, "gpu-node-c1"},
		{cluster2, "gpu-node-c2"},
	} {
		for i := 0; i < 7; i++ {
			for _, c := range []string{"a", "b", "c"} {
				testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
					OrgID:         testutil.TestOrgID,
					IntervalStart: start.AddDate(0, 0, i), ClusterUUID: cl.uuid,
					Namespace: "ml-ns", Workload: "wl-" + c, WorkloadType: "deployment",
					ContainerName: c, GPUModelName: "NVIDIA T4", NodeName: cl.node,
					SMActiveAvg: 0.10, DRAMActiveAvg: 0.05,
					FBUsageMaxMiB: 2000, FBUsageAvgMiB: 1000,
				})
			}
		}
	}
	return cluster1, cluster2
}

func TestGetNodeRecommendations_RBAC_FiltersByCluster(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	cluster1, _ := seedTwoClustersWithGPUData(t, pool)

	app := setupNodeRecsEchoWithRBAC(t, map[string][]string{
		"openshift.cluster": {cluster1},
		"openshift.node":    {"*"},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Greater(t, resp.Meta.Count, 0, "should have results for permitted cluster")
	for _, r := range resp.Data {
		assert.Equal(t, cluster1, r.ClusterUUID,
			"RBAC cluster filter should restrict to cluster1 only")
	}
}

func TestGetNodeRecommendations_RBAC_FiltersByNode(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)

	clusterUUID := "c3333333-3333-3333-3333-333333333333"
	_, err = pool.Exec(ctx,
		`INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		 VALUES (1, $1, 'rbac-node-cluster', 'src-rn', now()) ON CONFLICT DO NOTHING`, clusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	for _, nd := range []struct{ node string }{{"allowed-node"}, {"denied-node"}} {
		for i := 0; i < 7; i++ {
			for _, c := range []string{"x", "y", "z"} {
				testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
					OrgID:         testutil.TestOrgID,
					IntervalStart: start.AddDate(0, 0, i), ClusterUUID: clusterUUID,
					Namespace: "ns-" + nd.node, Workload: "wl-" + c, WorkloadType: "deployment",
					ContainerName: c, GPUModelName: "NVIDIA T4", NodeName: nd.node,
					SMActiveAvg: 0.10, DRAMActiveAvg: 0.05,
					FBUsageMaxMiB: 2000, FBUsageAvgMiB: 1000,
				})
			}
		}
	}

	app := setupNodeRecsEchoWithRBAC(t, map[string][]string{
		"openshift.cluster": {"*"},
		"openshift.node":    {"allowed-node"},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Greater(t, resp.Meta.Count, 0, "should have results for allowed node")
	for _, r := range resp.Data {
		assert.Equal(t, "allowed-node", r.NodeName,
			"RBAC node filter should restrict to allowed-node only")
	}
}

func TestGetNodeRecommendations_RBAC_ClusterAndNodeCombined(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	cluster1, _ := seedTwoClustersWithGPUData(t, pool)

	// #1053: the cluster grant and the node grant name different clusters, so
	// the intersection is empty. Cluster-only filtering returns cluster1's node
	// and OR semantics returns cluster2's, so only an AND yields nothing — the
	// previous fixture granted a node on the allowed cluster, where all three
	// readings agree.
	app := setupNodeRecsEchoWithRBAC(t, map[string][]string{
		"openshift.cluster": {cluster1},
		"openshift.node":    {"gpu-node-c2"},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, 0, resp.Meta.Count,
		"cluster1 grant and gpu-node-c2 grant must intersect to empty")
	require.Empty(t, resp.Data)

	// The positive half: a node grant on the allowed cluster still returns its
	// row, so the empty result above is the intersection and not an
	// over-restrictive filter.
	appAllowed := setupNodeRecsEchoWithRBAC(t, map[string][]string{
		"openshift.cluster": {cluster1},
		"openshift.node":    {"gpu-node-c1"},
	})
	reqAllowed := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing", nil)
	reqAllowed.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	recAllowed := httptest.NewRecorder()
	appAllowed.ServeHTTP(recAllowed, reqAllowed)
	require.Equal(t, http.StatusOK, recAllowed.Code)

	var respAllowed model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(recAllowed.Body.Bytes(), &respAllowed))
	require.Greater(t, respAllowed.Meta.Count, 0)
	for _, r := range respAllowed.Data {
		assert.Equal(t, cluster1, r.ClusterUUID)
		assert.Equal(t, "gpu-node-c1", r.NodeName)
	}
}

func TestGetNodeRecommendations_RBAC_GlobalWildcard(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	cluster1, cluster2 := seedTwoClustersWithGPUData(t, pool)

	app := setupNodeRecsEchoWithRBAC(t, map[string][]string{
		"*": {},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	// Two nodes x {short,medium,long} = 6 term-level rows (both engines nest
	// inside each row). A wildcard narrowed to one cluster still clears a `> 1`
	// comparison, so pin the count and the exact cluster set instead (#1061).
	require.Equal(t, 6, resp.Meta.Count, "global wildcard should see both clusters' recommendations")

	clusters := map[string]bool{}
	for _, r := range resp.Data {
		clusters[r.ClusterUUID] = true
	}
	require.Len(t, clusters, 2, "global wildcard should include both clusters")
	assert.True(t, clusters[cluster1], "global wildcard should include cluster 1")
	assert.True(t, clusters[cluster2], "global wildcard should include cluster 2")
}

// --- Pagination integration tests ---

func TestGetNodeRecommendations_PaginationMeta(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'pag-cluster', 'src-p1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	seedGPUNodesForTimeslicing(t, pool, start, "pag-node-1")

	app := setupNodeRecsEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?limit=5&offset=0", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, 5, resp.Meta.Limit)
	assert.Equal(t, 0, resp.Meta.Offset)
	assert.NotEmpty(t, resp.Links.First)
}

func TestGetNodeRecommendations_LimitOnePerRecommendation(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'limit-one-cluster', 'src-l1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	seedGPUNodesForTimeslicing(t, pool, start, "gpu-ts-node-1")

	app := setupNodeRecsEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?limit=1", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Greater(t, resp.Meta.Count, 1, "fixture should expand one triple into multiple term recommendations")
	assert.Len(t, resp.Data, 1)
	assert.True(t, resp.Meta.HasNext)
}

func TestGetNodeRecommendations_OrderByConfidence_PersistedTable(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	orgID := "org-gpu-ts-order-confidence"
	clusterUUID := testutil.TestClusterUUID
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (9401, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (9401, $1, 'confidence-order-cluster', 'src-oc', now()) ON CONFLICT DO NOTHING`, clusterUUID)
	require.NoError(t, err)

	// Three distinct confidences: asc and desc must be exact mirrors. Values are
	// exact in binary32 so the decoded float32s compare without a delta.
	rows := []struct {
		node string
		conf float32
	}{
		{"confidence-node-low", 0.25},
		{"confidence-node-mid", 0.5},
		{"confidence-node-high", 0.75},
	}
	for i, row := range rows {
		_, err = pool.Exec(ctx, `
			INSERT INTO node_gpu_timeslicing_recommendations (
				org_id, cluster_uuid, node_name, gpu_model, term,
				recommended_replicas, confidence, confidence_level
			) VALUES ($1, $2::uuid, $3, 'NVIDIA T4', 'medium', $4, $5, $5)`,
			orgID, clusterUUID, row.node, i+1, row.conf)
		require.NoError(t, err)
	}

	app := setupNodeRecsEcho()
	get := func(orderHow string) []model.NodeGPURecommendation {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet,
			"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?order_by=confidence&order_how="+orderHow, nil)
		req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		var resp model.NodeRecommendationListResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		return resp.Data
	}
	confidences := func(recs []model.NodeGPURecommendation) []float32 {
		out := make([]float32, 0, len(recs))
		for _, r := range recs {
			out = append(out, r.Confidence)
		}
		return out
	}

	asc := get("asc")
	require.Len(t, asc, 3)
	assert.Equal(t, []float32{0.25, 0.5, 0.75}, confidences(asc),
		"order_how=asc must sort by the persisted confidence column, lowest first")

	desc := get("desc")
	require.Len(t, desc, 3)
	assert.Equal(t, []float32{0.75, 0.5, 0.25}, confidences(desc),
		"order_how=desc must reverse that order; identical sequences mean order_by was ignored")
}

func TestGetNodeRecommendations_InvalidOrderBy(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	app := setupNodeRecsEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?order_by%5Binvalid_field%5D=asc", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestGetNodeRecommendations_OffsetBeyondResults(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'off-cluster', 'src-off', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	seedGPUNodesForTimeslicing(t, pool, start, "off-node-1")

	app := setupNodeRecsEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?offset=1000", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Greater(t, resp.Meta.Count, 0, "count should reflect total, not paged data")
	assert.Empty(t, resp.Data, "data should be empty when offset exceeds total")
}

func setupNativeRecommendationRoutesEcho() *echo.Echo {
	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.GET("/recommendations/openshift/gpu/timeslicing", api.GetNodeRecommendations)
	v1.GET("/recommendations/openshift/gpu/timeslicing/history", api.GetNodeGPUTimeslicingRecommendationHistory)
	v1.GET("/recommendations/openshift/gpu/timeslicing/:node", api.GetNodeGPUTimeslicingDetail)
	v1.GET("/recommendations/openshift/gpu/mig", api.GetGPUMIGRecommendations)
	v1.GET("/recommendations/openshift/nodes", api.GetNodeUtilizationRecs)
	v1.GET("/recommendations/openshift/nodes/utilization", api.GetNodeUtilizationRecsLegacyPath)
	v1.GET("/recommendations/openshift/nodes/:node", api.GetNodeUtilizationDetail)
	v1.GET("/recommendations/openshift/machinesets", api.GetMachineSetRecommendations)
	return app
}

func TestRecommendationRoutes_Unauthorized(t *testing.T) {
	paths := []string{
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing",
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing/gpu-worker-1",
		"/api/cost-management/v1/recommendations/openshift/gpu/mig",
		"/api/cost-management/v1/recommendations/openshift/nodes",
		"/api/cost-management/v1/recommendations/openshift/nodes/utilization",
		"/api/cost-management/v1/recommendations/openshift/nodes/worker-1",
		"/api/cost-management/v1/recommendations/openshift/machinesets",
	}
	for _, p := range paths {
		t.Run(p, func(t *testing.T) {
			app := setupNativeRecommendationRoutesEcho()
			req := httptest.NewRequest(http.MethodGet, p, nil)
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusUnauthorized, rec.Code)
		})
	}
}

func TestGetNodeUtilization_CanonicalPath_ReturnsCPURecommendationType(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'n-cluster', 'src-nu', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES ($1, $2::uuid, 'worker-1', 'medium', 'cost',
			0.1, 0.2, 0.15, 0.25, 1.1, 'underutilized', NULL, 5, 0, '{}')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/nodes", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.Data)
	assert.Equal(t, "cpu_memory_utilization", resp.Data[0].RecommendationType)
	require.NotNil(t, resp.Data[0].RecommendationTerms["medium_term"].RecommendationEngines)
	require.NotNil(t, resp.Data[0].RecommendationTerms["medium_term"].RecommendationEngines.Cost)
	assert.Empty(t, rec.Header().Get("Deprecation"))
}

func TestGetNodeUtilization_DeprecatedAlias_WarningAndDeprecationHeader(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'n-cluster-d', 'src-nud', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES ($1, $2::uuid, 'worker-dep', 'medium', 'cost',
			0.05, 0.1, 0.1, 0.15, 1.0, 'optimized', NULL, 2, 0, '{}')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/nodes/utilization", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "true", rec.Header().Get("Deprecation"))
	assert.Contains(t, rec.Header().Get("Link"), "/recommendations/openshift/nodes")

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.Warnings)
	assert.Contains(t, resp.Warnings[0], "deprecated")
	require.NotEmpty(t, resp.Data)
	assert.Equal(t, "cpu_memory_utilization", resp.Data[0].RecommendationType)
}

func TestGetNodeUtilization_NestedBothEngines_SingleNode(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'n-cluster-2', 'src-nu2', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category,
			stranded_resource, pod_count, trend_slope, notification_codes,
			recommended_cpu_cores, recommended_memory_gib, node_count_reduction,
			estimated_savings_cents
		) VALUES
			($1, $2::uuid, 'worker-2', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.1, 'underutilized', NULL, 5, 0, '{}', 4, 16, 1, 45000),
			($1, $2::uuid, 'worker-2', 'medium', 'performance',
			 0.1, 0.2, 0.15, 0.25, 1.1, 'underutilized', NULL, 5, 0, '{}', 7, 28, 0, 12000)`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/nodes", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)

	medium := resp.Data[0].RecommendationTerms["medium_term"]
	require.NotNil(t, medium.RecommendationEngines)
	require.NotNil(t, medium.RecommendationEngines.Cost)
	require.NotNil(t, medium.RecommendationEngines.Performance)
	require.NotNil(t, medium.RecommendationEngines.Cost.EstimatedMonthlySavings)
	assert.Equal(t, "450.00", medium.RecommendationEngines.Cost.EstimatedMonthlySavings.Value)
	require.NotNil(t, medium.RecommendationEngines.Performance.EstimatedMonthlySavings)
	assert.Equal(t, "120.00", medium.RecommendationEngines.Performance.EstimatedMonthlySavings.Value)
	assert.GreaterOrEqual(t, medium.RecommendationEngines.Cost.NodeCountReduction, 0)
	assert.Equal(t, 1, medium.RecommendationEngines.Cost.NodeCountReduction)
}

func TestGetNodeList_SortBySavings(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'savings-sort-cluster', 'src-ss', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes,
			recommended_cpu_cores, recommended_memory_gib, node_count_reduction,
			estimated_savings_cents
		) VALUES
			($1, $2::uuid, 'alpha-node', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}', 4, 16, 1, 10000),
			($1, $2::uuid, 'zulu-node', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}', 4, 16, 1, 90000)`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?order_by=estimated_monthly_savings&order_how=desc&limit=20", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.GreaterOrEqual(t, len(resp.Data), 2)

	firstSavings := nodeUtilEngineSavingsValue(t, resp.Data[0])
	secondSavings := nodeUtilEngineSavingsValue(t, resp.Data[1])
	assert.GreaterOrEqual(t, firstSavings, secondSavings)
	assert.Equal(t, "zulu-node", resp.Data[0].Node)
	assert.Equal(t, "alpha-node", resp.Data[1].Node)
}

func nodeUtilEngineSavingsValue(t *testing.T, rec model.NodeUtilizationRec) float64 {
	t.Helper()
	medium, ok := rec.RecommendationTerms["medium_term"]
	require.True(t, ok)
	require.NotNil(t, medium.RecommendationEngines)
	require.NotNil(t, medium.RecommendationEngines.Cost)
	require.NotNil(t, medium.RecommendationEngines.Cost.EstimatedMonthlySavings)
	v, err := strconv.ParseFloat(medium.RecommendationEngines.Cost.EstimatedMonthlySavings.Value, 64)
	require.NoError(t, err)
	return v
}

func TestGetNodeUtilization_FilterEngine(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'n-engine-filter', 'src-nef', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category,
			stranded_resource, pod_count, trend_slope, notification_codes,
			recommended_cpu_cores, recommended_memory_gib, node_count_reduction,
			estimated_savings_cents
		) VALUES
			($1, $2::uuid, 'worker-filter', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.1, 'underutilized', NULL, 5, 0, '{}', 4, 16, 1, 45000),
			($1, $2::uuid, 'worker-filter', 'medium', 'performance',
			 0.1, 0.2, 0.15, 0.25, 1.1, 'underutilized', NULL, 5, 0, '{}', 7, 28, 0, 12000)`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()

	for _, tc := range []struct {
		name       string
		query      string
		wantEngine string
		wantCPU    float64
	}{
		{"filter engine cost", "?filter%5Bengine%5D=cost&limit=10", "cost", 4},
		{"filter engine performance", "?filter%5Bengine%5D=performance&limit=10", "performance", 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/nodes"+tc.query, nil)
			req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			var resp model.NodeUtilizationListResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			require.NotEmpty(t, resp.Data)

			medium := resp.Data[0].RecommendationTerms["medium_term"]
			require.NotNil(t, medium.RecommendationEngines)
			if tc.wantEngine == "cost" {
				require.NotNil(t, medium.RecommendationEngines.Cost)
				assert.Nil(t, medium.RecommendationEngines.Performance)
				assert.InDelta(t, tc.wantCPU, float64(medium.RecommendationEngines.Cost.RecommendedCPUCores), 0.001)
			} else {
				require.NotNil(t, medium.RecommendationEngines.Performance)
				assert.Nil(t, medium.RecommendationEngines.Cost)
				assert.InDelta(t, tc.wantCPU, float64(medium.RecommendationEngines.Performance.RecommendedCPUCores), 0.001)
			}
		})
	}
}

func TestGetNodeUtilization_FilterCategoryIdle(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'idle-filter-cluster', 'src-idf', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES
			($1, $2::uuid, 'zombie-worker', 'medium', 'cost',
			 0.01, 0.02, 0.01, 0.02, 1.0, 'idle', 'zombie', NULL, 2, 0, '{15}'),
			($1, $2::uuid, 'active-worker', 'medium', 'cost',
			 0.5, 0.6, 0.5, 0.6, 1.0, 'optimized', 'active', NULL, 20, 0, '{}')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?filter[category]=idle", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "zombie-worker", resp.Data[0].Node)
	assert.Equal(t, "idle", resp.Data[0].Classification.Category)

	medium := resp.Data[0].RecommendationTerms["medium_term"]
	require.NotNil(t, medium.RecommendationEngines)
	require.NotNil(t, medium.RecommendationEngines.Cost)
	notif, ok := medium.RecommendationEngines.Cost.Notifications["15"]
	require.True(t, ok, "idle/zombie nodes should emit notification code 15")
	assert.Contains(t, notif.Message, "idle")
	assert.NotContains(t, notif.Message, "MachineAutoscaler")
}

func TestGetNodeList_FilterCategory_CommaSeparated(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'idle-comma-filter-cluster', 'src-idf2', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES
			($1, $2::uuid, 'idle-worker', 'medium', 'cost',
			 0.01, 0.02, 0.01, 0.02, 1.0, 'idle', 'zombie', NULL, 2, 0, '{15}'),
			($1, $2::uuid, 'optimized-worker', 'medium', 'cost',
			 0.5, 0.6, 0.5, 0.6, 1.0, 'optimized', 'active', NULL, 20, 0, '{}'),
			($1, $2::uuid, 'overcommitted-worker', 'medium', 'cost',
			 0.5, 0.6, 0.5, 0.6, 2.0, 'overcommitted', 'active', NULL, 20, 0, '{}')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?filter[category]=idle,overcommitted", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 2)
	allowed := map[string]struct{}{"idle": {}, "overcommitted": {}}
	for _, item := range resp.Data {
		_, ok := allowed[item.Classification.Category]
		assert.True(t, ok, "category %q not in {idle, overcommitted}", item.Classification.Category)
	}
}

func TestGetNodeUtilization_PaginationAndSort(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'pagination-cluster', 'src-pag', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes,
			recommended_cpu_cores, recommended_memory_gib, node_count_reduction,
			estimated_savings_cents
		) VALUES
			($1, $2::uuid, 'alpha-node', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}', 4, 16, 1, 10000),
			($1, $2::uuid, 'zulu-node', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}', 4, 16, 1, 90000)`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?limit=1&offset=0&order_by=node&order_how=asc", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "alpha-node", resp.Data[0].Node)
	require.NotNil(t, resp.Meta)
	assert.Equal(t, 2, resp.Meta.Count)
	assert.NotEmpty(t, resp.Links.Next)
}

func TestGetNodeUtilization_InstanceTypeInResponse(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'instance-type-cluster', 'src-it', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes,
			recommended_cpu_cores, recommended_memory_gib, node_count_reduction,
			estimated_savings_cents, instance_type
		) VALUES
			($1, $2::uuid, 'worker-m5', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.1, 'underutilized', 'active', NULL, 5, 0, '{}', 4, 16, 1, 45000, 'm5.xlarge')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/nodes", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.Data)
	assert.Equal(t, "m5.xlarge", resp.Data[0].InstanceType)
}

func setupNodeUtilizationEchoWithRBAC(t *testing.T, perms map[string][]string) *echo.Echo {
	t.Helper()
	cfg := config.GetConfig()
	orig := cfg.RBACEnabled
	cfg.RBACEnabled = true
	t.Cleanup(func() { cfg.RBACEnabled = orig })

	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("user.permissions", perms)
			return next(c)
		}
	})
	v1.GET("/recommendations/openshift/nodes", api.GetNodeUtilizationRecs)
	v1.GET("/recommendations/openshift/nodes/:node", api.GetNodeUtilizationDetail)
	return app
}

// setupNodeUtilizationEchoWithPlatformRBAC wires Identity + platform Rbac middleware
// against a test RBAC server (used to assert HTTP 403 before the node list handler).
func setupNodeUtilizationEchoWithPlatformRBAC(t *testing.T, rbacServer *httptest.Server) *echo.Echo {
	t.Helper()
	cfg := config.GetConfig()
	origEnabled := cfg.RBACEnabled
	origHost := cfg.RBACHost
	origPort := cfg.RBACPort
	origProtocol := cfg.RBACProtocol
	cfg.RBACEnabled = true
	addr := rbacServer.Listener.Addr().(*net.TCPAddr)
	cfg.RBACProtocol = "http"
	cfg.RBACHost = addr.IP.String()
	cfg.RBACPort = fmt.Sprintf("%d", addr.Port)
	t.Cleanup(func() {
		cfg.RBACEnabled = origEnabled
		cfg.RBACHost = origHost
		cfg.RBACPort = origPort
		cfg.RBACProtocol = origProtocol
	})

	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.Use(ros_middleware.Rbac)
	v1.GET("/recommendations/openshift/nodes", api.GetNodeUtilizationRecs)
	return app
}

// TestGetNodeList_RBAC_NoPermissions_Returns403 verifies callers with zero ROS
// permissions receive 403 from Rbac middleware (not an empty list from the handler).
func TestGetNodeList_RBAC_NoPermissions_Returns403(t *testing.T) {
	rbacSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(rbacSrv.Close)

	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	app := setupNodeUtilizationEchoWithPlatformRBAC(t, rbacSrv)
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/nodes", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
}

func TestGetNodeUtilization_RBAC_FiltersByNode(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'rbac-node-util-cluster', 'src-rnu', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES
			($1, $2::uuid, 'allowed-node', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}'),
			($1, $2::uuid, 'denied-node', 'medium', 'cost',
			 0.2, 0.3, 0.25, 0.35, 1.0, 'underutilized', 'active', NULL, 8, 0, '{}')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNodeUtilizationEchoWithRBAC(t, map[string][]string{
		"openshift.cluster": {"*"},
		"openshift.node":    {"allowed-node"},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/nodes", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "allowed-node", resp.Data[0].Node)
}

func TestGetNodeUtilization_CSVExport(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'csv-cluster', 'src-csv', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes,
			recommended_cpu_cores, recommended_memory_gib, estimated_savings_cents,
			instance_type, machineset_name
		) VALUES
			($1, $2::uuid, 'csv-worker', 'medium', 'cost',
			 0.1, 0.42, 0.15, 0.51, 1.1, 'stranded_cpu', 'active', 'cpu', 5, 0, '{}', 4, 16, 12500, 'm5.large', 'worker-ms'),
			($1, $2::uuid, 'other-worker', 'medium', 'cost',
			 0.5, 0.6, 0.5, 0.6, 1.0, 'optimized', 'active', NULL, 20, 0, '{}', 8, 32, 50000, 'm5.2xlarge', 'other-ms')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?format=csv&filter[category]=stranded_cpu", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Header().Get("Content-Type"), "text/csv")
	assert.Contains(t, rec.Header().Get("Content-Disposition"), ".csv")

	body := rec.Body.String()
	lines := strings.Split(strings.TrimSpace(body), "\n")
	require.GreaterOrEqual(t, len(lines), 2, "expected header and at least one data row")
	assert.Contains(t, lines[0], "node")
	assert.Contains(t, lines[0], "estimated_monthly_savings")
	assert.Contains(t, body, "csv-worker")
	assert.NotContains(t, body, "other-worker")
}

func TestGetNodeUtilization_FilterCategoryStrandedCPU(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'stranded-filter-cluster', 'src-sf', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES
			($1, $2::uuid, 'stranded-cpu', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.0, 'stranded_cpu', 'active', 'cpu', 5, 0, '{}'),
			($1, $2::uuid, 'no-stranded', 'medium', 'cost',
			 0.5, 0.6, 0.5, 0.6, 1.0, 'optimized', 'active', NULL, 20, 0, '{}')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?filter[category]=stranded_cpu", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "stranded-cpu", resp.Data[0].Node)
	assert.Equal(t, "stranded_cpu", resp.Data[0].Classification.Category)
}

func TestGetNodeUtilization_FilterInstanceType(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'instance-filter-cluster', 'src-if', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes, instance_type
		) VALUES
			($1, $2::uuid, 'm5-node', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}', 'm5.xlarge'),
			($1, $2::uuid, 'r5-node', 'medium', 'cost',
			 0.5, 0.6, 0.5, 0.6, 1.0, 'optimized', 'active', NULL, 20, 0, '{}', 'r5.xlarge')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?filter[instance_type]=m5.xlarge", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "m5-node", resp.Data[0].Node)
	assert.Equal(t, "m5.xlarge", resp.Data[0].InstanceType)
}

func TestGetNodeUtilization_FilterMachinesetName(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'ms-filter-cluster', 'src-msf', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes, machineset_name
		) VALUES
			($1, $2::uuid, 'ms-a-node', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}', 'worker-a'),
			($1, $2::uuid, 'ms-b-node', 'medium', 'cost',
			 0.5, 0.6, 0.5, 0.6, 1.0, 'optimized', 'active', NULL, 20, 0, '{}', 'worker-b')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?filter[machineset_name]=worker-a", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "ms-a-node", resp.Data[0].Node)
}

func TestGetNodeUtilizationDetail_Returns200WithNestedTerms(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'detail-cluster', 'src-nd', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, pod_capacity, trend_slope, notification_codes,
			instance_type, machineset_name, suggested_instance_type, instance_type_reason
		) VALUES
			($1, $2::uuid, 'worker-detail', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', 'cpu', 85, 110, 0, '{12}',
			 'm5.xlarge', 'worker-us-east-1a', 'c5.xlarge', 'CPU-stranded node; c5.xlarge in same cluster'),
			($1, $2::uuid, 'worker-detail', 'short', 'cost',
			 0.2, 0.3, 0.2, 0.3, 1.0, 'optimized', 'active', NULL, 85, 110, 0, '{}',
			 'm5.xlarge', 'worker-us-east-1a', NULL, NULL)`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes/worker-detail", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var detail model.NodeUtilizationDetailRec
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	assert.Equal(t, "worker-detail", detail.Node)
	assert.Equal(t, model.NativeNodeID(testutil.TestClusterUUID, "worker-detail"), detail.ID)
	assert.Equal(t, "m5.xlarge", detail.InstanceType)
	assert.Equal(t, "worker-us-east-1a", detail.MachineSetName)
	assert.Equal(t, "c5.xlarge", detail.SuggestedInstanceType)
	require.NotNil(t, detail.PodCapacity)
	assert.EqualValues(t, 110, *detail.PodCapacity)
	require.NotNil(t, detail.RecommendationTerms["medium_term"].RecommendationEngines)
	require.NotNil(t, detail.RecommendationTerms["short_term"].RecommendationEngines)
}

func TestGetNodeUtilizationDetail_UnknownNode404(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'detail-miss', 'src-ndm', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes/no-such-node", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestGetNodeUtilizationDetail_RBAC_DeniedNode404(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'detail-rbac', 'src-ndr', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES ($1, $2::uuid, 'secret-node', 'medium', 'cost',
			0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNodeUtilizationEchoWithRBAC(t, map[string][]string{
		"openshift.cluster": {"*"},
		"openshift.node":    {"allowed-node"},
	})
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes/secret-node", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestGetNodeList_FilterCategoryUnderutilized(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'underutil-filter-cluster', 'src-uf', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES
			($1, $2::uuid, 'underutil-yes', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}'),
			($1, $2::uuid, 'underutil-no', 'medium', 'cost',
			 0.5, 0.6, 0.5, 0.6, 1.0, 'optimized', 'active', NULL, 20, 0, '{}')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?filter[category]=underutilized", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "underutil-yes", resp.Data[0].Node)
	assert.Equal(t, "underutilized", resp.Data[0].Classification.Category)
}

func TestGetNodeList_FilterCategoryOvercommitted(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'overcommit-filter-cluster', 'src-of', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES
			($1, $2::uuid, 'overcommit-yes', 'medium', 'cost',
			 0.5, 0.6, 0.5, 0.6, 2.0, 'overcommitted', 'active', NULL, 20, 0, '{}'),
			($1, $2::uuid, 'overcommit-no', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?filter[category]=overcommitted", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "overcommit-yes", resp.Data[0].Node)
	assert.Equal(t, "overcommitted", resp.Data[0].Classification.Category)
}

func TestGetNodeList_FilterTag(t *testing.T) {
	withTagsEnabled(t)

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'tag-filter-cluster', 'src-tf', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO org_container_keys (org_id, cluster_uuid, namespace, workload, workload_type, container_name, resolved_tags)
		VALUES ($1, $2, $3, 'w1', 'Deployment', 'c1', '{"environment":"production"}'::jsonb)
		ON CONFLICT (org_id, namespace, workload, container_name)
		DO UPDATE SET resolved_tags = EXCLUDED.resolved_tags, cluster_uuid = EXCLUDED.cluster_uuid`,
		testutil.TestOrgID, testutil.TestClusterUUID, testutil.TestNamespace)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (org_id, cluster_uuid, node, term, engine, category,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95, cpu_overcommit_ratio, pod_count, trend_slope,
			notification_codes, estimated_savings_cents, updated_at)
		VALUES ($1, $2, 'node-prod', 'medium', 'cost', 'underutilized', 10, 20, 10, 20, 1, 1, 0, '{}', 30000, now()),
		       ($1, $2, 'node-other', 'medium', 'cost', 'optimized', 50, 60, 50, 60, 1, 5, 0, '{}', 10000, now())
		ON CONFLICT DO NOTHING`, testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	// #1053: a second cluster whose namespaces carry no environment=production
	// key. Without it the tagged cluster answers the same 2 nodes with the
	// filter applied or ignored, so the tag clause could be deleted unseen.
	const untaggedCluster = "33333333-3333-3333-3333-333333333333"
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'tag-filter-untagged', 'src-tf2', now()) ON CONFLICT DO NOTHING`, untaggedCluster)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (org_id, cluster_uuid, node, term, engine, category,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95, cpu_overcommit_ratio, pod_count, trend_slope,
			notification_codes, estimated_savings_cents, updated_at)
		VALUES ($1, $2::uuid, 'node-untagged', 'medium', 'cost', 'optimized', 50, 60, 50, 60, 1, 5, 0, '{}', 10000, now())
		ON CONFLICT DO NOTHING`, testutil.TestOrgID, untaggedCluster)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?filter%5Btag%3Aenvironment%5D=production", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	// Tag filter matches at cluster scope when any workload on the cluster has
	// the tag, so node-untagged's cluster must be excluded entirely.
	require.Len(t, resp.Data, 2, "only the tagged cluster's nodes may be returned")
	for _, row := range resp.Data {
		assert.Contains(t, []string{"node-prod", "node-other"}, row.Node)
		assert.NotEqual(t, "node-untagged", row.Node,
			"a cluster with no matching tag leaked into the tag-filtered list")
	}
}

func TestGetNodeList_FilterCluster(t *testing.T) {
	const otherClusterUUID = "22222222-2222-2222-2222-222222222222"

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'cluster-filter-a', 'src-cfa', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'cluster-filter-b', 'src-cfb', now()) ON CONFLICT DO NOTHING`, otherClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES
			($1, $2::uuid, 'node-cluster-a', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}'),
			($1, $3::uuid, 'node-cluster-b', 'medium', 'cost',
			 0.5, 0.6, 0.5, 0.6, 1.0, 'optimized', 'active', NULL, 20, 0, '{}')`,
		testutil.TestOrgID, testutil.TestClusterUUID, otherClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?filter%5Bcluster%5D="+testutil.TestClusterUUID, nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "node-cluster-a", resp.Data[0].Node)
	assert.Equal(t, testutil.TestClusterUUID, resp.Data[0].ClusterUUID)
}

func TestGetNodeList_FilterByNodeName(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'node-name-filter-cluster', 'src-nnf', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES
			($1, $2::uuid, 'target-node-filter', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}'),
			($1, $2::uuid, 'other-node-filter', 'medium', 'cost',
			 0.5, 0.6, 0.5, 0.6, 1.0, 'optimized', 'active', NULL, 20, 0, '{}')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?filter%5Bnode%5D=target-node-filter", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "target-node-filter", resp.Data[0].Node)
}

func TestGetNodeList_FilterTermShort(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'term-short-filter-cluster', 'src-tsf', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES
			($1, $2::uuid, 'term-node', 'short', 'cost',
			 0.55, 0.6, 0.5, 0.6, 1.0, 'optimized', 'active', NULL, 20, 0, '{}'),
			($1, $2::uuid, 'term-node', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?filter%5Bterm%5D=short", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "term-node", resp.Data[0].Node)
	assert.Equal(t, "optimized", resp.Data[0].Classification.Category)
	require.NotNil(t, resp.Data[0].RecommendationTerms["short_term"])
	require.NotNil(t, resp.Data[0].RecommendationTerms["short_term"].RecommendationEngines.Cost)
	assert.NotContains(t, resp.Data[0].RecommendationTerms, "medium_term")
}

func TestGetNodeList_FilterTermShortTermAlias(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'term-short-alias-cluster', 'src-tsa', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES
			($1, $2::uuid, 'term-node-alias', 'short', 'cost',
			 0.55, 0.6, 0.5, 0.6, 1.0, 'optimized', 'active', NULL, 20, 0, '{}')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?filter%5Bterm%5D=short_term", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	require.NotNil(t, resp.Data[0].RecommendationTerms["short_term"])
}

func TestGetNodeList_FilterTermLong(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'term-long-filter-cluster', 'src-tlf', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES
			($1, $2::uuid, 'term-node-long', 'long', 'cost',
			 0.45, 0.5, 0.4, 0.45, 1.2, 'overcommitted', 'active', NULL, 15, 0, '{}'),
			($1, $2::uuid, 'term-node-long', 'medium', 'cost',
			 0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?filter%5Bterm%5D=long", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "term-node-long", resp.Data[0].Node)
	assert.Equal(t, "overcommitted", resp.Data[0].Classification.Category)
	require.NotNil(t, resp.Data[0].RecommendationTerms["long_term"])
	require.NotNil(t, resp.Data[0].RecommendationTerms["long_term"].RecommendationEngines.Cost)
	assert.NotContains(t, resp.Data[0].RecommendationTerms, "medium_term")
}

// --- Persisted table vs compute-at-read fallback ---

func TestGetNodeRecommendations_FromPersistedTable(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	orgID := "org-gpu-ts-api-persist"
	clusterUUID := testutil.TestClusterUUID
	nodeName := "persisted-api-node"

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (9100, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (9100, $1, 'persisted-api-cluster', 'src-pap', now()) ON CONFLICT DO NOTHING`, clusterUUID)
	require.NoError(t, err)

	candidates := `[{"namespace":"ml-team","workload":"training-a","container":"gpu-worker","sm_active_avg":0.12,"classification":"underutilized"}]`
	impacted := `[{"namespace":"ml-team","workload":"heavy","container":"gpu-heavy","sm_active_avg":0.67,"classification":"well_utilized"}]`
	_, err = pool.Exec(ctx, `
		INSERT INTO node_gpu_timeslicing_recommendations (
			org_id, cluster_uuid, node_name, gpu_model, term,
			recommended_replicas, confidence, confidence_level,
			candidate_count, impacted_count,
			candidate_containers, impacted_containers,
			notification_codes, estimated_savings_cents, savings_per_gpu_cents
		) VALUES (
			$1, $2, $3, 'NVIDIA T4', 'medium',
			5, 0.72, 0.72, 1, 1,
			$4::jsonb, $5::jsonb,
			'{36}', 50000, 10000
		)`,
		orgID, clusterUUID, nodeName, candidates, impacted)
	require.NoError(t, err)

	app := setupNodeRecsEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?filter%5Bnode%5D="+nodeName, nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var response model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Len(t, response.Data, 1)

	nodeRec := response.Data[0]
	assert.Equal(t, nodeName, nodeRec.NodeName)
	assert.Equal(t, "gpu_time_slicing", nodeRec.RecommendationType)
	assert.Equal(t, 5, nodeRec.RecommendedReplicas)
	assert.InDelta(t, 0.72, float64(nodeRec.Confidence), 0.01)
	assert.Equal(t, "NVIDIA T4", nodeRec.GPUModel)
	require.Len(t, nodeRec.CandidateContainers, 1)
	assert.Equal(t, "gpu-worker", nodeRec.CandidateContainers[0].Container)
	require.NotNil(t, nodeRec.EstimatedMonthlySavings)
	assert.Equal(t, "500.00", nodeRec.EstimatedMonthlySavings.Value)
}

func TestGetNodeRecommendations_FallbackWhenNoPersistedRows(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	orgID := "org-gpu-ts-api-fallback"
	clusterUUID := testutil.TestClusterUUID

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (9200, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (9200, $1, 'fallback-cluster', 'src-fb', now()) ON CONFLICT DO NOTHING`, clusterUUID)
	require.NoError(t, err)

	var persistedExists bool
	err = pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM node_gpu_timeslicing_recommendations WHERE org_id = $1)`,
		orgID).Scan(&persistedExists)
	require.NoError(t, err)
	require.False(t, persistedExists, "test org must have no persisted rows")

	start := testutil.RecentStart()
	seedGPUNodesForTimeslicingForOrg(t, pool, orgID, start, 7, "fallback-gpu-node")

	app := setupNodeRecsEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var response model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.NotEmpty(t, response.Data, "fallback path should compute recommendations from digests")
	assert.Equal(t, "fallback-gpu-node", response.Data[0].NodeName)
	assert.Equal(t, "gpu_time_slicing", response.Data[0].RecommendationType)
}

func TestNodeUtilization_DataDaysAvailable_PresentInMeta(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	orgID := "org-nodeutil-days-present"
	clusterUUID := testutil.TestClusterUUID

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (9301, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (9301, $1, 'days-cluster', 'src-days', now()) ON CONFLICT DO NOTHING`, clusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES ($1, $2::uuid, 'worker-days', 'medium', 'cost',
			0.1, 0.2, 0.15, 0.25, 1.1, 'optimized', NULL, 3, 0, '{}')`,
		orgID, clusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/nodes", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	// data_days_available must be present in meta (zero when no digest rows exist)
	assert.Equal(t, 0, resp.Meta.DataDaysAvailable)
}

func TestNodeUtilization_DataDaysAvailable_ZeroWhenNoDigests(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	orgID := "org-nodeutil-days-zero"
	clusterUUID := testutil.TestClusterUUID

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (9302, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (9302, $1, 'zero-days-cluster', 'src-zd', now()) ON CONFLICT DO NOTHING`, clusterUUID)
	require.NoError(t, err)

	// No node_recommendations, so this tests the early-exit path with empty allowedClusters == 0 results
	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/nodes", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, 0, resp.Meta.DataDaysAvailable)
	assert.Empty(t, resp.Data)
}

func TestNodeUtilization_DataDaysAvailable_CountsDistinctDays(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	orgID := "org-nodeutil-days-count"
	clusterUUID := testutil.TestClusterUUID

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (9303, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (9303, $1, 'count-days-cluster', 'src-cd', now()) ON CONFLICT DO NOTHING`, clusterUUID)
	require.NoError(t, err)

	// Insert node_recommendations so the handler proceeds past early exits
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category,
			stranded_resource, pod_count, trend_slope, notification_codes
		) VALUES ($1, $2::uuid, 'worker-count', 'medium', 'cost',
			0.1, 0.2, 0.15, 0.25, 1.1, 'optimized', NULL, 3, 0, '{}')`,
		orgID, clusterUUID)
	require.NoError(t, err)

	// Create partition covering our test dates then insert 5 distinct days of node digests
	start := time.Now().AddDate(0, 0, -6)
	firstMonth := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC)
	lastDay := start.AddDate(0, 0, 5)
	lastMonth := time.Date(lastDay.Year(), lastDay.Month(), 1, 0, 0, 0, 0, time.UTC)
	for m := firstMonth; !m.After(lastMonth); m = m.AddDate(0, 1, 0) {
		monthEnd := m.AddDate(0, 1, 0)
		partName := fmt.Sprintf("daily_node_digests_%s", m.Format("200601"))
		_, err = pool.Exec(ctx, fmt.Sprintf(
			`CREATE TABLE IF NOT EXISTS %s PARTITION OF daily_node_digests FOR VALUES FROM ('%s') TO ('%s')`,
			partName, m.Format("2006-01-02"), monthEnd.Format("2006-01-02"),
		))
		require.NoError(t, err)
	}
	for i := 0; i < 5; i++ {
		day := start.AddDate(0, 0, i)
		_, err = pool.Exec(ctx, `
			INSERT INTO daily_node_digests (
				bucket_date, org_id, cluster_uuid, node,
				cpu_usage_p50_mc, cpu_usage_p95_mc,
				mem_usage_p50_kib, mem_usage_p95_kib,
				max_cpu_allocatable_mc, max_mem_allocatable_kib,
				max_cpu_requests_mc, max_mem_requests_kib,
				max_pod_count, sample_count
			) VALUES ($1, $2, $3::uuid, 'worker-count',
				100, 200, 1024, 2048, 4000, 16384, 2000, 8192, 10, 24)`,
			day, orgID, clusterUUID)
		require.NoError(t, err)
	}

	// A second node on an existing day makes COUNT(*) 6 while the distinct-day
	// count stays 5 — the old fixture had one row per day, where both readings
	// agree (#1061).
	_, err = pool.Exec(ctx, `
		INSERT INTO daily_node_digests (
			bucket_date, org_id, cluster_uuid, node,
			cpu_usage_p50_mc, cpu_usage_p95_mc,
			mem_usage_p50_kib, mem_usage_p95_kib,
			max_cpu_allocatable_mc, max_mem_allocatable_kib,
			max_cpu_requests_mc, max_mem_requests_kib,
			max_pod_count, sample_count
		) VALUES ($1, $2, $3::uuid, 'worker-count-2',
			100, 200, 1024, 2048, 4000, 16384, 2000, 8192, 10, 24)`,
		start, orgID, clusterUUID)
	require.NoError(t, err)

	// A business_hours row on a sixth date catches a missing
	// schedule_type = 'all_hours' predicate: without it the count is 6 (#1061).
	_, err = pool.Exec(ctx, `
		INSERT INTO daily_node_digests (
			bucket_date, org_id, cluster_uuid, node, schedule_type,
			cpu_usage_p50_mc, cpu_usage_p95_mc,
			mem_usage_p50_kib, mem_usage_p95_kib,
			max_cpu_allocatable_mc, max_mem_allocatable_kib,
			max_cpu_requests_mc, max_mem_requests_kib,
			max_pod_count, sample_count
		) VALUES ($1, $2, $3::uuid, 'worker-count', 'business_hours',
			100, 200, 1024, 2048, 4000, 16384, 2000, 8192, 10, 24)`,
		start.AddDate(0, 0, 5), orgID, clusterUUID)
	require.NoError(t, err)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/nodes", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, 5, resp.Meta.DataDaysAvailable)
}

// TestGetNodeRecommendations_ExcludeNodeName is the #1172 served half of the
// node filter on the GPU time-slicing list: exclude[node] is declared in the
// vocabulary, so the gate accepts it, and the exporter must subtract it. Before
// this the handler read the first include value only and the excluded node's
// rows came back anyway.
func TestGetNodeRecommendations_ExcludeNodeName(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'exclude-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	seedGPUNodesForTimeslicing(t, pool, start, "keep-node")
	for i := 0; i < 7; i++ {
		for _, c := range []string{"ea", "eb", "ec"} {
			testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
				OrgID:         testutil.TestOrgID,
				IntervalStart: start.AddDate(0, 0, i), ClusterUUID: testutil.TestClusterUUID,
				Namespace: "drop-ns", Workload: "wl-" + c, WorkloadType: "deployment",
				ContainerName: c, GPUModelName: "NVIDIA T4", NodeName: "drop-node",
				SMActiveAvg: 0.10, DRAMActiveAvg: 0.05,
				FBUsageMaxMiB: 2000, FBUsageAvgMiB: 1000,
			})
		}
	}

	app := setupNodeRecsEcho()

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?exclude%5Bnode%5D=drop-node", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var response model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Greater(t, response.Meta.Count, 0, "the unexcluded node still has recommendations")
	for _, r := range response.Data {
		assert.NotEqual(t, "drop-node", r.NodeName, "exclude[node] must subtract the named node")
	}
}

// TestGetNodeRecommendations_FilterByExactNodeName pins the other dropped
// spelling: filter[exact:node] is the same exact selection as filter[node].
func TestGetNodeRecommendations_FilterByExactNodeName(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'exact-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	seedGPUNodesForTimeslicing(t, pool, start, "exact-node")
	for i := 0; i < 7; i++ {
		for _, c := range []string{"xa", "xb", "xc"} {
			testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
				OrgID:         testutil.TestOrgID,
				IntervalStart: start.AddDate(0, 0, i), ClusterUUID: testutil.TestClusterUUID,
				Namespace: "other-ns", Workload: "wl-" + c, WorkloadType: "deployment",
				ContainerName: c, GPUModelName: "NVIDIA T4", NodeName: "noise-node",
				SMActiveAvg: 0.10, DRAMActiveAvg: 0.05,
				FBUsageMaxMiB: 2000, FBUsageAvgMiB: 1000,
			})
		}
	}

	app := setupNodeRecsEcho()

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?filter%5Bexact%3Anode%5D=exact-node", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var response model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Greater(t, response.Meta.Count, 0)
	for _, r := range response.Data {
		assert.Equal(t, "exact-node", r.NodeName)
	}
}

// TestGetNodeRecommendations_FormatCSV_PersistedIgnoresOffset is the persisted
// half of #1172's CSV window. The GPU time-slicing list prefers the persisted
// table when the org has rows, and its page read passed opts.Offset straight to
// SQL — so an export with an offset started mid-list. A CSV export is the whole
// set up to RECORD_LIMIT_CSV, whatever paging the caller also sent.
func TestGetNodeRecommendations_FormatCSV_PersistedIgnoresOffset(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	orgID := "org-gpu-ts-csv-offset"
	clusterUUID := testutil.TestClusterUUID
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (9402, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (9402, $1, 'csv-offset-cluster', 'src-off', now()) ON CONFLICT DO NOTHING`, clusterUUID)
	require.NoError(t, err)

	for i, node := range []string{"csv-node-a", "csv-node-b", "csv-node-c"} {
		_, err = pool.Exec(ctx, `
			INSERT INTO node_gpu_timeslicing_recommendations (
				org_id, cluster_uuid, node_name, gpu_model, term,
				recommended_replicas, confidence, confidence_level
			) VALUES ($1, $2::uuid, $3, 'NVIDIA T4', 'medium', $4, 0.5, 0.5)`,
			orgID, clusterUUID, node, i+1)
		require.NoError(t, err)
	}

	app := setupNodeRecsEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?format=csv&limit=1&offset=2", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Header().Get("Content-Type"), "text/csv")

	rows, readErr := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	require.NoError(t, readErr)
	require.Len(t, rows, 4, "header + three recommendations: the export is not the one-row page at offset 2")
}

// TestGetNodeRecommendations_GroupedCSV is the gpu/timeslicing half of #1222.
// The grouped branch reads the persisted table (not the digest fallback), so the
// fixture seeds persisted rows in two clusters and the export must carry both:
// one row per group, in group columns.
func TestGetNodeRecommendations_GroupedCSV(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	const (
		orgID  = "org-gpu-ts-group-csv"
		second = "33333333-3333-3333-3333-333333333333"
	)
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (9311, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	for _, cluster := range []string{testutil.TestClusterUUID, second} {
		_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
			VALUES (9311, $1, 'gpu-group-csv', 'src-1', now()) ON CONFLICT DO NOTHING`, cluster)
		require.NoError(t, err)
	}

	persisted := `[{"namespace":"ml-team","workload":"training-a","container":"gpu-worker","sm_active_avg":0.12,"classification":"underutilized"}]`
	seed := func(cluster, node string, savings *int64) {
		_, insertErr := pool.Exec(ctx, `
			INSERT INTO node_gpu_timeslicing_recommendations (
				org_id, cluster_uuid, node_name, gpu_model, term,
				recommended_replicas, confidence, confidence_level,
				candidate_count, impacted_count,
				candidate_containers, impacted_containers,
				notification_codes, estimated_savings_cents
			) VALUES ($1, $2, $3, 'NVIDIA T4', 'short_term',
				4, 0.75, 0.75, 1, 0,
				$4::jsonb, '[]'::jsonb, '{}', $5)
			ON CONFLICT (org_id, cluster_uuid, node_name, gpu_model, term) DO NOTHING`,
			orgID, cluster, node, persisted, savings)
		require.NoError(t, insertErr)
	}
	centsA, centsB := int64(150000), int64(250000)
	seed(testutil.TestClusterUUID, "gpu-group-node-a", &centsA)
	seed(second, "gpu-group-node-b", &centsB)

	app := setupNodeRecsEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?group_by[cluster]=*&format=csv&limit=1", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Header().Get(echo.HeaderContentType), "text/csv")

	rows, readErr := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	require.NoError(t, readErr)
	require.Len(t, rows, 3, "header + both clusters: the export ignores the JSON page limit")
	assert.Equal(t, []string{
		"cluster_uuid", "count",
		"estimated_monthly_savings_value", "estimated_monthly_savings_units",
	}, rows[0])
	savings := map[string]string{}
	for _, row := range rows[1:] {
		savings[row[0]] = row[2]
	}
	assert.Equal(t, "1500.00", savings[testutil.TestClusterUUID])
	assert.Equal(t, "2500.00", savings[second])
}

// TestGetNodeUtilizationRecsLegacyPath_GroupedCSV is the deprecated-alias half
// of the /nodes grouped export (#1222). The alias reaches the same responder,
// but the pin table names routes, so the alias needs its own proof.
func TestGetNodeUtilizationRecsLegacyPath_GroupedCSV(t *testing.T) {
	config.ResetForTest()
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedManyNodeRecommendations(t, pool, testutil.TestClusterUUID, 2)
	seedManyNodeRecommendations(t, pool, "22222222-2222-2222-2222-222222222222", 1)

	app := setupNativeRecommendationRoutesEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes/utilization?group_by[cluster]=*&format=csv", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Header().Get(echo.HeaderContentType), "text/csv")

	rows, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	require.NoError(t, err)
	require.Len(t, rows, 3, "header + two clusters")
	assert.Equal(t, []string{
		"cluster_uuid", "count",
		"estimated_monthly_savings_value", "estimated_monthly_savings_units",
	}, rows[0])
}

// TestGetNodeRecommendations_GroupedCSVEmptyScope pins the empty-scope half of
// #1222: a grouped export that matches no cluster is still a CSV with the
// grouped header, not a JSON list and not the flat export's header. The two
// headers differ, so this asserts the branch the empty answer took.
func TestGetNodeRecommendations_GroupedCSVEmptyScope(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	orgID := "org-gpu-ts-empty-group-csv"
	_, err := pool.Exec(context.Background(),
		`INSERT INTO rh_accounts (id, org_id) VALUES (9312, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)

	app := setupNodeRecsEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?group_by[cluster]=*&format=csv&filter[cluster]=no-such-cluster", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Header().Get(echo.HeaderContentType), "text/csv")

	rows, readErr := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	require.NoError(t, readErr)
	require.Len(t, rows, 1, "header only: the filtered scope matches nothing")
	assert.Equal(t, []string{
		"cluster_uuid", "count",
		"estimated_monthly_savings_value", "estimated_monthly_savings_units",
	}, rows[0], "an empty grouped export keeps the grouped header")
}
