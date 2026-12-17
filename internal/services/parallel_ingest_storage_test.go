package services

// #1166 (V21-LEG5-DATA-05, V21-LEG1-S18-04), services level: a manifest's
// storage CSVs digest in ONE batch whose write REPLACES each (namespace, pvc,
// day) row. Before this, the per-file additive upsert doubled sample_count when
// a committed file was re-driven (crash before the done-mark) or when the same
// month arrived under a new manifest (KMO uninstall/reinstall), and re-weighted
// usage_bytes_avg while doing it.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
	"github.com/redhatinsights/ros-ocp-backend/internal/utils"
)

const storage1166Day = "2026-12-05"

// storage1166CSV renders hourly storage rows for hours [from, to) of the
// fixture day, one row per hour at the given usage in bytes.
func storage1166CSV(from, to int, usageBytesAt func(int) int64) string {
	csv := `report_period_start,report_period_end,interval_start,interval_end,` +
		`namespace,pod,node,persistentvolumeclaim,persistentvolume,storageclass,` +
		`csi_driver,csi_volume_handle,persistentvolumeclaim_capacity_bytes,` +
		`persistentvolumeclaim_capacity_byte_seconds,volume_request_storage_byte_seconds,` +
		`persistentvolumeclaim_usage_byte_seconds,persistentvolume_labels,` +
		`persistentvolumeclaim_labels` + "\n"
	const capacity = int64(10 << 30)
	day, err := time.Parse("2006-01-02", storage1166Day)
	if err != nil {
		panic(err)
	}
	for hour := from; hour < to; hour++ {
		usage := usageBytesAt(hour)
		start := day.Add(time.Duration(hour) * time.Hour)
		end := start.Add(time.Hour)
		csv += fmt.Sprintf("%s,%s,%s,%s,"+
			"ns-storage-1166,pod-1,worker-1,pvc-1166,pv-1166,gp3,,,%d,%d,%d,%d,,\n",
			day.Format("2006-01-02 15:04:05+00:00"),
			day.AddDate(0, 0, 1).Format("2006-01-02 15:04:05+00:00"),
			start.Format("2006-01-02 15:04:05+00:00"),
			end.Format("2006-01-02 15:04:05+00:00"),
			capacity, capacity*3600, usage*3600, usage*3600)
	}
	return csv
}

func storageFlat(bytes int64) func(int) int64 {
	return func(int) int64 { return bytes }
}

// storage1166Server serves the given CSVs by path.
func storage1166Server(t *testing.T, files map[string]string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/csv")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(ts.Close)
	return ts
}

type storage1166Digest struct {
	samples int
	avg     int64
	max     int64
	min     int64
}

func readStorage1166Digest(t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID string) storage1166Digest {
	t.Helper()
	var row storage1166Digest
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT sample_count, usage_bytes_avg, usage_bytes_max, usage_bytes_min
		FROM daily_pvc_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-storage-1166'
			AND persistentvolumeclaim = 'pvc-1166'
			AND bucket_date = $3::date`,
		orgID, clusterUUID, storage1166Day,
	).Scan(&row.samples, &row.avg, &row.max, &row.min))
	return row
}

func storage1166Setup(t *testing.T, orgID, clusterUUID string) (*model.RHAccount, *model.Cluster) {
	t.Helper()
	pool := testutil.SetupTestDB(t)
	origPool := db.Pool
	db.Pool = pool
	t.Cleanup(func() { db.Pool = origPool })
	config.ResetForTest()
	_ = config.GetConfig()

	day, err := time.Parse("2006-01-02", storage1166Day)
	require.NoError(t, err)
	testutil.EnsureMonthlyPartition(t, pool, "daily_pvc_digests", day)

	rhAccount, cluster := setupTestAccountAndCluster(t, pool, orgID, clusterUUID)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM daily_pvc_digests WHERE org_id = $1`, orgID)
	})
	return &rhAccount, &cluster
}

func storage1166Msg(requestID, orgID, sourceID, clusterID, manifestID, alias string, files ...string) types.KafkaMsg {
	msg := types.KafkaMsg{
		Request_id:   requestID,
		B64_identity: "dGVzdA==",
		Files:        files,
	}
	msg.Metadata.Org_id = orgID
	msg.Metadata.Source_id = sourceID
	msg.Metadata.Cluster_uuid = clusterID
	msg.Metadata.Cluster_alias = alias
	msg.Metadata.Manifest_id = manifestID
	return msg
}

