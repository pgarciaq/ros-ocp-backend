package engine

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
)

func quotaFenceRealAppSchema(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var schemaRef string
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT format('%I', n.nspname)
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = 'daily_namespace_quota_digests'
		  AND c.relkind IN ('r', 'p')
		  AND c.relpersistence = 'p'
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		ORDER BY n.nspname
		LIMIT 1
	`).Scan(&schemaRef))
	return schemaRef
}

// newQuotaFenceOrdinaryRole creates a production-shaped non-owner writer.
// It receives ONLY application-schema DML. Control-schema privileges come
// exclusively from the migration's PUBLIC ACLs: no test-injected grant may
// make a positive non-owner case pass (or hide a missing ACL).
func newQuotaFenceOrdinaryRole(
	t *testing.T, connStr string, pool *pgxpool.Pool, role, password string, //nolint:unparam // fixed fixture credential
) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	appSchema := quotaFenceRealAppSchema(t, pool)

	allTables := append(append([]string{}, quotaMarkerTables...), "namespace_metric_samples_staging")
	allTables = append(allTables, "daily_namespace_digests")
	rows, err := pool.Query(ctx, `
		SELECT c.relname
		FROM pg_catalog.pg_inherits i
		JOIN pg_catalog.pg_class c ON c.oid = i.inhrelid
		WHERE i.inhparent = 'daily_namespace_digests'::pg_catalog.regclass
		ORDER BY c.oid
	`)
	require.NoError(t, err)
	for rows.Next() {
		var child string
		require.NoError(t, rows.Scan(&child))
		allTables = append(allTables, child)
	}
	require.NoError(t, rows.Err())
	rows.Close()

	stmts := []string{
		fmt.Sprintf(`CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE`, role, password),
		fmt.Sprintf(`GRANT USAGE ON SCHEMA %s TO %s`, appSchema, role),
	}
	for _, table := range allTables {
		stmts = append(stmts, fmt.Sprintf(
			`GRANT SELECT, INSERT, UPDATE, DELETE ON %s.%s TO %s`, appSchema, table, role))
	}
	for _, stmt := range stmts {
		_, err := pool.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}

	cfg, err := pgxpool.ParseConfig(connStr)
	require.NoError(t, err)
	cfg.ConnConfig.User = role
	cfg.ConnConfig.Password = password
	cfg.ConnConfig.RuntimeParams["search_path"] = appSchema + ", public"
	cfg.MaxConns = 2
	ordinary, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(ordinary.Close)
	return ordinary
}

func createTempFenceControl(t *testing.T, conn *pgxpool.Conn, active bool) {
	t.Helper()
	ctx := context.Background()
	_, err := conn.Exec(ctx, `DROP TABLE IF EXISTS pg_temp.quota_used_writer_fence`)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `
		CREATE TEMP TABLE quota_used_writer_fence (
			id BOOLEAN PRIMARY KEY DEFAULT TRUE,
			active BOOLEAN NOT NULL DEFAULT FALSE,
			activated_at TIMESTAMPTZ,
			activated_by TEXT
		)
	`)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `INSERT INTO quota_used_writer_fence (id, active) VALUES (TRUE, $1)`, active)
	require.NoError(t, err)
}

func createTempActivationShadows(t *testing.T, conn *pgxpool.Conn, _ []string) {
	t.Helper()
	names := append([]string{}, quotaMarkerTables...)
	for _, name := range names {
		_, err := conn.Exec(context.Background(), fmt.Sprintf(`CREATE TEMP TABLE %s ()`, name))
		require.NoError(t, err)
	}
}

func TestQuotaUsedFence_TempShadowCannotBypassActiveFence(t *testing.T) {
	connStr, owner := newQuotaUsedMigrationDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, owner))
	ordinary := newQuotaFenceOrdinaryRole(t, connStr, owner, "shadow_old_writer", "shadow-pass")
	ctx := context.Background()

	conn, err := ordinary.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	createTempFenceControl(t, conn, false)

	const id int64 = 6161001
	_, err = conn.Exec(ctx, quotaOldInsertSQL(t, "daily_namespace_quota_digests", id))
	pgErr := requirePGError(t, err, "42501")
	assert.Contains(t, pgErr.Message, "unattested")

	var rows int
	require.NoError(t, owner.QueryRow(ctx,
		`SELECT count(*) FROM daily_namespace_quota_digests WHERE id=$1`, id).Scan(&rows))
	assert.Zero(t, rows, "shadowed old DML must not reach the real table")
}

func TestQuotaUsedFence_TempShadowCannotForgeMarkerOneWhileInactive(t *testing.T) {
	connStr, owner := newQuotaUsedMigrationDB(t)
	ordinary := newQuotaFenceOrdinaryRole(t, connStr, owner, "shadow_marker_writer", "shadow-pass")
	ctx := context.Background()

	conn, err := ordinary.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	createTempFenceControl(t, conn, true)

	tx, err := conn.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `SELECT pg_catalog.set_config('ros.quota_used_writer', 'v1', TRUE)`)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, markerInsertStatement(t, "daily_namespace_quota_digests", 6162001, 1))
	pgErr := requirePGError(t, err, "42501")
	assert.Contains(t, pgErr.Message, "marker-1 insert")
}

func TestQuotaUsedFence_RequireActiveTxIgnoresTempShadow(t *testing.T) {
	connStr, owner := newQuotaUsedMigrationDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, owner))
	ordinary := newQuotaFenceOrdinaryRole(t, connStr, owner, "shadow_pgfence", "shadow-pass")
	ctx := context.Background()

	t.Run("real active is not hidden by TEMP active=false", func(t *testing.T) {
		conn, err := ordinary.Acquire(ctx)
		require.NoError(t, err)
		defer conn.Release()
		createTempFenceControl(t, conn, false)

		tx, err := conn.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
		var setting string
		require.NoError(t, tx.QueryRow(ctx,
			`SELECT current_setting('ros.quota_used_writer', TRUE)`).Scan(&setting))
		assert.Equal(t, "v1", setting)
	})

	testutil.EnsureInactiveQuotaUsedWriterFence(t, owner)
	t.Run("real inactive is not bypassed by TEMP active=true", func(t *testing.T) {
		conn, err := ordinary.Acquire(ctx)
		require.NoError(t, err)
		defer conn.Release()
		createTempFenceControl(t, conn, true)

		tx, err := conn.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		err = pgfence.RequireActiveTx(ctx, tx)
		require.ErrorIs(t, err, pgfence.ErrFenceInactive)
	})
}

func quotaFenceDSNWithSearchPath(t *testing.T, connStr, searchPath string) string {
	t.Helper()
	u, err := url.Parse(connStr)
	require.NoError(t, err)
	q := u.Query()
	q.Set("search_path", searchPath)
	u.RawQuery = q.Encode()
	return u.String()
}

func TestQuotaUsedFence_CustomApplicationSchemaCaptured(t *testing.T) {
	const appSchema = "ros_app_custom"
	baseConnStr := setupMigratePostgres(t)
	ctx := context.Background()

	admin, err := pgxpool.New(ctx, baseConnStr)
	require.NoError(t, err)
	_, err = admin.Exec(ctx, `CREATE SCHEMA `+appSchema)
	require.NoError(t, err)
	admin.Close()

	migrationConnStr := quotaFenceDSNWithSearchPath(t, baseConnStr, appSchema+", public")
	runMigrationsTo(t, migrationConnStr, 242)

	cfg, err := pgxpool.ParseConfig(baseConnStr)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["search_path"] = appSchema + ", public"
	owner, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(owner.Close)
	seedQuotaUsedLegacy242(t, owner)
	runMigrationsTo(t, migrationConnStr, 243)

	var installedSchema string
	require.NoError(t, owner.QueryRow(ctx, `
		SELECT application_schema FROM ros_quota_control.quota_used_installation WHERE id=TRUE
	`).Scan(&installedSchema))
	assert.Equal(t, appSchema, installedSchema)

	rows, err := owner.Query(ctx, `
		SELECT p.proname, o.option_value
		FROM pg_catalog.pg_proc p
		JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		CROSS JOIN LATERAL pg_catalog.pg_options_to_table(p.proconfig) o
		WHERE n.nspname = $1
		  AND p.proname IN (
			'quota_used_writer_attested',
			'quota_used_fence_statement_guard',
			'quota_used_fence_row_guard',
			'activate_quota_used_writer_fence'
		  )
		  AND o.option_name = 'search_path'
	`, appSchema)
	require.NoError(t, err)
	gotPaths := map[string]string{}
	for rows.Next() {
		var fn, path string
		require.NoError(t, rows.Scan(&fn, &path))
		gotPaths[fn] = path
	}
	require.NoError(t, rows.Err())
	rows.Close()
	require.Len(t, gotPaths, 4)
	for fn, path := range gotPaths {
		assert.Equal(t, appSchema+", pg_catalog, pg_temp", path, fn)
	}

	// The down path must use the captured custom schema too, not the
	// migration session's current/default schema. Re-up restores the fence.
	runMigrationsTo(t, migrationConnStr, 242)
	var controlExists bool
	require.NoError(t, owner.QueryRow(ctx, `
		SELECT to_regclass('ros_quota_control.quota_used_writer_fence') IS NOT NULL
	`).Scan(&controlExists))
	assert.False(t, controlExists)
	runMigrationsTo(t, migrationConnStr, 243)

	ordinary := newQuotaFenceOrdinaryRole(t, baseConnStr, owner, "shadow_custom", "shadow-pass")
	conn, err := ordinary.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()

	// Ordinary pre-activation legacy writes remain valid in the captured
	// application schema.
	_, err = conn.Exec(ctx, quotaOldInsertSQL(t, "daily_namespace_quota_digests", 6164001))
	require.NoError(t, err)

	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, owner))
	createTempFenceControl(t, conn, false)
	_, err = conn.Exec(ctx, quotaOldInsertSQL(t, "daily_namespace_quota_digests", 6164002))
	pgErr := requirePGError(t, err, "42501")
	assert.Contains(t, pgErr.Message, "unattested")
}

func createQuotaFenceDownShadow(t *testing.T, pool *pgxpool.Pool, appSchema string) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `CREATE SCHEMA quota_shadow`)
	require.NoError(t, err)

	tables := append(append([]string{}, quotaMarkerTables...), "namespace_metric_samples_staging")
	for _, table := range tables {
		_, err := pool.Exec(ctx, fmt.Sprintf(
			`CREATE TABLE quota_shadow.%s (LIKE %s.%s INCLUDING ALL)`,
			table, appSchema, table,
		))
		require.NoError(t, err, table)
	}
	_, err = pool.Exec(ctx, `
		CREATE TABLE quota_shadow.quota_used_writer_fence
			(LIKE ros_quota_control.quota_used_writer_fence INCLUDING ALL)
	`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO quota_shadow.quota_used_writer_fence (id, active)
		VALUES (TRUE, FALSE)
	`)
	require.NoError(t, err)
}

