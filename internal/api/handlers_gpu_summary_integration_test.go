package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	ros_middleware "github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func setupGPUSummaryEcho() *echo.Echo {
	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.GET("/recommendations/openshift/gpu", api.GetGPUSummary)
	return app
}

func TestGetGPUSummary_UnauthorizedWithoutIdentity(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	app := setupGPUSummaryEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu", nil)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestGetGPUSummary_OK_JSONStructureAndExactCounts(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'gpu-summary-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	seedGPUNodesForTimeslicing(t, pool, start, "gpu-t4-worker-summary")

	app := setupGPUSummaryEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var resp model.GPUSummaryResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	assert.Equal(t, "/api/cost-management/v1/recommendations/openshift/gpu/mig", resp.MIG.Link)
	assert.Equal(t, "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing", resp.Timeslicing.Link)

	// The T4 digest fixture has no MIG recommendation; a hard-coded zero is ruled out by the MIG-positive sibling.
	assert.Equal(t, 0, resp.MIG.Count,
		"the T4 digest fixture has no MIG recommendation")
	// Three containers share one (cluster, node, NVIDIA T4) triple; container fan-out must not make this 3.
	assert.Equal(t, 1, resp.Timeslicing.Count,
		"three containers on one node must count as one (cluster, node, GPU model) triple")
	// The inventory is one distinct GPU device triple, not three container rows.
	assert.Equal(t, 1, resp.TotalGPUsAnalyzed,
		"total_gpus_analyzed must count distinct GPU device triples, not container rows")
	// All rows belong to the one seeded cluster.
	assert.Equal(t, 1, resp.ClustersWithGPUData,
		"the seeded GPU rows belong to one cluster")
}

// TestGetGPUSummary_MIGPositiveExactCounts proves the summary reports a
// persisted MIG recommendation alongside the digest timeslicing fixture. The
// two device triples are the T4 digest node and the A100 persisted-MIG node;
// zeroing MIG or counting only digests makes this test fail.
func TestGetGPUSummary_MIGPositiveExactCounts(t *testing.T) {
	pool := testutil.SetupTestDB(t)

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedGPUSummaryOrgAndClusters(t, pool, testutil.TestOrgID, 1, testutil.TestClusterUUID)
	seedGPUNodesForTimeslicing(t, pool, testutil.RecentStart(), "gpu-t4-worker-summary")
	seedPersistedMIGRows(t, pool, testutil.TestOrgID, []string{"gpu-mig-node-a"}, []string{"short"})

	app := setupGPUSummaryEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var resp model.GPUSummaryResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	assert.Equal(t, 1, resp.MIG.Count, "one persisted MIG recommendation must be served")
	assert.Equal(t, 1, resp.Timeslicing.Count, "the three digest containers share one device triple")
	assert.Equal(t, 2, resp.TotalGPUsAnalyzed, "the T4 digest node and A100 persisted-MIG node are distinct triples")
	assert.Equal(t, 1, resp.ClustersWithGPUData)
}

