package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetsummary"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
)

// #1119: a node-only OpenShift grant ({"openshift.node": ["node-a"]}, no
// cluster and no project grant) names nodes, not workloads or namespaces. It is
// a legitimate caller of the node-grain surfaces (#1020), but the surfaces that
// scope themselves through the shared data helpers kept answering org-wide —
// every namespace, PVC, quota, VM, snapshot and workload type in the
// organization — while #1020's two RBAC builder families already denied it.
//
// These regressions pin the cluster/namespace-grain matrix to the empty shape,
// the cluster/project/wildcard positive controls to their unchanged answers, the
// route-pair agreement that exposed the contradiction (/pvcs vs /quality/pvcs,
// /vm vs /quality/vms), and the #789 org-level aggregate exception that #1119
// deliberately leaves alone.

const (
	nodeOnlyClusterB = "99999999-9999-9999-9999-999999999999"
	nodeOnlyQuotaA   = "3aaa39c0-0000-4000-8000-00000000000a"
)

func nodeOnlyPerms() map[string][]string {
	return map[string][]string{"openshift.node": {"node-a"}}
}

func nodeOnlyProjectPerms() map[string][]string {
	return map[string][]string{"openshift.project": {"ns-rs"}}
}

func nodeOnlyWildcardPerms() map[string][]string {
	return map[string][]string{"*": {}}
}

func nodeOnlyClusterAPerms() map[string][]string {
	return map[string][]string{"openshift.cluster": {testutil.TestClusterUUID}}
}

func nodeOnlyClusterBPerms() map[string][]string {
	return map[string][]string{"openshift.cluster": {nodeOnlyClusterB}}
}

