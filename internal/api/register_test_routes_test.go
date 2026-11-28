package api

import (
	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/reship"
)

// RegisterTestInternalRoutes mounts internal API routes (tags sync/status) for contract tests.
func RegisterTestInternalRoutes(e *echo.Echo) {
	internal := e.Group("/api/cost-management/v1/internal")
	internal.POST("/tags/sync", PostTagsSync)
	internal.GET("/tags/status", GetTagsStatus)
	internal.POST("/recalculate-savings", PostRecalculateSavings)
	internal.POST("/backfill-gpu-timeslicing", PostBackfillGPUTimeslicing)
}

// RegisterTestReferenceRoutes mounts reference endpoints that do not require identity middleware.
func RegisterTestReferenceRoutes(e *echo.Echo) {
	e.GET("/api/cost-management/v1/recommendations/openshift/notification-codes", GetNotificationCodes)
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
