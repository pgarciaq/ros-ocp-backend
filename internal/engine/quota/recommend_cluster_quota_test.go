package quota

import (
	"testing"

	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/stretchr/testify/assert"
)

func TestApplyClusterQuotaSavings_Storage(t *testing.T) {
	const gib = 1024 * 1024 * 1024
	recs := []ClusterQuotaRec{{
		RecommendationType: QuotaRecTypeTighten,
		CapacityComplete:   true,
		CapacityFreed: QuotaCapacityFreed{
			StorageBytes: 5 * gib,
		},
	}}
	cd := &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			"storage_gb_request_per_month": {Infrastructure: 0, Supplementary: 1_000_000_000},
		},
	}
	ApplyClusterQuotaSavings(recs, cd, 730)
	assert.Equal(t, int64(5000), recs[0].EstimatedSavingsCents)
}

func TestApplyClusterQuotaSavings_PodsNoMonetarySavings(t *testing.T) {
	recs := []ClusterQuotaRec{{
		RecommendationType: QuotaRecTypeTighten,
		CapacityComplete:   true,
		CapacityFreed:      QuotaCapacityFreed{PodsFreed: 20},
	}}
	cd := &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			"cpu_core_usage_per_hour": {Infrastructure: 100_000_000, Supplementary: 0},
		},
	}
	ApplyClusterQuotaSavings(recs, cd, 730)
	assert.Equal(t, int64(0), recs[0].EstimatedSavingsCents)
	assert.Equal(t, int64(20), recs[0].CapacityFreed.PodsFreed)
}

// Cluster-grain counterpart of the namespace object-count-only regression:
// the final verdict stays unknown while public capacity and savings survive.
func TestApplyClusterQuotaSavings_ObjectCountUnknownKeepsPublicTightening(t *testing.T) {
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName: "team-a",
		CPURequestHardMC: 1000,
		CPURequestUsedMC: KnownUsed(100),
		ObjectCountHard:  50,
		ObjectCountUsed:  UnknownUsed(),
	}
	nsAgg := NamespaceQuotaClusterAggregate{
		Initialized:             true,
		Known:                   UsedInputCPURequest | UsedInputCPULimit | UsedInputMemoryRequest | UsedInputMemoryLimit,
		CPURequestRecommendedMC: 100,
	}
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, nsAgg, DefaultQuotaRecConfig())

	assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
	assert.Equal(t, QuotaRiskUnknown, rec.RiskLevel)
	assert.Equal(t, QuotaReasonObjectCountUsedUnknown, rec.Expl.RecommendationReason)
	assert.True(t, rec.CapacityComplete)
	assert.Equal(t, int64(890), rec.CapacityFreed.CPUMillicores)

	recs := []ClusterQuotaRec{rec}
	cd := &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			"cpu_core_usage_per_hour": {Supplementary: 100_000_000},
		},
	}
	ApplyClusterQuotaSavings(recs, cd, 730)

	// 890 mc = 0.89 core; 0.89 * $1/core-hour * 730 h = $649.70.
	assert.Equal(t, int64(64970), recs[0].EstimatedSavingsCents)
}

// Cluster-grain guard: known object-count high vetoes monetization even though
// the independently observed public capacity is complete and reclaimable.
func TestApplyClusterQuotaSavings_KnownObjectCountHighRaiseRemainsUnpriced(t *testing.T) {
	snap := ClusterQuotaSnapshot{
		ClusterQuotaName: "team-a",
		CPURequestHardMC: 1000,
		CPURequestUsedMC: KnownUsed(100),
		ObjectCountHard:  50,
		ObjectCountUsed:  KnownUsed(45),
	}
	nsAgg := NamespaceQuotaClusterAggregate{
		Initialized:             true,
		Known:                   UsedInputCPURequest | UsedInputCPULimit | UsedInputMemoryRequest | UsedInputMemoryLimit,
		CPURequestRecommendedMC: 100,
	}
	rec := ComputeClusterQuotaRecommendation("org1", "cluster1", snap, nsAgg, DefaultQuotaRecConfig())

	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	assert.Equal(t, QuotaRecTypeRaise, rec.PublicRecommendationType)
	assert.True(t, rec.CapacityComplete)
	assert.Equal(t, int64(890), rec.CapacityFreed.CPUMillicores)

	recs := []ClusterQuotaRec{rec}
	ApplyClusterQuotaSavings(recs, &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			"cpu_core_usage_per_hour": {Supplementary: 100_000_000},
		},
	}, 730)
	assert.Zero(t, recs[0].EstimatedSavingsCents)
}
