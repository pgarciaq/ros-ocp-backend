package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	ros_middleware "github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// The contract these tests pin (#1065): every list endpoint parses limit and
// offset through the same rules, so a client that reads the docs cannot be
// surprised by one surface answering 200 where another answers 400.
//
// One deliberate exception is spelled out where it is tested: a non-numeric
// offset keeps the locked #531 fallback (page 1, 200). The issue expected 400
// there; changing it is an API contract change that needs UI/IQE coordination,
// so the shared behavior wins and the discrepancy is recorded on the issue.

const (
	listContractMaxOffset = 100
	quotaPath             = "/api/cost-management/v1/recommendations/openshift/quota"
	pvcPath               = "/api/cost-management/v1/recommendations/openshift/pvcs"
	snapshotPath          = "/api/cost-management/v1/recommendations/openshift/snapshots"
	clusterQuotaPath      = "/api/cost-management/v1/recommendations/openshift/cluster-quota"
	machineSetPath        = "/api/cost-management/v1/recommendations/openshift/machinesets"
	nodePath              = "/api/cost-management/v1/recommendations/openshift/nodes"
	vmPath                = "/api/cost-management/v1/recommendations/openshift/vm"
	snapshotSummaryPath   = "/api/cost-management/v1/recommendations/openshift/snapshots/summary"
)

func setupListContractConfig(t *testing.T) {
	t.Helper()
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	t.Setenv("ROS_API_MAX_OFFSET", fmt.Sprintf("%d", listContractMaxOffset))
	config.ResetForTest()
	_ = config.GetConfig()
}

func setupListContractDB(t *testing.T) *echo.Echo {
	t.Helper()
	setupListContractConfig(t)
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.GET("/recommendations/openshift/quota", api.GetQuotaRecommendations)
	v1.GET("/recommendations/openshift/pvcs", api.GetPVCRecommendations)
	v1.GET("/recommendations/openshift/snapshots", api.GetSnapshotRecommendations)
	v1.GET("/recommendations/openshift/cluster-quota", api.GetClusterQuotaRecommendations)
	v1.GET("/recommendations/openshift/machinesets", api.GetMachineSetRecommendations)
	v1.GET("/recommendations/openshift/nodes", api.GetNodeUtilizationRecs)
	v1.GET("/recommendations/openshift/vm", api.GetVMRecommendations)
	v1.GET("/recommendations/openshift/snapshots/summary", api.GetSnapshotSummary)
	return app
}

func listContractRequest(t *testing.T, app *echo.Echo, orgID, path string) (*httptest.ResponseRecorder, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec, rec.Body.Bytes()
}

// TestQuotaFamilyPagination_UsesSharedParser covers the four endpoints that
// hand-rolled limit/offset parsing (#1065, V20-LEG1-S01-10). Before the fix an
// out-of-range offset drove an unbounded OFFSET scan and an invalid limit
// silently became 20, while every shared-parser endpoint answered 400.
func TestQuotaFamilyPagination_UsesSharedParser(t *testing.T) {
	app := setupListContractDB(t)
	orgID := "org-page-" + uuid.New().String()[:8]

	endpoints := []struct{ name, path string }{
		{"quota", quotaPath},
		{"pvcs", pvcPath},
		{"snapshots", snapshotPath},
		{"cluster_quota", clusterQuotaPath},
	}

	cases := []struct {
		name       string
		query      string
		wantCode   int
		wantMsg    string
		wantOffset int
	}{
		{
			name:     "offset beyond ROS_API_MAX_OFFSET",
			query:    fmt.Sprintf("?offset=%d", listContractMaxOffset+1),
			wantCode: http.StatusBadRequest,
			wantMsg:  "offset exceeds maximum allowed value",
		},
		{
			name:     "non-numeric limit",
			query:    "?limit=abc",
			wantCode: http.StatusBadRequest,
			wantMsg:  "invalid limit",
		},
		{
			name:     "negative limit",
			query:    "?limit=-5",
			wantCode: http.StatusBadRequest,
			wantMsg:  "limit cannot be negative",
		},
		{
			// Locked #531 contract: a non-numeric offset is page 1, not an
			// error. Pinned here so a future tightening is a deliberate
			// decision, not an accident.
			name:       "non-numeric offset keeps the locked #531 page-1 fallback",
			query:      "?offset=abc",
			wantCode:   http.StatusOK,
			wantOffset: 0,
		},
	}

	for _, ep := range endpoints {
		for _, tc := range cases {
			t.Run(ep.name+"/"+tc.name, func(t *testing.T) {
				rec, body := listContractRequest(t, app, orgID, ep.path+tc.query)
				require.Equal(t, tc.wantCode, rec.Code, "body: %s", body)
				if tc.wantMsg != "" {
					var got map[string]any
					require.NoError(t, json.Unmarshal(body, &got))
					require.Contains(t, got["message"], tc.wantMsg)
				}
				if tc.wantCode == http.StatusOK {
					var got struct {
						Meta struct {
							Offset int `json:"offset"`
						} `json:"meta"`
					}
					require.NoError(t, json.Unmarshal(body, &got))
					assert.Equal(t, tc.wantOffset, got.Meta.Offset,
						"a fallback offset must be reported as 0 in meta, not silently kept")
				}
			})
		}
	}
}

