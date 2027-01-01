package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	"github.com/redhatinsights/ros-ocp-backend/internal/clustercache"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetheatmap"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetsummary"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #970 matrix: filter[cluster], filter[exact:cluster] and exclude[cluster] must
// mean the same thing on every cluster list and aggregate surface.
//
// Before this, the twelve surfaces below read only the first plain
// filter[cluster] value: filter[exact:cluster] and exclude[cluster] answered
// 200 with the page unfiltered, and a repeated filter[cluster] kept the first
// value instead of unioning. The container and namespace lists were the only
// surfaces with the three-mode contract, because only they used the ORM mapper.
//
// Four clusters make each mode observable:
//
//	mode-prod-east    matched by "prod"; a distinct cluster from east-2
//	mode-prod-east-2  matched by "prod", NOT by filter[exact:cluster]=mode-prod-east
//	mode-prod-west    matched by "prod"
//	Mode-Staging      matched by neither, and mixed case: the literal
//	                  comparison must ignore case on the stored alias, not
//	                  only on the input
//
// so:
//   - substring include "mode-prod"      -> 3 (union, not first-match)
//   - exact "mode-prod-east"             -> 1 (a literal, not a substring)
//   - exclude "mode-prod-east"           -> 3 (a literal: east-2 survives)
//   - include "mode-prod" + exclude west -> 2 (they compose)
//   - unknown include                    -> 0 (an empty page, not the org)
//   - unknown exclude                    -> 4 (subtracts nothing)

const clusterModesBase = "/api/cost-management/v1/recommendations/openshift"

type clusterModeFixture struct {
	orgID     string
	prodEast  string
	prodEast2 string
	prodWest  string
	staging   string
}

