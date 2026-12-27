package quota

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func presenceTestConfig() QuotaRecConfig {
	return QuotaRecConfig{
		HeadroomBasisPoints:   11000,
		HighRiskThresholdBP:   9000,
		MediumRiskThresholdBP: 7000,
	}
}

func TestComputeQuotaRecommendationUnknownPublicUsed(t *testing.T) {
	cfg := presenceTestConfig()
	tests := []struct {
		name   string
		mutate func(*NamespaceQuotaSnapshot, *ContainerQuotaAggregate)
		check  func(*testing.T, QuotaRec)
	}{
		{
			name: "cpu request used",
			mutate: func(s *NamespaceQuotaSnapshot, _ *ContainerQuotaAggregate) {
				s.CPURequestUsedMC = UnknownUsed()
			},
			check: func(t *testing.T, rec QuotaRec) {
				assert.Nil(t, rec.Utilization.CPURequestBP)
				assert.True(t, rec.RecommendedKnown.Has(UsedInputCPURequest),
					"an independently known container aggregate must remain a usable recommendation")
			},
		},
		{
			name: "cpu limit used",
			mutate: func(s *NamespaceQuotaSnapshot, _ *ContainerQuotaAggregate) {
				s.CPULimitUsedMC = UnknownUsed()
			},
			check: func(t *testing.T, rec QuotaRec) {
				assert.Nil(t, rec.Utilization.CPULimitBP)
				assert.True(t, rec.RecommendedKnown.Has(UsedInputCPULimit))
			},
		},
		{
			name: "memory request used",
			mutate: func(s *NamespaceQuotaSnapshot, _ *ContainerQuotaAggregate) {
				s.MemoryRequestUsedBytes = UnknownUsed()
			},
			check: func(t *testing.T, rec QuotaRec) {
				assert.Nil(t, rec.Utilization.MemoryRequestBP)
				assert.True(t, rec.RecommendedKnown.Has(UsedInputMemoryRequest))
			},
		},
		{
			name: "memory limit used",
			mutate: func(s *NamespaceQuotaSnapshot, _ *ContainerQuotaAggregate) {
				s.MemoryLimitUsedBytes = UnknownUsed()
			},
			check: func(t *testing.T, rec QuotaRec) {
				assert.Nil(t, rec.Utilization.MemoryLimitBP)
				assert.True(t, rec.RecommendedKnown.Has(UsedInputMemoryLimit))
			},
		},
		{
			name: "storage used",
			mutate: func(s *NamespaceQuotaSnapshot, _ *ContainerQuotaAggregate) {
				s.StorageRequestUsedBytes = UnknownUsed()
			},
			check: func(t *testing.T, rec QuotaRec) {
				assert.Nil(t, rec.Utilization.StorageRequestBP)
				assert.False(t, rec.RecommendedKnown.Has(UsedInputStorageRequest))
				assert.Zero(t, rec.Recommended.StorageRequestBytes)
			},
		},
		{
			name: "pods used",
			mutate: func(s *NamespaceQuotaSnapshot, _ *ContainerQuotaAggregate) {
				s.PodsUsed = UnknownUsed()
			},
			check: func(t *testing.T, rec QuotaRec) {
				assert.Nil(t, rec.Utilization.PodsBP)
				assert.False(t, rec.RecommendedKnown.Has(UsedInputPods))
				assert.Zero(t, rec.Recommended.Pods)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			snap := NamespaceQuotaSnapshot{
				Namespace:               "app",
				CPURequestHardMC:        1000,
				CPURequestUsedMC:        KnownUsed(100),
				CPULimitHardMC:          2000,
				CPULimitUsedMC:          KnownUsed(200),
				MemoryRequestHardBytes:  4096,
				MemoryRequestUsedBytes:  KnownUsed(512),
				MemoryLimitHardBytes:    8192,
				MemoryLimitUsedBytes:    KnownUsed(1024),
				StorageRequestHardBytes: 1 << 30,
				StorageRequestUsedBytes: KnownUsed(1 << 28),
				PodsHard:                100,
				PodsUsed:                KnownUsed(10),
			}
			agg := completeContainerAgg(100, 200, 512, 1024)
			tc.mutate(&snap, &agg)
			rec := ComputeQuotaRecommendation("org1", "cluster1", snap, agg, cfg)

			assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
			assert.Equal(t, QuotaRiskUnknown, rec.RiskLevel)
			assert.False(t, rec.CapacityComplete)
			assert.Equal(t, QuotaReasonUsedUnknown, rec.Expl.RecommendationReason)
			tc.check(t, rec)
		})
	}
}

