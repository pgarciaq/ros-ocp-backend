package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

const (
	quotaFenceOrg       = "org-fence"
	quotaFenceCluster   = "11111111-1111-1111-1111-111111111111"
	quotaFenceNamespace = "ns-fence"
)

var quotaMarkerTables = []string{
	"daily_namespace_quota_digests",
	"daily_cluster_quota_digests",
	"quota_recommendation_sets",
	"cluster_quota_recommendation_sets",
	"quota_recommendation_history",
	"cluster_quota_recommendation_history",
}

var quotaMaskTables = []string{
	"daily_namespace_quota_digests",
	"daily_cluster_quota_digests",
	"quota_recommendation_sets",
	"cluster_quota_recommendation_sets",
	"namespace_metric_samples_staging",
}

var quotaStatementTriggers = map[string]string{
	"daily_namespace_quota_digests":        "qwf_stmt_ns_quota_digests",
	"daily_cluster_quota_digests":          "qwf_stmt_cl_quota_digests",
	"quota_recommendation_sets":            "qwf_stmt_ns_rec_sets",
	"cluster_quota_recommendation_sets":    "qwf_stmt_cl_rec_sets",
	"quota_recommendation_history":         "qwf_stmt_ns_rec_history",
	"cluster_quota_recommendation_history": "qwf_stmt_cl_rec_history",
}

// expectedExpandChecks are online constraints. Expand leaves them NOT VALID;
// the separately executed validation artifact flips convalidated only.
var expectedExpandChecks = map[string][]string{
	"daily_namespace_quota_digests": {
		"chk_used_semantics", "chk_used_input_mask_range", "chk_used_semantics_mask",
	},
	"daily_cluster_quota_digests": {
		"chk_used_semantics", "chk_used_input_mask_range", "chk_used_semantics_mask",
	},
	"quota_recommendation_sets": {
		"chk_used_semantics", "chk_used_input_mask_range", "chk_used_semantics_mask",
		"chk_capacity_complete_requires_presence",
	},
	"cluster_quota_recommendation_sets": {
		"chk_used_semantics", "chk_used_input_mask_range", "chk_used_semantics_mask",
		"chk_capacity_complete_requires_presence",
	},
	"quota_recommendation_history": {
		"chk_used_semantics",
	},
	"cluster_quota_recommendation_history": {
		"chk_used_semantics",
	},
	"namespace_metric_samples_staging": {
		"chk_used_input_mask_range",
	},
}

var quotaNewlyNullableUsedColumns = []string{
	"cpu_request_used_mc",
	"cpu_limit_used_mc",
	"memory_request_used_bytes",
	"memory_limit_used_bytes",
	"storage_request_used_bytes",
	"pods_used",
	"object_count_used",
}

func seedQuotaUsedLegacy242(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	path := filepath.Join("testdata", "quota_used_legacy242.sql")
	sqlBytes, err := os.ReadFile(path) //nolint:gosec // fixed test fixture
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), string(sqlBytes))
	require.NoError(t, err)
}

// newQuotaUsedMigrationDB builds a private version-243 database from the
// exact version-242 fixture. Every caller gets its own container; shared SQL is
// fine, a shared migrated database is not.
func newQuotaUsedMigrationDB(t *testing.T) (string, *pgxpool.Pool) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := setupMigratePostgres(t)
	runMigrationsTo(t, connStr, 242)
	pool, err := pgxpool.New(context.Background(), connStr)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	seedQuotaUsedLegacy242(t, pool)
	runMigrationsTo(t, connStr, 243)
	bindPrivateMigrationDB(t, pool)
	return connStr, pool
}

func newQuotaUsedFreshDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := setupMigratePostgres(t)
	runMigrationsUp(t, connStr)
	require.Equal(t, latestMigrationVersion, migrationVersion(t, connStr))
	pool, err := pgxpool.New(context.Background(), connStr)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	bindPrivateMigrationDB(t, pool)
	return pool
}

func requirePGCode(t *testing.T, err error, code string) { //nolint:unparam // every fence violation uses SQLSTATE 42501
	t.Helper()
	_ = requirePGError(t, err, code)
}

