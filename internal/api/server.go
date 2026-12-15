package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/labstack/echo-contrib/echoprometheus"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"github.com/sirupsen/logrus"

	ros_middleware "github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	"github.com/redhatinsights/ros-ocp-backend/internal/asyncjobs"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	rosdebug "github.com/redhatinsights/ros-ocp-backend/internal/debug"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/reship"
)

var log *logrus.Entry = logging.GetLogger()
var cfg *config.Config = config.GetConfig()

func registerRecommendationRoutes(v1 *echo.Group) {
	// Legacy container routes (retained for backward compatibility)
	v1.GET("/recommendations/openshift", GetRecommendationSetList)
	v1.GET("/recommendations/openshift/:recommendation-id", GetRecommendationSet)

	// New container routes
	v1.GET("/recommendations/openshift/container", GetRecommendationSetList)
	v1.GET("/recommendations/openshift/container/:recommendation-id", GetRecommendationSet)

	// Project/Namespace routes are registered by namespace.APIProvider, which is
	// what makes them disappear when the plugin is disabled. They used to be
	// registered here as well, unconditionally, so disabling the plugin left the
	// list and detail answering 200 from the legacy handlers while ingestion and
	// processing for it were off (#1065).
}

const businessHoursPluginName = "business-hours"

// pluginRecommendationRoutesActive reports whether a plugin's HTTP surface is
// live, and therefore whether the disabled-plugin guards below answer instead and
// whether the served spec may advertise its paths.
//
// It asks the plugin the same question route registration asks
// ([plugin.APIProviders] keeps a plugin whose own Enabled is true), so a plugin
// never registers beside its own 404 stub, and the served spec never advertises a
// path this process 404s (#1172).
//
// It used to answer false for every plugin whenever Kruize was enabled, which is
// not the same gate. The registry enables each plugin by its own Enabled(), and
// namespace stays mounted beside Kruize for UI parity during migration
// (ADR-0247), while this helper read "Kruize ⇒ false" for it. Echo matches a
// parameter route before a guard's wildcard, so a Kruize-only allowlist — the
// only runnable Kruize configuration, since kruize beside a native plugin is a
// fatal startup error — answered 404 for the namespace list while the plugin's
// own detail route answered: one plugin, both disabled and serving.
func pluginRecommendationRoutesActive(pluginName string) bool {
	if pluginName == businessHoursPluginName {
		return config.BusinessHoursFeatureEnabled()
	}
	// Ask the plugin object, not the raw allowlist: a plugin may stay live in
	// Kruize mode (namespace, ADR-0247) and a core-handler plugin such as
	// container has no APIProvider to consult.
	for _, p := range plugin.All() {
		if p.Name() == pluginName {
			return p.Enabled()
		}
	}
	return plugin.EnabledFor(pluginName)
}

// businessHoursRoutesActive reports whether business-hours settings routes should be registered.
func businessHoursRoutesActive() bool {
	return pluginRecommendationRoutesActive(businessHoursPluginName)
}

func disabledPluginRoute404(pluginName string) echo.HandlerFunc {
	return func(c echo.Context) error {
		return c.JSON(http.StatusNotFound, echo.Map{
			"status":  "not_found",
			"message": fmt.Sprintf("plugin '%s' is not enabled", pluginName),
		})
	}
}

