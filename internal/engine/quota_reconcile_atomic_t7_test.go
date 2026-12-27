package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
)

func t7SeedContainerCPU(
	t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID string,
) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type, container_name,
			term, engine, estimated_savings_cents, notification_codes,
			rec_cpu_request_millicores, updated_at
		) VALUES ($1, $2::uuid, $3, 'workload-a', 'Deployment', 'container-a',
			'medium', 'cost', 0, '{}', $4, now())`,
		orgID, clusterUUID, "ns-a", int64(100))
	require.NoError(t, err)
}

func t7UpdateClusterDigestCPU(
	t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, name string,
	day time.Time, hard, used int64,
) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
	tag, err := tx.Exec(ctx, `
		UPDATE daily_cluster_quota_digests
		SET cpu_request_hard=$5, cpu_request_used=$6,
			used_semantics=1,
			used_input_mask=COALESCE(used_input_mask, 0) | 1
		WHERE org_id=$1 AND cluster_uuid=$2::uuid
		  AND cluster_quota_name=$3 AND report_date=$4`,
		orgID, clusterUUID, name, day, hard, used)
	require.NoError(t, err)
	require.Equal(t, int64(1), tag.RowsAffected())
	require.NoError(t, tx.Commit(ctx))
}

func t7BeginClusterSavingsBlocker(
	t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, name string, cents int64,
) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
	tag, err := tx.Exec(ctx, `
		UPDATE cluster_quota_recommendation_sets
		SET estimated_savings_cents=$4
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name=$3`,
		orgID, clusterUUID, name, cents)
	require.NoError(t, err)
	require.Equal(t, int64(1), tag.RowsAffected())
	return tx
}

func t7CurrentRowCount(
	t *testing.T, pool *pgxpool.Pool, table, orgID, clusterUUID string,
) int {
	t.Helper()
	var count int
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM `+table+`
		WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&count))
	return count
}

func TestQuotaReconcileSnapshotAndAtomicApply(t *testing.T) {
	t4DisableSavings(t)
	_, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	asOf := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	t.Run("dry run performs no DML", func(t *testing.T) {
		orgID, clusterUUID := "org-t7-atomic-dry", uuid.NewString()
		t7InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-a", 900, 90)
		t7InsertLegacyClusterCurrent(t, pool, orgID, clusterUUID, "crq-a", 800, 80)
		t4SeedNamespaceDigest(t, pool, orgID, clusterUUID, "ns-a", day, t4Int64(1000), t4Int64(100), 1)
		t4SeedClusterDigest(t, pool, orgID, clusterUUID, "crq-a", day, t4Int64(2000), t4Int64(200), 1)
		t7SeedContainerCPU(t, pool, orgID, clusterUUID)

		_, err := pool.Exec(ctx, `CREATE TABLE t7_reconcile_dml_audit (table_name text)`)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `
			CREATE FUNCTION t7_reconcile_audit_dml() RETURNS trigger
			LANGUAGE plpgsql AS $$
			BEGIN
				INSERT INTO t7_reconcile_dml_audit VALUES (TG_TABLE_NAME);
				RETURN NULL;
			END $$`)
		require.NoError(t, err)
		for _, table := range []string{
			"quota_recommendation_sets", "cluster_quota_recommendation_sets",
			"quota_recommendation_history", "cluster_quota_recommendation_history",
			"daily_namespace_quota_digests", "daily_cluster_quota_digests",
		} {
			_, err = pool.Exec(ctx, `CREATE TRIGGER t7_reconcile_audit
				AFTER INSERT OR UPDATE OR DELETE ON `+table+`
				FOR EACH STATEMENT EXECUTE FUNCTION t7_reconcile_audit_dml()`)
			require.NoError(t, err)
		}
		defer func() {
			for _, table := range []string{
				"quota_recommendation_sets", "cluster_quota_recommendation_sets",
				"quota_recommendation_history", "cluster_quota_recommendation_history",
				"daily_namespace_quota_digests", "daily_cluster_quota_digests",
			} {
				_, _ = pool.Exec(ctx, `DROP TRIGGER IF EXISTS t7_reconcile_audit ON `+table)
			}
			_, _ = pool.Exec(ctx, `DROP FUNCTION IF EXISTS t7_reconcile_audit_dml()`)
			_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS t7_reconcile_dml_audit`)
		}()

		report, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
			OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
		})
		require.NoError(t, err)
		require.Len(t, report.Targets, 1)
		assert.Equal(t, ReconcileTargetStatusPreviewed, report.Targets[0].Status)
		var auditRows int
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM t7_reconcile_dml_audit`).Scan(&auditRows))
		assert.Zero(t, auditRows, "dry-run must not execute DML on any reconciliation table")
	})

	t.Run("all reads use the repeatable-read snapshot", func(t *testing.T) {
		orgID, clusterUUID := "org-t7-atomic-snapshot", uuid.NewString()
		t7InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-a", 900, 90)
		t7InsertLegacyClusterCurrent(t, pool, orgID, clusterUUID, "crq-a", 1800, 180)
		t4SeedNamespaceDigest(t, pool, orgID, clusterUUID, "ns-a", day, t4Int64(1000), t4Int64(100), 1)
		t4SeedClusterDigest(t, pool, orgID, clusterUUID, "crq-a", day, t4Int64(2000), t4Int64(200), 1)
		t7SeedContainerCPU(t, pool, orgID, clusterUUID)

		dry, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
			OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
		})
		require.NoError(t, err)

		hookCalls := 0
		restore := SetQuotaReconcileReadHookForTest(func(ctx context.Context, point string) {
			if point != "namespace_snapshots" {
				return
			}
			hookCalls++
			t7UpdateClusterDigestCPU(t, pool, orgID, clusterUUID, "crq-a", day, 4000, 400)
		})
		defer restore()
		applied, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
			OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
			Apply: true, Reviewed: t7ReviewedPlan(dry),
		})
		restore()
		require.NoError(t, err)
		require.Equal(t, 1, hookCalls)
		require.Equal(t, ReconcileTargetStatusCommitted, applied.Targets[0].Status)

		var hard, used *int64
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT cpu_request_hard, cpu_request_used
			FROM cluster_quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name='crq-a'`,
			orgID, clusterUUID).Scan(&hard, &used))
		require.NotNil(t, hard)
		require.NotNil(t, used)
		assert.Equal(t, int64(2000), *hard, "cluster read must use the pre-hook snapshot")
		assert.Equal(t, int64(200), *used)
	})

	t.Run("late cluster conflict rolls back namespace writes", func(t *testing.T) {
		orgID, clusterUUID := "org-t7-atomic-late-crq", uuid.NewString()
		t7InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-a", 900, 90)
		t7InsertLegacyClusterCurrent(t, pool, orgID, clusterUUID, "crq-a", 1800, 180)
		t4SeedNamespaceDigest(t, pool, orgID, clusterUUID, "ns-a", day, t4Int64(1000), t4Int64(100), 1)
		t4SeedClusterDigest(t, pool, orgID, clusterUUID, "crq-a", day, t4Int64(2000), t4Int64(200), 1)
		t7SeedContainerCPU(t, pool, orgID, clusterUUID)

		dry, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
			OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
		})
		require.NoError(t, err)
		blocker := t7BeginClusterSavingsBlocker(t, pool, orgID, clusterUUID, "crq-a", 9999)
		blocked := true
		defer func() {
			if blocked {
				_ = blocker.Rollback(ctx)
			}
		}()

		errCh := make(chan error, 1)
		go func() {
			_, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
				OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
				Apply: true, Reviewed: t7ReviewedPlan(dry),
			})
			errCh <- err
		}()
		t4WaitBlockedUpdate(t, pool, "cluster_quota_recommendation_sets")

		// The namespace write must have happened first. A concurrent NOWAIT
		// probe proves it holds the row lock while the cluster write is blocked.
		var one int
		err = pool.QueryRow(ctx, `
			SELECT 1 FROM quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid
			  AND namespace='ns-a' AND quota_name='quota-a'
			FOR UPDATE NOWAIT`, orgID, clusterUUID).Scan(&one)
		require.Error(t, err)
		var pgErr *pgconn.PgError
		require.True(t, errors.As(err, &pgErr), "expected lock-not-available, got %v", err)
		assert.Equal(t, "55P03", pgErr.Code)

		require.NoError(t, blocker.Commit(ctx))
		blocked = false
		applyErr := <-errCh
		require.ErrorIs(t, applyErr, pgrec.ErrQuotaCurrentConflict)

		semantics, cents, recType, _ := t7NamespaceCurrentState(t, pool, orgID, clusterUUID, "ns-a")
		assert.Equal(t, int16(0), semantics, "namespace update must roll back with the failed cluster write")
		require.NotNil(t, cents)
		assert.Equal(t, int64(1234), *cents)
		assert.Equal(t, "tighten", recType)
	})

	for _, grain := range []string{"namespace", "cluster"} {
		for _, kind := range []string{"genuine", "synthetic"} {
			t.Run("concurrent delete/"+grain+"/"+kind, func(t *testing.T) {
				orgID, clusterUUID := "org-t7-atomic-delete-"+grain+"-"+kind, uuid.NewString()
				if grain == "namespace" {
					t7InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-a", 900, 90)
					if kind == "genuine" {
						t4SeedNamespaceDigest(t, pool, orgID, clusterUUID, "ns-a", day, t4Int64(1000), t4Int64(100), 1)
						t7SeedContainerCPU(t, pool, orgID, clusterUUID)
					}
				} else {
					t7InsertLegacyClusterCurrent(t, pool, orgID, clusterUUID, "crq-a", 1800, 180)
					if kind == "genuine" {
						t4SeedClusterDigest(t, pool, orgID, clusterUUID, "crq-a", day, t4Int64(2000), t4Int64(200), 1)
						t4SeedNamespaceDigest(t, pool, orgID, clusterUUID, "ns-a", day, t4Int64(1000), t4Int64(100), 1)
						t7SeedContainerCPU(t, pool, orgID, clusterUUID)
					}
				}

				dry, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
					OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
				})
				require.NoError(t, err)

				var blocker pgx.Tx
				if grain == "namespace" {
					blocker = t4BeginAttestedNamespaceDelete(t, pool, orgID, clusterUUID, "ns-a", "quota-a")
				} else {
					blocker = t4BeginAttestedClusterDelete(t, pool, orgID, clusterUUID, "crq-a")
				}
				deleted := false
				defer func() {
					if !deleted {
						_ = blocker.Rollback(ctx)
					}
				}()

				errCh := make(chan error, 1)
				go func() {
					_, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
						OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
						Apply: true, Reviewed: t7ReviewedPlan(dry),
					})
					errCh <- err
				}()
				table := "quota_recommendation_sets"
				if grain == "cluster" {
					table = "cluster_quota_recommendation_sets"
				}
				t4WaitBlockedUpdate(t, pool, table)
				require.NoError(t, blocker.Commit(ctx))
				deleted = true

				applyErr := <-errCh
				require.ErrorIs(t, applyErr, pgrec.ErrQuotaCurrentConflict)
				assert.Zero(t, t7CurrentRowCount(t, pool, table, orgID, clusterUUID),
					"reconciliation must not resurrect a concurrently deleted key")
			})
		}
	}
}