func requirePGError(t *testing.T, err error, code string) *pgconn.PgError {
	t.Helper()
	require.Error(t, err, "expected SQLSTATE %s", code)
	var pgErr *pgconn.PgError
	require.True(t, errors.As(err, &pgErr), "expected *pgconn.PgError, got %T: %v", err, err)
	require.Equal(t, code, pgErr.Code, "SQLSTATE: %s", pgErr.Message)
	return pgErr
}

func quotaOldInsertSQL(t *testing.T, table string, id int64) string {
	switch table {
	case "daily_namespace_quota_digests":
		return fmt.Sprintf(`INSERT INTO %s (id, org_id, cluster_uuid, namespace, quota_name, report_date)
			VALUES (%d, '%s', '%s', 'ns-old-%d', 'quota-a', DATE '2026-12-15')`, table, id, quotaFenceOrg, quotaFenceCluster, id)
	case "daily_cluster_quota_digests":
		return fmt.Sprintf(`INSERT INTO %s (id, org_id, cluster_uuid, cluster_quota_name, report_date)
			VALUES (%d, '%s', '%s', 'cq-old-%d', DATE '2026-12-15')`, table, id, quotaFenceOrg, quotaFenceCluster, id)
	case "quota_recommendation_sets":
		return fmt.Sprintf(`INSERT INTO %s (id, org_id, cluster_uuid, namespace, quota_name)
			VALUES (%d, '%s', '%s', 'ns-old-%d', 'quota-a')`, table, id, quotaFenceOrg, quotaFenceCluster, id)
	case "cluster_quota_recommendation_sets":
		return fmt.Sprintf(`INSERT INTO %s (id, org_id, cluster_uuid, cluster_quota_name)
			VALUES (%d, '%s', '%s', 'cq-old-%d')`, table, id, quotaFenceOrg, quotaFenceCluster, id)
	case "quota_recommendation_history":
		return fmt.Sprintf(`INSERT INTO %s (id, org_id, cluster_uuid, namespace, recommendation_type, risk_level)
			VALUES (%d, '%s', '%s', 'ns-old-%d', 'none', 'none')`, table, id, quotaFenceOrg, quotaFenceCluster, id)
	case "cluster_quota_recommendation_history":
		return fmt.Sprintf(`INSERT INTO %s (id, org_id, cluster_uuid, cluster_quota_name, resource, recommendation_type, risk_level)
			VALUES (%d, '%s', '%s', 'cq-old-%d', 'cpu_request', 'none', 'none')`, table, id, quotaFenceOrg, quotaFenceCluster, id)
	case "namespace_metric_samples_staging":
		return fmt.Sprintf(`INSERT INTO %s (run_id, manifest_id, org_id, cluster_uuid, namespace, bucket_date, schedule_type, interval_start)
			VALUES ('22222222-2222-2222-2222-222222222222', 'manifest-old-%d', '%s', '%s', 'ns-old-%d', DATE '2026-12-15', 'daily', TIMESTAMPTZ '2026-12-15 00:00:00+00')`,
			table, id, quotaFenceOrg, quotaFenceCluster, id)
	default:
		t.Fatalf("unknown fenced table %q", table)
		return ""
	}
}

// markerInsertStatement builds a minimal row with an explicit marker. The
// caller chooses the executor (pool or transaction).
func markerInsertStatement(t *testing.T, table string, id int64, marker int) string {
	t.Helper()
	switch table {
	case "daily_namespace_quota_digests":
		return fmt.Sprintf(`INSERT INTO %s (id, org_id, cluster_uuid, namespace, quota_name, report_date, used_semantics)
			VALUES (%d, '%s', '%s', 'ns-%d', 'quota-a', DATE '2026-12-15', %d)`, table, id, quotaFenceOrg, quotaFenceCluster, id, marker)
	case "daily_cluster_quota_digests":
		return fmt.Sprintf(`INSERT INTO %s (id, org_id, cluster_uuid, cluster_quota_name, report_date, used_semantics)
			VALUES (%d, '%s', '%s', 'cq-%d', DATE '2026-12-15', %d)`, table, id, quotaFenceOrg, quotaFenceCluster, id, marker)
	case "quota_recommendation_sets":
		return fmt.Sprintf(`INSERT INTO %s (id, org_id, cluster_uuid, namespace, quota_name, used_semantics)
			VALUES (%d, '%s', '%s', 'ns-%d', 'quota-a', %d)`, table, id, quotaFenceOrg, quotaFenceCluster, id, marker)
	case "cluster_quota_recommendation_sets":
		return fmt.Sprintf(`INSERT INTO %s (id, org_id, cluster_uuid, cluster_quota_name, used_semantics)
			VALUES (%d, '%s', '%s', 'cq-%d', %d)`, table, id, quotaFenceOrg, quotaFenceCluster, id, marker)
	case "quota_recommendation_history":
		return fmt.Sprintf(`INSERT INTO %s (id, org_id, cluster_uuid, namespace, recommendation_type, risk_level, used_semantics)
			VALUES (%d, '%s', '%s', 'ns-%d', 'none', 'none', %d)`, table, id, quotaFenceOrg, quotaFenceCluster, id, marker)
	case "cluster_quota_recommendation_history":
		return fmt.Sprintf(`INSERT INTO %s (id, org_id, cluster_uuid, cluster_quota_name, resource, recommendation_type, risk_level, used_semantics)
			VALUES (%d, '%s', '%s', 'cq-%d', 'cpu_request', 'none', 'none', %d)`, table, id, quotaFenceOrg, quotaFenceCluster, id, marker)
	default:
		t.Fatalf("not a marker table: %s", table)
		return ""
	}
}

