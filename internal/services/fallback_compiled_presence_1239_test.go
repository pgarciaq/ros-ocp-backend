package services

// #1239 owner fallback-writer ruling: the legacy per-file storage fallback
// runs only while its domain plugin is compiled in. Full builds keep writing
// even when the plugin is env-disabled; a compiled-out plugin must not leave a
// hidden writer behind in core.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
)

// setFallbackPluginEnv sets the plugin allowlist/denylist for a test and
// guarantees the cached config is cleared after t.Setenv restores the real
// environment. t.Cleanup runs LIFO, so the reset must be registered before
// t.Setenv: restore first, then reset, leaving later tests with no cached
// allowlist from this test.
func setFallbackPluginEnv(t *testing.T, enabled string) {
	t.Helper()
	t.Cleanup(config.ResetForTest)
	t.Setenv("ROS_ENABLED_PLUGINS", enabled)
	t.Setenv("ROS_DISABLED_PLUGINS", "")
}

func TestCompiledOutCoreFallbackPolicy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		plugin  string
		csvType types.PayloadType
	}{
		{name: "storage", plugin: "pvc", csvType: types.PayloadTypeStorage},
		{name: "snapshot", plugin: "snapshot", csvType: types.PayloadTypeSnapshot},
		{name: "cluster quota", plugin: "cluster-quota", csvType: types.PayloadTypeClusterQuota},
		{name: "vm", plugin: "vm", csvType: types.PayloadTypeVM},
		{name: "vm gpu companion", plugin: "vm", csvType: types.PayloadTypeVMGPU},
		{name: "vm pvc companion", plugin: "vm", csvType: types.PayloadTypeVMPVC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unregisterCompiledPluginForFallbackTest(t, tc.plugin)
			owner, skip := compiledOutCoreFallback(tc.csvType)
			assert.Equal(t, tc.plugin, owner)
			assert.True(t, skip)
		})
	}

	t.Run("hcp capacity remains unconditional", func(t *testing.T) {
		unregisterCompiledPluginForFallbackTest(t, "hcp")
		owner, skip := compiledOutCoreFallback(types.PayloadTypeHCPCapacity)
		assert.Empty(t, owner)
		assert.False(t, skip)
	})
}

func unregisterCompiledPluginForFallbackTest(t *testing.T, name string) {
	t.Helper()
	for _, p := range plugin.All() {
		if p.Name() != name {
			continue
		}
		plugin.Unregister(p)
		t.Cleanup(func() { plugin.Register(p) })
		return
	}
	t.Fatalf("fixture precondition: %s plugin is not registered", name)
}

func TestParallelIngestFiles_StorageFallbackCompiledOutSkipsWrite(t *testing.T) {
	orgID := "org-storage-1239-compiled-out"
	clusterUUID := "12391239-1111-2222-3333-444444444444"
	setFallbackPluginEnv(t, "container,pvc")
	storage1166Setup(t, orgID, clusterUUID)

	var requests atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "text/csv")
		fmt.Fprint(w, storage1166CSV(0, 4, storageFlat(1000)))
	}))
	t.Cleanup(ts.Close)

	unregisterCompiledPluginForFallbackTest(t, "pvc")
	require.False(t, plugin.CompiledIn("pvc"),
		"fixture precondition: the production aggregator is linked but pvc is absent")
	require.False(t, plugin.EnabledFor("pvc"),
		"fixture precondition: the batch path must also skip")

	kafkaMsg := storage1166Msg("test-storage-compiled-out", orgID, "src-storage-compiled-out",
		clusterUUID, "manifest-storage-compiled-out", "storage-compiled-out",
		ts.URL+"/ros-openshift-storage-1.csv")
	manifestID := kafkaMsg.Metadata.Manifest_id
	require.NoError(t, model.EnsureReportFileExpectations(context.Background(), db.Pool,
		manifestID, clusterUUID, orgID, kafkaMsg.Files, reportTypeForFilename))

	transientErr, permFailed := parallelIngestFiles(context.Background(), db.Pool,
		logging_entry(), kafkaMsg, manifestID)
	require.NoError(t, transientErr)
	assert.False(t, permFailed)

	status, err := model.GetReportFileStatus(context.Background(), db.Pool,
		manifestID, "ros-openshift-storage-1.csv")
	require.NoError(t, err)
	assert.Equal(t, model.ReportFileDone, status,
		"a compiled-out fallback must complete the file so the manifest cannot stall")
	assert.Zero(t, requests.Load(),
		"the compiled-out storage fallback must not even fetch the CSV")

	var digestRows int
	require.NoError(t, db.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM daily_pvc_digests WHERE org_id = $1 AND cluster_uuid = $2`,
		orgID, clusterUUID).Scan(&digestRows))
	assert.Zero(t, digestRows, "compiled-out pvc must leave no fallback rows")
}

func TestProcessStorageCSVIngest_CompiledOutFallbackDoesNotFetchOrWrite(t *testing.T) {
	orgID := "org-storage-1239-direct-compiled-out"
	clusterUUID := "12391239-2222-3333-4444-555555555555"
	setFallbackPluginEnv(t, "container,pvc")
	storage1166Setup(t, orgID, clusterUUID)
	unregisterCompiledPluginForFallbackTest(t, "pvc")

	var requests atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "text/csv")
		fmt.Fprint(w, storage1166CSV(0, 4, storageFlat(2000)))
	}))
	t.Cleanup(ts.Close)

	kafkaMsg := storage1166Msg("test-storage-direct-compiled-out", orgID,
		"src-storage-direct-compiled-out", clusterUUID,
		"manifest-storage-direct-compiled-out", "storage-direct-compiled-out",
		ts.URL+"/ros-openshift-storage-1.csv")
	err := processStorageCSVIngest(context.Background(),
		ts.URL+"/ros-openshift-storage-1.csv", kafkaMsg)
	require.NoError(t, err)
	assert.Zero(t, requests.Load(),
		"the fallback writer itself must be gated, not only its dispatch caller")

	var digestRows int
	require.NoError(t, db.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM daily_pvc_digests WHERE org_id = $1 AND cluster_uuid = $2`,
		orgID, clusterUUID).Scan(&digestRows))
	assert.Zero(t, digestRows)
}

