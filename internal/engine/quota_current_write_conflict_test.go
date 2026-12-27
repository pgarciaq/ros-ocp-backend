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

	"github.com/redhatinsights/ros-ocp-backend/internal/engine/quota"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

func t4AttestedDeleteNamespace(t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, namespace, quotaName string) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `SELECT set_config('ros.quota_used_writer', 'v1', TRUE)`)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `
		DELETE FROM quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND namespace=$3 AND quota_name=$4`,
		orgID, clusterUUID, namespace, quotaName)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
}

func t4AttestedDeleteCluster(t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, name string) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `SELECT set_config('ros.quota_used_writer', 'v1', TRUE)`)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `
		DELETE FROM cluster_quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name=$3`,
		orgID, clusterUUID, name)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
}

func t4NamespaceConflictRec(
	orgID, clusterUUID, namespace, quotaName, kind string,
	current []quota.NamespaceQuotaCurrentState,
) libquota.QuotaRec {
	if kind == "synthetic" {
		return quota.RepairNamespaceQuotaMissingAuthority(
			orgID, clusterUUID, current[0], libquota.DefaultQuotaRecConfig(),
		)
	}
	snap := libquota.NamespaceQuotaSnapshot{
		Namespace: namespace, QuotaName: quotaName,
		CPURequestHardMC: 1000, CPURequestUsedMC: libquota.KnownUsed(100),
		UsedSemantics: libquota.UsedSemanticsPresenceV1,
		UsedInput:     libquota.UsedInputCPURequest,
	}
	return libquota.ComputeQuotaRecommendation(orgID, clusterUUID, snap,
		libquota.ContainerQuotaAggregate{
			Initialized: true, Known: libquota.UsedInputCPURequest, CPURequestSumMC: 100,
		}, libquota.DefaultQuotaRecConfig())
}

func t4ClusterConflictRec(
	orgID, clusterUUID, name, kind string,
	current []quota.ClusterQuotaCurrentState,
) libquota.ClusterQuotaRec {
	if kind == "synthetic" {
		return quota.RepairClusterQuotaMissingAuthority(
			orgID, clusterUUID, current[0], libquota.DefaultQuotaRecConfig(),
		)
	}
	snap := libquota.ClusterQuotaSnapshot{
		ClusterQuotaName: name, Namespaces: "ns-a",
		CPURequestHardMC: 2000, CPURequestUsedMC: libquota.KnownUsed(200),
		UsedSemantics: libquota.UsedSemanticsPresenceV1,
		UsedInput:     libquota.UsedInputCPURequest,
	}
	return libquota.ComputeClusterQuotaRecommendation(orgID, clusterUUID, snap,
		libquota.NamespaceQuotaClusterAggregate{
			Initialized: true, Known: libquota.UsedInputCPURequest, CPURequestRecommendedMC: 100,
		}, libquota.DefaultQuotaRecConfig())
}

func t4AttestedInsertNamespace(t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, namespace, quotaName string, hard, used int64) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `SELECT set_config('ros.quota_used_writer', 'v1', TRUE)`)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `
		INSERT INTO quota_recommendation_sets (
			org_id, cluster_uuid, namespace, quota_name,
			cpu_request_hard_millicores, cpu_request_used_millicores,
			memory_request_hard_bytes, memory_request_used_bytes,
			estimated_savings_cents, currency, recommendation_type, risk_level,
			last_observed_at, updated_at
		) VALUES ($1, $2::uuid, $3, $4, $5, $6, $7, $8, 1234, 'USD', 'tighten', 'low', now(), now())`,
		orgID, clusterUUID, namespace, quotaName, hard, used, hard*10, used*10)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
}

func t4AttestedInsertCluster(t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, name string, hard, used int64) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `SELECT set_config('ros.quota_used_writer', 'v1', TRUE)`)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `
		INSERT INTO cluster_quota_recommendation_sets (
			org_id, cluster_uuid, cluster_quota_name, namespaces,
			cpu_request_hard, cpu_request_used,
			memory_request_hard, memory_request_used,
			estimated_savings_cents, recommendation_type, risk_level, updated_at
		) VALUES ($1, $2::uuid, $3, 'ns-a', $4, $5, $6, $7, 4321, 'tighten', 'low', now())`,
		orgID, clusterUUID, name, hard, used, hard*10, used*10)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
}

