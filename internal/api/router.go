package api

import (
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/reship"
)

// nativeRecommendationRoutesActive reports whether the native engine owns the
// container recommendation routes. The native engine is now the only engine.
// The function itself is removed with the last of its call sites.
func nativeRecommendationRoutesActive() bool {
	return true
}

// RegisterInternalRoutes registers the internal platform endpoints on internal.
//
// It is the single registration site, as RegisterV1Routes is for v1 (#961):
// StartAPIServer calls it, and the contract tests call it to census the route
// set. The test copy mounted four of the five routes until #1133, so
// /internal/cost-groups/sync could never be reported as serving without a spec
// path — the next internal route added would have been invisible the same way.
func RegisterInternalRoutes(internal *echo.Group, cfg *config.Config) {
	// Tag sync is gated by ROS_TAGS_ENABLED in the handler; the body limit is
	// applied before any handler reads the body.
	internal.Use(middleware.BodyLimit(cfg.TagsSyncBodyLimit()))
	internal.POST("/tags/sync", PostTagsSync)
	internal.GET("/tags/status", GetTagsStatus)
	internal.POST("/cost-groups/sync", PostCostGroupsSync)
	internal.POST("/recalculate-savings", PostRecalculateSavings)
	internal.POST("/backfill-gpu-timeslicing", PostBackfillGPUTimeslicing)
}