// registerDisabledPluginRouteGuards installs 404 handlers for plugin URL prefixes when the plugin
// does not register real routes, so requests do not fall through to /recommendations/openshift/:recommendation-id
// (which treats e.g. "gpu" as a UUID and returns 400). ADR-0168.
func registerDisabledPluginRouteGuards(v1 *echo.Group) {
	if !pluginRecommendationRoutesActive("gpu") {
		v1.GET("/recommendations/openshift/gpu", disabledPluginRoute404("gpu"))
		v1.GET("/recommendations/openshift/gpu/*", disabledPluginRoute404("gpu"))
	}
	if !pluginRecommendationRoutesActive("node") {
		v1.GET("/recommendations/openshift/nodes", disabledPluginRoute404("node"))
		v1.GET("/recommendations/openshift/nodes/*", disabledPluginRoute404("node"))
		// machinesets is a single segment, and hourly-utilization sits under the
		// singular /node prefix; without guards both fell through to
		// /:recommendation-id and answered 400 "bad recommendation_id" instead of
		// the documented 404 (#1137).
		v1.GET("/recommendations/openshift/node/*", disabledPluginRoute404("node"))
		v1.GET("/recommendations/openshift/machinesets", disabledPluginRoute404("node"))
	}
	if !pluginRecommendationRoutesActive("pvc") {
		v1.GET("/recommendations/openshift/pvcs", disabledPluginRoute404("pvc"))
		v1.GET("/recommendations/openshift/pvcs/*", disabledPluginRoute404("pvc"))
	}
	if !pluginRecommendationRoutesActive("snapshot") {
		v1.GET("/recommendations/openshift/snapshots", disabledPluginRoute404("snapshot"))
		v1.GET("/recommendations/openshift/snapshots/*", disabledPluginRoute404("snapshot"))
		v1.GET("/recommendations/openshift/settings/snapshot", disabledPluginRoute404("snapshot"))
		v1.PUT("/recommendations/openshift/settings/snapshot", disabledPluginRoute404("snapshot"))
		v1.DELETE("/recommendations/openshift/settings/snapshot", disabledPluginRoute404("snapshot"))
		v1.DELETE("/recommendations/openshift/settings/snapshot/cost-rate", disabledPluginRoute404("snapshot"))
	}
	if !pluginRecommendationRoutesActive("quota") {
		v1.GET("/recommendations/openshift/quota", disabledPluginRoute404("quota"))
		v1.GET("/recommendations/openshift/quota/*", disabledPluginRoute404("quota"))
		v1.GET("/recommendations/openshift/settings/quota", disabledPluginRoute404("quota"))
		v1.PUT("/recommendations/openshift/settings/quota", disabledPluginRoute404("quota"))
		v1.DELETE("/recommendations/openshift/settings/quota", disabledPluginRoute404("quota"))
	}
	if !pluginRecommendationRoutesActive("cluster-quota") {
		v1.GET("/recommendations/openshift/cluster-quota", disabledPluginRoute404("cluster-quota"))
		v1.GET("/recommendations/openshift/cluster-quota/*", disabledPluginRoute404("cluster-quota"))
		v1.GET("/recommendations/openshift/settings/cluster-quota", disabledPluginRoute404("cluster-quota"))
		v1.PUT("/recommendations/openshift/settings/cluster-quota", disabledPluginRoute404("cluster-quota"))
		v1.DELETE("/recommendations/openshift/settings/cluster-quota", disabledPluginRoute404("cluster-quota"))
	}
	if !pluginRecommendationRoutesActive("vm") {
		v1.GET("/recommendations/openshift/vm", disabledPluginRoute404("vm"))
		v1.GET("/recommendations/openshift/vm/*", disabledPluginRoute404("vm"))
		v1.GET("/recommendations/openshift/vms", disabledPluginRoute404("vm"))
		v1.GET("/recommendations/openshift/vms/*", disabledPluginRoute404("vm"))
		v1.GET("/recommendations/openshift/instance-types", disabledPluginRoute404("vm"))
		v1.GET("/recommendations/openshift/settings/vm", disabledPluginRoute404("vm"))
		v1.PUT("/recommendations/openshift/settings/vm", disabledPluginRoute404("vm"))
		v1.DELETE("/recommendations/openshift/settings/vm", disabledPluginRoute404("vm"))
		v1.GET("/recommendations/openshift/settings/vm/terms", disabledPluginRoute404("vm"))
		v1.PUT("/recommendations/openshift/settings/vm/terms", disabledPluginRoute404("vm"))
		v1.DELETE("/recommendations/openshift/settings/vm/terms", disabledPluginRoute404("vm"))
	}
	if !pluginRecommendationRoutesActive("hcp") {
		v1.GET("/recommendations/openshift/hcp", disabledPluginRoute404("hcp"))
		v1.GET("/recommendations/openshift/hcp/*", disabledPluginRoute404("hcp"))
		v1.GET("/recommendations/openshift/settings/hcp-correlation", disabledPluginRoute404("hcp"))
		v1.PUT("/recommendations/openshift/settings/hcp-correlation", disabledPluginRoute404("hcp"))
		v1.DELETE("/recommendations/openshift/settings/hcp-correlation", disabledPluginRoute404("hcp"))
	}
	if !pluginRecommendationRoutesActive("namespace") {
		// Every prefix namespace.APIProvider registers: singular list/detail,
		// the plural alias, and the legacy path. Without these a request for the
		// prefix falls through to the parameterized container detail route
		// ("namespace" is not a UUID) and answers 400 rather than the plugin
		// contract's 404. The wildcards cover detail as well, and they are the
		// only detail registration: the plugin no longer registers beside its
		// own 404 in Kruize mode, which is what let a "kruize"-only allowlist
		// answer a legacy namespace detail while 404ing its list (#1172).
		v1.GET("/recommendations/openshift/namespace", disabledPluginRoute404("namespace"))
		v1.GET("/recommendations/openshift/namespace/*", disabledPluginRoute404("namespace"))
		v1.GET("/recommendations/openshift/namespaces", disabledPluginRoute404("namespace"))
		v1.GET("/recommendations/openshift/namespaces/*", disabledPluginRoute404("namespace"))
		v1.GET("/openshift/namespace/recommendations", disabledPluginRoute404("namespace"))
	}
	registerBusinessHoursRouteGuards(v1)
}

