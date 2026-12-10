package api_test

// #1162 (§4 part B): the snapshot family, the workload-type vocabulary and PVC
// detail are namespace-grain — their rows carry a namespace, so an
// openshift.project grant narrows them instead of being ignored. Before this,
// a project-only caller read every namespace in the organization on these
// five surfaces: the shared cluster helper reported "unscoped" because the
// caller held no cluster grant, and none of these routes added a namespace
// predicate of its own (V21-LEG1-S01-01 and S01-02).
//
// Fixture values are deliberately distinct per namespace — different costs,
// counts and workload types — so a leaked namespace changes an aggregate, not
// just a row count. A same-value collision would let a fan-out-immune
// assertion pass while the bug lived.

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
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

const (
	nsScopeOwn   = "ns-own"
	nsScopeOther = "ns-other"
)

func nsScopeProjectPerms(namespaces ...string) map[string][]string {
	return map[string][]string{"openshift.project": namespaces}
}

func nsScopeWildcardPerms() map[string][]string {
	return map[string][]string{"openshift.project": {"*"}}
}

// seedNamespaceScopeOrg seeds one cluster with two namespaces whose values
// differ at every aggregate the probes read:
//
//	ns-own   → 2 snapshots, 111 cents, workload type Deployment, one PVC
//	ns-other → 3 snapshots, 999 cents, workload type StatefulSet, one PVC
func seedNamespaceScopeOrg(t *testing.T, ctx context.Context) {
	t.Helper()
	pool := database.GetPool()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`,
		testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, org_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $2, $1, 'ns-scope-cluster', 'src-ns-scope', now()) ON CONFLICT DO NOTHING`,
		testutil.TestClusterUUID, testutil.TestOrgID)
	require.NoError(t, err)

	rows := []struct {
		namespace    string
		snapshotName string
		workloadType string
		pvcName      string
		costCents    int
		ageDays      int
	}{
		{nsScopeOwn, "snap-own-1", "Deployment", "pvc-own", 100, 3},
		{nsScopeOwn, "snap-own-2", "Deployment", "", 11, 40},
		{nsScopeOther, "snap-other-1", "StatefulSet", "pvc-other", 333, 5},
		{nsScopeOther, "snap-other-2", "StatefulSet", "", 333, 45},
		{nsScopeOther, "snap-other-3", "StatefulSet", "", 333, 100},
	}
	for _, r := range rows {
		_, err = pool.Exec(ctx, `INSERT INTO snapshot_recommendation_sets
			(org_id, cluster_uuid, namespace, snapshot_name, recommendation_type,
			 estimated_cost_cents, age_days, creation_timestamp)
			VALUES ($1, $2, $3, $4, 'orphaned', $5, $6, now() - make_interval(days => $6))`,
			testutil.TestOrgID, testutil.TestClusterUUID, r.namespace, r.snapshotName, r.costCents, r.ageDays)
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `INSERT INTO org_container_keys
			(org_id, cluster_uuid, namespace, workload, workload_type, container_name)
			VALUES ($1, $2, $3, $4, $4, $4)
			ON CONFLICT DO NOTHING`,
			testutil.TestOrgID, testutil.TestClusterUUID, r.namespace, r.workloadType)
		require.NoError(t, err)

		if r.pvcName != "" {
			_, err = pool.Exec(ctx, `INSERT INTO pvc_recommendation_sets
				(org_id, cluster_uuid, namespace, persistentvolumeclaim, term,
				 capacity_bytes, estimated_savings_cents)
				VALUES ($1, $2, $3, $4, 'medium', 10737418240, 500)`,
				testutil.TestOrgID, testutil.TestClusterUUID, r.namespace, r.pvcName)
			require.NoError(t, err)
		}
	}
}

