// Package pgfence is the only writer-facing API for the quota used
// presence cutover fence. A new-semantics write transaction must prove the
// database fence is active and then attest itself transaction-locally.
//
// Attestation is deliberately unexported: there is no pool-level, session-level,
// or standalone attestation helper that could let a caller write marker-1 state
// while the fence is inactive. The SQL row guard independently requires both
// the active fence and the transaction-local setting.
package pgfence

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ErrFenceInactive is returned when a writer tries to attest before the
// coordinated activation step has made the fence active.
var ErrFenceInactive = errors.New("quota used writer fence is inactive")

// attestTx marks the current transaction as a presence-aware writer. The
// third set_config argument is TRUE, so the setting is transaction-local and
// cannot leak to another transaction on the same pooled session.
func attestTx(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "SELECT pg_catalog.set_config('ros.quota_used_writer', 'v1', TRUE)")
	return err
}

// RequireActiveTx proves the singleton fence is active and then attests the
// current transaction. Every new-semantics write transaction must call this
// before its first fenced DML statement. Old/unattested writes fail in the
// database with SQLSTATE 42501 once the fence is active.
//
// The control relation is schema-qualified on purpose. A caller-controlled
// search_path or pg_temp table must never be able to substitute a different
// fence state.
func RequireActiveTx(ctx context.Context, tx pgx.Tx) error {
	var active bool
	if err := tx.QueryRow(ctx,
		`SELECT active FROM ros_quota_control.quota_used_writer_fence WHERE id = TRUE`,
	).Scan(&active); err != nil {
		return fmt.Errorf("read quota used writer fence: %w", err)
	}
	if !active {
		return ErrFenceInactive
	}
	return attestTx(ctx, tx)
}
