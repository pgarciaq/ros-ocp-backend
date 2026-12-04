package engine

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/asyncjobs"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestTriggerIdleRecalculationAsync_NamespaceWaitsForContainer is the regression
// for #1109: namespace rolls up the container and GPU idle_state it reads, so it
// must not complete before those runs do. The container run is held open with a
// done hook; a namespace completion while it is held is exactly the pre-fix
// behaviour (five independent triggers), and the test fails on it.
func TestTriggerIdleRecalculationAsync_NamespaceWaitsForContainer(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_THRESHOLD_RECALCULATION_ENABLED", "true")
	resetThresholdRecalcFlightsForTest()
	t.Cleanup(resetThresholdRecalcFlightsForTest)

	pool := testutil.SetupTestDB(t)
	orgID := "org-idle-recalc-order"

	containerStarted := make(chan struct{})
	releaseContainer := make(chan struct{})
	namespaceDone := make(chan struct{}, 1)

	var containerOnce, namespaceOnce, releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(releaseContainer) }) })

	SetThresholdRecalcRunHookForTest(func(_, recType string) {
		if recType == "container" {
			containerOnce.Do(func() { close(containerStarted) })
		}
	})
	SetThresholdRecalcDoneHookForTest(func(_, recType string) {
		switch recType {
		case "container":
			<-releaseContainer
		case "namespace":
			namespaceOnce.Do(func() { namespaceDone <- struct{}{} })
		}
	})
	defer ClearThresholdRecalcRunHookForTest()
	defer ClearThresholdRecalcDoneHookForTest()

	TriggerIdleRecalculationAsync(pool, orgID)

	select {
	case <-containerStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("container recalculation did not start")
	}

	select {
	case <-namespaceDone:
		t.Fatal("namespace recalculation completed while the container recalculation it aggregates was still running")
	case <-time.After(500 * time.Millisecond):
		// Correct: namespace is waiting for container (and GPU) to drain.
	}

	releaseOnce.Do(func() { close(releaseContainer) })

	select {
	case <-namespaceDone:
	case <-time.After(10 * time.Second):
		t.Fatal("namespace recalculation did not run after the container recalculation completed")
	}
}

// TestTriggerIdleRecalculationAsync_NamespaceRollsUpNewContainerStates is the
// outcome half of #1109's acceptance: after one idle recalculation cycle, the
// namespace row carries the idle_state aggregated from the container states the
// same cycle just wrote, not the states from before it.
func TestTriggerIdleRecalculationAsync_NamespaceRollsUpNewContainerStates(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_THRESHOLD_RECALCULATION_ENABLED", "true")
	resetThresholdRecalcFlightsForTest()
	t.Cleanup(resetThresholdRecalcFlightsForTest)

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID
	clusterUUID := testutil.TestClusterUUID

	_, err := pool.Exec(ctx,
		`INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'idle-order-cluster', 'src-idle-order', NOW()) ON CONFLICT DO NOTHING`,
		clusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		DELETE FROM namespace_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace_name = 'ns-idle-order'`,
		orgID, clusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		DELETE FROM recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-idle-order'`,
		orgID, clusterUUID)
	require.NoError(t, err)

	// One active container with a matching namespace row, both written before
	// the cycle.
	_, err = pool.Exec(ctx, `
		INSERT INTO recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type, container_name,
			term, engine, stale, notification_codes, idle_state, has_gpu, updated_at
		) VALUES ($1, $2, 'ns-idle-order', 'w-idle-order', 'Deployment', 'c-idle-order',
			'medium', 'cost', false, '{}', 'active', false, NOW())`,
		orgID, clusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO namespace_recommendation_sets (
			org_id, cluster_uuid, namespace_name, term, engine, stale,
			idle_state, monitoring_start_time, monitoring_end_time, updated_at
		) VALUES ($1, $2::uuid, 'ns-idle-order', 'medium', 'cost', false,
			'active', NOW() - INTERVAL '1 day', NOW(), NOW())`,
		orgID, clusterUUID)
	require.NoError(t, err)

	// Stand in for the per-cluster engine work: the container recalc flips the
	// row (as a settings change would), the namespace recalc performs the real
	// rollup.
	restore := SetClusterRecalcFuncForTest(func(
		ctx context.Context, p *pgxpool.Pool, oid, clusterUUID, recType string,
	) error {
		switch recType {
		case "container":
			_, err := p.Exec(ctx, `
				UPDATE recommendation_sets SET idle_state = 'zombie'
				WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-idle-order'`,
				oid, clusterUUID)
			return err
		case "namespace":
			return AggregateNamespaceIdleState(ctx, p, oid, clusterUUID)
		default:
			return nil
		}
	})
	defer restore()

	TriggerIdleRecalculationAsync(pool, orgID)
	require.NoError(t, asyncjobs.WaitForTest(60*time.Second),
		"the idle recalculation cycle did not finish")

	var state string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT idle_state FROM namespace_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace_name = 'ns-idle-order'`,
		orgID, clusterUUID).Scan(&state))
	assert.Equal(t, "zombie", state,
		"namespace must roll up the container state the same cycle wrote")
}
