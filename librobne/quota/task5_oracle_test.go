package quota

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTask7MaxKnownRequiresBothOperands(t *testing.T) {
	tests := []struct {
		name string
		a, b UsedValue
		want UsedValue
	}{
		{name: "both known uses max", a: KnownUsed(10), b: KnownUsed(20), want: KnownUsed(20)},
		{name: "known zero is an operand", a: KnownUsed(0), b: KnownUsed(7), want: KnownUsed(7)},
		{name: "left unknown stays unknown", a: UnknownUsed(), b: KnownUsed(20), want: UnknownUsed()},
		{name: "right unknown stays unknown", a: KnownUsed(10), b: UnknownUsed(), want: UnknownUsed()},
		{name: "both unknown stays unknown", a: UnknownUsed(), b: UnknownUsed(), want: UnknownUsed()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, maxKnown(tc.a, tc.b))
		})
	}
}

func TestTask7NamespaceIndependentHighLowerBoundSurvivesUnknown(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		Namespace:              "app",
		CPURequestHardMC:       1000,
		CPURequestUsedMC:       UnknownUsed(),
		MemoryRequestHardBytes: 4096,
		MemoryRequestUsedBytes: UnknownUsed(),
	}
	agg := ContainerQuotaAggregate{
		Initialized:           true,
		Known:                 UsedInputCPURequest | UsedInputMemoryRequest,
		CPURequestSumMC:       950,
		MemoryRequestSumBytes: 0,
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, agg, presenceTestConfig())

	assert.Nil(t, rec.Utilization.CPURequestBP, "lower bounds must not become exact utilization")
	assert.Nil(t, rec.Utilization.MemoryRequestBP)
	assert.False(t, rec.CapacityComplete)
	assert.Equal(t, QuotaRecTypeUnknown, rec.PublicRecommendationType)
	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	assert.Equal(t, QuotaCapacityFreed{}, rec.CapacityFreed)
	assert.Contains(t, rec.NotificationCodes, NotifQuotaNearCapacity)
	assert.NotContains(t, rec.NotificationCodes, NotifQuotaBlocking)
}

func TestTask7ClusterIndependentHighLowerBoundSurvivesUnknown(t *testing.T) {
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName:       "team-a",
		CPURequestHardMC:       1000,
		CPURequestUsedMC:       UnknownUsed(),
		MemoryRequestHardBytes: 4096,
		MemoryRequestUsedBytes: UnknownUsed(),
	}
	nsAgg := NamespaceQuotaClusterAggregate{
		Initialized:                   true,
		Known:                         UsedInputCPURequest | UsedInputMemoryRequest,
		CPURequestRecommendedMC:       950,
		MemoryRequestRecommendedBytes: 0,
	}
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, nsAgg, presenceTestConfig())

	assert.Nil(t, rec.UtilizationCPURequestPercent, "lower bounds must not become exact base utilization")
	assert.Nil(t, rec.UtilizationMemoryRequestPercent)
	assert.False(t, rec.CapacityComplete)
	assert.Equal(t, QuotaRecTypeUnknown, rec.PublicRecommendationType)
	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	assert.Equal(t, QuotaCapacityFreed{}, rec.CapacityFreed)
	assert.Contains(t, rec.NotificationCodes, NotifQuotaNearCapacity)
	assert.Contains(t, rec.NotificationCodes, NotifClusterQuotaAtCapacity)
	assert.NotContains(t, rec.NotificationCodes, NotifQuotaBlocking)
}

