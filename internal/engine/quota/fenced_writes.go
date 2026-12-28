package quota

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
)

// withQuotaFencedWriteTx is the shared transaction boundary for derived
// history and savings writes. The fence proof and transaction-local
// attestation happen once per exported write call, before any DML. There is
// deliberately no pool/session fallback.
func withQuotaFencedWriteTx(
	ctx context.Context,
	pool *pgxpool.Pool,
	label string,
	fn func(pgx.Tx) error,
) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin %s tx: %w", label, err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := pgfence.RequireActiveTx(ctx, tx); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit %s tx: %w", label, err)
	}
	return nil
}

func withQuotaHistoryWriteTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	err := withQuotaFencedWriteTx(ctx, pool, "quota history write", fn)
	metrics.ObserveQuotaFenceRejection(metrics.QuotaWriterHistory, err)
	return err
}

func withQuotaSavingsWriteTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	err := withQuotaFencedWriteTx(ctx, pool, "quota savings write", fn)
	metrics.ObserveQuotaFenceRejection(metrics.QuotaWriterSavings, err)
	return err
}
