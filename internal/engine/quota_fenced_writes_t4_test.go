package engine

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine/quota"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// TestQuotaPoolWriteCompatibilityWrappers exercises the root-engine aliases
// through their historical import path. The normal run uses transaction-taking
// helpers, so without this test the compatibility wrappers would look like
// dead aliases even though external callers still rely on them.
func TestQuotaPoolWriteCompatibilityWrappers(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-t4-pool-wrappers"
	clusterUUID := uuid.NewString()

	nsRec := libquota.QuotaRec{
		OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "ns-a", QuotaName: "quota-a",
		RecommendationType: libquota.QuotaRecTypeTighten,
		RiskLevel:          libquota.QuotaRiskLow,
		Currency:           "USD",
		NotificationCodes:  []int16{},
		Snapshot: libquota.NamespaceQuotaSnapshot{
			Namespace: "ns-a", QuotaName: "quota-a",
			CPURequestHardMC: 1000, CPURequestUsedMC: libquota.KnownUsed(100),
			UsedSemantics: libquota.UsedSemanticsPresenceV1,
			UsedInput:     libquota.UsedInputCPURequest,
		},
		Recommended:      libquota.QuotaResourceBundle{CPURequestMillicores: 110},
		RecommendedKnown: libquota.UsedInputCPURequest,
		CapacityComplete: true,
	}
	clRec := libquota.ClusterQuotaRec{
		OrgID: orgID, ClusterUUID: clusterUUID, ClusterQuotaName: "crq-a",
		RecommendationType: libquota.QuotaRecTypeTighten,
		RiskLevel:          libquota.QuotaRiskLow,
		NotificationCodes:  []int16{},
		Snapshot: libquota.ClusterQuotaSnapshot{
			ClusterQuotaName: "crq-a", Namespaces: "ns-a",
			CPURequestHardMC: 1000, CPURequestUsedMC: libquota.KnownUsed(100),
			UsedSemantics: libquota.UsedSemanticsPresenceV1,
			UsedInput:     libquota.UsedInputCPURequest,
		},
		Recommended:      libquota.QuotaResourceBundle{CPURequestMillicores: 110},
		RecommendedKnown: libquota.UsedInputCPURequest,
		CapacityComplete: true,
	}

	require.ErrorIs(t, WriteQuotaRecommendations(ctx, pool, []libquota.QuotaRec{nsRec}), pgfence.ErrFenceInactive)
	require.ErrorIs(t, WriteClusterQuotaRecommendations(ctx, pool, []libquota.ClusterQuotaRec{clRec}), pgfence.ErrFenceInactive)
	require.ErrorIs(t, AppendQuotaRecommendationHistory(ctx, pool, []libquota.QuotaRec{nsRec}), pgfence.ErrFenceInactive)
	require.ErrorIs(t, AppendClusterQuotaRecommendationHistory(ctx, pool, []libquota.ClusterQuotaRec{clRec}), pgfence.ErrFenceInactive)
	require.ErrorIs(t, PruneQuotaRecommendationHistory(ctx, pool), pgfence.ErrFenceInactive)
	require.ErrorIs(t, PruneClusterQuotaRecommendationHistory(ctx, pool), pgfence.ErrFenceInactive)

	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	require.NoError(t, WriteQuotaRecommendations(ctx, pool, []libquota.QuotaRec{nsRec}))
	require.NoError(t, WriteClusterQuotaRecommendations(ctx, pool, []libquota.ClusterQuotaRec{clRec}))
	require.NoError(t, AppendQuotaRecommendationHistory(ctx, pool, []libquota.QuotaRec{nsRec}))
	require.NoError(t, AppendClusterQuotaRecommendationHistory(ctx, pool, []libquota.ClusterQuotaRec{clRec}))
	require.NoError(t, PruneQuotaRecommendationHistory(ctx, pool))
	require.NoError(t, PruneClusterQuotaRecommendationHistory(ctx, pool))

	var nsCurrent, clCurrent, nsHistory, clHistory int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&nsCurrent))
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM cluster_quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&clCurrent))
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM quota_recommendation_history
		WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&nsHistory))
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM cluster_quota_recommendation_history
		WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&clHistory))
	assert.Equal(t, 1, nsCurrent)
	assert.Equal(t, 1, clCurrent)
	assert.NotZero(t, nsHistory)
	assert.NotZero(t, clHistory)
}

