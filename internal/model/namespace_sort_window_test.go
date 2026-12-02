package model_test

// #1101 at the second site: the namespace keys path built its page-key sort
// join the same way the container path did — constrained by the term/engine
// projection only, not by the request's monitoring window. A namespace whose
// term/engine-first row was outside the window was ordered by that row's value
// while the response displayed the in-window row.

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

// namespaceWindowWalk cursor-walks the namespace list one namespace per page
// and returns each served namespace, the value the response displays, and the
// cursor value that closed that page.
func namespaceWindowWalk(
	t *testing.T,
	opts listoptions.ListOptions,
	queryParams map[string]interface{},
	value func(model.NativeNamespaceResult) string,
) (names, values, cursorValues []string) {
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
		values = append(values, value(row))
		if !page.HasNext {
			break
		}
		require.NotNil(t, page.LastAnchor)
		sv, ok := page.LastAnchor.SortValue.(string)
		require.True(t, ok, "a text sort anchor must carry a string, got %T", page.LastAnchor.SortValue)
		cursorValues = append(cursorValues, sv)

		opts.HasCursor = true
		opts.AfterNamespaceName = page.LastAnchor.Namespace
		opts.AfterNSClusterUUID = page.LastAnchor.ClusterUUID
		opts.AfterNSSortPresent = true
		opts.AfterNSSortValue = page.LastAnchor.SortValue
	}
	return names, values, cursorValues
}

// TestNamespaceList_SortKeyComesFromTheWindow covers #1101's second site. The
// stale=false request routes through org_namespace_keys; the long/cost row is
// outside the monitoring window and carries the opposite category from the
// in-window short/cost row the response displays.
func TestNamespaceList_SortKeyComesFromTheWindow(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	now := time.Now().UTC()
	old := now.Add(-outOfWindowAge)
	recent := now.Add(-time.Hour)

	recs := []namespace.NamespaceRec{
		// In-window display: ns-alpha 'optimized', ns-beta 'idle'.
		{OrgID: testutil.TestOrgID, ClusterUUID: testutil.TestClusterUUID, Namespace: "ns-alpha",
			Term: "long", Engine: "cost", Category: "idle", MonitoringEndTime: old, RecCPURequestMC: 100},
		{OrgID: testutil.TestOrgID, ClusterUUID: testutil.TestClusterUUID, Namespace: "ns-alpha",
			Term: "short", Engine: "cost", Category: "optimized", MonitoringEndTime: recent, RecCPURequestMC: 100},
		{OrgID: testutil.TestOrgID, ClusterUUID: testutil.TestClusterUUID, Namespace: "ns-beta",
			Term: "long", Engine: "cost", Category: "optimized", MonitoringEndTime: old, RecCPURequestMC: 110},
		{OrgID: testutil.TestOrgID, ClusterUUID: testutil.TestClusterUUID, Namespace: "ns-beta",
			Term: "short", Engine: "cost", Category: "idle", MonitoringEndTime: recent, RecCPURequestMC: 110},
	}
	require.NoError(t, engine.WriteNamespaceRecommendations(ctx, pool, recs))
	require.NoError(t, model.RefreshOrgNamespaceKeys(ctx, pool, testutil.TestOrgID))

	// stale=false is what routes the request through org_namespace_keys.
	queryParams := map[string]interface{}{
		"ns.stale = ?":                false,
		"ns.monitoring_end_time >= ?": now.Add(-24 * time.Hour),
		"ns.monitoring_end_time < ?":  now.Add(24 * time.Hour),
	}

	for _, dir := range []struct {
		how    string
		names  []string
		values []string
	}{
		{listoptions.OrderAsc, []string{"ns-beta", "ns-alpha"}, []string{"idle", "optimized"}},
		{listoptions.OrderDesc, []string{"ns-alpha", "ns-beta"}, []string{"optimized", "idle"}},
	} {
		t.Run(dir.how, func(t *testing.T) {
			names, values, cursors := namespaceWindowWalk(t, listoptions.ListOptions{
				Limit:    1,
				OrderBy:  "namespace_recommendation_sets.category",
				OrderHow: dir.how,
			}, queryParams, func(r model.NativeNamespaceResult) string { return r.Category })

			assert.Equal(t, dir.names, names,
				"order by the category the response displays: the long/cost row is outside the monitoring window and must not supply the page key (#1101)")
			assert.Equal(t, dir.values, values,
				"the served category must be monotonic in the requested direction (#1101)")
			assert.Equal(t, values[:len(cursors)], cursors,
				"each page's cursor must carry the category the response displayed, not the window-excluded row's (#1101)")
		})
	}
}
