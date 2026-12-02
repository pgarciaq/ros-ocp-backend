package model_test

// #1101 regressions: the page-key sort join was constrained only by the
// term/engine projection (#1025), not by the request's window. A sibling row
// outside the window then supplied ros_container_page_sort while the response
// displayed the in-window row: the served order contradicted the served column
// and the cursor's sv carried the hidden value.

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

// outOfWindowAge pushes a row behind the explicit test window below.
const outOfWindowAge = 45 * 24 * time.Hour

// containerWindowProfile builds the six term/engine rows for one container
// with a per-term category and idle state: the long and medium siblings carry
// the long values, the short sibling carries the short values.
func containerWindowProfile(
	container, longCategory, shortCategory string,
	longIdle, shortIdle types.IdleState,
) []types.ContainerRec {
	recs := containerSavingsRecs(container, 1000, 1000)
	for i := range recs {
		if recs[i].Term == "short" {
			recs[i].Category = shortCategory
			recs[i].IdleState = shortIdle
			continue
		}
		recs[i].Category = longCategory
		recs[i].IdleState = longIdle
	}
	return recs
}

// containerWindowWalk cursor-walks the list one container per page under the
// given query params and returns each served container, the value the response
// displays, and the cursor value that closed that page.
func containerWindowWalk(
	t *testing.T,
	opts listoptions.ListOptions,
	queryParams map[string]interface{},
	value func(model.NativeContainerResult) string,
) (names, values, cursorValues []string) {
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
		values = append(values, value(row))
		if !page.HasNext {
			break
		}
		require.NotNil(t, page.LastAnchor)
		sv, ok := page.LastAnchor.SortValue.(string)
		require.True(t, ok, "a text sort anchor must carry a string, got %T", page.LastAnchor.SortValue)
		cursorValues = append(cursorValues, sv)

		opts.HasCursor = true
		opts.AfterContainerClusterUUID = page.LastAnchor.ClusterUUID
		opts.AfterNamespace = page.LastAnchor.Namespace
		opts.AfterWorkload = page.LastAnchor.Workload
		opts.AfterWorkloadType = page.LastAnchor.WorkloadType
		opts.AfterContainer = page.LastAnchor.ContainerName
		opts.AfterContainerSortPresent = true
		opts.AfterContainerSortValue = page.LastAnchor.SortValue
	}
	return names, values, cursorValues
}

// TestContainerList_SortKeyComesFromTheWindow is #1101's acceptance: the
// term/engine-ASC-first row (long) is outside the request's updated_at window
// and says the opposite of the in-window short row the response displays.
// Ordering by category or idle_state must follow the displayed value, and the
// cursor must carry that same value — not the out-of-window sibling's.
func TestContainerList_SortKeyComesFromTheWindow(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	// In-window (short) values: alpha 'optimized' / 'active',
	// beta 'idle' / 'idle'. Out-of-window (long/medium): the inverse.
	recs := append(
		containerWindowProfile("alpha", "idle", "optimized", types.IdleStateIdle, types.IdleStateActive),
		containerWindowProfile("beta", "optimized", "idle", types.IdleStateActive, types.IdleStateIdle)...,
	)
	require.NoError(t, pgrec.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	_, err := pool.Exec(ctx, `UPDATE recommendation_sets SET updated_at = $1
		WHERE org_id = $2 AND term IN ('long','medium')`,
		time.Now().UTC().Add(-outOfWindowAge), testutil.TestOrgID)
	require.NoError(t, err)

	now := time.Now().UTC()
	queryParams := map[string]interface{}{
		"rs.updated_at >= ?": now.Add(-24 * time.Hour),
		"rs.updated_at < ?":  now.Add(24 * time.Hour),
	}

	cases := []struct {
		name   string
		order  string
		column string
		value  func(model.NativeContainerResult) string
		asc    []string
		desc   []string
		ascNS  []string
		descNS []string
	}{
		{
			name:   "category",
			order:  "recommendation_sets.category",
			column: "category",
			value:  func(r model.NativeContainerResult) string { return r.Category },
			asc:    []string{"idle", "optimized"},
			desc:   []string{"optimized", "idle"},
			ascNS:  []string{"beta", "alpha"},
			descNS: []string{"alpha", "beta"},
		},
		{
			name:   "idle_state",
			order:  "recommendation_sets.idle_state",
			column: "idle_state",
			value:  func(r model.NativeContainerResult) string { return r.IdleState },
			asc:    []string{"active", "idle"},
			desc:   []string{"idle", "active"},
			ascNS:  []string{"alpha", "beta"},
			descNS: []string{"beta", "alpha"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, dir := range []struct {
				how    string
				names  []string
				values []string
			}{
				{listoptions.OrderAsc, tc.ascNS, tc.asc},
				{listoptions.OrderDesc, tc.descNS, tc.desc},
			} {
				t.Run(dir.how, func(t *testing.T) {
					names, values, cursors := containerWindowWalk(t, listoptions.ListOptions{
						Limit:    1,
						OrderBy:  tc.order,
						OrderHow: dir.how,
					}, queryParams, tc.value)

					assert.Equal(t, dir.names, names,
						"order by the %s the response displays: the long/medium rows are outside the window and must not supply the page key (#1101)", tc.column)
					assert.Equal(t, dir.values, values,
						"the served %s must be monotonic in the requested direction (#1101)", tc.column)
					assert.Equal(t, values[:len(cursors)], cursors,
						"each page's cursor must carry the %s the response displayed, not the window-excluded row's (#1101)", tc.column)
				})
			}
		})
	}
}
