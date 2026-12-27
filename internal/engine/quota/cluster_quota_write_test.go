package quota

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1096: the column holds millicores verbatim. Pre-fix the writer divided by
// 1000, so 1500 mC stored 1 core and 900 mC stored 0 — which the nullable
// helper turned into NULL, losing the saving entirely.
func TestWriteClusterQuotaRecommendations_SubCoreCPUPersists(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	testutil.ActivateQuotaUsedWriterFenceForTest(t, pool)
	ctx := context.Background()
	orgID := "org-crq-write-subcore"
	clusterUUID := "eeeeeeee-eeee-eeee-eeee-eeeeeeeeeeee"

	recs := []ClusterQuotaRec{
		{
			OrgID:              orgID,
			ClusterUUID:        clusterUUID,
			ClusterQuotaName:   "sub-core",
			RecommendationType: QuotaRecTypeTighten,
			CapacityFreed:      QuotaCapacityFreed{CPUMillicores: 900},
			NotificationCodes:  []int16{},
		},
		{
			OrgID:              orgID,
			ClusterUUID:        clusterUUID,
			ClusterQuotaName:   "above-core",
			RecommendationType: QuotaRecTypeTighten,
			CapacityFreed:      QuotaCapacityFreed{CPUMillicores: 1500},
			NotificationCodes:  []int16{},
		},
	}
	require.NoError(t, WriteClusterQuotaRecommendations(ctx, pool, recs))

	for name, want := range map[string]int64{"sub-core": 900, "above-core": 1500} {
		var got int64
		err := pool.QueryRow(ctx, `
			SELECT savings_cpu_millicores_freed
			FROM cluster_quota_recommendation_sets
			WHERE org_id = $1 AND cluster_uuid = $2::uuid AND cluster_quota_name = $3`,
			orgID, clusterUUID, name).Scan(&got)
		require.NoError(t, err, "row %s must exist", name)
		require.Equal(t, want, got, "stored millicores for %s must be exact", name)
	}
}