// seedNodeOnlyGrantOrg extends seedReaderScopeOrg with the fixtures the #1119
// matrix needs on BOTH clusters: snapshots, workload-type keys, VM
// recommendations, a second container with OOM days, container recommendations
// for the fleet aggregates, quality rows for the pair agreement, and HCP
// capacity snapshots.
func seedNodeOnlyGrantOrg(t *testing.T, ctx context.Context) (aContainerID string) {
	t.Helper()
	seedReaderScopeOrg(t, ctx)
	pool := database.GetPool()

	// Snapshots: one per cluster, distinct names.
	_, err := pool.Exec(ctx, `
		INSERT INTO snapshot_recommendation_sets (
			org_id, cluster_uuid, namespace, snapshot_name,
			recommendation_type, age_days, restore_size_bytes,
			estimated_cost_cents, creation_timestamp, updated_at
		) VALUES
			($1, $2, 'ns-rs', 'snap-nodeonly-a', 'delete', 10, 1000, 500, now(), now()),
			($1, $3, 'ns-rs', 'snap-nodeonly-b', 'delete', 20, 2000, 900, now(), now())`,
		testutil.TestOrgID, testutil.TestClusterUUID, nodeOnlyClusterB)
	require.NoError(t, err)

	// Workload-type catalog keys: A's and B's types differ so a leak names the
	// other cluster's data.
	_, err = pool.Exec(ctx, `
		INSERT INTO org_container_keys
			(org_id, cluster_uuid, namespace, workload, workload_type, container_name, last_reported)
		VALUES
			($1, $2, 'ns-rs', 'wl-nodeonly-a', 'DaemonSet', 'ctr-nodeonly-a', now()),
			($1, $3, 'ns-rs', 'wl-nodeonly-b', 'CronJob', 'ctr-nodeonly-b', now())`,
		testutil.TestOrgID, testutil.TestClusterUUID, nodeOnlyClusterB)
	require.NoError(t, err)

	// VM recommendations: one per cluster.
	_, err = pool.Exec(ctx, `
		INSERT INTO vm_recommendations (
			org_id, cluster_uuid, vm_name, namespace, node_name, guest_os,
			current_vcpu, current_memory_gib, recommended_vcpu, recommended_memory_gib,
			guest_agent_detected, confidence, term, engine,
			category, estimated_savings_cents, savings_currency, last_recommended_at
		) VALUES
			($1, $2, 'vm-nodeonly-a', 'ns-rs', 'node-a', 'linux',
			 4, 16, 2, 8, true, 'high', 'medium_term', 'cost',
			 'optimized', 700, 'USD', now()),
			($1, $3, 'vm-nodeonly-b', 'ns-rs', 'node-b', 'linux',
			 8, 32, 4, 16, true, 'high', 'medium_term', 'cost',
			 'optimized', 1200, 'USD', now())`,
		testutil.TestOrgID, testutil.TestClusterUUID, nodeOnlyClusterB)
	require.NoError(t, err)

	// Container recommendations (medium/cost) drive the fleet aggregates — the
	// documented #789 org-level exception this file pins as unchanged.
	_, err = pool.Exec(ctx, `
		INSERT INTO recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type, container_name,
			term, engine, stale, notification_codes, updated_at, container_id,
			monitoring_start_time, monitoring_end_time, estimated_savings_cents)
		VALUES
			($1, $2, 'ns-rs', 'wl-fleet-a', 'Deployment', 'ctr-fleet-a',
			 'medium', 'cost', false, '{}', now(), $4,
			 now() - interval '7 days', now() - interval '1 hour', 500),
			($1, $3, 'ns-rs', 'wl-fleet-b', 'Deployment', 'ctr-fleet-b',
			 'medium', 'cost', false, '{}', now(), $5,
			 now() - interval '7 days', now() - interval '1 hour', 900)`,
		testutil.TestOrgID, testutil.TestClusterUUID, nodeOnlyClusterB,
		pgrec.NativeContainerID(testutil.TestClusterUUID, "ns-rs", "wl-fleet-a", "Deployment", "ctr-fleet-a"),
		pgrec.NativeContainerID(nodeOnlyClusterB, "ns-rs", "wl-fleet-b", "Deployment", "ctr-fleet-b"))
	require.NoError(t, err)

	// A container with OOM days: pre-fix the node-only identity read the
	// timeline it had no grant for.
	aContainerID = pgrec.NativeContainerID(testutil.TestClusterUUID, "ns-rs", "wl-rs-a", "Deployment", "ctr-rs-a")
	_, err = pool.Exec(ctx, `
		INSERT INTO recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type, container_name,
			term, engine, stale, notification_codes, updated_at, container_id,
			monitoring_start_time, monitoring_end_time)
		VALUES ($1, $2, 'ns-rs', 'wl-rs-a', 'Deployment', 'ctr-rs-a',
			'short', 'cost', false, '{}', now(), $3,
			now() - interval '7 days', now() - interval '1 hour')`,
		testutil.TestOrgID, testutil.TestClusterUUID, aContainerID)
	require.NoError(t, err)
	base := time.Now().UTC().AddDate(0, 0, -4)
	for day := 1; day <= 3; day++ {
		d := base.AddDate(0, 0, day).Truncate(24 * time.Hour)
		testutil.EnsureMonthlyPartition(t, pool, "daily_container_digests", d)
		_, err = pool.Exec(ctx, `
			INSERT INTO daily_container_digests
				(org_id, cluster_uuid, namespace, workload, workload_type, container_name,
				 bucket_date, oom_count_sum, sample_count, cpu_usage_p95_mc, memory_usage_p95_kib)
			VALUES ($1, $2, 'ns-rs', 'wl-rs-a', 'Deployment', 'ctr-rs-a', $3, 1, 4, 100, 2048)`,
			testutil.TestOrgID, testutil.TestClusterUUID, d)
		require.NoError(t, err)
	}

	// Quality rows (the #1020 pair): one per cluster, same namespaces as the
	// recommendation rows so the pair serves the same population.
	now := time.Now().UTC().Truncate(time.Second)
	ensureQualityPartitions(t, ctx, pool, now)
	_, err = pool.Exec(ctx, `
		INSERT INTO pvc_recommendation_quality
			(measured_at, org_id, cluster_uuid, namespace, pvc_name, engine,
			 stability_pct, adoption_detected, days_above_threshold, recommendation_age_hours)
		VALUES
			($1, $2, $3::uuid, 'ns-rs', 'pvc-a', 'cost', 0.75, true, 5, 48),
			($1, $2, $4::uuid, 'ns-rs', 'pvc-b', 'cost', 0.80, true, 6, 48)`,
		now, testutil.TestOrgID, testutil.TestClusterUUID, nodeOnlyClusterB)
	require.NoError(t, err)
	// Snapshot quality rows (cluster-grain sibling of the snapshot list).
	_, err = pool.Exec(ctx, `
		INSERT INTO snapshot_recommendation_quality
			(measured_at, org_id, cluster_uuid, snapshot_name, adoption_detected, recommendation_age_hours)
		VALUES
			($1, $2, $3::uuid, 'snap-nodeonly-a', true, 12),
			($1, $2, $4::uuid, 'snap-nodeonly-b', true, 12)`,
		now, testutil.TestOrgID, testutil.TestClusterUUID, nodeOnlyClusterB)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO vm_recommendation_quality
			(measured_at, org_id, cluster_uuid, namespace, vm_name, engine,
			 stability_pct, adoption_detected, saturation_days, recommendation_age_hours)
		VALUES
			($1, $2, $3::uuid, 'ns-rs', 'vm-nodeonly-a', 'cost', 0.75, true, 2, 24),
			($1, $2, $4::uuid, 'ns-rs', 'vm-nodeonly-b', 'cost', 0.80, true, 3, 24)`,
		now, testutil.TestOrgID, testutil.TestClusterUUID, nodeOnlyClusterB)
	require.NoError(t, err)

	// HCP capacity: latest snapshots for both management clusters.
	observedAt := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	seedHCPCapRow(t, testutil.TestOrgID, testutil.TestClusterUUID, observedAt)
	seedHCPCapRow(t, testutil.TestOrgID, nodeOnlyClusterB, observedAt)

	return aContainerID
}

func nodeOnlyScopeApp(perms map[string][]string) *echo.Echo {
	return permsApp(perms, func(v1 *echo.Group) {
		v1.GET("/recommendations/openshift/pvcs", api.GetPVCRecommendations)
		v1.GET("/recommendations/openshift/pvcs/detail", api.GetPVCRecommendationDetail)
		v1.GET("/recommendations/openshift/quota", api.GetQuotaRecommendations)
		v1.GET("/recommendations/openshift/quota/detail", api.GetQuotaRecommendationDetail)
		v1.GET("/recommendations/openshift/quota/:quota-id/trend", api.GetQuotaTrend)
		v1.GET("/recommendations/openshift/cluster-quota", api.GetClusterQuotaRecommendations)
		v1.GET("/recommendations/openshift/cluster-quota/detail", api.GetClusterQuotaRecommendationDetail)
		v1.GET("/recommendations/openshift/vm", api.GetVMRecommendations)
		v1.GET("/recommendations/openshift/vm/detail", api.GetVMRecommendationDetail)
		v1.GET("/recommendations/openshift/vms/:vm_name/history", api.GetVMRecommendationHistory)
		v1.GET("/recommendations/openshift/vm/hourly-activity", api.GetVMHourlyActivity)
		v1.GET("/recommendations/openshift/snapshots", api.GetSnapshotRecommendations)
		v1.GET("/recommendations/openshift/snapshots/summary", api.GetSnapshotSummary)
		v1.GET("/recommendations/openshift/snapshots/age-distribution", api.GetSnapshotAgeDistribution)
		v1.GET("/recommendations/openshift/snapshots/cost-by-type", api.GetSnapshotCostByType)
		v1.GET("/recommendations/openshift/containers/:recommendation-id/oom-timeline", api.GetOOMTimeline)
		v1.GET("/recommendations/openshift/workload-types", api.GetWorkloadTypes)
		v1.GET("/recommendations/openshift/hcp/advisories", api.GetHCPAdvisories)
		v1.GET("/recommendations/openshift/hcp/fleet-capacity", api.GetHCPCapacityLatest)
		v1.GET("/recommendations/openshift/hcp/fleet-capacity/history", api.GetHCPCapacityHistory)
		v1.GET("/recommendations/openshift/fleet-summary", api.GetFleetSummary)
		v1.GET("/recommendations/openshift/savings-summary", api.GetFleetSavingsSummary)
		v1.GET("/recommendations/openshift/quality/pvcs", api.GetPVCRecommendationQuality)
		v1.GET("/recommendations/openshift/quality/vms", api.GetVMRecommendationQuality)
		v1.GET("/recommendations/openshift/quality/snapshots", api.GetSnapshotRecommendationQuality)
		// Node-grain controls: a node-only grant must keep reading these.
		v1.GET("/recommendations/openshift/node/:id/hourly-utilization", api.GetNodeHourlyUtilization)
	})
}

func nodeOnlyGET(t *testing.T, app *echo.Echo, path string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// countOf returns meta.count with presence signalled, so a shape that omits the
// field cannot accidentally satisfy an expected zero.
func countOf(t *testing.T, body string) (int, bool) {
	t.Helper()
	var resp struct {
		Meta struct {
			Count *int `json:"count"`
		} `json:"meta"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp))
	if resp.Meta.Count == nil {
		return 0, false
	}
	return *resp.Meta.Count, true
}

