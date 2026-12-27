package engine

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
)

func insertMarkerTx(t *testing.T, ctx context.Context, tx pgx.Tx, table string, id int64, marker int) {
	t.Helper()
	_, err := tx.Exec(ctx, markerInsertStatement(t, table, id, marker))
	require.NoError(t, err)
}

// manualAttestedTx is a test-only fixture for states the production API must
// not make easy: it sets the transaction-local GUC directly, without proving
// the fence active. The row guard must independently enforce both conditions.
func manualAttestedTx(t *testing.T, pool *pgxpool.Pool) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `SELECT set_config('ros.quota_used_writer', 'v1', TRUE)`)
	require.NoError(t, err)
	return tx
}

func TestQuotaUsedFence_AttestationIsTransactionLocal(t *testing.T) {
	_, pool := newQuotaUsedMigrationDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()

	conn, err := pool.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()

	assertNoAttestation := func(tx pgx.Tx) {
		t.Helper()
		// PostgreSQL keeps a custom GUC's placeholder after SET LOCAL is
		// cleared, so current_setting(..., true) reads '' rather than SQL
		// NULL. Normalize both representations of "no setting" and assert
		// that the transaction-local v1 value did not survive.
		var cleared bool
		require.NoError(t, tx.QueryRow(ctx,
			`SELECT NULLIF(current_setting('ros.quota_used_writer', true), '') IS NULL`).Scan(&cleared))
		assert.True(t, cleared, "attestation must not leak into the next transaction on this session")
	}

	// Production path: RequireActiveTx attests transaction-locally.
	tx, err := conn.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
	var setting string
	require.NoError(t, tx.QueryRow(ctx,
		`SELECT current_setting('ros.quota_used_writer', true)`).Scan(&setting))
	assert.Equal(t, "v1", setting)
	require.NoError(t, tx.Commit(ctx))

	tx, err = conn.Begin(ctx)
	require.NoError(t, err)
	assertNoAttestation(tx)
	require.NoError(t, tx.Rollback(ctx))

	// Direct set_config(..., TRUE) fixture: also transaction-local on commit.
	tx, err = conn.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `SELECT set_config('ros.quota_used_writer', 'v1', TRUE)`)
	require.NoError(t, err)
	require.NoError(t, tx.QueryRow(ctx,
		`SELECT current_setting('ros.quota_used_writer', true)`).Scan(&setting))
	assert.Equal(t, "v1", setting)
	require.NoError(t, tx.Commit(ctx))

	tx, err = conn.Begin(ctx)
	require.NoError(t, err)
	assertNoAttestation(tx)
	require.NoError(t, tx.Rollback(ctx))

	// Rollback path as well.
	tx, err = conn.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `SELECT set_config('ros.quota_used_writer', 'v1', TRUE)`)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback(ctx))

	tx, err = conn.Begin(ctx)
	require.NoError(t, err)
	assertNoAttestation(tx)
	require.NoError(t, tx.Rollback(ctx))
}

