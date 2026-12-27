package engine

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/quota"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

func t4DisableSavings(t *testing.T) {
	t.Helper()
	t.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", "false")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
}

func t4Int64(v int64) *int64 { return &v }

func t4InsertLegacyNamespaceCurrent(
	t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, namespace string, hard, used int64,
) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO quota_recommendation_sets (
			org_id, cluster_uuid, namespace, quota_name,
			cpu_request_hard_millicores, cpu_request_used_millicores,
			memory_request_hard_bytes, memory_request_used_bytes,
			estimated_savings_cents, currency, recommendation_type, risk_level,
			last_observed_at, updated_at
		) VALUES ($1, $2::uuid, $3, $4, $5, $6, $7, $8, 1234, 'USD', 'tighten', 'low', now(), now())`,
		orgID, clusterUUID, namespace, "quota-a", hard, used, hard*10, used*10)
	require.NoError(t, err)
}

func t4InsertLegacyClusterCurrent(
	t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, name string, hard, used int64,
) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO cluster_quota_recommendation_sets (
			org_id, cluster_uuid, cluster_quota_name, namespaces,
			cpu_request_hard, cpu_request_used,
			memory_request_hard, memory_request_used,
			estimated_savings_cents, recommendation_type, risk_level, updated_at
		) VALUES ($1, $2::uuid, $3, 'ns-a', $4, $5, $6, $7, 4321, 'tighten', 'low', now())`,
		orgID, clusterUUID, name, hard, used, hard*10, used*10)
	require.NoError(t, err)
}

func t4SeedNamespaceDigest(
	t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, namespace string,
	day time.Time, hard, used *int64, mask int16,
) {
	t.Helper()
	testutil.SeedNamespaceQuotaDigestPresenceV1(t, pool, testutil.NamespaceQuotaDigestRow{
		OrgID: orgID, ClusterUUID: clusterUUID, Namespace: namespace, QuotaName: "quota-a",
		ReportDate: day, CPURequestHard: hard, CPURequestUsed: used,
		UsedSemantics: 1, UsedInputMask: mask,
	})
}

func t4SeedClusterDigest(
	t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, name string,
	day time.Time, hard, used *int64, mask int16,
) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, pgfenceRequireActiveTxForTest(ctx, tx))
	_, err = tx.Exec(ctx, `
		INSERT INTO daily_cluster_quota_digests (
			org_id, cluster_uuid, cluster_quota_name, report_date,
			cpu_request_hard, cpu_request_used, namespaces,
			used_semantics, used_input_mask
		) VALUES ($1, $2::uuid, $3, $4, $5, $6, 'ns-a', 1, $7)`,
		orgID, clusterUUID, name, day, hard, used, mask)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
}

func pgfenceRequireActiveTxForTest(ctx context.Context, tx pgx.Tx) error {
	return pgfence.RequireActiveTx(ctx, tx)
}

func TestTask7LatestDigestWithoutHardLimitsIsAuthoritative(t *testing.T) {
	t4DisableSavings(t)
	_, pool := newQuotaUsedMigrationDB(t)
	orgID, clusterUUID := "org-t4-latest", uuid.NewString()
	day1 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	day2 := day1.AddDate(0, 0, 1)

	// Presence-v1 writes require the active fence; seed both versions after
	// activation so the all-hard-NULL row is unambiguously the latest.
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	t4SeedNamespaceDigest(t, pool, orgID, clusterUUID, "ns-latest", day1, t4Int64(1000), t4Int64(100), 1)
	t4SeedNamespaceDigest(t, pool, orgID, clusterUUID, "ns-latest", day2, nil, nil, 0)
	t4SeedClusterDigest(t, pool, orgID, clusterUUID, "crq-latest", day1, t4Int64(2000), t4Int64(200), 1)
	t4SeedClusterDigest(t, pool, orgID, clusterUUID, "crq-latest", day2, nil, nil, 0)

	ns, err := quota.QueryLatestNamespaceQuotaSnapshots(context.Background(), pool, orgID, clusterUUID)
	require.NoError(t, err)
	require.Len(t, ns, 1)
	assert.False(t, ns[0].HasHardLimits(), "latest all-hard-NULL digest must replace older hard state")
	assert.False(t, ns[0].CPURequestUsedMC.Known)

	cl, err := quota.QueryLatestClusterQuotaSnapshots(context.Background(), pool, orgID, clusterUUID)
	require.NoError(t, err)
	require.Len(t, cl, 1)
	assert.False(t, cl[0].HasHardLimits())

	roster := mustRoster(t, "ns-latest")
	explicit, err := quota.QueryNamespaceQuotaSnapshotsForNamespaces(context.Background(), pool, orgID, clusterUUID, roster)
	require.NoError(t, err)
	require.Len(t, explicit, 1)
	assert.False(t, explicit[0].HasHardLimits(), "explicit roster must not prefilter no-hard rows")
	all, err := quota.QueryNamespaceQuotaSnapshotsForNamespaces(context.Background(), pool, orgID, clusterUUID, allRoster(t))
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.False(t, all[0].HasHardLimits(), "all roster must not prefilter no-hard rows")
}