// TestStrictPaginationEndpoints_ApplyMaxOffset covers the endpoints that
// already answered 400 for a malformed offset but had no upper bound (#1065).
// An out-of-range value reached the database as an unbounded OFFSET scan.
func TestStrictPaginationEndpoints_ApplyMaxOffset(t *testing.T) {
	app := setupListContractDB(t)
	orgID := "org-page-cap-" + uuid.New().String()[:8]

	endpoints := []struct{ name, path string }{
		{"machinesets", machineSetPath},
		{"nodes", nodePath},
		{"vm", vmPath},
		{"snapshot_summary", snapshotSummaryPath},
	}

	for _, ep := range endpoints {
		t.Run(ep.name, func(t *testing.T) {
			rec, body := listContractRequest(t, app, orgID, ep.path+fmt.Sprintf("?offset=%d", listContractMaxOffset+1))
			require.Equal(t, http.StatusBadRequest, rec.Code,
				"an offset beyond APIMaxOffset must be rejected before the query runs, not served as an unbounded OFFSET scan; body: %s", body)

			var got map[string]any
			require.NoError(t, json.Unmarshal(body, &got))
			require.Contains(t, got["message"], "offset exceeds maximum allowed value")
		})
	}
}

// TestContainerList_InvalidEnumFilters_Return400 pins the #1065 extension of
// the #841/#959 filter doctrine to the two boolean filters that silently meant
// "false" before: a typo answered 200 with a different question than the one
// asked, while term/category/engine/idle_state already 400'd.
func TestContainerList_InvalidEnumFilters_Return400(t *testing.T) {
	setupListContractConfig(t)
	// DB-backed so the pre-fix shape is the defect's own signature (200 with a
	// silently different question), not a 503 from an unconfigured pool.
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.GET("/recommendations/openshift/container", api.GetRecommendationSetListWithFallback)

	orgID := "org-enum-" + uuid.New().String()[:8]

	for _, tc := range []struct {
		name    string
		query   string
		wantMsg string
	}{
		{"stale typo", "filter[stale]=onlyy", "invalid filter[stale] value"},
		{"stale out-of-set", "filter[stale]=sometimes", "invalid filter[stale] value"},
		{"has_gpu typo", "filter[has_gpu]=yes", "invalid has_gpu"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, body := listContractRequest(t, app, orgID, "/api/cost-management/v1/recommendations/openshift/container?"+tc.query)
			require.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", body)

			var got map[string]any
			require.NoError(t, json.Unmarshal(body, &got))
			require.Contains(t, got["message"], tc.wantMsg)
		})
	}
}