func clusterUUIDsOf(t *testing.T, body string) []string {
	t.Helper()
	var resp struct {
		Data []map[string]interface{} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp))
	out := make([]string, 0, len(resp.Data))
	for _, row := range resp.Data {
		out = append(out, fmt.Sprint(row["cluster_uuid"]))
	}
	return out
}

// savingsClusterUUIDsOf reads the savings summary's per-cluster rows, which
// ride under by_cluster rather than data.
func savingsClusterUUIDsOf(t *testing.T, body string) []string {
	t.Helper()
	var resp struct {
		ByCluster []struct {
			ClusterUUID string `json:"cluster_uuid"`
		} `json:"by_cluster"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp))
	out := make([]string, 0, len(resp.ByCluster))
	for _, row := range resp.ByCluster {
		out = append(out, row.ClusterUUID)
	}
	return out
}

func assertEmptyShape(t *testing.T, label string, code int, body string) {
	t.Helper()
	require.Equal(t, http.StatusOK, code,
		"%s must answer 200 with its empty shape for a node-only grant (body: %s)", label, body)
	var resp struct {
		Data            []json.RawMessage `json:"data"`
		Total           *int              `json:"total"`
		ClusterCount    *int              `json:"cluster_count"`
		TotalContainers *int              `json:"total_containers"`
		Meta            struct {
			Count *int `json:"count"`
		} `json:"meta"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp), "%s: body %s", label, body)
	if resp.Data != nil {
		assert.Empty(t, resp.Data, "%s must serve no rows to a node-only grant", label)
	}
	if resp.Total != nil {
		assert.Zero(t, *resp.Total, "%s must report a zero total", label)
	}
	if resp.Meta.Count != nil {
		assert.Zero(t, *resp.Meta.Count, "%s must report a zero count", label)
	}
	if resp.ClusterCount != nil {
		assert.Zero(t, *resp.ClusterCount, "%s must report zero clusters", label)
	}
	if resp.TotalContainers != nil {
		assert.Zero(t, *resp.TotalContainers, "%s must report zero containers", label)
	}
}

