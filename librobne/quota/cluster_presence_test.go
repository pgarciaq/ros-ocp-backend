package quota

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestComputeClusterQuotaRecommendationUnknownQuotaUsedSuppressesBase(t *testing.T) {
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName: "team-a",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: UnknownUsed(),
	}
	nsAgg := completeNSAgg(40000, 50000, 60000, 70000)
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, nsAgg, presenceTestConfig())

	assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
	assert.Equal(t, QuotaRiskUnknown, rec.RiskLevel)
	assert.False(t, rec.RecommendedKnown.Has(UsedInputCPURequest))
	assert.Zero(t, rec.Recommended.CPURequestMillicores)
	assert.Nil(t, rec.UtilizationCPURequestPercent)
	assert.Nil(t, rec.Expl.BaseCPUMC)
	require.NotNil(t, rec.Expl.NSQuotaCPUSumMC)
	assert.Equal(t, int64(40000), *rec.Expl.NSQuotaCPUSumMC,
		"the namespace aggregate remains visible as an explanation, but cannot become an exact base")
	assert.False(t, rec.CapacityComplete)
}

func TestComputeClusterQuotaRecommendationUnknownNamespaceMemberSuppressesResource(t *testing.T) {
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName:       "team-a",
		CPURequestHardMC:       100000,
		CPURequestUsedMC:       KnownUsed(30000),
		MemoryRequestHardBytes: 100000,
		MemoryRequestUsedBytes: KnownUsed(1000),
	}
	nsAgg := NamespaceQuotaClusterAggregate{
		Initialized:                   true,
		Known:                         UsedInputMemoryRequest,
		MemoryRequestRecommendedBytes: 0,
	}
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, nsAgg, presenceTestConfig())

	assert.False(t, rec.RecommendedKnown.Has(UsedInputCPURequest))
	assert.True(t, rec.RecommendedKnown.Has(UsedInputMemoryRequest))
	assert.Nil(t, rec.UtilizationCPURequestPercent)
	assert.Equal(t, int64(1100), rec.Recommended.MemoryRequestBytes)
	require.NotNil(t, rec.UtilizationMemoryRequestPercent)
	assert.Equal(t, 1, *rec.UtilizationMemoryRequestPercent)
	assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
	assert.False(t, rec.CapacityComplete)
	assert.Nil(t, rec.Expl.NSQuotaCPUSumMC)
}

func TestComputeClusterQuotaRecommendationKnownHighSurvivesOtherUnknown(t *testing.T) {
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName:       "team-a",
		CPURequestHardMC:       100000,
		CPURequestUsedMC:       KnownUsed(95000),
		MemoryRequestHardBytes: 100000,
		MemoryRequestUsedBytes: UnknownUsed(),
	}
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, completeNSAgg(0, 0, 0, 0), presenceTestConfig())

	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	require.NotNil(t, rec.UtilizationCPURequestPercent)
	assert.Equal(t, 95, *rec.UtilizationCPURequestPercent)
	assert.Nil(t, rec.UtilizationMemoryRequestPercent)
	assert.False(t, rec.CapacityComplete)
	assert.Equal(t, QuotaCapacityFreed{}, rec.CapacityFreed)
}