func TestQuotaNormalRunRepairsStaleCurrent(t *testing.T) {
	t4DisableSavings(t)
	_, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()
	orgID, clusterUUID := "org-t4-ns", uuid.NewString()
	otherOrg, otherCluster := "org-t4-other", uuid.NewString()
	day := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)

	// Current rows are seeded in the legacy shape before activation. One has
	// no authority at all; the other has a newer all-hard-NULL digest.
	t4InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-missing", 900, 90)
	t4InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-nohard", 800, 80)
	t4InsertLegacyNamespaceCurrent(t, pool, otherOrg, otherCluster, "ns-other", 700, 70)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

	t4SeedNamespaceDigest(t, pool, orgID, clusterUUID, "ns-nohard", day, nil, nil, 0)
	t4SeedNamespaceDigest(t, pool, orgID, clusterUUID, "ns-healthy", day, t4Int64(1000), t4Int64(100), 1)
	require.NoError(t, RunQuotaRecommendations(ctx, pool, orgID, clusterUUID))

	var hard, used *int64
	var semantics, mask int16
	var recType, risk string
	var complete bool
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_hard_millicores, cpu_request_used_millicores,
			used_semantics, used_input_mask, recommendation_type, risk_level, capacity_complete
		FROM quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND namespace='ns-missing' AND quota_name='quota-a'`,
		orgID, clusterUUID).Scan(&hard, &used, &semantics, &mask, &recType, &risk, &complete))
	require.NotNil(t, hard)
	assert.Equal(t, int64(900), *hard, "missing authority preserves stored hard")
	assert.Nil(t, used, "missing authority clears used")
	assert.Equal(t, int16(1), semantics)
	assert.NotZero(t, mask&1, "hard>0 infers CPU-request applicability")
	assert.Equal(t, "unknown", recType)
	assert.Equal(t, "unknown", risk)
	assert.False(t, complete)

	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_hard_millicores, cpu_request_used_millicores,
			used_semantics, used_input_mask, recommendation_type, risk_level, capacity_complete
		FROM quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND namespace='ns-nohard' AND quota_name='quota-a'`,
		orgID, clusterUUID).Scan(&hard, &used, &semantics, &mask, &recType, &risk, &complete))
	assert.Nil(t, hard, "newer all-hard-NULL digest clears hard")
	assert.Nil(t, used)
	assert.Zero(t, mask)
	assert.Equal(t, "unknown", recType)
	assert.False(t, complete)

	var healthy, syntheticHistory, genuineHistory, otherRows int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND namespace='ns-healthy'`, orgID, clusterUUID).Scan(&healthy))
	assert.Equal(t, 1, healthy)
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM quota_recommendation_history
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND namespace IN ('ns-missing','ns-nohard')`,
		orgID, clusterUUID).Scan(&syntheticHistory))
	assert.Zero(t, syntheticHistory, "synthetic repair must never append history")
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM quota_recommendation_history
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND namespace='ns-healthy'`,
		orgID, clusterUUID).Scan(&genuineHistory))
	assert.NotZero(t, genuineHistory, "genuine current writes append history in the same transaction")
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid`, otherOrg, otherCluster).Scan(&otherRows))
	assert.Equal(t, 1, otherRows, "cross-tenant current rows are untouched")
}

