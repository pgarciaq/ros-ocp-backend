package quota

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func completeNSAgg(cpuRequest, cpuLimit, memRequest, memLimit int64) NamespaceQuotaClusterAggregate {
	return NamespaceQuotaClusterAggregate{
		Initialized:                   true,
		Known:                         UsedInputCPURequest | UsedInputCPULimit | UsedInputMemoryRequest | UsedInputMemoryLimit,
		CPURequestRecommendedMC:       cpuRequest,
		CPULimitRecommendedMC:         cpuLimit,
		MemoryRequestRecommendedBytes: memRequest,
		MemoryLimitRecommendedBytes:   memLimit,
	}
}

func knownZeroNSAgg() NamespaceQuotaClusterAggregate {
	return completeNSAgg(0, 0, 0, 0)
}

func TestComputeClusterQuotaRecommendation_Tighten(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   11000,
		HighRiskThresholdBP:   9000,
		MediumRiskThresholdBP: 7000,
	}
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName: "team-quota",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: KnownUsed(30000),
	}
	nsAgg := completeNSAgg(40000, 0, 0, 0)
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, nsAgg, cfg)

	assert.Equal(t, QuotaRecTypeTighten, rec.RecommendationType)
	assert.Equal(t, int64(44000), rec.Recommended.CPURequestMillicores)
	assert.Equal(t, int64(56000), rec.CapacityFreed.CPUMillicores)
}

func TestComputeClusterQuotaRecommendation_Raise(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   11000,
		HighRiskThresholdBP:   9000,
		MediumRiskThresholdBP: 7000,
	}
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName: "team-quota",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: KnownUsed(95000),
	}
	nsAgg := completeNSAgg(90000, 0, 0, 0)
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, nsAgg, cfg)

	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
}

func TestClusterQuotaSnapshot_hasHardLimits(t *testing.T) {
	assert.False(t, (ClusterQuotaSnapshot{}).hasHardLimits())
	assert.True(t, (ClusterQuotaSnapshot{MemoryRequestHardBytes: 1}).hasHardLimits())
}

func TestBpToPercentInt(t *testing.T) {
	bp := 8550
	assert.Equal(t, 85, *bpToPercentInt(&bp))
	assert.Nil(t, bpToPercentInt(nil))
}

func TestComputeClusterQuotaRecommendation_UsedExceedsHard_Raise(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   11000,
		HighRiskThresholdBP:   9000,
		MediumRiskThresholdBP: 7000,
	}
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName: "team-over",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: KnownUsed(110000), // used > hard (quota lowered after allocation)
	}
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, knownZeroNSAgg(), cfg)

	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	require.NotNil(t, rec.UtilizationCPURequestPercent)
	assert.GreaterOrEqual(t, *rec.UtilizationCPURequestPercent, 100)
}

func TestComputeClusterQuotaRecommendation_ZeroUsedZeroAgg_OptimalNotTighten(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   11000,
		HighRiskThresholdBP:   9000,
		MediumRiskThresholdBP: 7000,
	}
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName: "team-empty",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: KnownUsed(0),
	}
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, knownZeroNSAgg(), cfg)

	assert.Equal(t, QuotaRecTypeOptimal, rec.RecommendationType)
	assert.Equal(t, int64(0), rec.Recommended.CPURequestMillicores)
}

func TestComputeClusterQuotaRecommendation_StorageTighten_CapacityFreed(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   11000,
		HighRiskThresholdBP:   9000,
		MediumRiskThresholdBP: 7000,
	}
	const gib = 1024 * 1024 * 1024
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName:        "team-storage",
		StorageRequestHardBytes: 10 * gib,
		StorageRequestUsedBytes: KnownUsed(2 * gib),
	}
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, knownZeroNSAgg(), cfg)

	assert.Equal(t, QuotaRecTypeTighten, rec.RecommendationType)
	assert.Equal(t, int64(2*gib*11000/10000), rec.StorageRecommendedBytes)
	assert.Equal(t, int64(10*gib-rec.StorageRecommendedBytes), rec.CapacityFreed.StorageBytes)
	assert.Equal(t, int64(0), rec.CapacityFreed.MemoryBytes)
}

