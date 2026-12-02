package model_test

// #1025 regressions: a container list sorted by a per-row-varying column
// (each container has 3 terms x 2 engines) must serve the row the response
// displays, and must not re-serve a container on a later page. Seeded through
// the production writer (pgrec) — no engine dependency.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

const containerSavingsSortCol = "recommendation_sets.estimated_savings_cents"

// containerSavingsRecs builds the six term/engine rows for one container. The
// long/cost row (term/engine ASC) is the row the list response displays.
func containerSavingsRecs(container string, longCents, shortCents int64) []types.ContainerRec {
	now := time.Now().UTC()
	base := types.ContainerRec{
		OrgID:               testutil.TestOrgID,
		ClusterUUID:         testutil.TestClusterUUID,
		Namespace:           testutil.TestNamespace,
		Workload:            "web-" + container,
		WorkloadType:        "Deployment",
		ContainerName:       container,
		RecCPURequestMC:     100,
		RecMemRequestKiB:    1024,
		MonitoringStartTime: now.Add(-7 * 24 * time.Hour),
		MonitoringEndTime:   now,
	}
	var recs []types.ContainerRec
	for _, row := range []struct {
		term   string
		engine string
		cents  int64
	}{
		{"long", "cost", longCents},
		{"long", "performance", longCents},
		{"medium", "cost", (longCents + shortCents) / 2},
		{"medium", "performance", (longCents + shortCents) / 2},
		{"short", "cost", shortCents},
		{"short", "performance", shortCents},
	} {
		r := base
		r.Term = row.term
		r.Engine = row.engine
		cents := row.cents
		r.EstimatedSavingsCents = &cents
		cpuCents := row.cents
		r.EstimatedCPUSavingsCents = &cpuCents
		recs = append(recs, r)
	}
	return recs
}

// assumedContainerListPage fetches one page and returns it.
func fetchContainerListPage(t *testing.T, opts listoptions.ListOptions, queryParams map[string]interface{}) model.NativeListPage {
	t.Helper()
	page, err := model.GetNativeRecommendations(
		testutil.TestOrgID, opts, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency,
	)
	require.NoError(t, err)
	return page
}

// containerListWalk cursor-walks the list one container per page (bounded) and
// returns the served container names with the savings the response displays.
func containerListWalk(t *testing.T, opts listoptions.ListOptions, queryParams map[string]interface{}) ([]string, []int64) {
	t.Helper()
	var names []string
	var savings []int64
	const maxPages = 8
	for i := 0; i < maxPages; i++ {
		page := fetchContainerListPage(t, opts, queryParams)
		if len(page.Results) == 0 {
			break
		}
		require.Len(t, page.Results, 1)
		row := page.Results[0]
		require.NotNil(t, row.EstimatedMonthlySavings, "fixture rows carry estimated savings")
		names = append(names, row.Container)
		savings = append(savings, row.EstimatedMonthlySavings.Cents)
		if !page.HasNext {
			break
		}
		require.NotNil(t, page.LastAnchor)
		opts.HasCursor = true
		opts.AfterContainerClusterUUID = page.LastAnchor.ClusterUUID
		opts.AfterNamespace = page.LastAnchor.Namespace
		opts.AfterWorkload = page.LastAnchor.Workload
		opts.AfterWorkloadType = page.LastAnchor.WorkloadType
		opts.AfterContainer = page.LastAnchor.ContainerName
		opts.AfterContainerSortPresent = true
		opts.AfterContainerSortValue = page.LastAnchor.SortValue
	}
	return names, savings
}