func TestNamespaceQuotaClusterAggregateKnownState(t *testing.T) {
	zero := NamespaceQuotaClusterAggregate{}
	assert.False(t, zero.Initialized)
	assert.False(t, zero.ResourceKnown(UsedInputCPURequest))
	assert.False(t, zero.Recommended(UsedInputCPURequest).Known)

	m1 := completeNSAgg(100, 200, 3000, 4000)
	m2 := completeNSAgg(11, 22, 333, 444)
	forward := NamespaceQuotaClusterAggregate{}
	forward.Add(m1)
	forward.Add(m2)
	reverse := NamespaceQuotaClusterAggregate{}
	reverse.Add(m2)
	reverse.Add(m1)

	assert.Equal(t, forward, reverse, "known-state aggregation must be order-independent")
	assert.Equal(t, int64(111), forward.CPURequestRecommendedMC)
	assert.Equal(t, int64(222), forward.CPULimitRecommendedMC)
	assert.Equal(t, int64(3333), forward.MemoryRequestRecommendedBytes)
	assert.Equal(t, int64(4444), forward.MemoryLimitRecommendedBytes)
	for _, bit := range namespaceAggregateBits {
		assert.True(t, forward.ResourceKnown(bit))
	}

	unknownCPU := NamespaceQuotaClusterAggregate{
		Initialized:                   true,
		Known:                         UsedInputMemoryRequest,
		MemoryRequestRecommendedBytes: 777,
	}
	partial := NamespaceQuotaClusterAggregate{}
	partial.Add(m1)
	partial.Add(unknownCPU)
	assert.True(t, partial.ResourceKnown(UsedInputMemoryRequest))
	assert.False(t, partial.ResourceKnown(UsedInputCPURequest))
	assert.Zero(t, partial.CPURequestRecommendedMC,
		"an unknown member must clear the partial CPU sum instead of leaving a false lower bound")
	assert.Equal(t, int64(3777), partial.MemoryRequestRecommendedBytes)

	withMissing := NamespaceQuotaClusterAggregate{}
	withMissing.Add(m1)
	withMissing.AddMissing()
	assert.True(t, withMissing.Initialized)
	for _, bit := range namespaceAggregateBits {
		assert.False(t, withMissing.ResourceKnown(bit))
		assert.Zero(t, withMissing.Recommended(bit).Value)
	}

	missingFirst := NamespaceQuotaClusterAggregate{}
	missingFirst.AddMissing()
	missingFirst.Add(m2)
	assert.Equal(t, withMissing, missingFirst, "AddMissing must be order-independent")

	ignored := NamespaceQuotaClusterAggregate{}
	ignored.Add(NamespaceQuotaClusterAggregate{})
	assert.False(t, ignored.Initialized, "an uninitialized member is not an observed zero")
}

func TestNamespaceQuotaClusterAggregateFromRecommendations(t *testing.T) {
	agg := NamespaceQuotaClusterAggregate{}
	agg.AddRecommendation(QuotaRec{
		RecommendedKnown: UsedInputCPURequest | UsedInputMemoryRequest,
		Recommended: QuotaResourceBundle{
			CPURequestMillicores: 100,
			MemoryRequestBytes:   1000,
		},
		CapacityComplete: false,
	})
	agg.AddRecommendation(QuotaRec{
		RecommendedKnown: UsedInputCPURequest | UsedInputMemoryRequest | UsedInputCPULimit | UsedInputMemoryLimit,
		Recommended: QuotaResourceBundle{
			CPURequestMillicores: 200,
			CPULimitMillicores:   300,
			MemoryRequestBytes:   2000,
			MemoryLimitBytes:     4000,
		},
		CapacityComplete: true,
	})

	assert.True(t, agg.Initialized)
	assert.True(t, agg.ResourceKnown(UsedInputCPURequest))
	assert.True(t, agg.ResourceKnown(UsedInputMemoryRequest))
	assert.False(t, agg.ResourceKnown(UsedInputCPULimit))
	assert.False(t, agg.ResourceKnown(UsedInputMemoryLimit))
	assert.Equal(t, int64(300), agg.CPURequestRecommendedMC)
	assert.Equal(t, int64(3000), agg.MemoryRequestRecommendedBytes)
	assert.Zero(t, agg.CPULimitRecommendedMC)
	assert.Zero(t, agg.MemoryLimitRecommendedBytes)
	assert.Equal(t, KnownUsed(300), agg.Recommended(UsedInputCPURequest))
	assert.False(t, agg.Recommended(UsedInputCPULimit).Known)

	// CapacityComplete is verdict state, never per-resource recommendation
	// provenance. A complete row with no known recommended bits clears them.
	cleared := NamespaceQuotaClusterAggregate{}
	cleared.AddRecommendation(QuotaRec{
		RecommendedKnown: UsedInputCPURequest,
		Recommended:      QuotaResourceBundle{CPURequestMillicores: 42},
		CapacityComplete: true,
	})
	cleared.AddRecommendation(QuotaRec{CapacityComplete: true})
	assert.False(t, cleared.ResourceKnown(UsedInputCPURequest))
	assert.False(t, cleared.Recommended(UsedInputCPURequest).Known)
	assert.Zero(t, cleared.CPURequestRecommendedMC)
}

