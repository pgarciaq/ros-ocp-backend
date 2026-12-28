package engine

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
)

func t7ClusterMarker0Count(
	t *testing.T, pool *pgxpool.Pool, orgID string,
) int {
	t.Helper()
	var count int
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM cluster_quota_recommendation_sets
		WHERE org_id=$1 AND used_semantics=0`, orgID).Scan(&count))
	return count
}

// TestQuotaReconcileChunkResumeMarkerScope proves target-granular commits:
// a later target failure cannot roll back an earlier target, cannot be
// reported as global marker-0 convergence, and a fresh reviewed resume is
// what completes the remaining target.
func TestQuotaReconcileChunkResumeMarkerScope(t *testing.T) {
	t4DisableSavings(t)
	_, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

	orgID := "org-t7-chunk-resume"
	firstCluster := "00000000-0000-0000-0000-0000000000a1"
	secondCluster := "00000000-0000-0000-0000-0000000000a2"
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	asOf := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	for _, clusterUUID := range []string{firstCluster, secondCluster} {
		t7InsertLegacyClusterCurrent(t, pool, orgID, clusterUUID, "crq-a", 2000, 200)
		// Storage is observed directly on the CRQ snapshot, making the
		// recommendation savings-eligible without namespace aggregate fixtures.
		t7SeedClusterStorageDigest(t, pool, orgID, clusterUUID, "crq-a", day,
			t4Int64(100<<30), t4Int64(10<<30), 1)
	}

	dry, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
		OrgID: orgID, AsOf: asOf,
	})
	require.NoError(t, err)
	require.Len(t, dry.Targets, 2)
	require.Equal(t, firstCluster, dry.Targets[0].ClusterUUID)
	require.Equal(t, secondCluster, dry.Targets[1].ClusterUUID)
	reviewed := t7ReviewedPlan(dry)

	blocker := t7BeginClusterSavingsBlocker(t, pool, orgID, secondCluster, "crq-a", 9999)
	blockerOpen := true
	defer func() {
		if blockerOpen {
			_ = blocker.Rollback(ctx)
		}
	}()

	type applyOutcome struct {
		report ReconcileReport
		err    error
	}
	outcomeCh := make(chan applyOutcome, 1)
	go func() {
		report, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
			OrgID: orgID, AsOf: asOf, Apply: true, Reviewed: reviewed,
		})
		outcomeCh <- applyOutcome{report: report, err: err}
	}()

	t4WaitBlockedUpdate(t, pool, "cluster_quota_recommendation_sets")

	// The second target is blocked on its row lock, so the first target must
	// already have committed. A failure in the second target cannot undo it.
	firstSemantics, _, _ := t7ClusterCurrentState(t, pool, orgID, firstCluster, "crq-a")
	assert.Equal(t, int16(1), firstSemantics)
	assert.Equal(t, 1, t7ClusterMarker0Count(t, pool, orgID),
		"the failed target must remain visibly unreconciled")

	require.NoError(t, blocker.Commit(ctx))
	blockerOpen = false
	outcome := <-outcomeCh
	require.ErrorIs(t, outcome.err, pgrec.ErrQuotaCurrentConflict)
	require.Len(t, outcome.report.Targets, 2)
	assert.Equal(t, ReconcileTargetStatusCommitted, outcome.report.Targets[0].Status)
	assert.Equal(t, ReconcileTargetStatusFailed, outcome.report.Targets[1].Status)
	assert.Equal(t, "write_conflict", outcome.report.Targets[1].FailureClass)
	assert.Equal(t, new(int), outcome.report.Targets[0].ClusterMarker0Residual)

	secondSemantics, secondCents, _ := t7ClusterCurrentState(t, pool, orgID, secondCluster, "crq-a")
	assert.Equal(t, int16(0), secondSemantics)
	require.NotNil(t, secondCents)
	assert.Equal(t, int64(9999), *secondCents)
	assert.Equal(t, 1, t7ClusterMarker0Count(t, pool, orgID),
		"a partial apply must not claim global marker-0 convergence")

	resumeDry, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
		OrgID: orgID, AsOf: asOf,
	})
	require.NoError(t, err)
	require.Len(t, resumeDry.Targets, 2)
	assert.Equal(t, dry.Targets[0].ResultSHA256, resumeDry.Targets[0].ResultSHA256,
		"the already committed target stays idempotent on resume")
	assert.NotEqual(t, dry.Targets[1].ResultSHA256, resumeDry.Targets[1].ResultSHA256,
		"the failed target is reviewed afresh, never replayed")

	resumed, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
		OrgID: orgID, AsOf: asOf, Apply: true, Reviewed: t7ReviewedPlan(resumeDry),
	})
	require.NoError(t, err)
	require.Len(t, resumed.Targets, 2)
	for _, target := range resumed.Targets {
		assert.Equal(t, ReconcileTargetStatusCommitted, target.Status)
		assert.Equal(t, new(int), target.ClusterMarker0Residual)
	}
	assert.Zero(t, resumed.Targets[0].ClusterChangedRows,
		"resume must verify the first target as a no-op, not rewrite it")
	assert.Positive(t, resumed.Targets[1].ClusterChangedRows)
	assert.Zero(t, t7ClusterMarker0Count(t, pool, orgID),
		"global marker-0 reaches zero only after the resumed target succeeds")

	for _, clusterUUID := range []string{firstCluster, secondCluster} {
		semantics, cents, _ := t7ClusterCurrentState(t, pool, orgID, clusterUUID, "crq-a")
		assert.Equal(t, int16(1), semantics)
		require.NotNil(t, cents)
	}
}