func insertMarkerRow(t *testing.T, pool *pgxpool.Pool, table string, id int64) {
	t.Helper()
	_, err := pool.Exec(context.Background(), markerInsertStatement(t, table, id, 1))
	require.NoError(t, err)
}

func oldUpdateSQL(table string, id int64) string {
	switch table {
	case "daily_namespace_quota_digests", "daily_cluster_quota_digests":
		return fmt.Sprintf("UPDATE %s SET cpu_request_used = cpu_request_used WHERE id = %d", table, id)
	case "quota_recommendation_sets":
		return fmt.Sprintf("UPDATE %s SET cpu_request_used_millicores = cpu_request_used_millicores WHERE id = %d", table, id)
	case "cluster_quota_recommendation_sets":
		return fmt.Sprintf("UPDATE %s SET cpu_request_used = cpu_request_used WHERE id = %d", table, id)
	case "quota_recommendation_history", "cluster_quota_recommendation_history":
		return fmt.Sprintf("UPDATE %s SET current_used = current_used WHERE id = %d", table, id)
	case "namespace_metric_samples_staging":
		return fmt.Sprintf("UPDATE %s SET used_input_mask = used_input_mask WHERE manifest_id = 'manifest-zero'", table)
	default:
		return ""
	}
}

func deleteSQL(table string, id int64) string {
	if table == "namespace_metric_samples_staging" {
		return fmt.Sprintf("DELETE FROM %s WHERE manifest_id = 'manifest-zero'", table)
	}
	return fmt.Sprintf("DELETE FROM %s WHERE id = %d", table, id)
}

func withStatementTriggerDisabled(t *testing.T, pool *pgxpool.Pool, table, trigger string, fn func()) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, fmt.Sprintf("ALTER TABLE %s DISABLE TRIGGER %s", table, trigger))
	require.NoError(t, err)
	defer func() {
		_, enableErr := pool.Exec(ctx, fmt.Sprintf("ALTER TABLE %s ENABLE TRIGGER %s", table, trigger))
		require.NoError(t, enableErr)
	}()
	fn()
}

func withAllTriggersDisabled(t *testing.T, pool *pgxpool.Pool, tables []string, fn func()) {
	t.Helper()
	ctx := context.Background()
	for _, table := range tables {
		_, err := pool.Exec(ctx, fmt.Sprintf("ALTER TABLE %s DISABLE TRIGGER USER", table))
		require.NoError(t, err)
	}
	defer func() {
		for _, table := range tables {
			_, enableErr := pool.Exec(ctx, fmt.Sprintf("ALTER TABLE %s ENABLE TRIGGER USER", table))
			require.NoError(t, enableErr)
		}
	}()
	fn()
}