func nsScopeApp(perms map[string][]string) *echo.Echo {
	return permsApp(perms, func(v1 *echo.Group) {
		v1.GET("/recommendations/openshift/snapshots", api.GetSnapshotRecommendations)
		v1.GET("/recommendations/openshift/snapshots/summary", api.GetSnapshotSummary)
		v1.GET("/recommendations/openshift/snapshots/age-distribution", api.GetSnapshotAgeDistribution)
		v1.GET("/recommendations/openshift/snapshots/cost-by-type", api.GetSnapshotCostByType)
		v1.GET("/recommendations/openshift/workload-types", api.GetWorkloadTypes)
		v1.GET("/recommendations/openshift/pvcs/detail", api.GetPVCRecommendationDetail)
	})
}

func nsScopeGET(t *testing.T, perms map[string][]string, path string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	nsScopeApp(perms).ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// snapshotListNamespaces returns the namespaces the flat snapshot list served.
func snapshotListNamespaces(t *testing.T, body string) []string {
	t.Helper()
	var resp struct {
		Data []struct {
			Namespace string `json:"namespace"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp), "body: %s", body)
	out := make([]string, 0, len(resp.Data))
	for _, d := range resp.Data {
		out = append(out, d.Namespace)
	}
	return out
}

func snapshotSummaryNamespaces(t *testing.T, body string) []string {
	t.Helper()
	var resp struct {
		Data []struct {
			Namespace string `json:"namespace"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp), "body: %s", body)
	out := make([]string, 0, len(resp.Data))
	for _, d := range resp.Data {
		out = append(out, d.Namespace)
	}
	return out
}

func snapshotAgeTotal(t *testing.T, body string) int {
	t.Helper()
	var resp struct {
		Total int `json:"total"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp), "body: %s", body)
	return resp.Total
}

func snapshotCostByTypeTotal(t *testing.T, body string) int64 {
	t.Helper()
	var resp struct {
		Data []struct {
			TotalCostCents int64 `json:"total_cost_cents"`
			Count          int   `json:"count"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp), "body: %s", body)
	var total int64
	for _, d := range resp.Data {
		total += d.TotalCostCents
	}
	return total
}

func snapshotCostByTypeCount(t *testing.T, body string) int {
	t.Helper()
	var resp struct {
		Data []struct {
			Count int `json:"count"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp), "body: %s", body)
	total := 0
	for _, d := range resp.Data {
		total += d.Count
	}
	return total
}

func workloadTypes(t *testing.T, body string) []string {
	t.Helper()
	var resp struct {
		Data []string `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp), "body: %s", body)
	return resp.Data
}

// TestSnapshotFamily_ProjectGrantNarrowsToOwnNamespace is V21-LEG1-S01-01: the
// five namespace-grain readers must serve ns-own and only ns-own to a
// project:[ns-own] caller. Each subtest names its own surface, so a partial fix
// fails where it is still broken.
func TestSnapshotFamily_ProjectGrantNarrowsToOwnNamespace(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedNamespaceScopeOrg(t, ctx)
	perms := nsScopeProjectPerms(nsScopeOwn)

	t.Run("list", func(t *testing.T) {
		code, body := nsScopeGET(t, perms, "/api/cost-management/v1/recommendations/openshift/snapshots")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		assert.Equal(t, []string{nsScopeOwn, nsScopeOwn}, snapshotListNamespaces(t, body),
			"the snapshot list must serve the caller's namespace only")
	})

	t.Run("summary", func(t *testing.T) {
		code, body := nsScopeGET(t, perms, "/api/cost-management/v1/recommendations/openshift/snapshots/summary")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		assert.Equal(t, []string{nsScopeOwn}, snapshotSummaryNamespaces(t, body),
			"the summary groups by project and must not include another namespace's group")
	})

	t.Run("age-distribution", func(t *testing.T) {
		code, body := nsScopeGET(t, perms, "/api/cost-management/v1/recommendations/openshift/snapshots/age-distribution")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		assert.Equal(t, 2, snapshotAgeTotal(t, body),
			"two snapshots exist in the caller's namespace; five in the org")
	})

	t.Run("cost-by-type", func(t *testing.T) {
		code, body := nsScopeGET(t, perms, "/api/cost-management/v1/recommendations/openshift/snapshots/cost-by-type")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		assert.Equal(t, int64(111), snapshotCostByTypeTotal(t, body),
			"the caller's namespace holds 111 cents; the org holds 1110")
		assert.Equal(t, 2, snapshotCostByTypeCount(t, body))
	})

	t.Run("workload-types", func(t *testing.T) {
		code, body := nsScopeGET(t, perms, "/api/cost-management/v1/recommendations/openshift/workload-types")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		assert.Equal(t, []string{"Deployment"}, workloadTypes(t, body),
			"the vocabulary must not name another namespace's workload type")
	})
}

