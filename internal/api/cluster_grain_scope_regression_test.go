package api_test

// #1162 (V21-LEG1-S03-01, V21-LEG1-S03-02, V21-LEG5-API-A-02): a cluster-grain
// row describes a whole cluster — its recommendation counts, its savings, its
// whole namespace list, its cluster quota. Only an openshift.cluster grant may
// read one. A project grant names namespaces and a node grant names nodes, so
// neither authorises the cluster that happens to contain them (#998's decision,
// applied to every cluster-grain reader instead of two).
//
// Both helpers that decide this today answer "unrestricted" for a caller who
// simply holds no cluster grant — fleetSummaryNeedsClusterFilter returns false
// and dataProjectScope reports a project wildcard as "unscoped" — so the
// cluster list, the cluster detail and cluster-quota serve the org. These
// probes pin the deny, and pin the cluster-grant controls so the deny cannot
// widen into "no one reads clusters".

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func clusterGrainApp(perms map[string][]string) *echo.Echo {
	return permsApp(perms, func(v1 *echo.Group) {
		v1.GET("/recommendations/openshift/clusters", api.GetClusterList)
		v1.GET("/recommendations/openshift/clusters/:cluster", api.GetClusterDetail)
		v1.GET("/recommendations/openshift/cluster-quota", api.GetClusterQuotaRecommendations)
		v1.GET("/recommendations/openshift/cluster-quota/detail", api.GetClusterQuotaRecommendationDetail)
	})
}