// RegisterV1Routes registers every v1 recommendation route on v1.
//
// This is the single registration site: StartAPIServer calls it, and tests call
// it to census the route set (#961). Before this existed, the test copy of the
// list could drift from production, and a route census would describe routes
// the server does not serve.
//
// bhTrigger may be nil, in which case reship.DefaultTriggerer() is used.
// Registration only: background services started alongside a boot (for example
// the business-hours reship poller) stay in StartAPIServer, so a route census
// cannot start them.
func RegisterV1Routes(v1 *echo.Group, bhTrigger reship.Triggerer) {
	if bhTrigger == nil {
		bhTrigger = reship.DefaultTriggerer()
	}
	nativeRecommendationRoutes := nativeRecommendationRoutesActive()

	registerRecommendationRoutes(v1)

	// Container recommendations (list + detail) stay in this package rather than a plugin APIProvider:
	// they pair native handlers with Kruize-specific fallbacks, and Echo requires registering this
	// parameterized `/.../:recommendation-id` route after static paths and plugin routes (see below).

	// Container recommendations — native engine with Kruize fallback, or legacy-only.
	if nativeRecommendationRoutes {
		v1.GET("/recommendations/openshift", GetRecommendationSetListWithFallback)
		// The deprecated compatibility list retains its legacy response/query
		// shape, but its native-mode date window matches the canonical list.
		v1.GET("/recommendations/openshift/container", GetNativeCompatRecommendationSetList)
	} else {
		v1.GET("/recommendations/openshift", GetRecommendationSetList)
	}

	// Namespace routes are registered by namespace.APIProvider (see plugin.APIProviders).

	// Custom recommendation term settings (native engine only).
	if nativeRecommendationRoutes {
		v1.GET("/recommendations/openshift/settings/terms", GetTermSettings)
		v1.PUT("/recommendations/openshift/settings/terms", PutTermSettings)
		v1.DELETE("/recommendations/openshift/settings/terms", DeleteTermSettings)
		RegisterThresholdSettingsRoutes(v1)
		v1.GET("/recommendations/openshift/settings/idle-detection", GetIdleDetectionSettings)
		v1.PUT("/recommendations/openshift/settings/idle-detection", PutIdleDetectionSettings)
		v1.DELETE("/recommendations/openshift/settings/idle-detection", DeleteIdleDetectionSettings)
		if pluginRecommendationRoutesActive("quota") {
			v1.GET("/recommendations/openshift/settings/quota", GetQuotaSettings)
			v1.PUT("/recommendations/openshift/settings/quota", PutQuotaSettings)
			v1.DELETE("/recommendations/openshift/settings/quota", DeleteQuotaSettings)
		}
		if pluginRecommendationRoutesActive("cluster-quota") {
			v1.GET("/recommendations/openshift/settings/cluster-quota", GetClusterQuotaSettings)
			v1.PUT("/recommendations/openshift/settings/cluster-quota", PutClusterQuotaSettings)
			v1.DELETE("/recommendations/openshift/settings/cluster-quota", DeleteClusterQuotaSettings)
		}
		if pluginRecommendationRoutesActive("vm") {
			v1.GET("/recommendations/openshift/settings/vm", GetVMSettings)
			v1.PUT("/recommendations/openshift/settings/vm", PutVMSettings)
			v1.DELETE("/recommendations/openshift/settings/vm", DeleteVMSettings)
			v1.GET("/recommendations/openshift/settings/vm/terms", GetVMTermSettings)
			v1.PUT("/recommendations/openshift/settings/vm/terms", PutVMTermSettings)
			v1.DELETE("/recommendations/openshift/settings/vm/terms", DeleteVMTermSettings)
		}
		if pluginRecommendationRoutesActive("hcp") {
			v1.GET("/recommendations/openshift/settings/hcp-correlation", GetHCPCorrelationSettings)
			v1.PUT("/recommendations/openshift/settings/hcp-correlation", PutHCPCorrelationSettings)
			v1.DELETE("/recommendations/openshift/settings/hcp-correlation", DeleteHCPCorrelationSettings)
		}
		v1.GET("/recommendations/openshift/settings/capabilities", GetCapabilities)
	}

	if nativeRecommendationRoutes && businessHoursRoutesActive() {
		bhHandler := NewBusinessHoursSettingsHandler(bhTrigger)
		RegisterBusinessHoursRoutes(v1, bhHandler)
	}

	// Historical tracking and quality metrics (native engine only).
	if nativeRecommendationRoutes {
		v1.GET("/recommendations/openshift/history", GetRecommendationHistory)
		v1.GET("/recommendations/openshift/quality", GetRecommendationQuality)
		v1.GET("/recommendations/openshift/quality/containers", GetRecommendationQuality)
		v1.GET("/recommendations/openshift/quality/summary", GetRecommendationQualitySummary)
		v1.GET("/recommendations/openshift/quality/pvcs", GetPVCRecommendationQuality)
		v1.GET("/recommendations/openshift/quality/vms", GetVMRecommendationQuality)
		v1.GET("/recommendations/openshift/quality/gpu", GetGPUMIGRecommendationQuality)
		v1.GET("/recommendations/openshift/quality/snapshots", GetSnapshotRecommendationQuality)
	}

	// GPU / node utilization routes are registered by gpu/node APIProvider plugins.

	// Workload types metadata (native engine only).
	if nativeRecommendationRoutes {
		v1.GET("/recommendations/openshift/workload-types", GetWorkloadTypes)
	}

	// Fleet-level summary (native engine only).
	if nativeRecommendationRoutes {
		v1.GET("/recommendations/openshift/fleet-summary", GetFleetSummary)
		v1.GET("/recommendations/openshift/savings-summary", GetFleetSavingsSummary)
		// Cluster list and detail (#978). Both are static segments under
		// `/openshift/`, so they must be registered before the parameterized
		// `/:recommendation-id` route below; Echo prefers the static match.
		v1.GET("/recommendations/openshift/clusters", GetClusterList)
		v1.GET("/recommendations/openshift/clusters/:cluster", GetClusterDetail)
	}

	// Fleet heatmap (native engine + visual insights).
	if nativeRecommendationRoutes && config.VisualInsightsEnabled() {
		v1.GET("/recommendations/openshift/fleet-heatmap", GetFleetHeatmap)
	}

	// Plugin-provided routes ([plugin.APIProviders] returns individually enabled plugins,
	// without Kruize mutual exclusivity). The disabled-plugin guards below read the same
	// registry, so a plugin never registers beside its own 404 (#1172).
	for _, ap := range plugin.APIProviders() {
		ap.RegisterRoutes(v1)
	}

	registerDisabledPluginRouteGuards(v1)
	registerConfigGatedRouteGuards(v1)

	// Visual insights endpoints (native engine only, gated by ROS_VISUAL_INSIGHTS_ENABLED).
	visualInsightsActive := nativeRecommendationRoutes && config.VisualInsightsEnabled()
	if visualInsightsActive {
		v1.GET("/recommendations/openshift/containers/:recommendation-id/oom-timeline", GetOOMTimeline)
		if pluginRecommendationRoutesActive("quota") {
			v1.GET("/recommendations/openshift/quota/:quota-id/trend", GetQuotaTrend)
		}
	}

	// Parameterized container recommendation detail — after static paths and plugin routes (ordering; see note above).
	if nativeRecommendationRoutes {
		v1.GET("/recommendations/openshift/:recommendation-id", GetRecommendationSetWithFallback)
	} else {
		v1.GET("/recommendations/openshift/:recommendation-id", GetRecommendationSet)
	}
}