// TestGetGPUSummary_TimeslicingCountUsesPersistedTable verifies that when
// persisted recommendations exist the summary timeslicing.count matches the
// number of rows in node_gpu_timeslicing_recommendations (aligned with the
// list endpoint meta.count), instead of the raw GPU-triple count from
// gpu_container_digests.
func TestGetGPUSummary_TimeslicingCountUsesPersistedTable(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-gpu-summary-persist"
	clusterUUID := testutil.TestClusterUUID

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (9200, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (9200, $1, 'gpu-summary-persist', 'src-gsp', now()) ON CONFLICT DO NOTHING`, clusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	seedGPUNodesForTimeslicing(t, pool, start, "gpu-persist-node-a")
	seedGPUNodesForTimeslicing(t, pool, start, "gpu-persist-node-b")

	candidates := `[{"namespace":"ml-team","workload":"training-a","container":"gpu-worker","sm_active_avg":0.12,"classification":"underutilized"}]`
	for i, node := range []string{"gpu-persist-node-a", "gpu-persist-node-b"} {
		for _, term := range []string{"short_term", "medium_term"} {
			_, err = pool.Exec(ctx, `
				INSERT INTO node_gpu_timeslicing_recommendations (
					org_id, cluster_uuid, node_name, gpu_model, term,
					recommended_replicas, confidence, confidence_level,
					candidate_count, impacted_count,
					candidate_containers, impacted_containers,
					notification_codes
				) VALUES (
					$1, $2, $3, 'NVIDIA T4', $4,
					4, 0.75, 0.75, 1, 0,
					$5::jsonb, '[]'::jsonb,
					'{}'
				) ON CONFLICT (org_id, cluster_uuid, node_name, gpu_model, term) DO NOTHING`,
				orgID, clusterUUID, node, term, candidates)
			require.NoError(t, err, "insert persisted rec %d/%s", i, term)
		}
	}

	app := setupGPUSummaryEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var resp model.GPUSummaryResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	assert.Equal(t, 4, resp.Timeslicing.Count,
		"timeslicing.count should equal number of persisted recommendation rows (2 nodes × 2 terms = 4), not raw GPU triple count")
}

// seedPersistedMIGRows writes MIG recommendation rows only — no GPU digests —
// reproducing the lab's steady state once the digest window has aged out
// (#1126): the list serves these rows forever, while a digest-counted summary
// reads zero.
func seedPersistedMIGRows(t *testing.T, pool *pgxpool.Pool, orgID string, nodes, terms []string) {
	t.Helper()
	clusterUUID := testutil.TestClusterUUID
	ctx := context.Background()
	const gpuModel = "NVIDIA A100-SXM4-80GB"
	for _, node := range nodes {
		for _, term := range terms {
			_, err := pool.Exec(ctx, `
				INSERT INTO gpu_mig_recommendation_sets (
					org_id, cluster_uuid, namespace, workload, workload_type,
					container_name, node_name, gpu_model_name, term,
					recommended_gpu_profile, current_gpu_profile,
					gpu_classification, confidence, fb_usage_max_mib, total_fb_mib,
					gpu_idle_state, last_reported
				) VALUES ($1, $2::uuid, 'ml-team', 'training',
					'deployment', 'gpu-worker-' || $3, $3, $4, $5,
					'3g.20gb', '', 'underutilized', 0.85, 1200, 40960,
					'active', now())
				ON CONFLICT (org_id, cluster_uuid, namespace, workload, container_name, term)
				DO NOTHING`,
				orgID, clusterUUID, node, gpuModel, term)
			require.NoError(t, err, "insert persisted MIG row %s/%s", node, term)
		}
	}
}

func seedGPUSummaryOrgAndClusters(t *testing.T, pool *pgxpool.Pool, orgID string, tenantID int, clusters ...string) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, tenantID, orgID)
	require.NoError(t, err)
	for _, clusterUUID := range clusters {
		_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
			VALUES ($1, $2, 'gpu-summary-cluster', 'src-gpu-summary', now()) ON CONFLICT DO NOTHING`, tenantID, clusterUUID)
		require.NoError(t, err)
	}
}

// TestGetGPUSummary_MIGCountUsesPersistedTable is the #1126 regression: with
// persisted MIG rows and no GPU digests the summary must count what /gpu/mig
// serves, instead of deriving zero from the digest tables.
func TestGetGPUSummary_MIGCountUsesPersistedTable(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := "org-gpu-summary-mig-persist"
	clusterUUID := testutil.TestClusterUUID

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedGPUSummaryOrgAndClusters(t, pool, orgID, 9300, clusterUUID)
	seedPersistedMIGRows(t, pool, orgID,
		[]string{"gpu-mig-node-a", "gpu-mig-node-b"}, []string{"short", "medium"})

	app := setupGPUSummaryEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var resp model.GPUSummaryResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	assert.Equal(t, 4, resp.MIG.Count,
		"mig.count must equal the persisted rows the /gpu/mig list serves (2 nodes × 2 terms), not a digest-derived zero")
	assert.Equal(t, 2, resp.TotalGPUsAnalyzed,
		"total_gpus_analyzed must count the distinct (cluster, node, gpu model) triples the persisted inventory carries")
	assert.Equal(t, 1, resp.ClustersWithGPUData,
		"clusters_with_gpu_data must count the cluster holding persisted GPU inventory")
}

// TestGetGPUSummary_MIGCountMatchesList pins the acceptance contract: the
// summary and the list agree for the same identity, and the summary equals the
// sum of the per-term list counts.
func TestGetGPUSummary_MIGCountMatchesList(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID
	clusterUUID := testutil.TestClusterUUID

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedGPUSummaryOrgAndClusters(t, pool, orgID, 1, clusterUUID)
	seedPersistedMIGRows(t, pool, orgID,
		[]string{"gpu-mig-node-a", "gpu-mig-node-b"}, []string{"short", "medium"})

	summaryApp := setupGPUSummaryEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	summaryApp.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var summary model.GPUSummaryResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &summary))

	listApp := setupGPUMIGEcho()
	unfiltered := migListGET(t, listApp, "")
	require.Equal(t, summary.MIG.Count, unfiltered.Meta.Count,
		"/gpu's mig.count and /gpu/mig's meta.count must agree for the same identity")

	shortTerm := migListGET(t, listApp, "?filter%5Bterm%5D=short")
	mediumTerm := migListGET(t, listApp, "?filter%5Bterm%5D=medium")
	assert.Equal(t, 2, shortTerm.Meta.Count, "two nodes carry a short-term row")
	assert.Equal(t, 2, mediumTerm.Meta.Count, "two nodes carry a medium-term row")
	assert.Equal(t, summary.MIG.Count, shortTerm.Meta.Count+mediumTerm.Meta.Count,
		"the summary must equal the per-term list counts summed")
}

