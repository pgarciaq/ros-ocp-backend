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

// #1171 (V21-LEG1-S18-01, and DATA-02 with it), services level: the published
// contract is that ROS_DISABLED_PLUGINS=namespace "stops namespace ingestion"
// (docs-site/known-issues.md). The batch-level gate alone did not: with the
// domain denied the batch skipped, the files fell through to the per-file
// native path, and that path still ingested them — keeping only the LAST part
// of a split file (sample_count 12 instead of 24 for a two-part day).
//
// The gate now sits in processNativeFile, which every server entry point
// reaches, so "disabled" means no rows at all — not "a lossier ingest".
func TestParallelIngestFiles_NamespaceDisabledStopsIngestion(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()

	origPool := db.Pool
	db.Pool = pool
	t.Cleanup(func() { db.Pool = origPool })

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

	run := func(t *testing.T, orgID, clusterUUID, manifestID string) {
		t.Helper()
		kafkaMsg := types.KafkaMsg{
			Request_id:   "test-ns-gate-" + orgID,
			B64_identity: "dGVzdA==",
			Files: []string{
				ts.URL + "/ocp_ros_namespace_1.csv",
				ts.URL + "/ocp_ros_namespace_2.csv",
			},
		}
		kafkaMsg.Metadata.Org_id = orgID
		kafkaMsg.Metadata.Source_id = "src-ns-gate"
		kafkaMsg.Metadata.Cluster_uuid = clusterUUID
		kafkaMsg.Metadata.Cluster_alias = "ns-gate-cluster"
		kafkaMsg.Metadata.Manifest_id = manifestID

		rhAccount, cluster := setupTestAccountAndCluster(t, pool, orgID, clusterUUID)
		require.NoError(t, model.EnsureReportFileExpectations(ctx, pool, manifestID,
			clusterUUID, orgID, kafkaMsg.Files, reportTypeForFilename))

		transientErr, permFailed := parallelIngestFiles(ctx, pool, logging_entry(), kafkaMsg, manifestID, true, &rhAccount, &cluster)
		require.NoError(t, transientErr, "a domain-off skip is not an error")
		assert.False(t, permFailed)

		for _, filename := range []string{"ocp_ros_namespace_1.csv", "ocp_ros_namespace_2.csv"} {
			status, err := model.GetReportFileStatus(ctx, pool, manifestID, filename)
			require.NoError(t, err)
			assert.Equal(t, model.ReportFileDone, status,
				"%s must be done: skipping is the configured behaviour, not a failure", filename)
		}
	}

	// Denied: no namespace rows of any kind, anywhere.
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "namespace")
	config.ResetForTest()
	_ = config.GetConfig()

	deniedOrg := "org-ns-gate-off"
	deniedCluster := "40404040-1111-2222-3333-444444444444"
	run(t, deniedOrg, deniedCluster, "manifest-ns-gate-off")

	var digests, quotaDigests int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM daily_namespace_digests WHERE org_id = $1 AND cluster_uuid = $2`,
		deniedOrg, deniedCluster).Scan(&digests))
	assert.Equal(t, 0, digests,
		"namespace ingestion must stop entirely when the domain is disabled (pre-fix: the last part's 12 rows)")
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM daily_namespace_quota_digests WHERE org_id = $1 AND cluster_uuid = $2`,
		deniedOrg, deniedCluster).Scan(&quotaDigests))
	assert.Equal(t, 0, quotaDigests, "the quota snapshot must not survive the disable either")

	// Gauge: the same fixture with the domain enabled still produces the
	// complete day, so the test above is about the gate and not about the
	// fixture.
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	config.ResetForTest()
	_ = config.GetConfig()

	enabledOrg := "org-ns-gate-on"
	enabledCluster := "41414141-1111-2222-3333-444444444444"
	run(t, enabledOrg, enabledCluster, "manifest-ns-gate-on")

	var count int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT sample_count FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-split'
			AND bucket_date = '2026-10-25' AND schedule_type = 'all_hours'`,
		enabledOrg, enabledCluster).Scan(&count))
	assert.Equal(t, 24, count, "the enabled control must still produce the complete day")
}