func requireQuotaFenceDownBlockedWithShadow(t *testing.T, pool *pgxpool.Pool, want string) {
	t.Helper()
	downSQL, err := os.ReadFile(filepath.Join(
		testutil.MigrationsPath(), "000243_quota_used_presence.down.sql"))
	require.NoError(t, err)

	tx, err := pool.Begin(context.Background())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = tx.Exec(context.Background(), `SET LOCAL search_path TO quota_shadow, public`)
	require.NoError(t, err)
	_, err = tx.Exec(context.Background(), string(downSQL))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "downgrade 000243 blocked: "+want)
}

func TestQuotaUsedFence_DownGuardsIgnoreCallerSearchPath(t *testing.T) {
	_, pool := newQuotaUsedMigrationDB(t)
	appSchema := quotaFenceRealAppSchema(t, pool)
	createQuotaFenceDownShadow(t, pool, appSchema)

	t.Run("active fence cannot be hidden by a shadow control row", func(t *testing.T) {
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
		requireQuotaFenceDownBlockedWithShadow(t, pool,
			"quota used writer fence is active")
	})

	testutil.EnsureInactiveQuotaUsedWriterFence(t, pool)
	t.Run("real marker-1 rows cannot be hidden by empty shadow tables", func(t *testing.T) {
		withAllTriggersDisabled(t, pool, []string{"daily_namespace_quota_digests"}, func() {
			insertMarkerRow(t, pool, "daily_namespace_quota_digests", 6165001)
		})
		requireQuotaFenceDownBlockedWithShadow(t, pool,
			"used_semantics marker 1 rows exist")
	})
}

