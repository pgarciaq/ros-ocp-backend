package quota

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
)

// Task 8A RED: the pre-fix writers persist UsedValue.Value as a non-NULL zero
// for unknown input, omit used_semantics, and bypass the active-fence proof.
// Direct SQL must distinguish unknown (NULL), observed zero (0), and legacy
// marker-0 zero/NULL (unknown on reads).
func TestTask8AQuotaHistoryPresenceAndFence(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-task8a-ns-history"
	cluster := "8a000000-0000-0000-0000-000000000001"
	const ns, name = "ns-history", "quota-history"

	require.ErrorIs(t,
		AppendQuotaRecommendationHistory(ctx, pool, []QuotaRec{{
			OrgID: orgID, ClusterUUID: cluster, Namespace: ns, QuotaName: name,
			RecommendationType: QuotaRecTypeUnknown, RiskLevel: QuotaRiskUnknown,
			Snapshot: NamespaceQuotaSnapshot{PodsHard: 10, PodsUsed: UnknownUsed()},
		}}),
		pgfence.ErrFenceInactive,
		"namespace history must prove the active fence before writing")
	require.ErrorIs(t,
		PruneQuotaRecommendationHistory(ctx, pool),
		pgfence.ErrFenceInactive,
		"history pruning is also a fenced new-semantics write")

	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	recs := []QuotaRec{{
		OrgID: orgID, ClusterUUID: cluster, Namespace: ns, QuotaName: name,
		RecommendationType: QuotaRecTypeUnknown, RiskLevel: QuotaRiskUnknown,
		Snapshot: NamespaceQuotaSnapshot{
			CPURequestHardMC: 1000,
			CPURequestUsedMC: KnownUsed(0),
			PodsHard:         10,
			PodsUsed:         UnknownUsed(),
		},
	}}
	require.NoError(t, AppendQuotaRecommendationHistory(ctx, pool, recs))

	var semantics int16
	var cpuUsed, podsUsed *int64
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT used_semantics,
			MAX(current_used) FILTER (WHERE resource = 'cpu_request'),
			MAX(current_used) FILTER (WHERE resource = 'pods')
		FROM quota_recommendation_history
		WHERE org_id = $1 AND namespace = $2 AND quota_name = $3
		GROUP BY used_semantics`, orgID, ns, name).Scan(&semantics, &cpuUsed, &podsUsed))
	assert.Equal(t, int16(1), semantics)
	require.NotNil(t, cpuUsed, "observed zero must persist as SQL 0")
	assert.Zero(t, *cpuUsed)
	assert.Nil(t, podsUsed, "unknown used must persist as SQL NULL")

	rows, err := ListQuotaRecommendationHistory(ctx, pool, orgID, cluster, ns, name, 10)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	byResource := make(map[string]QuotaRecommendationHistoryRow, len(rows))
	for _, row := range rows {
		byResource[row.Resource] = row
	}
	require.NotNil(t, byResource["cpu_request"].CurrentUsed)
	assert.Zero(t, *byResource["cpu_request"].CurrentUsed)
	assert.Nil(t, byResource["pods"].CurrentUsed)
}

func TestTask8AHistoryLegacyMarkerZeroReadsUnknown(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-task8a-history-legacy"
	cluster := "8a000000-0000-0000-0000-000000000004"
	const ns, name = "legacy-ns", "legacy-quota"

	_, err := pool.Exec(ctx, `
		INSERT INTO quota_recommendation_history (
			org_id, cluster_uuid, namespace, quota_name, resource,
			recommendation_type, risk_level, current_hard, current_used,
			used_semantics, recorded_at
		) VALUES
			($1, $2::uuid, $3, $4, 'legacy-null', 'unknown', 'unknown', 1, NULL, 0, NOW()),
			($1, $2::uuid, $3, $4, 'legacy-zero', 'unknown', 'unknown', 1, 0, 0, NOW())`,
		orgID, cluster, ns, name)
	require.NoError(t, err)

	rows, err := ListQuotaRecommendationHistory(ctx, pool, orgID, cluster, ns, name, 10)
	require.NoError(t, err)
	byResource := make(map[string]QuotaRecommendationHistoryRow, len(rows))
	for _, row := range rows {
		byResource[row.Resource] = row
	}
	assert.Nil(t, byResource["legacy-null"].CurrentUsed)
	assert.Nil(t, byResource["legacy-zero"].CurrentUsed)

	// Marker-1 known zero is exercised through the production fenced writer;
	// the statement fence intentionally rejects a direct unauthenticated insert.
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	require.NoError(t, AppendQuotaRecommendationHistory(ctx, pool, []QuotaRec{{
		OrgID: orgID, ClusterUUID: cluster, Namespace: ns, QuotaName: name,
		RecommendationType: QuotaRecTypeOptimal, RiskLevel: QuotaRiskNone,
		Snapshot: NamespaceQuotaSnapshot{CPURequestHardMC: 1, CPURequestUsedMC: KnownUsed(0)},
	}}))
	rows, err = ListQuotaRecommendationHistory(ctx, pool, orgID, cluster, ns, name, 10)
	require.NoError(t, err)
	byResource = make(map[string]QuotaRecommendationHistoryRow, len(rows))
	for _, row := range rows {
		byResource[row.Resource] = row
	}
	require.NotNil(t, byResource["cpu_request"].CurrentUsed)
	assert.Zero(t, *byResource["cpu_request"].CurrentUsed)
}

func TestTask8AClusterHistoryLegacyMarkerZeroReadsUnknown(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-task8a-crq-history-legacy"
	cluster := "8a000000-0000-0000-0000-000000000005"
	const name = "legacy-crq"

	_, err := pool.Exec(ctx, `
		INSERT INTO cluster_quota_recommendation_history (
			org_id, cluster_uuid, cluster_quota_name, resource,
			recommendation_type, risk_level, current_hard, current_used,
			used_semantics, recorded_at
		) VALUES
			($1, $2::uuid, $3, 'legacy-null', 'unknown', 'unknown', 1, NULL, 0, NOW()),
			($1, $2::uuid, $3, 'legacy-zero', 'unknown', 'unknown', 1, 0, 0, NOW())`,
		orgID, cluster, name)
	require.NoError(t, err)

	rows, err := ListClusterQuotaRecommendationHistory(ctx, pool, orgID, cluster, name, 10)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	byResource := make(map[string]ClusterQuotaRecommendationHistoryRow, len(rows))
	for _, row := range rows {
		byResource[row.Resource] = row
	}
	assert.Nil(t, byResource["legacy-null"].CurrentUsed)
	assert.Nil(t, byResource["legacy-zero"].CurrentUsed,
		"legacy marker-0 zero is ambiguous and must not become an observed zero")
}

func TestTask8AClusterHistoryPresenceAndFence(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-task8a-crq-history"
	cluster := "8a000000-0000-0000-0000-000000000002"
	const name = "crq-history"

	require.ErrorIs(t,
		AppendClusterQuotaRecommendationHistory(ctx, pool, []ClusterQuotaRec{{
			OrgID: orgID, ClusterUUID: cluster, ClusterQuotaName: name,
			RecommendationType: QuotaRecTypeUnknown, RiskLevel: QuotaRiskUnknown,
			Snapshot: ClusterQuotaSnapshot{PodsHard: 10, PodsUsed: UnknownUsed()},
		}}),
		pgfence.ErrFenceInactive,
		"cluster history must prove the active fence before writing")
	require.ErrorIs(t,
		PruneClusterQuotaRecommendationHistory(ctx, pool),
		pgfence.ErrFenceInactive,
		"cluster history pruning is also a fenced new-semantics write")

	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	recs := []ClusterQuotaRec{{
		OrgID: orgID, ClusterUUID: cluster, ClusterQuotaName: name,
		RecommendationType: QuotaRecTypeUnknown, RiskLevel: QuotaRiskUnknown,
		Snapshot: ClusterQuotaSnapshot{
			MemoryRequestHardBytes: 2048,
			MemoryRequestUsedBytes: KnownUsed(0),
			PodsHard:               10,
			PodsUsed:               UnknownUsed(),
		},
	}}
	require.NoError(t, AppendClusterQuotaRecommendationHistory(ctx, pool, recs))

	var semantics int16
	var memUsed, podsUsed *int64
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT used_semantics,
			MAX(current_used) FILTER (WHERE resource = 'memory_request'),
			MAX(current_used) FILTER (WHERE resource = 'pods')
		FROM cluster_quota_recommendation_history
		WHERE org_id = $1 AND cluster_quota_name = $2
		GROUP BY used_semantics`, orgID, name).Scan(&semantics, &memUsed, &podsUsed))
	assert.Equal(t, int16(1), semantics)
	require.NotNil(t, memUsed)
	assert.Zero(t, *memUsed)
	assert.Nil(t, podsUsed)

	rows, err := ListClusterQuotaRecommendationHistory(ctx, pool, orgID, cluster, name, 10)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	byResource := make(map[string]ClusterQuotaRecommendationHistoryRow, len(rows))
	for _, row := range rows {
		byResource[row.Resource] = row
	}
	require.NotNil(t, byResource["memory_request"].CurrentUsed)
	assert.Zero(t, *byResource["memory_request"].CurrentUsed)
	assert.Nil(t, byResource["pods"].CurrentUsed)
}

