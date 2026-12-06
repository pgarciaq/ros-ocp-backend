package engine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	libtypes "github.com/redhatinsights/ros-ocp-backend/librobne/types"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1068: PVC notification evaluation must use the org's resolved container
// thresholds. Before the fix RecommendPVCs passed the platform defaults, so a
// tenant's sparse_data_threshold override reached container and namespace
// notifications but not PVC ones.
//
// The lever is sparse_data_threshold: a PVC observed on 3 days is sparse when
// the org raises the threshold to 5 and not sparse at the default 2.
func TestRecommendPVCs_NotificationThresholdsUseOrgOverride(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()

	testutil.EnsureMonthlyPartition(t, pool, "daily_pvc_digests", now)
	testutil.EnsureMonthlyPartition(t, pool, "daily_pvc_digests", now.AddDate(0, 0, -4))

	overrideOrg := "org-pvc-notif-override-" + t.Name()
	baselineOrg := "org-pvc-notif-baseline-" + t.Name()
	t.Cleanup(func() {
		for _, orgID := range []string{overrideOrg, baselineOrg} {
			_, _ = pool.Exec(ctx, `DELETE FROM daily_pvc_digests WHERE org_id = $1`, orgID)
			_, _ = pool.Exec(ctx, `DELETE FROM recommendation_thresholds WHERE org_id = $1`, orgID)
		}
	})

	// The digest table's unique key is (cluster_uuid, namespace, pvc, day), so
	// the two orgs are separated by namespace, not by org_id.
	for _, fixture := range []struct{ orgID, namespace string }{
		{overrideOrg, "apps-override"},
		{baselineOrg, "apps-baseline"},
	} {
		for d := 3; d >= 1; d-- {
			_, err := pool.Exec(ctx, `
				INSERT INTO daily_pvc_digests (
					bucket_date, org_id, cluster_uuid, namespace, persistentvolumeclaim, storageclass,
					capacity_bytes, request_bytes, usage_bytes_min, usage_bytes_max, usage_bytes_avg, sample_count
				) VALUES ($1, $2, $3, $4, 'sparse-pvc', 'standard',
					10737418240, 10737418240, 900000000, 1100000000, 1000000000, 24)`,
				now.AddDate(0, 0, -d).Format("2006-01-02"), fixture.orgID, testutil.TestClusterUUID, fixture.namespace)
			require.NoError(t, err)
		}
	}

	// The override lives where container and namespace resolvers read it.
	_, err := pool.Exec(ctx, `
		INSERT INTO recommendation_thresholds (org_id, recommendation_type, thresholds)
		VALUES ($1, 'container', '{"sparse_data_threshold": 5}'::jsonb)`, overrideOrg)
	require.NoError(t, err)

	terms := DefaultTermsForPlugin("pvc")

	overrideRecs, err := RecommendPVCs(ctx, pool, overrideOrg, testutil.TestClusterUUID, terms)
	require.NoError(t, err)
	baselineRecs, err := RecommendPVCs(ctx, pool, baselineOrg, testutil.TestClusterUUID, terms)
	require.NoError(t, err)

	overrideMedium := mediumPVCRec(t, overrideRecs)
	baselineMedium := mediumPVCRec(t, baselineRecs)
	require.Equal(t, 3, overrideMedium.DataDays, "fixture: the PVC must be observed on three days")

	assert.Contains(t, overrideMedium.NotificationCodes, libtypes.NotifSparseData,
		"sparse_data_threshold=5 must flag a 3-day PVC as sparse")
	assert.NotContains(t, baselineMedium.NotificationCodes, libtypes.NotifSparseData,
		"the default sparse_data_threshold=2 must not flag a 3-day PVC")
}

func mediumPVCRec(t *testing.T, recs []PVCRec) PVCRec {
	t.Helper()
	for _, rec := range recs {
		if rec.Term == "medium" {
			return rec
		}
	}
	require.FailNow(t, "no medium-term PVC recommendation produced")
	return PVCRec{}
}