func TestComputeClusterQuotaRecommendationKnownObjectCountHighSurvivesUnknown(t *testing.T) {
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName:       "team-a",
		CPURequestHardMC:       1000,
		CPURequestUsedMC:       UnknownUsed(),
		MemoryRequestHardBytes: 4096,
		MemoryRequestUsedBytes: UnknownUsed(),
		ObjectCountHard:        50,
		ObjectCountUsed:        KnownUsed(50),
	}
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, completeNSAgg(0, 0, 0, 0), presenceTestConfig())

	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	assert.False(t, rec.CapacityComplete)
	assert.Nil(t, rec.Expl.MaxUtilizationBP,
		"object count is a verdict operand, never a public utilization operand")
	assert.Contains(t, rec.NotificationCodes, NotifQuotaBlocking)
	assert.Contains(t, rec.NotificationCodes, NotifQuotaNearCapacity)
	assert.Contains(t, rec.NotificationCodes, NotifClusterQuotaAtCapacity)
}

func TestComputeClusterQuotaRecommendationObjectCountUnknownOnly(t *testing.T) {
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName: "team-a",
		CPURequestHardMC: 1000,
		CPURequestUsedMC: KnownUsed(100),
		ObjectCountHard:  50,
		ObjectCountUsed:  UnknownUsed(),
	}
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, knownZeroNSAgg(), presenceTestConfig())

	assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
	assert.Equal(t, QuotaRiskUnknown, rec.RiskLevel)
	assert.True(t, rec.CapacityComplete)
	require.NotNil(t, rec.Expl.MaxUtilizationBP)
	assert.Equal(t, int32(1000), *rec.Expl.MaxUtilizationBP,
		"object count is not a public operand")
	assert.Equal(t, QuotaReasonObjectCountUsedUnknown, rec.Expl.RecommendationReason)
}

func TestComputeClusterQuotaRecommendationKnownPublicHighSurvivesUnknownObjectCount(t *testing.T) {
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName: "team-a",
		CPURequestHardMC: 1000,
		CPURequestUsedMC: KnownUsed(950),
		ObjectCountHard:  50,
		ObjectCountUsed:  UnknownUsed(),
	}
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, knownZeroNSAgg(), presenceTestConfig())

	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	assert.True(t, rec.CapacityComplete,
		"object count is a verdict operand and must not clear public capacity completeness")
	require.NotNil(t, rec.UtilizationCPURequestPercent)
	assert.Equal(t, 95, *rec.UtilizationCPURequestPercent)
	require.NotNil(t, rec.Expl.MaxUtilizationBP)
	assert.Equal(t, int32(9500), *rec.Expl.MaxUtilizationBP)
	assert.Equal(t, QuotaRecTypeRaise, rec.Expl.RecommendationReason)
	assert.Contains(t, rec.NotificationCodes, NotifQuotaNearCapacity)
	assert.Contains(t, rec.NotificationCodes, NotifClusterQuotaAtCapacity)
	assert.NotContains(t, rec.NotificationCodes, NotifQuotaBlocking)
}

func TestClusterPublicAndVerdictMaxExcludeCPULimits(t *testing.T) {
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName:     "team-a",
		CPURequestHardMC:     10000,
		CPURequestUsedMC:     KnownUsed(1000),
		CPULimitHardMC:       1000,
		CPULimitUsedMC:       KnownUsed(999),
		MemoryLimitHardBytes: 1000,
		MemoryLimitUsedBytes: KnownUsed(999),
	}
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, knownZeroNSAgg(), presenceTestConfig())

	require.NotNil(t, rec.Expl.MaxUtilizationBP)
	assert.Equal(t, int32(1000), *rec.Expl.MaxUtilizationBP,
		"cluster public max must not include CPU limits")
	assert.NotEqual(t, QuotaRecTypeRaise, rec.RecommendationType,
		"cluster verdict max must not include CPU limits")
	assert.NotEqual(t, QuotaRiskHigh, rec.RiskLevel,
		"cluster verdict max must not include CPU limits")
}
