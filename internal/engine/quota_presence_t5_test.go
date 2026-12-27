package engine_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	enginequota "github.com/redhatinsights/ros-ocp-backend/internal/engine/quota"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

func TestWriteQuotaRecommendationsPresence(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-t5-ns-presence"
	clusterUUID := uuid.NewString()
	mask := libquota.UsedInputCPURequest | libquota.UsedInputCPULimit |
		libquota.UsedInputMemoryRequest | libquota.UsedInputStorageRequest |
		libquota.UsedInputPods | libquota.UsedInputObjectCount

	snap := libquota.NamespaceQuotaSnapshot{
		Namespace:               "ns-presence",
		QuotaName:               "quota-presence",
		CPURequestHardMC:        1000,
		CPURequestUsedMC:        libquota.UnknownUsed(),
		CPULimitHardMC:          2000,
		CPULimitUsedMC:          libquota.KnownUsed(0),
		MemoryRequestHardBytes:  4096,
		MemoryRequestUsedBytes:  libquota.KnownUsed(512),
		MemoryLimitHardBytes:    0,
		MemoryLimitUsedBytes:    libquota.UnknownUsed(),
		StorageRequestHardBytes: 1000,
		StorageRequestUsedBytes: libquota.KnownUsed(100),
		PodsHard:                100,
		PodsUsed:                libquota.KnownUsed(0),
		ObjectCountHard:         50,
		ObjectCountUsed:         libquota.UnknownUsed(),
		UsedSemantics:           libquota.UsedSemanticsPresenceV1,
		UsedInput:               mask,
		LastObservedAt:          time.Now().UTC().Truncate(time.Second),
	}
	agg := libquota.ContainerQuotaAggregate{
		Initialized:           true,
		Known:                 libquota.UsedInputCPURequest | libquota.UsedInputCPULimit | libquota.UsedInputMemoryRequest | libquota.UsedInputMemoryLimit,
		CPURequestSumMC:       100,
		CPULimitSumMC:         200,
		MemoryRequestSumBytes: 300,
		MemoryLimitSumBytes:   400,
	}
	cfg := libquota.DefaultQuotaRecConfig()
	// Below-100% headroom makes the exact final numerator differ from the
	// recommendation. A writer accidentally binding Recommended.* would store
	// 500 BP here instead of the observed 1000 BP.
	cfg.HeadroomBasisPoints = 5000
	rec := libquota.ComputeQuotaRecommendation(orgID, clusterUUID, snap, agg, cfg)
	require.Nil(t, rec.Utilization.CPURequestBP)
	require.NotNil(t, rec.Utilization.CPULimitBP)
	require.Equal(t, 1000, *rec.Utilization.CPULimitBP)
	require.NotNil(t, rec.Utilization.StorageRequestBP)
	require.Equal(t, 1000, *rec.Utilization.StorageRequestBP)

	require.NoError(t, enginequota.WriteQuotaRecommendations(ctx, pool, []libquota.QuotaRec{rec}))

	var (
		cpuReqUsed, cpuLimUsed, memReqUsed, memLimUsed *int64
		storageUsed, podsUsed, objectUsed              *int64
		cpuReqUtil, cpuLimUtil, memReqUtil             *int
		storageUtil, podsUtil                          *int
		semantics, storedMask                          int16
		complete                                       bool
	)
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used_millicores, cpu_limit_used_millicores,
			memory_request_used_bytes, memory_limit_used_bytes,
			storage_request_used_bytes, pods_used, object_count_used,
			cpu_request_utilization_bp, cpu_limit_utilization_bp,
			memory_request_utilization_bp, utilization_storage_request_bp,
			utilization_pods_bp, used_semantics, used_input_mask, capacity_complete
		FROM quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND namespace=$3 AND quota_name=$4`,
		orgID, clusterUUID, snap.Namespace, snap.QuotaName).Scan(
		&cpuReqUsed, &cpuLimUsed, &memReqUsed, &memLimUsed,
		&storageUsed, &podsUsed, &objectUsed,
		&cpuReqUtil, &cpuLimUtil, &memReqUtil, &storageUtil, &podsUtil,
		&semantics, &storedMask, &complete,
	))

	assert.Nil(t, cpuReqUsed, "unknown used must persist as SQL NULL")
	require.NotNil(t, cpuLimUsed, "known zero must not persist as SQL NULL")
	assert.Zero(t, *cpuLimUsed)
	require.NotNil(t, memReqUsed)
	assert.Equal(t, int64(512), *memReqUsed)
	assert.Nil(t, memLimUsed)
	require.NotNil(t, storageUsed)
	assert.Equal(t, int64(100), *storageUsed)
	require.NotNil(t, podsUsed)
	assert.Zero(t, *podsUsed)
	assert.Nil(t, objectUsed)
	assert.Nil(t, cpuReqUtil)
	require.NotNil(t, cpuLimUtil)
	assert.Equal(t, 1000, *cpuLimUtil)
	require.NotNil(t, memReqUtil)
	assert.Equal(t, 1250, *memReqUtil)
	require.NotNil(t, storageUtil)
	assert.Equal(t, 1000, *storageUtil, "writer must persist final formula utilization, not the recommendation")
	require.NotNil(t, podsUtil)
	assert.Zero(t, *podsUtil)
	assert.Equal(t, int16(libquota.UsedSemanticsPresenceV1), semantics)
	assert.Equal(t, mask.Int16(), storedMask)
	assert.False(t, complete)
}

func TestWriteClusterQuotaRecommendationsPresence(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-t5-crq-presence"
	clusterUUID := uuid.NewString()
	mask := libquota.UsedInputCPURequest | libquota.UsedInputCPULimit |
		libquota.UsedInputMemoryRequest | libquota.UsedInputStorageRequest |
		libquota.UsedInputPods | libquota.UsedInputObjectCount

	snap := libquota.ClusterQuotaSnapshot{
		ClusterQuotaName:        "crq-presence",
		Namespaces:              "ns-a",
		CPURequestHardMC:        1000,
		CPURequestUsedMC:        libquota.KnownUsed(100),
		CPULimitHardMC:          2000,
		CPULimitUsedMC:          libquota.KnownUsed(0),
		MemoryRequestHardBytes:  4096,
		MemoryRequestUsedBytes:  libquota.UnknownUsed(),
		MemoryLimitHardBytes:    0,
		MemoryLimitUsedBytes:    libquota.UnknownUsed(),
		StorageRequestHardBytes: 1000,
		StorageRequestUsedBytes: libquota.KnownUsed(100),
		PodsHard:                100,
		PodsUsed:                libquota.KnownUsed(0),
		ObjectCountHard:         50,
		ObjectCountUsed:         libquota.UnknownUsed(),
		UsedSemantics:           libquota.UsedSemanticsPresenceV1,
		UsedInput:               mask,
		LastObservedAt:          time.Now().UTC().Truncate(time.Second),
	}
	nsAgg := libquota.NamespaceQuotaClusterAggregate{
		Initialized:                   true,
		Known:                         libquota.UsedInputCPURequest | libquota.UsedInputCPULimit | libquota.UsedInputMemoryRequest | libquota.UsedInputMemoryLimit,
		CPURequestRecommendedMC:       90,
		CPULimitRecommendedMC:         0,
		MemoryRequestRecommendedBytes: 0,
		MemoryLimitRecommendedBytes:   0,
	}
	cfg := libquota.DefaultQuotaRecConfig()
	cfg.HeadroomBasisPoints = 5000
	rec := libquota.ComputeClusterQuotaRecommendation(orgID, clusterUUID, snap, nsAgg, cfg)
	require.NotNil(t, rec.UtilizationCPURequestPercent)
	require.Equal(t, 10, *rec.UtilizationCPURequestPercent)
	require.NotNil(t, rec.UtilizationStorageRequestPercent)
	require.Equal(t, 10, *rec.UtilizationStorageRequestPercent)

	require.NoError(t, enginequota.WriteClusterQuotaRecommendations(ctx, pool, []libquota.ClusterQuotaRec{rec}))

	var (
		cpuReqUsed, cpuLimUsed, memReqUsed, memLimUsed *int64
		storageUsed, podsUsed, objectUsed              *int64
		cpuReqUtil, memReqUtil                         *int
		storageUtil, podsUtil                          *int
		semantics, storedMask                          int16
		complete                                       bool
	)
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used, cpu_limit_used,
			memory_request_used, memory_limit_used,
			storage_request_used, pods_used, object_count_used,
			utilization_cpu_request_percent,
			utilization_memory_request_percent,
			utilization_storage_request_percent, utilization_pods_percent,
			used_semantics, used_input_mask, capacity_complete
		FROM cluster_quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name=$3`,
		orgID, clusterUUID, snap.ClusterQuotaName).Scan(
		&cpuReqUsed, &cpuLimUsed, &memReqUsed, &memLimUsed,
		&storageUsed, &podsUsed, &objectUsed,
		&cpuReqUtil, &memReqUtil, &storageUtil, &podsUtil,
		&semantics, &storedMask, &complete,
	))

	require.NotNil(t, cpuReqUsed)
	assert.Equal(t, int64(100), *cpuReqUsed)
	require.NotNil(t, cpuLimUsed)
	assert.Zero(t, *cpuLimUsed)
	assert.Nil(t, memReqUsed)
	assert.Nil(t, memLimUsed)
	require.NotNil(t, storageUsed)
	assert.Equal(t, int64(100), *storageUsed)
	require.NotNil(t, podsUsed)
	assert.Zero(t, *podsUsed)
	assert.Nil(t, objectUsed)
	require.NotNil(t, cpuReqUtil)
	assert.Equal(t, 10, *cpuReqUtil)
	assert.Nil(t, memReqUtil)
	require.NotNil(t, storageUtil)
	assert.Equal(t, 10, *storageUtil, "writer must persist final formula utilization, not the recommendation")
	require.NotNil(t, podsUtil)
	assert.Zero(t, *podsUtil)
	assert.Equal(t, int16(libquota.UsedSemanticsPresenceV1), semantics)
	assert.Equal(t, mask.Int16(), storedMask)
	assert.False(t, complete)
}