// TestParallelIngestFiles_StorageSplitPartsAccumulate is the constraint the
// batch must not lose: two files of one manifest hold disjoint hours of the
// same (pvc, day), so the day must end with all 24 samples, part one's peak and
// part two's minimum. A per-key replacement WITHOUT the batch keeps part two
// only (12 samples, no 5000 peak) — this test is the guard against that
// tempting half-fix.
func TestParallelIngestFiles_StorageSplitPartsAccumulate(t *testing.T) {
	orgID := "org-storage-1166-split"
	clusterUUID := "31313131-1111-2222-3333-444444444444"
	rhAccount, cluster := storage1166Setup(t, orgID, clusterUUID)
	ctx := context.Background()

	// Part one carries the day's peak at hour 3; part two is uniformly small.
	partOne := storage1166CSV(0, 12, func(hour int) int64 {
		if hour == 3 {
			return 5000
		}
		return 1000
	})
	partTwo := storage1166CSV(12, 24, storageFlat(200))
	ts := storage1166Server(t, map[string]string{
		"/ros-openshift-storage-1.csv": partOne,
		"/ros-openshift-storage-2.csv": partTwo,
	})

	kafkaMsg := storage1166Msg("test-storage-split", orgID, "src-storage-split", clusterUUID,
		"manifest-storage-split-1", "storage-split",
		ts.URL+"/ros-openshift-storage-1.csv", ts.URL+"/ros-openshift-storage-2.csv")
	manifestID := kafkaMsg.Metadata.Manifest_id
	require.NoError(t, model.EnsureReportFileExpectations(ctx, db.Pool, manifestID,
		clusterUUID, orgID, kafkaMsg.Files, reportTypeForFilename))

	transientErr, permFailed := parallelIngestFiles(ctx, db.Pool, logging_entry(), kafkaMsg, manifestID, true, rhAccount, cluster)
	require.NoError(t, transientErr)
	assert.False(t, permFailed)

	for _, filename := range []string{"ros-openshift-storage-1.csv", "ros-openshift-storage-2.csv"} {
		status, err := model.GetReportFileStatus(ctx, db.Pool, manifestID, filename)
		require.NoError(t, err)
		assert.Equal(t, model.ReportFileDone, status, "%s must be done", filename)
	}

	row := readStorage1166Digest(t, db.Pool, orgID, clusterUUID)
	assert.Equal(t, 24, row.samples, "both split parts must survive the replacement write (#1166)")
	assert.Equal(t, int64(5000), row.max, "part one's peak must survive part two")
	assert.Equal(t, int64(200), row.min, "part two's low must survive part one")
	assert.Equal(t, int64((11*1000+5000+12*200)/24), row.avg, "the mean must cover all 24 hours")
}

// TestParallelIngestFiles_StorageNewManifestReplacesDay is the re-upload case:
// the same month re-sent under a NEW manifest id (KMO uninstall/reinstall)
// replaces the day. Pre-fix this doubled sample_count and averaged the means.
func TestParallelIngestFiles_StorageNewManifestReplacesDay(t *testing.T) {
	orgID := "org-storage-1166-newmanifest"
	clusterUUID := "32323232-1111-2222-3333-444444444444"
	rhAccount, cluster := storage1166Setup(t, orgID, clusterUUID)
	ctx := context.Background()

	ts := storage1166Server(t, map[string]string{
		"/ros-openshift-storage-1.csv": storage1166CSV(0, 4, storageFlat(1000)),
	})
	first := storage1166Msg("test-storage-m1", orgID, "src-storage-m1", clusterUUID,
		"manifest-storage-1", "storage-m1", ts.URL+"/ros-openshift-storage-1.csv")
	require.NoError(t, model.EnsureReportFileExpectations(ctx, db.Pool, first.Metadata.Manifest_id,
		clusterUUID, orgID, first.Files, reportTypeForFilename))
	transientErr, _ := parallelIngestFiles(ctx, db.Pool, logging_entry(), first, first.Metadata.Manifest_id, true, rhAccount, cluster)
	require.NoError(t, transientErr)
	require.Equal(t, 4, readStorage1166Digest(t, db.Pool, orgID, clusterUUID).samples)

	// A new manifest delivers the same day with different observations.
	ts2 := storage1166Server(t, map[string]string{
		"/ros-openshift-storage-1.csv": storage1166CSV(0, 4, storageFlat(5000)),
	})
	second := storage1166Msg("test-storage-m2", orgID, "src-storage-m2", clusterUUID,
		"manifest-storage-2", "storage-m2", ts2.URL+"/ros-openshift-storage-1.csv")
	require.NoError(t, model.EnsureReportFileExpectations(ctx, db.Pool, second.Metadata.Manifest_id,
		clusterUUID, orgID, second.Files, reportTypeForFilename))
	transientErr, _ = parallelIngestFiles(ctx, db.Pool, logging_entry(), second, second.Metadata.Manifest_id, true, rhAccount, cluster)
	require.NoError(t, transientErr)

	row := readStorage1166Digest(t, db.Pool, orgID, clusterUUID)
	assert.Equal(t, 4, row.samples, "a re-upload under a new manifest must not double-count (#1166)")
	assert.Equal(t, int64(5000), row.avg, "the newer delivery holds the day (#1166)")
	assert.Equal(t, int64(5000), row.max)
}