// TestNodeOnlyGrant_ClusterNamespaceGrainDenied is the #1119 primary matrix:
// every cluster- and namespace-grain route returns its empty shape to
// {"openshift.node": ["node-a"]} (pre-fix: org-wide rows from both clusters).
func TestNodeOnlyGrant_ClusterNamespaceGrainDenied(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	aContainerID := seedNodeOnlyGrantOrg(t, ctx)

	app := nodeOnlyScopeApp(nodeOnlyPerms())
	paths := []struct{ name, path string }{
		{"pvc list", "/api/cost-management/v1/recommendations/openshift/pvcs"},
		{"pvc group project", "/api/cost-management/v1/recommendations/openshift/pvcs?group_by[project]=*"},
		{"pvc group cluster", "/api/cost-management/v1/recommendations/openshift/pvcs?group_by[cluster]=*"},
		{"quota list", "/api/cost-management/v1/recommendations/openshift/quota"},
		{"quota group project", "/api/cost-management/v1/recommendations/openshift/quota?group_by[project]=*"},
		{"quota group cluster", "/api/cost-management/v1/recommendations/openshift/quota?group_by[cluster]=*"},
		{"cluster-quota list", "/api/cost-management/v1/recommendations/openshift/cluster-quota"},
		{"cluster-quota group cluster", "/api/cost-management/v1/recommendations/openshift/cluster-quota?group_by[cluster]=*"},
		{"vm list", "/api/cost-management/v1/recommendations/openshift/vm"},
		{"vm group project", "/api/cost-management/v1/recommendations/openshift/vm?group_by[project]=*"},
		{"vm group cluster", "/api/cost-management/v1/recommendations/openshift/vm?group_by[cluster]=*"},
		{"snapshots list", "/api/cost-management/v1/recommendations/openshift/snapshots"},
		{"snapshots summary", "/api/cost-management/v1/recommendations/openshift/snapshots/summary"},
		{"snapshots age", "/api/cost-management/v1/recommendations/openshift/snapshots/age-distribution"},
		{"snapshots cost", "/api/cost-management/v1/recommendations/openshift/snapshots/cost-by-type"},
		{"snapshots quality", "/api/cost-management/v1/recommendations/openshift/quality/snapshots"},
		{"workload types", "/api/cost-management/v1/recommendations/openshift/workload-types"},
		{"hcp advisories", "/api/cost-management/v1/recommendations/openshift/hcp/advisories"},
		{"hcp capacity latest", "/api/cost-management/v1/recommendations/openshift/hcp/fleet-capacity"},
		{"hcp capacity history", "/api/cost-management/v1/recommendations/openshift/hcp/fleet-capacity/history?cluster_uuid=" + testutil.TestClusterUUID},
	}
	for _, tc := range paths {
		t.Run(tc.name, func(t *testing.T) {
			code, body := nodeOnlyGET(t, app, tc.path)
			assertEmptyShape(t, tc.name, code, body)
		})
	}

	// CSV export carries no rows (header only).
	t.Run("pvc CSV", func(t *testing.T) {
		code, body := nodeOnlyGET(t, app,
			"/api/cost-management/v1/recommendations/openshift/pvcs?format=csv")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		assert.NotContains(t, body, "pvc-a", "node-only CSV export must not contain cluster A's PVC")
		assert.NotContains(t, body, "pvc-b", "node-only CSV export must not contain cluster B's PVC")
	})

	// Resolved detail/trend paths answer their not-found shape, indistinguishable
	// from an unknown id.
	notFound := []struct{ name, path string }{
		{"pvc detail", "/api/cost-management/v1/recommendations/openshift/pvcs/detail?cluster_uuid=" + testutil.TestClusterUUID + "&namespace=ns-rs&persistentvolumeclaim=pvc-a"},
		{"quota detail", "/api/cost-management/v1/recommendations/openshift/quota/detail?cluster_uuid=" + testutil.TestClusterUUID + "&namespace=ns-rs&quota_name=quota-rs"},
		{"quota trend", "/api/cost-management/v1/recommendations/openshift/quota/" + nodeOnlyQuotaA + "/trend"},
		{"cluster-quota detail", "/api/cost-management/v1/recommendations/openshift/cluster-quota/detail?cluster_uuid=" + testutil.TestClusterUUID + "&cluster_quota_name=crq-rs"},
		{"vm detail", "/api/cost-management/v1/recommendations/openshift/vm/detail?cluster_uuid=" + testutil.TestClusterUUID + "&vm_name=vm-nodeonly-a&namespace=ns-rs"},
		{"oom timeline", "/api/cost-management/v1/recommendations/openshift/containers/" + aContainerID + "/oom-timeline"},
	}
	for _, tc := range notFound {
		t.Run(tc.name, func(t *testing.T) {
			code, body := nodeOnlyGET(t, app, tc.path)
			assert.Equal(t, http.StatusNotFound, code,
				"%s must be not-found for a node-only grant (pre-fix: 200 with the resolved row; body: %s)",
				tc.name, body)
		})
	}

	// Grouped VM history and hourly activity return the empty union shape.
	for _, tc := range []struct{ name, path string }{
		{"vm history", "/api/cost-management/v1/recommendations/openshift/vms/vm-nodeonly-a/history?cluster_uuid=" + testutil.TestClusterUUID + "&namespace=ns-rs"},
		{"vm hourly", "/api/cost-management/v1/recommendations/openshift/vm/hourly-activity?cluster_uuid=" + testutil.TestClusterUUID + "&vm_name=vm-nodeonly-a&namespace=ns-rs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, body := nodeOnlyGET(t, app, tc.path)
			assertEmptyShape(t, tc.name, code, body)
		})
	}
}

