package engine

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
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
	t7SeedNamespaceStorageDigest(t, pool, orgID, clusterUUID, day, t4Int64(100<<30), t4Int64(10<<30), 1)
	t7SeedClusterStorageDigest(t, pool, orgID, clusterUUID, "team-a", day, t4Int64(100<<30), t4Int64(10<<30), 1)
	t7InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-stale", 1000, 100)
	nsUnknown := quotaWritesCounter(t, "namespace", "unknown")
	nsOther := quotaWritesCounter(t, "namespace", "other")
	clusterOther := quotaWritesCounter(t, "cluster", "other")

	dry, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
		OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
	})
	require.NoError(t, err)
	require.Len(t, dry.Targets, 1)
	assert.Equal(t, "previewed", dry.Targets[0].Status)
	assert.Equal(t, asOf, dry.AsOf)

	var repairedRows int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND used_semantics=1`, orgID, clusterUUID).Scan(&repairedRows))
	require.Zero(t, repairedRows, "dry-run must be write-free")
	require.Equal(t, nsUnknown, quotaWritesCounter(t, "namespace", "unknown"), "preview must not count as a write")
	require.Equal(t, nsOther, quotaWritesCounter(t, "namespace", "other"), "preview must not count as a write")
	require.Equal(t, clusterOther, quotaWritesCounter(t, "cluster", "other"), "preview must not count as a write")

	reviewed := t7ReviewedPlan(dry)
	first, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
		OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf, Apply: true, Reviewed: reviewed,
	})
	require.NoError(t, err)
	require.Len(t, first.Targets, 1)
	assert.Equal(t, "committed", first.Targets[0].Status)
	assert.True(t, first.Targets[0].ResultSHA256 != "")
	assert.Positive(t, first.Results[0].NamespaceChangedRows+first.Results[0].ClusterChangedRows)
	require.Equal(t, nsUnknown+1, quotaWritesCounter(t, "namespace", "unknown"), "committed stale repair goes in the unknown bucket")
	require.Equal(t, nsOther+1, quotaWritesCounter(t, "namespace", "other"), "committed namespace verdict goes in the other bucket")
	require.Equal(t, clusterOther+1, quotaWritesCounter(t, "cluster", "other"), "committed cluster verdict goes in the other bucket")

	second, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
		OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf, Apply: true, Reviewed: reviewed,
	})
	require.NoError(t, err)
	require.Len(t, second.Targets, 1)
	assert.Equal(t, first.Targets[0].ResultSHA256, second.Targets[0].ResultSHA256)
	assert.Zero(t, second.Results[0].NamespaceChangedRows)
	assert.Zero(t, second.Results[0].ClusterChangedRows)
	assert.False(t, second.Results[0].Changed)
	assert.Equal(t, new(int), second.Targets[0].NamespaceMarker0Residual)
	assert.Equal(t, new(int), second.Targets[0].ClusterMarker0Residual)
	require.Equal(t, nsUnknown+1, quotaWritesCounter(t, "namespace", "unknown"), "unchanged repair must not increment writes")
	require.Equal(t, nsOther+1, quotaWritesCounter(t, "namespace", "other"), "unchanged namespace verdict must not increment writes")
	require.Equal(t, clusterOther+1, quotaWritesCounter(t, "cluster", "other"), "unchanged cluster verdict must not increment writes")
}

func quotaWritesCounter(t *testing.T, grain, outcome string) float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() != "rosocp_quota_recommendations_written_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			labels := make(map[string]string)
			for _, label := range metric.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			require.Len(t, labels, 2, "write metrics must have only grain and outcome labels")
			if labels["grain"] == grain && labels["outcome"] == outcome {
				return metric.GetCounter().GetValue()
			}
		}
	}
	return 0
}

func TestQuotaReconcileCommitDeadlineReportsUnconfirmed(t *testing.T) {
	t4DisableSavings(t)
	_, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	orgID, clusterUUID := "org-t10-commit-deadline", uuid.NewString()
	asOf := time.Date(2026, 12, 20, 12, 34, 56, 0, time.UTC)
	t7SeedNamespaceStorageDigest(t, pool, orgID, clusterUUID, asOf,
		t4Int64(100<<30), t4Int64(10<<30), 1)
	// A deferred trigger stalls COMMIT, so losing the acknowledgement must
	// not be indistinguishable from failing before the commit was sent.
	_, err := pool.Exec(ctx, `
		CREATE FUNCTION test_hold_quota_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM pg_sleep(5);
			RETURN NEW;
		END;
		$$;
		CREATE CONSTRAINT TRIGGER test_hold_quota_commit
		AFTER INSERT ON quota_recommendation_sets
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION test_hold_quota_commit()`)
	require.NoError(t, err)
	opts := ReconcileOptions{OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf}
	dry, err := ReconcileQuotaUsedPresence(ctx, pool, opts)
	require.NoError(t, err)
	opts.Apply = true
	opts.Reviewed = t7ReviewedPlan(dry)
	opts.TargetTimeout = 2 * time.Second
	before := quotaWritesCounter(t, "namespace", "other")
	report, err := ReconcileQuotaUsedPresence(ctx, pool, opts)
	require.ErrorContains(t, err, "commit reconciliation target")
	require.Len(t, report.Targets, 1)
	require.Equal(t, "commit_unconfirmed", report.Targets[0].FailureClass)
	require.Contains(t, report.Targets[0].Error, "verify committed state before resuming")
	require.Equal(t, before, quotaWritesCounter(t, "namespace", "other"), "an unconfirmed commit must not count as acknowledged")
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