func TestQuotaUsedFence_ActivationControlIgnoresTempShadow(t *testing.T) {
	_, owner := newQuotaUsedMigrationDB(t)
	ctx := context.Background()

	conn, err := owner.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()

	// TEMP active=true must not hide the real inactive state: this caller is
	// still the legitimate transition winner.
	createTempFenceControl(t, conn, true)
	var activated bool
	require.NoError(t, conn.QueryRow(ctx,
		`SELECT activate_quota_used_writer_fence()`).Scan(&activated))
	assert.True(t, activated)
	var realActive bool
	require.NoError(t, owner.QueryRow(ctx,
		`SELECT active FROM ros_quota_control.quota_used_writer_fence WHERE id=TRUE`).Scan(&realActive))
	assert.True(t, realActive)
	var firstActivatedAt, firstActivatedBy string
	require.NoError(t, owner.QueryRow(ctx, `
		SELECT activated_at::text, activated_by
		FROM ros_quota_control.quota_used_writer_fence WHERE id=TRUE
	`).Scan(&firstActivatedAt, &firstActivatedBy))

	// TEMP active=false must not make an already-active real fence look like
	// an unclaimed transition or rewrite its activation metadata.
	createTempFenceControl(t, conn, false)
	require.NoError(t, conn.QueryRow(ctx,
		`SELECT activate_quota_used_writer_fence()`).Scan(&activated))
	assert.False(t, activated)
	var secondActivatedAt, secondActivatedBy string
	require.NoError(t, owner.QueryRow(ctx, `
		SELECT activated_at::text, activated_by
		FROM ros_quota_control.quota_used_writer_fence WHERE id=TRUE
	`).Scan(&secondActivatedAt, &secondActivatedBy))
	assert.Equal(t, firstActivatedAt, secondActivatedAt)
	assert.Equal(t, firstActivatedBy, secondActivatedBy)
}