func seedClusterModeFixture(t *testing.T) clusterModeFixture {
	t.Helper()

	orgID := "org-cluster-modes-" + uuid.New().String()[:8]
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	database.DB = testutil.OpenTestGORM(pool)
	clustercache.ResetForTest()
	fleetheatmap.ResetForTest()
	fleetsummary.ResetForTest()
	t.Cleanup(func() {
		database.Pool = nil
		database.DB = nil
		clustercache.ResetForTest()
		fleetheatmap.ResetForTest()
		fleetsummary.ResetForTest()
	})

	t.Setenv("RBAC_ENABLE", "true")
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
	require.True(t, config.GetConfig().RBACEnabled, "this matrix needs RBAC_ENABLE=true for the grant leg")

	ctx := context.Background()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)

	fx := clusterModeFixture{
		orgID:     orgID,
		prodEast:  uuid.New().String(),
		prodEast2: uuid.New().String(),
		prodWest:  uuid.New().String(),
		staging:   uuid.New().String(),
	}
	// clusters_fill_org_id fills org_id from rh_accounts via tenant_id.
	for _, row := range []struct{ alias, id string }{
		{"mode-prod-east", fx.prodEast},
		{"mode-prod-east-2", fx.prodEast2},
		{"mode-prod-west", fx.prodWest},
		{"Mode-Staging", fx.staging},
	} {
		_, err = pool.Exec(ctx, `
			INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
			VALUES (1, $1::uuid, $2, 'src-'||$2, now())`, row.id, row.alias)
		require.NoError(t, err)
	}

	ids := []string{fx.prodEast, fx.prodEast2, fx.prodWest, fx.staging}
	for i, id := range ids {
		node := "mode-node-" + string(rune('a'+i))
		machineset := "mode-ms-" + string(rune('a'+i))

		// One node per cluster: /nodes counts nodes, /machinesets counts one
		// MachineSet per cluster, and the heatmap counts nodes.
		_, err = pool.Exec(ctx, `
			INSERT INTO node_recommendations (
				org_id, cluster_uuid, node, term, engine,
				cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
				cpu_overcommit_ratio, category, idle_state,
				stranded_resource, pod_count, trend_slope, notification_codes,
				machineset_name, instance_type, node_count_reduction,
				estimated_savings_cents, updated_at
			) VALUES ($1, $2::uuid, $3, 'medium', 'cost', 0.5, 0.5, 0.5, 0.5, 1.0,
				'optimized', 'active', NULL, 5, 0, '{}', $4, 'm5.large', 0, 1000, now())`,
			fx.orgID, id, node, machineset)
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO node_gpu_timeslicing_recommendations (
				org_id, cluster_uuid, node_name, gpu_model, term,
				recommended_replicas, confidence, confidence_level,
				candidate_count, impacted_count,
				candidate_containers, impacted_containers,
				notification_codes, estimated_savings_cents, savings_per_gpu_cents
			) VALUES ($1, $2::uuid, $3, 'Tesla T4', 'short', 4, 0.7, 0.7, 1, 0,
				'[]'::jsonb, '[]'::jsonb, '{36}', 40000, 10000)`,
			fx.orgID, id, "mode-gpu-"+string(rune('a'+i)))
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO vm_recommendations (
				org_id, cluster_uuid, vm_name, namespace, guest_os,
				current_vcpu, current_memory_gib, recommended_vcpu, recommended_memory_gib,
				guest_agent_detected, confidence, term, engine,
				category, estimated_savings_cents, savings_currency, last_recommended_at
			) VALUES ($1, $2::uuid, $3, 'mode-ns', 'RHEL 9.2', 4, 16, 2, 8, true,
				'high', 'medium_term', 'cost', 'optimized', 1000, 'USD', now())`,
			fx.orgID, id, "mode-vm-"+string(rune('a'+i)))
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO pvc_recommendation_sets (
				org_id, cluster_uuid, namespace, persistentvolumeclaim, term,
				storageclass, recommendation_type, usage_ratio, capacity_bytes,
				usage_bytes_max, data_days, updated_at
			) VALUES ($1, $2::uuid, 'mode-ns', $3, 'medium', 'gp3',
				'under_provisioned', 0.4, 10737418240, 1073741824, 14, now())`,
			fx.orgID, id, "mode-pvc-"+string(rune('a'+i)))
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO snapshot_recommendation_sets (
				org_id, cluster_uuid, namespace, snapshot_name,
				recommendation_type, age_days, creation_timestamp, updated_at
			) VALUES ($1, $2::uuid, 'mode-ns', $3, 'orphaned', 30,
				NOW() - INTERVAL '30 days', NOW())`,
			fx.orgID, id, "mode-snap-"+string(rune('a'+i)))
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO quota_recommendation_sets (
				org_id, cluster_uuid, namespace, recommendation_type
			) VALUES ($1, $2::uuid, 'mode-ns', 'under_provisioned')`, fx.orgID, id)
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO cluster_quota_recommendation_sets (
				org_id, cluster_uuid, cluster_quota_name, recommendation_type
			) VALUES ($1, $2::uuid, $3, 'under_provisioned')`,
			fx.orgID, id, "mode-crq-"+string(rune('a'+i)))
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO gpu_mig_recommendation_sets (
				org_id, cluster_uuid, namespace, workload, container_name, term
			) VALUES ($1, $2::uuid, 'mode-ns', $3, 'mode-container', 'short')`,
			fx.orgID, id, "mode-mig-"+string(rune('a'+i)))
		require.NoError(t, err)

		// Savings summary grouped by idle_state counts containers, so one idle
		// container per cluster.
		_, err = pool.Exec(ctx, `
			INSERT INTO recommendation_sets (
				org_id, cluster_uuid, namespace, workload, workload_type, container_name,
				term, engine, stale, idle_state, notification_codes,
				estimated_savings_cents, estimated_waste_cents, updated_at
			) VALUES ($1, $2::uuid, 'mode-ns', $3, 'Deployment', 'mode-container',
				'medium', 'cost', false, 'idle', '{}', 50000, 50000, now())`,
			fx.orgID, id, "mode-workload-"+string(rune('a'+i)))
		require.NoError(t, err)
	}

	return fx
}

// clusterModesApp mounts the twelve surfaces #970 covers.
func clusterModesApp(perms map[string][]string) *echo.Echo {
	return permsApp(perms, func(v1 *echo.Group) {
		v1.GET("/recommendations/openshift/nodes", api.GetNodeUtilizationRecs)
		v1.GET("/recommendations/openshift/pvcs", api.GetPVCRecommendations)
		v1.GET("/recommendations/openshift/snapshots", api.GetSnapshotRecommendations)
		v1.GET("/recommendations/openshift/snapshots/summary", api.GetSnapshotSummary)
		v1.GET("/recommendations/openshift/quota", api.GetQuotaRecommendations)
		v1.GET("/recommendations/openshift/cluster-quota", api.GetClusterQuotaRecommendations)
		v1.GET("/recommendations/openshift/machinesets", api.GetMachineSetRecommendations)
		v1.GET("/recommendations/openshift/vm", api.GetVMRecommendations)
		v1.GET("/recommendations/openshift/gpu/mig", api.GetGPUMIGRecommendations)
		v1.GET("/recommendations/openshift/gpu/timeslicing", api.GetNodeRecommendations)
		v1.GET("/recommendations/openshift/fleet-heatmap", api.GetFleetHeatmap)
		v1.GET("/recommendations/openshift/savings-summary", api.GetFleetSavingsSummary)
	})
}

// clusterModeSurfaces is the twelve-surface table. count reads the number of
// clusters a surface reports; the savings grouping has no per-cluster count, so
// it sums container_count over its idle-state rows.
type clusterModeSurface struct {
	name  string
	path  string
	extra url.Values
	count func(t *testing.T, body map[string]any) int
}

func clusterModeSurfaces() []clusterModeSurface {
	return []clusterModeSurface{
		{name: "nodes", path: "/nodes", count: metaCountOf},
		{name: "pvcs", path: "/pvcs", count: metaCountOf},
		{name: "snapshots", path: "/snapshots", count: metaCountOf},
		{name: "snapshots-summary", path: "/snapshots/summary", count: metaCountOf},
		{name: "quota", path: "/quota", count: metaCountOf},
		{name: "cluster-quota", path: "/cluster-quota", count: metaCountOf},
		{name: "machinesets", path: "/machinesets", count: metaCountOf},
		{name: "vm", path: "/vm", count: metaCountOf},
		{name: "gpu-mig", path: "/gpu/mig", count: metaCountOf},
		{name: "gpu-timeslicing", path: "/gpu/timeslicing", count: metaCountOf},
		{name: "fleet-heatmap", path: "/fleet-heatmap", count: metaCountOf},
		{
			name:  "savings-summary-grouped",
			path:  "/savings-summary",
			extra: url.Values{"group_by[idle_state]": {"*"}},
			count: func(t *testing.T, body map[string]any) int {
				t.Helper()
				total := 0
				for _, n := range savingsIdleRows(t, body) {
					total += n
				}
				return total
			},
		},
	}
}

func metaCountOf(t *testing.T, body map[string]any) int {
	t.Helper()
	return metaCount(body)
}

// clusterModeParams builds the request parameters for one filter mode: the
// surface's own parameters plus the given cluster parameters.
func clusterModeParams(extra url.Values, cluster url.Values) url.Values {
	params := url.Values{}
	for k, v := range extra {
		params[k] = v
	}
	for k, v := range cluster {
		params[k] = v
	}
	return params
}

// TestClusterFilterModes_EveryListSurface is the contract: include, exact and
// exclude are three modes of one filter, they compose, repeats union, and an
// unknown value is an empty page (include) or a no-op (exclude).
func TestClusterFilterModes_EveryListSurface(t *testing.T) {
	fx := seedClusterModeFixture(t)
	app := clusterModesApp(unrestrictedHeatmapPerms())

	modes := []struct {
		name    string
		cluster url.Values
		want    int
	}{
		{"baseline, no cluster parameter", nil, 4},
		{"include substring unions every match", url.Values{"filter[cluster]": {"mode-prod"}}, 3},
		{
			// Each value matches exactly one cluster here, so a first-match
			// reader answers 1 and a union answers 2.
			"repeated include unions instead of keeping the first",
			url.Values{"filter[cluster]": {"mode-prod-west", "mode-staging"}},
			2,
		},
		{"include by UUID", url.Values{"filter[cluster]": {fx.prodWest}}, 1},
		{"exact is a whole alias, not a substring", url.Values{"filter[exact:cluster]": {"mode-prod-east"}}, 1},
		{"exact is case-insensitive", url.Values{"filter[exact:cluster]": {"MODE-PROD-EAST"}}, 1},
		{"exact ignores case in the stored alias", url.Values{"filter[exact:cluster]": {"Mode-Staging"}}, 1},
		{"exact partial alias matches nothing", url.Values{"filter[exact:cluster]": {"mode-prod"}}, 0},
		{"exclude is a whole alias, not a substring", url.Values{"exclude[cluster]": {"mode-prod-east"}}, 3},
		{"exclude is case-insensitive", url.Values{"exclude[cluster]": {"MODE-STAGING"}}, 3},
		{
			"include and exclude compose",
			url.Values{"filter[cluster]": {"mode-prod"}, "exclude[cluster]": {"mode-prod-west"}},
			2,
		},
		{
			"repeated exclude removes each value",
			url.Values{"exclude[cluster]": {"mode-prod-east", "mode-prod-west"}},
			2,
		},
		{"unknown include is an empty page", url.Values{"filter[cluster]": {"mode-nope"}}, 0},
		{"unknown exclude subtracts nothing", url.Values{"exclude[cluster]": {"mode-nope"}}, 4},
	}

	for _, surface := range clusterModeSurfaces() {
		surface := surface
		t.Run(surface.name, func(t *testing.T) {
			for _, mode := range modes {
				mode := mode
				t.Run(mode.name, func(t *testing.T) {
					params := clusterModeParams(surface.extra, mode.cluster)
					code, body := getJSON(t, app, fx.orgID, clusterModesBase+surface.path, params)
					require.Equal(t, http.StatusOK, code, "params %v: %s", mode.cluster, metaMessage(body))
					assert.Equal(t, mode.want, surface.count(t, body),
						"params %v returned the wrong cluster scope; rows: %v", mode.cluster, body["data"])
				})
			}
		})
	}
}

// TestClusterFilterModes_ORMListCaseInsensitive pins the other mechanism this
// change touched: the ORM/GORM list path (container and namespace) now builds
// filter[exact:cluster] with the same case-insensitive whole-alias comparison
// exclude[cluster] has used since #973. The matrix above proves the rule on
// the raw-SQL readers; this proves the ORM reader behaves the same when the
// STORED alias is mixed case, which is the half an input-only assertion cannot
// see: lowering the input still matches a lowercase stored alias, so only a
// mixed-case alias makes a lost LOWER() visible.
func TestClusterFilterModes_ORMListCaseInsensitive(t *testing.T) {
	setupAliasFilterTest(t)
	ctx := context.Background()
	pool := database.GetPool()
	require.NotNil(t, pool)

	const mixedAlpha = "Mixed-Case-Alpha"
	const mixedBeta = "mixed-case-beta"
	alphaUUID := uuid.New().String()
	betaUUID := uuid.New().String()

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	for _, cl := range []struct{ id, alias string }{{alphaUUID, mixedAlpha}, {betaUUID, mixedBeta}} {
		_, err = pool.Exec(ctx, `
			INSERT INTO clusters (tenant_id, org_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
			VALUES (1, $1, $2::uuid, $3, 'src-mixed', now())`, testutil.TestOrgID, cl.id, cl.alias)
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO recommendation_sets
				(org_id, cluster_uuid, container_id, namespace, workload, workload_type, container_name, term, engine, stale,
				 notification_codes, estimated_savings_cents, monitoring_end_time, updated_at)
			VALUES ($1, $2::uuid, $3, 'ns-mixed', 'wl-mixed', 'deployment', $4, 'short', 'cost', false, '{}', 100,
				now() - interval '1 minute', now())`,
			testutil.TestOrgID, cl.id, cl.id+"-mixed", "ctr-"+cl.alias)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `
			INSERT INTO org_container_keys
				(org_id, cluster_uuid, namespace, workload, workload_type, container_name, last_reported, resolved_tags, is_stale)
			VALUES ($1, $2::uuid, 'ns-mixed', 'wl-mixed', 'deployment', $3, now(), '{}', false)`,
			testutil.TestOrgID, cl.id, "ctr-"+cl.alias)
		require.NoError(t, err)
	}

	app := permsApp(nil, func(v1 *echo.Group) {
		v1.GET("/recommendations/openshift", api.GetRecommendationSetListWithFallback)
	})
	base := clusterModesBase

	rows := func(t *testing.T, params url.Values) []any {
		t.Helper()
		code, body := getJSON(t, app, testutil.TestOrgID, base, params)
		require.Equal(t, http.StatusOK, code, "params %v: %s", params, metaMessage(body))
		data, _ := body["data"].([]any)
		return data
	}

	require.Len(t, rows(t, nil), 2, "baseline: both container rows")

	exact := rows(t, url.Values{"filter[exact:cluster]": {strings.ToUpper(mixedAlpha)}})
	require.Len(t, exact, 1, "exact must ignore case in the stored alias and the input")
	require.Equal(t, alphaUUID, fmt.Sprint(exact[0].(map[string]any)["cluster_uuid"]))

	excluded := rows(t, url.Values{"exclude[cluster]": {strings.ToUpper(mixedBeta)}})
	require.Len(t, excluded, 1, "exclude must ignore case in the stored alias and the input")
	require.Equal(t, alphaUUID, fmt.Sprint(excluded[0].(map[string]any)["cluster_uuid"]))

	require.Len(t, rows(t, url.Values{"filter[exact:cluster]": {"mixed-case"}}), 0,
		"exact stays a whole alias, never a substring")
	require.Len(t, rows(t, url.Values{"filter[cluster]": {"MIXED-CASE"}}), 2,
		"include stays the case-insensitive substring union")

	// Namespace leg: the legacy namespace mapper filters cluster through a
	// `clusters` subquery (applyParamFilter with an empty uuid column) instead
	// of the native c.* atoms, so it is a second code path carrying the same
	// rule. The same mixed-case fixtures make a lost LOWER() on either side
	// visible here too: the subquery lowers the bound value only.
	for _, cl := range []struct{ id, alias string }{{alphaUUID, mixedAlpha}, {betaUUID, mixedBeta}} {
		_, err = pool.Exec(ctx, `
			INSERT INTO namespace_recommendation_sets
				(org_id, cluster_uuid, namespace_name, term, engine, stale,
				 rec_cpu_request_millicores, rec_cpu_limit_millicores, rec_memory_request_kib, rec_memory_limit_kib,
				 current_cpu_request_millicores, current_cpu_limit_millicores, current_memory_request_kib, current_memory_limit_kib,
				 confidence_level, notification_codes, monitoring_start_time, monitoring_end_time, updated_at)
			VALUES ($1, $2::uuid, 'ns-mixed', 'short', 'cost', false,
				 4000, 8000, 8388608, 16777216, 5000, 10000, 10485760, 20971520,
				 0.9, '{}', now() - 7 * interval '1 day', now() - interval '1 minute', now())`,
			testutil.TestOrgID, cl.id)
		require.NoError(t, err)
	}

	nsApp := permsApp(nil, func(v1 *echo.Group) {
		v1.GET("/recommendations/openshift/namespace", api.GetNamespaceRecommendationSetList)
	})
	nsRows := func(t *testing.T, params url.Values) []any {
		t.Helper()
		code, body := getJSON(t, nsApp, testutil.TestOrgID, base+"/namespace", params)
		require.Equal(t, http.StatusOK, code, "params %v: %s", params, metaMessage(body))
		data, _ := body["data"].([]any)
		return data
	}

	require.Len(t, nsRows(t, nil), 2, "baseline: both namespace rows")

	nsExact := nsRows(t, url.Values{"filter[exact:cluster]": {strings.ToUpper(mixedAlpha)}})
	require.Len(t, nsExact, 1, "namespace exact must ignore case in the stored alias and the input")
	require.Equal(t, alphaUUID, fmt.Sprint(nsExact[0].(map[string]any)["cluster_uuid"]))

	nsExcluded := nsRows(t, url.Values{"exclude[cluster]": {strings.ToUpper(mixedBeta)}})
	require.Len(t, nsExcluded, 1, "namespace exclude must ignore case in the stored alias and the input")
	require.Equal(t, alphaUUID, fmt.Sprint(nsExcluded[0].(map[string]any)["cluster_uuid"]))

	// Container-compat leg: the legacy container mapper resolves the alias
	// through the `recommendation_sets.cluster_uuid IN (SELECT …)` subquery,
	// where BOTH sides must be lowered. Neither side alone is enough: the
	// bound value is already lower here, so mutating only the stored side
	// leaves the other leg green.
	compatApp := permsApp(nil, func(v1 *echo.Group) {
		v1.GET("/recommendations/openshift/container", api.GetNativeCompatRecommendationSetList)
	})
	compatRows := func(t *testing.T, params url.Values) []any {
		t.Helper()
		code, body := getJSON(t, compatApp, testutil.TestOrgID, base+"/container", params)
		require.Equal(t, http.StatusOK, code, "params %v: %s", params, metaMessage(body))
		data, _ := body["data"].([]any)
		return data
	}

	require.Len(t, compatRows(t, nil), 2, "baseline: both container-compat rows")

	compatExact := compatRows(t, url.Values{"filter[exact:cluster]": {strings.ToUpper(mixedAlpha)}})
	require.Len(t, compatExact, 1, "container-compat exact must ignore case in the stored alias")
	require.Equal(t, alphaUUID, fmt.Sprint(compatExact[0].(map[string]any)["cluster_uuid"]))

	compatExcluded := compatRows(t, url.Values{"exclude[cluster]": {strings.ToUpper(mixedBeta)}})
	require.Len(t, compatExcluded, 1, "container-compat exclude must ignore case in the stored alias")
	require.Equal(t, alphaUUID, fmt.Sprint(compatExcluded[0].(map[string]any)["cluster_uuid"]))
}