func TestQuotaCurrentWritersRejectConcurrentDelete(t *testing.T) {
	t4DisableSavings(t)
	for _, grain := range []string{"namespace", "cluster"} {
		for _, kind := range []string{"genuine", "synthetic"} {
			t.Run(grain+"/"+kind, func(t *testing.T) {
				_, pool := newQuotaUsedMigrationDB(t)
				ctx := context.Background()
				orgID, clusterUUID := "org-t4-delete-"+grain+"-"+kind, uuid.NewString()

				if grain == "namespace" {
					t4InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-a", 900, 90)
				} else {
					t4InsertLegacyClusterCurrent(t, pool, orgID, clusterUUID, "crq-a", 900, 90)
				}
				require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

				tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
				require.NoError(t, err)
				defer func() { _ = tx.Rollback(ctx) }()

				if grain == "namespace" {
					existing, err := pgrec.QueryNamespaceQuotaRecommendationKeys(ctx, tx, orgID, clusterUUID)
					require.NoError(t, err)
					require.Len(t, existing, 1)
					current, err := quota.QueryNamespaceQuotaCurrentStatesTx(ctx, tx, orgID, clusterUUID)
					require.NoError(t, err)
					rec := t4NamespaceConflictRec(orgID, clusterUUID, "ns-a", "quota-a", kind, current)

					t4AttestedDeleteNamespace(t, pool, orgID, clusterUUID, "ns-a", "quota-a")
					require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
					err = pgrec.WriteQuotaRecommendationsTx(ctx, tx, []libquota.QuotaRec{rec}, existing, nil)
					require.ErrorIs(t, err, pgrec.ErrQuotaCurrentConflict)
				} else {
					existing, err := pgrec.QueryClusterQuotaRecommendationKeys(ctx, tx, orgID, clusterUUID)
					require.NoError(t, err)
					require.Len(t, existing, 1)
					current, err := quota.QueryClusterQuotaCurrentStatesTx(ctx, tx, orgID, clusterUUID)
					require.NoError(t, err)
					rec := t4ClusterConflictRec(orgID, clusterUUID, "crq-a", kind, current)

					t4AttestedDeleteCluster(t, pool, orgID, clusterUUID, "crq-a")
					require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
					err = pgrec.WriteClusterQuotaRecommendationsTx(ctx, tx, []libquota.ClusterQuotaRec{rec}, existing, nil)
					require.ErrorIs(t, err, pgrec.ErrQuotaCurrentConflict)
				}
				require.NoError(t, tx.Rollback(ctx))

				var rows int
				if grain == "namespace" {
					require.NoError(t, pool.QueryRow(ctx, `
						SELECT COUNT(*) FROM quota_recommendation_sets
						WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&rows))
				} else {
					require.NoError(t, pool.QueryRow(ctx, `
						SELECT COUNT(*) FROM cluster_quota_recommendation_sets
						WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&rows))
				}
				assert.Zero(t, rows, "conflicted writer must not resurrect a concurrently deleted row")
			})
		}
	}
}

