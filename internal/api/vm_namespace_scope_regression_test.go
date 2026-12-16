package api_test

// #1188: the VM plugin's readers are namespace-grain — every vm_recommendations
// row carries a namespace — so an openshift.project grant has to narrow them.
// Before this the plugin asked only the cluster dimension: a project-only
// identity resolved Clusters = All (unqualified, because it holds no
// openshift.cluster key) and ClusterGrain = None, so the list served every
// namespace in the organization and the detail routes read any namespace's VM
// by naming it.
//
// Fixture values are deliberately distinct per namespace — different VM names,
// vCPU, savings, history and hourly rows — so a leaked namespace changes what
// the probe reads, not just how many rows it reads. The controls (cluster
// grant, project wildcard, node-only) are the shapes that must NOT change, and
// they are asserted in the same tests so a fix that overshoots fails here too.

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
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

const (
	vmScopeOwnVM   = "vm-own"
	vmScopeOtherVM = "vm-other"
)

// vmScopeFixture is one seeded VM and the values its namespace owns, so a probe
// can tell a leak from a filter by reading a number rather than a row count.
type vmScopeFixture struct {
	vm, namespace string
	current, rec  int
	savingsCents  int
	historyRows   int
	hourlyRows    int
}

func vmScopeApp(perms map[string][]string) *echo.Echo {
	return permsApp(perms, func(v1 *echo.Group) {
		v1.GET("/recommendations/openshift/vm", api.GetVMRecommendations)
		v1.GET("/recommendations/openshift/vm/detail", api.GetVMRecommendationDetail)
		v1.GET("/recommendations/openshift/vms/:vm_name/history", api.GetVMRecommendationHistory)
		v1.GET("/recommendations/openshift/vm/hourly-activity", api.GetVMHourlyActivity)
		v1.GET("/recommendations/openshift/instance-types", api.GetClusterInstanceTypes)
	})
}

// seedVMNamespaceScopeOrg seeds one cluster carrying two namespaces whose VMs
// differ at every value the probes read:
//
//	ns-own   → vm-own,   8 → 4 vCPU, 111 cents, 3 history rows, 2 hourly rows
//	ns-other → vm-other, 16 → 2 vCPU, 999 cents, 1 history row, 2 hourly rows
func seedVMNamespaceScopeOrg(t *testing.T, ctx context.Context) {
	t.Helper()
	pool := database.GetPool()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`,
		testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, org_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $2, $1, 'vm-scope-cluster', 'src-vm-scope', now()) ON CONFLICT DO NOTHING`,
		testutil.TestClusterUUID, testutil.TestOrgID)
	require.NoError(t, err)

	vms := []vmScopeFixture{
		{vm: vmScopeOwnVM, namespace: nsScopeOwn, current: 8, rec: 4, savingsCents: 111, historyRows: 3, hourlyRows: 2},
		{vm: vmScopeOtherVM, namespace: nsScopeOther, current: 16, rec: 2, savingsCents: 999, historyRows: 1, hourlyRows: 2},
	}
	for _, v := range vms {
		_, err = pool.Exec(ctx, `INSERT INTO vm_recommendations
			(org_id, cluster_uuid, vm_name, namespace, current_vcpu, current_memory_gib,
			 recommended_vcpu, recommended_memory_gib, term, engine, category,
			 estimated_savings_cents, savings_currency, last_recommended_at)
			VALUES ($1, $2, $3, $4, $5, 32, $6, 16, 'medium_term', 'cost', 'oversized', $7, 'USD', now())`,
			testutil.TestOrgID, testutil.TestClusterUUID, v.vm, v.namespace, v.current, v.rec, v.savingsCents)
		require.NoError(t, err)

		for i := 0; i < v.historyRows; i++ {
			_, err = pool.Exec(ctx, `INSERT INTO vm_recommendation_history
				(org_id, cluster_id, vm_name, namespace, term, engine,
				 recommended_vcpu, recommended_memory_gib, category, created_at)
				VALUES ($1, $2, $3, $4, 'medium_term', 'cost', $5, 16, 'oversized', now() - make_interval(days => $6))`,
				testutil.TestOrgID, testutil.TestClusterUUID, v.vm, v.namespace, v.rec, i)
			require.NoError(t, err)
		}
	}

	seedVMHourlyScopeRows(t, ctx, vms)

	_, err = pool.Exec(ctx, `INSERT INTO cluster_instance_types
		(org_id, cluster_uuid, name, series, vcpu, memory_gib, gpus, collected_at)
		VALUES ($1, $2, 'm5.large', 'm', 2, 8, 0, now())`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO cluster_vm_preferences_meta
		(org_id, cluster_uuid, preferences, vm_preferences, collected_at)
		VALUES ($1, $2, '[{"class":"general_purpose"}]'::jsonb, '{}'::jsonb, now())`,
		testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)
}

// seedVMHourlyScopeRows creates the current month's partition (the ingest path
// owns that in production) and gives each VM its own hourly rows.
func seedVMHourlyScopeRows(t *testing.T, ctx context.Context, vms []vmScopeFixture) {
	t.Helper()
	pool := database.GetPool()
	monthStart := time.Date(time.Now().UTC().Year(), time.Now().UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	ddl := fmt.Sprintf(
		`CREATE TABLE IF NOT EXISTS hourly_vm_digests_%s PARTITION OF hourly_vm_digests
		 FOR VALUES FROM ('%s') TO ('%s')`,
		monthStart.Format("200601"),
		monthStart.Format("2006-01-02"),
		monthStart.AddDate(0, 1, 0).Format("2006-01-02"),
	)
	_, err := pool.Exec(ctx, ddl)
	require.NoError(t, err)

	today := time.Now().UTC().Format("2006-01-02")
	for _, v := range vms {
		for h := 0; h < v.hourlyRows; h++ {
			_, err = pool.Exec(ctx, `INSERT INTO hourly_vm_digests
				(org_id, cluster_uuid, namespace, vm_name, report_date, hour,
				 cpu_usage_p95_mc, mem_usage_p95_kib, sample_count, updated_at)
				VALUES ($1, $2, $3, $4, $5::date, $6, $7, 1048576, 60, now())
				ON CONFLICT DO NOTHING`,
				testutil.TestOrgID, testutil.TestClusterUUID, v.namespace, v.vm, today, 10+h, 500+v.current*10)
			require.NoError(t, err)
		}
	}
}

func vmScopeGET(t *testing.T, perms map[string][]string, path string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	vmScopeApp(perms).ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// vmScopeListVMNames returns the served VM names, in order.
func vmScopeListVMNames(t *testing.T, body string) []string {
	t.Helper()
	var resp struct {
		Data []struct {
			VMName    string `json:"vm_name"`
			Namespace string `json:"namespace"`
		} `json:"data"`
		Meta struct {
			Count int `json:"count"`
		} `json:"meta"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp), "body: %s", body)
	out := make([]string, 0, len(resp.Data))
	for _, d := range resp.Data {
		out = append(out, d.VMName+"@"+d.Namespace)
	}
	return out
}

