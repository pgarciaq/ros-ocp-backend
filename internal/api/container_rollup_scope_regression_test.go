package api_test

// #1162 (owner decision, 2026-12-10): fleet-summary and savings-summary are
// container-grain rollups, so a project grant narrows them to its namespaces
// and a caller naming no namespace reads nothing. Before this, both asked
// fleetSummaryNeedsClusterFilter, which answers "no filter" for every identity
// holding no openshift.cluster grant — so a project-only reader saw the org's
// container counts and dollar totals, and a node-only reader saw the same
// (#789 reversal).
//
// The probes below fail against the pre-change tree for their own surface:
// project-only and project-wildcard serve org-wide totals, and node-only
// serves them instead of the empty shape.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetsummary"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// seedContainerRollupOrg seeds two clusters and container-grain rows whose
// dollars are distinguishable per namespace, plus one node row so the node
// plugin's exclusion under a project grant is observable:
//
//	cluster A: ns-a 10.00 (active), ns-other 20.00 (active), node 70.00
//	cluster B: ns-b 40.00 (idle)
//
// Org-wide container total is 70.00 across 3 containers and 2 clusters.
func seedContainerRollupOrg(t *testing.T, ctx context.Context) {
	t.Helper()
	fleetsummary.ResetForTest()
	pool := database.GetPool()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	for _, c := range []struct{ uuid, alias string }{
		{testutil.TestClusterUUID, "rollup-cluster-a"},
		{readerClusterB, "rollup-cluster-b"},
	} {
		_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, org_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
			VALUES (1, $2, $1, $3, 'src-rollup', now()) ON CONFLICT DO NOTHING`, c.uuid, testutil.TestOrgID, c.alias)
		require.NoError(t, err)
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO recommendation_sets
			(org_id, cluster_uuid, namespace, workload, workload_type, container_name,
			 term, engine, stale, notification_codes, idle_state, estimated_savings_cents, updated_at)
		VALUES
			($1, $2, 'ns-a', 'wl-a', 'Deployment', 'ctr-a', 'medium', 'cost', false, '{}', 'active', 1000, now()),
			($1, $2, 'ns-other', 'wl-o', 'Deployment', 'ctr-o', 'medium', 'cost', false, '{}', 'active', 2000, now()),
			($1, $3, 'ns-b', 'wl-b', 'Deployment', 'ctr-b', 'medium', 'cost', false, '{5}', 'idle', 4000, now())`,
		testutil.TestOrgID, testutil.TestClusterUUID, readerClusterB)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO node_recommendations (org_id, cluster_uuid, node, term, engine, estimated_savings_cents)
		VALUES ($1, $2, 'node-a', 'medium', 'cost', 7000)`, testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)
}

func containerRollupApp(perms map[string][]string) *echo.Echo {
	return permsApp(perms, func(v1 *echo.Group) {
		v1.GET("/recommendations/openshift/fleet-summary", api.GetFleetSummary)
		v1.GET("/recommendations/openshift/savings-summary", api.GetFleetSavingsSummary)
	})
}

func getFleetSummaryAs(t *testing.T, perms map[string][]string) api.FleetSummaryResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/fleet-summary", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	containerRollupApp(perms).ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var out api.FleetSummaryResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), "body: %s", rec.Body.String())
	return out
}

func getFleetSavingsAs(t *testing.T, perms map[string][]string) api.FleetSavingsSummaryResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/savings-summary", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	containerRollupApp(perms).ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var out api.FleetSavingsSummaryResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), "body: %s", rec.Body.String())
	return out
}

func assertEmptyFleetSummary(t *testing.T, s api.FleetSummaryResponse, surface string) {
	t.Helper()
	assert.Equal(t, 0, s.TotalContainers, "%s: no container rows may be counted", surface)
	assert.Equal(t, 0, s.ActiveContainers, "%s: no active rows may be counted", surface)
	assert.Equal(t, 0, s.IdleContainers, "%s: no idle rows may be counted", surface)
	assert.Equal(t, 0, s.AbandonedContainers, "%s: no abandoned rows may be counted", surface)
	assert.Equal(t, 0, s.ClusterCount, "%s: the org's cluster count is cluster-grain telemetry", surface)
	assert.Equal(t, "0.00", s.TotalMonthlySavings.Value, "%s: no dollars may be disclosed", surface)
}

func assertEmptyFleetSavings(t *testing.T, s api.FleetSavingsSummaryResponse, surface string) {
	t.Helper()
	assert.Equal(t, "0.00", s.EstimatedMonthlySavings.Value, "%s: no dollars may be disclosed", surface)
	assert.Empty(t, s.ByCluster, "%s: no cluster rows may be listed", surface)
}

// TestContainerRollup_ProjectOnlyNarrowed pins the narrow, not deny, answer a
// project grant gets: its own namespaces' container rows, and nothing else.
func TestContainerRollup_ProjectOnlyNarrowed(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedContainerRollupOrg(t, ctx)

	perms := map[string][]string{"openshift.project": {"ns-a"}}

	summary := getFleetSummaryAs(t, perms)
	assert.Equal(t, 1, summary.TotalContainers,
		"only ns-a's container is inside the grant")
	assert.Equal(t, 1, summary.ActiveContainers)
	assert.Equal(t, 0, summary.IdleContainers, "ns-b's idle container is another namespace's")
	assert.Equal(t, 1, summary.ClusterCount, "only the cluster holding ns-a may be counted")
	assert.Equal(t, "10.00", summary.TotalMonthlySavings.Value,
		"the savings must be ns-a's 10.00, not the org's 70.00")

	savings := getFleetSavingsAs(t, perms)
	assert.Equal(t, "10.00", savings.EstimatedMonthlySavings.Value,
		"the savings rollup must total ns-a's rows only")
	assert.Equal(t, "10.00", savings.ByPlugin.Container.Value)
	assert.Equal(t, "0.00", savings.ByPlugin.Node.Value,
		"node_recommendations carries no namespace, so a project grant cannot attribute them (lattice Nodes = None)")
	require.Len(t, savings.ByCluster, 1, "only cluster A has a row the caller may read")
	assert.Equal(t, testutil.TestClusterUUID, savings.ByCluster[0].ClusterUUID)
	assert.Equal(t, "10.00", savings.ByCluster[0].EstimatedMonthlySavings.Value)
}

// TestContainerRollup_NodeOnlyEmpty is the #789 reversal: an openshift.node
// grant names nodes, never namespaces, so the container-grain rollups are the
// empty shape. It used to receive the org's totals ("node is a view gate, not
// a data filter"), which the owner reversed on 2026-12-10.
func TestContainerRollup_NodeOnlyEmpty(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedContainerRollupOrg(t, ctx)

	perms := map[string][]string{"openshift.node": {"node-a"}}

	assertEmptyFleetSummary(t, getFleetSummaryAs(t, perms), "fleet-summary")
	assertEmptyFleetSavings(t, getFleetSavingsAs(t, perms), "savings-summary")
}

// TestContainerRollup_SettingsOnlyEmpty keeps the #753 answer: a settings-only
// role holds no data grant at any grain.
func TestContainerRollup_SettingsOnlyEmpty(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedContainerRollupOrg(t, ctx)

	perms := map[string][]string{"settings.read": {"*"}}

	assertEmptyFleetSummary(t, getFleetSummaryAs(t, perms), "fleet-summary")
	assertEmptyFleetSavings(t, getFleetSavingsAs(t, perms), "savings-summary")
}

// TestContainerRollup_ProjectWildcardIsOrgWide pins the boundary of the fix:
// project:["*"] names every namespace, so it reads the org's container rows —
// the lattice's Namespaces = All. It still opens no cluster-grain surface
// (V21-LEG5-API-A-02).
func TestContainerRollup_ProjectWildcardIsOrgWide(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedContainerRollupOrg(t, ctx)

	perms := map[string][]string{"openshift.project": {"*"}}

	summary := getFleetSummaryAs(t, perms)
	assert.Equal(t, 3, summary.TotalContainers, "a project wildcard names every namespace")
	assert.Equal(t, 2, summary.ClusterCount)
	assert.Equal(t, "70.00", summary.TotalMonthlySavings.Value)

	savings := getFleetSavingsAs(t, perms)
	assert.Equal(t, "70.00", savings.ByPlugin.Container.Value)
	assert.Equal(t, "0.00", savings.ByPlugin.Node.Value,
		"a project grant names no nodes, wildcard or not (lattice Nodes = None)")
	assert.Len(t, savings.ByCluster, 2)
}

// TestContainerRollup_ClusterGrantUnchanged pins the composition control: a
// cluster grant keeps its own cluster, and a project grant alongside it
// narrows namespaces inside that cluster without dropping its node rows.
func TestContainerRollup_ClusterGrantUnchanged(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedContainerRollupOrg(t, ctx)

	clusterOnly := map[string][]string{"openshift.cluster": {testutil.TestClusterUUID}}

	summary := getFleetSummaryAs(t, clusterOnly)
	assert.Equal(t, 2, summary.TotalContainers, "both of cluster A's containers")
	assert.Equal(t, 1, summary.ClusterCount)
	assert.Equal(t, "30.00", summary.TotalMonthlySavings.Value)

	savings := getFleetSavingsAs(t, clusterOnly)
	assert.Equal(t, "30.00", savings.ByPlugin.Container.Value)
	assert.Equal(t, "70.00", savings.ByPlugin.Node.Value, "a cluster grant bounds and admits its nodes")
	require.Len(t, savings.ByCluster, 1)

	composed := map[string][]string{
		"openshift.cluster": {testutil.TestClusterUUID},
		"openshift.project": {"ns-a"},
	}
	summary = getFleetSummaryAs(t, composed)
	assert.Equal(t, 1, summary.TotalContainers, "the project grant narrows inside the cluster")
	assert.Equal(t, "10.00", summary.TotalMonthlySavings.Value)

	savings = getFleetSavingsAs(t, composed)
	assert.Equal(t, "10.00", savings.ByPlugin.Container.Value)
	assert.Equal(t, "70.00", savings.ByPlugin.Node.Value,
		"an explicit cluster grant bounds the nodes, so composition keeps them")
}

// TestContainerRollup_ClusterGrantCanonicalised pins #951 on the new SQL-bound
// path: a cluster grant written in uppercase still names the cluster, because
// the column renders as lowercase canonical text.
func TestContainerRollup_ClusterGrantCanonicalised(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedContainerRollupOrg(t, ctx)

	perms := map[string][]string{"openshift.cluster": {strings.ToUpper(testutil.TestClusterUUID)}}

	summary := getFleetSummaryAs(t, perms)
	assert.Equal(t, 2, summary.TotalContainers,
		"an uppercase grant must still match the cluster's rows (#951)")
	assert.Equal(t, "30.00", summary.TotalMonthlySavings.Value)
}

// TestContainerRollup_NodeGrantNarrowsNodeRows pins that a node grant bounds
// node_recommendations explicitly, rather than the cluster bound standing in
// for it: a caller holding project:[ns-a] and node:[node-b] reads node-b's
// savings — not its cluster's whole node population (#1162).
func TestContainerRollup_NodeGrantNarrowsNodeRows(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedContainerRollupOrg(t, ctx)
	_, err := database.GetPool().Exec(ctx, `
		INSERT INTO node_recommendations (org_id, cluster_uuid, node, term, engine, estimated_savings_cents)
		VALUES ($1, $2, 'node-b', 'medium', 'cost', 3000)`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	perms := map[string][]string{
		"openshift.project": {"ns-a"},
		"openshift.node":    {"node-b"},
	}

	savings := getFleetSavingsAs(t, perms)
	assert.Equal(t, "10.00", savings.ByPlugin.Container.Value,
		"the namespace bound still applies to container rows")
	assert.Equal(t, "30.00", savings.ByPlugin.Node.Value,
		"only the granted node's row may be counted; the cluster holds 100.00 of node savings")
	require.Len(t, savings.ByCluster, 1)
	assert.Equal(t, "40.00", savings.ByCluster[0].EstimatedMonthlySavings.Value,
		"by_cluster sums the same bounds: ns-a's 10.00 plus node-b's 30.00")
}

// TestContainerRollup_IdleStateGroupingNarrowed pins the grouped builder: the
// idle-state rollup is the same recommendation_sets table, so a project grant
// must narrow it too. Before #1162 a project reader saw the org's idle dollars
// grouped by state — the leak this probe names.
func TestContainerRollup_IdleStateGroupingNarrowed(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedContainerRollupOrg(t, ctx)
	// A second idle row outside ns-a: without it, "narrowed" and "org-wide"
	// would coincide for the granted namespace and the probe could not fail.
	_, err := database.GetPool().Exec(ctx, `
		INSERT INTO recommendation_sets
			(org_id, cluster_uuid, namespace, workload, workload_type, container_name,
			 term, engine, stale, notification_codes, idle_state, estimated_savings_cents,
			 estimated_waste_cents, updated_at)
		VALUES ($1, $2, 'ns-other', 'wl-o2', 'Deployment', 'ctr-o2', 'medium', 'cost', false, '{5}', 'idle', 2000, 2000, now())`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = database.GetPool().Exec(ctx, `
		UPDATE recommendation_sets SET estimated_waste_cents = 4000
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-b'`,
		testutil.TestOrgID, readerClusterB)
	require.NoError(t, err)

	app := containerRollupApp(map[string][]string{"openshift.project": {"ns-a"}})
	code, body := nodeOnlyGET(t, app, "/api/cost-management/v1/recommendations/openshift/savings-summary?group_by=idle_state")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	var idle api.FleetSavingsByIdleStateResponse
	require.NoError(t, json.Unmarshal([]byte(body), &idle), "body: %s", body)
	assert.Empty(t, idle.Data,
		"ns-a holds no idle row; the org's idle dollars (ns-b 40.00 and ns-other 20.00) are other namespaces'")

	// The positive control on the same builder: granting the namespace that
	// does hold an idle row returns exactly that row.
	app = containerRollupApp(map[string][]string{"openshift.project": {"ns-b"}})
	code, body = nodeOnlyGET(t, app, "/api/cost-management/v1/recommendations/openshift/savings-summary?group_by=idle_state")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	idle = api.FleetSavingsByIdleStateResponse{}
	require.NoError(t, json.Unmarshal([]byte(body), &idle), "body: %s", body)
	require.Len(t, idle.Data, 1)
	assert.Equal(t, "idle", idle.Data[0].IdleState)
	assert.Equal(t, "40.00", idle.Data[0].EstimatedMonthlyWaste.Value,
		"ns-b's idle dollars only; ns-other's 20.00 is outside the grant")
}