// TestNodeOnlyGrant_ControlsUnchanged pins the accepted lattice: cluster
// grants, project grants and the wildcard keep their answers, and a node-only
// grant keeps the node-grain surfaces (#1020).
func TestNodeOnlyGrant_ControlsUnchanged(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	aContainerID := seedNodeOnlyGrantOrg(t, ctx)

	t.Run("cluster grant A", func(t *testing.T) {
		app := nodeOnlyScopeApp(nodeOnlyClusterAPerms())

		code, body := nodeOnlyGET(t, app, "/api/cost-management/v1/recommendations/openshift/pvcs")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		assert.Equal(t, []string{testutil.TestClusterUUID}, clusterUUIDsOf(t, body),
			"a cluster-A grant must see exactly cluster A's PVC rows")

		for _, tc := range []struct{ name, path string }{
			{"quota", "/api/cost-management/v1/recommendations/openshift/quota"},
			{"cluster-quota", "/api/cost-management/v1/recommendations/openshift/cluster-quota"},
			{"vm", "/api/cost-management/v1/recommendations/openshift/vm"},
			{"snapshots", "/api/cost-management/v1/recommendations/openshift/snapshots"},
			{"snapshots summary", "/api/cost-management/v1/recommendations/openshift/snapshots/summary"},
			{"hcp capacity latest", "/api/cost-management/v1/recommendations/openshift/hcp/fleet-capacity"},
		} {
			code, body := nodeOnlyGET(t, app, tc.path)
			require.Equal(t, http.StatusOK, code, "%s body: %s", tc.name, body)
			count, ok := countOf(t, body)
			require.True(t, ok, "%s must carry meta.count (body: %s)", tc.name, body)
			assert.Equal(t, 1, count, "%s must serve exactly cluster A's row", tc.name)
		}

		// Workload types: A's type only.
		code, body = nodeOnlyGET(t, app, "/api/cost-management/v1/recommendations/openshift/workload-types")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		assert.Contains(t, body, "DaemonSet", "cluster-A grant sees A's workload type")
		assert.NotContains(t, body, "CronJob", "cluster-A grant must not learn B's workload type")

		// Resolved detail/trend/oom and fleet aggregates resolve A.
		for _, tc := range []struct{ name, path string }{
			{"pvc detail", "/api/cost-management/v1/recommendations/openshift/pvcs/detail?cluster_uuid=" + testutil.TestClusterUUID + "&namespace=ns-rs&persistentvolumeclaim=pvc-a"},
			{"quota trend", "/api/cost-management/v1/recommendations/openshift/quota/" + nodeOnlyQuotaA + "/trend"},
			{"vm detail", "/api/cost-management/v1/recommendations/openshift/vm/detail?cluster_uuid=" + testutil.TestClusterUUID + "&vm_name=vm-nodeonly-a&namespace=ns-rs"},
			{"oom timeline", "/api/cost-management/v1/recommendations/openshift/containers/" + aContainerID + "/oom-timeline"},
		} {
			code, body := nodeOnlyGET(t, app, tc.path)
			assert.Equal(t, http.StatusOK, code,
				"%s must resolve for the owning cluster grant (body: %s)", tc.name, body)
		}

		code, body = nodeOnlyGET(t, app, "/api/cost-management/v1/recommendations/openshift/fleet-summary")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		assert.Contains(t, body, `"cluster_count":1`, "cluster-A grant summarizes one cluster")

		code, body = nodeOnlyGET(t, app, "/api/cost-management/v1/recommendations/openshift/savings-summary")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		assert.Equal(t, []string{testutil.TestClusterUUID}, savingsClusterUUIDsOf(t, body),
			"cluster-A grant sees its own per-cluster savings row")
	})

	t.Run("project grant", func(t *testing.T) {
		app := nodeOnlyScopeApp(nodeOnlyProjectPerms())

		// ns-rs exists on both clusters, so the project grant sees both rows.
		code, body := nodeOnlyGET(t, app, "/api/cost-management/v1/recommendations/openshift/pvcs")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		uuids := clusterUUIDsOf(t, body)
		assert.ElementsMatch(t, []string{testutil.TestClusterUUID, nodeOnlyClusterB}, uuids,
			"a project grant must keep reading the granted namespace on every cluster")

		code, body = nodeOnlyGET(t, app, "/api/cost-management/v1/recommendations/openshift/quota")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		assert.Len(t, clusterUUIDsOf(t, body), 2, "a project grant keeps both clusters' granted-namespace quotas")
	})

	t.Run("wildcard", func(t *testing.T) {
		app := nodeOnlyScopeApp(nodeOnlyWildcardPerms())

		for _, tc := range []struct{ name, path string }{
			{"pvcs", "/api/cost-management/v1/recommendations/openshift/pvcs"},
			{"vm", "/api/cost-management/v1/recommendations/openshift/vm"},
			{"snapshots", "/api/cost-management/v1/recommendations/openshift/snapshots"},
		} {
			code, body := nodeOnlyGET(t, app, tc.path)
			require.Equal(t, http.StatusOK, code, "%s body: %s", tc.name, body)
			assert.Len(t, clusterUUIDsOf(t, body), 2, "wildcard sees both clusters on %s", tc.name)
		}

		code, body := nodeOnlyGET(t, app, "/api/cost-management/v1/recommendations/openshift/workload-types")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		assert.Contains(t, body, "DaemonSet")
		assert.Contains(t, body, "CronJob")
	})

	t.Run("hcp advisories management grant", func(t *testing.T) {
		app := nodeOnlyScopeApp(nodeOnlyClusterBPerms())
		code, body := nodeOnlyGET(t, app, "/api/cost-management/v1/recommendations/openshift/hcp/advisories")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		count, ok := countOf(t, body)
		require.True(t, ok, "body: %s", body)
		assert.Equal(t, 2, count, "a management-cluster grant keeps its own and its HCs' advisories")
	})

	// The fleet aggregates were the documented exception under #789
	// (2026-11-20) — org-level for a node grant by design. The owner reversed
	// that decision on 2026-12-10 (#1162): openshift.node names nodes, never
	// namespaces, so the container-grain rollups are the empty shape. Pinned
	// here so a later "fix" cannot silently widen them back.
	t.Run("node-only gets the empty fleet aggregates", func(t *testing.T) {
		// The aggregate cache is keyed per identity, but an earlier test in
		// this package can leave a summary behind; drop the org's entries so
		// this subtest reads a freshly computed answer.
		fleetsummary.InvalidateOrg(testutil.TestOrgID)
		app := nodeOnlyScopeApp(nodeOnlyPerms())

		code, body := nodeOnlyGET(t, app, "/api/cost-management/v1/recommendations/openshift/fleet-summary")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		assert.Contains(t, body, `"cluster_count":0`,
			"a node grant names no namespace, so fleet summary is the empty shape (#789 reversal)")
		assert.Contains(t, body, `"total_containers":0`,
			"no container counts may be served under a node grant")

		code, body = nodeOnlyGET(t, app, "/api/cost-management/v1/recommendations/openshift/savings-summary")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		assert.Empty(t, savingsClusterUUIDsOf(t, body),
			"savings summary is the empty shape under a node grant (#789 reversal)")
	})

	t.Run("node-only keeps node-grain surface", func(t *testing.T) {
		app := nodeOnlyScopeApp(nodeOnlyPerms())
		code, body := nodeOnlyGET(t, app, fmt.Sprintf(
			"/api/cost-management/v1/recommendations/openshift/node/node-a/hourly-utilization?cluster_uuid=%s",
			testutil.TestClusterUUID))
		// #1020's lattice: a node grant reads node surfaces. The fixture seeds no
		// node digest, so the authorized answer is the empty 200, not a deny.
		assert.Equal(t, http.StatusOK, code,
			"a node-only grant must keep node-grain access (body: %s)", body)
		assert.NotContains(t, body, "not_found", "node-grain access must not be denied")
	})
}

