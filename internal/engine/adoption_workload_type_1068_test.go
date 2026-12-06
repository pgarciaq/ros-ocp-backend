package engine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1068: adoption is detected per (namespace, workload, workload_type,
// container). Before the fix MarkAdopted matched on the first three columns
// only, so two recommendation_sets rows sharing the pod name under different
// workload kinds were both marked adopted — including the one whose prior
// recommendation the current requests were never compared against.
func TestMarkAdopted_DoesNotCrossWorkloadType(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-adopt-wt-" + t.Name()
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM recommendation_sets WHERE org_id = $1`, orgID)
	})

	_, err := pool.Exec(ctx, `
		INSERT INTO recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type, container_name,
			term, engine, stale, notification_codes, updated_at
		) VALUES
			($1, $2, 'apps', 'web', 'Deployment', 'app', 'medium', 'cost', false, '{}', now()),
			($1, $2, 'apps', 'web', 'StatefulSet', 'app', 'medium', 'cost', false, '{}', now())`,
		orgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	adopted := []containerKey{{
		Namespace:     "apps",
		Workload:      "web",
		WorkloadType:  "Deployment",
		ContainerName: "app",
	}}
	require.NoError(t, MarkAdopted(ctx, pool, orgID, testutil.TestClusterUUID, adopted))

	type rowState struct {
		workloadType string
		applied      bool
		hasNotif     bool
	}
	rows, err := pool.Query(ctx, `
		SELECT workload_type,
		       recommendation_applied_at IS NOT NULL,
		       array_position(notification_codes, $3::smallint) IS NOT NULL
		FROM recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2
		ORDER BY workload_type`,
		orgID, testutil.TestClusterUUID, int16(NotifRecApplied))
	require.NoError(t, err)
	defer rows.Close()

	var states []rowState
	for rows.Next() {
		var s rowState
		require.NoError(t, rows.Scan(&s.workloadType, &s.applied, &s.hasNotif))
		states = append(states, s)
	}
	require.NoError(t, rows.Err())
	require.Len(t, states, 2)

	assert.Equal(t, rowState{workloadType: "Deployment", applied: true, hasNotif: true}, states[0],
		"the adopted workload_type must be marked applied with NotifRecApplied")
	assert.Equal(t, rowState{workloadType: "StatefulSet"}, states[1],
		"a row sharing namespace/workload/container but not workload_type must stay untouched")
}