func TestParallelIngestFiles_StorageFallbackEnvDisabledStillWrites(t *testing.T) {
	orgID := "org-storage-1239-env-disabled"
	clusterUUID := "12391239-5555-6666-7777-888888888888"
	setFallbackPluginEnv(t, "container")
	storage1166Setup(t, orgID, clusterUUID)

	require.True(t, plugin.CompiledIn("pvc"),
		"the full test binary still has pvc compiled in")
	require.False(t, plugin.EnabledFor("pvc"),
		"fixture precondition: the env allowlist excludes pvc, so its batch is skipped")

	ts := storage1166Server(t, map[string]string{
		"/ros-openshift-storage-1.csv": storage1166CSV(0, 4, storageFlat(5000)),
	})
	kafkaMsg := storage1166Msg("test-storage-env-disabled", orgID, "src-storage-env-disabled",
		clusterUUID, "manifest-storage-env-disabled", "storage-env-disabled",
		ts.URL+"/ros-openshift-storage-1.csv")
	manifestID := kafkaMsg.Metadata.Manifest_id
	require.NoError(t, model.EnsureReportFileExpectations(context.Background(), db.Pool,
		manifestID, clusterUUID, orgID, kafkaMsg.Files, reportTypeForFilename))

	transientErr, permFailed := parallelIngestFiles(context.Background(), db.Pool,
		logging_entry(), kafkaMsg, manifestID)
	require.NoError(t, transientErr)
	assert.False(t, permFailed)

	status, err := model.GetReportFileStatus(context.Background(), db.Pool,
		manifestID, "ros-openshift-storage-1.csv")
	require.NoError(t, err)
	assert.Equal(t, model.ReportFileDone, status)
	assert.Equal(t, 4, readStorage1166Digest(t, db.Pool, orgID, clusterUUID).samples,
		"env-disable must not change the full-build fallback writer (byte-identical behavior)")
}

