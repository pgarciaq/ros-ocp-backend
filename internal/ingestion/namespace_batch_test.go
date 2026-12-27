package ingestion

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1005 (V20-LEG1-S17-01) regression suite. Namespace digests were computed
// per FILE and written with a full-replacement upsert, so when the operator
// split a namespace CSV at packaging threshold the stored digest kept only the
// last part's samples — percentiles, sample_count and the quota snapshot
// reflected part N alone. Containers (#758) and the VM family (#707) were
// batched per manifest; namespace was not.
//
// The fixtures are adversarial on purpose: the high-usage half lands in the
// FIRST part, so max/p95 (not just sample_count) separate "kept both parts"
// from "kept the last one", and the quota snapshot exists only in the first
// part, so it cannot be recovered from part two either.
//
// RED evidence (baseline, witnessed 2026-12-05 through the per-file API):
// count 12 vs 24, p95 110000 vs 10000000, max 120000 vs 12000000 (the fixture
// then used raw millicores; it now uses cores, which the parser scales).

const namespaceTestDay = "2026-10-25"

func namespaceCSVHeader() string {
	return "interval_start,interval_end,namespace," +
		"cpu_request_namespace_sum,cpu_limit_namespace_sum," +
		"cpu_usage_namespace_avg,cpu_usage_namespace_max,cpu_usage_namespace_min," +
		"cpu_throttle_namespace_avg,cpu_throttle_namespace_max," +
		"memory_request_namespace_sum,memory_limit_namespace_sum," +
		"memory_usage_namespace_avg,memory_usage_namespace_max,memory_usage_namespace_min," +
		"memory_rss_usage_namespace_avg,memory_rss_usage_namespace_max," +
		"cpu_request_namespace_used\n"
}

// namespaceHourRow renders one namespace CSV row for the fixture namespace at
// the given hour. CPU columns are CORES (the parser scales to millicores);
// memory columns are bytes (scaled to KiB). cpuRequestUsedCores is the quota
// snapshot, carried only by part one.
func namespaceHourRow(hour int, cpuUsageCores, cpuRequestUsedCores string) string {
	start := fmt.Sprintf("%s %02d:00:00 +0000 UTC", namespaceTestDay, hour)
	end := fmt.Sprintf("%s %02d:59:59 +0000 UTC", namespaceTestDay, hour)
	return fmt.Sprintf("%s,%s,ns-split,2,4,%s,%s,%s,0,0,1048576,2097152,1048576,1048576,1048576,524288,524288,%s\n",
		start, end, cpuUsageCores, cpuUsageCores, cpuUsageCores, cpuRequestUsedCores)
}

func namespacePartCSV(hours []int, cpuUsageCores func(hour int) string, quotaUsedCores func(hour int) string) string {
	var b strings.Builder
	b.WriteString(namespaceCSVHeader())
	for _, hour := range hours {
		b.WriteString(namespaceHourRow(hour, cpuUsageCores(hour), quotaUsedCores(hour)))
	}
	return b.String()
}

// The two halves carry disjoint portions of one namespace-day. Part one holds
// the day's peak (1..12 cores, 1000..12000 mc) and the only quota snapshot;
// part two is small (0.01..0.12 cores, 10..120 mc).
func namespaceFirstHalfCSV() string {
	return namespacePartCSV(
		[]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11},
		func(hour int) string { return fmt.Sprintf("%d", hour+1) },
		func(int) string { return "5" },
	)
}

func namespaceSecondHalfCSV() string {
	return namespacePartCSV(
		[]int{12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23},
		func(hour int) string { return fmt.Sprintf("0.%02d", (hour-11)*1) },
		func(int) string { return "0" },
	)
}

func namespaceWholeDayCSV() string {
	return namespacePartCSV(
		[]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23},
		func(hour int) string {
			if hour < 12 {
				return fmt.Sprintf("%d", hour+1)
			}
			return fmt.Sprintf("0.%02d", hour-11)
		},
		func(hour int) string {
			if hour < 12 {
				return "5"
			}
			return "0"
		},
	)
}

type namespaceDigestRow struct {
	SampleCount      int
	CPUUsageP95MC    int64
	CPUUsageP99MC    int64
	CPUUsageMaxMC    int64
	CPUUsageMeanMC   int64
	CPURequestUsedMC int64
}

// newNamespaceDigestBatchForWriterTest activates the quota-used writer fence
// before construction: NewNamespaceDigestBatch's stale-staging sweep is a
// fenced operation as of Task 6, so the transaction-local attestation must be
// available before the batch exists. EnsureInactive keeps repeated helpers in
// one test independent; the activation result is only true for the transition.
func newNamespaceDigestBatchForWriterTest(
	t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, cluster, manifestID string,
) (*NamespaceDigestBatch, error) {
	t.Helper()
	testutil.EnsureInactiveQuotaUsedWriterFence(t, pool)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	return NewNamespaceDigestBatch(ctx, pool, orgID, cluster, manifestID)
}