// TestContainerList_PaginationServesEachContainerOnce is #1025's wrong-row
// regression. The DISTINCT ON row selection used to be driven by the sort
// expression: `alpha`'s short-term sibling (100000 cents) outranked `beta`'s
// long-term row (50000 cents), so the list served `alpha` first while the
// response displayed its long-term value (1000 cents) — the served order
// (1000, 50000) contradicted the displayed column. The first page's cursor
// also carried that sibling value instead of the displayed one.
func TestContainerList_PaginationServesEachContainerOnce(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	recs := append(
		containerSavingsRecs("alpha", 1000, 100000),
		containerSavingsRecs("beta", 50000, 100)...,
	)
	require.NoError(t, pgrec.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	opts := listoptions.ListOptions{
		Limit:    1,
		OrderBy:  containerSavingsSortCol,
		OrderHow: listoptions.OrderDesc,
	}
	names, savings := containerListWalk(t, opts, map[string]interface{}{})

	assert.Equal(t, []string{"beta", "alpha"}, names,
		"each container must be served exactly once, in displayed-value order; a repeat or an inverted pair means the page key came from a sibling term/engine row (#1025)")
	assert.Equal(t, []int64{50000, 1000}, savings,
		"the served order must be the displayed savings, strictly non-increasing (#1025)")
}

// TestContainerList_OrderFollowsDisplayedValueUnderTermFilter is #1025's
// projection regression. filter[term] restricts the detail rows, but the
// page-key sort join used to read every term's row: ordering by savings
// desc served `alpha` first (100 displayed) then `beta` (900 displayed),
// because `alpha`'s unprojected long row outranked `beta`'s projected one.
func TestContainerList_OrderFollowsDisplayedValueUnderTermFilter(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	// alpha's long row is huge, beta's is small; among the projected short
	// rows beta is the larger.
	recs := append(
		containerSavingsRecs("alpha", 100000, 100),
		containerSavingsRecs("beta", 10, 900)...,
	)
	require.NoError(t, pgrec.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	opts := listoptions.ListOptions{
		Limit:    1,
		OrderBy:  containerSavingsSortCol,
		OrderHow: listoptions.OrderDesc,
	}
	queryParams := map[string]interface{}{"rs.term IN ?": []string{"short"}}
	names, savings := containerListWalk(t, opts, queryParams)

	assert.Equal(t, []string{"beta", "alpha"}, names,
		"filter[term]=short must order by the short-term value the response displays (#1025 projection)")
	assert.Equal(t, []int64{900, 100}, savings,
		"displayed savings must be strictly non-increasing under a term projection (#1025)")
}

// containerProfileRecs builds the six term/engine rows for one container with a
// per-term category and idle state, so the displayed (long/cost) value differs
// from the extreme sibling the pre-fix sort-first selector kept. Savings are
// equal across terms so neither text sort can lean on them.
func containerProfileRecs(
	container, longCategory, shortCategory string,
	longIdle, shortIdle types.IdleState,
) []types.ContainerRec {
	recs := containerSavingsRecs(container, 1000, 1000)
	for i := range recs {
		switch recs[i].Term {
		case "short":
			recs[i].Category = shortCategory
			recs[i].IdleState = shortIdle
		default: // long and medium display the long value
			recs[i].Category = longCategory
			recs[i].IdleState = longIdle
		}
	}
	return recs
}

// containerListWalkText cursor-walks the list one container per page and
// returns each served container with the text value the response displays.
func containerListWalkText(
	t *testing.T, opts listoptions.ListOptions, value func(model.NativeContainerResult) string,
) ([]string, []string) {
	t.Helper()
	var names, values []string
	const maxPages = 8
	for i := 0; i < maxPages; i++ {
		page := fetchContainerListPage(t, opts, map[string]interface{}{})
		if len(page.Results) == 0 {
			break
		}
		require.Len(t, page.Results, 1)
		row := page.Results[0]
		names = append(names, row.Container)
		values = append(values, value(row))
		if !page.HasNext {
			break
		}
		require.NotNil(t, page.LastAnchor)
		opts.HasCursor = true
		opts.AfterContainerClusterUUID = page.LastAnchor.ClusterUUID
		opts.AfterNamespace = page.LastAnchor.Namespace
		opts.AfterWorkload = page.LastAnchor.Workload
		opts.AfterWorkloadType = page.LastAnchor.WorkloadType
		opts.AfterContainer = page.LastAnchor.ContainerName
		opts.AfterContainerSortPresent = true
		opts.AfterContainerSortValue = page.LastAnchor.SortValue
	}
	return names, values
}

// TestContainerList_ThreePageWalkServesEachContainerOnce is #1025 acceptance
// (b): more than two pages, so the cursor is followed twice. A page key taken
// from a sibling term/engine row revives a served container on the later page.
func TestContainerList_ThreePageWalkServesEachContainerOnce(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	// Displays: alpha 1000, beta 50000, gamma 25000. alpha's short-term
	// sibling (100000) is the global maximum, so a sort-first selector serves
	// alpha first while displaying its 1000.
	recs := append(
		containerSavingsRecs("alpha", 1000, 100000),
		append(containerSavingsRecs("beta", 50000, 100),
			containerSavingsRecs("gamma", 25000, 5000)...)...,
	)
	require.NoError(t, pgrec.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	opts := listoptions.ListOptions{
		Limit:    1,
		OrderBy:  containerSavingsSortCol,
		OrderHow: listoptions.OrderDesc,
	}
	names, savings := containerListWalk(t, opts, map[string]interface{}{})

	assert.Equal(t, []string{"beta", "gamma", "alpha"}, names,
		"a three-page walk must serve each container once, in displayed-value order (#1025)")
	assert.Equal(t, []int64{50000, 25000, 1000}, savings,
		"displayed savings must be strictly non-increasing across three pages (#1025)")
}

// TestContainerList_TextSortsFollowTheDisplayedValue is #1025 acceptance (c):
// the same row-selection and seek rule must hold for the text sorts, not only
// for savings, and across more than two pages. Each fixture container's
// short-term sibling holds the extreme string, so a sort-first selector serves
// the container whose *displayed* value is lower first.
func TestContainerList_TextSortsFollowTheDisplayedValue(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	recs := append(
		containerProfileRecs("alpha", "optimized", "underprovisioned",
			types.IdleStateActive, types.IdleStateZombie),
		append(containerProfileRecs("beta", "overprovisioned", "optimized",
			types.IdleStateIdle, types.IdleStateActive),
			containerProfileRecs("gamma", "underprovisioned", "overprovisioned",
				types.IdleStateZombie, types.IdleStateIdle)...)...,
	)
	require.NoError(t, pgrec.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	t.Run("category", func(t *testing.T) {
		opts := listoptions.ListOptions{
			Limit:    1,
			OrderBy:  "recommendation_sets.category",
			OrderHow: listoptions.OrderDesc,
		}
		names, values := containerListWalkText(t, opts, func(r model.NativeContainerResult) string {
			return r.Category
		})
		assert.Equal(t, []string{"gamma", "beta", "alpha"}, names,
			"each container must be served once, ordered by the category it displays (#1025)")
		assert.Equal(t, []string{"underprovisioned", "overprovisioned", "optimized"}, values,
			"displayed categories must be strictly non-increasing (#1025)")
	})

	t.Run("idle_state", func(t *testing.T) {
		opts := listoptions.ListOptions{
			Limit:    1,
			OrderBy:  "recommendation_sets.idle_state",
			OrderHow: listoptions.OrderDesc,
		}
		names, values := containerListWalkText(t, opts, func(r model.NativeContainerResult) string {
			return r.IdleState
		})
		assert.Equal(t, []string{"gamma", "beta", "alpha"}, names,
			"each container must be served once, ordered by the idle state it displays (#1025)")
		assert.Equal(t, []string{"zombie", "idle", "active"}, values,
			"displayed idle states must be strictly non-increasing (#1025)")
	})
}
