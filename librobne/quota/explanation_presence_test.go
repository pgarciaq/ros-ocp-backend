package quota

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	libtypes "github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

func TestQuotaExplanationUnknownFactorsPersistNull(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 1000,
		CPURequestUsedMC: UnknownUsed(),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, ContainerQuotaAggregate{}, presenceTestConfig())

	assert.Nil(t, rec.Expl.ContainerCPUSumMC)
	assert.Nil(t, rec.Expl.ContainerMemSumBytes)
	assert.Nil(t, rec.Expl.SignalCCPUUsedMC)
	assert.Nil(t, rec.Expl.MaxUtilizationBP)
	assert.Equal(t, QuotaReasonUsedUnknown, rec.Expl.RecommendationReason)

	args := libtypes.AppendQuotaExplArgs(nil, rec.Expl)
	require.Len(t, args, 7)
	assert.Nil(t, args[1])
	assert.Nil(t, args[2])
	assert.Nil(t, args[3])
	assert.Nil(t, args[4])

	clusterRec := ComputeClusterQuotaRecommendation("org1", "cluster1", ClusterQuotaSnapshot{
		ClusterQuotaName: "team-a",
		CPURequestHardMC: 1000,
		CPURequestUsedMC: UnknownUsed(),
	}, NamespaceQuotaClusterAggregate{}, presenceTestConfig())
	assert.Nil(t, clusterRec.Expl.NSQuotaCPUSumMC)
	assert.Nil(t, clusterRec.Expl.NSQuotaMemSumBytes)
	assert.Nil(t, clusterRec.Expl.BaseCPUMC)
	assert.Nil(t, clusterRec.Expl.MaxUtilizationBP)

	clusterArgs := libtypes.AppendClusterQuotaExplArgs(nil, clusterRec.Expl)
	require.Len(t, clusterArgs, 6)
	assert.Nil(t, clusterArgs[1])
	assert.Nil(t, clusterArgs[2])
	assert.Nil(t, clusterArgs[3])
	assert.Nil(t, clusterArgs[4])
}

func TestQuotaExplanationObservedZeroPersistsZero(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 1000,
		CPURequestUsedMC: KnownUsed(0),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, knownZeroContainerAgg(), presenceTestConfig())

	require.NotNil(t, rec.Expl.ContainerCPUSumMC)
	assert.Zero(t, *rec.Expl.ContainerCPUSumMC)
	require.NotNil(t, rec.Expl.ContainerMemSumBytes)
	assert.Zero(t, *rec.Expl.ContainerMemSumBytes)
	require.NotNil(t, rec.Expl.SignalCCPUUsedMC)
	assert.Zero(t, *rec.Expl.SignalCCPUUsedMC)
	require.NotNil(t, rec.Expl.MaxUtilizationBP)
	assert.Zero(t, *rec.Expl.MaxUtilizationBP)

	args := libtypes.AppendQuotaExplArgs(nil, rec.Expl)
	require.Len(t, args, 7)
	assert.Equal(t, int64(0), args[1])
	assert.Equal(t, int64(0), args[2])
	assert.Equal(t, int64(0), args[3])
	assert.Equal(t, int32(0), args[4])

	clusterRec := ComputeClusterQuotaRecommendation("org1", "cluster1", ClusterQuotaSnapshot{
		ClusterQuotaName: "team-a",
		CPURequestHardMC: 1000,
		CPURequestUsedMC: KnownUsed(0),
	}, knownZeroNSAgg(), presenceTestConfig())
	require.NotNil(t, clusterRec.Expl.NSQuotaCPUSumMC)
	assert.Zero(t, *clusterRec.Expl.NSQuotaCPUSumMC)
	require.NotNil(t, clusterRec.Expl.BaseCPUMC)
	assert.Zero(t, *clusterRec.Expl.BaseCPUMC)
	require.NotNil(t, clusterRec.Expl.MaxUtilizationBP)
	assert.Zero(t, *clusterRec.Expl.MaxUtilizationBP)

	clusterArgs := libtypes.AppendClusterQuotaExplArgs(nil, clusterRec.Expl)
	require.Len(t, clusterArgs, 6)
	assert.Equal(t, int64(0), clusterArgs[1])
	assert.Equal(t, int64(0), clusterArgs[3])
	assert.Equal(t, int32(0), clusterArgs[4])
}
