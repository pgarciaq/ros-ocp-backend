package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	ros_middleware "github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestGetNativeRecommendationSet_DetailDurationFollowsTermConfig is #1155's
// regression: duration_in_hours on a detail term is the window the p95 was
// computed over, so it must follow the effective term config.
//
// Pre-fix both builders read a fixed 24/168/360 map, so this reads
// medium=168 and long=360. The two overridden terms land on different values
// (240 and 504) and short stays at its default, so a test that read one term's
// window for another, or replaced the whole map with one number, cannot pass.
func TestGetNativeRecommendationSet_DetailDurationFollowsTermConfig(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.DB = testutil.OpenTestGORM(pool)
	t.Cleanup(func() { database.DB = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'test-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	// 20 days ending yesterday, so the 15-day long window holds the 7 days its
	// min_data_days asks for and every term is emitted.
	start := testutil.RecentStart().AddDate(0, 0, -13)
	testutil.SeedDigestSeriesFrom(t, pool, start, 20, 200, 10, 524288, 1024)
	end := start.AddDate(0, 0, 19)
	recs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
	require.NoError(t, err)
	require.NotEmpty(t, recs)
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	t.Setenv("ROS_TERMS_CONTAINER_MEDIUM_WINDOW_DAYS", "10")
	t.Setenv("ROS_TERMS_CONTAINER_LONG_WINDOW_DAYS", "21")
	engine.InvalidateTermCache(testutil.TestOrgID, "container")
	t.Cleanup(func() { engine.InvalidateTermCache(testutil.TestOrgID, "container") })

	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.GET("/recommendations/openshift", api.GetNativeRecommendationSetList)
	v1.GET("/recommendations/openshift/:recommendation-id", api.GetNativeRecommendationSet)

	identityHeader := makeIdentityHeader(testutil.TestOrgID)

	listReq := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift", nil)
	listReq.Header.Set("X-Rh-Identity", identityHeader)
	listRec := httptest.NewRecorder()
	app.ServeHTTP(listRec, listReq)
	require.Equal(t, http.StatusOK, listRec.Code, "body: %s", listRec.Body.String())

	var listResp struct {
		Data []model.DetailResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(listRec.Body.Bytes(), &listResp))
	require.NotEmpty(t, listResp.Data)

	detailReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/"+listResp.Data[0].ID, nil)
	detailReq.Header.Set("X-Rh-Identity", identityHeader)
	detailRec := httptest.NewRecorder()
	app.ServeHTTP(detailRec, detailReq)
	require.Equal(t, http.StatusOK, detailRec.Code, "body: %s", detailRec.Body.String())

	var detail model.DetailResponse
	require.NoError(t, json.Unmarshal(detailRec.Body.Bytes(), &detail))
	terms := detail.Recommendations.RecommendationTerms
	require.Contains(t, terms, "short_term", "detail must carry the short term")
	require.Contains(t, terms, "medium_term", "detail must carry the medium term")
	require.Contains(t, terms, "long_term", "detail must carry the long term")

	assert.Equal(t, 24.0, terms["short_term"].DurationInHours,
		"short_term keeps its shipped 1-day window")
	assert.Equal(t, 240.0, terms["medium_term"].DurationInHours,
		"medium_term reports the effective 10-day window, not the shipped 168-hour default")
	assert.Equal(t, 504.0, terms["long_term"].DurationInHours,
		"long_term reports the effective 21-day window, not the shipped 360-hour default")
}

// TestGetNamespaceRecommendations_MetaFollowsNamespaceTermConfig covers the
// other half of #1155's family read: the namespace list reported a duration and
// a min-data gate from the *container* family, so a namespace override could
// never move either. The namespace recommender resolves the namespace family
// (engine/recommend_namespace.go), so the API must too.
//
// Pre-fix this reads 3 (container medium min_data) instead of 5.
func TestGetNamespaceRecommendations_MetaFollowsNamespaceTermConfig(t *testing.T) {
	orgID := "org-ns-terms-" + uuid.New().String()[:8]
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	initNamespaceTestGORM(t, pool)
	t.Cleanup(func() { database.Pool = nil })

	ctx := context.Background()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'ns-terms-cluster', 1, NOW()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	insertNativeNamespaceRec(t, orgID, "terms-ns", false)
	require.NoError(t, model.RefreshOrgNamespaceKeys(ctx, pool, orgID))

	t.Setenv("ROS_TERMS_NAMESPACE_MEDIUM_MIN_DATA_DAYS", "5")
	engine.InvalidateTermCache(orgID, "namespace")
	t.Cleanup(func() { engine.InvalidateTermCache(orgID, "namespace") })

	app := setupNamespaceListEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/namespaces?filter[term]=medium_term", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp struct {
		Meta struct {
			MinDataDays int `json:"min_data_days"`
		} `json:"meta"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, 5, resp.Meta.MinDataDays,
		"the namespace list's min_data_days must follow the namespace family's effective terms")
}