func TestQuotaRecommendationKnownZeroPersistsZero(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-t5-known-zero"
	clusterUUID := uuid.NewString()

	nsRec := libquota.QuotaRec{
		OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "ns-zero", QuotaName: "quota-zero",
		RecommendationType: libquota.QuotaRecTypeUnknown,
		RiskLevel:          libquota.QuotaRiskUnknown,
		NotificationCodes:  []int16{},
		Snapshot: libquota.NamespaceQuotaSnapshot{
			Namespace: "ns-zero", QuotaName: "quota-zero",
			CPURequestHardMC: 1000, CPURequestUsedMC: libquota.KnownUsed(0),
			UsedInput: libquota.UsedInputCPURequest,
		},
	}
	require.NoError(t, enginequota.WriteQuotaRecommendations(ctx, pool, []libquota.QuotaRec{nsRec}))

	clRec := libquota.ClusterQuotaRec{
		OrgID: orgID, ClusterUUID: clusterUUID, ClusterQuotaName: "crq-zero",
		RecommendationType: libquota.QuotaRecTypeUnknown,
		RiskLevel:          libquota.QuotaRiskUnknown,
		NotificationCodes:  []int16{},
		Snapshot: libquota.ClusterQuotaSnapshot{
			ClusterQuotaName: "crq-zero",
			CPURequestHardMC: 1000, CPURequestUsedMC: libquota.KnownUsed(0),
			UsedInput: libquota.UsedInputCPURequest,
		},
	}
	require.NoError(t, enginequota.WriteClusterQuotaRecommendations(ctx, pool, []libquota.ClusterQuotaRec{clRec}))

	var nsUsed, clUsed *int64
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used_millicores FROM quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND namespace='ns-zero' AND quota_name='quota-zero'`,
		orgID, clusterUUID).Scan(&nsUsed))
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used FROM cluster_quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name='crq-zero'`,
		orgID, clusterUUID).Scan(&clUsed))
	require.NotNil(t, nsUsed)
	require.NotNil(t, clUsed)
	assert.Zero(t, *nsUsed)
	assert.Zero(t, *clUsed)
}
