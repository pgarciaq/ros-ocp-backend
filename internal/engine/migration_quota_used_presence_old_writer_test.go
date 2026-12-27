package engine

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// oldWriterDMLTx replays the pre-243 column shape. It intentionally omits
// used_semantics, used_input_mask, object_count on recommendation sets, and
// capacity_complete everywhere. A new writer may use the added state; an old
// writer must keep working through the expand and separate validation.
func oldWriterDMLTx(
	ctx context.Context,
	tx pgx.Tx,
	suffix string,
	includeStaging bool,
	includeRetention bool,
) error {
	exec := func(label, sql string, args ...any) error {
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			return fmt.Errorf("old writer %s: %w", label, err)
		}
		return nil
	}

	namespace := "ns-old-" + suffix
	quotaName := "quota-old-" + suffix
	clusterQuota := "crq-old-" + suffix
	orgID := quotaFenceOrg
	cluster := quotaFenceCluster
	day := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)

	if includeStaging {
		runID := uuid.NewSHA1(uuid.NameSpaceURL, []byte("old-writer-staging-"+suffix)).String()
		if err := exec("staging insert", `
			INSERT INTO namespace_metric_samples_staging (
				run_id, manifest_id, org_id, cluster_uuid, namespace, bucket_date,
				schedule_type, interval_start,
				cpu_request_mc, cpu_usage_mc, mem_request_kib, mem_usage_kib,
				quota_name, cpu_request_hard_mc, cpu_limit_hard_mc,
				memory_request_hard_bytes, memory_limit_hard_bytes,
				cpu_request_used_mc, cpu_limit_used_mc,
				memory_request_used_bytes, memory_limit_used_bytes,
				storage_request_hard_bytes, storage_request_used_bytes,
				pods_hard, pods_used, object_count_hard, object_count_used
			) VALUES (
				$1, $2, $3, $4::uuid, $5, $6, 'all_hours', $7,
				10, 20, 30, 40, $8,
				100, 200, 300, 400, 11, 22, 33, 44, 500, 55, 6, 3, 7, 2
			)`, runID, "manifest-old-"+suffix, orgID, cluster, namespace, day, day, quotaName); err != nil {
			return err
		}
		if err := exec("staging update", `
			UPDATE namespace_metric_samples_staging
			SET cpu_request_used_mc = 12, cpu_limit_used_mc = 23
			WHERE run_id = $1`, runID); err != nil {
			return err
		}
		// Finalize/upload cleanup is plain old-shape staging DML; no
		// attestation and no new column appears in the statement.
		if err := exec("staging finalize cleanup", `
			DELETE FROM namespace_metric_samples_staging WHERE run_id = $1`, runID); err != nil {
			return err
		}
	}

	// Namespace and cluster digest upserts, including their conflict paths.
	for attempt, used := range []int64{101, 202} {
		if err := exec("namespace quota digest upsert", `
			INSERT INTO daily_namespace_quota_digests (
				org_id, cluster_uuid, namespace, quota_name, report_date,
				cpu_request_hard, cpu_request_used,
				cpu_limit_hard, cpu_limit_used,
				memory_request_hard, memory_request_used,
				storage_request_hard, storage_request_used,
				pods_hard, pods_used, object_count_hard, object_count_used
			) VALUES (
				$1, $2::uuid, $3, $4, $5,
				1000, $6, 2000, 202, 3000, 303,
				4000, 404, 50, 5, 60, 6
			)
			ON CONFLICT (org_id, cluster_uuid, namespace, quota_name, report_date)
			DO UPDATE SET
				cpu_request_hard = EXCLUDED.cpu_request_hard,
				cpu_request_used = EXCLUDED.cpu_request_used,
				cpu_limit_hard = EXCLUDED.cpu_limit_hard,
				cpu_limit_used = EXCLUDED.cpu_limit_used,
				memory_request_hard = EXCLUDED.memory_request_hard,
				memory_request_used = EXCLUDED.memory_request_used,
				storage_request_hard = EXCLUDED.storage_request_hard,
				storage_request_used = EXCLUDED.storage_request_used,
				pods_hard = EXCLUDED.pods_hard,
				pods_used = EXCLUDED.pods_used,
				object_count_hard = EXCLUDED.object_count_hard,
				object_count_used = EXCLUDED.object_count_used`,
			orgID, cluster, namespace, quotaName, day, used+int64(attempt)); err != nil {
			return err
		}
	}
	for attempt, used := range []int64{111, 212} {
		if err := exec("cluster quota digest upsert", `
			INSERT INTO daily_cluster_quota_digests (
				org_id, cluster_uuid, cluster_quota_name, report_date,
				cpu_request_hard, cpu_request_used,
				memory_request_hard, memory_request_used,
				storage_request_hard, storage_request_used,
				pods_hard, pods_used, object_count_hard, object_count_used,
				namespaces
			) VALUES (
				$1, $2::uuid, $3, $4,
				1000, $5, 2000, 202, 3000, 303, 40, 4, 50, 5, $6
			)
			ON CONFLICT (org_id, cluster_uuid, cluster_quota_name, report_date)
			DO UPDATE SET
				cpu_request_hard = EXCLUDED.cpu_request_hard,
				cpu_request_used = EXCLUDED.cpu_request_used,
				memory_request_hard = EXCLUDED.memory_request_hard,
				memory_request_used = EXCLUDED.memory_request_used,
				storage_request_hard = EXCLUDED.storage_request_hard,
				storage_request_used = EXCLUDED.storage_request_used,
				pods_hard = EXCLUDED.pods_hard,
				pods_used = EXCLUDED.pods_used,
				object_count_hard = EXCLUDED.object_count_hard,
				object_count_used = EXCLUDED.object_count_used,
				namespaces = EXCLUDED.namespaces`,
			orgID, cluster, clusterQuota, day, used+int64(attempt), namespace); err != nil {
			return err
		}
	}

	// Current-state writers: old INSERT and ON CONFLICT UPDATE column lists.
	if err := exec("namespace current upsert", `
		INSERT INTO quota_recommendation_sets (
			org_id, cluster_uuid, namespace, quota_name,
			cpu_request_hard_millicores, cpu_request_used_millicores,
			cpu_limit_hard_millicores, cpu_limit_used_millicores,
			memory_request_hard_bytes, memory_request_used_bytes,
			storage_request_hard_bytes, storage_request_used_bytes,
			pods_hard, pods_used, estimated_savings_cents,
			last_observed_at, updated_at
		) VALUES (
			$1, $2::uuid, $3, $4,
			1000, 101, 2000, 202, 3000, 303, 4000, 404, 50, 5, 99,
			now(), now()
		)
		ON CONFLICT (org_id, cluster_uuid, namespace, quota_name)
		DO UPDATE SET
			cpu_request_hard_millicores = EXCLUDED.cpu_request_hard_millicores,
			cpu_request_used_millicores = EXCLUDED.cpu_request_used_millicores,
			cpu_limit_hard_millicores = EXCLUDED.cpu_limit_hard_millicores,
			cpu_limit_used_millicores = EXCLUDED.cpu_limit_used_millicores,
			memory_request_hard_bytes = EXCLUDED.memory_request_hard_bytes,
			memory_request_used_bytes = EXCLUDED.memory_request_used_bytes,
			storage_request_hard_bytes = EXCLUDED.storage_request_hard_bytes,
			storage_request_used_bytes = EXCLUDED.storage_request_used_bytes,
			pods_hard = EXCLUDED.pods_hard,
			pods_used = EXCLUDED.pods_used,
			estimated_savings_cents = EXCLUDED.estimated_savings_cents,
			last_observed_at = EXCLUDED.last_observed_at,
			updated_at = now()`,
		orgID, cluster, namespace, quotaName); err != nil {
		return err
	}
	if err := exec("cluster current upsert", `
		INSERT INTO cluster_quota_recommendation_sets (
			org_id, cluster_uuid, cluster_quota_name,
			cpu_request_hard, cpu_request_used,
			memory_request_hard, memory_request_used,
			storage_request_hard, storage_request_used,
			pods_hard, pods_used, estimated_savings_cents,
			namespaces, updated_at
		) VALUES (
			$1, $2::uuid, $3,
			1000, 101, 2000, 202, 3000, 303, 40, 4, 88, $4, now()
		)
		ON CONFLICT (org_id, cluster_uuid, cluster_quota_name)
		DO UPDATE SET
			cpu_request_hard = EXCLUDED.cpu_request_hard,
			cpu_request_used = EXCLUDED.cpu_request_used,
			memory_request_hard = EXCLUDED.memory_request_hard,
			memory_request_used = EXCLUDED.memory_request_used,
			storage_request_hard = EXCLUDED.storage_request_hard,
			storage_request_used = EXCLUDED.storage_request_used,
			pods_hard = EXCLUDED.pods_hard,
			pods_used = EXCLUDED.pods_used,
			estimated_savings_cents = EXCLUDED.estimated_savings_cents,
			namespaces = EXCLUDED.namespaces,
			updated_at = now()`,
		orgID, cluster, clusterQuota, namespace); err != nil {
		return err
	}

	// History appends use the old per-resource column shape.
	if err := exec("namespace history insert", `
		INSERT INTO quota_recommendation_history (
			org_id, cluster_uuid, namespace, quota_name, resource,
			recommendation_type, risk_level, recommended_hard,
			current_hard, current_used, utilization_percent, recorded_at
		) VALUES (
			$1, $2::uuid, $3, $4, 'cpu_request',
			'none', 'none', 900, 1000, 101, 10, now()
		)`, orgID, cluster, namespace, quotaName); err != nil {
		return err
	}
	if err := exec("cluster history insert", `
		INSERT INTO cluster_quota_recommendation_history (
			org_id, cluster_uuid, cluster_quota_name, resource,
			recommendation_type, risk_level, recommended_hard,
			current_hard, current_used, utilization_percent, recorded_at
		) VALUES (
			$1, $2::uuid, $3, 'cpu_request',
			'none', 'none', 900, 1000, 101, 10, now()
		)`, orgID, cluster, clusterQuota); err != nil {
		return err
	}

	// Savings writers are old-shape UPDATEs, not fenced marker-1 writes.
	if err := exec("namespace savings update", `
		UPDATE quota_recommendation_sets
		SET estimated_savings_cents = $1, updated_at = now()
		WHERE org_id = $2 AND cluster_uuid = $3::uuid
		  AND namespace = $4 AND quota_name = $5`,
		int64(1234), orgID, cluster, namespace, quotaName); err != nil {
		return err
	}
	if err := exec("cluster savings update", `
		UPDATE cluster_quota_recommendation_sets
		SET estimated_savings_cents = $1, updated_at = now()
		WHERE org_id = $2 AND cluster_uuid = $3::uuid
		  AND cluster_quota_name = $4`,
		int64(5678), orgID, cluster, clusterQuota); err != nil {
		return err
	}

	if !includeRetention {
		return nil
	}

	// Old retention DML. Dedicated old rows prove the DELETEs really remove
	// marker-0 data; the young current rows above are outside the cutoff.
	old := time.Now().UTC().AddDate(0, -8, 0)
	retentionRows := []struct {
		label string
		sql   string
	}{
		{"namespace current retention seed", `
			INSERT INTO quota_recommendation_sets
				(org_id, cluster_uuid, namespace, quota_name, last_observed_at)
			VALUES ($1, $2::uuid, $3, $4, $5)`},
		{"namespace history retention seed", `
			INSERT INTO quota_recommendation_history
				(org_id, cluster_uuid, namespace, quota_name, resource,
				 recommendation_type, risk_level, recorded_at)
			VALUES ($1, $2::uuid, $3, $4, 'cpu_request', 'none', 'none', $5)`},
		{"cluster current retention seed", `
			INSERT INTO cluster_quota_recommendation_sets
				(org_id, cluster_uuid, cluster_quota_name, updated_at)
			VALUES ($1, $2::uuid, $3, $4)`},
		{"cluster history retention seed", `
			INSERT INTO cluster_quota_recommendation_history
				(org_id, cluster_uuid, cluster_quota_name, resource,
				 recommendation_type, risk_level, recorded_at)
			VALUES ($1, $2::uuid, $3, 'cpu_request', 'none', 'none', $4)`},
		{"cluster digest retention seed", `
			INSERT INTO daily_cluster_quota_digests
				(org_id, cluster_uuid, cluster_quota_name, report_date, created_at)
			VALUES ($1, $2::uuid, $3, DATE '2026-01-01', $4)`},
	}
	for _, row := range retentionRows {
		var err error
		switch row.label {
		case "namespace current retention seed":
			err = exec(row.label, row.sql, orgID, cluster, "ns-ret-"+suffix, "quota-ret-"+suffix, old)
		case "namespace history retention seed":
			err = exec(row.label, row.sql, orgID, cluster, "ns-ret-"+suffix, "quota-ret-"+suffix, old)
		case "cluster current retention seed", "cluster history retention seed", "cluster digest retention seed":
			err = exec(row.label, row.sql, orgID, cluster, "crq-ret-"+suffix, old)
		}
		if err != nil {
			return err
		}
	}
	for _, stmt := range []struct {
		label string
		sql   string
	}{
		{"namespace current retention delete", `DELETE FROM quota_recommendation_sets WHERE last_observed_at < $1`},
		{"namespace history retention delete", `DELETE FROM quota_recommendation_history WHERE recorded_at < $1`},
		{"cluster current retention delete", `DELETE FROM cluster_quota_recommendation_sets WHERE updated_at < $1`},
		{"cluster history retention delete", `DELETE FROM cluster_quota_recommendation_history WHERE recorded_at < $1`},
		{"cluster digest retention delete", `DELETE FROM daily_cluster_quota_digests WHERE created_at < $1`},
	} {
		if err := exec(stmt.label, stmt.sql, time.Now().UTC().AddDate(0, -6, 0)); err != nil {
			return err
		}
	}
	return nil
}