// TestNodeOnlyGrant_RoutePairsAgree pins the contradiction the issue names:
// the list and its quality sibling serve the same population and must agree.
func TestNodeOnlyGrant_RoutePairsAgree(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedNodeOnlyGrantOrg(t, ctx)

	pairs := []struct{ name, list, quality string }{
		{"pvcs", "/api/cost-management/v1/recommendations/openshift/pvcs", "/api/cost-management/v1/recommendations/openshift/quality/pvcs"},
		{"vms", "/api/cost-management/v1/recommendations/openshift/vm", "/api/cost-management/v1/recommendations/openshift/quality/vms"},
		{"snapshots", "/api/cost-management/v1/recommendations/openshift/snapshots", "/api/cost-management/v1/recommendations/openshift/quality/snapshots"},
	}
	cases := []struct {
		name  string
		perms map[string][]string
		want  int
	}{
		{"node-only", nodeOnlyPerms(), 0},
		{"cluster grant A", nodeOnlyClusterAPerms(), 1},
	}
	for _, tc := range cases {
		app := nodeOnlyScopeApp(tc.perms)
		for _, pair := range pairs {
			t.Run(tc.name+"/"+pair.name, func(t *testing.T) {
				listCode, listBody := nodeOnlyGET(t, app, pair.list)
				qualityCode, qualityBody := nodeOnlyGET(t, app, pair.quality)
				require.Equal(t, http.StatusOK, listCode, "list body: %s", listBody)
				require.Equal(t, http.StatusOK, qualityCode, "quality body: %s", qualityBody)
				listCount, ok := countOf(t, listBody)
				require.True(t, ok, "list must carry meta.count (body: %s)", listBody)
				qualityCount, ok := countOf(t, qualityBody)
				require.True(t, ok, "quality must carry meta.count (body: %s)", qualityBody)
				assert.Equal(t, tc.want, listCount,
					"%s/%s: list serves the granted population", tc.name, pair.name)
				assert.Equal(t, listCount, qualityCount,
					"%s/%s: the list and its quality sibling must agree (pre-fix: #1020 denied the quality route while the list served org-wide rows)",
					tc.name, pair.name)
			})
		}
	}
}
