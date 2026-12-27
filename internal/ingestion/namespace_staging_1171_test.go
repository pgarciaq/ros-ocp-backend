package ingestion

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/bhschedule"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1171 (V21-LEG5-DATA-04), part one: staging is the memory bound, and every
// accumulator that survives a staging boundary defeats it — the coverage set
// grew with the FILE SET, not the batch. The fix clears it at the boundary and
// rebuilds it from the staged rows finalize already streams (no extra query),
// so Coverage() after Flush is unchanged.
func TestContainerBatch_StagingClearsCoverageAndRebuildsIt(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-coverage-bound"

	t.Setenv("ROS_INGEST_FLUSH_BATCH_SIZE", "1")
	config.ResetForTest()
	_ = config.GetConfig()

	batch, err := NewContainerDigestBatch(ctx, pool, orgID, testutil.TestClusterUUID, "manifest-coverage-bound", ParseDigestOptions{})
	require.NoError(t, err)

	// File 1: two distinct groups, each staged on arrival under threshold 1.
	twoGroups := csvHeader + "\n" +
		containerHourRow("08", "2.0") +
		"2026-10-25T08:00:00Z,2026-10-25T08:59:59Z,ns-2,pod-2,wl-2,StatefulSet,ctr-2,1.0,2.0,1.0,0.0,1048576.0,2097152.0,1048576.0,1048576.0,0\n"
	_, err = batch.AddFile(ctx, strings.NewReader(twoGroups))
	require.NoError(t, err)
	require.NotZero(t, batch.digestBatchesStaged, "threshold 1 must have staged the groups")
	assert.Len(t, batch.coverage, 0,
		"coverage must not survive a staging boundary: it is bounded by the file set, not the batch (#1171 S17-05)")

	// File 2: a third group, again staged immediately.
	thirdGroup := csvHeader + "\n" +
		"2026-10-25T09:00:00Z,2026-10-25T09:59:59Z,ns-3,pod-3,wl-3,DaemonSet,ctr-3,1.0,2.0,1.0,0.0,1048576.0,2097152.0,1048576.0,1048576.0,0\n"
	_, err = batch.AddFile(ctx, strings.NewReader(thirdGroup))
	require.NoError(t, err)
	assert.Len(t, batch.coverage, 0,
		"the second staging boundary must clear it too (pre-fix: the set kept every group seen)")

	require.NoError(t, batch.Flush(ctx))

	assert.Equal(t, []IngestCoverage{
		{Namespace: "ns-1", Workload: "wl-1", WorkloadType: "deployment"},
		{Namespace: "ns-2", Workload: "wl-2", WorkloadType: "statefulset"},
		{Namespace: "ns-3", Workload: "wl-3", WorkloadType: "daemonset"},
	}, batch.Coverage(),
		"finalize must rebuild the full coverage from the staged rows, or the #1083 hook observer loses groups")
}

