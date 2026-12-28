package services

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/bhschedule"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
)

// #1171 (V21-LEG5-DATA-03), services level: the manifest constructor prunes
// business-hours digests for a cluster whose schedules produce none. That
// prune is garbage collection — it removes rows no enabled schedule can
// regenerate. Failing construction on it aborted the batch BEFORE a single
// primary digest was written, turning a best-effort GC into silent data loss:
// transient error, files un-done, retry repeats the same loss.
//
// The fixed contract: the prune failure is auxiliary. The primary digests
// commit, the files are marked done (no replay), the degradation is visible
// (cluster ingest_hooks_failed), and the stale BH rows are still there for
// the next prune to collect.
func TestParallelIngestFiles_ContainerBatchPruneFailureDoesNotLosePrimaryData(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	origPool := db.Pool
	db.Pool = pool
	t.Cleanup(func() { db.Pool = origPool })
	t.Setenv("ROS_BUSINESS_HOURS_ENABLED", "true")
	config.ResetForTest()
	_ = config.GetConfig()

	orgID := "org-prune-ctr"
	clusterUUID := "30303030-1111-2222-3333-444444444444"

	// A schedule row exists but is disabled, so the cache is non-nil and
	// ProducesBusinessHoursDigests() is false — exactly the prune trigger.
	require.NoError(t, bhschedule.UpsertSchedule(ctx, pool, bhschedule.Schedule{
		OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "",
		Timezone: "UTC", Days: []string{"monday", "tuesday", "wednesday", "thursday", "friday"},
		StartTime: "08:00", EndTime: "17:00", OffHoursWeight: 0.0, Enabled: false,
	}))
	// A stale BH row the prune must delete. Without a row the DELETE touches
	// nothing and the injected trigger never fires.
	testutil.SeedContainerDigest(t, pool, testutil.ContainerDigestRow{
		BucketDate:    time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC),
		OrgID:         orgID,
		ClusterUUID:   clusterUUID,
		Namespace:     "stale-bh",
		Workload:      "wl-stale",
		WorkloadType:  "Deployment",
		ContainerName: "ctr-stale",
		ScheduleType:  "business_hours",
		SampleCount:   1,
	})
	testutil.RejectTableDeletesFor(t, ctx, pool, "daily_container_digests", clusterUUID)

	file := containerFixtureCSV("10", "1.0")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		if r.URL.Path != "/ocp_ros_usage_1.csv" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, file)
	}))
	defer ts.Close()

	kafkaMsg := types.KafkaMsg{
		Request_id:   "test-prune-ctr",
		B64_identity: "dGVzdA==",
		Files:        []string{ts.URL + "/ocp_ros_usage_1.csv"},
	}
	kafkaMsg.Metadata.Org_id = orgID
	kafkaMsg.Metadata.Source_id = "src-prune-ctr"
	kafkaMsg.Metadata.Cluster_uuid = clusterUUID
	kafkaMsg.Metadata.Cluster_alias = "prune-ctr-cluster"
	kafkaMsg.Metadata.Manifest_id = "manifest-prune-ctr-1"

	rhAccount, cluster := setupTestAccountAndCluster(t, pool, orgID, clusterUUID)
	manifestID := kafkaMsg.Metadata.Manifest_id
	require.NoError(t, model.EnsureReportFileExpectations(ctx, pool, manifestID,
		clusterUUID, orgID, kafkaMsg.Files, reportTypeForFilename))

	transientErr, permFailed := parallelIngestFiles(ctx, pool, logging_entry(), kafkaMsg, manifestID, true, &rhAccount, &cluster)
	require.NoError(t, transientErr,
		"a failed best-effort prune must not fail the file (pre-fix: transient error from the constructor)")
	assert.False(t, permFailed)

	status, err := model.GetReportFileStatus(ctx, pool, manifestID, "ocp_ros_usage_1.csv")
	require.NoError(t, err)
	assert.Equal(t, model.ReportFileDone, status,
		"the file's primary data landed, so it must be done (pre-fix: un-done)")

	var count int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FROM daily_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-1' AND schedule_type = 'all_hours'`,
		orgID, clusterUUID).Scan(&count))
	assert.Greater(t, count, 0, "the container digest must be written despite the prune failure")

	var hooksFailed bool
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT ingest_hooks_failed FROM clusters WHERE org_id = $1 AND cluster_uuid = $2::uuid`,
		orgID, clusterUUID).Scan(&hooksFailed))
	assert.True(t, hooksFailed,
		"the deferred prune failure must be visible on the cluster, not silent")

	var staleLeft int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FROM daily_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'stale-bh'`,
		orgID, clusterUUID).Scan(&staleLeft))
	assert.Equal(t, 1, staleLeft, "the failed prune leaves the stale row for the next attempt")
}