func TestQuotaUsedFence_MissingSingletonFailsClosed(t *testing.T) {
	_, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()

	// A deleted control row must not silently reopen fenced tables. This is
	// reachable through manual damage or a bad restore; production
	// RequireActiveTx must also refuse to attest in this state.
	_, err := pool.Exec(ctx, `DELETE FROM ros_quota_control.quota_used_writer_fence`)
	require.NoError(t, err)

	execManual := func(stmt string) error {
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = tx.Exec(ctx, `SELECT set_config('ros.quota_used_writer', 'v1', TRUE)`)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, stmt)
		return err
	}

	allTables := append([]string{}, quotaMarkerTables...)
	for i, table := range allTables {
		t.Run("unattested DML "+table, func(t *testing.T) {
			id := int64(5656000 + i)
			_, err := pool.Exec(ctx, quotaOldInsertSQL(t, table, id))
			pgErr := requirePGError(t, err, "42501")
			assert.Contains(t, pgErr.Message, "singleton control row is missing")

			_, err = pool.Exec(ctx, oldUpdateSQL(table, 1233001))
			requirePGCode(t, err, "42501")
			_, err = pool.Exec(ctx, deleteSQL(table, 1233001))
			requirePGCode(t, err, "42501")
		})

		t.Run("manual attestation does not bypass missing singleton "+table, func(t *testing.T) {
			id := int64(5657000 + i)
			var stmt string
			if table == "namespace_metric_samples_staging" {
				stmt = quotaOldInsertSQL(t, table, id)
			} else {
				// Marker 0 isolates the statement guard: the row guard would
				// permit this state if the statement layer allowed it.
				stmt = markerInsertStatement(t, table, id, 0)
			}
			err := execManual(stmt)
			pgErr := requirePGError(t, err, "42501")
			assert.Contains(t, pgErr.Message, "singleton control row is missing")

			// Marker-0 UPDATE/DELETE must also be denied even though the row
			// guard only protects marker-1 provenance. Use a fresh transaction
			// per statement: the first 42501 aborts its transaction.
			err = execManual(oldUpdateSQL(table, 1233001))
			requirePGCode(t, err, "42501")
			err = execManual(deleteSQL(table, 1233001))
			requirePGCode(t, err, "42501")
		})
	}

	// With the statement trigger disabled, the row guard must still deny a
	// marker-1 write while the control row is absent.
	for i, table := range quotaMarkerTables {
		t.Run("row guard missing singleton "+table, func(t *testing.T) {
			withStatementTriggerDisabled(t, pool, table, quotaStatementTriggers[table], func() {
				tx := manualAttestedTx(t, pool)
				defer func() { _ = tx.Rollback(ctx) }()
				_, err := tx.Exec(ctx, markerInsertStatement(t, table, int64(5658000+i), 1))
				requirePGCode(t, err, "42501")
			})
		})
	}

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	err = pgfence.RequireActiveTx(ctx, tx)
	require.Error(t, err)
	assert.NotErrorIs(t, err, pgfence.ErrFenceInactive,
		"a missing singleton is an integrity error, not an ordinary inactive fence")
}

func TestQuotaUsedFence_PreActivationLegacyWritesAndMarkerOneProtection(t *testing.T) {
	_, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()

	// Old writes (no used_semantics, no attestation) remain valid on marker-0
	// rows before activation.
	for i, table := range quotaMarkerTables {
		t.Run("legacy "+table, func(t *testing.T) {
			id := int64(5151000 + i)
			_, err := pool.Exec(ctx, quotaOldInsertSQL(t, table, id))
			require.NoError(t, err)
			var marker int
			require.NoError(t, pool.QueryRow(ctx,
				fmt.Sprintf(`SELECT used_semantics FROM %s WHERE id=%d`, table, id)).Scan(&marker))
			assert.Equal(t, 0, marker)

			_, err = pool.Exec(ctx, oldUpdateSQL(table, 1233001))
			require.NoError(t, err, "old UPDATE of a marker-0 row must succeed")

			_, err = pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE id=%d`, table, id))
			require.NoError(t, err, "old DELETE of a marker-0 row must succeed")
		})
	}
	t.Run("legacy staging", func(t *testing.T) {
		_, err := pool.Exec(ctx, quotaOldInsertSQL(t, "namespace_metric_samples_staging", 5151999))
		require.NoError(t, err)
		_, err = pool.Exec(ctx, oldUpdateSQL("namespace_metric_samples_staging", 0))
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `DELETE FROM namespace_metric_samples_staging WHERE manifest_id='manifest-old-5151999'`)
		require.NoError(t, err)
	})

	// Even direct manual attestation cannot create marker 1 before activation:
	// the row guard requires both active=true and attestation.
	for i, table := range quotaMarkerTables {
		t.Run("manual attestation cannot insert marker 1 "+table, func(t *testing.T) {
			tx := manualAttestedTx(t, pool)
			defer func() { _ = tx.Rollback(ctx) }()
			_, err := tx.Exec(ctx, markerInsertStatement(t, table, int64(5251000+i), 1))
			requirePGCode(t, err, "42501")
		})
	}

	// Restored/out-of-band marker-1 rows are protected from old UPDATE/DELETE
	// even while the fence is inactive. Create the fixture with triggers
	// disabled, then re-enable them before probing.
	for i, table := range quotaMarkerTables {
		t.Run("marker-1 fixture protected while inactive "+table, func(t *testing.T) {
			id := int64(5252000 + i)
			withAllTriggersDisabled(t, pool, []string{table}, func() {
				insertMarkerRow(t, pool, table, id)
			})

			_, err := pool.Exec(ctx, oldUpdateSQL(table, id))
			requirePGCode(t, err, "42501")
			_, err = pool.Exec(ctx, deleteSQL(table, id))
			requirePGCode(t, err, "42501")

			// Attested and unattested paths both fail because the fence is
			// inactive; manual attestation must not bypass the active check.
			tx := manualAttestedTx(t, pool)
			_, err = tx.Exec(ctx, oldUpdateSQL(table, id))
			requirePGCode(t, err, "42501")
			require.NoError(t, tx.Rollback(ctx))

			tx = manualAttestedTx(t, pool)
			_, err = tx.Exec(ctx, deleteSQL(table, id))
			requirePGCode(t, err, "42501")
			require.NoError(t, tx.Rollback(ctx))

			withAllTriggersDisabled(t, pool, []string{table}, func() {
				_, err := pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE id=%d`, table, id))
				require.NoError(t, err)
			})
		})
	}
}