func TestQuotaUsedFence_ActivationLocksRealTablesDespiteTempShadows(t *testing.T) {
	_, owner := newQuotaUsedMigrationDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, owner))
	ctx := context.Background()

	conn, err := owner.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	createTempActivationShadows(t, conn, nil)
	createTempFenceControl(t, conn, true)

	type lockTarget struct {
		name    string
		lockSQL string
	}
	targets := make([]lockTarget, 0, len(quotaMarkerTables))
	for _, table := range quotaMarkerTables {
		targets = append(targets, lockTarget{table,
			fmt.Sprintf("LOCK TABLE %s IN ROW EXCLUSIVE MODE", table)})
	}

	for _, target := range targets {
		t.Run("real lock "+target.name, func(t *testing.T) {
			holder, err := owner.Acquire(ctx)
			require.NoError(t, err)
			tx, err := holder.Begin(ctx)
			require.NoError(t, err)
			_, err = tx.Exec(ctx, target.lockSQL)
			require.NoError(t, err)

			ch := make(chan fenceActivationResult, 1)
			go func() {
				var activated bool
				err := conn.QueryRow(ctx,
					`SELECT activate_quota_used_writer_fence()`).Scan(&activated)
				ch <- fenceActivationResult{activated: activated, err: err}
			}()

			select {
			case result := <-ch:
				_ = tx.Rollback(ctx)
				holder.Release()
				t.Fatalf("activation did not lock real %s: completed through TEMP shadows: %+v",
					target.name, result)
			case <-time.After(300 * time.Millisecond):
			}

			require.NoError(t, tx.Rollback(ctx))
			holder.Release()
			assert.False(t, waitFenceActivationResult(t, ch),
				"activation must still complete normally after the real lock is released")
		})
	}
}
