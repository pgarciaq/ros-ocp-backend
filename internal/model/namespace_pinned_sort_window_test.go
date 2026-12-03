package model_test

// #1106 at the second site: the namespace keys path pinned per-term variation
// sorts the same way, with the pin as the LEFT JOIN's only ON predicate. A
// pinned row outside the monitoring window or excluded by filter[term] then
// supplied ros_ns_page_sort and the cursor's sv while the response displayed a
// different row.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/namespace"
)

// namespacePinnedVariation reads the variation the response displays for the
// pinned term/engine; ok is false when the projection serves no such row.
func namespacePinnedVariation(r model.NativeNamespaceResult, term, engine string) (int32, bool) {
	raw, ok := r.Recommendations[term+"_term"]
	if !ok {
		return 0, false
	}
	termRec, ok := raw.(model.TermRecommendation)
	if !ok {
		return 0, false
	}
	eng := termRec.Cost
	if engine == "performance" {
		eng = termRec.Performance
	}
	if eng == nil || eng.VariationCPURequestPct == nil {
		return 0, false
	}
	return *eng.VariationCPURequestPct, true
}

// namespacePinnedWalk cursor-walks one namespace per page and returns the
// served namespace, the pinned variation the response displays, whether it is
// displayed at all, and the cursor sort value that closed each page.
func namespacePinnedWalk(
	t *testing.T,
	opts listoptions.ListOptions,
	queryParams map[string]interface{},
	term, engine string,
) (names []string, values []int32, displayed []bool, cursors []interface{}) {
	t.Helper()
	const maxPages = 8
	for i := 0; i < maxPages; i++ {
		page, err := model.GetNativeNamespaceRecommendations(
			testutil.TestOrgID, opts, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency,
		)
		require.NoError(t, err)
		if len(page.Results) == 0 {
			break
		}
		require.Len(t, page.Results, 1)
		row := page.Results[0]
		names = append(names, row.Project)
		v, ok := namespacePinnedVariation(row, term, engine)
		values = append(values, v)
		displayed = append(displayed, ok)
		if !page.HasNext {
			break
		}
		require.NotNil(t, page.LastAnchor)
		cursors = append(cursors, page.LastAnchor.SortValue)

		opts.HasCursor = true
		opts.AfterNamespaceName = page.LastAnchor.Namespace
		opts.AfterNSClusterUUID = page.LastAnchor.ClusterUUID
		opts.AfterNSSortPresent = true
		opts.AfterNSSortValue = page.LastAnchor.SortValue
	}
	return names, values, displayed, cursors
}

// TestNamespacePinnedSort_IgnoresPinnedRowOutsideWindow is #1106's window half
// at the namespace keys site. ns-beta's short/cost row is outside the
// monitoring window and carries the highest variation; the response serves its
// in-window rows only. Desc by cpu_variation_short_cost must serve ns-alpha
// (100, displayed) first and ns-beta last with a NULL sort value, carrying 100
// in the cursor — not the hidden 500.
func TestNamespacePinnedSort_IgnoresPinnedRowOutsideWindow(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	now := time.Now().UTC()
	old := now.Add(-outOfWindowAge)

	recs := []namespace.NamespaceRec{
		{OrgID: testutil.TestOrgID, ClusterUUID: testutil.TestClusterUUID, Namespace: "ns-alpha",
			Term: "short", Engine: "cost", VariationCPURequestPct: 100, MonitoringEndTime: now.Add(-time.Hour)},
		{OrgID: testutil.TestOrgID, ClusterUUID: testutil.TestClusterUUID, Namespace: "ns-alpha",
			Term: "medium", Engine: "cost", VariationCPURequestPct: 900, MonitoringEndTime: now.Add(-time.Hour)},
		{OrgID: testutil.TestOrgID, ClusterUUID: testutil.TestClusterUUID, Namespace: "ns-beta",
			Term: "short", Engine: "cost", VariationCPURequestPct: 500, MonitoringEndTime: old},
		{OrgID: testutil.TestOrgID, ClusterUUID: testutil.TestClusterUUID, Namespace: "ns-beta",
			Term: "medium", Engine: "cost", VariationCPURequestPct: 900, MonitoringEndTime: now.Add(-time.Hour)},
	}
	require.NoError(t, engine.WriteNamespaceRecommendations(ctx, pool, recs))
	require.NoError(t, model.RefreshOrgNamespaceKeys(ctx, pool, testutil.TestOrgID))

	// stale=false routes the request through org_namespace_keys, where the
	// variation pin meets the LEFT JOIN.
	queryParams := map[string]interface{}{
		"ns.stale = ?":                false,
		"ns.monitoring_end_time >= ?": now.Add(-24 * time.Hour),
		"ns.monitoring_end_time < ?":  now.Add(24 * time.Hour),
	}

	names, values, displayed, cursors := namespacePinnedWalk(t, listoptions.ListOptions{
		Limit:    1,
		OrderBy:  "namespace_recommendation_sets.cpu_variation_short_cost_pct",
		OrderHow: listoptions.OrderDesc,
	}, queryParams, "short", "cost")

	assert.Equal(t, []string{"ns-alpha", "ns-beta"}, names,
		"a pinned row outside the monitoring window must not order the page; ns-beta's hidden 500 would put it first (#1106)")
	assert.Equal(t, []bool{true, false}, displayed,
		"ns-beta's only short row is outside the window, so the response must not display a short-term variation for it")
	assert.Equal(t, []int32{100, 0}, values,
		"the served order must follow the displayed short-term variation (#1106)")
	assert.Equal(t, []interface{}{int32(100)}, cursors,
		"the cursor must carry ns-alpha's displayed short-term value, not ns-beta's window-excluded 500 (#1106)")
}

