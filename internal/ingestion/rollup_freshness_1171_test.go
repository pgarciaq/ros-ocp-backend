package ingestion

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1171 (V21-LEG5-DATA-12): the four hosted-API rollup upserts assigned
// collected_at (or observed_at) straight from EXCLUDED, so a redelivery of an
// older snapshot overwrote a newer one — the rollup regressed in time and every
// downstream delta/p99 read the wrong window. Each writer now keeps the freshest
// snapshot (WHERE EXCLUDED.collected_at >= stored), while still refreshing on a
// same-instant re-emit (#1007's contract).
func TestRollupUpserts_KeepFreshestSnapshot(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	clusterUUID := testutil.TestClusterUUID
	month := testutil.RecentStart()
	monthStart := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	windowStart := monthStart.AddDate(0, 0, 3).Add(10 * time.Hour)
	windowEnd := windowStart.Add(time.Hour)

	older := windowEnd.Add(-30 * time.Minute)
	newer := windowEnd.Add(30 * time.Minute)

	require.NoError(t, EnsureAPITaxPartitionsForMonth(ctx, pool, monthStart))
	require.NoError(t, EnsureSLOPartitionsForMonth(ctx, pool, monthStart))
	require.NoError(t, EnsureNodepoolPartitionsForMonth(ctx, pool, monthStart))

	t.Run("hosted_api_tax_rollups", func(t *testing.T) {
		orgID := "org-fresh-apitax"
		t.Cleanup(func() {
			_, _ = pool.Exec(ctx, `DELETE FROM hosted_api_tax_rollups WHERE org_id = $1`, orgID)
		})

		row := APITaxRow{
			WebhookName: "wh-fresh", WindowStart: windowStart, WindowEnd: windowEnd,
			Le: math.Inf(1), BucketCount: 10, TotalCount: 100, HasTotal: true,
			CollectedAt: newer, Source: "kubernetes",
		}
		require.NoError(t, upsertAPITaxRow(ctx, pool, row, orgID, clusterUUID))

		stale := row
		stale.BucketCount = 99
		stale.CollectedAt = older
		require.NoError(t, upsertAPITaxRow(ctx, pool, stale, orgID, clusterUUID))

		var count int64
		var collectedAt time.Time
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT bucket_count, collected_at FROM hosted_api_tax_rollups
			WHERE org_id = $1 AND cluster_uuid = $2 AND webhook_name = 'wh-fresh'`,
			orgID, clusterUUID).Scan(&count, &collectedAt))
		assert.Equal(t, int64(10), count,
			"an older redelivery must not overwrite the fresher bucket (pre-fix: 99)")
		assert.True(t, collectedAt.Equal(newer), "the stored collected_at must stay the freshest, got %s", collectedAt)

		// Same instant: still a refresh (#1007).
		sameInstant := row
		sameInstant.BucketCount = 11
		require.NoError(t, upsertAPITaxRow(ctx, pool, sameInstant, orgID, clusterUUID))
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT bucket_count FROM hosted_api_tax_rollups
			WHERE org_id = $1 AND cluster_uuid = $2 AND webhook_name = 'wh-fresh'`,
			orgID, clusterUUID).Scan(&count))
		assert.Equal(t, int64(11), count, "a same-instant re-emit must still refresh the row")

		// Newer: replaces.
		fresher := row
		fresher.BucketCount = 12
		fresher.CollectedAt = newer.Add(time.Minute)
		require.NoError(t, upsertAPITaxRow(ctx, pool, fresher, orgID, clusterUUID))
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT bucket_count FROM hosted_api_tax_rollups
			WHERE org_id = $1 AND cluster_uuid = $2 AND webhook_name = 'wh-fresh'`,
			orgID, clusterUUID).Scan(&count))
		assert.Equal(t, int64(12), count, "a fresher snapshot must replace the stored one")
	})

	t.Run("hosted_api_bucket_rollups", func(t *testing.T) {
		orgID := "org-fresh-slo"
		t.Cleanup(func() {
			_, _ = pool.Exec(ctx, `DELETE FROM hosted_api_bucket_rollups WHERE org_id = $1`, orgID)
		})

		row := SLORow{
			HCClusterID: "hc-fresh", WindowStart: windowStart, WindowEnd: windowEnd,
			VerbGroup: "read", Le: math.Inf(1), BucketCount: 10,
			CollectedAt: newer, Source: "kubernetes",
		}
		require.NoError(t, upsertSLOBucketRow(ctx, pool, row, orgID, clusterUUID))

		stale := row
		stale.BucketCount = 99
		stale.CollectedAt = older
		require.NoError(t, upsertSLOBucketRow(ctx, pool, stale, orgID, clusterUUID))

		var count int64
		var collectedAt time.Time
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT bucket_count, collected_at FROM hosted_api_bucket_rollups
			WHERE org_id = $1 AND cluster_uuid = $2 AND hc_cluster_id = 'hc-fresh'`,
			orgID, clusterUUID).Scan(&count, &collectedAt))
		assert.Equal(t, int64(10), count,
			"an older redelivery must not overwrite the fresher bucket (pre-fix: 99)")
		assert.True(t, collectedAt.Equal(newer), "the stored collected_at must stay the freshest")

		// Same instant still refreshes.
		sameInstant := row
		sameInstant.BucketCount = 11
		require.NoError(t, upsertSLOBucketRow(ctx, pool, sameInstant, orgID, clusterUUID))
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT bucket_count FROM hosted_api_bucket_rollups
			WHERE org_id = $1 AND cluster_uuid = $2 AND hc_cluster_id = 'hc-fresh'`,
			orgID, clusterUUID).Scan(&count))
		assert.Equal(t, int64(11), count)
	})

	t.Run("hosted_nodepool_rollups", func(t *testing.T) {
		orgID := "org-fresh-nodepool"
		t.Cleanup(func() {
			_, _ = pool.Exec(ctx, `DELETE FROM hosted_nodepool_rollups WHERE org_id = $1`, orgID)
		})

		row := NodepoolRow{
			HCClusterID: "hc-fresh", PoolName: "pool-a",
			WindowStart: windowStart, WindowEnd: windowEnd,
			SpecReplicas: 3, StatusReplicas: 3, Autoscaling: "false",
			CollectedAt: newer, Source: "kubernetes",
		}
		require.NoError(t, upsertNodepoolRow(ctx, pool, row, orgID, clusterUUID))

		stale := row
		stale.SpecReplicas = 99
		stale.CollectedAt = older
		require.NoError(t, upsertNodepoolRow(ctx, pool, stale, orgID, clusterUUID))

		var replicas int64
		var collectedAt time.Time
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT spec_replicas, collected_at FROM hosted_nodepool_rollups
			WHERE org_id = $1 AND cluster_uuid = $2 AND pool_name = 'pool-a'`,
			orgID, clusterUUID).Scan(&replicas, &collectedAt))
		assert.Equal(t, int64(3), replicas,
			"an older redelivery must not overwrite the fresher replica count (pre-fix: 99)")
		assert.True(t, collectedAt.Equal(newer), "the stored collected_at must stay the freshest")
	})

	// hosted_worker_pressure's guard is inert TODAY: its only caller passes
	// observedAt == windowEnd, and window_end is part of the conflict key, so
	// a second write for one key always carries the same observed_at. The test
	// pins the statement's rule so a future caller with a real observation
	// clock inherits it (#1171 S18-03).
	t.Run("hosted_worker_pressure", func(t *testing.T) {
		orgID := "org-fresh-pressure"
		t.Cleanup(func() {
			_, _ = pool.Exec(ctx, `DELETE FROM hosted_worker_pressure WHERE org_id = $1`, orgID)
		})

		require.NoError(t, UpsertWorkerPressureDerived(ctx, pool, orgID, clusterUUID,
			"hc-fresh", windowStart, windowEnd, true, 100.0, []string{"12"}, newer))

		require.NoError(t, UpsertWorkerPressureDerived(ctx, pool, orgID, clusterUUID,
			"hc-fresh", windowStart, windowEnd, false, 10.0, nil, older))

		var pressured bool
		var coverage float64
		var observedAt time.Time
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT pressured, coverage_pct, observed_at FROM hosted_worker_pressure
			WHERE org_id = $1 AND cluster_uuid = $2 AND hc_cluster_id = 'hc-fresh'`,
			orgID, clusterUUID).Scan(&pressured, &coverage, &observedAt))
		assert.True(t, pressured,
			"an older observation must not overwrite the fresher pressure verdict (pre-fix: false)")
		assert.InDelta(t, 100.0, coverage, 0.01)
		assert.True(t, observedAt.Equal(newer), "the stored observed_at must stay the freshest")
	})
}
