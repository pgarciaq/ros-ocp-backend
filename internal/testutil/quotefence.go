package testutil

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
)

// EnsureInactiveQuotaUsedWriterFence restores the singleton control row to
// its expand-phase state: exactly one inactive row with no activation
// metadata. Test-only: the application has no deactivation path.
func EnsureInactiveQuotaUsedWriterFence(tb testing.TB, pool *pgxpool.Pool) {
	tb.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(tb, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `DELETE FROM ros_quota_control.quota_used_writer_fence`)
	require.NoError(tb, err)
	_, err = tx.Exec(ctx, `
		INSERT INTO ros_quota_control.quota_used_writer_fence (id, active, activated_at, activated_by)
		VALUES (TRUE, FALSE, NULL, NULL)
	`)
	require.NoError(tb, err)
	require.NoError(tb, tx.Commit(ctx))
}

// ActivateQuotaUsedWriterFenceForTest calls the real activation function.
// It returns the function's transition result (true only for the winner).
// Test-only; production activation is a separately gated operational step.
func ActivateQuotaUsedWriterFenceForTest(tb testing.TB, pool *pgxpool.Pool) bool {
	tb.Helper()
	var activated bool
	require.NoError(tb, pool.QueryRow(context.Background(),
		`SELECT activate_quota_used_writer_fence()`).Scan(&activated))
	return activated
}

// WithAttestedQuotaUsedWriteTx runs fn in a transaction that has proven the
// fence active through the production pgfence.RequireActiveTx path. The
// attestation is transaction-local; the transaction is committed only when
// fn returns nil.
func WithAttestedQuotaUsedWriteTx(tb testing.TB, pool *pgxpool.Pool, fn func(context.Context, pgx.Tx) error) error {
	tb.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(tb, err)
	defer func() { _ = tx.Rollback(ctx) }()
	if err := pgfence.RequireActiveTx(ctx, tx); err != nil {
		return err
	}
	if err := fn(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
