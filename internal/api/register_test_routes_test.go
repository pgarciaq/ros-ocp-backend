package api

import (
	"github.com/labstack/echo/v4"

	ros_middleware "github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/reship"
)

// RegisterTestInternalRoutes mounts internal API routes (tags sync/status) for
// contract tests.
//
// It delegates to RegisterInternalRoutes (#1133), as RegisterV1RoutesForTest
// does for v1 (#961). The hand-maintained copy had already drifted: it mounted
// four of the five routes, so /internal/cost-groups/sync was invisible to the
// route census in TestOpenAPI_AllRoutesHaveSpecPaths.
func RegisterTestInternalRoutes(e *echo.Echo) {
	RegisterInternalRoutes(e.Group("/api/cost-management/v1/internal"), config.GetConfig())
}

// RegisterTestReferenceRoutes mounts reference endpoints that do not require identity middleware.
//
// notification-codes carries the query-key gate per route in production
// (RegisterPreAuthRoutes, #961): it lives outside the v1 group, so without the
// route-level gate an unknown bracket filter would be the one documented key
// form the contract does not cover. The harness mounted it bare, so a test
// that probes the gate's 400 could not see it (#1137).
func RegisterTestReferenceRoutes(e *echo.Echo) {
	e.GET("/api/cost-management/v1/recommendations/openshift/notification-codes",
		GetNotificationCodes, ros_middleware.QueryKeyGate())
}

// RegisterV1RoutesForTest mounts the same v1 recommendation routes as StartAPIServer.
// Used by OpenAPI contract tests; bhTrigger may be nil (defaults to NoopTriggerer).
//
// It delegates to RegisterV1Routes (#961): the previous hand-maintained copy had
// already drifted — it registered GetRecommendationSetListWithFallback where the
// server registers GetRecommendationSetWithFallback, and mounted a container
// detail route production does not serve.
func RegisterV1RoutesForTest(v1 *echo.Group, bhTrigger reship.Triggerer) {
	RegisterV1Routes(v1, bhTrigger)
}