// configRequirement is one x-requires-config token: the switch that gates a
// route registration, and the environment variable that sets it.
type configRequirement struct {
	envVar  string
	enabled func() bool
}

// configRequirements maps the tokens openapi.json uses in x-requires-config to
// the switch the route registration actually reads. A token with no entry fails
// closed (see configRequirementsActive): advertising a path the process may not
// register is the defect this guards (#1194).
var configRequirements = map[string]configRequirement{
	"visual-insights":     {envVar: "ROS_VISUAL_INSIGHTS_ENABLED", enabled: config.VisualInsightsEnabled},
	"hourly-node-digests": {envVar: "ROS_HOURLY_NODE_DIGESTS_ENABLED", enabled: config.HourlyNodeDigestsEnabled},
	"hourly-vm-digests":   {envVar: "ROS_HOURLY_VM_DIGESTS_ENABLED", enabled: config.HourlyVMDigestsEnabled},
}

// configRequirementsActive reports whether every named switch is on. An unknown
// token is not satisfied, so the caller withholds rather than promises.
func configRequirementsActive(tokens []string) bool {
	for _, token := range tokens {
		requirement, ok := configRequirements[token]
		if !ok || !requirement.enabled() {
			return false
		}
	}
	return true
}

// configGate404 answers the documented not_found body for a path the process
// does not register because a config switch is off. The message names the
// switches, so the caller can act on it without reading the deployment. Every
// requirement is a boolean that defaults true, which is why the message states
// the "=true" value that turns the path on.
func configGate404(tokens ...string) echo.HandlerFunc {
	names := make([]string, 0, len(tokens))
	for _, token := range tokens {
		if requirement, ok := configRequirements[token]; ok {
			names = append(names, requirement.envVar)
			continue
		}
		names = append(names, token)
	}
	message := "feature disabled: this path requires "
	for i, name := range names {
		if i > 0 {
			message += " and "
		}
		message += name + "=true"
	}
	return func(c echo.Context) error {
		return c.JSON(http.StatusNotFound, echo.Map{
			"status":  "not_found",
			"message": message,
		})
	}
}

// configGatedRoute is a route whose registration depends on a config switch
// beyond its plugin marker. When the plugin is active but the switch is off the
// handler is not registered, so the request would reach Echo's default 404; the
// guard registered below answers the documented not_found body instead (#1194).
type configGatedRoute struct {
	method  string
	pattern string
	// plugin is the x-plugin-required marker the path carries, empty when the
	// route is registered by RegisterV1Routes rather than a plugin.
	plugin  string
	configs []string
	// nativeOnly marks routes RegisterV1Routes registers only when the native
	// engine owns recommendations. In Kruize mode they are absent for that
	// reason, not for the config switch, so the guard stays out of the way and
	// that separate gap is not claimed here.
	nativeOnly bool
}

// configGatedRoutes is the declared set: every documented path whose handler a
// config switch can remove. openapi_config_gate_test.go derives the same set
// from the registration source and fails when this table, the spec's
// x-requires-config and the code disagree, so a new gated registration cannot
// ship until it is declared in all three places.
var configGatedRoutes = []configGatedRoute{
	{http.MethodGet, "/recommendations/openshift/node/:id/hourly-utilization", "node",
		[]string{"visual-insights", "hourly-node-digests"}, false},
	{http.MethodGet, "/recommendations/openshift/snapshots/age-distribution", "snapshot",
		[]string{"visual-insights"}, false},
	{http.MethodGet, "/recommendations/openshift/snapshots/cost-by-type", "snapshot",
		[]string{"visual-insights"}, false},
	{http.MethodGet, "/recommendations/openshift/vm/hourly-activity", "vm",
		[]string{"visual-insights", "hourly-vm-digests"}, false},
	{http.MethodGet, "/recommendations/openshift/fleet-heatmap", "",
		[]string{"visual-insights"}, true},
	{http.MethodGet, "/recommendations/openshift/containers/:recommendation-id/oom-timeline", "",
		[]string{"visual-insights"}, true},
	{http.MethodGet, "/recommendations/openshift/quota/:quota-id/trend", "quota",
		[]string{"visual-insights"}, true},
}

