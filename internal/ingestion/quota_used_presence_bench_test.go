package ingestion

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// BenchmarkNamespaceQuotaStaging measures the manifest staging boundary with
// a flushed unknown portion and an in-memory observed-zero remainder. It is a
// presence-merge benchmark; the pre-Task 5 staging shape had no equivalent
// (used values were NOT NULL), so there is no base comparison.
func BenchmarkNamespaceQuotaStaging(b *testing.B) {
	pool := testutil.SetupTestDB(b)
	ctx := context.Background()

	b.Setenv("ROS_INGEST_FLUSH_BATCH_SIZE", "2")
	config.ResetForTest()
	b.Cleanup(config.ResetForTest)

	// ns-a is unknown in the first (staged) portion and observed-zero in the
	// in-memory remainder; ns-b forces the two-key staging threshold. The
	// merge must stay unknown for ns-a after finalize.
	const csv = "interval_start,interval_end,namespace,quota_name," +
		"cpu_request_namespace_sum,cpu_limit_namespace_sum,cpu_usage_namespace_avg," +
		"memory_request_namespace_sum,memory_limit_namespace_sum,memory_usage_namespace_avg," +
		"cpu_request_namespace_used,cpu_limit_namespace_used," +
		"memory_request_namespace_used,memory_limit_namespace_used," +
		"storage_request_namespace_hard,storage_request_namespace_used," +
		"pods_namespace_hard,pods_namespace_used," +
		"object_count_namespace_hard,object_count_namespace_used\n" +
		"2026-10-25 00:00:00 +0000 UTC,2026-10-25 00:59:59 +0000 UTC,ns-a,quota-a,1,1,0.5,1048576,2097152,524288,,,,,1000,,20,,30,\n" +
		"2026-10-25 01:00:00 +0000 UTC,2026-10-25 01:59:59 +0000 UTC,ns-b,quota-a,1,1,0.5,1048576,2097152,524288,0,0,0,0,1000,0,20,0,30,0\n" +
		"2026-10-25 02:00:00 +0000 UTC,2026-10-25 02:59:59 +0000 UTC,ns-a,quota-a,1,1,0.5,1048576,2097152,524288,0,0,0,0,1000,0,20,0,30,0\n"

	run := func(orgID string) {
		// Batch construction includes the fenced stale-staging sweep, so keep it
		// (and teardown) outside the measured staging/finalize work.
		b.StopTimer()
		testutil.EnsureInactiveQuotaUsedWriterFence(b, pool)
		if !testutil.ActivateQuotaUsedWriterFenceForTest(b, pool) {
			b.Fatal("activate quota used writer fence")
		}
		batch, err := NewNamespaceDigestBatch(ctx, pool, orgID, testutil.TestClusterUUID, "manifest-qup-bench")
		if err != nil {
			b.Fatalf("new namespace digest batch: %v", err)
		}
		b.StartTimer()

		if _, err := batch.AddFile(ctx, strings.NewReader(csv)); err != nil {
			b.Fatalf("add namespace CSV: %v", err)
		}
		if batch.digestBatchesStaged == 0 {
			b.Fatal("benchmark did not exercise the flushed staging portion")
		}
		if len(batch.quotaAggs) == 0 {
			b.Fatal("benchmark did not exercise the in-memory remainder")
		}
		// This is Flush's digest/quota work without the Task 6-owned cleanup
		// delete, whose 42501 is intentionally outside this benchmark.
		if err := batch.finalizeStagedGroups(ctx); err != nil {
			b.Fatalf("finalize staged groups: %v", err)
		}
		if err := upsertNamespaceQuotaDigestsFromAggs(ctx, pool, batch.quotaAggs); err != nil {
			b.Fatalf("flush remaining quota aggregates: %v", err)
		}
		b.StopTimer()

		// ns-a was unknown in the staged portion and observed-zero in the
		// in-memory remainder, so unknown must win. ns-b remained observed-zero.
		for _, tc := range []struct {
			namespace string
			want      *int64
		}{
			{namespace: "ns-a", want: nil},
			{namespace: "ns-b", want: qupPtr(0)},
		} {
			var cpuUsed *int64
			var semantics, mask int16
			if err := pool.QueryRow(ctx, `
				SELECT cpu_request_used, used_semantics, used_input_mask
				FROM daily_namespace_quota_digests
				WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3
				  AND quota_name = 'quota-a' AND report_date = DATE '2026-10-25'`,
				orgID, testutil.TestClusterUUID, tc.namespace).Scan(&cpuUsed, &semantics, &mask); err != nil {
				b.Fatalf("read benchmark quota state for %s: %v", tc.namespace, err)
			}
			if tc.want == nil {
				if cpuUsed != nil {
					b.Fatalf("%s cpu_request_used = %d, want SQL NULL (unknown absorbed the staged boundary)", tc.namespace, *cpuUsed)
				}
			} else if cpuUsed == nil || *cpuUsed != *tc.want {
				b.Fatalf("%s cpu_request_used = %v, want %d", tc.namespace, cpuUsed, *tc.want)
			}
			if semantics != 1 || mask != qupAllUsedMask().Int16() {
				b.Fatalf("%s semantics/mask = %d/%d, want 1/%d", tc.namespace, semantics, mask, qupAllUsedMask())
			}
		}

		// Bound database growth across b.N while the fence is active and the
		// transaction carries the required attestation.
		if err := testutil.WithAttestedQuotaUsedWriteTx(b, pool, func(ctx context.Context, tx pgx.Tx) error {
			for _, stmt := range []string{
				`DELETE FROM daily_namespace_quota_digests WHERE org_id = $1`,
				`DELETE FROM daily_namespace_digests WHERE org_id = $1`,
				`DELETE FROM namespace_metric_samples_staging WHERE org_id = $1`,
			} {
				if _, err := tx.Exec(ctx, stmt, orgID); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			b.Fatalf("clean benchmark rows: %v", err)
		}
	}

	// B's first calibration otherwise includes first-use PostgreSQL catalog,
	// partition, and statement work in the timed region. Warm the complete path
	// once before starting the measured repetitions.
	run("org-bench-qup-staging-warmup")
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		run(fmt.Sprintf("org-bench-qup-staging-%d", i))
	}
}
