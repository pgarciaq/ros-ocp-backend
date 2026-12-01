package api_test

// #998 (V20-LEG1-S01-08): quota recommendations are namespace-grain, the same
// grain as containers and PVCs, but every quota route applied cluster scope
// only — and cluster scope is a no-op for an identity that holds
// openshift.project without openshift.cluster. A project-scoped caller
// therefore read every namespace's quota in the org.
//
// The fixture needs two namespaces in one org for the leak to be visible at
// all (a single-namespace org cannot distinguish "scoped" from "unscoped"),
// and a second org so the project predicate is shown to compose with the org
// predicate rather than widen it.
//
// /cluster-quota is cluster-grain and its rows carry the cluster's whole
// namespace list, so a project grant does not imply its parent cluster: a
// project-only identity gets no cluster-quota data (the issue's scope-note
// decision, applied to both readers).

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// quotaSecondOrg has its own quota row in the SAME namespace on the SAME
// cluster as the first org: if the project predicate ever replaced the org
// predicate instead of composing with it, the row count would expose it.
const quotaSecondOrg = "org7654322"

const quotaHiddenNamespace = "ns-other"

// seedQuotaProjectScope adds the two rows the shared reader fixture lacks: a
// quota in a namespace the caller is not granted, and one in the same
// namespace under another org.
func seedQuotaProjectScope(t *testing.T, ctx context.Context) (hiddenQuotaID string) {
	t.Helper()
	pool := database.GetPool()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (2, $1) ON CONFLICT DO NOTHING`, quotaSecondOrg)
	require.NoError(t, err)

	hiddenQuotaID = "3aaa39c0-0000-4000-8000-00000000000c"
	_, err = pool.Exec(ctx, `INSERT INTO quota_recommendation_sets
		(org_id, cluster_uuid, namespace, quota_name, recommendation_type, risk_level, quota_id)
		VALUES ($1, $2, $3, 'quota-hidden', 'decrease', 'low', $4)`,
		testutil.TestOrgID, testutil.TestClusterUUID, quotaHiddenNamespace, hiddenQuotaID)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `INSERT INTO quota_recommendation_sets
		(org_id, cluster_uuid, namespace, quota_name, recommendation_type, risk_level, quota_id)
		VALUES ($1, $2, 'ns-rs', 'quota-rs', 'decrease', 'low',
			'3aaa39c0-0000-4000-8000-00000000000d')`,
		quotaSecondOrg, testutil.TestClusterUUID)
	require.NoError(t, err)
	return hiddenQuotaID
}

// quotaIDFor reads the resolvable quota id of a seeded row (the trend route
// resolves by id, not by namespace).
func quotaIDFor(t *testing.T, ctx context.Context, orgID, clusterUUID, namespace string) string {
	t.Helper()
	var id string
	err := database.GetPool().QueryRow(ctx,
		`SELECT quota_id::text FROM quota_recommendation_sets
		 WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3`,
		orgID, clusterUUID, namespace).Scan(&id)
	require.NoError(t, err)
	return id
}

func dataQuotaNamespaces(t *testing.T, resp map[string]interface{}) []string {
	t.Helper()
	data, ok := resp["data"].([]interface{})
	require.True(t, ok, "data must be an array")
	ns := make([]string, 0, len(data))
	for _, row := range data {
		m, ok := row.(map[string]interface{})
		require.True(t, ok)
		value, _ := m["namespace"].(string)
		ns = append(ns, value)
	}
	return ns
}

func quotaMetaCount(t *testing.T, resp map[string]interface{}) float64 {
	t.Helper()
	meta, ok := resp["meta"].(map[string]interface{})
	require.True(t, ok, "meta must be an object")
	count, ok := meta["count"].(float64)
	require.True(t, ok, "meta.count must be a number")
	return count
}

func projectOnlyPerms() map[string][]string {
	return map[string][]string{"openshift.project": {"ns-rs"}}
}

// TestQuotaProjectScope_ListGroupCSV: the issue's repro — the flat list,
// group-by and CSV export must all narrow by openshift.project.
func TestQuotaProjectScope_ListGroupCSV(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedReaderScopeOrg(t, ctx)
	seedQuotaProjectScope(t, ctx)

	const listPath = "/api/cost-management/v1/recommendations/openshift/quota"

	// Flat list: ns-rs on both readable clusters, never ns-other, and never
	// the second org's row (same namespace, same cluster).
	resp := readerScopeJSON(t, projectOnlyPerms(), listPath)
	for _, ns := range dataQuotaNamespaces(t, resp) {
		assert.Equal(t, "ns-rs", ns,
			"a project-scoped caller must see only their namespace's quota rows (#998)")
	}
	assert.Equal(t, float64(2), quotaMetaCount(t, resp),
		"ns-rs on cluster A and B is 2 rows; ns-other and the second org's row are excluded (#998)")

	// Group by project: one group, ns-rs.
	resp = readerScopeJSON(t, projectOnlyPerms(), listPath+"?group_by[project]=*")
	groups, ok := resp["data"].([]interface{})
	require.True(t, ok)
	require.Len(t, groups, 1, "a project-scoped caller sees only their own project group (#998)")
	group := groups[0].(map[string]interface{})
	assert.Equal(t, "ns-rs", group["namespace"], "the only group is the granted namespace")
	assert.Equal(t, float64(2), group["count"], "the group counts only the caller's rows")

	// CSV export.
	_, body := readerScopeGET(t, projectOnlyPerms(), listPath+"?format=csv")
	assert.NotContains(t, body, quotaHiddenNamespace,
		"a project-scoped caller's CSV export must not contain other namespaces' rows (#998)")

	// Client filter composes: filtering FOR the hidden namespace gets empty,
	// not that namespace's rows (a client filter is not authorization).
	resp = readerScopeJSON(t, projectOnlyPerms(), listPath+"?filter[project]="+quotaHiddenNamespace)
	assert.Equal(t, float64(0), quotaMetaCount(t, resp),
		"a project-scoped caller filtering for another namespace must get empty (#998)")
	assert.Empty(t, dataQuotaNamespaces(t, resp))

	// Cluster and project scopes compose.
	resp = readerScopeJSON(t, map[string][]string{
		"openshift.cluster": {testutil.TestClusterUUID},
		"openshift.project": {"ns-rs"},
	}, listPath)
	assert.Equal(t, []string{testutil.TestClusterUUID}, dataClusterUUIDs(t, resp),
		"project and cluster scopes compose (#752 + #998)")
	assert.Equal(t, float64(1), quotaMetaCount(t, resp))

	// Positive controls: a project wildcard and an absent project grant are
	// both unscoped (the org-admin shape) and see all three first-org rows.
	for name, perms := range map[string]map[string][]string{
		"project wildcard": {"openshift.project": {"*"}},
		"absent grant":     {"openshift.cluster": {"*"}},
	} {
		resp := readerScopeJSON(t, perms, listPath)
		assert.Equal(t, float64(3), quotaMetaCount(t, resp), "%s is unscoped", name)
	}

	// An explicitly empty project grant set denies via eligibility.
	resp = readerScopeJSON(t, map[string][]string{"openshift.project": {}}, listPath)
	assert.Equal(t, float64(0), quotaMetaCount(t, resp), "an empty project grant set denies")
}

// TestQuotaProjectScope_DetailAndTrend: resolved-ID paths 404 outside the
// project scope, indistinguishable from not-found.
func TestQuotaProjectScope_DetailAndTrend(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedReaderScopeOrg(t, ctx)
	hiddenQuotaID := seedQuotaProjectScope(t, ctx)
	allowedQuotaID := quotaIDFor(t, ctx, testutil.TestOrgID, testutil.TestClusterUUID, "ns-rs")
	require.NotEqual(t, hiddenQuotaID, allowedQuotaID)

	const detailPath = "/api/cost-management/v1/recommendations/openshift/quota/detail"
	detailURL := func(namespace string) string {
		return detailPath + "?cluster_uuid=" + testutil.TestClusterUUID + "&namespace=" + namespace
	}

	// Out of scope: 404, not the row.
	code, _ := readerScopeGET(t, projectOnlyPerms(), detailURL(quotaHiddenNamespace))
	assert.Equal(t, 404, code,
		"quota detail for a namespace outside the project scope must be not-found (#998)")

	// In scope: 200 with the row.
	code, body := readerScopeGET(t, projectOnlyPerms(), detailURL("ns-rs"))
	require.Equal(t, 200, code, "an in-scope namespace still resolves: %s", body)
	assert.Contains(t, body, `"namespace":"ns-rs"`)

	// Cluster scope still composes on the detail path: a cluster the caller
	// cannot read stays not-found even though the namespace is granted.
	code, _ = readerScopeGET(t, map[string][]string{
		"openshift.cluster": {testutil.TestClusterUUID},
		"openshift.project": {"ns-rs"},
	}, detailPath+"?cluster_uuid="+readerClusterB+"&namespace=ns-rs")
	assert.Equal(t, 404, code, "cluster scope still bounds the detail path (#752)")

	// Trend: same two cases, resolved by quota id.
	const trendFragment = "/api/cost-management/v1/recommendations/openshift/quota/"
	code, _ = readerScopeGET(t, projectOnlyPerms(), trendFragment+hiddenQuotaID+"/trend")
	assert.Equal(t, 404, code,
		"quota trend for a namespace outside the project scope must be not-found (#998)")

	code, _ = readerScopeGET(t, projectOnlyPerms(), trendFragment+allowedQuotaID+"/trend")
	assert.Equal(t, 200, code, "an in-scope trend still resolves")
}

// TestQuotaProjectScope_ClusterQuotaIsClusterGrain: a project grant does not
// imply its parent cluster — cluster-quota rows aggregate every namespace on
// the cluster — but a cluster grant keeps them visible unchanged.
func TestQuotaProjectScope_ClusterQuotaIsClusterGrain(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedReaderScopeOrg(t, ctx)
	seedQuotaProjectScope(t, ctx)

	const listPath = "/api/cost-management/v1/recommendations/openshift/cluster-quota"
	const detailPath = listPath + "/detail"

	resp := readerScopeJSON(t, projectOnlyPerms(), listPath)
	assert.Equal(t, float64(0), quotaMetaCount(t, resp),
		"a project-only identity gets no cluster-grain cluster-quota rows (#998 decision)")
	assert.Empty(t, dataClusterUUIDs(t, resp))

	_, body := readerScopeGET(t, projectOnlyPerms(), listPath+"?format=csv")
	assert.NotContains(t, body, "crq-rs", "the CSV export is empty for a project-only identity")

	code, _ := readerScopeGET(t, projectOnlyPerms(),
		detailPath+"?cluster_uuid="+testutil.TestClusterUUID+"&cluster_quota_name=crq-rs")
	assert.Equal(t, 404, code,
		"a project-only identity gets no cluster-quota detail (#998 decision)")

	// A cluster grant keeps the cluster-grain surface as it was: the project
	// grant narrows nothing here.
	resp = readerScopeJSON(t, map[string][]string{
		"openshift.cluster": {testutil.TestClusterUUID},
		"openshift.project": {"ns-rs"},
	}, listPath)
	assert.Equal(t, []string{testutil.TestClusterUUID}, dataClusterUUIDs(t, resp),
		"a cluster grant still sees its cluster's cluster-quota rows")
	assert.Equal(t, float64(1), quotaMetaCount(t, resp))

	code, _ = readerScopeGET(t, map[string][]string{
		"openshift.cluster": {testutil.TestClusterUUID},
		"openshift.project": {"ns-rs"},
	}, detailPath+"?cluster_uuid="+testutil.TestClusterUUID+"&cluster_quota_name=crq-rs")
	assert.Equal(t, 200, code, "a cluster grant still resolves cluster-quota detail")

	// Wildcard is untouched.
	resp = readerScopeJSON(t, map[string][]string{"*": {}}, listPath)
	assert.Equal(t, float64(2), quotaMetaCount(t, resp), "wildcard sees both clusters' rows")
}

// TestQuotaProjectScope_ProjectGrantIsNotClusterQualified pins the documented
// project-grant semantics: openshift.project names a namespace, not a
// (cluster, namespace) pair, so a granted namespace is readable on every
// readable cluster — the same rule the PVC list follows (#873).
func TestQuotaProjectScope_ProjectGrantIsNotClusterQualified(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedReaderScopeOrg(t, ctx)
	seedQuotaProjectScope(t, ctx)

	resp := readerScopeJSON(t, projectOnlyPerms(),
		"/api/cost-management/v1/recommendations/openshift/quota")
	assert.ElementsMatch(t, []string{testutil.TestClusterUUID, readerClusterB},
		dataClusterUUIDs(t, resp),
		"a namespace grant is not cluster-qualified, so it applies on both clusters")

	// The org predicate still composes: the second org's ns-rs row on the
	// same cluster is never served.
	_, body := readerScopeGET(t, projectOnlyPerms(),
		"/api/cost-management/v1/recommendations/openshift/quota?format=csv")
	assert.Equal(t, 2, strings.Count(body, ",ns-rs,"),
		"exactly the first org's two ns-rs rows are exported, never the second org's")
}