// registerConfigGatedRouteGuards installs the guard for every config-gated route
// whose handler this process does not register.
func registerConfigGatedRouteGuards(v1 *echo.Group) {
	for _, gated := range configGatedRoutes {
		if gated.nativeOnly && !nativeRecommendationRoutesActive() {
			continue
		}
		if gated.plugin != "" && !pluginRecommendationRoutesActive(gated.plugin) {
			continue // the plugin guard already answers the documented 404
		}
		if configRequirementsActive(gated.configs) {
			continue // the handler itself is registered
		}
		guard := configGate404(gated.configs...)
		switch gated.method {
		case http.MethodGet:
			v1.GET(gated.pattern, guard)
		case http.MethodPut:
			v1.PUT(gated.pattern, guard)
		case http.MethodDelete:
			v1.DELETE(gated.pattern, guard)
		}
	}
}

// registerBusinessHoursRouteGuards installs 404 handlers for business-hours settings paths when
// ROS_BUSINESS_HOURS_ENABLED is false (or the native engine is off). Real handlers register in
// Phase 3 when the feature is enabled.
func registerBusinessHoursRouteGuards(v1 *echo.Group) {
	if businessHoursRoutesActive() {
		return
	}
	bh404 := disabledPluginRoute404(businessHoursPluginName)
	v1.GET("/recommendations/openshift/settings/business-hours", bh404)
	v1.PUT("/recommendations/openshift/settings/business-hours", bh404)
	v1.DELETE("/recommendations/openshift/settings/business-hours", bh404)
	// The wildcard covers the documented sub-paths this list does not spell out
	// (/effective today). Without it, the request fell through to
	// /:recommendation-id and answered 400 "bad recommendation_id" instead of
	// the documented 404 (#1137).
	v1.GET("/recommendations/openshift/settings/business-hours/*", bh404)
	v1.GET("/recommendations/openshift/settings/business-hours/clusters/:cluster_id", bh404)
	v1.PUT("/recommendations/openshift/settings/business-hours/clusters/:cluster_id", bh404)
	v1.DELETE("/recommendations/openshift/settings/business-hours/clusters/:cluster_id", bh404)
	v1.GET("/recommendations/openshift/settings/business-hours/clusters/:cluster_id/namespaces/:namespace", bh404)
	v1.PUT("/recommendations/openshift/settings/business-hours/clusters/:cluster_id/namespaces/:namespace", bh404)
	v1.DELETE("/recommendations/openshift/settings/business-hours/clusters/:cluster_id/namespaces/:namespace", bh404)
}

// RegisterHealthRoutes registers the app-level probes. They live outside the
// /api/cost-management/v1 prefix and require no identity, which makes them the
// right first check in an operator runbook: a 200 says the process serves HTTP,
// nothing about data (#1048).
func RegisterHealthRoutes(app *echo.Echo) {
	app.GET("/status", GetAppStatus)
	app.GET("/healthz", GetHealthz)
	app.GET("/readyz", GetReadyz)
}

// RegisterPreAuthRoutes mounts the v1 routes that answer before the identity
// middleware, where there is no org context to scope them to: the served
// OpenAPI document and the notification-code reference table.
//
// They are the only v1 routes outside the v1 group, so they would escape the
// group's query-key gate. Each carries the gate per route instead (#961);
// otherwise filter[plugin] — a key the reference table does read — would be the
// one documented bracket filter the unknown-key contract does not cover.
func RegisterPreAuthRoutes(app *echo.Echo) {
	app.GET("/api/cost-management/v1/recommendations/openshift/openapi.json",
		ServeFilteredOpenAPI, ros_middleware.QueryKeyGate())
	app.GET("/api/cost-management/v1/recommendations/openshift/notification-codes",
		GetNotificationCodes, ros_middleware.QueryKeyGate())
}