func vmScopeListCount(t *testing.T, body string) int {
	t.Helper()
	var resp struct {
		Meta struct {
			Count int `json:"count"`
		} `json:"meta"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp), "body: %s", body)
	return resp.Meta.Count
}

func vmScopeHistoryVMs(t *testing.T, body string) []string {
	t.Helper()
	var resp struct {
		Data []struct {
			VMName string `json:"vm_name"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp), "body: %s", body)
	out := make([]string, 0, len(resp.Data))
	for _, d := range resp.Data {
		out = append(out, d.VMName)
	}
	return out
}

func vmScopeHourlyRows(t *testing.T, body string) int {
	t.Helper()
	var resp struct {
		Data []json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp), "body: %s", body)
	return len(resp.Data)
}

func vmScopeGroupNamespaces(t *testing.T, body string) []string {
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

func vmScopeInstanceTypeNames(t *testing.T, body string) []string {
	t.Helper()
	var resp struct {
		InstanceTypes []struct {
			Name string `json:"name"`
		} `json:"instance_types"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp), "body: %s", body)
	out := make([]string, 0, len(resp.InstanceTypes))
	for _, d := range resp.InstanceTypes {
		out = append(out, d.Name)
	}
	return out
}

const vmScopeListPath = "/api/cost-management/v1/recommendations/openshift/vm" +
	"?filter[term]=medium_term&filter[engine]=cost"

// TestVMList_ProjectGrantNarrowsToItsNamespaces is the leak's primary probe: a
// project-only identity must read its own namespace and nothing else.
func TestVMList_ProjectGrantNarrowsToItsNamespaces(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedVMNamespaceScopeOrg(t, ctx)

	code, body := vmScopeGET(t, nsScopeProjectPerms(nsScopeOwn), vmScopeListPath)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Equal(t, []string{vmScopeOwnVM + "@" + nsScopeOwn}, vmScopeListVMNames(t, body),
		"a project grant narrows the list to the namespaces it names")
	assert.Equal(t, 1, vmScopeListCount(t, body),
		"the count is the scoped count, not the org's")

	// The project wildcard holds no cluster grant either, and reads every
	// namespace — ModeAll is not a narrowing dimension (#753/#1020).
	code, body = vmScopeGET(t, nsScopeWildcardPerms(), vmScopeListPath)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.ElementsMatch(t, []string{vmScopeOwnVM + "@" + nsScopeOwn, vmScopeOtherVM + "@" + nsScopeOther},
		vmScopeListVMNames(t, body), "a project wildcard reads every namespace, as before")

	// Control: the cluster grant is not namespace-qualified, so it keeps the
	// unqualified namespace dimension the lattice gives it.
	code, body = vmScopeGET(t, eligibilityClusterAPerms(), vmScopeListPath)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.ElementsMatch(t, []string{vmScopeOwnVM + "@" + nsScopeOwn, vmScopeOtherVM + "@" + nsScopeOther},
		vmScopeListVMNames(t, body), "a cluster grant alone still reads the whole cluster")

	// Control: node-only holds no namespace grain (#1119), unchanged.
	code, body = vmScopeGET(t, nodeOnlyPerms(), vmScopeListPath)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Empty(t, vmScopeListVMNames(t, body), "a node-only identity reads no VM rows")
}

// TestVMList_ClusterAndProjectCompose pins the pair the snapshot family already
// asserts: the two grants intersect, and the cluster must not widen the
// namespace the project grant narrowed.
func TestVMList_ClusterAndProjectCompose(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedVMNamespaceScopeOrg(t, ctx)

	code, body := vmScopeGET(t, map[string][]string{
		"openshift.cluster": {testutil.TestClusterUUID},
		"openshift.project": {nsScopeOwn},
	}, vmScopeListPath)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Equal(t, []string{vmScopeOwnVM + "@" + nsScopeOwn}, vmScopeListVMNames(t, body),
		"the two grants intersect: the namespace narrows, the cluster must not widen it")
}

// TestVMList_RequestProjectFilterIntersectsTheGrant pins the #752/#953
// convention: a request naming a namespace outside the grant is the empty
// shape, never a 400 that would confirm the row exists.
func TestVMList_RequestProjectFilterIntersectsTheGrant(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedVMNamespaceScopeOrg(t, ctx)

	perms := nsScopeProjectPerms(nsScopeOwn)

	code, body := vmScopeGET(t, perms, vmScopeListPath+"&filter[project]="+nsScopeOther)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Empty(t, vmScopeListVMNames(t, body),
		"asking for a namespace outside the grant answers the empty shape")
	assert.Equal(t, 0, vmScopeListCount(t, body))

	code, body = vmScopeGET(t, perms, vmScopeListPath+"&filter[project]="+nsScopeOwn)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Equal(t, []string{vmScopeOwnVM + "@" + nsScopeOwn}, vmScopeListVMNames(t, body),
		"asking for a namespace inside the grant reads it")
}

// TestVMListGrouped_ProjectGrantNarrows covers acceptance item 4: the grouped
// read takes the same cluster set, so it inherits the same composition.
func TestVMListGrouped_ProjectGrantNarrows(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedVMNamespaceScopeOrg(t, ctx)

	path := vmScopeListPath + "&group_by[project]=*"

	code, body := vmScopeGET(t, nsScopeProjectPerms(nsScopeOwn), path)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Equal(t, []string{nsScopeOwn}, vmScopeGroupNamespaces(t, body),
		"a project grant narrows the grouped read to its own namespace")

	code, body = vmScopeGET(t, eligibilityClusterAPerms(), path)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.ElementsMatch(t, []string{nsScopeOwn, nsScopeOther}, vmScopeGroupNamespaces(t, body),
		"a cluster grant keeps both namespaces")
}

// TestVMListCSV_ProjectGrantNarrows covers the export path, which streams the
// rows the scoped read produced.
func TestVMListCSV_ProjectGrantNarrows(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedVMNamespaceScopeOrg(t, ctx)

	req := httptest.NewRequest(http.MethodGet, vmScopeListPath+"&format=csv", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	vmScopeApp(nsScopeProjectPerms(nsScopeOwn)).ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	out := rec.Body.String()
	assert.Contains(t, out, vmScopeOwnVM, "the export contains the caller's VM")
	assert.NotContains(t, out, vmScopeOtherVM, "the export must not contain another namespace's VM")
}

// TestVMDetail_ProjectGrantDeniesOtherNamespaces is the detail probe: the route
// resolves one cluster and then reads the VM the caller names, so the namespace
// has to be checked before the read.
func TestVMDetail_ProjectGrantDeniesOtherNamespaces(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedVMNamespaceScopeOrg(t, ctx)

	base := "/api/cost-management/v1/recommendations/openshift/vm/detail?cluster_uuid=" +
		testutil.TestClusterUUID + "&vm_name="
	perms := nsScopeProjectPerms(nsScopeOwn)

	code, body := vmScopeGET(t, perms, base+vmScopeOtherVM+"&namespace="+nsScopeOther)
	assert.Equal(t, http.StatusNotFound, code,
		"out-of-scope detail is not-found, indistinguishable from unknown (#752); body: %s", body)

	// #1188 G6: the guard sits above both reads, so the business-hours variant
	// of the same out-of-scope row is denied too rather than loading digests.
	code, body = vmScopeGET(t, perms,
		base+vmScopeOtherVM+"&namespace="+nsScopeOther+"&include=business_hours")
	assert.Equal(t, http.StatusNotFound, code,
		"the business-hours read is behind the same guard; body: %s", body)

	code, body = vmScopeGET(t, perms, base+vmScopeOwnVM+"&namespace="+nsScopeOwn)
	require.Equal(t, http.StatusOK, code, "in-scope detail still reads: body: %s", body)
	assert.Contains(t, body, vmScopeOwnVM)
}

// TestVMHistory_ProjectGrantDeniesOtherNamespaces: a collection answers an empty
// page for an out-of-scope namespace, never a 404 (#953).
func TestVMHistory_ProjectGrantDeniesOtherNamespaces(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedVMNamespaceScopeOrg(t, ctx)

	base := "/api/cost-management/v1/recommendations/openshift/vms/"
	query := "/history?cluster_uuid=" + testutil.TestClusterUUID +
		"&filter[term]=medium_term&engine=cost&namespace="
	perms := nsScopeProjectPerms(nsScopeOwn)

	code, body := vmScopeGET(t, perms, base+vmScopeOtherVM+query+nsScopeOther)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Empty(t, vmScopeHistoryVMs(t, body),
		"an out-of-scope namespace reads an empty page")

	code, body = vmScopeGET(t, perms, base+vmScopeOwnVM+query+nsScopeOwn)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Len(t, vmScopeHistoryVMs(t, body), 3, "in-scope history still reads every snapshot")
}

// TestVMHourly_ProjectGrantDeniesOtherNamespaces: same shape as history, and the
// guard sits above the window query and its re-anchor probe.
func TestVMHourly_ProjectGrantDeniesOtherNamespaces(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedVMNamespaceScopeOrg(t, ctx)

	base := "/api/cost-management/v1/recommendations/openshift/vm/hourly-activity?cluster_uuid=" +
		testutil.TestClusterUUID + "&vm_name="
	perms := nsScopeProjectPerms(nsScopeOwn)

	code, body := vmScopeGET(t, perms, base+vmScopeOtherVM+"&namespace="+nsScopeOther)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Equal(t, 0, vmScopeHourlyRows(t, body),
		"an out-of-scope namespace reads an empty series")

	code, body = vmScopeGET(t, perms, base+vmScopeOwnVM+"&namespace="+nsScopeOwn)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Equal(t, 2, vmScopeHourlyRows(t, body), "in-scope hourly rows still read")
}

// TestVMInstanceTypes_ProjectGrantDenied is the G1 grain decision: the catalog
// is one cluster's inventory with no namespace column, so a project grant is
// denied rather than narrowed — the same empty body node-only already gets.
func TestVMInstanceTypes_ProjectGrantDenied(t *testing.T) {
	setupEligibilityTest(t)
	ctx := context.Background()
	seedVMNamespaceScopeOrg(t, ctx)

	path := "/api/cost-management/v1/recommendations/openshift/instance-types?cluster_uuid=" +
		testutil.TestClusterUUID

	for name, perms := range map[string]map[string][]string{
		"project grant":    nsScopeProjectPerms(nsScopeOwn),
		"project wildcard": nsScopeWildcardPerms(),
	} {
		code, body := vmScopeGET(t, perms, path)
		require.Equal(t, http.StatusOK, code, "%s: body: %s", name, body)
		assert.Empty(t, vmScopeInstanceTypeNames(t, body),
			"%s: a cluster-grain read is denied to a namespace-only identity", name)
	}

	// Control: the cluster grant still reads its own catalog.
	code, body := vmScopeGET(t, eligibilityClusterAPerms(), path)
	require.Equal(t, http.StatusOK, code, "body: %s", body)
	assert.Equal(t, []string{"m5.large"}, vmScopeInstanceTypeNames(t, body),
		"a cluster grant still reads the catalog")
}