// #1171 (S17-05), part two: the namespace quota aggregate was a MAX per
// (namespace, quota, day) held for the whole run — the same unbounded growth
// the sample staging exists to prevent, and it grows faster (one entry per
// namespace×quota×day regardless of sample count). It now flushes at every
// staging boundary. GREATEST(existing, EXCLUDED) makes that exact: the union's
// MAX survives an intermediate flush, so a later smaller snapshot cannot
// regress it.
func TestNamespaceBatch_StagingFlushesQuotaAggsAndPreservesMax(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := "org-quota-bound"
	cluster := testutil.TestClusterUUID

	t.Setenv("ROS_INGEST_FLUSH_BATCH_SIZE", "2")
	config.ResetForTest()
	_ = config.GetConfig()

	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_namespace_quota_digests WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM daily_namespace_digests WHERE org_id = $1`, orgID)
	})

	batch, err := newNamespaceDigestBatchForWriterTest(t, ctx, pool, orgID, cluster, "manifest-quota-bound")
	require.NoError(t, err)

	// Two distinct namespaces: the second row crosses the two-key threshold.
	// ns-a carries the day's high-water quota (5 cores); ns-b carries 2 cores.
	// Both are non-zero to keep this legacy max-focused fixture independent of
	// the presence-v1 zero/NULL distinction covered by the #1233 tests.
	var fileA strings.Builder
	fileA.WriteString(namespaceCSVHeader())
	fileA.WriteString(namespaceQuotaProbeRow("ns-a", 0, "5"))
	fileA.WriteString(namespaceQuotaProbeRow("ns-b", 0, "2"))
	_, err = batch.AddFile(ctx, strings.NewReader(fileA.String()))
	require.NoError(t, err)
	require.NotZero(t, batch.digestBatchesStaged, "threshold 2 must have staged on the second namespace")

	assert.Len(t, batch.quotaAggs, 0,
		"the quota aggregate must be flushed at the staging boundary, not held for the whole run (#1171 S17-05)")

	// The boundary flush must have WRITTEN, not merely cleared: a clear with a
	// later re-derive would still be a loss here, because the aggregate is the
	// only copy of the snapshot.
	var usedA, usedB int64
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used FROM daily_namespace_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-a' AND report_date = $3`,
		orgID, cluster, namespaceTestDay).Scan(&usedA))
	assert.Equal(t, int64(5000), usedA, "the boundary flush must persist the snapshot it cleared")
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used FROM daily_namespace_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-b' AND report_date = $3`,
		orgID, cluster, namespaceTestDay).Scan(&usedB))
	assert.Equal(t, int64(2000), usedB, "the second namespace's snapshot lands in the same boundary flush")

	// A later, smaller snapshot for the same namespace/day must not regress the
	// MAX the earlier boundary already stored.
	var fileB strings.Builder
	fileB.WriteString(namespaceCSVHeader())
	fileB.WriteString(namespaceQuotaProbeRow("ns-a", 1, "1"))
	_, err = batch.AddFile(ctx, strings.NewReader(fileB.String()))
	require.NoError(t, err)
	require.NoError(t, flushNamespaceDigestBatchForWriterTest(t, ctx, batch))

	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used FROM daily_namespace_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-a' AND report_date = $3`,
		orgID, cluster, namespaceTestDay).Scan(&usedA))
	assert.Equal(t, int64(5000), usedA,
		"the union's MAX must survive the staging-boundary flush (a replace would keep 1000)")
}

// namespaceQuotaProbeRow renders one namespace row under an arbitrary
// namespace name, carrying a quota snapshot, for the staging-bound fixture.
// Column order mirrors namespaceCSVHeader.
func namespaceQuotaProbeRow(ns string, hour int, quotaUsedCores string) string {
	start := fmt.Sprintf("%s %02d:00:00 +0000 UTC", namespaceTestDay, hour)
	end := fmt.Sprintf("%s %02d:59:59 +0000 UTC", namespaceTestDay, hour)
	return fmt.Sprintf("%s,%s,%s,2,4,1,1,1,0,0,1048576,2097152,1048576,1048576,1048576,524288,524288,%s\n",
		start, end, ns, quotaUsedCores)
}

