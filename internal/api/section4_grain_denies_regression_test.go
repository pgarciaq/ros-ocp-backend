package api_test

// #1162 (§4): the surfaces whose rows carry neither a namespace nor a
// per-namespace identity deny a project grant instead of narrowing it (owner
// decision, 2026-12-10). Before this they asked fleetSummaryNeedsClusterFilter,
// which answered "no filter" for every identity holding no openshift.cluster
// grant, so a project-only reader saw the org's node heatmap and the org's HCP
// advisories.
//
// The snapshot-quality half of the same decision lives with its builder
// (internal/model/snapshot_quality_rbac_test.go): a project grant is a deny
// there too, and the case pins that it still does not error.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	ros_middleware "github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestFleetHeatmap_ProjectOnlyDenied pins the deny: a heatmap row is one node
// and carries no namespace, so a project grant neither orders nor narrows it.
// Pre-fix the project-only caller got every seeded node.
func TestFleetHeatmap_ProjectOnlyDenied(t *testing.T) {
	setupHeatmapRBAC(t)
	ctx := context.Background()
	seedHeatmapNodes(t, ctx, "visible-node", "secret-node")

	app := heatmapRBACApp(map[string][]string{"openshift.project": {"ns-a"}})
	resp, body := getHeatmapAs(t, app)
	assert.Empty(t, resp.Data, "a project grant must not serve the org's node population; body: %s", body)
	assert.Equal(t, 0, resp.Meta.Count)
	assert.Equal(t, "cpu", resp.Meta.Metric, "the empty shape keeps the request's dimensions")
}

// TestFleetHeatmap_ProjectWildcardDenied is the same deny through the wildcard
// spelling: a project wildcard is every namespace, which is still no node.
func TestFleetHeatmap_ProjectWildcardDenied(t *testing.T) {
	setupHeatmapRBAC(t)
	ctx := context.Background()
	seedHeatmapNodes(t, ctx, "visible-node", "secret-node")

	app := heatmapRBACApp(map[string][]string{"openshift.project": {"*"}})
	resp, body := getHeatmapAs(t, app)
	assert.Empty(t, resp.Data, "the #789-era shape read a project wildcard as unscoped; body: %s", body)
}

// TestFleetHeatmap_NodeAndClusterGrantsKeepTheSurface is the positive control:
// the deny is "names no node and no cluster", so a node grant (#1020) and a
// cluster grant both keep reading — a deny that also caught them would be the
// wrong fix.
func TestFleetHeatmap_NodeAndClusterGrantsKeepTheSurface(t *testing.T) {
	setupHeatmapRBAC(t)
	ctx := context.Background()
	seedHeatmapNodes(t, ctx, "visible-node", "secret-node")

	for _, tc := range []struct {
		name  string
		perms map[string][]string
		want  []string
	}{
		{
			name:  "node grant scopes to its node",
			perms: map[string][]string{"openshift.node": {"visible-node"}},
			want:  []string{"visible-node"},
		},
		{
			name:  "cluster grant keeps the cluster's nodes",
			perms: map[string][]string{"openshift.cluster": {testutil.TestClusterUUID}},
			want:  []string{"visible-node", "secret-node"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := getHeatmapAs(t, heatmapRBACApp(tc.perms))
			assert.ElementsMatch(t, tc.want, heatmapNodeNames(resp), "body: %s", body)
		})
	}
}

// seedHCPAdvisory inserts one live advisory whose management cluster is the
// test cluster, so a cluster grant for it resolves through dataClusterScope.
func seedHCPAdvisory(t *testing.T, ctx context.Context, hcClusterID string) {
	t.Helper()
	pool := database.GetPool()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`,
		testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, org_id, last_reported_at)
		VALUES (1, $1, 'adv-rbac-cluster', 'src-adv-rbac', $2, now()) ON CONFLICT DO NOTHING`,
		testutil.TestClusterUUID, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM hcp_correlation_advisories WHERE org_id = $1`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO hcp_correlation_advisories (
			org_id, hc_cluster_id, management_cluster_uuid, window_start, window_end,
			verdict, confidence, h_p99_s, h_threshold_s, c_ratio, n_signals, expires_at
		) VALUES ($1, $2, $3::uuid, now() - interval '2 days', now() - interval '1 day',
			'review_unused_node', 'high', 900.0, 1.0, 3.5, ARRAY['h_p99_high'], now() + interval '1 day')`,
		testutil.TestOrgID, hcClusterID, testutil.TestClusterUUID)
	require.NoError(t, err)
}

func hcpAdvisoriesApp(perms map[string][]string) *echo.Echo {
	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	if perms != nil {
		v1.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
			return func(c echo.Context) error {
				c.Set("user.permissions", perms)
				return next(c)
			}
		})
	}
	v1.GET("/recommendations/openshift/hcp/advisories", api.GetHCPAdvisories)
	return app
}

func getHCPAdvisoriesAs(t *testing.T, app *echo.Echo) api.HCPAdvisoriesResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/hcp/advisories", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp api.HCPAdvisoriesResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp), "body: %s", rec.Body.String())
	return resp
}

// TestHCPAdvisories_ProjectOnlyDenied pins the deny: an advisory names its
// management and hosted clusters, never a namespace, so a project grant is not
// a grant to it.
func TestHCPAdvisories_ProjectOnlyDenied(t *testing.T) {
	setupHeatmapRBAC(t)
	ctx := context.Background()
	seedHCPAdvisory(t, ctx, "hc-other")

	for _, perms := range []map[string][]string{
		{"openshift.project": {"ns-a"}},
		{"openshift.project": {"*"}},
	} {
		resp := getHCPAdvisoriesAs(t, hcpAdvisoriesApp(perms))
		assert.Empty(t, resp.Data, "perms %v must not read advisories", perms)
	}
}

// TestHCPAdvisories_ClusterGrantKeepsItsAdvisories is the positive control for
// #791's owner policy: a grant on the management cluster still reads its (and
// its hosted clusters') advisories, so the deny did not swallow the real path.
func TestHCPAdvisories_ClusterGrantKeepsItsAdvisories(t *testing.T) {
	setupHeatmapRBAC(t)
	ctx := context.Background()
	seedHCPAdvisory(t, ctx, "hc-other")

	resp := getHCPAdvisoriesAs(t, hcpAdvisoriesApp(map[string][]string{
		"openshift.cluster": {testutil.TestClusterUUID},
	}))
	require.Len(t, resp.Data, 1)
	assert.Equal(t, "review_unused_node", resp.Data[0].Verdict)
}