// TestSnapshotFamily_ProjectWildcardReadsEveryNamespace is the positive
// control: ["*"] is every namespace, so the narrowing must not deny it.
func TestSnapshotFamily_ProjectWildcardReadsEveryNamespace(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedNamespaceScopeOrg(t, ctx)
	perms := nsScopeWildcardPerms()

	assert.ElementsMatch(t, []string{nsScopeOwn, nsScopeOwn, nsScopeOther, nsScopeOther, nsScopeOther},
		func() []string {
			code, body := nsScopeGET(t, perms, "/api/cost-management/v1/recommendations/openshift/snapshots")
			require.Equal(t, http.StatusOK, code, "body: %s", body)
			return snapshotListNamespaces(t, body)
		}())

	code, body := nsScopeGET(t, perms, "/api/cost-management/v1/recommendations/openshift/snapshots/age-distribution")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Equal(t, 5, snapshotAgeTotal(t, body))

	code, body = nsScopeGET(t, perms, "/api/cost-management/v1/recommendations/openshift/snapshots/cost-by-type")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Equal(t, int64(1110), snapshotCostByTypeTotal(t, body))

	code, body = nsScopeGET(t, perms, "/api/cost-management/v1/recommendations/openshift/workload-types")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.ElementsMatch(t, []string{"Deployment", "StatefulSet"}, workloadTypes(t, body))
}

// TestSnapshotFamily_NodeOnlyDenied pins #1119 on the namespace grain: a node
// grant names nodes, not namespaces, so every one of these readers answers its
// empty shape.
func TestSnapshotFamily_NodeOnlyDenied(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedNamespaceScopeOrg(t, ctx)
	perms := nodeOnlyPerms()

	code, body := nsScopeGET(t, perms, "/api/cost-management/v1/recommendations/openshift/snapshots")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Empty(t, snapshotListNamespaces(t, body))

	code, body = nsScopeGET(t, perms, "/api/cost-management/v1/recommendations/openshift/snapshots/age-distribution")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Equal(t, 0, snapshotAgeTotal(t, body))

	code, body = nsScopeGET(t, perms, "/api/cost-management/v1/recommendations/openshift/snapshots/cost-by-type")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Equal(t, int64(0), snapshotCostByTypeTotal(t, body))

	code, body = nsScopeGET(t, perms, "/api/cost-management/v1/recommendations/openshift/workload-types")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Empty(t, workloadTypes(t, body))
}

// pvcDetailPath builds the resolved detail URL the UI uses.
func pvcDetailPath(namespace, pvcName string) string {
	return "/api/cost-management/v1/recommendations/openshift/pvcs/detail" +
		"?cluster_uuid=" + testutil.TestClusterUUID +
		"&namespace=" + namespace +
		"&persistentvolumeclaim=" + pvcName
}