// TestGetGPUSummary_InventoryCountsPersistedDevices covers the timeslicing arm
// of the inventory union: with no digests, a persisted time-slicing row for a
// second cluster must still contribute its cluster and its device triple.
func TestGetGPUSummary_InventoryCountsPersistedDevices(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-gpu-summary-inventory"
	migCluster := testutil.TestClusterUUID
	tsCluster := "33333333-3333-4333-8333-333333333333"

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedGPUSummaryOrgAndClusters(t, pool, orgID, 9400, migCluster, tsCluster)
	seedPersistedMIGRows(t, pool, orgID, []string{"gpu-mig-node"}, []string{"short"})

	_, err := pool.Exec(ctx, `
		INSERT INTO node_gpu_timeslicing_recommendations (
			org_id, cluster_uuid, node_name, gpu_model, term,
			recommended_replicas, confidence, confidence_level,
			candidate_count, impacted_count,
			candidate_containers, impacted_containers,
			notification_codes
		) VALUES (
			$1, $2::uuid, 'gpu-ts-node', 'NVIDIA T4', 'short',
			4, 0.75, 0.75, 1, 0,
			'[]'::jsonb, '[]'::jsonb, '{}'
		) ON CONFLICT (org_id, cluster_uuid, node_name, gpu_model, term) DO NOTHING`,
		orgID, tsCluster)
	require.NoError(t, err)

	app := setupGPUSummaryEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var resp model.GPUSummaryResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	assert.Equal(t, 1, resp.MIG.Count)
	assert.Equal(t, 1, resp.Timeslicing.Count, "the persisted time-slicing row is counted by its own switch")
	assert.Equal(t, 2, resp.ClustersWithGPUData,
		"both persisted sources contribute their cluster when no digests remain")
	assert.Equal(t, 2, resp.TotalGPUsAnalyzed,
		"each persisted source contributes its own (cluster, node, gpu model) triple")
}

// setupGPUSummaryEchoWithRBAC wires the summary handler with an identity that
// holds the given RBAC permissions, the shape the GPU list tests use.
func setupGPUSummaryEchoWithRBAC(t *testing.T, perms map[string][]string) *echo.Echo {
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
	v1.GET("/recommendations/openshift/gpu", api.GetGPUSummary)
	return app
}

// TestGetGPUSummary_MIGCountHonoursNodeGrants pins the node-scope semantics the
// digest-derived path and the time-slicing sibling already apply: an identity
// restricted to one node must not be told the org-wide MIG row count.
func TestGetGPUSummary_MIGCountHonoursNodeGrants(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID
	clusterUUID := testutil.TestClusterUUID

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedGPUSummaryOrgAndClusters(t, pool, orgID, 1, clusterUUID)
	seedPersistedMIGRows(t, pool, orgID,
		[]string{"gpu-mig-node-a", "gpu-mig-node-b"}, []string{"short", "medium"})

	app := setupGPUSummaryEchoWithRBAC(t, map[string][]string{
		"openshift.cluster": {"*"},
		"openshift.node":    {"gpu-mig-node-a"},
	})
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var resp model.GPUSummaryResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	assert.Equal(t, 2, resp.MIG.Count,
		"a node-scoped identity sees only its node's rows (one node × two terms), not the org-wide four")
}

// TestGetGPUSummary_ZeroCountsImplyEmptyLists covers the other arm of
// test_gpu_skip_when_no_data's contract (#1126 acceptance): an org with no GPU
// rows at all must report zero everywhere *and* serve empty lists, so the IQE
// skip is honest rather than a mask for a summary/list disagreement. The lab
// carries MIG data, so the IQE zero-data arm skips there; this pins it in-repo.
func TestGetGPUSummary_ZeroCountsImplyEmptyLists(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID
	clusterUUID := testutil.TestClusterUUID

	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedGPUSummaryOrgAndClusters(t, pool, orgID, 1, clusterUUID)

	summaryApp := setupGPUSummaryEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	summaryApp.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var summary model.GPUSummaryResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &summary))
	assert.Equal(t, 0, summary.MIG.Count)
	assert.Equal(t, 0, summary.Timeslicing.Count)
	assert.Equal(t, 0, summary.TotalGPUsAnalyzed)
	assert.Equal(t, 0, summary.ClustersWithGPUData)

	listApp := setupGPUMIGEcho()
	assert.Equal(t, 0, migListGET(t, listApp, "").Meta.Count,
		"zero summary counts must imply an empty /gpu/mig list")
}
