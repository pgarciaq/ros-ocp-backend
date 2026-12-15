package plugins_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	rosapi "github.com/redhatinsights/ros-ocp-backend/internal/api"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"

	// Side-effect: registers all built-in plugins including kruize (cannot live in kruize/plugin_test.go — import cycle).
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins"
)

func TestRegistry_KruizeMutualExclusivity_withContainerPlugin(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "kruize,container")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	syncPluginConfigFromEnv(t)

	enabled := plugin.Enabled()
	require.Len(t, enabled, 1)
	assert.Equal(t, "kruize", enabled[0].Name())
}

// namespaceRoutePaths is every namespace path this process can register: the
// singular list and its parameterized detail, the plural alias with detail and
// history, and the legacy path.
var namespaceRoutePaths = []string{
	"/api/cost-management/v1/recommendations/openshift/namespaces",
	"/api/cost-management/v1/recommendations/openshift/namespaces/550e8400-e29b-41d4-a716-446655440000",
	"/api/cost-management/v1/recommendations/openshift/namespaces/550e8400-e29b-41d4-a716-446655440000/history",
	"/api/cost-management/v1/recommendations/openshift/namespace",
	"/api/cost-management/v1/recommendations/openshift/namespace/550e8400-e29b-41d4-a716-446655440000",
	"/api/cost-management/v1/openshift/namespace/recommendations",
}

func hasAPIProvider(name string) bool {
	for _, ap := range plugin.APIProviders() {
		if ap.Name() == name {
			return true
		}
	}
	return false
}

