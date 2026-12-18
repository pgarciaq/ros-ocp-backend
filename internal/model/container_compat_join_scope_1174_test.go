package model_test

// #1174 guard for the sibling join's org predicate.
//
// container_id is a v5 UUID over (cluster_uuid, namespace, workload,
// workload_type, container_name) — it does not encode the org, and
// cluster_uuid is not globally unique (a cluster can be co-registered). If the
// join compared only (container_id, term, engine), a second org's row would
// satisfy it: the page would multiply rows or sort by another tenant's
// variation. This is the mutation the fixture is built to catch — dropping
// org_id from the ON clause must fail here.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

const compatSortForeignOrgID = "org-1174-foreign"

// TestCompatContainerList_SiblingJoinIsOrgScoped copies org A's six rows per
// container to a second org with the variation values mirrored, so any row or
// value the foreign org contributes inverts the asserted order visibly.
func TestCompatContainerList_SiblingJoinIsOrgScoped(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	setupCompatSortDB(t, pool)
	seedCompatSortContainers(t, pool, false)

	ctx := context.Background()
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM recommendation_sets WHERE org_id = $1`, compatSortForeignOrgID)
	})
	_, err := pool.Exec(ctx, `INSERT INTO recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type, container_name,
			term, engine, container_id, variation_cpu_request_pct, variation_memory_request_pct,
			rec_cpu_request_millicores, rec_memory_request_kib,
			current_cpu_request_millicores, current_memory_request_kib,
			monitoring_start_time, monitoring_end_time, updated_at)
		SELECT $2, cluster_uuid, namespace, workload, workload_type, container_name,
			term, engine, container_id, 100 - variation_cpu_request_pct, 100 - variation_memory_request_pct,
			rec_cpu_request_millicores, rec_memory_request_kib,
			current_cpu_request_millicores, current_memory_request_kib,
			monitoring_start_time, monitoring_end_time, updated_at
		FROM recommendation_sets WHERE org_id = $1`,
		testutil.TestOrgID, compatSortForeignOrgID)
	require.NoError(t, err)

	var foreignRows int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM recommendation_sets WHERE org_id = $1`, compatSortForeignOrgID).Scan(&foreignRows))
	require.Equal(t, len(compatSortSpecs)*6, foreignRows,
		"the foreign org must carry the same container_id and the mirrored values")

	// The foreign rows share (container_id, term, engine) with org A's rows.
	// An org-blind join matches both copies, so every pinned row is served
	// twice and the order is decided by whichever copy sorts first — the
	// mirrored value on one of them. Asserted inline, not through the shared
	// helper, so the failure names the mechanism instead of a row count.
	rows, _, err := (&model.RecommendationSet{}).GetRecommendationSets(
		testutil.TestOrgID,
		listoptions.ListOptions{Limit: 100, OrderBy: "recommendation_sets.cpu_variation_medium_performance_pct", OrderHow: listoptions.OrderDesc},
		nil, compatSortWildcardPerms,
	)
	require.NoError(t, err)
	names := make([]string, 0, len(rows))
	for i := range rows {
		names = append(names, rows[i].Container)
	}
	assert.Len(t, names, len(compatSortSpecs),
		"the sibling join must be scoped to the reading org: an org-blind join matches the co-registered org's copy of every container_id and multiplies the page (got %v)", names)
	assert.Equal(t, compatSortByMediumCPUDESC, names,
		"a sibling from another org must not enter the sort; got %v", names)
}
