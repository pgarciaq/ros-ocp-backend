package ingestion

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// qupExplainCaptureTx intercepts the production writer's Exec without
// reconstructing its SQL. EXPLAIN ANALYZE executes the statement, including
// conflict handling and triggers; the caller rolls the transaction back.
type qupExplainCaptureTx struct {
	pgx.Tx
	plans []string
}

func (tx *qupExplainCaptureTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	rows, err := tx.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+sql, args...)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer rows.Close()

	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return pgconn.CommandTag{}, err
		}
		plan.WriteString(line)
		plan.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	tx.plans = append(tx.plans, plan.String())
	return pgconn.CommandTag{}, nil
}

// TestQuotaDigestUpsertExplain captures plans for the actual namespace and
// cluster production upserts on their conflict-update paths. Plans are
// evidence only; no timing assertion belongs in this test.
func TestQuotaDigestUpsertExplain(t *testing.T) {
	ctx := context.Background()
	day := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)

	t.Run("namespace conflict update", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		orgID := "org-qup-explain-ns"
		cluster := uuid.NewString()
		qupSeedNamespaceLegacy(t, ctx, pool, orgID, cluster, "ns-a", day,
			[7]*int64{qupPtr(10), qupPtr(0), nil, qupPtr(20), qupPtr(30), nil, qupPtr(0)})
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

		agg := &namespaceQuotaDigestAgg{key: namespaceQuotaDigestKey{
			orgID: orgID, clusterUUID: cluster, namespace: "ns-a", quotaName: "quota-a", reportDate: day,
		}}
		qupSetNamespaceUsed(agg, [7]quota.UsedValue{
			quota.KnownUsed(0), quota.KnownUsed(7), quota.KnownUsed(9),
			quota.KnownUsed(25), quota.KnownUsed(20), quota.KnownUsed(0), quota.KnownUsed(0),
		}, qupAllUsedMask())

		tx, err := beginQuotaUsedWriteTx(ctx, pool)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		capture := &qupExplainCaptureTx{Tx: tx}
		require.NoError(t, writeNamespaceQuotaDigest(ctx, capture, agg))
		require.Len(t, capture.plans, 1)
		require.Contains(t, capture.plans[0], "Insert on daily_namespace_quota_digests")
		require.Contains(t, capture.plans[0], "Conflict Arbiter")
		t.Logf("namespace upsert EXPLAIN (ANALYZE, BUFFERS):\n%s", capture.plans[0])
	})

	t.Run("cluster conflict update", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		orgID := "org-qup-explain-cl"
		cluster := uuid.NewString()
		qupSeedClusterLegacy(t, ctx, pool, orgID, cluster, "crq-a", day,
			[7]*int64{qupPtr(11), qupPtr(0), nil, qupPtr(21), qupPtr(31), nil, qupPtr(0)})
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

		agg := &clusterQuotaDigestAgg{key: clusterQuotaDigestKey{
			orgID: orgID, clusterUUID: cluster, clusterQuotaName: "crq-a", reportDate: day,
		}}
		qupSetClusterUsed(agg, [7]quota.UsedValue{
			quota.KnownUsed(1), quota.KnownUsed(8), quota.KnownUsed(10),
			quota.KnownUsed(26), quota.KnownUsed(21), quota.KnownUsed(0), quota.KnownUsed(0),
		}, qupAllUsedMask())

		tx, err := beginQuotaUsedWriteTx(ctx, pool)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		capture := &qupExplainCaptureTx{Tx: tx}
		require.NoError(t, writeClusterQuotaDigest(ctx, capture, agg))
		require.Len(t, capture.plans, 1)
		require.Contains(t, capture.plans[0], "Insert on daily_cluster_quota_digests")
		require.Contains(t, capture.plans[0], "Conflict Arbiter")
		t.Logf("cluster upsert EXPLAIN (ANALYZE, BUFFERS):\n%s", capture.plans[0])
	})
}
