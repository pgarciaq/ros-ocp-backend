package api_test

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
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

// seedManyNodeRecommendations seeds node rows for one cluster under the shared
// test tenant. The org is not a parameter: every caller seeds the same tenant,
// and the fixtures that assert cross-tenant isolation go through their own
// inserts.
func seedManyNodeRecommendations(t *testing.T, pool *pgxpool.Pool, clusterUUID string, count int) {
	t.Helper()
	orgID := testutil.TestOrgID
	ctx := context.Background()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1::uuid, 'scale-cluster', 'scale-src', NOW())
		ON CONFLICT DO NOTHING`, clusterUUID)
	require.NoError(t, err)

	for i := 0; i < count; i++ {
		node := fmt.Sprintf("worker-%03d", i)
		_, err = pool.Exec(ctx, `
			INSERT INTO node_recommendations (
				org_id, cluster_uuid, node, term, engine,
				category, estimated_savings_cents, notification_codes, updated_at
			) VALUES ($1, $2::uuid, $3, 'medium', 'cost', 'underutilized', $4, '{}', NOW())
			ON CONFLICT DO NOTHING`,
			orgID, clusterUUID, node, int64((i+1)*100))
		require.NoError(t, err)
	}
}

func setupNodeUtilEcho() *echo.Echo {
	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.GET("/recommendations/openshift/nodes", api.GetNodeUtilizationRecs)
	return app
}

func TestGetNodeUtilizationRecs_PaginationAtScale(t *testing.T) {
	config.ResetForTest()
	pool := testutil.SetupTestDB(t)
	database.Pool = pool

	orgID := testutil.TestOrgID
	clusterUUID := testutil.TestClusterUUID
	seedManyNodeRecommendations(t, pool, clusterUUID, 55)

	app := setupNodeUtilEcho()

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/nodes?limit=20&offset=0", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var page1 model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page1))
	assert.Equal(t, 55, page1.Meta.Count)
	assert.Len(t, page1.Data, 20)

	req2 := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/nodes?limit=20&offset=20", nil)
	req2.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec2 := httptest.NewRecorder()
	app.ServeHTTP(rec2, req2)
	require.Equal(t, http.StatusOK, rec2.Code)

	var page2 model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(rec2.Body.Bytes(), &page2))
	assert.Equal(t, 55, page2.Meta.Count)
	assert.Len(t, page2.Data, 20)

	nodesPage1 := map[string]bool{}
	for _, r := range page1.Data {
		nodesPage1[r.Node] = true
	}
	for _, r := range page2.Data {
		assert.False(t, nodesPage1[r.Node], "page 2 should not repeat nodes from page 1")
	}
}

// TestGetNodeUtilizationRecs_ExcludeAndExactNode is #1172 on the node
// utilization list: both dropped spellings reach the SQL on this surface too.
func TestGetNodeUtilizationRecs_ExcludeAndExactNode(t *testing.T) {
	config.ResetForTest()
	pool := testutil.SetupTestDB(t)
	database.Pool = pool

	orgID := testutil.TestOrgID
	clusterUUID := testutil.TestClusterUUID
	seedManyNodeRecommendations(t, pool, clusterUUID, 3)

	app := setupNodeUtilEcho()

	exclude := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?exclude%5Bnode%5D=worker-001", nil)
	exclude.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	excludeRec := httptest.NewRecorder()
	app.ServeHTTP(excludeRec, exclude)
	require.Equal(t, http.StatusOK, excludeRec.Code)

	var excluded model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(excludeRec.Body.Bytes(), &excluded))
	require.Greater(t, excluded.Meta.Count, 0)
	for _, r := range excluded.Data {
		assert.NotEqual(t, "worker-001", r.Node, "exclude[node] must subtract the named node")
	}

	exact := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?filter%5Bexact%3Anode%5D=worker-001", nil)
	exact.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	exactRec := httptest.NewRecorder()
	app.ServeHTTP(exactRec, exact)
	require.Equal(t, http.StatusOK, exactRec.Code)

	var exactPage model.NodeUtilizationListResponse
	require.NoError(t, json.Unmarshal(exactRec.Body.Bytes(), &exactPage))
	require.Equal(t, 1, exactPage.Meta.Count)
	require.Len(t, exactPage.Data, 1)
	assert.Equal(t, "worker-001", exactPage.Data[0].Node)
}

// TestGetNodeUtilizationRecs_FormatCSVIgnoresOffset is the #1172 served contract
// on the node utilization export: format=csv streams the whole set up to
// RECORD_LIMIT_CSV and ignores offset. Before this the export was the JSON page
// the caller happened to ask for — limit=1&offset=2 exported one row starting
// at the third node, as if it were the entire set.
func TestGetNodeUtilizationRecs_FormatCSVIgnoresOffset(t *testing.T) {
	config.ResetForTest()
	pool := testutil.SetupTestDB(t)
	database.Pool = pool

	orgID := testutil.TestOrgID
	clusterUUID := testutil.TestClusterUUID
	seedManyNodeRecommendations(t, pool, clusterUUID, 3)

	app := setupNodeUtilEcho()

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?format=csv&limit=1&offset=2", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Header().Get("Content-Type"), "text/csv")

	reader := csv.NewReader(strings.NewReader(rec.Body.String()))
	rows, err := reader.ReadAll()
	require.NoError(t, err)
	require.Len(t, rows, 4, "a CSV export is the whole set (header + 3 nodes), not the JSON page")
}

// TestGetNodeUtilizationRecs_EmptyScopeCSVServesHeader is the empty-scope half
// of #1172's CSV window. An org with no readable cluster has nothing to page,
// but a CSV export of nothing is still a CSV: a header-only body with the CSV
// content type. Before this the branch answered a JSON list for `format=csv`,
// so a caller downloading a report received a different content type from every
// other export and had to special-case the empty result.
func TestGetNodeUtilizationRecs_EmptyScopeCSVServesHeader(t *testing.T) {
	config.ResetForTest()
	pool := testutil.SetupTestDB(t)
	database.Pool = pool

	// The org exists (the identity resolves) but holds no cluster, which is the
	// empty-scope branch, not a database failure.
	_, err := pool.Exec(context.Background(),
		`INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)

	app := setupNodeUtilEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?format=csv", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Header().Get("Content-Type"), "text/csv",
		"an empty CSV export is a CSV, not a JSON list")

	rows, readErr := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	require.NoError(t, readErr)
	require.Len(t, rows, 1, "header only: no data rows when the scope is empty")
	assert.NotEmpty(t, rows[0], "the header names the columns even with no rows")
}