// flushNamespaceDigestBatchForWriterTest flushes a batch whose cleanup delete
// is fenced by the same active fence as its digest writes.
func flushNamespaceDigestBatchForWriterTest(
	t *testing.T, ctx context.Context, batch *NamespaceDigestBatch,
) error {
	t.Helper()
	return batch.Flush(ctx)
}

func readNamespaceDigest(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID string) namespaceDigestRow {
	t.Helper()
	var row namespaceDigestRow
	err := pool.QueryRow(ctx, `
		SELECT sample_count, cpu_usage_p95_mc, cpu_usage_p99_mc, cpu_usage_max_mc,
			cpu_usage_mean_mc,
			(SELECT MAX(q.cpu_request_used) FROM daily_namespace_quota_digests q
			 WHERE q.org_id = $1 AND q.cluster_uuid = $2 AND q.namespace = 'ns-split'
			   AND q.report_date = $3)
		FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-split'
			AND bucket_date = $3 AND schedule_type = 'all_hours'`,
		orgID, testutil.TestClusterUUID, namespaceTestDay).Scan(
		&row.SampleCount, &row.CPUUsageP95MC, &row.CPUUsageP99MC, &row.CPUUsageMaxMC,
		&row.CPUUsageMeanMC, &row.CPURequestUsedMC)
	require.NoError(t, err, "the fixture namespace's digest row must exist for org %s", orgID)
	return row
}

// The regression: a manifest's split parts must produce ONE complete daily
// distribution. Pre-fix (per-file ingest of the same parts) this yields the
// last part's numbers — count 12, max 120 mc, quota 0 — instead of the
// union's 24, 12000 mc, 5000 mc.
func TestNamespaceSplitParts_EqualSingleFileIngest(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	splitOrg, wholeOrg := "8100001", "8100002"
	cluster := testutil.TestClusterUUID

	// Reference: one file carrying the whole day.
	require.NoError(t, ProcessNamespaceCSVToDigests(ctx, pool,
		strings.NewReader(namespaceWholeDayCSV()), wholeOrg, cluster))
	want := readNamespaceDigest(t, ctx, pool, wholeOrg)

	// Split: the same day in two parts, ingested through the manifest batch.
	batch, err := newNamespaceDigestBatchForWriterTest(t, ctx, pool, splitOrg, cluster, "manifest-ns-split")
	require.NoError(t, err)
	_, err = batch.AddFile(ctx, strings.NewReader(namespaceFirstHalfCSV()))
	require.NoError(t, err)
	_, err = batch.AddFile(ctx, strings.NewReader(namespaceSecondHalfCSV()))
	require.NoError(t, err)
	require.NoError(t, flushNamespaceDigestBatchForWriterTest(t, ctx, batch))

	got := readNamespaceDigest(t, ctx, pool, splitOrg)
	assert.Equal(t, want.SampleCount, got.SampleCount,
		"both split parts' samples must survive the manifest batch (#1005)")
	assert.Equal(t, want.CPUUsageP95MC, got.CPUUsageP95MC,
		"p95 is the union's, not the last part's (#1005)")
	assert.Equal(t, want.CPUUsageP99MC, got.CPUUsageP99MC,
		"p99 is the union's, not the last part's (#1005)")
	assert.Equal(t, want.CPUUsageMaxMC, got.CPUUsageMaxMC,
		"the day's peak lives in part one and must survive (#1005)")
	assert.Equal(t, want.CPUUsageMeanMC, got.CPUUsageMeanMC,
		"the mean is the union's (#1005)")
	assert.Equal(t, want.CPURequestUsedMC, got.CPURequestUsedMC,
		"the quota snapshot in part one must survive part two's replacement (#1005)")

	// Pin the discriminating numbers so a fixture drift cannot green this
	// test by accident (a constant-value day would mask a lost part).
	assert.Equal(t, 24, want.SampleCount)
	assert.Equal(t, int64(12000), want.CPUUsageMaxMC)
	assert.Equal(t, int64(5000), want.CPURequestUsedMC)
}

// The per-file path keeps its documented last-writer contract (the standalone
// ingest used by CLI/tools): a later payload replaces the day rather than
// accumulating. This is what makes the batch necessary for split manifests.
func TestNamespacePerFileIngest_LastPartReplacesWholeDay(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := "8100003"
	cluster := testutil.TestClusterUUID

	require.NoError(t, ProcessNamespaceCSVToDigests(ctx, pool,
		strings.NewReader(namespaceFirstHalfCSV()), orgID, cluster))
	require.NoError(t, ProcessNamespaceCSVToDigests(ctx, pool,
		strings.NewReader(namespaceSecondHalfCSV()), orgID, cluster))

	got := readNamespaceDigest(t, ctx, pool, orgID)
	assert.Equal(t, 12, got.SampleCount, "per-file ingest replaces the day with the last part's samples")
	assert.Equal(t, int64(120), got.CPUUsageMaxMC, "the last part's peak wins outside the batch")
	assert.Equal(t, int64(5000), got.CPURequestUsedMC,
		"quota-used presence merges atomically across per-file upserts; the hidden namespace snapshot is quarantined")
}