// TestParallelIngestFiles_PartialDoneStorageReplayReprocessesWholeBatch covers
// the crash window BETWEEN per-file done-marks: file A done, file B not. The
// retry must re-process the whole batch — digesting B alone would replace the
// complete day with B's half.
func TestParallelIngestFiles_PartialDoneStorageReplayReprocessesWholeBatch(t *testing.T) {
	orgID := "org-storage-1166-crash"
	clusterUUID := "33333333-1111-2222-3333-444444444444"
	rhAccount, cluster := storage1166Setup(t, orgID, clusterUUID)
	ctx := context.Background()

	ts := storage1166Server(t, map[string]string{
		"/ros-openshift-storage-1.csv": storage1166CSV(0, 12, storageFlat(1000)),
		"/ros-openshift-storage-2.csv": storage1166CSV(12, 24, storageFlat(200)),
	})
	kafkaMsg := storage1166Msg("test-storage-crash", orgID, "src-storage-crash", clusterUUID,
		"manifest-storage-crash-1", "storage-crash",
		ts.URL+"/ros-openshift-storage-1.csv", ts.URL+"/ros-openshift-storage-2.csv")
	manifestID := kafkaMsg.Metadata.Manifest_id
	require.NoError(t, model.EnsureReportFileExpectations(ctx, db.Pool, manifestID,
		clusterUUID, orgID, kafkaMsg.Files, reportTypeForFilename))

	transientErr, _ := parallelIngestFiles(ctx, db.Pool, logging_entry(), kafkaMsg, manifestID, true, rhAccount, cluster)
	require.NoError(t, transientErr)
	require.Equal(t, 24, readStorage1166Digest(t, db.Pool, orgID, clusterUUID).samples)

	// Simulate the process dying between the two done-marks.
	require.NoError(t, model.MarkReportFileProcessing(ctx, db.Pool, manifestID, clusterUUID, orgID,
		"ros-openshift-storage-2.csv", string(types.PayloadTypeStorage)))

	transientErr, _ = parallelIngestFiles(ctx, db.Pool, logging_entry(), kafkaMsg, manifestID, true, rhAccount, cluster)
	require.NoError(t, transientErr)

	row := readStorage1166Digest(t, db.Pool, orgID, clusterUUID)
	assert.Equal(t, 24, row.samples, "a partially-done replay must re-digest the whole set (#1166)")
	assert.Equal(t, int64(1000), row.max, "part one must not be lost to part two's replay")
	assert.Equal(t, int64(200), row.min)
}

// Sanity: the fixture filename really routes to the storage plugin, otherwise
// the batch partition silently hands these files to the per-file path.
func TestStorage1166FixtureRoutesToStorage(t *testing.T) {
	assert.Equal(t, types.PayloadTypeStorage, utils.DetermineCSVType("/x/ros-openshift-storage-1.csv"))
	assert.Equal(t, string(types.PayloadTypeStorage), reportTypeForFilename("ros-openshift-storage-1.csv"))
}
