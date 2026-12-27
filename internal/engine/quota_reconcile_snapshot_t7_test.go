package engine

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

func t7ReviewedTarget(target ReconcileTargetReport) ReviewedReconcileTarget {
	return ReviewedReconcileTarget{
		OrgID:         target.OrgID,
		ClusterUUID:   target.ClusterUUID,
		NamespaceRows: target.NamespaceRows,
		ClusterRows:   target.ClusterRows,
		ResultSHA256:  target.ResultSHA256,
	}
}

func t7ReviewedPlan(report ReconcileReport) *ReviewedReconcilePlan {
	plan := &ReviewedReconcilePlan{AsOf: report.AsOf}
	for _, target := range report.Targets {
		plan.Targets = append(plan.Targets, t7ReviewedTarget(target))
	}
	return plan
}

func TestQuotaReconcileUnchangedReapplyIsVerifiedNoOp(t *testing.T) {
	t4DisableSavings(t)
	_, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()
	orgID, clusterUUID := "org-t7-reconcile-noop", uuid.NewString()
	asOf := time.Date(2026, 12, 20, 12, 34, 56, 0, time.UTC)
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	t4SeedNamespaceDigest(t, pool, orgID, clusterUUID, "ns-a", day, t4Int64(1000), t4Int64(100), 1)
	t4SeedClusterDigest(t, pool, orgID, clusterUUID, "team-a", day, t4Int64(2000), t4Int64(200), 1)

	dry, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
		OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
	})
	require.NoError(t, err)
	require.Len(t, dry.Targets, 1)
	assert.Equal(t, "previewed", dry.Targets[0].Status)
	assert.Equal(t, asOf, dry.AsOf)

	var currentRows int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&currentRows))
	assert.Zero(t, currentRows, "dry-run must be write-free")

	reviewed := t7ReviewedPlan(dry)
	first, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
		OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf, Apply: true, Reviewed: reviewed,
	})
	require.NoError(t, err)
	require.Len(t, first.Targets, 1)
	assert.Equal(t, "committed", first.Targets[0].Status)
	assert.True(t, first.Targets[0].ResultSHA256 != "")
	assert.Positive(t, first.Results[0].NamespaceChangedRows+first.Results[0].ClusterChangedRows)

	second, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
		OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf, Apply: true, Reviewed: reviewed,
	})
	require.NoError(t, err)
	require.Len(t, second.Targets, 1)
	assert.Equal(t, first.Targets[0].ResultSHA256, second.Targets[0].ResultSHA256)
	assert.Zero(t, second.Results[0].NamespaceChangedRows)
	assert.Zero(t, second.Results[0].ClusterChangedRows)
	assert.False(t, second.Results[0].Changed)
	assert.Zero(t, second.Targets[0].NamespaceMarker0Residual)
	assert.Zero(t, second.Targets[0].ClusterMarker0Residual)
}

// TestQuotaReconcileConditionalUpdateMissingRowFails isolates lock-and-verify
// from PostgreSQL's concurrent-update serialization error: the reviewed
// snapshot says the key exists, but the row is already absent before the
// conditional UPDATE. The UPDATE affects zero rows and only the subsequent
// lock/compare can reject the missing key instead of accepting a false no-op.
func TestQuotaReconcileConditionalUpdateMissingRowFails(t *testing.T) {
	t4DisableSavings(t)
	_, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

	orgID, clusterUUID := "org-t7-reconcile-missing-row", uuid.NewString()
	rec := libquota.QuotaRec{
		OrgID: orgID, ClusterUUID: clusterUUID,
		Namespace: "ns-ghost", QuotaName: "quota-a",
		RecommendationType: libquota.QuotaRecTypeUnknown,
		RiskLevel:          libquota.QuotaRiskUnknown,
	}
	key := pgrec.NamespaceQuotaRecommendationKey{
		OrgID: orgID, ClusterUUID: clusterUUID,
		Namespace: rec.Namespace, QuotaName: rec.QuotaName,
	}

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, pgfence.RequireActiveTx(ctx, tx))

	_, err = pgrec.WriteReconciledQuotaUsed(ctx, tx,
		pgrec.ReconciledQuotaUsedInput{
			NamespaceRecommendations: []libquota.QuotaRec{rec},
		},
		pgrec.ReconciledQuotaUsedExistingKeys{
			Namespace: map[pgrec.NamespaceQuotaRecommendationKey]struct{}{key: {}},
		},
		false,
	)
	require.ErrorIs(t, err, pgrec.ErrQuotaCurrentConflict)
}
