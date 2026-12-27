package ingestion

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
)

// #1233 Task 3/6: staging cleanup and the stale sweep are processor-owned
// writes. They use the same transaction-local fence attestation as the digest
// writers, but the staging table itself deliberately has no DML trigger (T3):
// direct staging DML stays valid after activation.

func qupSeedStagingRow(
	t *testing.T, ctx context.Context, pool *pgxpool.Pool, runID, manifestID, orgID, cluster, ns string,
	createdAt time.Time,
) {
	t.Helper()
	_, err := pool.Exec(ctx, `
		INSERT INTO namespace_metric_samples_staging (
			run_id, manifest_id, org_id, cluster_uuid, namespace, bucket_date,
			schedule_type, interval_start, created_at
		) VALUES ($1, $2, $3, $4::uuid, $5, $6, 'all_hours', $7, $8)`,
		runID, manifestID, orgID, cluster, ns,
		time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC), createdAt)
	require.NoError(t, err)
}

func qupStagingCount(t *testing.T, ctx context.Context, pool *pgxpool.Pool, runID string) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FROM namespace_metric_samples_staging WHERE run_id = $1`, runID).Scan(&n))
	return n
}

func TestNamespaceStagingDeletesRequireFence(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-qup-staging-fence"
	cluster := testutil.TestClusterUUID
	old := time.Now().UTC().Add(-48 * time.Hour)
	runID := uuid.NewString()
	staleRunID := uuid.NewString()

	// Seed in the expand phase. Staging has no DML trigger, so these rows
	// remain directly readable and writable before and after activation.
	qupSeedStagingRow(t, ctx, pool, runID, "manifest-a", orgID, cluster, "ns-run", time.Now().UTC())
	qupSeedStagingRow(t, ctx, pool, staleRunID, "manifest-b", orgID, cluster, "ns-stale", old)

	err := deleteStagedNamespaceRun(ctx, pool, runID)
	require.Error(t, err)
	assert.True(t, errors.Is(err, pgfence.ErrFenceInactive), "run delete: %v", err)
	err = sweepStaleNamespaceSamples(ctx, pool)
	require.Error(t, err)
	assert.True(t, errors.Is(err, pgfence.ErrFenceInactive), "stale sweep: %v", err)
	assert.Equal(t, 1, qupStagingCount(t, ctx, pool, runID))
	assert.Equal(t, 1, qupStagingCount(t, ctx, pool, staleRunID))

	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

	// T3 deliberately removed the staging DML trigger and activation lock:
	// old-shape staging traffic stays valid after activation. Assert the
	// rejection mechanism is absent rather than preserving the prototype
	// behavior the migration contract excludes.
	_, err = pool.Exec(ctx, `
		INSERT INTO namespace_metric_samples_staging (
			run_id, manifest_id, org_id, cluster_uuid, namespace, bucket_date,
			schedule_type, interval_start
		) VALUES ($1, 'manifest-post-activation', $2, $3::uuid, 'ns-post-activation',
			DATE '2026-11-07', 'all_hours', TIMESTAMPTZ '2026-11-07 00:00:00+00')`,
		uuid.NewString(), orgID, cluster)
	require.NoError(t, err, "staging has no statement/row guard after T3")
	_, err = pool.Exec(ctx, `
		DELETE FROM namespace_metric_samples_staging
		WHERE manifest_id = 'manifest-post-activation'`)
	require.NoError(t, err, "staging remains directly writable after activation")

	require.NoError(t, deleteStagedNamespaceRun(ctx, pool, runID))
	require.NoError(t, sweepStaleNamespaceSamples(ctx, pool))
	assert.Equal(t, 0, qupStagingCount(t, ctx, pool, runID))
	assert.Equal(t, 0, qupStagingCount(t, ctx, pool, staleRunID))
}

func TestNamespaceCleanupStagedRunRequiresFence(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-qup-staging-cleanup"
	cluster := testutil.TestClusterUUID
	runID := uuid.NewString()
	qupSeedStagingRow(t, ctx, pool, runID, "manifest-cleanup", orgID, cluster, "ns-cleanup", time.Now().UTC())

	batch := &NamespaceDigestBatch{
		pool:        pool,
		orgID:       orgID,
		clusterUUID: cluster,
		runID:       runID,
	}
	batch.cleanupStagedRun(ctx)
	assert.Equal(t, 1, qupStagingCount(t, ctx, pool, runID),
		"cleanup must fail closed while the fence is inactive")

	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	batch.cleanupStagedRun(ctx)
	assert.Equal(t, 0, qupStagingCount(t, ctx, pool, runID),
		"cleanup must delete its run once the fence is active")
}