// TestNamespacePinnedSort_ConflictingTermFilterYieldsKeyOrder is #1106's
// strict-NULL contract at the namespace keys site: the pin is excluded by
// filter[term], matches no row, and the list falls back to key order with no
// cursor sort value.
func TestNamespacePinnedSort_ConflictingTermFilterYieldsKeyOrder(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	now := time.Now().UTC()

	recs := []namespace.NamespaceRec{
		{OrgID: testutil.TestOrgID, ClusterUUID: testutil.TestClusterUUID, Namespace: "ns-alpha",
			Term: "short", Engine: "cost", VariationCPURequestPct: 100, MonitoringEndTime: now.Add(-time.Hour)},
		{OrgID: testutil.TestOrgID, ClusterUUID: testutil.TestClusterUUID, Namespace: "ns-alpha",
			Term: "medium", Engine: "cost", VariationCPURequestPct: 50, MonitoringEndTime: now.Add(-time.Hour)},
		{OrgID: testutil.TestOrgID, ClusterUUID: testutil.TestClusterUUID, Namespace: "ns-beta",
			Term: "short", Engine: "cost", VariationCPURequestPct: 500, MonitoringEndTime: now.Add(-time.Hour)},
		{OrgID: testutil.TestOrgID, ClusterUUID: testutil.TestClusterUUID, Namespace: "ns-beta",
			Term: "medium", Engine: "cost", VariationCPURequestPct: 900, MonitoringEndTime: now.Add(-time.Hour)},
	}
	require.NoError(t, engine.WriteNamespaceRecommendations(ctx, pool, recs))
	require.NoError(t, model.RefreshOrgNamespaceKeys(ctx, pool, testutil.TestOrgID))

	queryParams := map[string]interface{}{
		"ns.stale = ?":                false,
		"ns.term IN ?":                []string{"short"},
		"ns.monitoring_end_time >= ?": now.Add(-24 * time.Hour),
		"ns.monitoring_end_time < ?":  now.Add(24 * time.Hour),
	}

	names, _, displayed, cursors := namespacePinnedWalk(t, listoptions.ListOptions{
		Limit:    1,
		OrderBy:  "namespace_recommendation_sets.cpu_variation_medium_cost_pct",
		OrderHow: listoptions.OrderDesc,
	}, queryParams, "medium", "cost")

	assert.Equal(t, []string{"ns-alpha", "ns-beta"}, names,
		"a pin excluded by filter[term] matches no row, so the list falls back to key order — not the excluded rows' 900/50 (#1106)")
	assert.Equal(t, []bool{false, false}, displayed,
		"filter[term]=short serves no medium row, so no medium variation is displayed")
	assert.Equal(t, []interface{}{nil}, cursors,
		"the cursor must not carry a value from a row the response excludes (#1106)")
}