func TestQuotaNormalRunHistoryUsesFencedTransaction(t *testing.T) {
	t.Run("namespace", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
		ctx := context.Background()
		orgID := testutil.TestOrgID + "-t4-ns-history-tx"
		clusterUUID := uuid.NewString()
		rec := libquota.QuotaRec{
			OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "ns-a", QuotaName: "quota-a",
			RecommendationType: libquota.QuotaRecTypeTighten,
			RiskLevel:          libquota.QuotaRiskLow,
			Currency:           "USD",
			NotificationCodes:  []int16{},
			Snapshot: libquota.NamespaceQuotaSnapshot{
				Namespace: "ns-a", QuotaName: "quota-a",
				CPURequestHardMC: 1000, CPURequestUsedMC: libquota.KnownUsed(100),
				UsedSemantics: libquota.UsedSemanticsPresenceV1,
				UsedInput:     libquota.UsedInputCPURequest,
			},
			Recommended:      libquota.QuotaResourceBundle{CPURequestMillicores: 110},
			RecommendedKnown: libquota.UsedInputCPURequest,
			CapacityComplete: true,
		}
		key := pgrec.NamespaceQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "ns-a", QuotaName: "quota-a",
		}

		// Each transaction-taking helper must fail closed without the caller's
		// attestation, even though the database fence is active.
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		require.Error(t, pgrec.WriteQuotaRecommendationsTx(ctx, tx, []libquota.QuotaRec{rec},
			nil, map[pgrec.NamespaceQuotaRecommendationKey]struct{}{key: {}}))
		require.NoError(t, tx.Rollback(ctx))

		tx, err = pool.Begin(ctx)
		require.NoError(t, err)
		require.Error(t, quota.AppendQuotaRecommendationHistoryTx(ctx, tx, []libquota.QuotaRec{rec}))
		require.NoError(t, tx.Rollback(ctx))

		tx, err = pool.Begin(ctx)
		require.NoError(t, err)
		require.Error(t, quota.PruneQuotaRecommendationHistoryTx(ctx, tx))
		require.NoError(t, tx.Rollback(ctx))

		var currentRows, historyRows int
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&currentRows))
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM quota_recommendation_history
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&historyRows))
		assert.Zero(t, currentRows)
		assert.Zero(t, historyRows)

		// Current writes, genuine history, and prune commit atomically only
		// when the caller attests once for the whole transaction.
		tx, err = pool.Begin(ctx)
		require.NoError(t, err)
		require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
		existing, err := pgrec.QueryNamespaceQuotaRecommendationKeys(ctx, tx, orgID, clusterUUID)
		require.NoError(t, err)
		require.Empty(t, existing)
		require.NoError(t, pgrec.WriteQuotaRecommendationsTx(ctx, tx, []libquota.QuotaRec{rec},
			existing, map[pgrec.NamespaceQuotaRecommendationKey]struct{}{key: {}}))
		require.NoError(t, quota.AppendQuotaRecommendationHistoryTx(ctx, tx, []libquota.QuotaRec{rec}))
		require.NoError(t, quota.PruneQuotaRecommendationHistoryTx(ctx, tx))
		require.NoError(t, tx.Commit(ctx))

		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&currentRows))
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM quota_recommendation_history
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&historyRows))
		assert.Equal(t, 1, currentRows)
		assert.NotZero(t, historyRows)
	})

	t.Run("cluster", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
		ctx := context.Background()
		orgID := testutil.TestOrgID + "-t4-crq-history-tx"
		clusterUUID := uuid.NewString()
		rec := libquota.ClusterQuotaRec{
			OrgID: orgID, ClusterUUID: clusterUUID, ClusterQuotaName: "crq-a",
			RecommendationType: libquota.QuotaRecTypeTighten,
			RiskLevel:          libquota.QuotaRiskLow,
			NotificationCodes:  []int16{},
			Snapshot: libquota.ClusterQuotaSnapshot{
				ClusterQuotaName: "crq-a", Namespaces: "ns-a",
				CPURequestHardMC: 1000, CPURequestUsedMC: libquota.KnownUsed(100),
				UsedSemantics: libquota.UsedSemanticsPresenceV1,
				UsedInput:     libquota.UsedInputCPURequest,
			},
			Recommended:      libquota.QuotaResourceBundle{CPURequestMillicores: 110},
			RecommendedKnown: libquota.UsedInputCPURequest,
			CapacityComplete: true,
		}
		key := pgrec.ClusterQuotaRecommendationKey{
			OrgID: orgID, ClusterUUID: clusterUUID, ClusterQuotaName: "crq-a",
		}

		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		require.Error(t, pgrec.WriteClusterQuotaRecommendationsTx(ctx, tx, []libquota.ClusterQuotaRec{rec},
			nil, map[pgrec.ClusterQuotaRecommendationKey]struct{}{key: {}}))
		require.NoError(t, tx.Rollback(ctx))

		tx, err = pool.Begin(ctx)
		require.NoError(t, err)
		require.Error(t, quota.AppendClusterQuotaRecommendationHistoryTx(ctx, tx, []libquota.ClusterQuotaRec{rec}))
		require.NoError(t, tx.Rollback(ctx))

		tx, err = pool.Begin(ctx)
		require.NoError(t, err)
		require.Error(t, quota.PruneClusterQuotaRecommendationHistoryTx(ctx, tx))
		require.NoError(t, tx.Rollback(ctx))

		var currentRows, historyRows int
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM cluster_quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&currentRows))
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM cluster_quota_recommendation_history
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&historyRows))
		assert.Zero(t, currentRows)
		assert.Zero(t, historyRows)

		tx, err = pool.Begin(ctx)
		require.NoError(t, err)
		require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
		existing, err := pgrec.QueryClusterQuotaRecommendationKeys(ctx, tx, orgID, clusterUUID)
		require.NoError(t, err)
		require.Empty(t, existing)
		require.NoError(t, pgrec.WriteClusterQuotaRecommendationsTx(ctx, tx, []libquota.ClusterQuotaRec{rec},
			existing, map[pgrec.ClusterQuotaRecommendationKey]struct{}{key: {}}))
		require.NoError(t, quota.AppendClusterQuotaRecommendationHistoryTx(ctx, tx, []libquota.ClusterQuotaRec{rec}))
		require.NoError(t, quota.PruneClusterQuotaRecommendationHistoryTx(ctx, tx))
		require.NoError(t, tx.Commit(ctx))

		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM cluster_quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&currentRows))
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM cluster_quota_recommendation_history
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&historyRows))
		assert.Equal(t, 1, currentRows)
		assert.NotZero(t, historyRows)
	})
}