func waitForRelationLockWaiter(pool *pgxpool.Pool, relation string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	ctx := context.Background()
	for time.Now().Before(deadline) {
		var waiting int
		err := pool.QueryRow(ctx, `
			SELECT count(*)
			FROM pg_stat_activity a
			JOIN pg_locks l ON l.pid = a.pid
			JOIN pg_class c ON c.oid = l.relation
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE a.datname = current_database()
			  AND a.pid <> pg_backend_pid()
			  AND n.nspname = current_schema()
			  AND c.relname = $1
			  AND l.locktype = 'relation'
			  AND NOT l.granted`, relation).Scan(&waiting)
		if err == nil && waiting > 0 {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func execSQLFileAsync(pool *pgxpool.Pool, path string) <-chan error {
	ch := make(chan error, 1)
	go func() {
		sqlBytes, err := os.ReadFile(path) //nolint:gosec // fixed migration artifact
		if err != nil {
			ch <- err
			return
		}
		conn, err := pool.Acquire(context.Background())
		if err != nil {
			ch <- err
			return
		}
		defer conn.Release()
		_, err = conn.Conn().PgConn().Exec(context.Background(), string(sqlBytes)).ReadAll()
		ch <- err
	}()
	return ch
}

func assertOldWriterRowsRemainLegacy(t *testing.T, pool *pgxpool.Pool, suffix string) {
	t.Helper()
	ctx := context.Background()
	for _, tc := range []struct {
		table  string
		column string
		value  string
	}{
		{"daily_namespace_quota_digests", "namespace", "ns-old-" + suffix},
		{"daily_cluster_quota_digests", "cluster_quota_name", "crq-old-" + suffix},
		{"quota_recommendation_sets", "namespace", "ns-old-" + suffix},
		{"cluster_quota_recommendation_sets", "cluster_quota_name", "crq-old-" + suffix},
		{"quota_recommendation_history", "namespace", "ns-old-" + suffix},
		{"cluster_quota_recommendation_history", "cluster_quota_name", "crq-old-" + suffix},
	} {
		var marker int
		require.NoError(t, pool.QueryRow(ctx, fmt.Sprintf(
			`SELECT used_semantics FROM %s WHERE org_id=$1 AND %s=$2 LIMIT 1`,
			tc.table, tc.column), quotaFenceOrg, tc.value).Scan(&marker),
			"%s must contain the old-writer row", tc.table)
		assert.Equal(t, 0, marker, "%s old row must remain legacy marker 0", tc.table)

		if tc.table == "quota_recommendation_history" ||
			tc.table == "cluster_quota_recommendation_history" {
			continue
		}
		var mask int
		require.NoError(t, pool.QueryRow(ctx, fmt.Sprintf(
			`SELECT used_input_mask FROM %s WHERE org_id=$1 AND %s=$2 LIMIT 1`,
			tc.table, tc.column), quotaFenceOrg, tc.value).Scan(&mask))
		assert.Equal(t, 0, mask, "%s old row must retain mask 0", tc.table)
	}

	var complete bool
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT capacity_complete FROM quota_recommendation_sets
		WHERE org_id=$1 AND namespace=$2`, quotaFenceOrg, "ns-old-"+suffix).Scan(&complete))
	assert.False(t, complete)
}

func TestMigration243OldWriterDMLDuringExpandAndValidation(t *testing.T) {
	t.Run("old writer overlaps expand and separate validation", func(t *testing.T) {
		connStr := setupMigratePostgres(t)
		runMigrationsTo(t, connStr, 242)
		pool, err := pgxpool.New(context.Background(), connStr)
		require.NoError(t, err)
		t.Cleanup(pool.Close)
		ctx := context.Background()

		// Hold an old-writer transaction open across the start of expand. The
		// migration cannot take ACCESS EXCLUSIVE until this old ROW EXCLUSIVE
		// transaction commits, at which point expand proceeds normally.
		oldTx, err := pool.Begin(ctx)
		require.NoError(t, err)
		_, err = oldTx.Exec(ctx, `
			INSERT INTO daily_namespace_quota_digests (
				org_id, cluster_uuid, namespace, quota_name, report_date,
				cpu_request_hard, cpu_request_used
			) VALUES ($1, $2::uuid, 'ns-expand-overlap', 'quota-a', DATE '2026-11-07', 100, 7)`,
			quotaFenceOrg, quotaFenceCluster)
		require.NoError(t, err)

		release := make(chan struct{})
		var released atomic.Bool
		releaseOnce := func() {
			if released.CompareAndSwap(false, true) {
				close(release)
			}
		}
		var migrationWaitObserved atomic.Bool
		go func() {
			if waitForRelationLockWaiter(pool, "daily_namespace_quota_digests", 4*time.Second) {
				migrationWaitObserved.Store(true)
			}
			releaseOnce()
		}()
		go func() {
			time.Sleep(4500 * time.Millisecond)
			releaseOnce()
		}()
		commitCh := make(chan error, 1)
		go func() {
			<-release
			commitCh <- oldTx.Commit(context.Background())
		}()

		runMigrationsTo(t, connStr, 243)
		require.NoError(t, <-commitCh)
		assert.True(t, migrationWaitObserved.Load(),
			"expand must have waited on the in-flight old writer before proceeding")
		assertMigrationObjectsPresent(t, pool)
		assertExpandChecksNotValidated(t, pool)

		// Full old-shape DML after expand: staging/finalize, both digest
		// upserts, current upserts, history appends, savings updates, and old
		// retention deletes.
		postTx, err := pool.Begin(ctx)
		require.NoError(t, err)
		require.NoError(t, oldWriterDMLTx(ctx, postTx, "post-expand", true, true))
		require.NoError(t, postTx.Commit(ctx))
		assertOldWriterRowsRemainLegacy(t, pool, "post-expand")

		// Start a second old-writer runtime transaction and keep it open while
		// the separate validation runs. A lock on staging makes validation pause
		// only after it has validated the other tables; the runtime transaction
		// must still be able to commit in that window (ROW EXCLUSIVE does not
		// conflict with CHECK validation's SHARE UPDATE EXCLUSIVE).
		runtimeTx, err := pool.Begin(ctx)
		require.NoError(t, err)
		require.NoError(t, oldWriterDMLTx(ctx, runtimeTx, "concurrent", false, false))

		blockTx, err := pool.Begin(ctx)
		require.NoError(t, err)
		_, err = blockTx.Exec(ctx,
			`LOCK TABLE namespace_metric_samples_staging IN ACCESS EXCLUSIVE MODE`)
		require.NoError(t, err)

		validationPath := schema243ArtifactPath(t, "validate-schema-243.sql")
		validationCh := execSQLFileAsync(pool, validationPath)
		blocked := waitForRelationLockWaiter(pool, "namespace_metric_samples_staging", 10*time.Second)
		if !blocked {
			_ = blockTx.Rollback(ctx)
			_ = runtimeTx.Rollback(ctx)
			validationErr := <-validationCh
			t.Fatalf("validation did not reach its staging lock: %v", validationErr)
		}

		// Validation is active and blocked only by our explicit staging lock.
		// The old runtime transaction commits while validation is in flight.
		select {
		case validationErr := <-validationCh:
			t.Fatalf("validation completed before the runtime commit: %v", validationErr)
		default:
		}
		require.NoError(t, runtimeTx.Commit(ctx))
		select {
		case validationErr := <-validationCh:
			t.Fatalf("validation completed before the staging lock was released: %v", validationErr)
		default:
		}
		require.NoError(t, blockTx.Rollback(ctx))

		select {
		case validationErr := <-validationCh:
			require.NoError(t, validationErr)
		case <-time.After(20 * time.Second):
			t.Fatal("validation did not finish after the staging lock was released")
		}
		assertOldWriterRowsRemainLegacy(t, pool, "concurrent")
		for table, checks := range expectedExpandChecks {
			for _, check := range checks {
				var validated bool
				require.NoError(t, pool.QueryRow(ctx, `
					SELECT c.convalidated
					FROM pg_constraint c
					JOIN pg_class t ON t.oid = c.conrelid
					JOIN pg_namespace n ON n.oid = t.relnamespace
					WHERE n.nspname = current_schema()
					  AND t.relname = $1 AND c.conname = $2`, table, check).Scan(&validated))
				assert.True(t, validated, "%s.%s must be validated", table, check)
			}
		}
	})

	t.Run("forced expand contention rolls back and recovers without validation", func(t *testing.T) {
		connStr := setupMigratePostgres(t)
		runMigrationsTo(t, connStr, 242)
		pool, err := pgxpool.New(context.Background(), connStr)
		require.NoError(t, err)
		t.Cleanup(pool.Close)
		ctx := context.Background()

		lockTx, err := pool.Begin(ctx)
		require.NoError(t, err)
		_, err = lockTx.Exec(ctx,
			`LOCK TABLE daily_namespace_quota_digests IN ACCESS EXCLUSIVE MODE`)
		require.NoError(t, err)

		releaseCh := make(chan error, 1)
		go func() {
			time.Sleep(6500 * time.Millisecond)
			releaseCh <- lockTx.Rollback(context.Background())
		}()

		start := time.Now()
		migrateErr := migrateTo(t, connStr, 243)
		elapsed := time.Since(start)
		require.Error(t, migrateErr, "the expand must hit lock_timeout, not wait indefinitely")
		assert.Contains(t, migrateErr.Error(), "lock timeout")
		assert.GreaterOrEqual(t, elapsed, 4*time.Second,
			"the 5s lock_timeout must bound the wait")
		assert.Less(t, elapsed, 20*time.Second)
		require.NoError(t, <-releaseCh)

		// The whole expand is one transaction: failed lock acquisition leaves
		// no columns, functions, triggers, or validated constraints behind.
		assert.False(t, columnExists(t, pool, "daily_namespace_quota_digests", "used_semantics"))
		assert.False(t, columnExists(t, pool, "namespace_metric_samples_staging", "used_input_mask"))
		var version int
		var dirty bool
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT version, dirty FROM schema_migrations`).Scan(&version, &dirty))
		assert.Equal(t, 243, version)
		assert.True(t, dirty, "golang-migrate must record the failed target for operator recovery")

		// Recovery is explicit: force the rolled-back base clean, rerun the
		// expand, and prove validation did not run as part of it.
		forceMigrationVersion(t, connStr, 242)
		runMigrationsTo(t, connStr, 243)
		assertMigrationObjectsPresent(t, pool)
		assertExpandChecksNotValidated(t, pool)
	})
}
