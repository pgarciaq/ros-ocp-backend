package pgdigest

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const maxPgxBatchQueue = 2000

type pgxBatchSender interface {
	SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
}

// flushBatchCountSkips sends the batch and counts per-statement skip signals
// for the #1231 shrink guard. Every statement queued on a pgdigest batch is a
// single-row INSERT ... ON CONFLICT DO UPDATE, so the per-row Exec is
// load-bearing: each br.Exec() returns that row's own CommandTag, and
// RowsAffected == 0 means exactly that row's guard predicate
// (sample_count <= EXCLUDED.sample_count) refused the replace. A shape that
// aggregated RowsAffected (multi-row VALUES) could not say which row refused
// — writers that adopt the guard must keep one row per queued statement.
func flushBatchCountSkips(ctx context.Context, sender pgxBatchSender, batch *pgx.Batch) (int, error) {
	n := batch.Len()
	br := sender.SendBatch(ctx, batch)
	defer func() { _ = br.Close() }()
	skips := 0
	for i := range n {
		tag, err := br.Exec()
		if err != nil {
			return skips, fmt.Errorf("pgdigest flush: statement %d/%d: %w", i+1, n, err)
		}
		if tag.RowsAffected() == 0 {
			skips++
		}
	}
	return skips, nil
}