func TestTask7KnownLowZeroAndAllUnknownFailClosed(t *testing.T) {
	cfg := presenceTestConfig()
	tests := []struct {
		name string
		snap NamespaceQuotaSnapshot
		agg  ContainerQuotaAggregate
	}{
		{
			name: "known low plus another unknown",
			snap: NamespaceQuotaSnapshot{
				Namespace: "app", CPURequestHardMC: 1000, CPURequestUsedMC: KnownUsed(100),
				MemoryRequestHardBytes: 4096, MemoryRequestUsedBytes: UnknownUsed(),
			},
			agg: completeContainerAgg(100, 0, 0, 0),
		},
		{
			name: "known zero plus another unknown",
			snap: NamespaceQuotaSnapshot{
				Namespace: "app", CPURequestHardMC: 1000, CPURequestUsedMC: KnownUsed(0),
				MemoryRequestHardBytes: 4096, MemoryRequestUsedBytes: UnknownUsed(),
			},
			agg: completeContainerAgg(0, 0, 0, 0),
		},
		{
			name: "all participating used unknown",
			snap: NamespaceQuotaSnapshot{
				Namespace: "app", CPURequestHardMC: 1000, CPURequestUsedMC: UnknownUsed(),
				MemoryRequestHardBytes: 4096, MemoryRequestUsedBytes: UnknownUsed(),
			},
			agg: ContainerQuotaAggregate{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := ComputeQuotaRecommendation("org1", "cluster1", tc.snap, tc.agg, cfg)
			assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
			assert.Equal(t, QuotaRiskUnknown, rec.RiskLevel)
			assert.Equal(t, QuotaReasonUsedUnknown, rec.Expl.RecommendationReason)
			assert.False(t, rec.CapacityComplete)
			assert.Equal(t, QuotaCapacityFreed{}, rec.CapacityFreed)
			assert.Zero(t, rec.EstimatedSavingsCents)
		})
	}
}

func TestTask7ClusterNonParticipatingUnknownHardZero(t *testing.T) {
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName:       "team-a",
		CPURequestHardMC:       1000,
		CPURequestUsedMC:       KnownUsed(100),
		MemoryRequestHardBytes: 0,
		MemoryRequestUsedBytes: UnknownUsed(),
		ObjectCountHard:        0,
		ObjectCountUsed:        UnknownUsed(),
	}
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, knownZeroNSAgg(), presenceTestConfig())

	assert.Equal(t, QuotaRecTypeTighten, rec.RecommendationType)
	assert.Equal(t, QuotaRiskLow, rec.RiskLevel)
	assert.True(t, rec.CapacityComplete)
	assert.Nil(t, rec.UtilizationMemoryRequestPercent)
}

func TestTask7ResolvePublicRecommendationTypeRequiresCapacityComplete(t *testing.T) {
	cfg := presenceTestConfig()

	t.Run("namespace", func(t *testing.T) {
		snap := NamespaceQuotaSnapshot{
			Namespace: "app", CPURequestHardMC: 1000, CPURequestUsedMC: KnownUsed(100),
		}
		agg := completeContainerAgg(100, 0, 0, 0)
		rec := ComputeQuotaRecommendation("org1", "cluster1", snap, agg, cfg)
		require.Equal(t, QuotaRecTypeTighten, rec.PublicRecommendationType)
		require.True(t, rec.CapacityComplete)
		assert.Equal(t, QuotaRecTypeTighten, rec.ResolvePublicRecommendationType(cfg))

		rec.CapacityComplete = false
		assert.Equal(t, QuotaRecTypeUnknown, rec.ResolvePublicRecommendationType(cfg))
	})

	t.Run("cluster", func(t *testing.T) {
		snap := ClusterQuotaSnapshot{
			ClusterQuotaName: "team-a", CPURequestHardMC: 1000, CPURequestUsedMC: KnownUsed(100),
		}
		nsAgg := completeNSAgg(100, 0, 0, 0)
		rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, nsAgg, cfg)
		require.Equal(t, QuotaRecTypeTighten, rec.PublicRecommendationType)
		require.True(t, rec.CapacityComplete)
		assert.Equal(t, QuotaRecTypeTighten, rec.ResolvePublicRecommendationType(cfg))

		rec.CapacityComplete = false
		assert.Equal(t, QuotaRecTypeUnknown, rec.ResolvePublicRecommendationType(cfg))
	})
}