func TestQuotaUsedFence_MarkerDowngradeAndDeleteProtection(t *testing.T) {
	_, pool := newQuotaUsedMigrationDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()

	for i, table := range quotaMarkerTables {
		t.Run(table, func(t *testing.T) {
			insertID := int64(5551000 + i*10)
			updateID := int64(5551001 + i*10)
			downgradeID := int64(5551002 + i*10)
			stmtTrigger := quotaStatementTriggers[table]

			// B3: disable only the statement trigger so each row-guard branch
			// is exercised independently. Guaranteed re-enable via defer.
			withStatementTriggerDisabled(t, pool, table, stmtTrigger, func() {
				_, err := pool.Exec(ctx, markerInsertStatement(t, table, insertID, 1))
				pgErr := requirePGError(t, err, "42501")
				assert.Contains(t, pgErr.Message, "marker-1 insert")

				require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, pool,
					func(ctx context.Context, tx pgx.Tx) error {
						insertMarkerTx(t, ctx, tx, table, updateID, 1)
						return nil
					}))

				_, err = pool.Exec(ctx, oldUpdateSQL(table, updateID))
				requirePGCode(t, err, "42501")
				_, err = pool.Exec(ctx, deleteSQL(table, updateID))
				requirePGCode(t, err, "42501")

				require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, pool,
					func(ctx context.Context, tx pgx.Tx) error {
						_, execErr := tx.Exec(ctx, fmt.Sprintf(
							`UPDATE %s SET used_semantics=1 WHERE id=%d`, table, updateID))
						return execErr
					}))

				require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, pool,
					func(ctx context.Context, tx pgx.Tx) error {
						_, execErr := tx.Exec(ctx, fmt.Sprintf(
							`DELETE FROM %s WHERE id=%d`, table, updateID))
						return execErr
					}))

				require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, pool,
					func(ctx context.Context, tx pgx.Tx) error {
						insertMarkerTx(t, ctx, tx, table, downgradeID, 1)
						return nil
					}))
				err = testutil.WithAttestedQuotaUsedWriteTx(t, pool,
					func(ctx context.Context, tx pgx.Tx) error {
						_, execErr := tx.Exec(ctx, fmt.Sprintf(
							`UPDATE %s SET used_semantics=0 WHERE id=%d`, table, downgradeID))
						return execErr
					})
				require.Error(t, err, "attested marker-1 -> marker-0 UPDATE must fail as a downgrade")
				pgErr = requirePGError(t, err, "42501")
				assert.Contains(t, pgErr.Message, "downgrade")

				require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, pool,
					func(ctx context.Context, tx pgx.Tx) error {
						_, execErr := tx.Exec(ctx, fmt.Sprintf(
							`DELETE FROM %s WHERE id=%d`, table, downgradeID))
						return execErr
					}))
			})

			var enabled string
			require.NoError(t, pool.QueryRow(ctx,
				`SELECT tgenabled::text FROM pg_trigger WHERE tgname=$1`, stmtTrigger).Scan(&enabled))
			assert.Equal(t, "O", enabled, "statement trigger must be re-enabled after the probe")
		})
	}
}

type fenceActivationResult struct {
	activated bool
	err       error
}

func startFenceActivation(pool *pgxpool.Pool) <-chan fenceActivationResult {
	ch := make(chan fenceActivationResult, 1)
	go func() {
		var activated bool
		err := pool.QueryRow(context.Background(),
			`SELECT activate_quota_used_writer_fence()`).Scan(&activated)
		ch <- fenceActivationResult{activated: activated, err: err}
	}()
	return ch
}

