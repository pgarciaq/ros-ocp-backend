package services

// #1239 whole-branch review: the compiled-presence skip path marks a
// compiled-out plugin's payload file done with its ORIGINAL report type, so
// manifest completion still reached the deferred recommendation dispatcher.
// The dispatcher must gate on compiled presence, not on the report type alone.

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
)

func markManifestPayloadDone(t *testing.T, ctx context.Context, pool *pgxpool.Pool, manifestID, orgID, clusterUUID, filename string, payloadType types.PayloadType) {
	t.Helper()
	require.NoError(t, model.EnsureReportFileExpectations(ctx, pool,
		manifestID, clusterUUID, orgID, []string{filename}, func(string) string {
			return string(payloadType)
		}))
	require.NoError(t, model.MarkReportFileProcessing(ctx, pool,
		manifestID, clusterUUID, orgID, filename, string(payloadType)))
	require.NoError(t, model.MarkReportFileDone(ctx, pool, manifestID, filename))
}

func setRunClusterQuotaRecommendationsHookForTest(hook func(context.Context, types.KafkaMsg) error) func() {
	prev := runClusterQuotaRecommendationsHook
	runClusterQuotaRecommendationsHook = hook
	return func() { runClusterQuotaRecommendationsHook = prev }
}

func TestRunManifestRecommendations_ClusterQuotaCompiledOutSkipsEngine(t *testing.T) {
	setFallbackPluginEnv(t, "container")
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	manifestID := "manifest-cluster-quota-compiled-out"
	orgID := testutil.TestOrgID
	clusterUUID := testutil.TestClusterUUID
	filename := "ros-openshift-cluster-quota-20260501.csv"
	markManifestPayloadDone(t, ctx, pool, manifestID, orgID, clusterUUID, filename, types.PayloadTypeClusterQuota)

	unregisterCompiledPluginForFallbackTest(t, "cluster-quota")
	require.False(t, plugin.CompiledIn("cluster-quota"),
		"fixture precondition: the aggregator is linked but cluster-quota is absent")
	require.False(t, plugin.EnabledFor("cluster-quota"))

	var runs atomic.Int32
	t.Cleanup(setRunClusterQuotaRecommendationsHookForTest(
		func(context.Context, types.KafkaMsg) error {
			runs.Add(1)
			return nil
		}))

	msg := types.KafkaMsg{}
	msg.Metadata.Org_id = orgID
	msg.Metadata.Cluster_uuid = clusterUUID
	msg.Metadata.Manifest_id = manifestID
	ran, err := runManifestRecommendations(ctx, pool, msg)
	require.NoError(t, err)
	require.True(t, ran, "the manifest is complete; the dispatcher must report a run decision")
	assert.Zero(t, runs.Load(),
		"a compiled-out cluster-quota payload must not reach the recommendation engine")
}

func TestRunManifestRecommendations_ClusterQuotaEnvDisabledStillRuns(t *testing.T) {
	setFallbackPluginEnv(t, "container")
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	manifestID := "manifest-cluster-quota-env-disabled"
	orgID := testutil.TestOrgID
	clusterUUID := testutil.TestClusterUUID
	filename := "ros-openshift-cluster-quota-20260501.csv"
	markManifestPayloadDone(t, ctx, pool, manifestID, orgID, clusterUUID, filename, types.PayloadTypeClusterQuota)

	require.True(t, plugin.CompiledIn("cluster-quota"),
		"the full test binary still has cluster-quota compiled in")
	require.False(t, plugin.EnabledFor("cluster-quota"),
		"fixture precondition: the env allowlist excludes cluster-quota")

	var runs atomic.Int32
	t.Cleanup(setRunClusterQuotaRecommendationsHookForTest(
		func(context.Context, types.KafkaMsg) error {
			runs.Add(1)
			return nil
		}))

	msg := types.KafkaMsg{}
	msg.Metadata.Org_id = orgID
	msg.Metadata.Cluster_uuid = clusterUUID
	msg.Metadata.Manifest_id = manifestID
	ran, err := runManifestRecommendations(ctx, pool, msg)
	require.NoError(t, err)
	require.True(t, ran)
	assert.Equal(t, int32(1), runs.Load(),
		"env-disable must not change full-build deferred dispatch (byte-identical)")
}

func TestDeferredRecommendationCompiledIn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		plugin string
		rt     types.PayloadType
	}{
		{name: "storage", plugin: "pvc", rt: types.PayloadTypeStorage},
		{name: "snapshot", plugin: "snapshot", rt: types.PayloadTypeSnapshot},
		{name: "cluster quota", plugin: "cluster-quota", rt: types.PayloadTypeClusterQuota},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.True(t, deferredRecommendationCompiledIn(tc.rt),
				"full-registry fixture must dispatch")
			unregisterCompiledPluginForFallbackTest(t, tc.plugin)
			assert.False(t, deferredRecommendationCompiledIn(tc.rt),
				"compiled-out %s must not dispatch its deferred engine", tc.plugin)
		})
	}

	t.Run("ungated domains stay runnable", func(t *testing.T) {
		assert.True(t, deferredRecommendationCompiledIn(types.PayloadTypeContainer))
		assert.True(t, deferredRecommendationCompiledIn(types.PayloadTypeNamespace))
		// VM keeps its registry-aware EnabledFor gate in the dispatcher.
		assert.True(t, deferredRecommendationCompiledIn(types.PayloadTypeVM))
	})
}