func TestComputeQuotaRecommendationKnownHighSurvivesOtherUnknown(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		Namespace:              "app",
		CPURequestHardMC:       1000,
		CPURequestUsedMC:       KnownUsed(950),
		MemoryRequestHardBytes: 4096,
		MemoryRequestUsedBytes: UnknownUsed(),
	}
	agg := completeContainerAgg(0, 0, 0, 0)
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, agg, presenceTestConfig())

	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	require.NotNil(t, rec.Utilization.CPURequestBP)
	assert.Equal(t, 9500, *rec.Utilization.CPURequestBP)
	assert.Nil(t, rec.Utilization.MemoryRequestBP)
	assert.False(t, rec.CapacityComplete)
	assert.Equal(t, QuotaCapacityFreed{}, rec.CapacityFreed)
}

func TestComputeQuotaRecommendationObjectCountUnknownOnly(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 1000,
		CPURequestUsedMC: KnownUsed(100),
		ObjectCountHard:  50,
		ObjectCountUsed:  UnknownUsed(),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, knownZeroContainerAgg(), presenceTestConfig())

	assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
	assert.Equal(t, QuotaRiskUnknown, rec.RiskLevel)
	assert.Nil(t, rec.Utilization.ObjectCountBP)
	assert.True(t, rec.CapacityComplete, "object count is a verdict operand, not public capacity")
	assert.Equal(t, QuotaReasonObjectCountUsedUnknown, rec.Expl.RecommendationReason)
}

func TestComputeQuotaRecommendationKnownObjectCountHighSurvivesUnknown(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		Namespace:              "app",
		CPURequestHardMC:       1000,
		CPURequestUsedMC:       UnknownUsed(),
		ObjectCountHard:        50,
		ObjectCountUsed:        KnownUsed(50),
		MemoryRequestHardBytes: 4096,
		MemoryRequestUsedBytes: UnknownUsed(),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, completeContainerAgg(0, 0, 0, 0), presenceTestConfig())

	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	assert.False(t, rec.CapacityComplete)
	assert.Nil(t, rec.Expl.MaxUtilizationBP,
		"object count is a verdict operand, never a public utilization operand")
	assert.Contains(t, rec.NotificationCodes, NotifQuotaBlocking)
	assert.Contains(t, rec.NotificationCodes, NotifQuotaNearCapacity)
}

func TestComputeQuotaRecommendationKnownPublicHighSurvivesUnknownObjectCount(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 1000,
		CPURequestUsedMC: KnownUsed(950),
		ObjectCountHard:  50,
		ObjectCountUsed:  UnknownUsed(),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, knownZeroContainerAgg(), presenceTestConfig())

	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	assert.True(t, rec.CapacityComplete,
		"object count is a verdict operand and must not clear public capacity completeness")
	require.NotNil(t, rec.Utilization.CPURequestBP)
	assert.Equal(t, 9500, *rec.Utilization.CPURequestBP)
	assert.Nil(t, rec.Utilization.ObjectCountBP)
	require.NotNil(t, rec.Expl.MaxUtilizationBP)
	assert.Equal(t, int32(9500), *rec.Expl.MaxUtilizationBP)
	assert.Equal(t, QuotaRecTypeRaise, rec.Expl.RecommendationReason)
	assert.Contains(t, rec.NotificationCodes, NotifQuotaNearCapacity)
	assert.NotContains(t, rec.NotificationCodes, NotifQuotaBlocking)
}

func TestComputeQuotaRecommendationUnknownStoragePodsSuppressesRecommendation(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		Namespace:               "app",
		CPURequestHardMC:        1000,
		CPURequestUsedMC:        KnownUsed(100),
		StorageRequestHardBytes: 1 << 30,
		StorageRequestUsedBytes: UnknownUsed(),
		PodsHard:                100,
		PodsUsed:                UnknownUsed(),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, knownZeroContainerAgg(), presenceTestConfig())

	assert.True(t, rec.RecommendedKnown.Has(UsedInputCPURequest))
	assert.False(t, rec.RecommendedKnown.Has(UsedInputStorageRequest))
	assert.False(t, rec.RecommendedKnown.Has(UsedInputPods))
	assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
	require.NotNil(t, rec.Utilization.CPURequestBP)
	assert.Equal(t, 1000, *rec.Utilization.CPURequestBP)
	assert.Nil(t, rec.Utilization.StorageRequestBP)
	assert.Nil(t, rec.Utilization.PodsBP)
}

