package services

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
)

// #1005 (V20-LEG1-S17-01), services level: a manifest whose namespace files
// carry disjoint portions of one namespace/day must produce the complete
// daily distribution AND mark both files done. The baseline processed each
// file through its own digest stream with a replacement upsert — both files
// done, but only part two's samples (and its empty quota snapshot) survived.

func TestParallelIngestFiles_NamespaceFilesSameDayAccumulate(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()

	origPool := db.Pool
	db.Pool = pool
	t.Cleanup(func() { db.Pool = origPool })
	config.ResetForTest()
	_ = config.GetConfig()

	orgID := "org-ns-batch"
	clusterUUID := "20202020-1111-2222-3333-444444444444"

	// Part one holds the day's peak and greater observed quota usage; part
	// two has lower usage and an observed quota zero.
	fileA := namespaceFixtureCSV(0, 12, func(hour int) string { return fmt.Sprintf("%d", hour+1) }, "5")
	fileB := namespaceFixtureCSV(12, 24, func(hour int) string { return fmt.Sprintf("0.%02d", hour-11) }, "0")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		switch r.URL.Path {
		case "/ocp_ros_namespace_1.csv":
			fmt.Fprint(w, fileA)
		case "/ocp_ros_namespace_2.csv":
			fmt.Fprint(w, fileB)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	kafkaMsg := types.KafkaMsg{
		Request_id:   "test-ns-batch",
		B64_identity: "dGVzdA==",
		Files: []string{
			ts.URL + "/ocp_ros_namespace_1.csv",
			ts.URL + "/ocp_ros_namespace_2.csv",
		},
	}
	kafkaMsg.Metadata.Org_id = orgID
	kafkaMsg.Metadata.Source_id = "src-ns-batch"
	kafkaMsg.Metadata.Cluster_uuid = clusterUUID
	kafkaMsg.Metadata.Cluster_alias = "ns-batch-cluster"
	kafkaMsg.Metadata.Manifest_id = "manifest-ns-batch-1"

	rhAccount, cluster := setupTestAccountAndCluster(t, pool, orgID, clusterUUID)
	manifestID := kafkaMsg.Metadata.Manifest_id
	require.NoError(t, model.EnsureReportFileExpectations(ctx, pool, manifestID,
		clusterUUID, orgID, kafkaMsg.Files, reportTypeForFilename))

	transientErr, permFailed := parallelIngestFiles(ctx, pool, logging_entry(), kafkaMsg, manifestID, true, &rhAccount, &cluster)
	require.NoError(t, transientErr, "no transient error expected")
	assert.False(t, permFailed, "no permanent failure expected")

	for _, filename := range []string{"ocp_ros_namespace_1.csv", "ocp_ros_namespace_2.csv"} {
		status, err := model.GetReportFileStatus(ctx, pool, manifestID, filename)
		require.NoError(t, err)
		assert.Equal(t, model.ReportFileDone, status, "%s must be done", filename)
	}

	// THE #1005 ASSERTION: both files done AND the complete distribution.
	var count int
	var cpuMax int64
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT sample_count, cpu_usage_max_mc FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-split'
			AND bucket_date = '2026-10-25' AND schedule_type = 'all_hours'`,
		orgID, clusterUUID).Scan(&count, &cpuMax))
	assert.Equal(t, 24, count, "both split parts' samples must survive the manifest (#1005)")
	assert.Equal(t, int64(12000), cpuMax, "part one's peak must survive part two (#1005)")

	// Quota usage is persisted in the authoritative quota digest (#1233).
	var quotaUsed int64
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used FROM daily_namespace_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-split'
			AND quota_name = '' AND report_date = '2026-10-25'`,
		orgID, clusterUUID).Scan(&quotaUsed))
	assert.Equal(t, int64(5000), quotaUsed, "part one's quota snapshot must survive part two (#1005)")

	// Same-manifest replay: done files skip, digests unchanged.
	transientErr, permFailed = parallelIngestFiles(ctx, pool, logging_entry(), kafkaMsg, manifestID, true, &rhAccount, &cluster)
	assert.NoError(t, transientErr, "replay is a clean no-op")
	assert.False(t, permFailed)
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT sample_count, cpu_usage_max_mc FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-split'
			AND bucket_date = '2026-10-25' AND schedule_type = 'all_hours'`,
		orgID, clusterUUID).Scan(&count, &cpuMax))
	assert.Equal(t, 24, count, "replay must not duplicate or lose samples (#1005)")
	assert.Equal(t, int64(12000), cpuMax)
}

// The crash window between per-file done-marks — file A done, file B not —
// must re-process the WHOLE batch, not digest B alone and replace A+B's
// distribution.
func TestParallelIngestFiles_PartialDoneNamespaceReplayReprocessesWholeBatch(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()

	origPool := db.Pool
	db.Pool = pool
	t.Cleanup(func() { db.Pool = origPool })
	config.ResetForTest()
	_ = config.GetConfig()

	orgID := "org-ns-crash"
	clusterUUID := "21212121-1111-2222-3333-444444444444"

	fileA := namespaceFixtureCSV(0, 12, func(hour int) string { return fmt.Sprintf("%d", hour+1) }, "5")
	fileB := namespaceFixtureCSV(12, 24, func(hour int) string { return fmt.Sprintf("0.%02d", hour-11) }, "0")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		switch r.URL.Path {
		case "/ocp_ros_namespace_1.csv":
			fmt.Fprint(w, fileA)
		case "/ocp_ros_namespace_2.csv":
			fmt.Fprint(w, fileB)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	kafkaMsg := types.KafkaMsg{
		Request_id:   "test-ns-crash",
		B64_identity: "dGVzdA==",
		Files: []string{
			ts.URL + "/ocp_ros_namespace_1.csv",
			ts.URL + "/ocp_ros_namespace_2.csv",
		},
	}
	kafkaMsg.Metadata.Org_id = orgID
	kafkaMsg.Metadata.Source_id = "src-ns-crash"
	kafkaMsg.Metadata.Cluster_uuid = clusterUUID
	kafkaMsg.Metadata.Cluster_alias = "ns-crash-cluster"
	kafkaMsg.Metadata.Manifest_id = "manifest-ns-crash-1"

	rhAccount, cluster := setupTestAccountAndCluster(t, pool, orgID, clusterUUID)
	manifestID := kafkaMsg.Metadata.Manifest_id
	require.NoError(t, model.EnsureReportFileExpectations(ctx, pool, manifestID,
		clusterUUID, orgID, kafkaMsg.Files, reportTypeForFilename))

	// First attempt: complete.
	transientErr, _ := parallelIngestFiles(ctx, pool, logging_entry(), kafkaMsg, manifestID, true, &rhAccount, &cluster)
	require.NoError(t, transientErr)

	// Simulate the crash window: file A stays done, file B is reset to
	// un-done (as if the process died between the two done-marks).
	require.NoError(t, model.MarkReportFileProcessing(ctx, pool, manifestID, clusterUUID, orgID,
		"ocp_ros_namespace_2.csv", string(types.PayloadTypeNamespace)))

	// The retry must re-process the WHOLE batch (A is re-ingested too), not
	// digest B alone and replace the complete distribution.
	transientErr, _ = parallelIngestFiles(ctx, pool, logging_entry(), kafkaMsg, manifestID, true, &rhAccount, &cluster)
	require.NoError(t, transientErr)

	var count int
	var cpuMax int64
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT sample_count, cpu_usage_max_mc FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-split'
			AND bucket_date = '2026-10-25' AND schedule_type = 'all_hours'`,
		orgID, clusterUUID).Scan(&count, &cpuMax))
	assert.Equal(t, 24, count, "a partially-done replay must re-digest the whole batch (#1005)")
	assert.Equal(t, int64(12000), cpuMax, "the high point must survive the crash-window replay")
}