// StartAPIServer runs the REST API and Prometheus metrics listener until ctx is cancelled,
// then shuts both down gracefully.
func StartAPIServer(ctx context.Context) {
	asyncjobs.Init(ctx, 30*time.Second)

	// JSON encoding uses Echo's default encoding/json serializer. Benchmarks on
	// ~10–50KB list payloads showed <10% gain from jsoniter/sonic vs added
	// dependency and compatibility risk — see internal/api/json_bench_test.go.
	app := echo.New()
	// #1067: never trust X-Forwarded-For from an arbitrary cluster peer; the
	// access log's remote_ip is part of the internal-endpoint audit trail.
	ipExtractor, err := trustedProxyIPExtractor(cfg.TrustedProxies)
	if err != nil {
		log.Fatalf("invalid ROS_TRUSTED_PROXIES: %v", err)
	}
	app.IPExtractor = ipExtractor
	app.Use(echoprometheus.NewMiddlewareWithConfig(echoprometheus.MiddlewareConfig{
		Subsystem: "rosocp",
		LabelFuncs: map[string]echoprometheus.LabelValueFunc{
			"url": func(c echo.Context, err error) string {
				return c.Path()
			},
		},
	}))

	metricsEcho := echo.New()
	metricsEcho.GET("/metrics", echoprometheus.NewHandler())
	if cfg.EnablePprof {
		log.Warn("pprof endpoints enabled on metrics port — do NOT use in production")
		rosdebug.RegisterEchoPprof(metricsEcho)
	}
	metricsErrCh := make(chan error, 1)
	go func() {
		addr := fmt.Sprintf(":%s", cfg.PrometheusPort)
		if err := metricsEcho.Start(addr); err != nil && !errors.Is(err, http.ErrServerClosed) {
			metricsErrCh <- err
		}
	}()

	app.Pre(middleware.RemoveTrailingSlash())
	app.Use(middleware.GzipWithConfig(middleware.GzipConfig{
		Level:     5,
		MinLength: 1024,
	}))
	app.Use(middleware.RequestID())
	app.Use(middleware.RequestLogger())
	corsCfg := middleware.CORSConfig{
		AllowMethods: []string{http.MethodGet, http.MethodPut, http.MethodDelete},
	}
	if origins := cfg.CORSAllowOrigins(); len(origins) > 0 {
		corsCfg.AllowOrigins = origins
	} else if !cfg.Development {
		corsCfg.AllowOriginFunc = func(_ string) (bool, error) { return false, nil }
	}
	app.Use(middleware.CORSWithConfig(corsCfg))

	// App-level probes: outside the v1 prefix, no identity required. The
	// upgrade runbook's first "is it up?" check targets these (#1048).
	RegisterHealthRoutes(app)
	RegisterPreAuthRoutes(app)

	// Internal routes (no identity/RBAC middleware). Tag sync is gated by ROS_TAGS_ENABLED in handler.
	internal := app.Group("/api/cost-management/v1/internal")
	RegisterInternalRoutes(internal, cfg)

	v1 := app.Group("/api/cost-management/v1")
	// Settings writes are bounded before any auth work: the body is read only
	// after this runs, so an oversized document never reaches a handler or the
	// RBAC round-trip (#1066). Every settings route, including the plugin-owned
	// ones, lives under this prefix.
	v1.Use(settingsWriteBodyLimit(cfg.SettingsBodyLimit()))
	v1.Use(ros_middleware.Identity)
	v1.Use(ros_middleware.CostManagementEntitlement)
	// Rate limiter runs before Rbac so throttled identities never pay a full
	// RBAC round-trip (#547). It keys on the Identity context only and stays
	// after Identity by construction.
	v1.Use(ros_middleware.NewRateLimiter(cfg))
	if cfg.RBACEnabled {
		v1.Use(ros_middleware.Rbac)
	}
	// Query-key gate last (#961): RBAC answers first, so an unauthorized caller
	// learns nothing about a route's accepted keys.
	v1.Use(ros_middleware.QueryKeyGate())

	RegisterV1Routes(v1, reship.DefaultTriggerer())
	// The business-hours reship poller is a background service, not routing, so it
	// stays here: RegisterV1Routes must be callable from a route census without
	// starting goroutines.
	if nativeRecommendationRoutesActive() && businessHoursRoutesActive() {
		reship.StartPoller(ctx, db.GetPool(), cfg)
	}

	srv := &http.Server{
		Addr:              ":" + cfg.API_PORT,
		Handler:           app,
		ReadHeaderTimeout: time.Duration(cfg.ReadHeaderTimeout) * time.Second,
		ReadTimeout:       time.Duration(cfg.ReadTimeout) * time.Second,
		WriteTimeout:      time.Duration(cfg.WriteTimeout) * time.Second,
		IdleTimeout:       time.Duration(cfg.IdleTimeout) * time.Second,
	}

	apiErrCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			apiErrCh <- err
		}
	}()

	select {
	case err := <-apiErrCh:
		log.Fatalf("api server failed to start: %v", err)
	case err := <-metricsErrCh:
		log.Fatalf("metrics server failed to start: %v", err)
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := metricsEcho.Shutdown(shutdownCtx); err != nil {
		log.Warnf("metrics server shutdown: %v", err)
	}
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Warnf("api server shutdown: %v", err)
	}
}
