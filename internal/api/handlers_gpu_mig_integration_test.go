package api_test

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/gpu"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// seedMIGRecommendationWorkloads seeds underutilized A100 workloads and persists
// MIG recommendations into gpu_mig_recommendation_sets (the table the API reads).
func seedMIGRecommendationWorkloads(t *testing.T, pool *pgxpool.Pool, clusterUUID string, workloads []struct {
	ns, wl, cn, node string
}) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx,
		`INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		 VALUES (1, $1, 'mig-test-cluster', 'src-mig', now()) ON CONFLICT DO NOTHING`, clusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	for _, wl := range workloads {
		for day := 0; day < 7; day++ {
			testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
				OrgID:               testutil.TestOrgID,
				IntervalStart:       start.AddDate(0, 0, day),
				ClusterUUID:         clusterUUID,
				Namespace:           wl.ns,
				Workload:            wl.wl,
				WorkloadType:        "deployment",
				ContainerName:       wl.cn,
				GPUModelName:        "NVIDIA A100-SXM4-40GB",
				NodeName:            wl.node,
				FBUsageMinMiB:       400,
				FBUsageMaxMiB:       1200,
				FBUsageAvgMiB:       800,
				TensorPipeActiveMin: 0.02,
				TensorPipeActiveMax: 0.12,
				TensorPipeActiveAvg: 0.08,
				DRAMActiveMin:       0.05,
				DRAMActiveMax:       0.20,
				DRAMActiveAvg:       0.12,
				SMActiveMin:         0.08,
				SMActiveMax:         0.18,
				SMActiveAvg:         0.12,
			})
		}

		// Persist a MIG recommendation row directly so the API handler finds it.
		_, err := pool.Exec(ctx, `
			INSERT INTO gpu_mig_recommendation_sets (
				org_id, cluster_uuid, namespace, workload, workload_type,
				container_name, node_name, gpu_model_name, term,
				recommended_gpu_profile, current_gpu_profile,
				gpu_classification, confidence, fb_usage_max_mib, total_fb_mib,
				gpu_idle_state, last_reported
			) VALUES ($1, $2::uuid, $3, $4, 'deployment',
				$5, $6, 'NVIDIA A100-SXM4-40GB', 'short',
				'3g.20gb', '',
				'underutilized', 0.85, 1200, 40960,
				'active', $7)
			ON CONFLICT (org_id, cluster_uuid, namespace, workload, container_name, term)
			DO UPDATE SET node_name = EXCLUDED.node_name, gpu_model_name = EXCLUDED.gpu_model_name`,
			testutil.TestOrgID, clusterUUID, wl.ns, wl.wl, wl.cn, wl.node, start)
		require.NoError(t, err)
	}
}

func setupGPUMIGEcho() *echo.Echo {
	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.GET("/recommendations/openshift/gpu/mig", api.GetGPUMIGRecommendations)
	return app
}

func setupGPUMIGEchoWithRBAC(t *testing.T, perms map[string][]string) *echo.Echo {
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
	v1.GET("/recommendations/openshift/gpu/mig", api.GetGPUMIGRecommendations)
	return app
}

func migListGET(t *testing.T, app *echo.Echo, query string) model.GPUMIGListResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/mig"+query, nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp model.GPUMIGListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp
}

func TestGetGPUMIGRecommendations_FilterCluster(t *testing.T) {
	const otherCluster = "22222222-2222-2222-2222-222222222222"

	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"mig-ns-a", "wl-a", "ctr-a", "gpu-node-a"},
	})
	seedMIGRecommendationWorkloads(t, pool, otherCluster, []struct {
		ns, wl, cn, node string
	}{
		{"mig-ns-b", "wl-b", "ctr-b", "gpu-node-b"},
	})

	app := setupGPUMIGEcho()
	all := migListGET(t, app, "")
	require.Greater(t, all.Meta.Count, 1, "need rows on both clusters")

	filtered := migListGET(t, app, "?filter%5Bcluster%5D="+testutil.TestClusterUUID)
	require.Greater(t, filtered.Meta.Count, 0)
	for _, row := range filtered.Data {
		assert.Equal(t, testutil.TestClusterUUID, row.ClusterUUID)
		assert.NotEmpty(t, row.ID)
		assert.Equal(t, model.NativeContainerID(row.ClusterUUID, row.Namespace, row.Workload, row.WorkloadType, row.Container), row.ID)
	}
}

