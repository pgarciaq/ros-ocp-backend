package gpu

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1070 mechanism: the caller's term order is not a contract, but the quality
// row is computed from the first recommendation that carried a profile, and the
// old side was read without a term predicate. Both sides must name the anchor
// term, or stability compares two different recommendations.
func TestBuildGPUMIGQualityRows_UsesAnchorTerm(t *testing.T) {
	key := GPUContainerKey{Namespace: "ns-anchor", Workload: "wl", ContainerName: "ctr"}
	newRecs := map[GPUContainerKey][]*GPURec{
		// Long first: slice order is the caller's, not a promise.
		key: {
			{Term: "long", RecommendedGPUProfile: "2g.10gb"},
			{Term: "short", RecommendedGPUProfile: "1g.5gb"},
		},
	}
	oldRecs := map[GPUContainerKey]OldGPUMIGRecommendation{
		// What the short term recommended last run.
		key: {RecommendedGPUProfile: "1g.5gb", UpdatedAt: time.Now().UTC().Add(-48 * time.Hour)},
	}

	rows := BuildGPUMIGQualityRows(context.TODO(), nil, "org-anchor", "cluster-anchor", newRecs, oldRecs, nil)
	require.Len(t, rows, 1)
	assert.Equal(t, float32(1.0), rows[0].StabilityPct,
		"short vs short is unchanged; the long profile (2g.10gb) would report a change")
}

func TestBuildGPUMIGQualityRows_NoAnchorTermNoRow(t *testing.T) {
	key := GPUContainerKey{Namespace: "ns-anchor", Workload: "wl", ContainerName: "ctr-no-short"}
	newRecs := map[GPUContainerKey][]*GPURec{
		key: {{Term: "long", RecommendedGPUProfile: "2g.10gb"}},
	}

	rows := BuildGPUMIGQualityRows(context.TODO(), nil, "org-anchor", "cluster-anchor", newRecs, nil, nil)
	assert.Empty(t, rows,
		"a container with no anchor-term recommendation has nothing to measure; borrowing another term invents the baseline")
}

// The reader must reach the table GPU MIG recommendations actually live in, and
// only the anchor term's row: gpu_mig_recommendation_sets holds one row per
// (container, term).
func TestReadClusterOldGPUMIGRecommendations_ReadsAnchorTerm(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-gpu-anchor-1070"
	cluster := "abababab-1070-1070-1070-abababababab"

	shortAt := time.Now().UTC().Add(-72 * time.Hour)
	mediumAt := time.Now().UTC().Add(-1 * time.Hour)
	_, err := pool.Exec(ctx, `
		INSERT INTO gpu_mig_recommendation_sets
			(org_id, cluster_uuid, namespace, workload, container_name, term, recommended_gpu_profile, updated_at)
		VALUES
			($1, $2::uuid, 'ns-read', 'wl', 'ctr', 'short',  '1g.5gb', $3),
			($1, $2::uuid, 'ns-read', 'wl', 'ctr', 'medium', '3g.20gb', $4)`,
		orgID, cluster, shortAt, mediumAt)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM gpu_mig_recommendation_sets WHERE org_id = $1`, orgID)
	})

	old, err := ReadClusterOldGPUMIGRecommendations(ctx, pool, orgID, cluster)
	require.NoError(t, err, "the read must target the table the recommendations are stored in")
	require.Len(t, old, 1)
	got, ok := old[GPUContainerKey{Namespace: "ns-read", Workload: "wl", ContainerName: "ctr"}]
	require.True(t, ok)
	assert.Equal(t, "1g.5gb", got.RecommendedGPUProfile, "the anchor term's profile, not medium's")
	assert.WithinDuration(t, shortAt, got.UpdatedAt, time.Second, "the anchor term's row age")
}