// namespaceFixtureCSV renders namespace rows for hours [from, to) with the
// given CPU usage and quota usage (both in cores). "0" is an observed zero.
func namespaceFixtureCSV(from, to int, cpuUsageCores func(int) string, quotaUsedCores string) string {
	csv := "interval_start,interval_end,namespace," +
		"cpu_request_namespace_sum,cpu_limit_namespace_sum," +
		"cpu_usage_namespace_avg,cpu_usage_namespace_max,cpu_usage_namespace_min," +
		"cpu_throttle_namespace_avg,cpu_throttle_namespace_max," +
		"memory_request_namespace_sum,memory_limit_namespace_sum," +
		"memory_usage_namespace_avg,memory_usage_namespace_max,memory_usage_namespace_min," +
		"memory_rss_usage_namespace_avg,memory_rss_usage_namespace_max," +
		"cpu_request_namespace_used\n"
	for hour := from; hour < to; hour++ {
		cpu := cpuUsageCores(hour)
		csv += fmt.Sprintf("2026-10-25 %02d:00:00 +0000 UTC,2026-10-25 %02d:59:59 +0000 UTC,ns-split,"+
			"2,4,%s,%s,%s,0,0,1048576,2097152,1048576,1048576,1048576,524288,524288,%s\n",
			hour, hour, cpu, cpu, cpu, quotaUsedCores)
	}
	return csv
}