// #1171: the namespace batch shares the constructor and had NO auxiliary
// branch at all — a deferred prune failure there would have been classified as
// a fatal flush error, so the container fix alone would have been inert for
// namespace files. Same fixture, namespace file.
func TestParallelIngestFiles_NamespaceBatchPruneFailureDoesNotLosePrimaryData(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()

	origPool := db.Pool
	db.Pool = pool
	t.Cleanup(func() { db.Pool = origPool })
	t.Setenv("ROS_BUSINESS_HOURS_ENABLED", "true")
	config.ResetForTest()
	_ = config.GetConfig()

	orgID := "org-prune-ns"
	clusterUUID := "31313131-1111-2222-3333-444444444444"

	require.NoError(t, bhschedule.UpsertSchedule(ctx, pool, bhschedule.Schedule{
		OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "",
		Timezone: "UTC", Days: []string{"monday", "tuesday", "wednesday", "thursday", "friday"},
		StartTime: "08:00", EndTime: "17:00", OffHoursWeight: 0.0, Enabled: false,
	}))
	testutil.SeedContainerDigest(t, pool, testutil.ContainerDigestRow{
		BucketDate:    time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC),
		OrgID:         orgID,
		ClusterUUID:   clusterUUID,
		Namespace:     "stale-bh",
		Workload:      "wl-stale",
		WorkloadType:  "Deployment",
		ContainerName: "ctr-stale",
		ScheduleType:  "business_hours",
		SampleCount:   1,
	})
	testutil.RejectTableDeletesFor(t, ctx, pool, "daily_container_digests", clusterUUID)

	fileA := namespaceFixtureCSV(0, 12, func(hour int) string { return fmt.Sprintf("%d", hour+1) }, "5")
	fileB := namespaceFixtureCSV(12, 24, func(hour int) string { return "1" }, "0")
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
		Request_id:   "test-prune-ns",
		B64_identity: "dGVzdA==",
		Files: []string{
			ts.URL + "/ocp_ros_namespace_1.csv",
			ts.URL + "/ocp_ros_namespace_2.csv",
		},
	}
	kafkaMsg.Metadata.Org_id = orgID
	kafkaMsg.Metadata.Source_id = "src-prune-ns"
	kafkaMsg.Metadata.Cluster_uuid = clusterUUID
	kafkaMsg.Metadata.Cluster_alias = "prune-ns-cluster"
	kafkaMsg.Metadata.Manifest_id = "manifest-prune-ns-1"

	rhAccount, cluster := setupTestAccountAndCluster(t, pool, orgID, clusterUUID)
	manifestID := kafkaMsg.Metadata.Manifest_id
	require.NoError(t, model.EnsureReportFileExpectations(ctx, pool, manifestID,
		clusterUUID, orgID, kafkaMsg.Files, reportTypeForFilename))

	transientErr, permFailed := parallelIngestFiles(ctx, pool, logging_entry(), kafkaMsg, manifestID, true, &rhAccount, &cluster)
	require.NoError(t, transientErr,
		"a deferred prune failure is auxiliary for namespace files too (pre-fix: no aux branch existed)")
	assert.False(t, permFailed)

	for _, filename := range []string{"ocp_ros_namespace_1.csv", "ocp_ros_namespace_2.csv"} {
		status, err := model.GetReportFileStatus(ctx, pool, manifestID, filename)
		require.NoError(t, err)
		assert.Equal(t, model.ReportFileDone, status, "%s must be done", filename)
	}

	var count int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT sample_count FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-split'
			AND bucket_date = '2026-10-25' AND schedule_type = 'all_hours'`,
		orgID, clusterUUID).Scan(&count))
	assert.Equal(t, 24, count, "both parts must land despite the prune failure")

	var hooksFailed bool
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT ingest_hooks_failed FROM clusters WHERE org_id = $1 AND cluster_uuid = $2::uuid`,
		orgID, clusterUUID).Scan(&hooksFailed))
	assert.True(t, hooksFailed, "the deferred prune failure must be visible on the cluster")
}