func TestGetGPUMIGRecommendations_FilterClusterMissReturnsEmpty(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"mig-ns-a", "wl-a", "ctr-a", "gpu-node-a"},
	})

	app := setupGPUMIGEcho()
	resp := migListGET(t, app, "?filter%5Bcluster%5D=99999999-9999-9999-9999-999999999999")
	assert.Equal(t, 0, resp.Meta.Count)
	assert.Empty(t, resp.Data)
}

func TestGetGPUMIGRecommendations_FilterProject(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"target-mig-ns", "wl-1", "ctr-1", "gpu-node-1"},
		{"other-mig-ns", "wl-2", "ctr-2", "gpu-node-1"},
	})

	app := setupGPUMIGEcho()
	resp := migListGET(t, app, "?filter%5Bproject%5D=target-mig-ns")
	require.Greater(t, resp.Meta.Count, 0)
	for _, row := range resp.Data {
		assert.Equal(t, "target-mig-ns", row.Namespace)
	}
}

func TestGetGPUMIGRecommendations_FilterProjectNamespaceAlias(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"alias-mig-ns", "wl-1", "ctr-1", "gpu-node-1"},
		{"skip-mig-ns", "wl-2", "ctr-2", "gpu-node-1"},
	})

	app := setupGPUMIGEcho()
	resp := migListGET(t, app, "?filter%5Bnamespace%5D=alias-mig-ns")
	require.Greater(t, resp.Meta.Count, 0)
	for _, row := range resp.Data {
		assert.Equal(t, "alias-mig-ns", row.Namespace)
	}
}

func TestGetGPUMIGRecommendations_FilterTermNormalization(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"term-norm-ns", "wl-term", "ctr-term", "gpu-node-term"},
	})

	app := setupGPUMIGEcho()

	unfiltered := migListGET(t, app, "?limit=100")
	require.Greater(t, unfiltered.Meta.Count, 0, "need data for term filter test")

	tests := []struct {
		name  string
		query string
	}{
		{"short_term bracket", "?filter%5Bterm%5D=short_term"},
		{"short_term flat", "?term=short_term"},
		{"short bracket", "?filter%5Bterm%5D=short"},
		{"short flat", "?term=short"},
		{"SHORT_TERM uppercase", "?filter%5Bterm%5D=SHORT_TERM"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := migListGET(t, app, tc.query)
			require.Greater(t, resp.Meta.Count, 0, "term filter %q should return results", tc.query)
			for _, row := range resp.Data {
				assert.Equal(t, "short", row.Term, "all rows should have short term")
			}
		})
	}

	badReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/mig?filter%5Bterm%5D=invalid_value", nil)
	badReq.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	badRec := httptest.NewRecorder()
	app.ServeHTTP(badRec, badReq)
	assert.Equal(t, http.StatusBadRequest, badRec.Code)
}

func TestGetGPUMIGRecommendations_UnsupportedOrderByConfidence(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	// confidence is a supported sort column since Issue #102.
	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"conf-ns-a", "wl-a", "ctr-a", "gpu-node-conf"},
		{"conf-ns-b", "wl-b", "ctr-b", "gpu-node-conf"},
	})

	app := setupGPUMIGEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/mig?order_by=confidence&order_how=desc", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp model.GPUMIGListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Greater(t, resp.Meta.Count, 0)
}