// TestQuotaCurrentWritersUpdateOnlyUnderReadCommitted isolates the
// update-only mechanism from REPEATABLE READ's serialization failure. At READ
// COMMITTED an UPDATE of a concurrently deleted key affects zero rows, while
// the old upsert fallback would insert it again and return success.
func TestQuotaCurrentWritersUpdateOnlyUnderReadCommitted(t *testing.T) {
	t4DisableSavings(t)
	_, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

	t.Run("namespace", func(t *testing.T) {
		orgID, clusterUUID := "org-t4-update-only-ns", uuid.NewString()
		t4AttestedInsertNamespace(t, pool, orgID, clusterUUID, "ns-a", "quota-a", 900, 90)

		tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		existing, err := pgrec.QueryNamespaceQuotaRecommendationKeys(ctx, tx, orgID, clusterUUID)
		require.NoError(t, err)
		require.Len(t, existing, 1)
		rec := t4NamespaceConflictRec(orgID, clusterUUID, "ns-a", "quota-a", "genuine", nil)

		t4AttestedDeleteNamespace(t, pool, orgID, clusterUUID, "ns-a", "quota-a")
		require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
		err = pgrec.WriteQuotaRecommendationsTx(ctx, tx, []libquota.QuotaRec{rec}, existing, nil)
		assert.ErrorIs(t, err, pgrec.ErrQuotaCurrentConflict)
		assert.ErrorContains(t, err, "disappeared after snapshot")
		require.NoError(t, tx.Rollback(ctx))

		var rows int
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&rows))
		assert.Zero(t, rows, "update-only writer must not resurrect a concurrently deleted namespace row")
	})

	t.Run("cluster", func(t *testing.T) {
		orgID, clusterUUID := "org-t4-update-only-crq", uuid.NewString()
		t4AttestedInsertCluster(t, pool, orgID, clusterUUID, "crq-a", 900, 90)

		tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		existing, err := pgrec.QueryClusterQuotaRecommendationKeys(ctx, tx, orgID, clusterUUID)
		require.NoError(t, err)
		require.Len(t, existing, 1)
		rec := t4ClusterConflictRec(orgID, clusterUUID, "crq-a", "genuine", nil)

		t4AttestedDeleteCluster(t, pool, orgID, clusterUUID, "crq-a")
		require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
		err = pgrec.WriteClusterQuotaRecommendationsTx(ctx, tx, []libquota.ClusterQuotaRec{rec}, existing, nil)
		assert.ErrorIs(t, err, pgrec.ErrQuotaCurrentConflict)
		assert.ErrorContains(t, err, "disappeared after snapshot")
		require.NoError(t, tx.Rollback(ctx))

		var rows int
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM cluster_quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&rows))
		assert.Zero(t, rows, "update-only writer must not resurrect a concurrently deleted cluster row")
	})
}

func TestQuotaCurrentWritersRejectConcurrentInsert(t *testing.T) {
	t4DisableSavings(t)
	for _, grain := range []string{"namespace", "cluster"} {
		t.Run(grain, func(t *testing.T) {
			_, pool := newQuotaUsedMigrationDB(t)
			ctx := context.Background()
			orgID, clusterUUID := "org-t4-insert-"+grain, uuid.NewString()
			require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

			tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()

			if grain == "namespace" {
				existing, err := pgrec.QueryNamespaceQuotaRecommendationKeys(ctx, tx, orgID, clusterUUID)
				require.NoError(t, err)
				require.Empty(t, existing)
				t4AttestedInsertNamespace(t, pool, orgID, clusterUUID, "ns-race", "quota-a", 1, 1)
				rec := t4NamespaceConflictRec(orgID, clusterUUID, "ns-race", "quota-a", "genuine", nil)
				require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
				key := pgrec.NamespaceQuotaRecommendationKey{
					OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "ns-race", QuotaName: "quota-a",
				}
				err = pgrec.WriteQuotaRecommendationsTx(ctx, tx, []libquota.QuotaRec{rec}, existing,
					map[pgrec.NamespaceQuotaRecommendationKey]struct{}{key: {}})
				require.ErrorIs(t, err, pgrec.ErrQuotaCurrentConflict)
			} else {
				existing, err := pgrec.QueryClusterQuotaRecommendationKeys(ctx, tx, orgID, clusterUUID)
				require.NoError(t, err)
				require.Empty(t, existing)
				t4AttestedInsertCluster(t, pool, orgID, clusterUUID, "crq-race", 1, 1)
				rec := t4ClusterConflictRec(orgID, clusterUUID, "crq-race", "genuine", nil)
				require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
				key := pgrec.ClusterQuotaRecommendationKey{
					OrgID: orgID, ClusterUUID: clusterUUID, ClusterQuotaName: "crq-race",
				}
				err = pgrec.WriteClusterQuotaRecommendationsTx(ctx, tx, []libquota.ClusterQuotaRec{rec}, existing,
					map[pgrec.ClusterQuotaRecommendationKey]struct{}{key: {}})
				require.ErrorIs(t, err, pgrec.ErrQuotaCurrentConflict)
			}
		})
	}
}

