package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	ros_middleware "github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1090: the PVC and snapshot routes must label a cluster with its farm alias
// on the flat list, on the detail, in grouped-by-cluster rows and in the CSVs —
// the same way the VM routes do since #1003. The UUID keeps travelling with the
// label because it is what filters and drill-downs send back, and a cluster with
// no `clusters` row must still render (UUID as its own label) rather than break
// or blank the column.
//
// Each test below is written to fail on the pre-#1090 behaviour for its own
// reason: the alias field absent, the grouped rows ordered by UUID instead of
// the displayed label, or a page walk that skips a group when two clusters share
// an alias.

func insertClusterAlias(t *testing.T, clusterUUID, alias string, reportedAt string) {
	t.Helper()
	ctx := context.Background()
	pool := database.GetPool()
	_, err := pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, $2, 'alias-test', $3::timestamptz)
		ON CONFLICT (tenant_id, source_id, cluster_uuid, cluster_alias) DO NOTHING`,
		clusterUUID, alias, reportedAt,
	)
	require.NoError(t, err)
}

func setupPVCClusterAliasEcho() *echo.Echo {
	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.GET("/recommendations/openshift/pvcs", api.GetPVCRecommendations)
	v1.GET("/recommendations/openshift/pvcs/detail", api.GetPVCRecommendationDetail)
	return app
}

func getPVCPage(t *testing.T, app *echo.Echo, orgID, query string) api.PVCRecommendationListResponse {
	t.Helper()
	req := httptest.NewRequest(
		http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/pvcs?"+query,
		nil,
	)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp api.PVCRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp
}

func TestGetPVCRecommendations_ClusterAliasOnListAndDetail(t *testing.T) {
	orgID := "org-pvc-alias-" + uuid.New().String()[:8]
	knownCluster := testutil.TestClusterUUID                 // seeded with alias "pvc-test"
	unknownCluster := "550e8400-e29b-41d4-a716-4466554400a0" // no clusters row
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedPVCRecCluster(t, orgID)
	insertPVCRecommendationWithSavings(t, orgID, knownCluster, "apps", "pvc-known", 100)
	insertPVCRecommendationWithSavings(t, orgID, unknownCluster, "apps", "pvc-unknown", 200)

	app := setupPVCClusterAliasEcho()
	resp := getPVCPage(t, app, orgID, "limit=20")
	require.Equal(t, 2, resp.Meta.Count, "the alias join must not multiply base rows")
	require.Len(t, resp.Data, 2)

	byUUID := map[string]api.PVCRecommendationResponse{}
	for _, item := range resp.Data {
		byUUID[item.ClusterUUID] = item
	}
	require.Contains(t, byUUID, knownCluster)
	assert.Equal(t, "pvc-test", byUUID[knownCluster].ClusterAlias)
	require.Contains(t, byUUID, unknownCluster)
	assert.Equal(t, unknownCluster, byUUID[unknownCluster].ClusterAlias,
		"a cluster with no ingest row is labelled by its UUID")
	assert.Equal(t, unknownCluster, byUUID[unknownCluster].ClusterUUID,
		"the UUID must stay on the row for filtering")

	detailURL := "/api/cost-management/v1/recommendations/openshift/pvcs/detail" +
		"?cluster_uuid=" + knownCluster + "&namespace=apps&persistentvolumeclaim=pvc-known"
	req := httptest.NewRequest(http.MethodGet, detailURL, nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var detail api.PVCRecommendationDetailResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	require.Contains(t, detail.Terms, "medium")
	assert.Equal(t, "pvc-test", detail.ClusterAlias, "the detail summary carries the label the header shows")
	assert.Equal(t, knownCluster, detail.ClusterUUID)
	assert.Equal(t, "pvc-test", detail.Terms["medium"].ClusterAlias)
}

func TestGetPVCRecommendations_ClusterAliasNewestRowWins(t *testing.T) {
	orgID := "org-pvc-alias-newest-" + uuid.New().String()[:8]
	clusterUUID := "550e8400-e29b-41d4-a716-4466554400a1"
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedPVCRecCluster(t, orgID)
	// Two ingest rows for one UUID: clusters has no UNIQUE(org_id, cluster_uuid),
	// so the handler must pick one deterministically and still return one row.
	insertClusterAlias(t, clusterUUID, "renamed-cluster-old", "2026-01-01 00:00:00+00")
	insertClusterAlias(t, clusterUUID, "renamed-cluster", "2026-06-01 00:00:00+00")
	insertPVCRecommendationWithSavings(t, orgID, clusterUUID, "apps", "pvc-renamed", 100)

	app := setupPVCClusterAliasEcho()
	resp := getPVCPage(t, app, orgID, "limit=20")
	require.Equal(t, 1, resp.Meta.Count, "a duplicate clusters row must not fan out the list")
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "renamed-cluster", resp.Data[0].ClusterAlias)
	assert.Equal(t, clusterUUID, resp.Data[0].ClusterUUID)
}

func TestGetPVCRecommendations_GroupByClusterOrdersByAlias(t *testing.T) {
	orgID := "org-pvc-alias-order-" + uuid.New().String()[:8]
	// UUID ascending order is low-alias-last: the labels deliberately invert it,
	// so a response still ordered by UUID shows up here.
	lowUUID := "550e8400-e29b-41d4-a716-4466554400b0"
	highUUID := "550e8400-e29b-41d4-a716-4466554400b1"
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedPVCRecCluster(t, orgID)
	insertClusterAlias(t, lowUUID, "zulu-cluster", "2026-06-01 00:00:00+00")
	insertClusterAlias(t, highUUID, "alpha-cluster", "2026-06-01 00:00:00+00")
	insertPVCRecommendationWithSavings(t, orgID, lowUUID, "apps", "pvc-low", 100)
	insertPVCRecommendationWithSavings(t, orgID, highUUID, "apps", "pvc-high", 200)

	app := setupPVCClusterAliasEcho()
	resp := getPVCPage(t, app, orgID, "group_by[cluster]=*&limit=20")
	require.Equal(t, 2, resp.Meta.Count)
	require.Len(t, resp.Data, 2)

	assert.Equal(t, highUUID, resp.Data[0].ClusterUUID, "alias order puts alpha-cluster first")
	assert.Equal(t, "alpha-cluster", resp.Data[0].ClusterAlias)
	assert.Equal(t, lowUUID, resp.Data[1].ClusterUUID)
	assert.Equal(t, "zulu-cluster", resp.Data[1].ClusterAlias)
}

func TestGetPVCRecommendations_GroupByClusterSharedAliasPageWalk(t *testing.T) {
	orgID := "org-pvc-alias-walk-" + uuid.New().String()[:8]
	clusterA := "550e8400-e29b-41d4-a716-4466554400c0"
	clusterB := "550e8400-e29b-41d4-a716-4466554400c1"
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedPVCRecCluster(t, orgID)
	// One alias, two clusters: the label alone is not a unique position, so a
	// seek that cut on it without the UUID tiebreak would skip or repeat a page.
	insertClusterAlias(t, clusterA, "shared-alias", "2026-06-01 00:00:00+00")
	insertClusterAlias(t, clusterB, "shared-alias", "2026-06-01 00:00:00+00")
	insertPVCRecommendationWithSavings(t, orgID, clusterA, "apps", "pvc-a", 100)
	insertPVCRecommendationWithSavings(t, orgID, clusterB, "apps", "pvc-b", 200)

	app := setupPVCClusterAliasEcho()
	seen := map[string]int{}
	var labels []string
	query := "group_by[cluster]=*&limit=1"
	for page := 0; page < 5; page++ {
		resp := getPVCPage(t, app, orgID, query)
		for _, item := range resp.Data {
			seen[item.ClusterUUID]++
			labels = append(labels, item.ClusterAlias)
		}
		if !resp.Meta.HasNext {
			break
		}
		require.NotEmpty(t, resp.Meta.NextCursor)
		query = "group_by[cluster]=*&limit=1&after=" + url.QueryEscape(resp.Meta.NextCursor)
	}

	require.Len(t, seen, 2, "both shared-alias clusters must appear across the walk")
	assert.Equal(t, 1, seen[clusterA], "cluster A appeared exactly once")
	assert.Equal(t, 1, seen[clusterB], "cluster B appeared exactly once")
	assert.Equal(t, []string{"shared-alias", "shared-alias"}, labels)
}

func setupSnapshotClusterAliasEcho() *echo.Echo {
	return setupSnapshotRecsEcho()
}

func getSnapshotPage(t *testing.T, app *echo.Echo, orgID, query string) api.SnapshotRecommendationListResponse {
	t.Helper()
	req := httptest.NewRequest(
		http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/snapshots?"+query,
		nil,
	)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp api.SnapshotRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp
}

func TestGetSnapshotRecommendations_ClusterAliasOnList(t *testing.T) {
	orgID := "org-snap-alias-" + uuid.New().String()[:8]
	knownCluster := testutil.TestClusterUUID                 // seeded with alias "snap-test"
	unknownCluster := "550e8400-e29b-41d4-a716-4466554400d0" // no clusters row
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedSnapshotRecCluster(t, orgID)
	insertSnapshotRecommendation(t, orgID, knownCluster, "apps", "snap-known", "orphaned", 14)
	insertSnapshotRecommendation(t, orgID, unknownCluster, "apps", "snap-unknown", "orphaned", 14)

	app := setupSnapshotClusterAliasEcho()
	resp := getSnapshotPage(t, app, orgID, "limit=20")
	require.Equal(t, 2, resp.Meta.Count, "the alias join must not multiply base rows")
	require.Len(t, resp.Data, 2)

	byUUID := map[string]api.SnapshotRecommendationResponse{}
	for _, item := range resp.Data {
		byUUID[item.ClusterUUID] = item
	}
	require.Contains(t, byUUID, knownCluster)
	assert.Equal(t, "snap-test", byUUID[knownCluster].ClusterAlias)
	require.Contains(t, byUUID, unknownCluster)
	assert.Equal(t, unknownCluster, byUUID[unknownCluster].ClusterAlias)
}

func TestGetSnapshotRecommendations_GroupByClusterOrdersByAlias(t *testing.T) {
	orgID := "org-snap-alias-order-" + uuid.New().String()[:8]
	lowUUID := "550e8400-e29b-41d4-a716-4466554400e0"
	highUUID := "550e8400-e29b-41d4-a716-4466554400e1"
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedSnapshotRecCluster(t, orgID)
	insertClusterAlias(t, lowUUID, "zulu-cluster", "2026-06-01 00:00:00+00")
	insertClusterAlias(t, highUUID, "alpha-cluster", "2026-06-01 00:00:00+00")
	insertSnapshotRecommendationWithCost(t, orgID, lowUUID, "apps", "snap-low", "orphaned", 14, 100)
	insertSnapshotRecommendationWithCost(t, orgID, highUUID, "apps", "snap-high", "orphaned", 14, 200)

	app := setupSnapshotClusterAliasEcho()
	resp := getSnapshotPage(t, app, orgID, "group_by[cluster]=*&limit=20")
	require.Equal(t, 2, resp.Meta.Count)
	require.Len(t, resp.Data, 2)

	assert.Equal(t, highUUID, resp.Data[0].ClusterUUID, "alias order puts alpha-cluster first")
	assert.Equal(t, "alpha-cluster", resp.Data[0].ClusterAlias)
	assert.Equal(t, lowUUID, resp.Data[1].ClusterUUID)
	assert.Equal(t, "zulu-cluster", resp.Data[1].ClusterAlias)
}

func TestGetSnapshotRecommendations_GroupByClusterSharedAliasPageWalk(t *testing.T) {
	orgID := "org-snap-alias-walk-" + uuid.New().String()[:8]
	clusterA := "550e8400-e29b-41d4-a716-4466554400f0"
	clusterB := "550e8400-e29b-41d4-a716-4466554400f1"
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	seedSnapshotRecCluster(t, orgID)
	insertClusterAlias(t, clusterA, "shared-alias", "2026-06-01 00:00:00+00")
	insertClusterAlias(t, clusterB, "shared-alias", "2026-06-01 00:00:00+00")
	insertSnapshotRecommendationWithCost(t, orgID, clusterA, "apps", "snap-a", "orphaned", 14, 100)
	insertSnapshotRecommendationWithCost(t, orgID, clusterB, "apps", "snap-b", "orphaned", 14, 200)

	app := setupSnapshotClusterAliasEcho()
	seen := map[string]int{}
	var labels []string
	query := "group_by[cluster]=*&limit=1"
	for page := 0; page < 5; page++ {
		resp := getSnapshotPage(t, app, orgID, query)
		for _, item := range resp.Data {
			seen[item.ClusterUUID]++
			labels = append(labels, item.ClusterAlias)
		}
		if !resp.Meta.HasNext {
			break
		}
		require.NotEmpty(t, resp.Meta.NextCursor)
		query = "group_by[cluster]=*&limit=1&after=" + url.QueryEscape(resp.Meta.NextCursor)
	}

	require.Len(t, seen, 2, "both shared-alias clusters must appear across the walk")
	assert.Equal(t, 1, seen[clusterA], "cluster A appeared exactly once")
	assert.Equal(t, 1, seen[clusterB], "cluster B appeared exactly once")
	assert.Equal(t, []string{"shared-alias", "shared-alias"}, labels)
}
