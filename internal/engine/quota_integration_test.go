package engine_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine/quota"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

func TestWriteQuotaRecommendations_PersistsQuotaID(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	testutil.ActivateQuotaUsedWriterFenceForTest(t, pool)
	ctx := context.Background()

	const (
		org       = "org-write-quota-test"
		cluster   = "550e8400-e29b-41d4-a716-446655440001"
		namespace = "write-ns"
		quotaName = "write-budget"
	)

	rec := quota.QuotaRec{
		OrgID:              org,
		ClusterUUID:        cluster,
		Namespace:          namespace,
		QuotaName:          quotaName,
		HeadroomBP:         11000,
		RecommendationType: quota.QuotaRecTypeTighten,
		RiskLevel:          quota.QuotaRiskLow,
		Currency:           "USD",
		NotificationCodes:  []int16{},
		Snapshot: quota.NamespaceQuotaSnapshot{
			CPURequestHardMC: 100000,
			CPURequestUsedMC: libquota.KnownUsed(25000),
			LastObservedAt:   time.Now().UTC().Truncate(time.Second),
		},
		Recommended: quota.QuotaResourceBundle{
			CPURequestMillicores: 36000,
		},
		CapacityFreed: quota.QuotaCapacityFreed{CPUMillicores: 64000},
	}

	err := quota.WriteQuotaRecommendations(ctx, pool, []quota.QuotaRec{rec})
	require.NoError(t, err)

	var gotQuotaID *string
	err = pool.QueryRow(ctx, `
		SELECT quota_id FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3 AND quota_name = $4`,
		org, cluster, namespace, quotaName,
	).Scan(&gotQuotaID)
	require.NoError(t, err)

	expectedID := model.NativeQuotaID(cluster, namespace, quotaName)
	require.NotNil(t, gotQuotaID, "quota_id should be populated by WriteQuotaRecommendations")
	assert.Equal(t, expectedID, *gotQuotaID)
}

func TestWriteQuotaRecommendations_UpsertUpdatesQuotaID(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	const (
		org       = "org-write-quota-upsert"
		cluster   = "550e8400-e29b-41d4-a716-446655440002"
		namespace = "upsert-ns"
		quotaName = "upsert-budget"
	)

	_, err := pool.Exec(ctx, `
		INSERT INTO quota_recommendation_sets (
			org_id, cluster_uuid, namespace, quota_name,
			recommendation_type, risk_level, last_observed_at
		) VALUES ($1, $2::uuid, $3, $4, 'optimal', 'low', NOW())`,
		org, cluster, namespace, quotaName,
	)
	require.NoError(t, err)

	var preID *string
	err = pool.QueryRow(ctx, `
		SELECT quota_id FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3 AND quota_name = $4`,
		org, cluster, namespace, quotaName,
	).Scan(&preID)
	require.NoError(t, err)
	assert.Nil(t, preID, "quota_id should be NULL before UPSERT")

	// The seed row is a legacy marker-0 row written while the fence is still
	// inactive. Only the production upsert under test needs attestation.
	testutil.ActivateQuotaUsedWriterFenceForTest(t, pool)

	rec := quota.QuotaRec{
		OrgID:              org,
		ClusterUUID:        cluster,
		Namespace:          namespace,
		QuotaName:          quotaName,
		HeadroomBP:         11000,
		RecommendationType: quota.QuotaRecTypeTighten,
		RiskLevel:          quota.QuotaRiskLow,
		Currency:           "USD",
		NotificationCodes:  []int16{},
		Snapshot: quota.NamespaceQuotaSnapshot{
			CPURequestHardMC: 100000,
			CPURequestUsedMC: libquota.KnownUsed(25000),
			LastObservedAt:   time.Now().UTC().Truncate(time.Second),
		},
		Recommended:   quota.QuotaResourceBundle{CPURequestMillicores: 36000},
		CapacityFreed: quota.QuotaCapacityFreed{CPUMillicores: 64000},
	}

	err = quota.WriteQuotaRecommendations(ctx, pool, []quota.QuotaRec{rec})
	require.NoError(t, err)

	var postID *string
	err = pool.QueryRow(ctx, `
		SELECT quota_id FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3 AND quota_name = $4`,
		org, cluster, namespace, quotaName,
	).Scan(&postID)
	require.NoError(t, err)

	expectedID := model.NativeQuotaID(cluster, namespace, quotaName)
	require.NotNil(t, postID, "UPSERT should populate quota_id on existing rows")
	assert.Equal(t, expectedID, *postID)
}
