package services

import (
	"context"
	"strings"
	"testing"
	"time"

	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
)

// #1183 (V21-LEG5-DATA-06): the container fallback is the second path a
// container CSV can take. It digested the file and returned without running
// the container hooks, so the HCP pin-miss tripwire stayed at zero for an
// ingest it is built to watch — the batch path's #1083 fix did not cover it.
// The fallback now dispatches the SAME hook set with the real coverage.
//
// Note on reachability: a booted process cannot reach this fallback with hcp
// enabled, because hcp declares `requires container` and validatePluginDAG
// fatals on the contradiction. The parity still matters — it is the invariant
// the tripwire depends on, and it is what a future relaxation of that
// requirement would need. This test drives the two paths directly, which is
// exactly how the fallback is reachable without booting the registry.
func TestContainerFallbackFiresHCPHook_1183(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	origPool := db.Pool
	db.Pool = pool
	t.Cleanup(func() { db.Pool = origPool })

	t.Setenv("ROS_ENABLED_PLUGINS", "hcp")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	config.ResetForTest()
	_ = config.GetConfig()

	require.False(t, plugin.EnabledFor("container"),
		"fixture precondition: no ingestor may claim the container CSV, or DispatchCSV handles it and the fallback never runs")
	require.True(t, plugin.EnabledFor("hcp"), "fixture precondition: the observing hook must be enabled")

	orgID := "org-hcp-fallback-1183"
	clusterUUID := "bbbbbbbb-5555-6666-7777-888888888888"
	const hcpNamespace = "hc01-infra-hc01"

	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_container_digests WHERE org_id = $1`, orgID)
	})

	setupTestAccountAndCluster(t, pool, orgID, clusterUUID)
	sourceID := "src-" + orgID
	require.NoError(t, pgrec.EnsureIngestClusterRow(ctx, pool, orgID, sourceID, clusterUUID, clusterUUID, time.Now().UTC()))
	require.NoError(t, pgrec.UpdateHCPNamespaces(ctx, pool, orgID, sourceID, clusterUUID, []string{hcpNamespace}))

	// Two distinct HCP-namespace digest groups plus one app-namespace group:
	// a row-counting observer would report 3, a group-counting one 2.
	csvData := hcpHookCSV([][2]string{
		{hcpNamespace, "etcd"},
		{hcpNamespace, "tenant-nginx"},
		{"ros-demo", "tenant-nginx"},
	})

	handled, err := nativeCSVIngestViaPlugins(ctx, pool, strings.NewReader(csvData), orgID, clusterUUID, "container")
	require.NoError(t, err)
	require.False(t, handled,
		"with container disabled nothing claims the CSV; the caller's fallback is the path under test")

	beforeRows := promtest.ToFloat64(metrics.HCPNamespaceRowsTotal)
	beforeMiss := promtest.ToFloat64(metrics.HCPPinMissTotal)

	require.NoError(t, processContainerDigestFallback(ctx, pool,
		strings.NewReader(csvData), orgID, clusterUUID))

	assert.Equal(t, beforeRows+2, promtest.ToFloat64(metrics.HCPNamespaceRowsTotal),
		"the fallback must dispatch the container hooks with the per-file coverage, "+
			"or coverage observers stay blind on this ingest path (#1183)")
	assert.Equal(t, beforeMiss+1, promtest.ToFloat64(metrics.HCPPinMissTotal),
		"one distinct unpinned workload in the HCP namespace must trip the tripwire on the fallback too (#1183)")
}
