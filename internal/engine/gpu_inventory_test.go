package engine_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine/gpu"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestCountOrgGPUInventory_UnionsDigestsWithPersistedRows pins the union that
// keeps the summary's inventory fields meaningful after digests are
// swept by usage-month partition while recommendations age out by write
// timestamp, so digests can be gone while recommendations remain (#1126).
func TestCountOrgGPUInventory_UnionsDigestsWithPersistedRows(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID
	clusterUUID := testutil.TestClusterUUID
	now := time.Now().UTC()

	// Live-org shape: a digest exists for the device, and the same device also
	// carries a persisted MIG recommendation. The union must not double count it.
	testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
		OrgID: orgID, IntervalStart: now, ClusterUUID: clusterUUID,
		Namespace: testutil.TestNamespace, Workload: testutil.TestWorkload,
		WorkloadType: "deployment", ContainerName: testutil.TestContainer,
		GPUModelName: "NVIDIA A100", NodeName: "node-a", SMActiveAvg: 0.65,
	})
	_, err := pool.Exec(ctx, `
		INSERT INTO gpu_mig_recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, node_name, gpu_model_name, term,
			recommended_gpu_profile, current_gpu_profile,
			gpu_classification, confidence, fb_usage_max_mib, total_fb_mib,
			gpu_idle_state, last_reported
		) VALUES ($1, $2::uuid, 'ml', 'train', 'deployment',
			'ctr-a', 'node-a', 'NVIDIA A100', 'short',
			'3g.20gb', '', 'underutilized', 0.85, 1200, 40960,
			'active', now())`, orgID, clusterUUID)
	require.NoError(t, err)

	clusters, triples, err := gpu.CountOrgGPUInventory(ctx, pool, orgID, []string{clusterUUID})
	require.NoError(t, err)
	assert.Equal(t, 1, clusters, "one cluster")
	assert.Equal(t, 1, triples, "the digest triple and the persisted triple are the same device")

	// Second device exists only in the persisted table (its digests aged out).
	_, err = pool.Exec(ctx, `
		INSERT INTO gpu_mig_recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, node_name, gpu_model_name, term,
			recommended_gpu_profile, current_gpu_profile,
			gpu_classification, confidence, fb_usage_max_mib, total_fb_mib,
			gpu_idle_state, last_reported
		) VALUES ($1, $2::uuid, 'ml', 'train', 'deployment',
			'ctr-b', 'node-b', 'NVIDIA T4', 'short',
			'1g.10gb', '', 'underutilized', 0.85, 1200, 40960,
			'active', now())`, orgID, clusterUUID)
	require.NoError(t, err)

	// A row with no device identity counts its cluster but is not a device.
	_, err = pool.Exec(ctx, `
		INSERT INTO gpu_mig_recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, node_name, gpu_model_name, term,
			recommended_gpu_profile, current_gpu_profile,
			gpu_classification, confidence, fb_usage_max_mib, total_fb_mib,
			gpu_idle_state, last_reported
		) VALUES ($1, $2::uuid, 'ml', 'train', 'deployment',
			'ctr-c', '', '', 'short',
			'1g.10gb', '', 'underutilized', 0.85, 1200, 40960,
			'active', now())`, orgID, clusterUUID)
	require.NoError(t, err)

	clusters, triples, err = gpu.CountOrgGPUInventory(ctx, pool, orgID, []string{clusterUUID})
	require.NoError(t, err)
	assert.Equal(t, 1, clusters)
	assert.Equal(t, 2, triples, "node-a/A100 from digests, node-b/T4 from the persisted table; the device-less row adds none")
}

func TestCountOrgGPUInventory_ScopesToVisibleClusters(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID
	visible := testutil.TestClusterUUID
	hidden := "44444444-4444-4444-8444-444444444444"

	for i, cluster := range []string{visible, hidden} {
		_, err := pool.Exec(ctx, `
			INSERT INTO gpu_mig_recommendation_sets (
				org_id, cluster_uuid, namespace, workload, workload_type,
				container_name, node_name, gpu_model_name, term,
				recommended_gpu_profile, current_gpu_profile,
				gpu_classification, confidence, fb_usage_max_mib, total_fb_mib,
				gpu_idle_state, last_reported
			) VALUES ($1, $2::uuid, 'ml', 'train', 'deployment',
				$3, 'node-x', 'NVIDIA A100', 'short',
				'3g.20gb', '', 'underutilized', 0.85, 1200, 40960,
				'active', now())`, orgID, cluster, "ctr-"+string(rune('a'+i)))
		require.NoError(t, err)
	}

	clusters, triples, err := gpu.CountOrgGPUInventory(ctx, pool, orgID, []string{visible})
	require.NoError(t, err)
	assert.Equal(t, 1, clusters, "only the visible cluster counts")
	assert.Equal(t, 1, triples)

	clusters, triples, err = gpu.CountOrgGPUInventory(ctx, pool, orgID, nil)
	require.NoError(t, err)
	assert.Equal(t, 0, clusters, "no visible clusters means no inventory, never an org-wide count")
	assert.Equal(t, 0, triples)
}