// TestPVCDetail_ProjectGrantCannotReadAnotherNamespace is V21-LEG1-S01-02: the
// detail route resolved the cluster half only, so a project-only caller read
// any namespace's PVC by naming it. Out-of-scope stays indistinguishable from
// not-found (the #752 convention the quota detail route already follows).
func TestPVCDetail_ProjectGrantCannotReadAnotherNamespace(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedNamespaceScopeOrg(t, ctx)

	code, body := nsScopeGET(t, nsScopeProjectPerms(nsScopeOwn), pvcDetailPath(nsScopeOther, "pvc-other"))
	assert.Equal(t, http.StatusNotFound, code,
		"a project grant must not resolve another namespace's PVC detail; body: %s", body)
	assert.NotContains(t, body, "pvc-other")

	code, body = nsScopeGET(t, nsScopeProjectPerms(nsScopeOwn), pvcDetailPath(nsScopeOwn, "pvc-own"))
	require.Equal(t, http.StatusOK, code, "the caller's own PVC must still resolve; body: %s", body)

	// Positive control: the wildcard names every namespace.
	code, body = nsScopeGET(t, nsScopeWildcardPerms(), pvcDetailPath(nsScopeOther, "pvc-other"))
	require.Equal(t, http.StatusOK, code, "body: %s", body)

	// A node grant names no namespace.
	code, body = nsScopeGET(t, nodeOnlyPerms(), pvcDetailPath(nsScopeOwn, "pvc-own"))
	assert.Equal(t, http.StatusNotFound, code, "body: %s", body)
}

// TestSnapshotFamily_ClusterAndProjectCompose pins the pair: a caller holding
// both grants reads only the named namespace, on the named cluster, and the
// cluster grant alone is unchanged (namespace grain stays unqualified for it).
func TestSnapshotFamily_ClusterAndProjectCompose(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedNamespaceScopeOrg(t, ctx)

	code, body := nsScopeGET(t, map[string][]string{
		"openshift.cluster": {testutil.TestClusterUUID},
		"openshift.project": {nsScopeOwn},
	}, "/api/cost-management/v1/recommendations/openshift/snapshots")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Equal(t, []string{nsScopeOwn, nsScopeOwn}, snapshotListNamespaces(t, body),
		"the two grants intersect: the namespace narrows, the cluster must not widen it")

	// The cluster grant alone keeps reading every namespace on its cluster.
	code, body = nsScopeGET(t, map[string][]string{
		"openshift.cluster": {testutil.TestClusterUUID},
	}, "/api/cost-management/v1/recommendations/openshift/snapshots")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Len(t, snapshotListNamespaces(t, body), 5,
		"a cluster grant is not namespace-qualified; it reads the whole cluster")
}

// TestHCPCapacity_ProjectGrantDenied is the surface the design's §2 table did
// not list and the same mechanism still left open: a fleet-capacity row is one
// cluster's workers, HC counts and scenarios with no namespace column, so a
// project grant neither orders nor narrows it. Found while wiring part B; the
// fix is the cluster-grain deny HCP advisories already got.
func TestHCPCapacity_ProjectGrantDenied(t *testing.T) {
	orgID := "org-hcp-cap-1162"
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })
	hcpCapCleanup(t, orgID)
	t.Cleanup(func() { hcpCapCleanup(t, orgID) })

	seedHCPCapCluster(t, orgID, testutil.TestClusterUUID)
	seedHCPCapRow(t, orgID, testutil.TestClusterUUID, "2026-10-25T14:59:59Z")

	for _, perms := range []map[string][]string{
		{"openshift.project": {"ns-own"}},
		{"openshift.project": {"*"}},
		{"openshift.node": {"node-a"}},
		{"settings.read": {"*"}},
	} {
		e := setupHCPCapEcho(t, perms)
		code, body := hcpCapGET(t, e, orgID, hcpCapBase)
		require.Equal(t, http.StatusOK, code, "non-disclosing, not an error: %v", perms)
		assert.Empty(t, hcpCapData(t, body), "perms %v must not read the org's capacity snapshots", perms)
	}

	// Positive control: the grant that names the cluster keeps the surface.
	e := setupHCPCapEcho(t, map[string][]string{"openshift.cluster": {testutil.TestClusterUUID}})
	code, body := hcpCapGET(t, e, orgID, hcpCapBase)
	require.Equal(t, http.StatusOK, code)
	require.Len(t, hcpCapData(t, body), 1)
}
