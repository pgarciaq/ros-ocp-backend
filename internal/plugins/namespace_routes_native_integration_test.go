package plugins_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	rosapi "github.com/redhatinsights/ros-ocp-backend/internal/api"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"

	// Side-effect: registers all built-in plugins.
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins"
)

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