func TestTask8AHistoryPruneUsesFenceAndKeepsRetention(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-task8a-history-prune"
	cluster := "8a000000-0000-0000-0000-000000000003"

	_, err := pool.Exec(ctx, `
		INSERT INTO quota_recommendation_history (
			org_id, cluster_uuid, namespace, quota_name, resource,
			recommendation_type, risk_level, recorded_at
		) VALUES
			($1, $2::uuid, 'ns', 'old', 'pods', 'optimal', 'none', NOW() - INTERVAL '91 days'),
			($1, $2::uuid, 'ns', 'new', 'pods', 'optimal', 'none', NOW() - INTERVAL '89 days')`,
		orgID, cluster)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO cluster_quota_recommendation_history (
			org_id, cluster_uuid, cluster_quota_name, resource,
			recommendation_type, risk_level, recorded_at
		) VALUES
			($1, $2::uuid, 'old', 'pods', 'optimal', 'none', NOW() - INTERVAL '91 days'),
			($1, $2::uuid, 'new', 'pods', 'optimal', 'none', NOW() - INTERVAL '89 days')`,
		orgID, cluster)
	require.NoError(t, err)

	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	require.NoError(t, PruneQuotaRecommendationHistory(ctx, pool))
	require.NoError(t, PruneClusterQuotaRecommendationHistory(ctx, pool))

	var oldNS, newNS, oldCRQ, newCRQ int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE quota_name = 'old'),
			COUNT(*) FILTER (WHERE quota_name = 'new')
		FROM quota_recommendation_history WHERE org_id = $1`, orgID).Scan(&oldNS, &newNS))
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE cluster_quota_name = 'old'),
			COUNT(*) FILTER (WHERE cluster_quota_name = 'new')
		FROM cluster_quota_recommendation_history WHERE org_id = $1`, orgID).Scan(&oldCRQ, &newCRQ))
	assert.Zero(t, oldNS)
	assert.Equal(t, 1, newNS)
	assert.Zero(t, oldCRQ)
	assert.Equal(t, 1, newCRQ)
}

func TestTask8AHistoryCurrentUsedJSONKeepsNullAndZero(t *testing.T) {
	zero := int64(0)
	for name, row := range map[string]any{
		"namespace": QuotaRecommendationHistoryRow{Resource: "pods", CurrentUsed: nil},
		"cluster":   ClusterQuotaRecommendationHistoryRow{Resource: "pods", CurrentUsed: &zero},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(row)
			require.NoError(t, err)
			assert.Contains(t, string(raw), `"current_used":`)
			if name == "namespace" {
				assert.Contains(t, string(raw), `"current_used":null`)
			} else {
				assert.Contains(t, string(raw), `"current_used":0`)
			}
		})
	}
}