func t4BeginAttestedNamespaceDelete(
	t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, namespace, quotaName string,
) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `SELECT set_config('ros.quota_used_writer', 'v1', TRUE)`)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `
		DELETE FROM quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND namespace=$3 AND quota_name=$4`,
		orgID, clusterUUID, namespace, quotaName)
	require.NoError(t, err)
	return tx
}

func t4BeginAttestedClusterDelete(
	t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, name string,
) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `SELECT set_config('ros.quota_used_writer', 'v1', TRUE)`)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `
		DELETE FROM cluster_quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name=$3`,
		orgID, clusterUUID, name)
	require.NoError(t, err)
	return tx
}

func t4WaitBlockedUpdate(t *testing.T, pool *pgxpool.Pool, table string) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM pg_stat_activity
			WHERE datname = current_database() AND pid <> pg_backend_pid()
				AND wait_event_type = 'Lock' AND query ILIKE $1`,
			"%UPDATE "+table+"%").Scan(&n))
		if n > 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for blocked UPDATE %s", table)
}

func TestQuotaNormalRunRetryDoesNotResurrectDeletedCurrent(t *testing.T) {
	t4DisableSavings(t)

	t.Run("namespace", func(t *testing.T) {
		_, pool := newQuotaUsedMigrationDB(t)
		ctx := context.Background()
		orgID, clusterUUID := "org-t4-retry-ns", uuid.NewString()
		day := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
		t4InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-retry", 1000, 100)
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
		t4SeedNamespaceDigest(t, pool, orgID, clusterUUID, "ns-retry", day, t4Int64(1000), t4Int64(100), 1)

		blockedDelete := t4BeginAttestedNamespaceDelete(t, pool, orgID, clusterUUID, "ns-retry", "quota-a")
		deleted := false
		defer func() {
			if !deleted {
				_ = blockedDelete.Rollback(ctx)
			}
		}()
		errCh := make(chan error, 1)
		go func() { errCh <- RunQuotaRecommendations(ctx, pool, orgID, clusterUUID) }()
		t4WaitBlockedUpdate(t, pool, "quota_recommendation_sets")
		require.NoError(t, blockedDelete.Commit(ctx))
		deleted = true

		err := <-errCh
		require.ErrorIs(t, err, pgrec.ErrQuotaCurrentConflict)
		assert.Contains(t, err.Error(), "existed in an earlier snapshot")

		var currentRows, historyRows int
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&currentRows))
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM quota_recommendation_history
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&historyRows))
		assert.Zero(t, currentRows, "retry must not reinsert a key present in attempt one")
		assert.Zero(t, historyRows, "both attempts roll back")
	})

	t.Run("cluster", func(t *testing.T) {
		_, pool := newQuotaUsedMigrationDB(t)
		ctx := context.Background()
		orgID, clusterUUID := "org-t4-retry-crq", uuid.NewString()
		day := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
		t4InsertLegacyClusterCurrent(t, pool, orgID, clusterUUID, "crq-retry", 1000, 100)
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
		t4SeedClusterDigest(t, pool, orgID, clusterUUID, "crq-retry", day, t4Int64(1000), t4Int64(100), 1)

		blockedDelete := t4BeginAttestedClusterDelete(t, pool, orgID, clusterUUID, "crq-retry")
		deleted := false
		defer func() {
			if !deleted {
				_ = blockedDelete.Rollback(ctx)
			}
		}()
		errCh := make(chan error, 1)
		go func() { errCh <- RunClusterQuotaRecommendations(ctx, pool, orgID, clusterUUID) }()
		t4WaitBlockedUpdate(t, pool, "cluster_quota_recommendation_sets")
		require.NoError(t, blockedDelete.Commit(ctx))
		deleted = true

		err := <-errCh
		require.ErrorIs(t, err, pgrec.ErrQuotaCurrentConflict)
		assert.Contains(t, err.Error(), "existed in an earlier snapshot")

		var currentRows, historyRows int
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM cluster_quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&currentRows))
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM cluster_quota_recommendation_history
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&historyRows))
		assert.Zero(t, currentRows)
		assert.Zero(t, historyRows)
	})
}