func clusterGrainGET(t *testing.T, perms map[string][]string, path string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1"+path, nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	clusterGrainApp(perms).ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// clusterGrainRows returns the served data array and meta.count, so a probe can
// tell "empty page" from "empty because the handler errored".
func clusterGrainRows(t *testing.T, body string) ([]map[string]interface{}, int) {
	t.Helper()
	var resp struct {
		Data []map[string]interface{} `json:"data"`
		Meta struct {
			Count int `json:"count"`
		} `json:"meta"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp), "body: %s", body)
	return resp.Data, resp.Meta.Count
}

func clusterGrainUUIDs(rows []map[string]interface{}) []string {
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, fmt.Sprint(row["cluster_uuid"]))
	}
	return out
}

// TestClusterGrainScope_ProjectOnlyDenied is V21-LEG1-S03-02: a project-only
// identity reads the org's clusters, their counts and their savings.
func TestClusterGrainScope_ProjectOnlyDenied(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedReaderScopeOrg(t, ctx)

	const clustersPath = "/recommendations/openshift/clusters"

	code, body := clusterGrainGET(t, projectOnlyPerms(), clustersPath)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	rows, count := clusterGrainRows(t, body)
	assert.Empty(t, rows,
		"a project grant names no cluster, so /clusters must serve no cluster row (pre-fix: %v)", clusterGrainUUIDs(rows))
	assert.Equal(t, 0, count, "and meta.count must not disclose how many clusters the org has")

	code, body = clusterGrainGET(t, projectOnlyPerms(), clustersPath+"/"+testutil.TestClusterUUID)
	assert.Equal(t, http.StatusNotFound, code,
		"cluster detail is cluster-grain: a project-only identity gets not-found, indistinguishable from an unknown cluster (pre-fix: 200 with the cluster's aggregates; body: %s)", body)

	// CSV is the same read in another encoding.
	code, body = clusterGrainGET(t, projectOnlyPerms(), clustersPath+"?format=csv")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.NotContains(t, body, testutil.TestClusterUUID,
		"the CSV export must not contain a cluster row a project-only identity may not read (pre-fix: every cluster)")
}

// TestClusterGrainScope_ProjectWildcardDenied is V21-LEG5-API-A-02: the
// wildcard made dataProjectScope report "unscoped", which
// clusterGrainDeniedForProjectOnly misread as a cluster grant.
func TestClusterGrainScope_ProjectWildcardDenied(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedReaderScopeOrg(t, ctx)

	perms := map[string][]string{"openshift.project": {"*"}}

	const clustersPath = "/recommendations/openshift/clusters"
	code, body := clusterGrainGET(t, perms, clustersPath)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	rows, count := clusterGrainRows(t, body)
	assert.Empty(t, rows,
		"a project wildcard reads every namespace but still names no cluster (pre-fix: %v)", clusterGrainUUIDs(rows))
	assert.Equal(t, 0, count, "meta.count must not disclose the org's cluster count")

	code, body = clusterGrainGET(t, perms, clustersPath+"/"+testutil.TestClusterUUID)
	assert.Equal(t, http.StatusNotFound, code,
		"cluster detail stays not-found for a project wildcard (pre-fix: 200; body: %s)", body)

	code, body = clusterGrainGET(t, perms, "/recommendations/openshift/cluster-quota")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	rows, count = clusterGrainRows(t, body)
	assert.Empty(t, rows,
		"cluster-quota rows carry the cluster's whole namespace list, so a project wildcard gets none (pre-fix: %v)", clusterGrainUUIDs(rows))
	assert.Equal(t, 0, count, "and meta.count must be zero")

	code, body = clusterGrainGET(t, perms,
		"/recommendations/openshift/cluster-quota/detail?cluster_uuid="+testutil.TestClusterUUID+"&cluster_quota_name=crq-rs")
	assert.Equal(t, http.StatusNotFound, code,
		"cluster-quota detail is cluster-grain (pre-fix: 200 with crq-rs; body: %s)", body)
}

// TestClusterGrainScope_NodeOnlyAgrees is V21-LEG1-S03-01: the cluster detail
// already denied a node-only identity (#1119) while the cluster list served it
// every cluster — the two routes disagreeing about one grain, which is how a
// caller learns a cluster it may not read.
func TestClusterGrainScope_NodeOnlyAgrees(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedReaderScopeOrg(t, ctx)

	const clustersPath = "/recommendations/openshift/clusters"

	code, body := clusterGrainGET(t, nodeOnlyPerms(), clustersPath)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	rows, count := clusterGrainRows(t, body)
	assert.Empty(t, rows,
		"/clusters must agree with /clusters/{c}: a node-only grant reads no cluster row (pre-fix: %v)", clusterGrainUUIDs(rows))
	assert.Equal(t, 0, count, "meta.count must not disclose the org's cluster count")

	code, body = clusterGrainGET(t, nodeOnlyPerms(), clustersPath+"/"+testutil.TestClusterUUID)
	assert.Equal(t, http.StatusNotFound, code,
		"cluster detail stays not-found for a node-only grant, as #1119 left it (body: %s)", body)

	code, body = clusterGrainGET(t, nodeOnlyPerms(), "/recommendations/openshift/cluster-quota")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	rows, count = clusterGrainRows(t, body)
	assert.Empty(t, rows, "cluster-quota is cluster-grain too (pre-fix: every cluster's cluster quota)")
	assert.Equal(t, 0, count, "meta.count must be zero")
}

// TestClusterGrainScope_ControlsUnchanged pins the grants that keep cluster
// grain: the resolver must deny the two identities above without touching a
// cluster grant, its inheritance, or the wildcard.
func TestClusterGrainScope_ControlsUnchanged(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedReaderScopeOrg(t, ctx)

	const clustersPath = "/recommendations/openshift/clusters"

	// A cluster grant reads its own cluster, and only it.
	code, body := clusterGrainGET(t, readerClusterAPerms(), clustersPath)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	rows, count := clusterGrainRows(t, body)
	assert.Equal(t, []string{testutil.TestClusterUUID}, clusterGrainUUIDs(rows),
		"a cluster-A grant still reads exactly cluster A")
	assert.Equal(t, 1, count)

	code, body = clusterGrainGET(t, readerClusterAPerms(), clustersPath+"/"+testutil.TestClusterUUID)
	assert.Equal(t, http.StatusOK, code, "a cluster grant still resolves its own detail (body: %s)", body)

	// A cluster the caller may not read stays not-found.
	code, _ = clusterGrainGET(t, readerClusterAPerms(), clustersPath+"/"+readerClusterB)
	assert.Equal(t, http.StatusNotFound, code, "a cluster-B detail must stay not-found for a cluster-A grant")

	// Composition: the cluster grant opens cluster grain; the project grant
	// narrows namespaces inside it, not the cluster set.
	code, body = clusterGrainGET(t, map[string][]string{
		"openshift.cluster": {testutil.TestClusterUUID},
		"openshift.project": {"ns-rs"},
	}, clustersPath)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	rows, _ = clusterGrainRows(t, body)
	assert.Equal(t, []string{testutil.TestClusterUUID}, clusterGrainUUIDs(rows),
		"a cluster grant plus a project grant keeps cluster grain, bounded by the cluster")

	// Cluster wildcard and global wildcard: unrestricted.
	code, body = clusterGrainGET(t, map[string][]string{"openshift.cluster": {"*"}}, clustersPath)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	rows, count = clusterGrainRows(t, body)
	assert.Len(t, clusterGrainUUIDs(rows), 2, "a cluster wildcard still reads both clusters")
	assert.Equal(t, 2, count)

	code, body = clusterGrainGET(t, map[string][]string{"*": {}}, clustersPath)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	rows, count = clusterGrainRows(t, body)
	assert.Len(t, clusterGrainUUIDs(rows), 2, "the global wildcard still reads both clusters")
	assert.Equal(t, 2, count)

	code, body = clusterGrainGET(t, map[string][]string{"*": {}}, "/recommendations/openshift/cluster-quota")
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	_, count = clusterGrainRows(t, body)
	assert.Equal(t, 2, count, "the global wildcard still reads both clusters' cluster quota")
}
