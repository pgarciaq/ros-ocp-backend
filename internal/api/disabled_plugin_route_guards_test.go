package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"

	ros_middleware "github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func TestRegisterDisabledPluginRouteGuards_GPUDisabled_Returns404(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "container")
	config.ResetForTest()
	_ = config.GetConfig()

	e := echo.New()
	v1 := e.Group("/api/cost-management/v1")
	registerDisabledPluginRouteGuards(v1)

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/gpu", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	require.Equal(t, http.StatusNotFound, rec.Code)

	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "not_found", body["status"])
	msg, ok := body["message"].(string)
	require.True(t, ok)
	require.Contains(t, msg, "plugin 'gpu' is not enabled")
}

func TestDisabledPlugin_DELETE_VMSettings_Returns404(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "vm")
	config.ResetForTest()
	_ = config.GetConfig()

	e := echo.New()
	v1 := e.Group("/api/cost-management/v1")
	registerDisabledPluginRouteGuards(v1)

	req := httptest.NewRequest(http.MethodDelete, "/api/cost-management/v1/recommendations/openshift/settings/vm", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	require.Equal(t, http.StatusNotFound, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "not_found", body["status"])
	require.Contains(t, body["message"].(string), "plugin 'vm' is not enabled")
}

func TestDisabledPlugin_DELETE_VMTerms_Returns404(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "vm")
	config.ResetForTest()
	_ = config.GetConfig()

	e := echo.New()
	v1 := e.Group("/api/cost-management/v1")
	registerDisabledPluginRouteGuards(v1)

	req := httptest.NewRequest(http.MethodDelete, "/api/cost-management/v1/recommendations/openshift/settings/vm/terms", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	require.Equal(t, http.StatusNotFound, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "not_found", body["status"])
	require.Contains(t, body["message"].(string), "plugin 'vm' is not enabled")
}

func TestDisabledPlugin_DELETE_Snapshot_Returns404(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "container")
	config.ResetForTest()
	_ = config.GetConfig()

	e := echo.New()
	v1 := e.Group("/api/cost-management/v1")
	registerDisabledPluginRouteGuards(v1)

	req := httptest.NewRequest(http.MethodDelete, "/api/cost-management/v1/recommendations/openshift/settings/snapshot", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	require.Equal(t, http.StatusNotFound, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "not_found", body["status"])
	require.Contains(t, body["message"].(string), "plugin 'snapshot' is not enabled")
}

func TestRegisterDisabledPluginRouteGuards_VMDisabled_Returns404(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "vm")
	config.ResetForTest()
	_ = config.GetConfig()

	e := echo.New()
	v1 := e.Group("/api/cost-management/v1")
	registerDisabledPluginRouteGuards(v1)

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/vm", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	require.Equal(t, http.StatusNotFound, rec.Code)

	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "not_found", body["status"])
	msg, ok := body["message"].(string)
	require.True(t, ok)
	require.Contains(t, msg, "plugin 'vm' is not enabled")
}

func TestBusinessHoursDisabled_Routes404(t *testing.T) {
	t.Setenv("ROS_BUSINESS_HOURS_ENABLED", "false")
	t.Setenv("ROS_ENABLED_PLUGINS", "container")
	config.ResetForTest()
	_ = config.GetConfig()

	e := echo.New()
	v1 := e.Group("/api/cost-management/v1")
	registerBusinessHoursRouteGuards(v1)

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/cost-management/v1/recommendations/openshift/settings/business-hours"},
		{http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/business-hours"},
		{http.MethodDelete, "/api/cost-management/v1/recommendations/openshift/settings/business-hours"},
		{http.MethodGet, "/api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/550e8400-e29b-41d4-a716-446655440000"},
		{http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/550e8400-e29b-41d4-a716-446655440000"},
		{http.MethodDelete, "/api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/550e8400-e29b-41d4-a716-446655440000"},
		{http.MethodGet, "/api/cost-management/v1/recommendations/openshift/settings/business-hours/clusters/550e8400-e29b-41d4-a716-446655440000/namespaces/openshift-console"},
	}

	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)

			require.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())

			var body map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			require.Equal(t, "not_found", body["status"])
			msg, ok := body["message"].(string)
			require.True(t, ok)
			require.Contains(t, msg, "plugin 'business-hours' is not enabled")
		})
	}
}

func TestBusinessHoursEnabled_RouteGuardsNotRegistered(t *testing.T) {
	t.Setenv("ROS_BUSINESS_HOURS_ENABLED", "true")
	t.Setenv("ROS_ENABLED_PLUGINS", "container")
	config.ResetForTest()
	_ = config.GetConfig()

	e := echo.New()
	v1 := e.Group("/api/cost-management/v1")
	registerBusinessHoursRouteGuards(v1)

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/settings/business-hours", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	require.Equal(t, http.StatusNotFound, rec.Code)
	// No guard handler — Echo default 404, not plugin disabled JSON.
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.NotEqual(t, "not_found", body["status"])
}

// #1065: the namespace list/detail used to be registered unconditionally by
// registerRecommendationRoutes as well as by namespace.APIProvider, so
// disabling the plugin left them answering 200 from the legacy handlers while
// ingestion and processing for the plugin were off. The legacy registration is
// gone and the guard covers every prefix the provider registers — including the
// fall-through to /recommendations/openshift/:recommendation-id, which would
// otherwise answer 400 ("namespace" is not a UUID) instead of the contract's
// 404.
func TestDisabledPlugin_NamespaceRoutes_Return404NotLegacyHandlers(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "container")
	config.ResetForTest()
	_ = config.GetConfig()

	e := echo.New()
	v1 := e.Group("/api/cost-management/v1")
	// Identity middleware so the pre-fix route reaches the legacy handler
	// instead of stopping at 401: the defect is the legacy response, not the
	// route's existence.
	v1.Use(ros_middleware.Identity)
	registerRecommendationRoutes(v1)
	registerDisabledPluginRouteGuards(v1)

	for _, path := range []string{
		"/api/cost-management/v1/recommendations/openshift/namespace",
		"/api/cost-management/v1/recommendations/openshift/namespace/550e8400-e29b-41d4-a716-446655440000",
		"/api/cost-management/v1/recommendations/openshift/namespaces",
		"/api/cost-management/v1/recommendations/openshift/namespaces/550e8400-e29b-41d4-a716-446655440000",
		"/api/cost-management/v1/openshift/namespace/recommendations",
	} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("X-Rh-Identity", makeAPIIdentityHeader(t, testutil.TestOrgID))
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)

			require.Equal(t, http.StatusNotFound, rec.Code,
				"a disabled namespace plugin must 404 its routes, not serve the legacy handlers; body: %s", rec.Body.String())
			var body map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			require.Equal(t, "not_found", body["status"])
			require.Contains(t, body["message"].(string), "plugin 'namespace' is not enabled")
		})
	}
}