func TestGetGPUMIGRecommendations_InvalidOrderBy(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	app := setupGPUMIGEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/mig?order_by=estimated_monthly_gpu_savings_usd", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestGetGPUMIGRecommendations_FormatCSV(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"csv-mig-ns", "wl-csv", "ctr-csv", "gpu-node-csv"},
	})

	app := setupGPUMIGEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/mig?format=csv&limit=100", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Header().Get("Content-Type"), "text/csv")

	reader := csv.NewReader(strings.NewReader(rec.Body.String()))
	rows, err := reader.ReadAll()
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(rows), 2)
	assert.Equal(t, "cluster_uuid", rows[0][0])
	assert.Equal(t, "namespace", rows[0][1])
	assert.Contains(t, rows[0], "gpu_classification")
	assert.Contains(t, rows[0], "id")
	assert.Contains(t, rows[0], "workload_type")
	idIdx := -1
	wtIdx := -1
	for i, col := range rows[0] {
		if col == "id" {
			idIdx = i
		}
		if col == "workload_type" {
			wtIdx = i
		}
	}
	require.GreaterOrEqual(t, idIdx, 0)
	require.GreaterOrEqual(t, wtIdx, 0)
	assert.Equal(t, model.NativeContainerID(testutil.TestClusterUUID, "csv-mig-ns", "wl-csv", "deployment", "ctr-csv"), rows[1][idIdx])
	assert.Equal(t, "deployment", rows[1][wtIdx])
}

func TestGetGPUMIGRecommendations_FilterTag(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	config.ResetTagsForTest()
	t.Setenv("ROS_TAGS_ENABLED", "true")
	t.Setenv("ROS_TAGS_SOURCE", "api")
	require.True(t, config.TagsFeatureEnabled())

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"tagged-mig-ns", "wl-tagged", "ctr-tagged", "gpu-node-tag"},
		{"untagged-mig-ns", "wl-other", "ctr-other", "gpu-node-tag"},
	})

	_, err := pool.Exec(ctx, `
		INSERT INTO org_container_keys (org_id, cluster_uuid, namespace, workload, workload_type, container_name, resolved_tags)
		VALUES ($1, $2, 'tagged-mig-ns', 'wl-tagged', 'deployment', 'ctr-tagged', '{"environment":"production"}'::jsonb)
		ON CONFLICT (org_id, namespace, workload, container_name)
		DO UPDATE SET resolved_tags = EXCLUDED.resolved_tags, cluster_uuid = EXCLUDED.cluster_uuid`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupGPUMIGEcho()
	resp := migListGET(t, app, "?filter%5Btag%3Aenvironment%5D=production")
	require.Greater(t, resp.Meta.Count, 0)
	for _, row := range resp.Data {
		assert.Equal(t, "tagged-mig-ns", row.Namespace)
	}
}