// seedNodePairs inserts one node's rows for every term x engine combination.
// The pairs carry deliberately distinct savings so a sum across pairs is
// unmistakable in an assertion.
func seedNodePairs(t *testing.T, orgID, clusterUUID string) map[string]int64 {
	t.Helper()
	pool := database.GetPool()
	ctx := context.Background()

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1::uuid, 'pair-cluster', 'pair-src', NOW())
		ON CONFLICT DO NOTHING`, clusterUUID)
	require.NoError(t, err)

	savings := map[string]int64{
		"short/cost":         100,
		"short/performance":  200,
		"medium/cost":        500,
		"medium/performance": 300,
		"long/cost":          400,
		"long/performance":   600,
	}
	for pair, cents := range savings {
		tName, eName, ok := strings.Cut(pair, "/")
		require.True(t, ok, "malformed pair %q", pair)
		require.NotEmpty(t, tName)
		require.NotEmpty(t, eName)
		_, err := pool.Exec(ctx, `
			INSERT INTO node_recommendations (
				org_id, cluster_uuid, node, term, engine,
				category, estimated_savings_cents, notification_codes, updated_at
			) VALUES ($1, $2::uuid, $3, $4, $5, 'underutilized', $6, '{}', NOW())
			ON CONFLICT DO NOTHING`,
			orgID, clusterUUID, "worker-a", tName, eName, cents)
		require.NoError(t, err)
	}
	return savings
}

// TestNodeGroupByCluster_SavingsPinsPrimaryPair covers #1065 / V20-LEG1-S01-12:
// group_by[cluster] summed every term x engine row, so a cluster's savings was
// the all-pairs total rather than the medium/cost figure the same cluster
// reports in savings-summary and the machineset rollup.
func TestNodeGroupByCluster_SavingsPinsPrimaryPair(t *testing.T) {
	app := setupListContractDB(t)
	orgID := "org-node-group-" + uuid.New().String()[:8]
	seedNodePairs(t, orgID, testutil.TestClusterUUID)

	t.Run("default reports medium/cost", func(t *testing.T) {
		rec, body := listContractRequest(t, app, orgID, nodePath+"?group_by[cluster]=*")
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", body)

		var got struct {
			Data []struct {
				ClusterUUID             string          `json:"cluster_uuid"`
				Count                   int             `json:"count"`
				EstimatedMonthlySavings json.RawMessage `json:"estimated_monthly_savings"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(body, &got))
		require.Len(t, got.Data, 1)
		assert.Equal(t, testutil.TestClusterUUID, got.Data[0].ClusterUUID)
		assert.Equal(t, 1, got.Data[0].Count, "count is distinct nodes, unchanged")

		var savings struct {
			Value string `json:"value"`
		}
		require.NoError(t, json.Unmarshal(got.Data[0].EstimatedMonthlySavings, &savings))
		assert.Equal(t, "5.00", savings.Value,
			"the group must report the medium/cost pair (500 cents), not the all-pairs sum (2100)")
	})

	t.Run("explicit term and engine narrow the pair", func(t *testing.T) {
		rec, body := listContractRequest(t, app, orgID, nodePath+"?group_by[cluster]=*&filter[term]=long_term&filter[engine]=performance")
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", body)

		var got struct {
			Data []struct {
				EstimatedMonthlySavings json.RawMessage `json:"estimated_monthly_savings"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(body, &got))
		require.Len(t, got.Data, 1)

		var savings struct {
			Value string `json:"value"`
		}
		require.NoError(t, json.Unmarshal(got.Data[0].EstimatedMonthlySavings, &savings))
		assert.Equal(t, "6.00", savings.Value, "long/performance must win when asked for explicitly")
	})
}

// TestNamespaceList_ProjectFilterIsExact covers #1065 / V20-LEG1-S02-06: the
// namespace page documents filter[project] as exact, comma-separated OR, but
// include mode compiled to ILIKE '%prod%', so filtering for "prod" also matched
// "production". The container list keeps partial matching on purpose — its own
// page documents that — so this test lives on the namespace surface only.
func TestNamespaceList_ProjectFilterIsExact(t *testing.T) {
	setupListContractConfig(t)
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	initNamespaceTestGORM(t, pool)
	t.Cleanup(func() { database.Pool = nil })

	orgID := "org-ns-exact-" + uuid.New().String()[:8]
	_, err := pool.Exec(context.Background(), `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'ns-exact-cluster', 1, NOW()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	insertNativeNamespaceRec(t, orgID, "prod", false)
	insertNativeNamespaceRec(t, orgID, "production", false)
	insertNativeNamespaceRec(t, orgID, "other", false)
	require.NoError(t, model.RefreshOrgNamespaceKeys(context.Background(), pool, orgID))

	app := setupNamespaceListEcho()

	t.Run("single value does not match by substring", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/namespaces?filter[project]=prod&limit=50", nil)
		req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		var resp struct {
			Data []model.NativeNamespaceResult `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Len(t, resp.Data, 1, "filter[project]=prod must not match production")
		assert.Equal(t, "prod", resp.Data[0].Project)
	})

	t.Run("comma-separated OR", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/namespaces?filter[project]=prod,other&limit=50", nil)
		req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		var resp struct {
			Data []model.NativeNamespaceResult `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		projects := map[string]bool{}
		for _, r := range resp.Data {
			projects[r.Project] = true
		}
		assert.True(t, projects["prod"])
		assert.True(t, projects["other"])
		assert.False(t, projects["production"])
	})
}
