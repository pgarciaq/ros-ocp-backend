package engine

import (
	"context"
	"fmt"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// quotaReconcileBenchQueryCounter counts pgx query starts. Transaction control
// and batch traffic are included as the driver reports them; it is a relative
// query-count measure, not a server statement census.
type quotaReconcileBenchQueryCounter struct {
	n atomic.Int64
}

func (c *quotaReconcileBenchQueryCounter) TraceQueryStart(
	ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData,
) context.Context {
	c.n.Add(1)
	return ctx
}

func (c *quotaReconcileBenchQueryCounter) TraceQueryEnd(
	context.Context, *pgx.Conn, pgx.TraceQueryEndData,
) {
}

func (c *quotaReconcileBenchQueryCounter) TraceBatchStart(
	ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData,
) context.Context {
	return ctx
}

func (c *quotaReconcileBenchQueryCounter) TraceBatchQuery(
	context.Context, *pgx.Conn, pgx.TraceBatchQueryData,
) {
	c.n.Add(1)
}

func (c *quotaReconcileBenchQueryCounter) TraceBatchEnd(
	context.Context, *pgx.Conn, pgx.TraceBatchEndData,
) {
}

func (c *quotaReconcileBenchQueryCounter) Reset()      { c.n.Store(0) }
func (c *quotaReconcileBenchQueryCounter) Load() int64 { return c.n.Load() }

type quotaReconcileBenchDBStats struct {
	xactCommit   int64
	xactRollback int64
	tupInserted  int64
	tupUpdated   int64
	tupDeleted   int64
	blksRead     int64
	blksHit      int64
	deadlocks    int64
	seqScans     int64
	idxScans     int64
}

func quotaReconcileBenchReadDBStats(
	tb testing.TB, ctx context.Context, pool *pgxpool.Pool,
) quotaReconcileBenchDBStats {
	tb.Helper()
	_, err := pool.Exec(ctx, "SELECT pg_catalog.pg_stat_clear_snapshot()")
	require.NoError(tb, err)
	var s quotaReconcileBenchDBStats
	require.NoError(tb, pool.QueryRow(ctx, `
		SELECT xact_commit, xact_rollback, tup_inserted, tup_updated, tup_deleted,
		       blks_read, blks_hit, deadlocks
		FROM pg_stat_database
		WHERE datname = current_database()`).Scan(
		&s.xactCommit, &s.xactRollback, &s.tupInserted, &s.tupUpdated, &s.tupDeleted,
		&s.blksRead, &s.blksHit, &s.deadlocks,
	))
	require.NoError(tb, pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(seq_scan), 0), COALESCE(SUM(idx_scan), 0)
		FROM pg_stat_user_tables
		WHERE relname IN (
			'daily_namespace_quota_digests',
			'daily_cluster_quota_digests',
			'quota_recommendation_sets',
			'cluster_quota_recommendation_sets'
		)`).Scan(&s.seqScans, &s.idxScans))
	return s
}

func (s quotaReconcileBenchDBStats) delta(before quotaReconcileBenchDBStats) quotaReconcileBenchDBStats {
	return quotaReconcileBenchDBStats{
		xactCommit:   s.xactCommit - before.xactCommit,
		xactRollback: s.xactRollback - before.xactRollback,
		tupInserted:  s.tupInserted - before.tupInserted,
		tupUpdated:   s.tupUpdated - before.tupUpdated,
		tupDeleted:   s.tupDeleted - before.tupDeleted,
		blksRead:     s.blksRead - before.blksRead,
		blksHit:      s.blksHit - before.blksHit,
		deadlocks:    s.deadlocks - before.deadlocks,
		seqScans:     s.seqScans - before.seqScans,
		idxScans:     s.idxScans - before.idxScans,
	}
}

func quotaReconcileBenchReportMetrics(
	b *testing.B,
	queries int64,
	stats quotaReconcileBenchDBStats,
	namespaceChanged, clusterChanged int,
	apply bool,
) {
	b.Helper()
	b.ReportMetric(float64(queries), "driver_queries")
	b.ReportMetric(float64(stats.xactCommit), "db_commits")
	b.ReportMetric(float64(stats.xactRollback), "db_rollbacks")
	b.ReportMetric(float64(stats.tupInserted), "db_tup_inserted")
	b.ReportMetric(float64(stats.tupUpdated), "db_tup_updated")
	b.ReportMetric(float64(stats.tupDeleted), "db_tup_deleted")
	b.ReportMetric(float64(stats.blksRead), "db_blks_read")
	b.ReportMetric(float64(stats.blksHit), "db_blks_hit")
	b.ReportMetric(float64(stats.seqScans), "db_seq_scans")
	b.ReportMetric(float64(stats.idxScans), "db_idx_scans")
	b.ReportMetric(float64(stats.deadlocks), "db_deadlocks")

	var peakKiB int64
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err == nil {
		peakKiB = ru.Maxrss
	}
	b.ReportMetric(float64(peakKiB)/1024.0, "process_peak_MiB")

	// A first apply inserts one current row per grain through one statement
	// guard per table and one row guard per row. A dry run writes nothing.
	statementGuards, rowGuards, rowLocks := 0, 0, 0
	if apply {
		statementGuards = 2
		rowGuards = namespaceChanged + clusterChanged
		rowLocks = namespaceChanged + clusterChanged
	}
	b.ReportMetric(float64(statementGuards), "fence_statement_triggers")
	b.ReportMetric(float64(rowGuards), "fence_row_triggers")
	b.ReportMetric(float64(rowLocks), "write_row_locks_lower_bound")
}

func quotaReconcileBenchSeed(
	tb testing.TB, pool *pgxpool.Pool, orgID, clusterUUID string, total int,
) {
	tb.Helper()
	members := total / 2
	require.NoError(tb, testutil.WithAttestedQuotaUsedWriteTx(tb, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO daily_namespace_quota_digests (
				org_id, cluster_uuid, namespace, quota_name, report_date,
				cpu_request_hard, cpu_request_used,
				cpu_limit_hard, cpu_limit_used,
				memory_request_hard, memory_request_used,
				memory_limit_hard, memory_limit_used,
				storage_request_hard, storage_request_used,
				pods_hard, pods_used,
				used_semantics, used_input_mask
			)
			SELECT $1, $2::uuid, 'ns-' || i, 'budget', DATE '2026-01-31',
			       1000, 100, 2000, 200,
			       1073741824, 268435456, 2147483648, 536870912,
			       10737418240, 1073741824, 100, 10,
			       1, 62
			FROM generate_series(0, $3 - 1) AS i`,
			orgID, clusterUUID, members)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO daily_cluster_quota_digests (
				org_id, cluster_uuid, cluster_quota_name, namespaces, report_date,
				cpu_request_hard, cpu_request_used,
				cpu_limit_hard, cpu_limit_used,
				memory_request_hard, memory_request_used,
				memory_limit_hard, memory_limit_used,
				storage_request_hard, storage_request_used,
				pods_hard, pods_used,
				used_semantics, used_input_mask
			)
			SELECT $1, $2::uuid, 'crq-' || i, 'ns-' || i, DATE '2026-01-31',
			       10000, 1000, 20000, 2000,
			       10737418240, 1073741824, 21474836480, 2147483648,
			       107374182400, 10737418240, 1000, 100,
			       1, 62
			FROM generate_series(0, $3 - 1) AS i`,
			orgID, clusterUUID, members)
		return err
	}), "seed synthetic reconciliation benchmark population")
}

func quotaReconcileBenchReviewed(report ReconcileReport) *ReviewedReconcilePlan {
	reviewed := &ReviewedReconcilePlan{
		AsOf:    report.AsOf,
		Targets: make([]ReviewedReconcileTarget, len(report.Targets)),
	}
	for i, target := range report.Targets {
		reviewed.Targets[i] = ReviewedReconcileTarget{
			OrgID:         target.OrgID,
			ClusterUUID:   target.ClusterUUID,
			NamespaceRows: target.NamespaceRows,
			ClusterRows:   target.ClusterRows,
			ResultSHA256:  target.ResultSHA256,
		}
	}
	return reviewed
}

// BenchmarkTask8BReconcileDryRunApply measures the real reconciliation core
// against PostgreSQL for a synthetic population split evenly between
// namespace digests and explicit single-namespace ClusterResourceQuotas.
// Thus 4K/10K/50K means 2K/5K/25K rosters over the same number of namespaces;
// the pre-index explicit-roster path performs 4M/25M/625M namespace visits.
//
// Setup and the apply prerequisite dry-run are outside the timed section.
// Each mode uses a fresh database and one timed operation, so apply measures
// inserts rather than a second idempotent reapply. Run with -benchtime=1x -benchmem.
func BenchmarkTask8BReconcileDryRunApply(b *testing.B) {
	if testing.Short() {
		b.Skip("skipping reconciliation benchmark (requires testcontainers/Docker)")
	}
	for _, total := range []int{4000, 10000, 50000} {
		total := total
		b.Run(fmt.Sprintf("%dK", total/1000), func(b *testing.B) {
			for _, mode := range []string{"dry_run", "apply"} {
				mode := mode
				b.Run(mode, func(b *testing.B) {
					if b.N != 1 {
						b.Fatal("run the first-apply benchmark with -benchtime=1x")
					}
					b.StopTimer()

					b.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", "false")
					b.Setenv("KOKU_MASU_URL", "")
					config.ResetForTest()
					b.Cleanup(config.ResetForTest)

					ctx := context.Background()
					connStr := setupMigratePostgres(b)
					runMigrationsTo(b, connStr, 243)
					counter := &quotaReconcileBenchQueryCounter{}
					poolCfg, err := pgxpool.ParseConfig(connStr)
					require.NoError(b, err)
					poolCfg.ConnConfig.Tracer = counter
					pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
					require.NoError(b, err)
					b.Cleanup(pool.Close)
					require.True(b, testutil.ActivateQuotaUsedWriterFenceForTest(b, pool))

					const (
						orgID       = "org-1233-reconcile-bench"
						clusterUUID = "550e8400-e29b-41d4-a716-446655448b12"
					)
					quotaReconcileBenchSeed(b, pool, orgID, clusterUUID, total)

					opts := ReconcileOptions{
						OrgID:       orgID,
						ClusterUUID: clusterUUID,
						AsOf:        time.Date(2026, 1, 31, 23, 59, 59, 0, time.UTC),
					}
					if mode == "apply" {
						dry, err := ReconcileQuotaUsedPresence(ctx, pool, opts)
						require.NoError(b, err)
						opts.Apply = true
						opts.Reviewed = quotaReconcileBenchReviewed(dry)
					}

					// PostgreSQL delivers cumulative statistics asynchronously. Let the
					// setup/prerequisite transactions flush before taking the baseline,
					// and let the timed transaction flush before the final snapshot.
					// Both waits are outside the timed region.
					time.Sleep(1200 * time.Millisecond)
					beforeStats := quotaReconcileBenchReadDBStats(b, ctx, pool)
					counter.Reset()
					runtime.GC()
					var before runtime.MemStats
					runtime.ReadMemStats(&before)

					b.ReportAllocs()
					b.ResetTimer()
					b.StartTimer()
					report, runErr := ReconcileQuotaUsedPresence(ctx, pool, opts)
					b.StopTimer()
					require.NoError(b, runErr)

					var after runtime.MemStats
					runtime.ReadMemStats(&after)
					queries := counter.Load()
					time.Sleep(1200 * time.Millisecond)
					afterStats := quotaReconcileBenchReadDBStats(b, ctx, pool)
					stats := afterStats.delta(beforeStats)

					require.Len(b, report.Targets, 1)
					target := report.Targets[0]
					members := total / 2
					require.Equal(b, members, target.NamespaceRows)
					require.Equal(b, members, target.ClusterRows)
					if mode == "apply" {
						require.Equal(b, ReconcileTargetStatusCommitted, target.Status)
						require.Equal(b, members, target.NamespaceChangedRows)
						require.Equal(b, members, target.ClusterChangedRows)
					} else {
						require.Equal(b, ReconcileTargetStatusPreviewed, target.Status)
						require.Zero(b, target.NamespaceChangedRows)
						require.Zero(b, target.ClusterChangedRows)
					}

					quotaReconcileBenchReportMetrics(
						b, queries, stats,
						target.NamespaceChangedRows, target.ClusterChangedRows,
						mode == "apply",
					)
					b.ReportMetric(float64(after.TotalAlloc-before.TotalAlloc), "heap_alloc_bytes")
					b.ReportMetric(float64(after.HeapSys), "heap_sys_bytes_after")
				})
			}
		})
	}
}