// #1171: the all-files-done replay path constructs the batch (running the
// prune) and then returns before Flush. Before the fix that early return
// discarded the deferred failure entirely — the P2's silent-success shape,
// one layer down. The degradation must still be recorded.
func TestParallelIngestFiles_AllDoneReplayStillReportsDeferredPruneFailure(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	origPool := db.Pool
	db.Pool = pool
	t.Cleanup(func() { db.Pool = origPool })
	t.Setenv("ROS_BUSINESS_HOURS_ENABLED", "true")
	config.ResetForTest()
	_ = config.GetConfig()

	orgID := "org-prune-done"
	clusterUUID := "32323232-1111-2222-3333-444444444444"

	file := containerFixtureCSV("10", "1.0")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		if r.URL.Path != "/ocp_ros_usage_1.csv" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, file)
	}))
	defer ts.Close()

	kafkaMsg := types.KafkaMsg{
		Request_id:   "test-prune-done",
		B64_identity: "dGVzdA==",
		Files:        []string{ts.URL + "/ocp_ros_usage_1.csv"},
	}
	kafkaMsg.Metadata.Org_id = orgID
	kafkaMsg.Metadata.Source_id = "src-prune-done"
	kafkaMsg.Metadata.Cluster_uuid = clusterUUID
	kafkaMsg.Metadata.Cluster_alias = "prune-done-cluster"
	kafkaMsg.Metadata.Manifest_id = "manifest-prune-done-1"

	rhAccount, cluster := setupTestAccountAndCluster(t, pool, orgID, clusterUUID)
	manifestID := kafkaMsg.Metadata.Manifest_id
	require.NoError(t, model.EnsureReportFileExpectations(ctx, pool, manifestID,
		clusterUUID, orgID, kafkaMsg.Files, reportTypeForFilename))

	// First pass: complete, clean.
	transientErr, permFailed := parallelIngestFiles(ctx, pool, logging_entry(), kafkaMsg, manifestID, true, &rhAccount, &cluster)
	require.NoError(t, transientErr)
	assert.False(t, permFailed)

	// Second pass: every file is done, so the batch returns before Flush —
	// but construction still prunes, and this time the prune fails.
	require.NoError(t, bhschedule.UpsertSchedule(ctx, pool, bhschedule.Schedule{
		OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "",
		Timezone: "UTC", Days: []string{"monday", "tuesday", "wednesday", "thursday", "friday"},
		StartTime: "08:00", EndTime: "17:00", OffHoursWeight: 0.0, Enabled: false,
	}))
	testutil.SeedContainerDigest(t, pool, testutil.ContainerDigestRow{
		BucketDate:    time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC),
		OrgID:         orgID,
		ClusterUUID:   clusterUUID,
		Namespace:     "stale-bh",
		Workload:      "wl-stale",
		WorkloadType:  "Deployment",
		ContainerName: "ctr-stale",
		ScheduleType:  "business_hours",
		SampleCount:   1,
	})
	testutil.RejectTableDeletesFor(t, ctx, pool, "daily_container_digests", clusterUUID)

	// Clear a previously set flag so the assertion proves THIS pass set it.
	_, err := pool.Exec(ctx,
		`UPDATE clusters SET ingest_hooks_failed = false WHERE org_id = $1 AND cluster_uuid = $2::uuid`,
		orgID, clusterUUID)
	require.NoError(t, err)

	transientErr, permFailed = parallelIngestFiles(ctx, pool, logging_entry(), kafkaMsg, manifestID, true, &rhAccount, &cluster)
	require.NoError(t, transientErr, "a no-op replay must not fail on a deferred prune error")
	assert.False(t, permFailed)

	var hooksFailed bool
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT ingest_hooks_failed FROM clusters WHERE org_id = $1 AND cluster_uuid = $2::uuid`,
		orgID, clusterUUID).Scan(&hooksFailed))
	assert.True(t, hooksFailed,
		"the all-done skip must still record the deferred prune failure (pre-fix: silently dropped)")
}
