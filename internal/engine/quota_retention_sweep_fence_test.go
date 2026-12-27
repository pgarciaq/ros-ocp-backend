package engine_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins"
	clusterquotaplugin "github.com/redhatinsights/ros-ocp-backend/internal/plugins/cluster-quota"
	quotaplugin "github.com/redhatinsights/ros-ocp-backend/internal/plugins/quota"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
)

// #1233 Task 6: a fenced quota retention failure must not skip later
// production plugins. The pre-fix behavior this excludes is aborting the
// retention sweep on the first provider error, leaving every lower-priority
// plugin's tables unswept. Production plugins are loaded here so the
// namespace plugin (priority 90) runs after quota (35) and cluster-quota (36)
// with the fence still inactive.
func TestRunRetentionSweep_ContinuesAfterFencedQuotaPluginFailure(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	old := time.Now().UTC().AddDate(0, -8, 0)
	monthStart := time.Date(old.Year(), old.Month(), 1, 0, 0, 0, 0, time.UTC)
	monthEnd := monthStart.AddDate(0, 1, 0)
	partName := fmt.Sprintf("daily_namespace_digests_%s", monthStart.Format("200601"))
	_, err := pool.Exec(ctx, fmt.Sprintf(
		`CREATE TABLE IF NOT EXISTS %s PARTITION OF daily_namespace_digests FOR VALUES FROM ('%s') TO ('%s')`,
		partName, monthStart.Format("2006-01-02"), monthEnd.Format("2006-01-02"),
	))
	require.NoError(t, err)
	require.Contains(t, listChildPartitions(t, ctx, pool, "daily_namespace_digests"), partName)

	err = engine.RunRetentionSweep(ctx, pool, 6)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "retention plugin quota")
	assert.Contains(t, err.Error(), "retention plugin cluster-quota")
	assert.Contains(t, err.Error(), "quota used writer fence is inactive")

	assert.NotContains(t, listChildPartitions(t, ctx, pool, "daily_namespace_digests"), partName,
		"namespace retention (priority 90) must run after the fenced quota failures")
}

func retentionFenceCount(t *testing.T, ctx context.Context, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var count int
	require.NoError(t, pool.QueryRow(ctx, query, args...).Scan(&count))
	return count
}

