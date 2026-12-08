package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/vm"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #977 matrix: the ten single-object and per-cluster-history routes must mean
// the same three modes as every list surface (#970) — filter[cluster] unions its
// matches, filter[exact:cluster] binds one whole alias case-insensitively,
// exclude[cluster] subtracts, repeats are OR'd, and the grant narrows the
// result. Before this they read a single spelling: the query gate accepted
// filter[exact:cluster] and exclude[cluster], and the answer was the unfiltered
// object. #979 adds /instance-types, the eleventh surface of the same kind: it
// read only the flat cluster_uuid, so an alias was a 400 and every filter mode
// was rejected by the gate.
//
// The eleven are not one family, and the matrix keeps their difference:
//
//	family A (one object)      /nodes/{node}, /node/{id}/hourly-utilization,
//	                           /pvcs/detail, /quota/detail,
//	                           /cluster-quota/detail, /vm/detail
//	family B (rows carry it)   /vms/{vm_name}/history, /gpu/timeslicing/history
//	family C (one object)      /gpu/timeslicing/{node}, /vm/hourly-activity,
//	                           /instance-types
//
// A and C render one cluster: a request resolving to two is the shared 400
// "resolves to N clusters". B's rows carry the cluster, so it returns both.
// The empty outcome stays each route's own (404 for the object lookups, 200 +
// empty series for the hourly ones, 200 + empty page for B) — deliberately not
// harmonised.
//
// Fixture: two aliases share "detail-prod" (alpha, beta) and one is stored
// mixed case (Detail-Staging), so a substring union of two, a case-insensitive
// literal and a mixed-case stored alias are all observable. Every route holds a
// row for the SAME object name on every cluster — the shape a union would
// silently merge. The one-cluster legs name beta, never alpha: alpha is inserted
// first, so an ignored filter returns alpha and asserting beta is what makes
// "the filter was dropped" fail instead of passing by heap order.

const clusterDetailBase = "/api/cost-management/v1/recommendations/openshift"

type clusterDetailFixture struct {
	orgID   string
	alpha   string
	beta    string
	staging string
}