func waitFenceActivationBlocked(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	require.Eventually(t, func() bool {
		var waiting int
		err := pool.QueryRow(context.Background(), `
			SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database()
			  AND pid <> pg_backend_pid()
			  AND query LIKE '%activate_quota_used_writer_fence%'
			  AND wait_event_type = 'Lock'
		`).Scan(&waiting)
		return err == nil && waiting > 0
	}, 5*time.Second, 20*time.Millisecond, "activation must block on the held lock")
}

func requireNoActivationResult(t *testing.T, ch <-chan fenceActivationResult) {
	t.Helper()
	select {
	case result := <-ch:
		t.Fatalf("activation completed while it should be blocked: %+v", result)
	case <-time.After(200 * time.Millisecond):
	}
}

func waitFenceActivationResult(t *testing.T, ch <-chan fenceActivationResult) bool {
	t.Helper()
	select {
	case result := <-ch:
		require.NoError(t, result.err)
		return result.activated
	case <-time.After(15 * time.Second):
		t.Fatal("activation did not finish after the blocking lock was released")
		return false
	}
}

func TestQuotaUsedFence_ActivationIsLockedAndIdempotent(t *testing.T) {
	_, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()

	// Overlapping activation: A holds all locks open; B blocks, then loses.
	connA, err := pool.Acquire(ctx)
	require.NoError(t, err)
	txA, err := connA.Begin(ctx)
	require.NoError(t, err)
	var winner bool
	require.NoError(t, txA.QueryRow(ctx, `SELECT activate_quota_used_writer_fence()`).Scan(&winner))
	require.True(t, winner)
	var firstTS, firstActor string
	require.NoError(t, txA.QueryRow(ctx, `
		SELECT activated_at::text, activated_by FROM ros_quota_control.quota_used_writer_fence WHERE id=TRUE
	`).Scan(&firstTS, &firstActor))
	require.NotEmpty(t, firstTS)
	require.NotEmpty(t, firstActor)

	blocked := startFenceActivation(pool)
	waitFenceActivationBlocked(t, pool)
	requireNoActivationResult(t, blocked)
	require.NoError(t, txA.Commit(ctx))
	connA.Release()

	assert.False(t, waitFenceActivationResult(t, blocked), "the second activation must lose")
	var rows int
	var active bool
	var secondTS, secondActor string
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM ros_quota_control.quota_used_writer_fence`).Scan(&rows))
	assert.Equal(t, 1, rows)
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT active, activated_at::text, activated_by FROM ros_quota_control.quota_used_writer_fence WHERE id=TRUE
	`).Scan(&active, &secondTS, &secondActor))
	assert.True(t, active)
	assert.Equal(t, firstTS, secondTS, "loser must not replace the winner's timestamp")
	assert.Equal(t, firstActor, secondActor, "loser must not replace the winner's actor")

	// Every one of the six protected tables must block activation
	// independently. Activation is already active, so the call returns false,
	// but it must still acquire every lock first. Staging and
	// daily_namespace_digests are deliberately outside the fence.
	type lockTarget struct {
		name    string
		lockSQL string
	}
	targets := make([]lockTarget, 0, len(quotaMarkerTables))
	for _, table := range quotaMarkerTables {
		targets = append(targets, lockTarget{table, fmt.Sprintf("LOCK TABLE %s IN ROW EXCLUSIVE MODE", table)})
	}

	for _, target := range targets {
		t.Run("blocks on "+target.name, func(t *testing.T) {
			holder, err := pool.Acquire(ctx)
			require.NoError(t, err)
			tx, err := holder.Begin(ctx)
			require.NoError(t, err)
			_, err = tx.Exec(ctx, target.lockSQL)
			require.NoError(t, err)

			ch := startFenceActivation(pool)
			waitFenceActivationBlocked(t, pool)
			requireNoActivationResult(t, ch)

			require.NoError(t, tx.Rollback(ctx))
			holder.Release()
			assert.False(t, waitFenceActivationResult(t, ch))
		})
	}

	// Deterministic old-writer interleave on a fenced heap table: the writer
	// holds ROW EXCLUSIVE, activation cannot commit first, and after the writer
	// commits activation wins and the next old write gets 42501.
	testutil.EnsureInactiveQuotaUsedWriterFence(t, pool)
	writer, err := pool.Acquire(ctx)
	require.NoError(t, err)
	writerTx, err := writer.Begin(ctx)
	require.NoError(t, err)
	_, err = writerTx.Exec(ctx, quotaOldInsertSQL(t, "daily_namespace_quota_digests", 5552001))
	require.NoError(t, err)
	heapActivation := startFenceActivation(pool)
	waitFenceActivationBlocked(t, pool)
	requireNoActivationResult(t, heapActivation)
	require.NoError(t, writerTx.Commit(ctx))
	writer.Release()
	assert.True(t, waitFenceActivationResult(t, heapActivation))
	_, err = pool.Exec(ctx, quotaOldInsertSQL(t, "daily_namespace_quota_digests", 5552002))
	requirePGCode(t, err, "42501")

	// The writer fence is deliberately scoped to the six quota authorities.
	// Staging and general namespace-digest old-writer traffic remain available.
	_, err = pool.Exec(ctx, quotaOldInsertSQL(t, "namespace_metric_samples_staging", 5552003))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO daily_namespace_digests (
			bucket_date, org_id, cluster_uuid, namespace, sample_count,
			cpu_request_used_millicores
		) VALUES (
			CURRENT_DATE, 'org-daily-unfenced', $1, 'ns-daily-unfenced', 1, 0
		)`, quotaFenceCluster)
	require.NoError(t, err)
}

func TestQuotaUsedFence_ActivationRejectsOldWriterWith42501(t *testing.T) {
	_, pool := newQuotaUsedMigrationDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()

	allTables := append([]string{}, quotaMarkerTables...)
	for i, table := range allTables {
		t.Run("old DML "+table, func(t *testing.T) {
			id := int64(5353000 + i)
			_, err := pool.Exec(ctx, quotaOldInsertSQL(t, table, id))
			pgErr := requirePGError(t, err, "42501")
			assert.Contains(t, pgErr.Message, "unattested", "statement guard must be the rejecting layer")

			_, err = pool.Exec(ctx, oldUpdateSQL(table, 1233001))
			requirePGCode(t, err, "42501")

			_, err = pool.Exec(ctx, deleteSQL(table, 1233001))
			requirePGCode(t, err, "42501")

			// State is unchanged.
			var present int
			if table == "namespace_metric_samples_staging" {
				require.NoError(t, pool.QueryRow(ctx,
					`SELECT count(*) FROM namespace_metric_samples_staging WHERE manifest_id='manifest-zero'`).Scan(&present))
			} else {
				require.NoError(t, pool.QueryRow(ctx,
					fmt.Sprintf(`SELECT count(*) FROM %s WHERE id=1233001`, table)).Scan(&present))
			}
			assert.Equal(t, 1, present)
		})
	}

	// Attested positive controls: the same tables accept marker-1 / staging
	// writes through the production RequireActiveTx path.
	for i, table := range quotaMarkerTables {
		t.Run("attested insert "+table, func(t *testing.T) {
			id := int64(5454000 + i)
			err := testutil.WithAttestedQuotaUsedWriteTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
				_, execErr := tx.Exec(ctx, markerInsertStatement(t, table, id, 1))
				return execErr
			})
			require.NoError(t, err)
			var marker int
			require.NoError(t, pool.QueryRow(ctx,
				fmt.Sprintf(`SELECT used_semantics FROM %s WHERE id=%d`, table, id)).Scan(&marker))
			assert.Equal(t, 1, marker)
		})
	}
	t.Run("attested staging insert", func(t *testing.T) {
		err := testutil.WithAttestedQuotaUsedWriteTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, execErr := tx.Exec(ctx, `INSERT INTO namespace_metric_samples_staging (
				run_id, manifest_id, org_id, cluster_uuid, namespace, bucket_date,
				schedule_type, interval_start, used_input_mask, cpu_request_used_mc)
				VALUES ('22222222-2222-2222-2222-222222222222', 'manifest-attested', $1, $2,
				'ns-attested', DATE '2026-12-15', 'daily', TIMESTAMPTZ '2026-12-15 00:00:00+00', 127, NULL)`,
				quotaFenceOrg, quotaFenceCluster)
			return execErr
		})
		require.NoError(t, err)
		var isNull bool
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT cpu_request_used_mc IS NULL FROM namespace_metric_samples_staging
			WHERE manifest_id='manifest-attested'`).Scan(&isNull))
		assert.True(t, isNull)
	})
}