// TestQuotaRetentionSweepRequiresFence is the Task 3 ownership contract: both
// quota plugins are physical deletion owners, but post-activation deletion
// requires the same transaction-local attestation as every other writer. The
// mutation check is removing RequireActiveTx from either plugin: the inactive
// call below then succeeds and deletes rows.
func TestQuotaRetentionSweepRequiresFence(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-quota-retention-fence"
	cluster := testutil.TestClusterUUID
	old := time.Now().UTC().AddDate(0, -8, 0)
	young := time.Now().UTC()
	cutoff := time.Now().UTC().AddDate(0, -6, 0)

	// Seed marker-0 rows while the fence is inactive, exactly as the expand
	// phase permits. Both an old row and a young row exist in every table so
	// the test also proves the cutoff is preserved.
	_, err := pool.Exec(ctx, `
		INSERT INTO quota_recommendation_sets
			(org_id, cluster_uuid, namespace, quota_name, last_observed_at)
		VALUES ($1, $2::uuid, 'ns-old', 'quota-old', $3),
			   ($1, $2::uuid, 'ns-young', 'quota-young', $4)`,
		orgID, cluster, old, young)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO quota_recommendation_history
			(org_id, cluster_uuid, namespace, quota_name, resource,
			 recommendation_type, risk_level, recorded_at)
		VALUES ($1, $2::uuid, 'ns-old', 'quota-old', 'cpu_request', 'none', 'none', $3),
			   ($1, $2::uuid, 'ns-young', 'quota-young', 'cpu_request', 'none', 'none', $4)`,
		orgID, cluster, old, young)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO cluster_quota_recommendation_sets
			(org_id, cluster_uuid, cluster_quota_name, updated_at)
		VALUES ($1, $2::uuid, 'crq-old', $3),
			   ($1, $2::uuid, 'crq-young', $4)`,
		orgID, cluster, old, young)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO cluster_quota_recommendation_history
			(org_id, cluster_uuid, cluster_quota_name, resource,
			 recommendation_type, risk_level, recorded_at)
		VALUES ($1, $2::uuid, 'crq-old', 'cpu_request', 'none', 'none', $3),
			   ($1, $2::uuid, 'crq-young', 'cpu_request', 'none', 'none', $4)`,
		orgID, cluster, old, young)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO daily_cluster_quota_digests
			(org_id, cluster_uuid, cluster_quota_name, report_date, created_at)
		VALUES ($1, $2::uuid, 'crq-old', DATE '2026-01-01', $3),
			   ($1, $2::uuid, 'crq-young', DATE '2026-12-01', $4)`,
		orgID, cluster, old, young)
	require.NoError(t, err)

	quota := &quotaplugin.QuotaPlugin{}
	clusterQuota := &clusterquotaplugin.ClusterQuotaPlugin{}

	// Inactive: both plugin sweeps fail before touching a row. A plugin that
	// drops RequireActiveTx and runs the deletes directly would succeed here
	// because the fence is still inactive (old DML is allowed).
	err = quota.SweepRetention(ctx, pool, cutoff)
	require.Error(t, err)
	assert.True(t, errors.Is(err, pgfence.ErrFenceInactive), "quota: %v", err)
	err = clusterQuota.SweepRetention(ctx, pool, cutoff)
	require.Error(t, err)
	assert.True(t, errors.Is(err, pgfence.ErrFenceInactive), "cluster-quota: %v", err)

	assert.Equal(t, 2, retentionFenceCount(t, ctx, pool,
		`SELECT count(*) FROM quota_recommendation_sets WHERE org_id=$1`, orgID))
	assert.Equal(t, 2, retentionFenceCount(t, ctx, pool,
		`SELECT count(*) FROM quota_recommendation_history WHERE org_id=$1`, orgID))
	assert.Equal(t, 2, retentionFenceCount(t, ctx, pool,
		`SELECT count(*) FROM cluster_quota_recommendation_sets WHERE org_id=$1`, orgID))
	assert.Equal(t, 2, retentionFenceCount(t, ctx, pool,
		`SELECT count(*) FROM cluster_quota_recommendation_history WHERE org_id=$1`, orgID))
	assert.Equal(t, 2, retentionFenceCount(t, ctx, pool,
		`SELECT count(*) FROM daily_cluster_quota_digests WHERE org_id=$1`, orgID))

	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	require.NoError(t, quota.SweepRetention(ctx, pool, cutoff))
	require.NoError(t, clusterQuota.SweepRetention(ctx, pool, cutoff))

	// Old rows are physically deleted by their owning plugin; young rows and
	// the other plugin's tables are untouched.
	assert.Equal(t, 1, retentionFenceCount(t, ctx, pool,
		`SELECT count(*) FROM quota_recommendation_sets WHERE org_id=$1 AND namespace='ns-young'`, orgID))
	assert.Equal(t, 1, retentionFenceCount(t, ctx, pool,
		`SELECT count(*) FROM quota_recommendation_history WHERE org_id=$1 AND namespace='ns-young'`, orgID))
	assert.Equal(t, 1, retentionFenceCount(t, ctx, pool,
		`SELECT count(*) FROM cluster_quota_recommendation_sets WHERE org_id=$1 AND cluster_quota_name='crq-young'`, orgID))
	assert.Equal(t, 1, retentionFenceCount(t, ctx, pool,
		`SELECT count(*) FROM cluster_quota_recommendation_history WHERE org_id=$1 AND cluster_quota_name='crq-young'`, orgID))
	assert.Equal(t, 1, retentionFenceCount(t, ctx, pool,
		`SELECT count(*) FROM daily_cluster_quota_digests WHERE org_id=$1 AND cluster_quota_name='crq-young'`, orgID))
}