func TestComputeClusterQuotaRecommendation_ObjectCountHighRisk(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   11000,
		HighRiskThresholdBP:   9000,
		MediumRiskThresholdBP: 7000,
	}
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName: "team-objects",
		ObjectCountHard:  100,
		ObjectCountUsed:  KnownUsed(95),
		CPURequestHardMC: 1000000,
		CPURequestUsedMC: KnownUsed(1000),
	}
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, knownZeroNSAgg(), cfg)

	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
}

func TestClusterQuotaNotificationCodes_ObjectCountBlocking(t *testing.T) {
	rec := ClusterQuotaRec{
		Snapshot: ClusterQuotaSnapshot{
			ObjectCountHard: 50,
			ObjectCountUsed: KnownUsed(50),
		},
		RecommendationType: QuotaRecTypeOptimal,
		RiskLevel:          QuotaRiskLow,
	}
	codes := ClusterQuotaNotificationCodes(rec)
	assert.Contains(t, codes, NotifQuotaBlocking)
}

func TestRecommendClusterQuotas_SkipsZeroHardLimit(t *testing.T) {
	cfg := QuotaRecConfig{HeadroomBasisPoints: 11000, HighRiskThresholdBP: 9000, MediumRiskThresholdBP: 7000}
	snap := ClusterQuotaSnapshot{ClusterQuotaName: "no-hard"}
	assert.False(t, snap.hasHardLimits())
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, knownZeroNSAgg(), cfg)
	assert.Equal(t, QuotaRecTypeNone, rec.RecommendationType)
}

func TestComputeClusterQuotaRecommendation_UnknownUsedFailsClosed(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   11000,
		HighRiskThresholdBP:   9000,
		MediumRiskThresholdBP: 7000,
	}
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName:       "team-quota",
		CPURequestHardMC:       100000,
		CPURequestUsedMC:       UnknownUsed(),
		MemoryRequestHardBytes: 100000,
		MemoryRequestUsedBytes: KnownUsed(1000),
	}
	nsAgg := completeNSAgg(40000, 0, 0, 0)
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, nsAgg, cfg)

	assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
	assert.Equal(t, QuotaRiskUnknown, rec.RiskLevel)
	assert.Nil(t, rec.UtilizationCPURequestPercent, "unknown used must not become zero utilization")
	assert.Zero(t, rec.Recommended.CPURequestMillicores, "unknown used must suppress the max base")
	assert.Equal(t, int64(1100), rec.Recommended.MemoryRequestBytes,
		"the independently known memory input must remain a realistic signal")
	require.NotNil(t, rec.UtilizationMemoryRequestPercent)
	assert.Equal(t, 1, *rec.UtilizationMemoryRequestPercent)
	assert.Equal(t, QuotaCapacityFreed{}, rec.CapacityFreed,
		"unknown used must not fabricate capacity from independent memory (would be 98900)")
	assert.Empty(t, rec.NotificationCodes)
	assert.Equal(t, QuotaReasonUsedUnknown, rec.Expl.RecommendationReason)
}

func TestComputeClusterQuotaRecommendation_PublicUnknownPrecedesObjectCountReason(t *testing.T) {
	cfg := QuotaRecConfig{
		HeadroomBasisPoints:   11000,
		HighRiskThresholdBP:   9000,
		MediumRiskThresholdBP: 7000,
	}
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName: "team-quota",
		CPURequestHardMC: 100000,
		CPURequestUsedMC: UnknownUsed(),
		ObjectCountHard:  10,
		ObjectCountUsed:  UnknownUsed(),
	}
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, knownZeroNSAgg(), cfg)

	assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
	assert.Equal(t, QuotaRiskUnknown, rec.RiskLevel)
	assert.Nil(t, rec.UtilizationCPURequestPercent)
	assert.Equal(t, QuotaReasonUsedUnknown, rec.Expl.RecommendationReason,
		"a public used unknown takes precedence over object-count-only reason")
}