func TestClusterQuotaNormalRunRepairsStaleCurrent(t *testing.T) {
	t4DisableSavings(t)
	_, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()
	orgID, clusterUUID := "org-t4-crq", uuid.NewString()
	day := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)

	t4InsertLegacyClusterCurrent(t, pool, orgID, clusterUUID, "crq-missing", 900, 90)
	t4InsertLegacyClusterCurrent(t, pool, orgID, clusterUUID, "crq-nohard", 800, 80)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

	t4SeedClusterDigest(t, pool, orgID, clusterUUID, "crq-nohard", day, nil, nil, 0)
	t4SeedClusterDigest(t, pool, orgID, clusterUUID, "crq-healthy", day, t4Int64(1000), t4Int64(100), 1)
	require.NoError(t, RunClusterQuotaRecommendations(ctx, pool, orgID, clusterUUID))

	var hard, used *int64
	var semantics, mask int16
	var recType, risk string
	var complete bool
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_hard, cpu_request_used,
			used_semantics, used_input_mask, recommendation_type, risk_level, capacity_complete
		FROM cluster_quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name='crq-missing'`,
		orgID, clusterUUID).Scan(&hard, &used, &semantics, &mask, &recType, &risk, &complete))
	require.NotNil(t, hard)
	assert.Equal(t, int64(900), *hard)
	assert.Nil(t, used)
	assert.Equal(t, int16(1), semantics)
	assert.NotZero(t, mask&1)
	assert.Equal(t, "unknown", recType)
	assert.False(t, complete)

	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_hard, cpu_request_used,
			used_semantics, used_input_mask, recommendation_type, risk_level, capacity_complete
		FROM cluster_quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name='crq-nohard'`,
		orgID, clusterUUID).Scan(&hard, &used, &semantics, &mask, &recType, &risk, &complete))
	assert.Nil(t, hard)
	assert.Nil(t, used)
	assert.Zero(t, mask)
	assert.Equal(t, "unknown", recType)

	var syntheticHistory, genuineHistory, healthy int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM cluster_quota_recommendation_history
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name IN ('crq-missing','crq-nohard')`,
		orgID, clusterUUID).Scan(&syntheticHistory))
	assert.Zero(t, syntheticHistory)
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM cluster_quota_recommendation_history
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name='crq-healthy'`,
		orgID, clusterUUID).Scan(&genuineHistory))
	assert.NotZero(t, genuineHistory)
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM cluster_quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name='crq-healthy'`,
		orgID, clusterUUID).Scan(&healthy))
	assert.Equal(t, 1, healthy)
}

func mustRoster(t *testing.T, raw string) libquota.NamespaceRoster {
	t.Helper()
	return libquota.ParseNamespaceRoster(raw)
}

func allRoster(t *testing.T) libquota.NamespaceRoster {
	t.Helper()
	return libquota.ParseNamespaceRoster("")
}

func TestQuotaNormalRunStaleOnlyRepairsWithoutGenuine(t *testing.T) {
	t4DisableSavings(t)
	ctx := context.Background()

	t.Run("namespace", func(t *testing.T) {
		_, pool := newQuotaUsedMigrationDB(t)
		orgID, clusterUUID := "org-t4-stale-only-ns", uuid.NewString()
		t4InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-stale", 900, 90)
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
		require.NoError(t, RunQuotaRecommendations(ctx, pool, orgID, clusterUUID))

		var used *int64
		var semantics, mask int16
		var recType string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT cpu_request_used_millicores, used_semantics, used_input_mask, recommendation_type
			FROM quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid AND namespace='ns-stale' AND quota_name='quota-a'`,
			orgID, clusterUUID).Scan(&used, &semantics, &mask, &recType))
		assert.Nil(t, used)
		assert.Equal(t, int16(1), semantics)
		assert.NotZero(t, mask&1)
		assert.Equal(t, "unknown", recType)
		var history int
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM quota_recommendation_history
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&history))
		assert.Zero(t, history)
	})

	t.Run("cluster", func(t *testing.T) {
		_, pool := newQuotaUsedMigrationDB(t)
		orgID, clusterUUID := "org-t4-stale-only-crq", uuid.NewString()
		t4InsertLegacyClusterCurrent(t, pool, orgID, clusterUUID, "crq-stale", 900, 90)
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
		require.NoError(t, RunClusterQuotaRecommendations(ctx, pool, orgID, clusterUUID))

		var used *int64
		var semantics, mask int16
		var recType string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT cpu_request_used, used_semantics, used_input_mask, recommendation_type
			FROM cluster_quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name='crq-stale'`,
			orgID, clusterUUID).Scan(&used, &semantics, &mask, &recType))
		assert.Nil(t, used)
		assert.Equal(t, int16(1), semantics)
		assert.NotZero(t, mask&1)
		assert.Equal(t, "unknown", recType)
		var history int
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM cluster_quota_recommendation_history
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&history))
		assert.Zero(t, history)
	})
}