// TestClusterFilterModes_CollisionIsRejected pins the one input the modes
// refuse: a value that is both kept and dropped has no answer, and a 200
// minus itself is indistinguishable from a filter bug. Every surface answers
// the same 400 the container list has always answered.
func TestClusterFilterModes_CollisionIsRejected(t *testing.T) {
	fx := seedClusterModeFixture(t)
	app := clusterModesApp(unrestrictedHeatmapPerms())

	collisions := []struct {
		name       string
		cluster    url.Values
		wantDetail string
	}{
		{
			"exclude colliding with include",
			url.Values{"filter[cluster]": {"mode-prod"}, "exclude[cluster]": {"mode-prod"}},
			"exclude and include cannot share values for cluster",
		},
		{
			"exclude colliding with exact",
			url.Values{"filter[exact:cluster]": {"mode-prod-east"}, "exclude[cluster]": {"mode-prod-east"}},
			"exclude and exact cannot share values for cluster",
		},
	}

	for _, surface := range clusterModeSurfaces() {
		surface := surface
		t.Run(surface.name, func(t *testing.T) {
			for _, c := range collisions {
				c := c
				t.Run(c.name, func(t *testing.T) {
					params := clusterModeParams(surface.extra, c.cluster)
					code, body := getJSON(t, app, fx.orgID, clusterModesBase+surface.path, params)
					require.Equal(t, http.StatusBadRequest, code, "params %v: %v", c.cluster, body)
					assert.Contains(t, metaMessage(body), c.wantDetail)
				})
			}
		})
	}
}