// TestGetNodeUtilizationRecs_GroupedCSV is #1222: a grouped request that asks
// for CSV answers one row per cluster in the group's own columns. Before this
// the grouped branch ignored the format and served the JSON group shape with a
// 200, so a caller downloading a report received application/json.
func TestGetNodeUtilizationRecs_GroupedCSV(t *testing.T) {
	config.ResetForTest()
	pool := testutil.SetupTestDB(t)
	database.Pool = pool

	orgID := testutil.TestOrgID
	seedManyNodeRecommendations(t, pool, testutil.TestClusterUUID, 2)
	seedManyNodeRecommendations(t, pool, "44444444-4444-4444-4444-444444444444", 1)

	app := setupNodeUtilEcho()
	// limit=1 pins the other half of the contract: the export is the whole set,
	// not the JSON page the caller happened to ask for.
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?group_by[cluster]=*&format=csv&limit=1", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Header().Get(echo.HeaderContentType), "text/csv",
		"a grouped export is a CSV, not the grouped JSON body")
	assert.Contains(t, rec.Header().Get("Content-Disposition"), "node-utilization-groups")

	rows, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	require.NoError(t, err)
	require.Len(t, rows, 3, "header + two clusters: the export ignores the JSON page limit")
	assert.Equal(t, []string{
		"cluster_uuid", "count",
		"estimated_monthly_savings_value", "estimated_monthly_savings_units",
	}, rows[0])
	byCluster := map[string]string{}
	for _, row := range rows[1:] {
		byCluster[row[0]] = row[1]
	}
	assert.Equal(t, "2", byCluster[testutil.TestClusterUUID])
	assert.Equal(t, "1", byCluster["44444444-4444-4444-4444-444444444444"])
}

// TestGetNodeUtilizationRecs_EmptyScopeGroupedCSVServesGroupedHeader is the
// grouped half of the empty-scope rule (#1222). A grouped export that finds no
// cluster still answers the grouped header; falling back to the flat header
// would hand the caller a file whose columns do not match the request.
func TestGetNodeUtilizationRecs_EmptyScopeGroupedCSVServesGroupedHeader(t *testing.T) {
	config.ResetForTest()
	pool := testutil.SetupTestDB(t)
	database.Pool = pool

	// Org resolves, holds no cluster: the empty-scope branch.
	_, err := pool.Exec(context.Background(),
		`INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)

	app := setupNodeUtilEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/nodes?group_by[cluster]=*&format=csv", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Header().Get("Content-Type"), "text/csv")

	rows, readErr := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	require.NoError(t, readErr)
	require.Len(t, rows, 1, "header only: the scope holds nothing to group")
	assert.Equal(t, []string{
		"cluster_uuid", "count",
		"estimated_monthly_savings_value", "estimated_monthly_savings_units",
	}, rows[0], "an empty grouped export keeps the grouped header")
}