// serveV1Route registers the real v1 route table (plugin routes plus the
// disabled-plugin guards) and returns the answer for path.
func serveV1Route(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	rosapi.RegisterV1Routes(e.Group("/api/cost-management/v1"), nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

// pluginRepresentativePath is one path per plugin the disabled-plugin guards
// speak for, used to compare a guard's answer with the registry's.
var pluginRepresentativePath = map[string]string{
	"gpu":           "/api/cost-management/v1/recommendations/openshift/gpu/timeslicing",
	"node":          "/api/cost-management/v1/recommendations/openshift/nodes",
	"pvc":           "/api/cost-management/v1/recommendations/openshift/pvcs",
	"snapshot":      "/api/cost-management/v1/recommendations/openshift/snapshots",
	"quota":         "/api/cost-management/v1/recommendations/openshift/quota",
	"cluster-quota": "/api/cost-management/v1/recommendations/openshift/cluster-quota",
	"vm":            "/api/cost-management/v1/recommendations/openshift/vm",
	"hcp":           "/api/cost-management/v1/recommendations/openshift/hcp",
	"namespace":     "/api/cost-management/v1/recommendations/openshift/namespaces",
}

// TestPluginGuardsAgreeWithRegistration pins #1172 (V21-LEG5-API-B-04) at every
// site, not only the one the finding named: the guard and the registry decide
// from one predicate (the plugin's own Enabled), so a plugin is served or stubbed
// — never both. The guard used to short-circuit on Kruize for all plugins while
// the registry asked each plugin, which is how namespace ended up serving a
// detail route the guard had declared disabled.
func TestPluginGuardsAgreeWithRegistration(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "kruize")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	syncPluginConfigFromEnv(t)

	for name, path := range pluginRepresentativePath {
		t.Run(name, func(t *testing.T) {
			registered := hasAPIProvider(name)
			rec := serveV1Route(t, path)
			stubbed := strings.Contains(rec.Body.String(), "plugin '"+name+"' is not enabled")
			require.Equal(t, !registered, stubbed,
				"%s: the registry registered=%v but the guard answered %d %s — both must read the plugin's own Enabled",
				path, registered, rec.Code, rec.Body.String())
		})
	}

	// Agreement, not "stub everything": ADR-0247 keeps native namespace reads
	// mounted beside Kruize, and the bare-Kruize allowlist is the only valid way
	// to run Kruize (validateKruizePluginExclusivity fatals on kruize+native).
	assert.True(t, hasAPIProvider("namespace"),
		"ADR-0247 keeps native namespace reads mounted beside Kruize; if this flips, the guard must flip with it")
}

// TestNamespaceRoutes_GuardAgreesWithRegistration pins #1172
// (V21-LEG5-API-B-04): the namespace plugin's registration and the
// disabled-plugin guards read one gate — the registry — so the list and the
// parameterized detail always answer alike.
//
// Before the fix NamespacePlugin.Enabled returned true whenever Kruize was
// enabled (ADR-0247) while the guard short-circuited to false for every plugin.
// Echo prefers a parameter route to the guard's wildcard, so a "kruize"-only
// allowlist 404'd the list but served the legacy detail to anyone holding an id:
// the same plugin both disabled and serving.
func TestNamespaceRoutes_GuardAgreesWithRegistration(t *testing.T) {
	t.Run("kruize only keeps the namespace reads ADR-0247 requires", func(t *testing.T) {
		t.Setenv("ROS_ENABLED_PLUGINS", "kruize")
		t.Setenv("ROS_DISABLED_PLUGINS", "")
		syncPluginConfigFromEnv(t)

		require.True(t, hasAPIProvider("namespace"),
			"ADR-0247 keeps native namespace reads mounted beside Kruize for UI parity")

		for _, path := range namespaceRoutePaths {
			rec := serveV1Route(t, path)
			require.NotContains(t, rec.Body.String(), "plugin 'namespace' is not enabled",
				"%s must not be stubbed while the plugin is registered; body: %s", path, rec.Body.String())
			require.NotEqual(t, http.StatusNotFound, rec.Code,
				"%s must reach the plugin, not the guard or a missing route; body: %s", path, rec.Body.String())
		}

		// The guard still speaks for plugins the registry does not serve, so this
		// is agreement, not "guards off in Kruize mode".
		for _, path := range []string{
			"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing",
			"/api/cost-management/v1/recommendations/openshift/nodes",
		} {
			rec := serveV1Route(t, path)
			require.Equal(t, http.StatusNotFound, rec.Code,
				"%s is not registered under this allowlist and must answer its 404; body: %s", path, rec.Body.String())
			require.Contains(t, rec.Body.String(), "is not enabled",
				"%s must name the gated plugin; body: %s", path, rec.Body.String())
		}
	})

	t.Run("a native allowlist serves namespace and stubs the rest", func(t *testing.T) {
		// kruize+namespace is not a runnable configuration
		// (validateKruizePluginExclusivity fatals on kruize beside a native
		// plugin), so the reachable "namespace listed" case is a native allowlist.
		t.Setenv("ROS_ENABLED_PLUGINS", "container,namespace")
		t.Setenv("ROS_DISABLED_PLUGINS", "")
		syncPluginConfigFromEnv(t)

		require.True(t, hasAPIProvider("namespace"),
			"an allowlist that names namespace must register its APIProvider routes")

		for _, path := range namespaceRoutePaths {
			rec := serveV1Route(t, path)
			assert.NotContains(t, rec.Body.String(), "plugin 'namespace' is not enabled",
				"%s must be owned by the plugin when the allowlist names it; body: %s", path, rec.Body.String())
			assert.NotEqual(t, http.StatusNotFound, rec.Code,
				"%s must not be stubbed while the plugin is enabled; body: %s", path, rec.Body.String())
		}

		for _, path := range []string{
			"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing",
			"/api/cost-management/v1/recommendations/openshift/nodes",
		} {
			rec := serveV1Route(t, path)
			assert.Equal(t, http.StatusNotFound, rec.Code,
				"%s is not in this allowlist and must answer its 404; body: %s", path, rec.Body.String())
		}
	})

	t.Run("a deny entry still removes the routes", func(t *testing.T) {
		t.Setenv("ROS_ENABLED_PLUGINS", "")
		t.Setenv("ROS_DISABLED_PLUGINS", "namespace")
		syncPluginConfigFromEnv(t)

		require.False(t, hasAPIProvider("namespace"),
			"ROS_DISABLED_PLUGINS=namespace must unregister the plugin")

		for _, path := range namespaceRoutePaths {
			rec := serveV1Route(t, path)
			require.Equal(t, http.StatusNotFound, rec.Code,
				"%s must answer the disabled-plugin 404; body: %s", path, rec.Body.String())
			require.Contains(t, rec.Body.String(), "plugin 'namespace' is not enabled",
				"%s must name the gated plugin; body: %s", path, rec.Body.String())
		}
	})
}
