package quota

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1070: hard > 0 gates every history entry, so the used counter was measured.
// Writing an observed 0 as NULL made a genuinely empty quota (a restart, a
// freshly tightened quota) indistinguishable from a resource that was never
// observed at all.
func TestAppendQuotaRecommendationHistory_ZeroUsageIsPersisted(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-quota-zero-1070"
	cluster := "cdcdcdcd-1070-1070-1070-cdcdcdcdcdcd"
	const ns, quotaName = "ns-zero", "zero-quota"

	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	rec := QuotaRec{
		OrgID:              orgID,
		ClusterUUID:        cluster,
		Namespace:          ns,
		QuotaName:          quotaName,
		RecommendationType: QuotaRecTypeTighten,
		RiskLevel:          QuotaRiskMedium,
		Snapshot: NamespaceQuotaSnapshot{
			PodsHard: 8,
			PodsUsed: KnownUsed(0), // observed: the namespace has no pods
		},
	}
	require.NoError(t, AppendQuotaRecommendationHistory(ctx, pool, []QuotaRec{rec}))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM quota_recommendation_history WHERE org_id = $1`, orgID)
	})

	var storedZero bool
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT current_used IS NOT NULL AND current_used = 0
		FROM quota_recommendation_history
		WHERE org_id = $1 AND namespace = $2 AND resource = 'pods'`,
		orgID, ns).Scan(&storedZero))
	assert.True(t, storedZero, "an observed zero-usage pods quota must store 0, not NULL")

	rows, err := ListQuotaRecommendationHistory(ctx, pool, orgID, cluster, ns, quotaName, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].CurrentUsed, "the history response must distinguish zero from not recorded")
	assert.Equal(t, int64(0), *rows[0].CurrentUsed)
}

// The readable side of the same contract: a row written before the fix (NULL)
// still scans as absent, so old data is not silently reinterpreted as zero.
func TestAppendQuotaRecommendationHistory_LegacyNullStaysAbsent(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-quota-zero-1070-legacy"
	cluster := "cdcdcdcd-1070-1070-1070-cdcdcdcdcdcd"
	const ns, quotaName = "ns-zero-legacy", "zero-quota-legacy"

	_, err := pool.Exec(ctx, `
		INSERT INTO quota_recommendation_history
			(org_id, cluster_uuid, namespace, quota_name, resource, recommendation_type, risk_level,
			 recommended_hard, current_hard, current_used, utilization_percent)
		VALUES ($1, $2::uuid, $3, $4, 'pods', 'tighten', 'medium', 4, 8, NULL, NULL)`,
		orgID, cluster, ns, quotaName)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM quota_recommendation_history WHERE org_id = $1`, orgID)
	})

	rows, err := ListQuotaRecommendationHistory(ctx, pool, orgID, cluster, ns, quotaName, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Nil(t, rows[0].CurrentUsed, "NULL keeps meaning not recorded")
}

func TestAppendClusterQuotaRecommendationHistory_ZeroUsageIsPersisted(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-crq-zero-1070"
	cluster := "efefefef-1070-1070-1070-efefefefefef"
	const quotaName = "crq-zero"

	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	rec := ClusterQuotaRec{
		OrgID:              orgID,
		ClusterUUID:        cluster,
		ClusterQuotaName:   quotaName,
		RecommendationType: QuotaRecTypeTighten,
		RiskLevel:          QuotaRiskMedium,
		Snapshot: ClusterQuotaSnapshot{
			PodsHard: 12,
			PodsUsed: KnownUsed(0),
		},
	}
	require.NoError(t, AppendClusterQuotaRecommendationHistory(ctx, pool, []ClusterQuotaRec{rec}))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM cluster_quota_recommendation_history WHERE org_id = $1`, orgID)
	})

	rows, err := ListClusterQuotaRecommendationHistory(ctx, pool, orgID, cluster, quotaName, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].CurrentUsed, "an observed zero-usage cluster quota must store 0, not NULL")
	assert.Equal(t, int64(0), *rows[0].CurrentUsed)
}