func TestComputeQuotaRecommendationUnknownQuotaUsedKeepsContainerRecommendation(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: UnknownUsed(),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, completeContainerAgg(40000, 0, 0, 0), presenceTestConfig())

	assert.Equal(t, int64(44000), rec.Recommended.CPURequestMillicores)
	assert.True(t, rec.RecommendedKnown.Has(UsedInputCPURequest))
	assert.Nil(t, rec.Utilization.CPURequestBP)
	assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
	assert.False(t, rec.CapacityComplete)
	assert.Equal(t, QuotaCapacityFreed{}, rec.CapacityFreed)
	require.NotNil(t, rec.Expl.ContainerCPUSumMC)
	assert.Equal(t, int64(40000), *rec.Expl.ContainerCPUSumMC)
	assert.Nil(t, rec.Expl.SignalCCPUUsedMC)
}

func TestComputeQuotaRecommendationKnownQuotaUsedUnknownContainerOperandStaysUnknown(t *testing.T) {
	tests := []struct {
		name      string
		snap      NamespaceQuotaSnapshot
		agg       ContainerQuotaAggregate
		assertNil func(*testing.T, QuotaUtilizationBP)
	}{
		{
			name: "cpu request",
			snap: NamespaceQuotaSnapshot{
				Namespace: "app", CPURequestHardMC: 1000, CPURequestUsedMC: KnownUsed(100),
			},
			agg: ContainerQuotaAggregate{
				Initialized: true,
				Known:       UsedInputCPULimit,
			},
			assertNil: func(t *testing.T, util QuotaUtilizationBP) {
				assert.Nil(t, util.CPURequestBP)
			},
		},
		{
			name: "cpu limit",
			snap: NamespaceQuotaSnapshot{
				Namespace: "app", CPULimitHardMC: 2000, CPULimitUsedMC: KnownUsed(200),
			},
			agg: ContainerQuotaAggregate{
				Initialized: true,
				Known:       UsedInputCPURequest,
			},
			assertNil: func(t *testing.T, util QuotaUtilizationBP) {
				assert.Nil(t, util.CPULimitBP)
			},
		},
		{
			name: "memory request",
			snap: NamespaceQuotaSnapshot{
				Namespace: "app", MemoryRequestHardBytes: 4096, MemoryRequestUsedBytes: KnownUsed(512),
			},
			agg: ContainerQuotaAggregate{
				Initialized: true,
				Known:       UsedInputMemoryLimit,
			},
			assertNil: func(t *testing.T, util QuotaUtilizationBP) {
				assert.Nil(t, util.MemoryRequestBP)
			},
		},
		{
			name: "memory limit",
			snap: NamespaceQuotaSnapshot{
				Namespace: "app", MemoryLimitHardBytes: 8192, MemoryLimitUsedBytes: KnownUsed(1024),
			},
			agg: ContainerQuotaAggregate{
				Initialized: true,
				Known:       UsedInputMemoryRequest,
			},
			assertNil: func(t *testing.T, util QuotaUtilizationBP) {
				assert.Nil(t, util.MemoryLimitBP)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := ComputeQuotaRecommendation("org1", "cluster1", tc.snap, tc.agg, presenceTestConfig())

			// The quota observation is known, but the independent container
			// operand is not. Falling back to the quota value would fabricate a
			// precise utilization/verdict from an incomplete aggregate.
			tc.assertNil(t, rec.Utilization)
			assert.False(t, rec.CapacityComplete)
			assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
			assert.Equal(t, QuotaRiskUnknown, rec.RiskLevel)
			assert.Equal(t, QuotaReasonUsedUnknown, rec.Expl.RecommendationReason)
		})
	}
}

