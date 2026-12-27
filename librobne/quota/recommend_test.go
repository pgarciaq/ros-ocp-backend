package quota

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func completeContainerAgg(cpuRequest, cpuLimit, memRequest, memLimit int64) ContainerQuotaAggregate {
	return ContainerQuotaAggregate{
		Initialized:           true,
		Known:                 UsedInputCPURequest | UsedInputCPULimit | UsedInputMemoryRequest | UsedInputMemoryLimit,
		CPURequestSumMC:       cpuRequest,
		CPULimitSumMC:         cpuLimit,
		MemoryRequestSumBytes: memRequest,
		MemoryLimitSumBytes:   memLimit,
	}
}

func knownZeroContainerAgg() ContainerQuotaAggregate {
	return completeContainerAgg(0, 0, 0, 0)
}

func TestDefaultQuotaRecConfig_CompiledThresholds(t *testing.T) {
	cfg := DefaultQuotaRecConfig()
	assert.Equal(t, 11000, cfg.HeadroomBasisPoints)
	assert.Equal(t, 9000, cfg.HighRiskThresholdBP)
	assert.Equal(t, 7000, cfg.MediumRiskThresholdBP)
	assert.Empty(t, cfg.Currency)
}

func TestComputeQuotaRecommendation_CurrencyFromConfig(t *testing.T) {
	cfg := QuotaRecConfig{HeadroomBasisPoints: 11000, HighRiskThresholdBP: 8000, MediumRiskThresholdBP: 6000, Currency: "EUR"}
	snap := NamespaceQuotaSnapshot{Namespace: "app", CPURequestHardMC: 1000, CPURequestUsedMC: KnownUsed(100)}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, ContainerQuotaAggregate{}, cfg)
	assert.Equal(t, "EUR", rec.Currency)

	empty := QuotaRecConfig{HeadroomBasisPoints: 11000, HighRiskThresholdBP: 8000, MediumRiskThresholdBP: 6000}
	recEmpty := ComputeQuotaRecommendation("org1", "cluster1", snap, ContainerQuotaAggregate{}, empty)
	assert.Equal(t, "", recEmpty.Currency)
}

func TestRecommendQuotas_SkipsZeroHardLimit(t *testing.T) {
	cfg := QuotaRecConfig{HeadroomBasisPoints: 11000, HighRiskThresholdBP: 8000, MediumRiskThresholdBP: 6000}
	recs := RecommendQuotas(
		[]NamespaceQuotaSnapshot{{Namespace: "no-hard"}, {Namespace: "app", CPURequestHardMC: 1000, CPURequestUsedMC: KnownUsed(100)}},
		map[string]ContainerQuotaAggregate{},
		"org1", "cluster1", cfg,
	)
	assert.Len(t, recs, 1)
	assert.Equal(t, "app", recs[0].Namespace)
}

func TestComputeQuotaRecommendation_Tighten(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   12000,
		HighRiskThresholdBP:   8000,
		MediumRiskThresholdBP: 6000,
	}
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: KnownUsed(25000),
	}
	agg := completeContainerAgg(30000, 0, 0, 0)
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, agg, cfg)

	assert.Equal(t, QuotaRecTypeTighten, rec.RecommendationType)
	assert.Equal(t, int64(36000), rec.Recommended.CPURequestMillicores)
	assert.Equal(t, int64(64000), rec.CapacityFreed.CPUMillicores)
	assert.Equal(t, QuotaRiskLow, rec.RiskLevel)
}

func TestComputeQuotaRecommendation_Raise(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   12000,
		HighRiskThresholdBP:   8000,
		MediumRiskThresholdBP: 6000,
	}
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: KnownUsed(85000),
	}
	agg := completeContainerAgg(10000, 0, 0, 0)
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, agg, cfg)

	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
}

func TestComputeQuotaRecommendation_SignalC_UsesContainerRecSum(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   12000,
		HighRiskThresholdBP:   8000,
		MediumRiskThresholdBP: 6000,
	}
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: KnownUsed(10000),
	}
	agg := completeContainerAgg(90000, 0, 0, 0)
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, agg, cfg)

	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	assert.NotNil(t, rec.Utilization.CPURequestBP)
	assert.Equal(t, 9000, *rec.Utilization.CPURequestBP)
}

func TestApplyHeadroom(t *testing.T) {
	assert.Equal(t, int64(1200), applyHeadroom(1000, 12000))
	assert.Equal(t, int64(0), applyHeadroom(0, 12000))
}