// #1171 (V21-LEG5-DATA-08): the batch dedupe exempted business-hours keys,
// on the assumption that split parts are disjoint by construction. A re-upload
// or an overlapping part falsifies it — and then the BH digest counted a
// sample the all-hours digest collapsed, so the two schedules disagreed about
// the same day. Both now dedupe every schedule type.
func TestNamespaceBatch_DuplicateIntervalCollapsesInBothSchedules(t *testing.T) {
	enableBusinessHoursForTest(t)
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := "org-ns-dedupe-bh"
	cluster := testutil.TestClusterUUID

	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_namespace_digests WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM business_hours_schedules WHERE org_id = $1`, orgID)
	})

	// A full-day schedule so every sample is in-hours and the BH key exists.
	require.NoError(t, bhschedule.UpsertSchedule(ctx, pool, bhschedule.Schedule{
		OrgID: orgID, ClusterUUID: cluster, Namespace: "",
		Timezone:  "UTC",
		Days:      []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"},
		StartTime: "00:00", EndTime: "23:59", OffHoursWeight: 0.0, Enabled: true,
	}))

	batch, err := newNamespaceDigestBatchForWriterTest(t, ctx, pool, orgID, cluster, "manifest-ns-dedupe-bh")
	require.NoError(t, err)

	// 24 distinct hours plus ONE duplicated interval (hour 8 appears twice).
	var csv strings.Builder
	csv.WriteString(namespaceCSVHeader())
	for hour := 0; hour < 24; hour++ {
		csv.WriteString(namespaceHourRow(hour, "1", "0"))
		if hour == 8 {
			csv.WriteString(namespaceHourRow(hour, "1", "0"))
		}
	}
	_, err = batch.AddFile(ctx, strings.NewReader(csv.String()))
	require.NoError(t, err)
	require.NoError(t, flushNamespaceDigestBatchForWriterTest(t, ctx, batch))

	rows, err := pool.Query(ctx, `
		SELECT schedule_type, sample_count FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-split' AND bucket_date = $3
		ORDER BY schedule_type`,
		orgID, cluster, namespaceTestDay)
	require.NoError(t, err)
	defer rows.Close()

	got := map[string]int{}
	for rows.Next() {
		var scheduleType string
		var count int
		require.NoError(t, rows.Scan(&scheduleType, &count))
		got[scheduleType] = count
	}
	require.NoError(t, rows.Err())

	require.Equal(t, 24, got[string(ScheduleTypeAllHours)],
		"the all-hours digest collapses the duplicate (this held pre-fix)")
	assert.Equal(t, 24, got[string(ScheduleTypeBusinessHours)],
		"the business-hours digest must collapse the SAME duplicate, or the two schedules disagree (pre-fix: 25)")
}

// #1171 (V21-LEG5-DATA-09): the staging log printed `queued`, which resets on
// every 1000-row chunk flush — so a 1,500-sample boundary logged 500 and the
// operator read a memory/ingest progress number that was 3x too small. The
// log now prints the cumulative `staged` count the integrity check uses.
func TestContainerBatch_StagingLogReportsCumulativeRows(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-staging-log"

	// One boundary holding 1,500 rows: above the 1000-row chunk flush, so the
	// pre-fix `queued` counter is 500 at the end of the stage.
	t.Setenv("ROS_INGEST_FLUSH_BATCH_SIZE", "1500")
	config.ResetForTest()
	_ = config.GetConfig()

	logger := logging.GetLogger().Logger
	var buf bytes.Buffer
	oldOut := logger.Out
	oldLevel := logger.GetLevel()
	logger.SetOutput(&buf)
	logger.SetLevel(logrus.InfoLevel)
	t.Cleanup(func() {
		logger.SetOutput(oldOut)
		logger.SetLevel(oldLevel)
	})

	batch, err := NewContainerDigestBatch(ctx, pool, orgID, testutil.TestClusterUUID, "manifest-staging-log", ParseDigestOptions{})
	require.NoError(t, err)

	// 1,500 distinct container keys, one sample each, all in ONE staging
	// boundary (the 1,500th key crosses the threshold).
	var csv strings.Builder
	csv.WriteString(csvHeader)
	csv.WriteString("\n")
	for i := 0; i < 1500; i++ {
		fmt.Fprintf(&csv,
			"2026-10-25T08:00:00Z,2026-10-25T08:59:59Z,ns-1,pod-1,wl-1,Deployment,ctr-%04d,1.0,2.0,1.0,0.0,1048576.0,2097152.0,1048576.0,1048576.0,0\n",
			i)
	}
	_, err = batch.AddFile(ctx, strings.NewReader(csv.String()))
	require.NoError(t, err)

	require.Equal(t, 1, batch.digestBatchesStaged, "the fixture must stage exactly once")
	require.Equal(t, 1500, batch.stagedSamples)

	out := buf.String()
	assert.Contains(t, out, "staged 1500 samples",
		"the staging log must report the rows actually staged across chunk flushes (#1171 S17-05)")
	assert.NotContains(t, out, "staged 500 samples",
		"the pre-fix `queued` counter reset at the 1000-row chunk flush and logged only the remainder")
}

// Guard: the fixture's day must be the same day the CSV rows declare, or the
// bucket-day assertions above would silently read a different partition.
func TestNamespaceQuotaProbeRow_UsesFixtureDay(t *testing.T) {
	row := namespaceQuotaProbeRow("ns-a", 3, "5")
	assert.True(t, strings.HasPrefix(row, "2026-10-25 03:00:00 +0000 UTC,"), "row: %s", row)
	assert.True(t, strings.HasSuffix(row, ",5\n"), "the quota snapshot is the last column")
}
