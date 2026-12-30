package pgdigest

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
)

func requireOrgCluster(orgID, clusterUUID string) error {
	if orgID == "" {
		return fmt.Errorf("pgdigest: org_id is required")
	}
	if clusterUUID == "" {
		return fmt.Errorf("pgdigest: cluster_uuid is required")
	}
	return nil
}

func requireQuerier(q Querier) error {
	if q == nil {
		return fmt.Errorf("pgdigest: querier is required")
	}
	return nil
}

func derefString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func nullableString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func nullInt64PodCapacity(v int64) any {
	if v <= 0 {
		return nil
	}
	return v
}

func withWriteTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin digest tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit digest tx: %w", err)
	}
	return nil
}

// withQuotaWriteTx is the presence-aware digest write boundary. The fence is
// proved inside the transaction before any DML and the attestation is
// transaction-local, so it cannot leak to another caller of the same pooled
// session. ErrFenceInactive is returned unwrapped for errors.Is callers.
func withQuotaWriteTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin quota digest tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := pgfence.RequireActiveTx(ctx, tx); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit quota digest tx: %w", err)
	}
	return nil
}

// withWriteTxCountSkips is withWriteTx for guarded writers whose fn counts
// refused rows (#1231). The count is returned, not acted on — librobne has no
// metrics dependency; the rosocp callers turn it into the skip counter after
// their commit, and the robne CLI logs it.
func withWriteTxCountSkips(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) (int, error)) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin digest tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	skips, err := fn(tx)
	if err != nil {
		return skips, err
	}
	if err := tx.Commit(ctx); err != nil {
		return skips, fmt.Errorf("commit digest tx: %w", err)
	}
	return skips, nil
}

func flushQueued(ctx context.Context, sender pgxBatchSender, n int, queueEach func(batch *pgx.Batch, i int)) error {
	_, err := flushQueuedCountSkips(ctx, sender, n, queueEach)
	return err
}

// flushQueuedCountSkips is flushQueued plus per-statement skip counting for
// the #1231 shrink guard (see flushBatchCountSkips for why the per-row Exec
// is load-bearing).
func flushQueuedCountSkips(ctx context.Context, sender pgxBatchSender, n int, queueEach func(batch *pgx.Batch, i int)) (int, error) {
	skips := 0
	for chunkStart := 0; chunkStart < n; chunkStart += maxPgxBatchQueue {
		chunkEnd := min(chunkStart+maxPgxBatchQueue, n)
		batch := &pgx.Batch{}
		for i := chunkStart; i < chunkEnd; i++ {
			queueEach(batch, i)
		}
		s, err := flushBatchCountSkips(ctx, sender, batch)
		if err != nil {
			return skips, err
		}
		skips += s
	}
	return skips, nil
}