func TestUtilizationBP(t *testing.T) {
	bp := utilizationBP(25, 100)
	assert.NotNil(t, bp)
	assert.Equal(t, 2500, *bp)
	assert.Nil(t, utilizationBP(10, 0))
}

func TestNamespaceQuotaSnapshot_hasHardLimits(t *testing.T) {
	assert.False(t, (NamespaceQuotaSnapshot{}).hasHardLimits())
	assert.True(t, (NamespaceQuotaSnapshot{CPURequestHardMC: 1}).hasHardLimits())
	assert.True(t, (NamespaceQuotaSnapshot{MemoryLimitHardBytes: 1024}).hasHardLimits())
}

func TestComputeQuotaRecommendation_Optimal(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   20000,
		HighRiskThresholdBP:   8000,
		MediumRiskThresholdBP: 6000,
	}
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: KnownUsed(10000),
	}
	agg := completeContainerAgg(50000, 0, 0, 0)
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, agg, cfg)

	assert.Equal(t, QuotaRecTypeOptimal, rec.RecommendationType)
	assert.Equal(t, int64(100000), rec.Recommended.CPURequestMillicores)
	assert.Equal(t, QuotaRiskLow, rec.RiskLevel)
	assert.Zero(t, rec.CapacityFreed.CPUMillicores)
}

func TestComputeQuotaRecommendation_ObjectCountHighRisk(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   11000,
		HighRiskThresholdBP:   9000,
		MediumRiskThresholdBP: 7000,
	}
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		ObjectCountHard:  100,
		ObjectCountUsed:  KnownUsed(95),
		CPURequestHardMC: 1000000,
		CPURequestUsedMC: KnownUsed(1000),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, knownZeroContainerAgg(), cfg)

	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	require.NotNil(t, rec.Utilization.ObjectCountBP)
	assert.Equal(t, 9500, *rec.Utilization.ObjectCountBP)
}

func TestQuotaNotificationCodes_ObjectCountBlocking(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		ObjectCountHard: 50,
		ObjectCountUsed: KnownUsed(50),
	}
	rec := QuotaRec{RiskLevel: QuotaRiskLow, RecommendationType: QuotaRecTypeOptimal}
	codes := QuotaNotificationCodes(snap, rec)
	assert.Contains(t, codes, NotifQuotaBlocking)
}

func TestComputeQuotaRecommendation_MediumRisk(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   10000,
		HighRiskThresholdBP:   8000,
		MediumRiskThresholdBP: 6000,
	}
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: KnownUsed(65000),
	}
	agg := knownZeroContainerAgg()
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, agg, cfg)

	assert.Equal(t, QuotaRiskMedium, rec.RiskLevel)
	require.NotNil(t, rec.Utilization.CPURequestBP)
	assert.Equal(t, 6500, *rec.Utilization.CPURequestBP)
}

func TestComputeQuotaRecommendation_LowRisk(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   10000,
		HighRiskThresholdBP:   8000,
		MediumRiskThresholdBP: 6000,
	}
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: KnownUsed(30000),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, knownZeroContainerAgg(), cfg)

	assert.Equal(t, QuotaRiskLow, rec.RiskLevel)
}

func TestComputeQuotaRecommendation_ZeroContainerAgg_OptimalNoTighten(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   12000,
		HighRiskThresholdBP:   8000,
		MediumRiskThresholdBP: 6000,
	}
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: KnownUsed(10000),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, knownZeroContainerAgg(), cfg)

	assert.Equal(t, QuotaRecTypeOptimal, rec.RecommendationType)
	assert.Zero(t, rec.Recommended.CPURequestMillicores)
	assert.Equal(t, QuotaRiskLow, rec.RiskLevel)
}

func TestComputeQuotaRecommendation_ZeroUsed_UsesAggregateForUtilization(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   10000,
		HighRiskThresholdBP:   8000,
		MediumRiskThresholdBP: 6000,
	}
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: KnownUsed(0),
	}
	agg := completeContainerAgg(85000, 0, 0, 0)
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, agg, cfg)

	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	require.NotNil(t, rec.Utilization.CPURequestBP)
	assert.Equal(t, 8500, *rec.Utilization.CPURequestBP)
}