// TestClusterFilterModes_PartialGrant_EverySurface pins the permission half:
// every mode composes with the caller's grant and can only narrow it. The
// grant here is a single cluster, so an include that resolves to three returns
// one, and an exclude can never bring back a cluster outside the grant.
func TestClusterFilterModes_PartialGrant_EverySurface(t *testing.T) {
	fx := seedClusterModeFixture(t)
	app := clusterModesApp(map[string][]string{"openshift.cluster": {fx.prodEast}})

	modes := []struct {
		name    string
		cluster url.Values
		want    int
	}{
		{"no cluster parameter stays inside the grant", nil, 1},
		{"include union narrowed to the grant", url.Values{"filter[cluster]": {"mode-prod"}}, 1},
		{"include outside the grant is empty", url.Values{"filter[cluster]": {"mode-staging"}}, 0},
		{"exact match inside the grant", url.Values{"filter[exact:cluster]": {"mode-prod-east"}}, 1},
		{"exact match outside the grant is empty", url.Values{"filter[exact:cluster]": {"mode-prod-west"}}, 0},
		{"exclude of another cluster keeps the grant", url.Values{"exclude[cluster]": {"mode-staging"}}, 1},
		{"exclude of the granted cluster is empty", url.Values{"exclude[cluster]": {"mode-prod-east"}}, 0},
	}

	for _, surface := range clusterModeSurfaces() {
		surface := surface
		t.Run(surface.name, func(t *testing.T) {
			for _, mode := range modes {
				mode := mode
				t.Run(mode.name, func(t *testing.T) {
					params := clusterModeParams(surface.extra, mode.cluster)
					code, body := getJSON(t, app, fx.orgID, clusterModesBase+surface.path, params)
					require.Equal(t, http.StatusOK, code, "params %v: %s", mode.cluster, metaMessage(body))
					assert.Equal(t, mode.want, surface.count(t, body),
						"params %v returned the wrong cluster scope; rows: %v", mode.cluster, body["data"])
				})
			}
		})
	}
}