func TestTask7ObjectCountPublicFinalProvenance(t *testing.T) {
	cfg := presenceTestConfig()

	t.Run("namespace object-count-only unknown keeps public tightening economics", func(t *testing.T) {
		snap := NamespaceQuotaSnapshot{
			Namespace: "app", CPURequestHardMC: 1000, CPURequestUsedMC: KnownUsed(100),
			ObjectCountHard: 50, ObjectCountUsed: UnknownUsed(),
		}
		rec := ComputeQuotaRecommendation("org1", "cluster1", snap, completeContainerAgg(100, 0, 0, 0), cfg)
		assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
		assert.Equal(t, QuotaRiskUnknown, rec.RiskLevel)
		assert.Equal(t, QuotaReasonObjectCountUsedUnknown, rec.Expl.RecommendationReason)
		assert.True(t, rec.CapacityComplete)
		assert.Equal(t, QuotaRecTypeTighten, rec.PublicRecommendationType)
		assert.Equal(t, QuotaRecTypeTighten, rec.ResolvePublicRecommendationType(cfg))
	})

	t.Run("namespace object-count high cannot make incomplete public operands public", func(t *testing.T) {
		snap := NamespaceQuotaSnapshot{
			Namespace: "app", CPURequestHardMC: 1000, CPURequestUsedMC: UnknownUsed(),
			ObjectCountHard: 50, ObjectCountUsed: KnownUsed(50),
		}
		rec := ComputeQuotaRecommendation("org1", "cluster1", snap, completeContainerAgg(0, 0, 0, 0), cfg)
		assert.False(t, rec.CapacityComplete)
		assert.Equal(t, QuotaRecTypeUnknown, rec.PublicRecommendationType)
		assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
		assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	})

	t.Run("namespace known object-count high is public and final raise", func(t *testing.T) {
		snap := NamespaceQuotaSnapshot{
			Namespace: "app", CPURequestHardMC: 1000, CPURequestUsedMC: KnownUsed(100),
			ObjectCountHard: 50, ObjectCountUsed: KnownUsed(50),
		}
		rec := ComputeQuotaRecommendation("org1", "cluster1", snap, completeContainerAgg(100, 0, 0, 0), cfg)
		assert.Equal(t, QuotaRecTypeRaise, rec.PublicRecommendationType)
		assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
		assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
		assert.True(t, rec.CapacityComplete)
		assert.Equal(t, QuotaRecTypeRaise, rec.ResolvePublicRecommendationType(cfg))
	})

	t.Run("cluster object-count-only unknown keeps public tightening economics", func(t *testing.T) {
		snap := ClusterQuotaSnapshot{
			ClusterQuotaName: "team-a", CPURequestHardMC: 1000, CPURequestUsedMC: KnownUsed(100),
			ObjectCountHard: 50, ObjectCountUsed: UnknownUsed(),
		}
		rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, completeNSAgg(100, 0, 0, 0), cfg)
		assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
		assert.Equal(t, QuotaRiskUnknown, rec.RiskLevel)
		assert.Equal(t, QuotaReasonObjectCountUsedUnknown, rec.Expl.RecommendationReason)
		assert.True(t, rec.CapacityComplete)
		assert.Equal(t, QuotaRecTypeTighten, rec.PublicRecommendationType)
		assert.Equal(t, QuotaRecTypeTighten, rec.ResolvePublicRecommendationType(cfg))
	})

	t.Run("cluster object-count high cannot make incomplete public operands public", func(t *testing.T) {
		snap := ClusterQuotaSnapshot{
			ClusterQuotaName: "team-a", CPURequestHardMC: 1000, CPURequestUsedMC: UnknownUsed(),
			ObjectCountHard: 50, ObjectCountUsed: KnownUsed(50),
		}
		rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, completeNSAgg(0, 0, 0, 0), cfg)
		assert.False(t, rec.CapacityComplete)
		assert.Equal(t, QuotaRecTypeUnknown, rec.PublicRecommendationType)
		assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
		assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	})

	t.Run("cluster known object-count high is public and final raise", func(t *testing.T) {
		snap := ClusterQuotaSnapshot{
			ClusterQuotaName: "team-a", CPURequestHardMC: 1000, CPURequestUsedMC: KnownUsed(100),
			ObjectCountHard: 50, ObjectCountUsed: KnownUsed(50),
		}
		rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, completeNSAgg(100, 0, 0, 0), cfg)
		assert.Equal(t, QuotaRecTypeRaise, rec.PublicRecommendationType)
		assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
		assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
		assert.True(t, rec.CapacityComplete)
		assert.Equal(t, QuotaRecTypeRaise, rec.ResolvePublicRecommendationType(cfg))
	})
}