func TestClassifyQuotaRisk_NoneWhenNoUtilization(t *testing.T) {
	cfg := QuotaRecConfig{HighRiskThresholdBP: 8000, MediumRiskThresholdBP: 6000}
	assert.Equal(t, QuotaRiskNone, classifyQuotaRisk(QuotaUtilizationBP{}, cfg))
}

func TestMaxUtilizationBP_IgnoresNilPointers(t *testing.T) {
	cpu := 4500
	assert.Equal(t, 4500, maxUtilizationBP(QuotaUtilizationBP{CPURequestBP: &cpu}))
}

func TestComputeQuotaRecommendation_StorageTighten(t *testing.T) {
	const gib = 1024 * 1024 * 1024
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   12000,
		HighRiskThresholdBP:   8000,
		MediumRiskThresholdBP: 6000,
	}
	snap := NamespaceQuotaSnapshot{
		Namespace:               "app",
		StorageRequestHardBytes: 10 * gib,
		StorageRequestUsedBytes: KnownUsed(2 * gib),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, ContainerQuotaAggregate{}, cfg)

	assert.Equal(t, QuotaRecTypeTighten, rec.RecommendationType)
	assert.Equal(t, int64(2576980377), rec.Recommended.StorageRequestBytes)
	assert.Equal(t, int64(8160437863), rec.CapacityFreed.StorageBytes)
}

func TestComputeQuotaRecommendation_PodsRaise(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   10000,
		HighRiskThresholdBP:   8000,
		MediumRiskThresholdBP: 6000,
	}
	snap := NamespaceQuotaSnapshot{
		Namespace: "app",
		PodsHard:  50,
		PodsUsed:  KnownUsed(45),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, ContainerQuotaAggregate{}, cfg)

	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	require.NotNil(t, rec.Utilization.PodsBP)
	assert.Equal(t, 9000, *rec.Utilization.PodsBP)
}

func TestComputeQuotaRecommendation_UnknownUsedFailsClosed(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   10000,
		HighRiskThresholdBP:   8000,
		MediumRiskThresholdBP: 6000,
	}
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: UnknownUsed(),
	}
	agg := completeContainerAgg(40000, 0, 0, 0)
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, agg, cfg)

	assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
	assert.Equal(t, QuotaRiskUnknown, rec.RiskLevel)
	assert.Nil(t, rec.Utilization.CPURequestBP, "unknown used must not become zero utilization")
	assert.Equal(t, int64(40000), rec.Recommended.CPURequestMillicores,
		"the independent container aggregate must remain a realistic signal")
	require.NotNil(t, rec.Expl.ContainerCPUSumMC)
	assert.Equal(t, int64(40000), *rec.Expl.ContainerCPUSumMC)
	assert.Equal(t, QuotaCapacityFreed{}, rec.CapacityFreed,
		"unknown used must not fabricate capacity from the independent 40000 base (would be 60000)")
	assert.Empty(t, rec.NotificationCodes,
		"unknown used must not fabricate notifications (the independent base would otherwise emit [71])")
	assert.Equal(t, QuotaReasonUsedUnknown, rec.Expl.RecommendationReason)
}

func TestComputeQuotaRecommendation_UnknownObjectCountOnlyReason(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   10000,
		HighRiskThresholdBP:   8000,
		MediumRiskThresholdBP: 6000,
	}
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: KnownUsed(1000),
		ObjectCountHard:  10,
		ObjectCountUsed:  UnknownUsed(),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, knownZeroContainerAgg(), cfg)

	assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
	assert.Equal(t, QuotaRiskUnknown, rec.RiskLevel)
	assert.Nil(t, rec.Utilization.ObjectCountBP)
	assert.Equal(t, QuotaReasonObjectCountUsedUnknown, rec.Expl.RecommendationReason)
}

func TestComputeQuotaRecommendation_PublicUnknownPrecedesObjectCountReason(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   10000,
		HighRiskThresholdBP:   8000,
		MediumRiskThresholdBP: 6000,
	}
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: UnknownUsed(),
		ObjectCountHard:  10,
		ObjectCountUsed:  UnknownUsed(),
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, ContainerQuotaAggregate{}, cfg)

	assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
	assert.Equal(t, QuotaRiskUnknown, rec.RiskLevel)
	assert.Nil(t, rec.Utilization.CPURequestBP)
	assert.Nil(t, rec.Utilization.ObjectCountBP)
	assert.Equal(t, QuotaReasonUsedUnknown, rec.Expl.RecommendationReason,
		"a public used unknown takes precedence over object-count-only reason")
}