func seedClusterDetailFixture(t *testing.T) clusterDetailFixture {
	t.Helper()

	orgID := "org-cluster-detail-" + uuid.New().String()[:8]
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	database.DB = testutil.OpenTestGORM(pool)
	t.Cleanup(func() {
		database.Pool = nil
		database.DB = nil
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

	fx := clusterDetailFixture{
		orgID:   orgID,
		alpha:   uuid.New().String(),
		beta:    uuid.New().String(),
		staging: uuid.New().String(),
	}
	for _, row := range []struct{ alias, id string }{
		{"detail-prod-alpha", fx.alpha},
		{"detail-prod-beta", fx.beta},
		{"Detail-Staging", fx.staging},
	} {
		_, err = pool.Exec(ctx, `
			INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
			VALUES (1, $1::uuid, $2, 'src-detail-'||$2, now())`, row.id, row.alias)
		require.NoError(t, err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	reportDate := now.AddDate(0, 0, -1).Truncate(24 * time.Hour)
	testutil.EnsureMonthlyPartition(t, pool, "hourly_node_digests", reportDate)
	testutil.EnsureMonthlyPartition(t, pool, "hourly_vm_digests", reportDate)

	for i, id := range []string{fx.alpha, fx.beta, fx.staging} {
		suffix := string(rune('a' + i))
		machineset := "detail-ms-" + suffix

		_, err = pool.Exec(ctx, `
			INSERT INTO node_recommendations (
				org_id, cluster_uuid, node, term, engine,
				cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
				cpu_overcommit_ratio, category, idle_state,
				stranded_resource, pod_count, trend_slope, notification_codes,
				machineset_name, instance_type, node_count_reduction,
				estimated_savings_cents, updated_at
			) VALUES ($1, $2::uuid, 'detail-node', 'medium', 'cost', 0.5, 0.5, 0.5, 0.5, 1.0,
				'optimized', 'active', NULL, 5, 0, '{}', $3, 'm5.large', 0, 1000, now())`,
			fx.orgID, id, machineset)
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO node_gpu_timeslicing_recommendations (
				org_id, cluster_uuid, node_name, gpu_model, term,
				recommended_replicas, confidence, confidence_level,
				candidate_count, impacted_count,
				candidate_containers, impacted_containers,
				notification_codes, estimated_savings_cents, savings_per_gpu_cents
			) VALUES ($1, $2::uuid, 'detail-gpu-node', 'Tesla T4', 'short', 4, 0.7, 0.7, 1, 0,
				'[]'::jsonb, '[]'::jsonb, '{36}', 40000, 10000)`,
			fx.orgID, id)
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO node_gpu_timeslicing_recommendation_history (
				org_id, cluster_uuid, node_name, gpu_model, term,
				recommended_replicas, confidence, candidate_count, impacted_count,
				estimated_savings_cents
			) VALUES ($1, $2::uuid, 'detail-gpu-node', 'Tesla T4', 'short', 4, 0.7, 1, 0, 40000)`,
			fx.orgID, id)
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO hourly_node_digests (
				org_id, cluster_uuid, node_name, report_date, hour,
				cpu_usage_p95_mc, mem_usage_p95_kib, sample_count, max_pod_count
			) VALUES ($1, $2::uuid, 'detail-hourly-node', $3, 0, 100, 2048, 4, 10)`,
			fx.orgID, id, reportDate)
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO hourly_vm_digests (
				org_id, cluster_uuid, namespace, vm_name, report_date, hour,
				cpu_usage_p95_mc, mem_usage_p95_kib, sample_count,
				disk_read_iops_p95, disk_write_iops_p95
			) VALUES ($1, $2::uuid, 'detail-ns', 'detail-vm', $3, 0, 150, 4096, 4, 50, 30)`,
			fx.orgID, id, reportDate)
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO vm_recommendations (
				org_id, cluster_uuid, vm_name, namespace, guest_os,
				current_vcpu, current_memory_gib, recommended_vcpu, recommended_memory_gib,
				guest_agent_detected, confidence, term, engine,
				category, estimated_savings_cents, savings_currency, last_recommended_at
			) VALUES ($1, $2::uuid, 'detail-vm', 'detail-ns', 'RHEL 9.2', 4, 16, 2, 8, true,
				'high', 'medium_term', 'cost', 'optimized', 1000, 'USD', now())`,
			fx.orgID, id)
		require.NoError(t, err)

		// vm_recommendation_history stores the cluster as TEXT under cluster_id.
		_, err = pool.Exec(ctx, `
			INSERT INTO vm_recommendation_history (
				org_id, cluster_id, vm_name, namespace, term, engine,
				recommended_vcpu, recommended_memory_gib, created_at
			) VALUES ($1, $2, 'detail-vm', 'detail-ns', 'short_term', 'cost', 2, 8, $3)`,
			fx.orgID, id, now)
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO pvc_recommendation_sets (
				org_id, cluster_uuid, namespace, persistentvolumeclaim, recommendation_type
			) VALUES ($1, $2::uuid, 'detail-ns', 'detail-pvc', 'resize')`, fx.orgID, id)
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO quota_recommendation_sets (
				org_id, cluster_uuid, namespace, quota_name, recommendation_type
			) VALUES ($1, $2::uuid, 'detail-ns', 'detail-quota', 'resize')`, fx.orgID, id)
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `
			INSERT INTO cluster_quota_recommendation_sets (
				org_id, cluster_uuid, cluster_quota_name, recommendation_type
			) VALUES ($1, $2::uuid, 'detail-crq', 'resize')`, fx.orgID, id)
		require.NoError(t, err)

		// #979: the instance-types catalog is cluster-grain, so it joins this
		// matrix as a one-object surface. One record per cluster keeps
		// "rows == 1" true for a single-cluster answer and makes a merged
		// answer observable as two.
		require.NoError(t, vm.UpsertClusterInstanceTypes(ctx, pool, fx.orgID, uuid.MustParse(id), vm.ClusterInstanceTypesPayload{
			ClusterUUID: id,
			CollectedAt: now,
			InstanceTypes: []vm.ClusterInstanceTypeRecord{
				{Name: "detail-inst-" + suffix, Series: "general-purpose", VCPU: 2, MemoryGiB: 8},
			},
		}))
	}

	// GPU digests live on staging ONLY, for a node no cluster has a persisted
	// row for. That is the live-fallback leg: a request narrowed to another
	// cluster must not collect staging's node from the fallback.
	start := testutil.RecentStart()
	for i := 0; i < 7; i++ {
		testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
			OrgID:         fx.orgID,
			IntervalStart: start.AddDate(0, 0, i),
			ClusterUUID:   fx.staging,
			Namespace:     "detail-ns",
			Workload:      "detail-train",
			WorkloadType:  "deployment",
			ContainerName: "gpu-main",
			GPUModelName:  "NVIDIA T4",
			NodeName:      "detail-live-node",
			FBUsageMinMiB: 100, FBUsageMaxMiB: 500, FBUsageAvgMiB: 300,
			SMActiveMin: 0.05, SMActiveMax: 0.15, SMActiveAvg: 0.10,
			DRAMActiveMin: 0.02, DRAMActiveMax: 0.08, DRAMActiveAvg: 0.05,
		})
	}

	return fx
}

// clusterDetailApp mounts the ten routes #977 covers, with fixed permissions so
// one fixture serves the unrestricted and the partial-grant leg.
func clusterDetailApp(perms map[string][]string) *echo.Echo {
	return permsApp(perms, func(v1 *echo.Group) {
		v1.GET("/recommendations/openshift/nodes/:node", api.GetNodeUtilizationDetail)
		v1.GET("/recommendations/openshift/gpu/timeslicing/history", api.GetNodeGPUTimeslicingRecommendationHistory)
		v1.GET("/recommendations/openshift/gpu/timeslicing/:node", api.GetNodeGPUTimeslicingDetail)
		v1.GET("/recommendations/openshift/node/:id/hourly-utilization", api.GetNodeHourlyUtilization)
		v1.GET("/recommendations/openshift/vm/hourly-activity", api.GetVMHourlyActivity)
		v1.GET("/recommendations/openshift/vm/detail", api.GetVMRecommendationDetail)
		v1.GET("/recommendations/openshift/vms/:vm_name/history", api.GetVMRecommendationHistory)
		v1.GET("/recommendations/openshift/pvcs/detail", api.GetPVCRecommendationDetail)
		v1.GET("/recommendations/openshift/quota/detail", api.GetQuotaRecommendationDetail)
		v1.GET("/recommendations/openshift/cluster-quota/detail", api.GetClusterQuotaRecommendationDetail)
		v1.GET("/recommendations/openshift/instance-types", api.GetClusterInstanceTypes)
	})
}

// clusterDetailSurfaces is the ten-route table. oneCluster marks the routes that
// render a single cluster (A and C); the empty outcome is each route's own.
type clusterDetailSurface struct {
	name            string
	path            string
	extra           url.Values
	requiresCluster bool
	oneCluster      bool
	emptyStatus     int
	// rows reports how many records the answer carries (1 for an object).
	rows func(t *testing.T, body map[string]any) int
	// clusters reports which clusters the answer names, when its shape carries
	// them; nil for the hourly series, whose rows have no cluster column.
	clusters func(t *testing.T, body map[string]any) []string
}

func clusterDetailSurfaces() []clusterDetailSurface {
	// The single-object routes answer the object at the top level, not under
	// "data" — /nodes/{node}, /pvcs/detail, /quota/detail,
	// /cluster-quota/detail and /vm/detail. Require a rendered cluster so an
	// error envelope cannot pass as one record.
	object := func(t *testing.T, body map[string]any) int {
		t.Helper()
		require.NotEmpty(t, fmt.Sprint(body["cluster_uuid"]), "expected one object, got %v", body)
		return 1
	}
	array := func(t *testing.T, body map[string]any) int {
		t.Helper()
		return metaCount(body)
	}
	// dataLen counts the array alone; the GPU detail answers {data: [...]}
	// without a meta block.
	dataLen := func(t *testing.T, body map[string]any) int {
		t.Helper()
		rows, ok := body["data"].([]any)
		require.True(t, ok, "expected a data array, got %v", body)
		return len(rows)
	}
	return []clusterDetailSurface{
		{
			name: "_1_nodes", path: "/nodes/detail-node",
			oneCluster: true, emptyStatus: http.StatusNotFound,
			rows:     object,
			clusters: rootClusterUUID,
		},
		{
			name: "_2_gpu_detail", path: "/gpu/timeslicing/detail-gpu-node",
			oneCluster: true, emptyStatus: http.StatusNotFound,
			rows:     dataLen,
			clusters: rowClusters("cluster_uuid"),
		},
		{
			name: "_3_node_hourly", path: "/node/detail-hourly-node/hourly-utilization",
			requiresCluster: true, oneCluster: true, emptyStatus: http.StatusOK,
			rows: array,
		},
		{
			name: "_4_vm_hourly", path: "/vm/hourly-activity",
			extra:           url.Values{"vm_name": {"detail-vm"}, "namespace": {"detail-ns"}},
			requiresCluster: true, oneCluster: true, emptyStatus: http.StatusOK,
			rows: array,
		},
		{
			name: "_5_vm_history", path: "/vms/detail-vm/history",
			extra:           url.Values{"namespace": {"detail-ns"}, "term": {"short"}, "engine": {"cost"}},
			requiresCluster: true, emptyStatus: http.StatusOK,
			rows:     array,
			clusters: rowClusters("cluster_id"),
		},
		{
			name: "_6_gpu_history", path: "/gpu/timeslicing/history",
			extra:           url.Values{"node_name": {"detail-gpu-node"}},
			requiresCluster: true, emptyStatus: http.StatusOK,
			rows:     array,
			clusters: rowClusters("cluster_uuid"),
		},
		{
			name: "_7_pvc_detail", path: "/pvcs/detail",
			extra:           url.Values{"namespace": {"detail-ns"}, "persistentvolumeclaim": {"detail-pvc"}},
			requiresCluster: true, oneCluster: true, emptyStatus: http.StatusNotFound,
			rows:     object,
			clusters: rootClusterUUID,
		},
		{
			name: "_8_quota_detail", path: "/quota/detail",
			extra:           url.Values{"namespace": {"detail-ns"}, "quota_name": {"detail-quota"}},
			requiresCluster: true, oneCluster: true, emptyStatus: http.StatusNotFound,
			rows:     object,
			clusters: rootClusterUUID,
		},
		{
			name: "_9_cluster_quota_detail", path: "/cluster-quota/detail",
			extra:           url.Values{"cluster_quota_name": {"detail-crq"}},
			requiresCluster: true, oneCluster: true, emptyStatus: http.StatusNotFound,
			rows:     object,
			clusters: rootClusterUUID,
		},
		{
			name: "_10_vm_detail", path: "/vm/detail",
			extra:           url.Values{"vm_name": {"detail-vm"}, "namespace": {"detail-ns"}},
			requiresCluster: true, oneCluster: true, emptyStatus: http.StatusNotFound,
			rows:     object,
			clusters: rootClusterUUID,
		},
		{
			// #979: the catalog is cluster-grain, so it is the same one-cluster
			// family — its empty outcome is the 200 shape with no instance
			// types, not a 404.
			name: "_11_instance_types", path: "/instance-types",
			requiresCluster: true, oneCluster: true, emptyStatus: http.StatusOK,
			rows: func(t *testing.T, body map[string]any) int {
				t.Helper()
				items, ok := body["instance_types"].([]any)
				require.True(t, ok, "expected an instance_types array, got %v", body)
				return len(items)
			},
			clusters: rootClusterUUID,
		},
	}
}

// rootClusterUUID reads the cluster of a single-object response, which sits at
// the top level on /nodes/{node}, /pvcs/detail, /quota/detail,
// /cluster-quota/detail and /vm/detail.
func rootClusterUUID(t *testing.T, body map[string]any) []string {
	t.Helper()
	v := fmt.Sprint(body["cluster_uuid"])
	if v == "" || v == "<nil>" {
		return nil
	}
	return []string{v}
}

func rowClusters(field string) func(t *testing.T, body map[string]any) []string {
	return func(t *testing.T, body map[string]any) []string {
		t.Helper()
		rows, _ := body["data"].([]any)
		seen := make(map[string]struct{}, len(rows))
		out := make([]string, 0, len(rows))
		for _, r := range rows {
			row, _ := r.(map[string]any)
			if row == nil {
				continue
			}
			v := fmt.Sprint(row[field])
			if v == "" {
				continue
			}
			if _, dup := seen[v]; dup {
				continue
			}
			seen[v] = struct{}{}
			out = append(out, v)
		}
		sort.Strings(out)
		return out
	}
}

type detailModeKind int

const (
	detailOneCluster detailModeKind = iota // reads exactly the clusters in want
	detailTwoClusters
	detailEmpty     // resolves to nothing readable
	detailCollision // the same value kept and dropped
	detailMissing   // no cluster named at all
)

type detailMode struct {
	name   string
	kind   detailModeKind
	params url.Values
	want   []string
}

// clusterDetailModes is the mode table. The one-cluster legs name BETA: alpha is
// inserted first, so asserting beta is what makes "the filter was dropped" fail.
func clusterDetailModes(fx clusterDetailFixture) []detailMode {
	return []detailMode{
		{
			name:   "identity UUID",
			kind:   detailOneCluster,
			params: url.Values{"cluster_uuid": {fx.beta}},
			want:   []string{fx.beta},
		},
		{
			name:   "identity alias",
			kind:   detailOneCluster,
			params: url.Values{"cluster_uuid": {"detail-prod-beta"}},
			want:   []string{fx.beta},
		},
		{
			name:   "identity substring unions two",
			kind:   detailTwoClusters,
			params: url.Values{"cluster_uuid": {"detail-prod"}},
			want:   []string{fx.alpha, fx.beta},
		},
		{
			// Whole-alias, case-insensitively; a substring reading of this value
			// would also match nothing, so the case is what this leg pins.
			name:   "exact is a case-insensitive whole alias",
			kind:   detailOneCluster,
			params: url.Values{"filter[exact:cluster]": {"DETAIL-PROD-BETA"}},
			want:   []string{fx.beta},
		},
		{
			// The stored alias is mixed case: lowering only the input would not
			// find it.
			name:   "exact ignores case in the stored alias",
			kind:   detailOneCluster,
			params: url.Values{"filter[exact:cluster]": {"detail-staging"}},
			want:   []string{fx.staging},
		},
		{
			// A partial alias is not a literal: this is the leg that tells an
			// applied exact clause from a dropped one.
			name:   "exact is not a substring",
			kind:   detailEmpty,
			params: url.Values{"filter[exact:cluster]": {"detail-prod"}},
		},
		{
			name:   "repeated includes are OR'd",
			kind:   detailTwoClusters,
			params: url.Values{"filter[cluster]": {"detail-prod-alpha", "detail-prod-beta"}},
			want:   []string{fx.alpha, fx.beta},
		},
		{
			name: "include and exclude compose",
			kind: detailOneCluster,
			params: url.Values{
				"filter[cluster]":  {"detail-prod"},
				"exclude[cluster]": {"detail-prod-alpha"},
			},
			want: []string{fx.beta},
		},
		{
			// Same cluster, two spellings: subtraction, not a collision.
			name: "exclude of the identity in another spelling empties the scope",
			kind: detailEmpty,
			params: url.Values{
				"cluster_uuid":     {fx.beta},
				"exclude[cluster]": {"detail-prod-beta"},
			},
		},
		{
			name: "the same value kept and dropped is the shared 400",
			kind: detailCollision,
			params: url.Values{
				"cluster_uuid":     {fx.beta},
				"exclude[cluster]": {fx.beta},
			},
		},
		{
			name:   "an unreadable identity is the route's empty outcome",
			kind:   detailEmpty,
			params: url.Values{"cluster_uuid": {"no-such-cluster"}},
		},
		{
			name: "an unknown exclude subtracts nothing",
			kind: detailOneCluster,
			params: url.Values{
				"cluster_uuid":     {fx.beta},
				"exclude[cluster]": {"no-such-cluster"},
			},
			want: []string{fx.beta},
		},
		{
			name: "missing cluster parameter",
			kind: detailMissing,
		},
	}
}

// TestClusterFilterModes_EveryDetailSurface is the contract on the ten routes:
// every mode is read and composed, a set larger than one on a single-object
// route is the shared 400, and emptiness renders each route's own outcome.
func TestClusterFilterModes_EveryDetailSurface(t *testing.T) {
	fx := seedClusterDetailFixture(t)
	app := clusterDetailApp(unrestrictedHeatmapPerms())

	for _, surface := range clusterDetailSurfaces() {
		surface := surface
		t.Run(surface.name, func(t *testing.T) {
			for _, mode := range clusterDetailModes(fx) {
				mode := mode
				t.Run(mode.name, func(t *testing.T) {
					code, body := getJSON(t, app, fx.orgID, clusterDetailBase+surface.path,
						clusterModeParams(surface.extra, mode.params))

					switch mode.kind {
					case detailMissing:
						if !surface.requiresCluster {
							t.Skip("cluster is optional on this route")
						}
						require.Equal(t, http.StatusBadRequest, code, "body: %v", body)
						// Each route names its own parameter list
						// ("cluster_uuid and namespace are required", ...);
						// the contract is that the parameter is named and the
						// answer is a 400.
						assert.Contains(t, metaMessage(body), "cluster_uuid")
						assert.Contains(t, metaMessage(body), "required")

					case detailCollision:
						require.Equal(t, http.StatusBadRequest, code, "body: %v", body)
						assert.Contains(t, metaMessage(body), "exclude and include cannot share values for cluster")

					case detailEmpty:
						require.Equal(t, surface.emptyStatus, code,
							"a request that resolves to no readable cluster keeps this route's empty outcome; body: %v", body)
						if surface.emptyStatus == http.StatusOK {
							assert.Equal(t, 0, surface.rows(t, body))
						}

					case detailOneCluster, detailTwoClusters:
						if surface.oneCluster && len(mode.want) > 1 {
							require.Equal(t, http.StatusBadRequest, code,
								"one object cannot carry %d clusters; body: %v", len(mode.want), body)
							assert.Contains(t, metaMessage(body),
								fmt.Sprintf("resolves to %d clusters", len(mode.want)))
							return
						}
						require.Equal(t, http.StatusOK, code, "params %v: %s", mode.params, metaMessage(body))
						assert.Equal(t, len(mode.want), surface.rows(t, body),
							"params %v returned the wrong number of records; rows: %v", mode.params, body["data"])
						if surface.clusters != nil {
							assert.ElementsMatch(t, mode.want, surface.clusters(t, body),
								"params %v must read exactly %v; rows: %v", mode.params, mode.want, body["data"])
						}
					}
				})
			}
		})
	}
}

// TestClusterFilterModes_DetailPartialGrant pins the permission half: every mode
// composes with the grant and can only narrow it. A two-cluster alias narrowed
// by a one-cluster grant is a single-cluster request, not an ambiguity.
func TestClusterFilterModes_DetailPartialGrant(t *testing.T) {
	fx := seedClusterDetailFixture(t)
	app := clusterDetailApp(map[string][]string{"openshift.cluster": {fx.beta}})

	for _, surface := range clusterDetailSurfaces() {
		surface := surface
		t.Run(surface.name, func(t *testing.T) {
			t.Run("include narrowed to the grant", func(t *testing.T) {
				code, body := getJSON(t, app, fx.orgID, clusterDetailBase+surface.path,
					clusterModeParams(surface.extra, url.Values{"cluster_uuid": {"detail-prod"}}))
				require.Equal(t, http.StatusOK, code,
					"the alias resolves to two clusters, the grant to one — that is one cluster, not a 400; body: %v", body)
				assert.Equal(t, 1, surface.rows(t, body))
				if surface.clusters != nil {
					assert.ElementsMatch(t, []string{fx.beta}, surface.clusters(t, body))
				}
			})

			t.Run("include outside the grant keeps the empty outcome", func(t *testing.T) {
				code, body := getJSON(t, app, fx.orgID, clusterDetailBase+surface.path,
					clusterModeParams(surface.extra, url.Values{"cluster_uuid": {"detail-staging"}}))
				require.Equal(t, surface.emptyStatus, code,
					"a cluster outside the grant is unreadable, not found; body: %v", body)
			})

			t.Run("exclude of the granted cluster keeps the empty outcome", func(t *testing.T) {
				code, body := getJSON(t, app, fx.orgID, clusterDetailBase+surface.path,
					clusterModeParams(surface.extra, url.Values{
						"cluster_uuid":     {fx.beta},
						"exclude[cluster]": {"detail-prod-beta"},
					}))
				require.Equal(t, surface.emptyStatus, code, "body: %v", body)
			})
		})
	}
}

// TestClusterFilterModes_GPULiveFallbackUsesTheNarrowedSet pins the one leg the
// mode table cannot see: when the persisted query has no rows, the GPU
// time-slicing detail recomputes from live digests for the clusters the request
// resolved to. Staging holds live digests for a node with no persisted row, so a
// request narrowed to alpha must 404 — if the fallback still received the whole
// grant, it would answer with staging's node under alpha's request.
func TestClusterFilterModes_GPULiveFallbackUsesTheNarrowedSet(t *testing.T) {
	fx := seedClusterDetailFixture(t)
	app := clusterDetailApp(unrestrictedHeatmapPerms())

	// The exact spelling is the lever: the pre-#977 route ignored it, so its
	// narrowed set was the whole grant and the fallback collected staging's
	// node for any request. A plain filter[cluster] would not show the bug —
	// that spelling was already applied to the fallback.
	t.Run("the live fallback does produce the node for staging", func(t *testing.T) {
		code, body := getJSON(t, app, fx.orgID, clusterDetailBase+"/gpu/timeslicing/detail-live-node",
			url.Values{"filter[exact:cluster]": {"Detail-Staging"}})
		require.Equal(t, http.StatusOK, code,
			"without this the next leg could pass because the fallback found nothing at all; body: %v", body)
		assert.ElementsMatch(t, []string{fx.staging}, rowClusters("cluster_uuid")(t, body))
	})

	t.Run("a request narrowed to another cluster does not collect it", func(t *testing.T) {
		code, body := getJSON(t, app, fx.orgID, clusterDetailBase+"/gpu/timeslicing/detail-live-node",
			url.Values{"filter[exact:cluster]": {"detail-prod-alpha"}})
		require.Equal(t, http.StatusNotFound, code,
			"the live fallback must receive the narrowed set; body: %v", body)
	})
}
