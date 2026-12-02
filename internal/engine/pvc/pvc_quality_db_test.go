package pvc

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestReadClusterOldPVCRecommendations_ShortTermOnly is the reader half of
// #1031. The fixture stores BOTH a short and a medium row for one PVC with
// distinct recommended_bytes values, so a reader still filtering term='medium'
// returns the wrong number instead of failing to find a row.
func TestReadClusterOldPVCRecommendations_ShortTermOnly(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-pvc-quality-reader"
	clusterUUID := "11111111-2222-3333-4444-555555555555"

	_, err := pool.Exec(ctx, `DELETE FROM pvc_recommendation_sets WHERE org_id = $1`, orgID)
	require.NoError(t, err)

	seed := []struct {
		pvc         string
		term        string
		recommended int64
		updatedAt   time.Time
	}{
		{"both-terms", "medium", 2000, time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)},
		{"both-terms", "short", 4600, time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)},
		{"medium-only", "medium", 3000, time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)},
	}
	for _, s := range seed {
		_, err := pool.Exec(ctx, `
			INSERT INTO pvc_recommendation_sets (
				org_id, cluster_uuid, namespace, persistentvolumeclaim,
				term, capacity_bytes, recommended_bytes, updated_at
			) VALUES ($1, $2::uuid, 'ns1', $3, $4, 4000, $5, $6)`,
			orgID, clusterUUID, s.pvc, s.term, s.recommended, s.updatedAt)
		require.NoError(t, err)
	}

	got, err := ReadClusterOldPVCRecommendations(ctx, pool, orgID, clusterUUID)
	require.NoError(t, err)

	require.Len(t, got, 1, "only the PVC that has a short-term row may be returned")
	old, ok := got[QualityKey{Namespace: "ns1", PVCName: "both-terms"}]
	require.True(t, ok, "the short-term row must be returned")
	require.NotNil(t, old.RecommendedBytes)
	assert.Equal(t, int64(4600), *old.RecommendedBytes,
		"reader must return the short-term recommendation, not the medium-term one")
}
