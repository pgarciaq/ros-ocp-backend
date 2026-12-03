package model_test

// #1106 regressions: a pinned variation sort (cpu_variation_<term>_<engine>)
// reads variation_cpu_request_pct from the term/engine row its alias names.
// The pin used to be the LEFT JOIN's only ON predicate, so a row the request's
// window or row filters exclude still supplied ros_container_page_sort and the
// cursor's sv, while the response displayed a different row.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

// containerVariationRecs builds the six term/engine rows for one container with
// one CPU-request variation per term (both engines of a term agree). The long
// term sits between the two under test and is never the sort target.
func containerVariationRecs(container string, short, medium int32) []types.ContainerRec {
	const long = 300
	recs := containerSavingsRecs(container, 1000, 1000)
	for i := range recs {
		switch recs[i].Term {
		case "short":
			recs[i].VariationCPURequestPct = short
		case "medium":
			recs[i].VariationCPURequestPct = medium
		default:
			recs[i].VariationCPURequestPct = long
		}
	}
	return recs
}

// containerPinnedVariation reads the variation the response displays for the
// pinned term/engine. A term the request's projection does not serve has no
// nested block, so ok is false — that is the "no displayed value" case.
func containerPinnedVariation(r model.NativeContainerResult, term, engine string) (int32, bool) {
	termRec, ok := r.Recommendations[term+"_term"]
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

// containerPinnedWalk cursor-walks one container per page and returns the
// served container, the pinned term/engine variation the response displays,
// whether that value is displayed at all, and the cursor sort value that
// closed each page.
func containerPinnedWalk(
	t *testing.T,
	opts listoptions.ListOptions,
	queryParams map[string]interface{},
	term, engine string,
) (names []string, values []int32, displayed []bool, cursors []interface{}) {
	t.Helper()
	const maxPages = 8
	for i := 0; i < maxPages; i++ {
		page := fetchContainerListPage(t, opts, queryParams)
		if len(page.Results) == 0 {
			break
		}
		require.Len(t, page.Results, 1)
		row := page.Results[0]
		names = append(names, row.Container)
		v, ok := containerPinnedVariation(row, term, engine)
		values = append(values, v)
		displayed = append(displayed, ok)
		if !page.HasNext {
			break
		}
		require.NotNil(t, page.LastAnchor)
		cursors = append(cursors, page.LastAnchor.SortValue)

		opts.HasCursor = true
		opts.AfterContainerClusterUUID = page.LastAnchor.ClusterUUID
		opts.AfterNamespace = page.LastAnchor.Namespace
		opts.AfterWorkload = page.LastAnchor.Workload
		opts.AfterWorkloadType = page.LastAnchor.WorkloadType
		opts.AfterContainer = page.LastAnchor.ContainerName
		opts.AfterContainerSortPresent = true
		opts.AfterContainerSortValue = page.LastAnchor.SortValue
	}
	return names, values, displayed, cursors
}

// TestContainerPinnedSort_IgnoresPinnedRowOutsideWindow is #1106's acceptance
// for the window half. beta's short/cost row is behind the request window and
// carries the highest variation; the response serves beta's in-window rows
// only, so it displays no short-term value at all. Ordering desc by
// cpu_variation_short_cost must not read that row: alpha (100, displayed)
// comes first and beta follows with a NULL sort value, and the cursor carries
// alpha's displayed 100 — not beta's hidden 500.
func TestContainerPinnedSort_IgnoresPinnedRowOutsideWindow(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	recs := append(
		containerVariationRecs("alpha", 100, 900),
		containerVariationRecs("beta", 500, 900)...,
	)
	require.NoError(t, pgrec.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	// beta's short rows fall behind the explicit window below; alpha's stay in.
	_, err := pool.Exec(ctx, `UPDATE recommendation_sets SET updated_at = $1
		WHERE org_id = $2 AND container_name = 'beta' AND term = 'short'`,
		time.Now().UTC().Add(-outOfWindowAge), testutil.TestOrgID)
	require.NoError(t, err)

	now := time.Now().UTC()
	queryParams := map[string]interface{}{
		"rs.updated_at >= ?": now.Add(-24 * time.Hour),
		"rs.updated_at < ?":  now.Add(24 * time.Hour),
	}

	names, values, displayed, cursors := containerPinnedWalk(t, listoptions.ListOptions{
		Limit:    1,
		OrderBy:  "recommendation_sets.cpu_variation_short_cost_pct",
		OrderHow: listoptions.OrderDesc,
	}, queryParams, "short", "cost")

	assert.Equal(t, []string{"alpha", "beta"}, names,
		"a pinned row outside the window must not order the page; beta's hidden 500 would put it first (#1106)")
	assert.Equal(t, []bool{true, false}, displayed,
		"beta's only short row is outside the window, so the response must not display a short-term variation for it")
	assert.Equal(t, []int32{100, 0}, values,
		"the served order must follow the displayed short-term variation (#1106)")
	assert.Equal(t, []interface{}{int32(100)}, cursors,
		"the cursor must carry alpha's displayed short-term value, not beta's window-excluded 500 (#1106)")
}

// TestContainerPinnedSort_ConflictingTermFilterYieldsKeyOrder is #1106's
// strict-NULL contract. order_by=cpu_variation_medium_cost pins medium/cost,
// but filter[term]=short excludes every medium row. The pin therefore matches
// no row: each container keeps a NULL sort value, the list falls back to key
// order, and the cursor carries no sort value. Reading the excluded medium
// rows would serve beta first (900) then alpha (50) while the response
// displays short-term values.
func TestContainerPinnedSort_ConflictingTermFilterYieldsKeyOrder(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	recs := append(
		containerVariationRecs("alpha", 100, 50),
		containerVariationRecs("beta", 500, 900)...,
	)
	require.NoError(t, pgrec.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	queryParams := map[string]interface{}{"rs.term IN ?": []string{"short"}}

	names, _, displayed, cursors := containerPinnedWalk(t, listoptions.ListOptions{
		Limit:    1,
		OrderBy:  "recommendation_sets.cpu_variation_medium_cost_pct",
		OrderHow: listoptions.OrderDesc,
	}, queryParams, "medium", "cost")

	assert.Equal(t, []string{"alpha", "beta"}, names,
		"a pin excluded by filter[term] matches no row, so the list falls back to key order — not the excluded rows' 900/50 (#1106)")
	assert.Equal(t, []bool{false, false}, displayed,
		"filter[term]=short serves no medium row, so no medium variation is displayed")
	assert.Equal(t, []interface{}{nil}, cursors,
		"the cursor must not carry a value from a row the response excludes (#1106)")
}