func assertMigrationObjectsPresent(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	for _, table := range quotaMarkerTables {
		assert.True(t, columnExists(t, pool, table, "used_semantics"), "%s.used_semantics", table)
	}
	for _, table := range quotaMaskTables {
		assert.True(t, columnExists(t, pool, table, "used_input_mask"), "%s.used_input_mask", table)
	}
	for table, trigger := range quotaStatementTriggers {
		var exists bool
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = $1 AND NOT tgisinternal)
		`, trigger).Scan(&exists))
		assert.True(t, exists, "trigger %s on %s", trigger, table)
	}
	for fn := range map[string]bool{
		"quota_used_writer_attested": true, "quota_used_fence_statement_guard": true,
		"quota_used_fence_row_guard": true, "activate_quota_used_writer_fence": true,
	} {
		var exists bool
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM pg_proc WHERE proname = $1)`, fn).Scan(&exists))
		assert.True(t, exists, "function %s", fn)
	}
	for _, removed := range []string{
		"qwf_stmt_ns_metric_staging",
		"qwf_row_daily_ns_used",
		"qwf_row_daily_ns_used_update",
	} {
		var exists bool
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = $1 AND NOT tgisinternal)`, removed).Scan(&exists))
		assert.False(t, exists, "prototype-only trigger %s must not be installed", removed)
	}
	var dailyGuard bool
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM pg_proc WHERE proname = 'daily_namespace_digest_used_guard')`).Scan(&dailyGuard))
	assert.False(t, dailyGuard, "daily_namespace_digests quarantine guard must not be installed")

	var controlExists bool
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT to_regclass('ros_quota_control.quota_used_writer_fence') IS NOT NULL`).Scan(&controlExists))
	assert.True(t, controlExists)
}

func assertExpandChecksNotValidated(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	for table, names := range expectedExpandChecks {
		for _, name := range names {
			var validated bool
			require.NoError(t, pool.QueryRow(ctx, `
				SELECT c.convalidated
				FROM pg_catalog.pg_constraint c
				JOIN pg_catalog.pg_class t ON t.oid = c.conrelid
				JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
				WHERE n.nspname = current_schema()
				  AND t.relname = $1 AND c.conname = $2
			`, table, name).Scan(&validated), "%s.%s", table, name)
			assert.False(t, validated, "%s.%s must remain NOT VALID after expand", table, name)
		}
	}
}

func assertDownBlocked(t *testing.T, connStr string, pool *pgxpool.Pool, want string) {
	t.Helper()
	err := migrateTo(t, connStr, 242)
	require.Error(t, err, "down must refuse %q", want)
	assert.True(t, strings.HasPrefix(err.Error(), "migration failed: downgrade 000243 blocked: "+want),
		"guard message must lead the error (got: %.240s)", err.Error())
	forceMigrationVersion(t, connStr, 243)
	require.Equal(t, uint(243), migrationVersion(t, connStr))
	assertMigrationObjectsPresent(t, pool)
}

func TestMigrationQuotaUsedPresence_SchemaAndLegacyMarkers(t *testing.T) {
	t.Run("upgraded 242 to 243 preserves legacy rows", func(t *testing.T) {
		_, pool := newQuotaUsedMigrationDB(t)
		ctx := context.Background()

		for _, table := range quotaMarkerTables {
			var nullable, def string
			require.NoError(t, pool.QueryRow(ctx, `
				SELECT is_nullable, COALESCE(column_default, '')
				FROM information_schema.columns
				WHERE table_schema='public' AND table_name=$1 AND column_name='used_semantics'
			`, table).Scan(&nullable, &def))
			assert.Equal(t, "NO", nullable, table)
			assert.Contains(t, def, "0", table)

			var rows, marked int
			require.NoError(t, pool.QueryRow(ctx,
				fmt.Sprintf(`SELECT count(*), count(*) FILTER (WHERE used_semantics = 0) FROM %s`, table),
			).Scan(&rows, &marked))
			assert.Equal(t, 3, rows, table)
			assert.Equal(t, rows, marked, "%s legacy rows must stay marker 0", table)
		}

		// Exact legacy values: zero, distinct positive, NULL. No backfill.
		var zeroUsed, positiveUsed *int64
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT cpu_request_used FROM daily_namespace_quota_digests WHERE id=1233001`).Scan(&zeroUsed))
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT cpu_request_used FROM daily_namespace_quota_digests WHERE id=1233002`).Scan(&positiveUsed))
		require.NotNil(t, zeroUsed)
		assert.Equal(t, int64(0), *zeroUsed)
		require.NotNil(t, positiveUsed)
		assert.Equal(t, int64(101), *positiveUsed)
		var nullUsed *int64
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT cpu_request_used FROM daily_namespace_quota_digests WHERE id=1233003`).Scan(&nullUsed))
		assert.Nil(t, nullUsed)

		var marker, mask int
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT used_semantics, used_input_mask FROM daily_namespace_quota_digests WHERE id=1233002`).Scan(&marker, &mask))
		assert.Equal(t, 0, marker)
		assert.Equal(t, 0, mask)

		for _, table := range []string{"quota_recommendation_sets", "cluster_quota_recommendation_sets"} {
			for _, col := range []string{"object_count_hard", "object_count_used"} {
				var nullable string
				require.NoError(t, pool.QueryRow(ctx, `
					SELECT is_nullable FROM information_schema.columns
					WHERE table_schema='public' AND table_name=$1 AND column_name=$2
				`, table, col).Scan(&nullable))
				assert.Equal(t, "YES", nullable, "%s.%s", table, col)
			}
			var complete bool
			require.NoError(t, pool.QueryRow(ctx,
				fmt.Sprintf(`SELECT capacity_complete FROM %s WHERE id=1233001`, table)).Scan(&complete))
			assert.False(t, complete)
			var nonNull int
			require.NoError(t, pool.QueryRow(ctx, fmt.Sprintf(
				`SELECT count(*) FROM %s WHERE object_count_hard IS NOT NULL OR object_count_used IS NOT NULL`, table),
			).Scan(&nonNull))
			assert.Equal(t, 0, nonNull)
		}

		var rows int
		var active bool
		var activatedAt, activatedBy *string
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM ros_quota_control.quota_used_writer_fence`).Scan(&rows))
		assert.Equal(t, 1, rows)
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT active, activated_at::text, activated_by FROM ros_quota_control.quota_used_writer_fence WHERE id=TRUE
		`).Scan(&active, &activatedAt, &activatedBy))
		assert.False(t, active)
		assert.Nil(t, activatedAt)
		assert.Nil(t, activatedBy)
		assertExpandChecksNotValidated(t, pool)
	})

	t.Run("fresh 0 to head has the same expand shape", func(t *testing.T) {
		pool := newQuotaUsedFreshDB(t)
		assertMigrationObjectsPresent(t, pool)
		assertExpandChecksNotValidated(t, pool)
		var active bool
		require.NoError(t, pool.QueryRow(context.Background(),
			`SELECT active FROM ros_quota_control.quota_used_writer_fence WHERE id=TRUE`).Scan(&active))
		assert.False(t, active)
	})
}

func TestMigrationQuotaUsedPresence_UsedInputMasks(t *testing.T) {
	_, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()

	for _, table := range quotaMaskTables {
		var nullable, def string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT is_nullable, COALESCE(column_default, '')
			FROM information_schema.columns
			WHERE table_schema='public' AND table_name=$1 AND column_name='used_input_mask'
		`, table).Scan(&nullable, &def))
		assert.Equal(t, "NO", nullable, table)
		assert.Contains(t, def, "0", table)
		var nonZero int
		require.NoError(t, pool.QueryRow(ctx,
			fmt.Sprintf(`SELECT count(*) FROM %s WHERE used_input_mask <> 0`, table)).Scan(&nonZero))
		assert.Equal(t, 0, nonZero, "%s legacy mask must be zero", table)
	}

	// Range CHECK exists on all five tables. The marker-bearing tables are
	// tested with marker 1 so the consistency CHECK cannot mask the range
	// violation; session_replication_role disables only the guards.
	for _, table := range quotaMaskTables {
		for _, bad := range []int{-1, 128} {
			t.Run(fmt.Sprintf("%s rejects %d", table, bad), func(t *testing.T) {
				tx, err := pool.Begin(ctx)
				require.NoError(t, err)
				defer func() { _ = tx.Rollback(ctx) }()
				_, err = tx.Exec(ctx, `SET LOCAL session_replication_role = 'replica'`)
				require.NoError(t, err)
				if table == "namespace_metric_samples_staging" {
					_, err = tx.Exec(ctx, `UPDATE namespace_metric_samples_staging
						SET used_input_mask = $1 WHERE manifest_id='manifest-zero'`, bad)
				} else {
					_, err = tx.Exec(ctx, fmt.Sprintf(
						`UPDATE %s SET used_semantics=1, used_input_mask=$1 WHERE id=1233001`, table), bad)
				}
				pgErr := requirePGError(t, err, "23514")
				assert.Equal(t, "chk_used_input_mask_range", pgErr.ConstraintName)
			})
		}
	}

	// Four tables: marker 0 cannot carry a non-zero mask.
	for _, table := range quotaMaskTables[:4] {
		t.Run(table+" rejects marker-0 non-zero mask", func(t *testing.T) {
			_, err := pool.Exec(ctx, fmt.Sprintf(
				`UPDATE %s SET used_input_mask=1 WHERE id=1233001`, table))
			pgErr := requirePGError(t, err, "23514")
			assert.Equal(t, "chk_used_semantics_mask", pgErr.ConstraintName)
		})
	}

	// Staging has no marker and accepts all valid mask bits.
	_, err := pool.Exec(ctx, `
		UPDATE namespace_metric_samples_staging SET used_input_mask=127
		WHERE manifest_id='manifest-zero'`)
	require.NoError(t, err)
	var mask int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT used_input_mask FROM namespace_metric_samples_staging WHERE manifest_id='manifest-zero'
	`).Scan(&mask))
	assert.Equal(t, 127, mask)
}

func TestQuotaUsedFence_DownRefusesActiveFence(t *testing.T) {
	connStr, pool := newQuotaUsedMigrationDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	assertDownBlocked(t, connStr, pool, "quota used writer fence is active")
}

func TestQuotaUsedFence_DownRefusesMarkerOneRows(t *testing.T) {
	connStr, pool := newQuotaUsedMigrationDB(t)
	for i, table := range quotaMarkerTables {
		t.Run(table, func(t *testing.T) {
			id := int64(4242000 + i)
			withAllTriggersDisabled(t, pool, []string{table}, func() {
				insertMarkerRow(t, pool, table, id)
			})
			assertDownBlocked(t, connStr, pool, "used_semantics marker 1 rows exist")
			withAllTriggersDisabled(t, pool, []string{table}, func() {
				_, err := pool.Exec(context.Background(), fmt.Sprintf("DELETE FROM %s WHERE id=%d", table, id))
				require.NoError(t, err)
			})
		})
	}
}

func TestQuotaUsedFence_DownRefusesUsedInputMask(t *testing.T) {
	connStr, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()

	for i, table := range quotaMaskTables {
		t.Run(table, func(t *testing.T) {
			if table == "namespace_metric_samples_staging" {
				_, err := pool.Exec(ctx, `
					UPDATE namespace_metric_samples_staging SET used_input_mask=1
					WHERE manifest_id='manifest-zero'`)
				require.NoError(t, err)
			} else {
				id := int64(4343000 + i)
				withAllTriggersDisabled(t, pool, []string{table}, func() {
					insertMarkerRow(t, pool, table, id)
					_, err := pool.Exec(ctx, fmt.Sprintf(
						`UPDATE %s SET used_input_mask=1 WHERE id=%d`, table, id))
					require.NoError(t, err)
				})
			}

			// The mask guard must win over the marker guard.
			assertDownBlocked(t, connStr, pool, "used_input_mask is non-zero")

			if table == "namespace_metric_samples_staging" {
				_, err := pool.Exec(ctx, `
					UPDATE namespace_metric_samples_staging SET used_input_mask=0
					WHERE manifest_id='manifest-zero'`)
				require.NoError(t, err)
			} else {
				id := int64(4343000 + i)
				withAllTriggersDisabled(t, pool, []string{table}, func() {
					_, err := pool.Exec(ctx, fmt.Sprintf("DELETE FROM %s WHERE id=%d", table, id))
					require.NoError(t, err)
				})
			}
		})
	}
}

func TestQuotaUsedFence_DownRefusesObjectCountState(t *testing.T) {
	connStr, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()

	for _, tc := range []struct{ table, column string }{
		{"quota_recommendation_sets", "object_count_hard"},
		{"quota_recommendation_sets", "object_count_used"},
		{"cluster_quota_recommendation_sets", "object_count_hard"},
		{"cluster_quota_recommendation_sets", "object_count_used"},
	} {
		t.Run(tc.table+"/"+tc.column, func(t *testing.T) {
			_, err := pool.Exec(ctx, fmt.Sprintf(
				`UPDATE %s SET %s=1 WHERE id=1233001`, tc.table, tc.column))
			require.NoError(t, err)
			assertDownBlocked(t, connStr, pool,
				fmt.Sprintf("new object_count state in %s.%s", tc.table, tc.column))
			_, err = pool.Exec(ctx, fmt.Sprintf(
				`UPDATE %s SET %s=NULL WHERE id=1233001`, tc.table, tc.column))
			require.NoError(t, err)
		})
	}
}

func TestQuotaUsedFence_DownRefusesNullInNewlyNullableUsedColumns(t *testing.T) {
	connStr, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()

	for _, col := range quotaNewlyNullableUsedColumns {
		t.Run(col, func(t *testing.T) {
			_, err := pool.Exec(ctx, fmt.Sprintf(
				`UPDATE namespace_metric_samples_staging SET %s=NULL WHERE manifest_id='manifest-zero'`, col))
			require.NoError(t, err)
			assertDownBlocked(t, connStr, pool,
				"NULL in newly nullable used column namespace_metric_samples_staging."+col)
			_, err = pool.Exec(ctx, fmt.Sprintf(
				`UPDATE namespace_metric_samples_staging SET %s=0 WHERE manifest_id='manifest-zero'`, col))
			require.NoError(t, err)
		})
	}
}

func TestQuotaUsedFence_DownDropsDerivedCapacityCompleteAndReupFailsClosed(t *testing.T) {
	connStr, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()

	for _, table := range []string{"quota_recommendation_sets", "cluster_quota_recommendation_sets"} {
		_, err := pool.Exec(ctx, fmt.Sprintf(
			`UPDATE %s SET capacity_complete=TRUE WHERE id=1233001`, table))
		require.NoError(t, err)
	}

	// No guard on derived capacity_complete: down succeeds.
	runMigrationsTo(t, connStr, 242)
	assert.False(t, columnExists(t, pool, "quota_recommendation_sets", "capacity_complete"))
	assert.False(t, columnExists(t, pool, "cluster_quota_recommendation_sets", "capacity_complete"))

	runMigrationsTo(t, connStr, 243)
	for _, table := range []string{"quota_recommendation_sets", "cluster_quota_recommendation_sets"} {
		var complete bool
		require.NoError(t, pool.QueryRow(ctx,
			fmt.Sprintf(`SELECT capacity_complete FROM %s WHERE id=1233001`, table)).Scan(&complete))
		assert.False(t, complete, "%s must re-certify from false, not restore stale derived state", table)
	}
}

func TestBindPrivateMigrationDBRoutesAndRestoresGlobals(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	ctx := context.Background()
	restoreOriginal := database.SuspendForceTestPool()
	t.Cleanup(restoreOriginal)

	// Prior, distinguishable process-global state.
	priorConn := setupMigratePostgres(t)
	priorPool, err := pgxpool.New(ctx, priorConn)
	require.NoError(t, err)
	t.Cleanup(priorPool.Close)
	priorGorm, priorSQL := openDedicatedTestGORMHandle(t, priorPool)
	t.Cleanup(func() { require.NoError(t, priorSQL.Close()) })
	database.SetForceTestPool(priorPool)
	database.DB = priorGorm

	// Target private database.
	targetConn := setupMigratePostgres(t)
	runMigrationsTo(t, targetConn, 243)
	targetPool, err := pgxpool.New(ctx, targetConn)
	require.NoError(t, err)
	t.Cleanup(targetPool.Close)

	var priorDB string
	var priorPort int
	var priorSystemID int64
	require.NoError(t, priorPool.QueryRow(ctx,
		`SELECT current_database(), inet_server_port(), system_identifier FROM pg_control_system()`,
	).Scan(&priorDB, &priorPort, &priorSystemID))
	var targetDB string
	var targetPort int
	var targetSystemID int64
	require.NoError(t, targetPool.QueryRow(ctx,
		`SELECT current_database(), inet_server_port(), system_identifier FROM pg_control_system()`,
	).Scan(&targetDB, &targetPort, &targetSystemID))
	require.NotEqual(t, priorSystemID, targetSystemID, "the two private databases must be distinguishable")

	t.Run("routes both production handles to the private database", func(t *testing.T) {
		bindPrivateMigrationDB(t, targetPool)

		require.Same(t, targetPool, database.GetPool())
		var gotDB string
		var gotPort int
		var gotSystemID int64
		require.NoError(t, database.GetDB().Raw(
			`SELECT current_database(), inet_server_port(), system_identifier FROM pg_control_system()`,
		).Row().Scan(&gotDB, &gotPort, &gotSystemID))
		assert.Equal(t, targetDB, gotDB)
		assert.Equal(t, targetPort, gotPort)
		assert.Equal(t, targetSystemID, gotSystemID)
		assert.NotEqual(t, priorSystemID, gotSystemID)

		var poolSystemID int64
		require.NoError(t, database.GetPool().QueryRow(ctx,
			`SELECT system_identifier FROM pg_control_system()`).Scan(&poolSystemID))
		assert.Equal(t, targetSystemID, poolSystemID)
	})

	// One explicit cleanup in the helper must restore the exact prior state.
	require.Same(t, priorPool, database.GetPool())
	require.Same(t, priorPool, database.Pool)
	require.Same(t, priorGorm, database.DB)
	var restoredSystemID int64
	require.NoError(t, database.GetDB().Raw(
		`SELECT system_identifier FROM pg_control_system()`).Row().Scan(&restoredSystemID))
	assert.Equal(t, priorSystemID, restoredSystemID)
}

func TestMigrationQuotaUsedPresence_StagingAcceptsUnknown(t *testing.T) {
	_, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()

	for _, col := range quotaNewlyNullableUsedColumns {
		var nullable, def string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT is_nullable, COALESCE(column_default, '')
			FROM information_schema.columns
			WHERE table_schema='public' AND table_name='namespace_metric_samples_staging' AND column_name=$1
		`, col).Scan(&nullable, &def))
		assert.Equal(t, "YES", nullable, col)
		assert.Contains(t, def, "0", "%s default must stay 0", col)
	}

	// Hard/object-count-hard and non-used columns stay NOT NULL.
	for _, col := range []string{
		"cpu_request_hard_mc", "cpu_limit_hard_mc", "memory_request_hard_bytes",
		"memory_limit_hard_bytes", "storage_request_hard_bytes", "pods_hard", "object_count_hard",
	} {
		var nullable string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT is_nullable FROM information_schema.columns
			WHERE table_schema='public' AND table_name='namespace_metric_samples_staging' AND column_name=$1
		`, col).Scan(&nullable))
		assert.Equal(t, "NO", nullable, col)
	}

	// Explicit NULL in every newly nullable column, then read it back.
	for _, col := range quotaNewlyNullableUsedColumns {
		_, err := pool.Exec(ctx, fmt.Sprintf(
			`UPDATE namespace_metric_samples_staging SET %s = NULL WHERE manifest_id='manifest-zero'`, col))
		require.NoError(t, err, col)
		var isNull bool
		require.NoError(t, pool.QueryRow(ctx, fmt.Sprintf(
			`SELECT %s IS NULL FROM namespace_metric_samples_staging WHERE manifest_id='manifest-zero'`, col),
		).Scan(&isNull))
		assert.True(t, isNull, col)
	}
	// Omitted used columns still default to observed zero. Explicit NULL is the
	// unknown representation and must be accepted in every newly nullable column.
	_, err := pool.Exec(ctx, `INSERT INTO namespace_metric_samples_staging (
		run_id, manifest_id, org_id, cluster_uuid, namespace, bucket_date,
		schedule_type, interval_start, cpu_request_used_mc, cpu_limit_used_mc,
		memory_request_used_bytes, memory_limit_used_bytes,
		storage_request_used_bytes, pods_used, object_count_used)
		VALUES ('22222222-2222-2222-2222-222222222222', 'manifest-all-unknown', $1, $2,
		'ns-unknown', DATE '2026-12-15', 'daily', TIMESTAMPTZ '2026-12-15 00:00:00+00',
		NULL, NULL, NULL, NULL, NULL, NULL, NULL)`, quotaFenceOrg, quotaFenceCluster)
	require.NoError(t, err)
	var nulls int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FROM namespace_metric_samples_staging
		WHERE manifest_id='manifest-all-unknown'
		  AND cpu_request_used_mc IS NULL AND cpu_limit_used_mc IS NULL
		  AND memory_request_used_bytes IS NULL AND memory_limit_used_bytes IS NULL
		  AND storage_request_used_bytes IS NULL AND pods_used IS NULL AND object_count_used IS NULL
	`).Scan(&nulls))
	assert.Equal(t, 1, nulls)
}