// TestContainerRollup_TagGroupingNarrowed pins the tag-grouped builder, which
// reads org_container_keys joined to recommendation_sets: the caller's namespace
// grant is a second bound beside the request's own filter[project].
func TestContainerRollup_TagGroupingNarrowed(t *testing.T) {
	setupEligibilityTest(t)
	withTagsEnabled(t)
	ctx := context.Background()
	seedContainerRollupOrg(t, ctx)
	_, err := database.GetPool().Exec(ctx, `
		INSERT INTO org_container_keys (org_id, cluster_uuid, namespace, workload, workload_type, container_name, resolved_tags)
		VALUES
			($1, $2, 'ns-a', 'wl-a', 'Deployment', 'ctr-a', '{"app": ["frontend"]}'),
			($1, $2, 'ns-other', 'wl-o', 'Deployment', 'ctr-o', '{"app": ["backend"]}')`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := containerRollupApp(map[string][]string{"openshift.project": {"ns-a"}})
	code, body := nodeOnlyGET(t, app, "/api/cost-management/v1/recommendations/openshift/savings-summary?group_by[tag:app]=")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	var byTag api.FleetSavingsByTagResponse
	require.NoError(t, json.Unmarshal([]byte(body), &byTag), "body: %s", body)
	require.Len(t, byTag.Data, 1, "only ns-a's tag group may appear; the org has frontend and backend")
	require.NotNil(t, byTag.Data[0].TagValue)
	assert.Equal(t, "frontend", *byTag.Data[0].TagValue)
	assert.Equal(t, "10.00", byTag.Data[0].EstimatedMonthlySavings.Value)
}

// TestContainerRollup_GlobalWildcardUnchanged is the unrestricted control.
func TestContainerRollup_GlobalWildcardUnchanged(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedContainerRollupOrg(t, ctx)

	perms := map[string][]string{"*": {}}

	summary := getFleetSummaryAs(t, perms)
	assert.Equal(t, 3, summary.TotalContainers)
	assert.Equal(t, 2, summary.ClusterCount)
	assert.Equal(t, "70.00", summary.TotalMonthlySavings.Value)

	savings := getFleetSavingsAs(t, perms)
	assert.Equal(t, "70.00", savings.ByPlugin.Container.Value)
	assert.Equal(t, "70.00", savings.ByPlugin.Node.Value)
	assert.Len(t, savings.ByCluster, 2)
}
