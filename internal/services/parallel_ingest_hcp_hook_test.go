package services

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
)

// hcpHookCSV builds a container CSV with one row per (namespace, workload).
// Values are varied per row so an accidental row-vs-group conflation is
// visible: three rows, two distinct digest groups in the HCP namespace plus
// one in an app namespace.
func hcpHookCSV(rows [][2]string) string {
	var sb string
	sb = "interval_start,interval_end,namespace,pod,workload,workload_type,container_name,cpu_request_container_avg,cpu_limit_container_avg,cpu_usage_container_avg,cpu_throttle_container_avg,memory_request_container_avg,memory_limit_container_avg,memory_usage_container_avg,memory_rss_usage_container_avg,oom_count\n"
	start := "2026-03-01T08:00:00Z"
	end := "2026-03-01T08:59:59Z"
	for i, row := range rows {
		// Same clock for every row: the digest group still differs by
		// namespace/workload/container, and identical values would let a
		// count-blind assertion pass.
		sb += fmt.Sprintf("%s,%s,%s,pod-%d,%s,deployment,ctr-%d,%d.0,%d.5,%d.1,0.0,1048576.0,2097152.0,1048576.0,1048576.0,0\n",
			start, end, row[0], i, row[1], i, i+1, i+2, i+1)
	}
	return sb
}

// #1083 end-to-end on the batch path: a manifest's container CSVs are
// digested by ContainerDigestBatch, which bypasses DispatchCSV. Before the
// fix the HCP tripwire's AfterIngest could never fire (no rows exist and no
// gate ran at all), so it read zero forever while ingestion looked healthy.
// The batch now runs the hooks once per file set with its coverage; this test
// proves the tripwire actually moves from real ingested container data.
func TestParallelIngestFiles_ContainerBatchFiresHCPHook(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	origPool := db.Pool
	db.Pool = pool
	t.Cleanup(func() { db.Pool = origPool })

	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	t.Setenv("ROS_MANIFEST_DOWNLOAD_WORKERS", "1")
	config.ResetForTest()
	_ = config.GetConfig()

	orgID := "org-hcp-hook-1083"
	clusterUUID := "bbbbbbbb-1111-2222-3333-444444444444"
	const hcpNamespace = "hc01-infra-hc01"

	rhAccount, cluster := setupTestAccountAndCluster(t, pool, orgID, clusterUUID)
	sourceID := "src-" + orgID
	require.NoError(t, pgrec.EnsureIngestClusterRow(ctx, pool, orgID, sourceID, clusterUUID, clusterUUID, time.Now().UTC()))
	require.NoError(t, pgrec.UpdateHCPNamespaces(ctx, pool, orgID, sourceID, clusterUUID, []string{hcpNamespace}))

	// Four HCP-namespace rows but only TWO digest groups (etcd twice), plus
	// one app-namespace group that must not count: a row-counting hook would
	// report 4, a group-counting one 2.
	csvData := hcpHookCSV([][2]string{
		{hcpNamespace, "etcd"},
		{hcpNamespace, "etcd"},
		{hcpNamespace, "tenant-nginx"},
		{"ros-demo", "tenant-nginx"},
	})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		_, _ = fmt.Fprint(w, csvData)
	}))
	defer ts.Close()

	kafkaMsg := types.KafkaMsg{
		Request_id:   "test-hcp-hook-1083",
		B64_identity: "dGVzdA==",
		Files:        []string{ts.URL + "/ocp_ros_usage_hcp_hook.csv"},
	}
	kafkaMsg.Metadata.Org_id = orgID
	kafkaMsg.Metadata.Source_id = sourceID
	kafkaMsg.Metadata.Cluster_uuid = clusterUUID
	kafkaMsg.Metadata.Cluster_alias = cluster.ClusterAlias
	kafkaMsg.Metadata.Manifest_id = "manifest-hcp-hook-1083"

	beforeRows := promtest.ToFloat64(metrics.HCPNamespaceRowsTotal)
	beforeMiss := promtest.ToFloat64(metrics.HCPPinMissTotal)

	transientErr, permanentFailed := parallelIngestFiles(ctx, pool, logging_entry(), kafkaMsg,
		kafkaMsg.Metadata.Manifest_id, true, &rhAccount, &cluster)

	require.NoError(t, transientErr)
	assert.False(t, permanentFailed)

	// Two distinct HCP-namespace digest groups, never three rows and never
	// the app-namespace group.
	assert.Equal(t, beforeRows+2, promtest.ToFloat64(metrics.HCPNamespaceRowsTotal),
		"the container batch must fire the HCP hook with per-group coverage (#1083)")
	assert.Equal(t, beforeMiss+1, promtest.ToFloat64(metrics.HCPPinMissTotal),
		"one distinct unpinned workload in the HCP namespace must trip the tripwire (#1083)")
}