// The staged path (threshold 1) must produce exactly the same digest as the
// in-memory path: staged samples merge with the in-memory remainder at
// finalize, and chunking must never split a key across replacement upserts.
func TestNamespaceBatch_StagedPathEqualsInMemoryPath(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	cluster := testutil.TestClusterUUID
	stagedOrg, memoryOrg := "8100011", "8100012"

	forceStagingForTest(t)
	t.Cleanup(func() {
		config.ResetForTest()
		_ = config.GetConfig()
	})
	staged, err := newNamespaceDigestBatchForWriterTest(t, ctx, pool, stagedOrg, cluster, "manifest-ns-staged-eq")
	require.NoError(t, err)
	_, err = staged.AddFile(ctx, strings.NewReader(namespaceWholeDayCSV()))
	require.NoError(t, err)
	require.Greater(t, staged.digestBatchesStaged, 0, "the forced threshold must have staged this batch")
	require.NoError(t, flushNamespaceDigestBatchForWriterTest(t, ctx, staged))

	// Unset the knob so the reference batch takes the in-memory path.
	t.Setenv("ROS_INGEST_FLUSH_BATCH_SIZE", "")
	config.ResetForTest()
	_ = config.GetConfig()
	memory, err := newNamespaceDigestBatchForWriterTest(t, ctx, pool, memoryOrg, cluster, "manifest-ns-memory-eq")
	require.NoError(t, err)
	_, err = memory.AddFile(ctx, strings.NewReader(namespaceWholeDayCSV()))
	require.NoError(t, err)
	require.Equal(t, 0, memory.digestBatchesStaged, "the reference batch must take the in-memory path")
	require.NoError(t, flushNamespaceDigestBatchForWriterTest(t, ctx, memory))

	want := readNamespaceDigest(t, ctx, pool, memoryOrg)
	got := readNamespaceDigest(t, ctx, pool, stagedOrg)
	assert.Equal(t, want, got, "staged finalize must equal in-memory finalize for the same file set")
	assert.Equal(t, 24, got.SampleCount)
	assert.Equal(t, int64(12000), got.CPUUsageMaxMC)
	assert.Equal(t, int64(5000), got.CPURequestUsedMC)
}

// A second run's construction and staging must not remove or read the first
// run's staged samples (the #1006 ownership rule, applied to the namespace
// staging table from birth).
func TestNamespaceBatch_SecondRunDoesNotSeeFirstRunsStagedSamples(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	cluster := testutil.TestClusterUUID
	manifestID := "manifest-ns-run-scope"

	forceStagingForTest(t)
	t.Cleanup(func() {
		config.ResetForTest()
		_ = config.GetConfig()
	})

	first, err := newNamespaceDigestBatchForWriterTest(t, ctx, pool, "8100021", cluster, manifestID)
	require.NoError(t, err)
	_, err = first.AddFile(ctx, strings.NewReader(namespacePartCSV(
		[]int{0}, func(int) string { return "1" }, func(int) string { return "5" })))
	require.NoError(t, err)
	require.Equal(t, 1, first.digestBatchesStaged)

	second, err := newNamespaceDigestBatchForWriterTest(t, ctx, pool, "8100022", cluster, manifestID)
	require.NoError(t, err)
	_, err = second.AddFile(ctx, strings.NewReader(namespacePartCSV(
		[]int{1}, func(int) string { return "5" }, func(int) string { return "0" })))
	require.NoError(t, err)
	require.Equal(t, 1, second.digestBatchesStaged)

	require.NoError(t, flushNamespaceDigestBatchForWriterTest(t, ctx, first),
		"a concurrent run for the same manifest must not disturb this run's staged samples (#1005/#1006)")
	got := readNamespaceDigest(t, ctx, pool, "8100021")
	assert.Equal(t, 1, got.SampleCount, "the first run finalizes exactly its own sample")
	assert.Equal(t, int64(1000), got.CPUUsageMaxMC,
		"the second run's staged sample must not enter this run's digest — reads are run-scoped")

	require.NoError(t, flushNamespaceDigestBatchForWriterTest(t, ctx, second))
	got = readNamespaceDigest(t, ctx, pool, "8100022")
	assert.Equal(t, 1, got.SampleCount)
	assert.Equal(t, int64(5000), got.CPUUsageMaxMC)
}