func TestParallelIngestFiles_OtherCoreFallbacksCompiledOutSkipWrite(t *testing.T) {
	for _, tc := range []struct {
		name        string
		plugin      string
		filename    string
		clusterUUID string
	}{
		{
			name:        "snapshot",
			plugin:      "snapshot",
			filename:    "ros-openshift-snapshot-20260501.csv",
			clusterUUID: "12391239-7777-8888-9999-000000000008",
		},
		{
			name:        "cluster quota",
			plugin:      "cluster-quota",
			filename:    "ros-openshift-cluster-quota-20260501.csv",
			clusterUUID: "12391239-7777-8888-9999-000000000003",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orgID := "org-fallback-1239-" + tc.plugin
			clusterUUID := tc.clusterUUID
			setFallbackPluginEnv(t, "container")
			storage1166Setup(t, orgID, clusterUUID)

			unregisterCompiledPluginForFallbackTest(t, tc.plugin)
			require.False(t, plugin.CompiledIn(tc.plugin))
			require.False(t, plugin.EnabledFor(tc.plugin))

			var requests atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "text/csv")
				fmt.Fprint(w, "must-not-be-fetched")
			}))
			t.Cleanup(ts.Close)

			kafkaMsg := storage1166Msg("test-"+tc.plugin+"-compiled-out", orgID,
				"src-"+tc.plugin+"-compiled-out", clusterUUID,
				"manifest-"+tc.plugin+"-compiled-out", tc.plugin+"-compiled-out",
				ts.URL+"/"+tc.filename)
			manifestID := kafkaMsg.Metadata.Manifest_id
			require.NoError(t, model.EnsureReportFileExpectations(context.Background(), db.Pool,
				manifestID, clusterUUID, orgID, kafkaMsg.Files, reportTypeForFilename))

			transientErr, permFailed := parallelIngestFiles(context.Background(), db.Pool,
				logging_entry(), kafkaMsg, manifestID)
			require.NoError(t, transientErr)
			assert.False(t, permFailed)

			status, err := model.GetReportFileStatus(context.Background(), db.Pool,
				manifestID, tc.filename)
			require.NoError(t, err)
			assert.Equal(t, model.ReportFileDone, status)
			assert.Zero(t, requests.Load(),
				"the compiled-out %s fallback must not fetch the CSV", tc.plugin)
		})
	}
}

// The HCP exception is deliberate (#1240 ruling 3): no compiled-presence gate
// may be attached to the HCP fallback. Its tables are core-swept, so a
// compiled-out hcp plugin still gets the legacy capacity writer.
func TestHCPCapacityFallbackRunsWhenHCPCompiledOut(t *testing.T) {
	orgID := "org-hcp-capacity-1239-compiled-out"
	clusterUUID := "12391239-9999-8888-7777-666666666666"
	setFallbackPluginEnv(t, "container,hcp")
	storage1166Setup(t, orgID, clusterUUID)
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(),
			`DELETE FROM hcp_capacity_history WHERE org_id = $1`, orgID)
	})

	unregisterCompiledPluginForFallbackTest(t, "hcp")
	require.False(t, plugin.CompiledIn("hcp"),
		"fixture precondition: hcp is absent from this linked registry")

	observed := time.Now().UTC().Add(-time.Hour).Truncate(time.Hour)
	stamp := observed.Format(time.RFC3339)
	csv := "observed_at,mce_sampled_at,operator_version,ocp_version,mce_version," +
		"native_model_version,collection_interval_minutes,upload_cycle_minutes," +
		"inventory_complete,current_hc_count,ready_hcp_count," +
		"average_ready_hcp_qps,ready_hcp_qps_known,hosted_availability_basis," +
		"eligible_worker_cpu_allocatable_millicores,eligible_worker_memory_allocatable_bytes," +
		"eligible_worker_max_pods,worker_placement_known,pressure_state," +
		"mce_request_max_hcs,mce_low_qps_max_hcs,mce_average_qps_max_hcs," +
		"mce_medium_qps_max_hcs,mce_high_qps_max_hcs,shared_infrastructure\n" +
		fmt.Sprintf("%s,%s,deadbeef,4.22.17,,"+
			"hcp-published-sizing-v1,60,360,true,4,2,300,true,highly_available,"+
			"64000,137438953472,1500,true,unknown,8,,8,4,2,false\n",
			stamp, stamp)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		fmt.Fprint(w, csv)
	}))
	t.Cleanup(ts.Close)

	kafkaMsg := storage1166Msg("test-hcp-capacity-compiled-out", orgID,
		"src-hcp-capacity-compiled-out", clusterUUID, "manifest-hcp-capacity-compiled-out",
		"hcp-capacity-compiled-out", ts.URL+"/ros-openshift-hcp-capacity-202610.csv")
	manifestID := kafkaMsg.Metadata.Manifest_id
	require.NoError(t, model.EnsureReportFileExpectations(context.Background(), db.Pool,
		manifestID, clusterUUID, orgID, kafkaMsg.Files, reportTypeForFilename))

	transientErr, permFailed := parallelIngestFiles(context.Background(), db.Pool,
		logging_entry(), kafkaMsg, manifestID)
	require.NoError(t, transientErr)
	assert.False(t, permFailed)

	status, err := model.GetReportFileStatus(context.Background(), db.Pool,
		manifestID, "ros-openshift-hcp-capacity-202610.csv")
	require.NoError(t, err)
	assert.Equal(t, model.ReportFileDone, status)

	var rows int
	require.NoError(t, db.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM hcp_capacity_history WHERE org_id = $1`, orgID).Scan(&rows))
	assert.Equal(t, 1, rows,
		"the HCP fallback must stay unconditional; it must not consult CompiledIn")
}