func TestComputeQuotaRecommendationKnownZeroIsNotUnknown(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		Namespace:               "app",
		CPURequestHardMC:        1000,
		CPURequestUsedMC:        KnownUsed(0),
		CPULimitHardMC:          2000,
		CPULimitUsedMC:          KnownUsed(0),
		MemoryRequestHardBytes:  4096,
		MemoryRequestUsedBytes:  KnownUsed(0),
		MemoryLimitHardBytes:    8192,
		MemoryLimitUsedBytes:    KnownUsed(0),
		StorageRequestHardBytes: 1 << 30,
		StorageRequestUsedBytes: KnownUsed(0),
		PodsHard:                100,
		PodsUsed:                KnownUsed(0),
		ObjectCountHard:         20,
		ObjectCountUsed:         KnownUsed(0),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, knownZeroContainerAgg(), presenceTestConfig())

	assert.Equal(t, QuotaRecTypeOptimal, rec.RecommendationType)
	assert.Equal(t, QuotaRiskNone, rec.RiskLevel)
	assert.True(t, rec.CapacityComplete)
	require.NotNil(t, rec.Utilization.CPURequestBP)
	assert.Zero(t, *rec.Utilization.CPURequestBP)
	require.NotNil(t, rec.Utilization.StorageRequestBP)
	assert.Zero(t, *rec.Utilization.StorageRequestBP)
	require.NotNil(t, rec.Utilization.PodsBP)
	assert.Zero(t, *rec.Utilization.PodsBP)
	require.NotNil(t, rec.Utilization.ObjectCountBP)
	assert.Zero(t, *rec.Utilization.ObjectCountBP)
	require.NotNil(t, rec.Expl.MaxUtilizationBP)
	assert.Zero(t, *rec.Expl.MaxUtilizationBP)
}

func TestComputeQuotaRecommendationUnknownHardZeroDoesNotParticipate(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		Namespace:              "app",
		CPURequestHardMC:       1000,
		CPURequestUsedMC:       KnownUsed(100),
		MemoryRequestHardBytes: 0,
		MemoryRequestUsedBytes: UnknownUsed(),
		ObjectCountHard:        0,
		ObjectCountUsed:        UnknownUsed(),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, knownZeroContainerAgg(), presenceTestConfig())

	assert.Equal(t, QuotaRecTypeOptimal, rec.RecommendationType)
	assert.Equal(t, QuotaRiskLow, rec.RiskLevel)
	assert.True(t, rec.CapacityComplete)
	assert.Nil(t, rec.Utilization.MemoryRequestBP)
	assert.Nil(t, rec.Utilization.ObjectCountBP)
}

func TestMaxKnownUtilizationDistinguishesObservedZeroFromUnknown(t *testing.T) {
	max, known := maxKnownUtilization(
		usedHardOperand{used: UnknownUsed(), hard: 100},
		usedHardOperand{used: UnknownUsed(), hard: 200},
	)
	assert.False(t, known)
	assert.Zero(t, max)

	max, known = maxKnownUtilization(
		usedHardOperand{used: UnknownUsed(), hard: 100},
		usedHardOperand{used: KnownUsed(0), hard: 200},
	)
	assert.True(t, known)
	assert.Zero(t, max)

	max, known = maxKnownUtilization(
		usedHardOperand{used: UnknownUsed(), hard: 100},
		usedHardOperand{used: KnownUsed(1), hard: 200},
		usedHardOperand{used: KnownUsed(50), hard: 100},
	)
	assert.True(t, known)
	assert.Equal(t, 5000, max)

	_, known = maxKnownUtilization(usedHardOperand{used: KnownUsed(1), hard: 0})
	assert.False(t, known, "hard <= 0 must not participate")
}

func TestNamespacePublicAndVerdictMaxIncludeCPULimits(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 10000,
		CPURequestUsedMC: KnownUsed(1000),
		CPULimitHardMC:   1000,
		CPULimitUsedMC:   KnownUsed(950),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, knownZeroContainerAgg(), presenceTestConfig())

	require.NotNil(t, rec.Utilization.CPULimitBP)
	assert.Equal(t, 9500, *rec.Utilization.CPULimitBP)
	require.NotNil(t, rec.Expl.MaxUtilizationBP)
	assert.Equal(t, int32(9500), *rec.Expl.MaxUtilizationBP,
		"public max must include the CPU limit operand")
	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType,
		"verdict max must include the CPU limit operand")
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
}

func TestNamespacePublicAndVerdictMaxIncludeMemoryLimits(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		Namespace:              "app",
		MemoryRequestHardBytes: 10000,
		MemoryRequestUsedBytes: KnownUsed(1000),
		MemoryLimitHardBytes:   1000,
		MemoryLimitUsedBytes:   KnownUsed(950),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, knownZeroContainerAgg(), presenceTestConfig())

	require.NotNil(t, rec.Utilization.MemoryLimitBP)
	assert.Equal(t, 9500, *rec.Utilization.MemoryLimitBP)
	require.NotNil(t, rec.Expl.MaxUtilizationBP)
	assert.Equal(t, int32(9500), *rec.Expl.MaxUtilizationBP,
		"public max must include the memory limit operand")
	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType,
		"verdict max must include the memory limit operand")
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
}