func TestGetGPUMIGRecommendations_FilterTagIgnoredWhenDisabled(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	config.ResetTagsForTest()
	t.Setenv("ROS_TAGS_ENABLED", "false")
	require.False(t, config.TagsFeatureEnabled())

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"tagged-mig-ns", "wl-tagged", "ctr-tagged", "gpu-node-tag"},
		{"untagged-mig-ns", "wl-other", "ctr-other", "gpu-node-tag"},
	})

	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		INSERT INTO org_container_keys (org_id, cluster_uuid, namespace, workload, workload_type, container_name, resolved_tags)
		VALUES ($1, $2, 'tagged-mig-ns', 'wl-tagged', 'deployment', 'ctr-tagged', '{"environment":"production"}'::jsonb)
		ON CONFLICT (org_id, namespace, workload, container_name)
		DO UPDATE SET resolved_tags = EXCLUDED.resolved_tags, cluster_uuid = EXCLUDED.cluster_uuid`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := setupGPUMIGEcho()
	resp := migListGET(t, app, "?filter%5Btag%3Aenvironment%5D=production")
	assert.GreaterOrEqual(t, resp.Meta.Count, 2, "tag filter must be ignored when ROS_TAGS_ENABLED=false")
}

func TestGetGPUMIGRecommendations_RBAC_FiltersByCluster(t *testing.T) {
	const cluster1 = "c1111111-1111-1111-1111-111111111111"
	const cluster2 = "c2222222-2222-2222-2222-222222222222"

	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, cluster1, []struct {
		ns, wl, cn, node string
	}{
		{"rbac-mig-ns", "wl-1", "ctr-1", "gpu-node-c1"},
	})
	seedMIGRecommendationWorkloads(t, pool, cluster2, []struct {
		ns, wl, cn, node string
	}{
		{"rbac-mig-ns-2", "wl-2", "ctr-2", "gpu-node-c2"},
	})

	app := setupGPUMIGEchoWithRBAC(t, map[string][]string{
		"openshift.cluster": {cluster1},
		"openshift.node":    {"*"},
	})

	resp := migListGET(t, app, "")
	require.Greater(t, resp.Meta.Count, 0)
	for _, row := range resp.Data {
		assert.Equal(t, cluster1, row.ClusterUUID)
	}
}

func TestGetGPUMIGRecommendations_RBAC_UnauthorizedClusterFilterEmpty(t *testing.T) {
	const allowed = "c1111111-1111-1111-1111-111111111111"
	const denied = "c2222222-2222-2222-2222-222222222222"

	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, allowed, []struct {
		ns, wl, cn, node string
	}{
		{"rbac-mig-ns", "wl-1", "ctr-1", "gpu-node-c1"},
	})
	seedMIGRecommendationWorkloads(t, pool, denied, []struct {
		ns, wl, cn, node string
	}{
		{"rbac-mig-ns-2", "wl-2", "ctr-2", "gpu-node-c2"},
	})

	app := setupGPUMIGEchoWithRBAC(t, map[string][]string{
		"openshift.cluster": {allowed},
		"openshift.node":    {"*"},
	})

	resp := migListGET(t, app, "?filter%5Bcluster%5D="+denied)
	assert.Equal(t, 0, resp.Meta.Count)
	assert.Empty(t, resp.Data)
}

func TestGetGPUMIGRecommendations_Unauthorized(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	app := setupGPUMIGEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/mig", nil)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func setupGPUMIGEchoWithSettings() *echo.Echo {
	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.GET("/recommendations/openshift/gpu/mig", api.GetGPUMIGRecommendations)
	api.RegisterThresholdSettingsRoutes(v1)
	return app
}

func TestGPUMIGRecommendations_Pagination(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"mig-pag-a", "wl-a", "ctr-a", "gpu-node-1"},
		{"mig-pag-b", "wl-b", "ctr-b", "gpu-node-1"},
		{"mig-pag-c", "wl-c", "ctr-c", "gpu-node-1"},
	})

	app := setupGPUMIGEcho()
	all := migListGET(t, app, "?limit=100")
	require.GreaterOrEqual(t, all.Meta.Count, 3, "need multiple MIG keys for pagination")

	// limit=1 means 1 SQL key; each key may produce multiple entries (one per term).
	page0 := migListGET(t, app, "?limit=1&order_by=namespace&order_how=asc")
	assert.Equal(t, all.Meta.Count, page0.Meta.Count, "count should be consistent")
	assert.Equal(t, 1, page0.Meta.Limit)
	require.Greater(t, len(page0.Data), 0, "first page should have entries")
	require.True(t, page0.Meta.HasNext, "expected has_next when more keys exist than limit")
	require.NotEmpty(t, page0.Meta.NextCursor)

	page1 := migListGET(t, app, "?limit=1&order_by=namespace&order_how=asc&after="+url.QueryEscape(page0.Meta.NextCursor))
	require.Greater(t, len(page1.Data), 0, "second page should have entries")
	assert.NotEqual(t, page0.Data[0].Namespace, page1.Data[0].Namespace,
		"keyset pagination should advance to a different SQL key")
}

func TestGPUMIGRecommendations_SQLPagination_MultiPage(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"sql-pag-a", "wl-a", "ctr-a", "gpu-node-1"},
		{"sql-pag-b", "wl-b", "ctr-b", "gpu-node-1"},
		{"sql-pag-c", "wl-c", "ctr-c", "gpu-node-1"},
		{"sql-pag-d", "wl-d", "ctr-d", "gpu-node-1"},
		{"sql-pag-e", "wl-e", "ctr-e", "gpu-node-1"},
	})

	app := setupGPUMIGEcho()

	all := migListGET(t, app, "?limit=100&order_by=namespace&order_how=asc")
	require.GreaterOrEqual(t, all.Meta.Count, 5, "need 5+ MIG keys for multi-page test")

	seen := make(map[string]bool)
	var allData []model.GPUMIGRecommendationEntry
	cursor := ""
	pages := 0
	for {
		query := "?limit=2&order_by=namespace&order_how=asc"
		if cursor != "" {
			query += "&after=" + url.QueryEscape(cursor)
		}
		page := migListGET(t, app, query)

		for _, row := range page.Data {
			key := row.ClusterUUID + "/" + row.Namespace + "/" + row.Container + "/" + row.GPUModel + "/" + row.Term
			assert.False(t, seen[key], "duplicate row across pages: %s", key)
			seen[key] = true
		}
		allData = append(allData, page.Data...)
		pages++

		if !page.Meta.HasNext {
			break
		}
		require.NotEmpty(t, page.Meta.NextCursor)
		cursor = page.Meta.NextCursor
		require.Less(t, pages, 50, "safety: too many pages")
	}
	assert.GreaterOrEqual(t, len(allData), 5, "all pages combined should have at least 5 entries")
}

func TestGPUMIGRecommendations_SQLPagination_EmptyResult(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	app := setupGPUMIGEcho()
	resp := migListGET(t, app, "?limit=10&order_by=namespace")
	assert.Equal(t, 0, resp.Meta.Count)
	assert.Empty(t, resp.Data)
	assert.False(t, resp.Meta.HasNext)
	assert.Empty(t, resp.Meta.NextCursor)
}

func TestGPUMIGRecommendations_SQLPagination_SortColumns(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"sort-ns-b", "wl-b", "ctr-b", "gpu-node-1"},
		{"sort-ns-a", "wl-a", "ctr-a", "gpu-node-1"},
		{"sort-ns-c", "wl-c", "ctr-c", "gpu-node-1"},
	})

	app := setupGPUMIGEcho()

	for _, col := range []string{"cluster_uuid", "namespace", "workload", "container", "gpu_model"} {
		t.Run(col, func(t *testing.T) {
			page := migListGET(t, app, "?limit=2&order_by="+col+"&order_how=asc")
			require.Greater(t, len(page.Data), 0, "should return data for order_by=%s", col)
			assert.True(t, page.Meta.HasNext || page.Meta.Count <= 2,
				"has_next should be true when more keys exist than limit")

			if page.Meta.HasNext {
				require.NotEmpty(t, page.Meta.NextCursor)
				page2 := migListGET(t, app, "?limit=2&order_by="+col+"&order_how=asc&after="+url.QueryEscape(page.Meta.NextCursor))
				require.Greater(t, len(page2.Data), 0, "second page should have data")
			}
		})
	}
}

func TestGPUMIGRecommendations_SQLPagination_CountIsApproximate(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"count-ns-a", "wl-a", "ctr-a", "gpu-node-1"},
		{"count-ns-b", "wl-b", "ctr-b", "gpu-node-1"},
	})

	app := setupGPUMIGEcho()

	page := migListGET(t, app, "?limit=1&order_by=namespace")
	assert.GreaterOrEqual(t, page.Meta.Count, 2,
		"count should reflect SQL-level key count (approximate, pre-filter)")
	assert.Equal(t, page.Meta.Count, migListGET(t, app, "?limit=100&order_by=namespace").Meta.Count,
		"count should be consistent across pages")
}

func TestGPUMIGRecommendations_SQLPagination_DescOrder(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"desc-ns-a", "wl-a", "ctr-a", "gpu-node-1"},
		{"desc-ns-b", "wl-b", "ctr-b", "gpu-node-1"},
		{"desc-ns-c", "wl-c", "ctr-c", "gpu-node-1"},
	})

	app := setupGPUMIGEcho()

	// limit=1 means 1 SQL key, which may produce multiple entries (one per term).
	page0 := migListGET(t, app, "?limit=1&order_by=namespace&order_how=desc")
	require.Greater(t, len(page0.Data), 0)
	require.True(t, page0.Meta.HasNext)
	page0NS := page0.Data[0].Namespace

	page1 := migListGET(t, app, "?limit=1&order_by=namespace&order_how=desc&after="+url.QueryEscape(page0.Meta.NextCursor))
	require.Greater(t, len(page1.Data), 0)
	page1NS := page1.Data[0].Namespace
	assert.Greater(t, page0NS, page1NS,
		"DESC order: first page namespace should be greater than second page")
}

func TestGPUMIGRecommendations_FilterIdleState(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"mig-idle-ns", "wl-idle", "ctr-idle", "gpu-node-idle"},
		{"mig-active-ns", "wl-active", "ctr-active", "gpu-node-active"},
	})

	app := setupGPUMIGEcho()
	unfiltered := migListGET(t, app, "?limit=100")
	require.Greater(t, unfiltered.Meta.Count, 0)

	activeFiltered := migListGET(t, app, "?filter%5Bgpu_idle_state%5D=active&limit=100")
	require.Greater(t, activeFiltered.Meta.Count, 0)
	assert.LessOrEqual(t, activeFiltered.Meta.Count, unfiltered.Meta.Count)
	for _, row := range activeFiltered.Data {
		assert.Equal(t, "active", row.GPUIdleState)
	}

	idleFiltered := migListGET(t, app, "?filter%5Bgpu_idle_state%5D=idle&limit=100")
	assert.LessOrEqual(t, idleFiltered.Meta.Count, unfiltered.Meta.Count)
	for _, row := range idleFiltered.Data {
		assert.Equal(t, "idle", row.GPUIdleState)
	}
}

func TestGPUMIGRecommendations_Settings(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	app := setupGPUMIGEchoWithSettings()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/settings/gpu", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.InDelta(t, 0.02, resp["idle_threshold"].(float64), 1e-9)
	assert.InDelta(t, 0.25, resp["underutilized_sm_threshold"].(float64), 1e-9)
	assert.InDelta(t, 1.20, resp["fb_headroom_factor"].(float64), 1e-9)
	assert.InDelta(t, 0.98, resp["mig_fb_percentile"].(float64), 1e-9)
}

func seedContainerDigestsForMIGContainer(
	t *testing.T,
	pool *pgxpool.Pool,
	start time.Time,
	days int,
	namespace, workload, container string,
) {
	t.Helper()
	for i := 0; i < days; i++ {
		cpuVal := int64(200 + i*10)
		memVal := int64(524288 + i*1024)
		testutil.SeedContainerDigest(t, pool, testutil.ContainerDigestRow{
			BucketDate:       start.AddDate(0, 0, i),
			OrgID:            testutil.TestOrgID,
			ClusterUUID:      testutil.TestClusterUUID,
			Namespace:        namespace,
			Workload:         workload,
			WorkloadType:     "deployment",
			ContainerName:    container,
			CPURequestP50MC:  cpuVal - 20,
			CPURequestP95MC:  cpuVal + 10,
			CPUUsageP50MC:    cpuVal - 10,
			CPUUsageP95MC:    cpuVal,
			CPUUsageP98MC:    cpuVal + 5,
			CPUUsageP99MC:    cpuVal + 8,
			CPUUsageMaxMC:    cpuVal + 15,
			CPUThrottleP95MC: 5,
			CPUThrottleMaxMC: 10,
			MemRequestP50KiB: memVal - 1024,
			MemRequestP60KiB: memVal - 512,
			MemRequestP95KiB: memVal + 512,
			MemRequestP98KiB: memVal + 768,
			MemRequestP99KiB: memVal + 900,
			MemUsageP50KiB:   memVal - 512,
			MemUsageP60KiB:   memVal,
			MemUsageP95KiB:   memVal + 512,
			MemUsageP98KiB:   memVal + 768,
			MemUsageP99KiB:   memVal + 900,
			MemUsageMaxKiB:   memVal + 1024,
			MemRSSP95KiB:     memVal - 256,
			MemRSSMaxKiB:     memVal + 512,
			OOMCountSum:      0,
			CPUUsageMeanMC:   cpuVal - 5,
			MemUsageMeanKiB:  memVal - 256,
			SampleCount:      96,
		})
	}
}

func TestGPUMIGRecommendations_NotificationCodes(t *testing.T) {
	const (
		migNS  = "mig-notif-ns"
		migWL  = "wl-notif"
		migCtr = "ctr-notif"
	)

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx,
		`INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		 VALUES (1, $1, 'mig-notif-cluster', 'src-mig-notif', now()) ON CONFLICT DO NOTHING`,
		testutil.TestClusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	seedContainerDigestsForMIGContainer(t, pool, start, 7, migNS, migWL, migCtr)
	end := start.AddDate(0, 0, 6)
	recs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
	require.NoError(t, err)
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{migNS, migWL, migCtr, "gpu-node-notif"},
	})
	require.NoError(t, engine.MarkContainersWithGPU(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID))
	require.NoError(t, engine.StoreGPUClassifications(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, engine.DefaultTerms(), nil))

	migList := migListGET(t, setupGPUMIGEcho(), "?filter%5Bproject%5D="+migNS+"&limit=10")
	require.Greater(t, migList.Meta.Count, 0)
	require.NotEmpty(t, migList.Data)
	migRow := migList.Data[0]
	containerID := model.NativeContainerID(
		migRow.ClusterUUID, migRow.Namespace, migRow.Workload, migRow.WorkloadType, migRow.Container,
	)
	assert.Equal(t, containerID, migRow.ID)
	assert.Equal(t, "deployment", migRow.WorkloadType)

	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.GET("/recommendations/openshift/:recommendation-id", api.GetNativeRecommendationSet)
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/"+migRow.ID, nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var detail model.DetailResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	require.NotEmpty(t, detail.GPU)

	migCodes := map[int16]bool{
		engine.NotifGPUUnderutilized:   true,
		engine.NotifGPUIdle:            true,
		engine.NotifGPUMemBound:        true,
		engine.NotifGPUNoProfilingData: true,
	}
	found := false
	for _, gpuRec := range detail.GPU {
		for _, code := range gpuRec.Notifications {
			if migCodes[code] {
				found = true
				break
			}
		}
	}
	assert.True(t, found, "container detail gpu.*.notifications should include MIG advisory codes 10, 26, 27, or 28")
}

func TestGPUMIGRecommendations_PluginDisabled(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "container")
	config.ResetForTest()
	_ = config.GetConfig()

	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	api.RegisterV1RoutesForTest(v1, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/mig", nil)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())

	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "not_found", body["status"])
	msg, ok := body["message"].(string)
	require.True(t, ok)
	require.Contains(t, msg, "plugin 'gpu' is not enabled")
}

// TestGetGPUMIGRecommendations_WorkloadTypeKeyAlwaysPresent pins the item
// contract: every /gpu/mig item carries workload_type, even when the stored
// value is empty (#1128). Before the fix the field was tagged omitempty, so a
// row persisted without a kind silently changed the item's key set. The server
// persist path no longer writes an empty kind (#1129); the empty variant stays
// reachable for rows written before that fix, so it is seeded directly here. An
// empty string is the contract's "kind not recorded", not an absent field.
func TestGetGPUMIGRecommendations_WorkloadTypeKeyAlwaysPresent(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"wt-ns", "wt-known", "ctr-known", "gpu-node-wt"},
	})

	// The legacy shape: a row whose workload kind was never recorded.
	_, err := pool.Exec(context.Background(), `
		INSERT INTO gpu_mig_recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, node_name, gpu_model_name, term,
			recommended_gpu_profile, current_gpu_profile,
			gpu_classification, confidence, fb_usage_max_mib, total_fb_mib,
			gpu_idle_state, last_reported
		) VALUES ($1, $2::uuid, 'wt-ns', 'wt-legacy', '',
			'ctr-legacy', 'gpu-node-wt', 'NVIDIA A100-SXM4-40GB', 'short',
			'3g.20gb', '', 'underutilized', 0.85, 1200, 40960,
			'active', $3)`,
		testutil.TestOrgID, testutil.TestClusterUUID, testutil.RecentStart())
	require.NoError(t, err, "seed a MIG row with an empty workload_type")

	app := setupGPUMIGEcho()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu/mig?limit=100", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	// Decode the raw items so key presence is observable, not just the value.
	var body struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Data, 2, "both the recorded and the unrecorded variant must be served")

	seen := map[string]bool{}
	for _, item := range body.Data {
		raw, ok := item["workload_type"]
		require.True(t, ok,
			"every /gpu/mig item must carry workload_type; item keys: %v", mapKeys(item))
		var kind string
		require.NoError(t, json.Unmarshal(raw, &kind))
		seen[kind] = true
	}
	assert.True(t, seen[""], "the empty kind must serialize as an empty string, not a missing key")
	assert.True(t, seen["deployment"], "the recorded kind must still carry its value")
}

func mapKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// TestGetGPUMIGRecommendations_GroupedCSV is the gpu/mig half of #1222: one row
// per group, with the two group columns carried side by side and the unfilled
// one empty (the PVC/snapshot grouped-export convention).
func TestGetGPUMIGRecommendations_GroupedCSV(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedMIGRecommendationWorkloads(t, pool, testutil.TestClusterUUID, []struct {
		ns, wl, cn, node string
	}{
		{"mig-group-ns-a", "wl-a", "ctr-a", "gpu-node-a"},
		{"mig-group-ns-b", "wl-b", "ctr-b", "gpu-node-b"},
	})

	app := setupGPUMIGEcho()

	byCluster := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/mig?group_by[cluster]=*&format=csv", nil)
	byCluster.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, byCluster)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Header().Get(echo.HeaderContentType), "text/csv")

	rows, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	require.NoError(t, err)
	require.Len(t, rows, 2, "header + the single cluster")
	assert.Equal(t, []string{"cluster_uuid", "namespace", "count"}, rows[0])
	assert.Equal(t, testutil.TestClusterUUID, rows[1][0])
	assert.Empty(t, rows[1][1], "a cluster-grouped row leaves the namespace column empty")

	byNamespace := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/mig?group_by[namespace]=*&format=csv&limit=1", nil)
	byNamespace.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	nsRec := httptest.NewRecorder()
	app.ServeHTTP(nsRec, byNamespace)

	require.Equal(t, http.StatusOK, nsRec.Code, nsRec.Body.String())
	assert.Contains(t, nsRec.Header().Get(echo.HeaderContentType), "text/csv")

	nsRows, nsErr := csv.NewReader(strings.NewReader(nsRec.Body.String())).ReadAll()
	require.NoError(t, nsErr)
	require.Len(t, nsRows, 3, "header + two namespaces")
	assert.Empty(t, nsRows[1][0], "a namespace-grouped row leaves the cluster column empty")
	assert.NotEmpty(t, nsRows[1][1])
}

// TestGetGPUMIGRecommendations_GroupedCSVEmptyScope is the empty-scope half of
// the /gpu/mig grouped export (#1222): a cluster filter that matches nothing
// short-circuits before the grouped reader, and that branch must still answer
// the grouped header. Before this it streamed the flat 20-column export under a
// grouped request.
func TestGetGPUMIGRecommendations_GroupedCSVEmptyScope(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(context.Background(),
		`INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)

	app := setupGPUMIGEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/mig?group_by[cluster]=*&format=csv&filter[cluster]=no-such-cluster", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Header().Get(echo.HeaderContentType), "text/csv")

	rows, readErr := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	require.NoError(t, readErr)
	require.Len(t, rows, 1, "header only: the filter matches no cluster")
	assert.Equal(t, []string{"cluster_uuid", "namespace", "count"}, rows[0],
		"an empty grouped export keeps the grouped header")
}
